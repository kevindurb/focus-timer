// Package sessions owns focus-session lifecycle, the expiry sweeper, and the
// per-account SSE hub.
package sessions

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/kevindurb/focus-timer/internal/store"
)

// Service errors mapped by the HTTP layer.
var (
	ErrInvalidDuration = errors.New("duration is outside the allowed range")
	ErrConflict        = errors.New("an active session already exists")
	ErrEnded           = errors.New("session has already ended")
	ErrNotFound        = errors.New("session not found")
)

// Config holds the duration bounds and the time zone used for daily totals.
type Config struct {
	DefaultDuration time.Duration
	MinDuration     time.Duration
	MaxDuration     time.Duration
	Location        *time.Location
}

// StartRequest is the input for starting a session. DurationS of zero selects
// the configured default.
type StartRequest struct {
	TaskID    string
	TaskTitle string
	Note      string
	DurationS int64
	Replace   bool
}

// Service implements session lifecycle and the expiry sweeper.
type Service struct {
	st         *store.Store
	cfg        Config
	hub        *Hub
	now        func() time.Time
	onComplete func(context.Context, store.Session)
	logger     *slog.Logger
}

// Option customizes a Service.
type Option func(*Service)

// WithClock overrides the time source (tests use a fake clock).
func WithClock(now func() time.Time) Option {
	return func(s *Service) { s.now = now }
}

// WithHub injects the event hub.
func WithHub(h *Hub) Option {
	return func(s *Service) { s.hub = h }
}

// WithLogger injects the logger.
func WithLogger(l *slog.Logger) Option {
	return func(s *Service) { s.logger = l }
}

// WithCompletionHook registers the side effects that must run exactly once for
// each session the sweeper finalizes as completed (push and write-back).
func WithCompletionHook(fn func(context.Context, store.Session)) Option {
	return func(s *Service) { s.onComplete = fn }
}

// New builds a session service.
func New(st *store.Store, cfg Config, opts ...Option) *Service {
	if cfg.Location == nil {
		cfg.Location = time.UTC
	}
	s := &Service{
		st:     st,
		cfg:    cfg,
		hub:    NewHub(),
		now:    time.Now,
		logger: slog.Default(),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Hub returns the service's event hub.
func (s *Service) Hub() *Hub { return s.hub }

// ServerNow is the authoritative current time in Unix seconds.
func (s *Service) ServerNow() int64 { return s.now().Unix() }

// Start creates an active session, optionally replacing (abandoning) the
// current one.
func (s *Service) Start(ctx context.Context, userID int64, req StartRequest) (store.Session, error) {
	planned := req.DurationS
	if planned == 0 {
		planned = int64(s.cfg.DefaultDuration.Seconds())
	}
	if planned < int64(s.cfg.MinDuration.Seconds()) || planned > int64(s.cfg.MaxDuration.Seconds()) {
		return store.Session{}, ErrInvalidDuration
	}

	now := s.now().Unix()
	if req.Replace {
		if active, err := s.st.ActiveSession(ctx, userID); err == nil {
			ended, claimed, err := s.st.FinalizeSession(ctx, userID, active.ID, now, "abandoned")
			if err != nil {
				return store.Session{}, err
			}
			if claimed {
				s.publish("session.ended", userID, ended)
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return store.Session{}, err
		}
	}

	sess, err := s.st.CreateSession(ctx, store.Session{
		UserID:    userID,
		TaskID:    req.TaskID,
		TaskTitle: req.TaskTitle,
		Note:      req.Note,
		StartedAt: now,
		PlannedS:  planned,
	})
	if err != nil {
		if errors.Is(err, store.ErrActiveSession) {
			return store.Session{}, ErrConflict
		}
		return store.Session{}, err
	}
	s.publish("session.started", userID, sess)
	return sess, nil
}

// Extend adds an accepted amount of time to an active session.
func (s *Service) Extend(ctx context.Context, userID, id, additionalS int64) (store.Session, error) {
	if additionalS < int64(s.cfg.MinDuration.Seconds()) || additionalS > int64(s.cfg.MaxDuration.Seconds()) {
		return store.Session{}, ErrInvalidDuration
	}
	sess, err := s.st.ExtendSession(ctx, userID, id, additionalS)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrSessionEnded):
			return store.Session{}, ErrEnded
		case errors.Is(err, store.ErrNotFound):
			return store.Session{}, ErrNotFound
		}
		return store.Session{}, err
	}
	s.publish("session.extended", userID, sess)
	return sess, nil
}

// Abandon finalizes an active session early as abandoned.
func (s *Service) Abandon(ctx context.Context, userID, id int64) (store.Session, error) {
	sess, claimed, err := s.st.FinalizeSession(ctx, userID, id, s.now().Unix(), "abandoned")
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.Session{}, ErrNotFound
		}
		return store.Session{}, err
	}
	if !claimed {
		return store.Session{}, ErrEnded
	}
	s.publish("session.ended", userID, sess)
	return sess, nil
}

// ActiveSession returns the user's active session, or nil.
func (s *Service) ActiveSession(ctx context.Context, userID int64) (*store.Session, error) {
	sess, err := s.st.ActiveSession(ctx, userID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &sess, nil
}

// SweepOnce finalizes every session whose end instant has passed. Each
// transition is claimed conditionally in the database, so overlapping ticks or
// concurrent processes produce one outcome and one completion hook.
func (s *Service) SweepOnce(ctx context.Context) (int, error) {
	overdue, err := s.st.OverdueSessions(ctx, s.now().Unix())
	if err != nil {
		return 0, err
	}
	completed := 0
	for _, sess := range overdue {
		final, claimed, err := s.st.FinalizeSession(ctx, sess.UserID, sess.ID, sess.EndsAt(), "completed")
		if err != nil {
			s.logger.Error("failed to finalize overdue session", "session_id", sess.ID, "error", err)
			continue
		}
		if !claimed {
			continue
		}
		completed++
		s.publish("session.ended", final.UserID, final)
		if s.onComplete != nil {
			s.onComplete(ctx, final)
		}
	}
	return completed, nil
}

// RunSweeper recovers overdue sessions immediately, then sweeps every interval
// until the context is cancelled.
func (s *Service) RunSweeper(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	s.sweep(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.sweep(ctx)
		}
	}
}

func (s *Service) sweep(ctx context.Context) {
	if _, err := s.SweepOnce(ctx); err != nil {
		s.logger.Error("sweeper tick failed", "error", err)
	}
}

func (s *Service) publish(eventType string, userID int64, sess store.Session) {
	if s.hub == nil {
		return
	}
	view := NewView(sess)
	s.hub.Publish(userID, Event{
		Type:      eventType,
		ServerNow: s.now().Unix(),
		Session:   &view,
	})
}
