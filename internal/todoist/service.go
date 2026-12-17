// Package todoist implements the Todoist OAuth connection, the REST task
// client, and the write-back worker.
package todoist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/kevindurb/focus-timer/internal/store"
)

// Errors surfaced to handlers.
var (
	ErrDisconnected = errors.New("todoist account is not connected")
	ErrProvider     = errors.New("todoist provider error")
)

const (
	defaultAPIBase   = "https://api.todoist.com"
	defaultOAuthBase = "https://todoist.com"
	scope            = "data:read_write"

	// listPageLimit is the provider's maximum page size. listMaxPages bounds
	// how far a paginated read follows next_cursor: 20 pages of 200 objects.
	listPageLimit = 200
	listMaxPages  = 20
)

// paginated is Todoist API v1's cursor-paginated list envelope.
type paginated[T any] struct {
	Results    []T     `json:"results"`
	NextCursor *string `json:"next_cursor"`
}

// Config is the Todoist client configuration.
type Config struct {
	ClientID     string
	ClientSecret string
	RedirectURL  string
	Filter       string
	APIBaseURL   string
	OAuthBaseURL string
}

// Task is one open Todoist task.
type Task struct {
	ID          string        `json:"id"`
	Content     string        `json:"content"`
	Description string        `json:"description"`
	ProjectID   string        `json:"project_id"`
	Duration    *TaskDuration `json:"duration"`
}

// commentView is the subset of a Todoist comment needed for duplicate
// detection.
type commentView struct {
	Content string `json:"content"`
}

// TaskDuration is Todoist's planned duration.
type TaskDuration struct {
	Amount int    `json:"amount"`
	Unit   string `json:"unit"`
}

// DurationSeconds converts a planned duration to seconds; tasks without a
// duration report zero.
func (t Task) DurationSeconds() int64 {
	if t.Duration == nil {
		return 0
	}
	switch t.Duration.Unit {
	case "minute":
		return int64(t.Duration.Amount) * 60
	case "day":
		return int64(t.Duration.Amount) * 86400
	default:
		return 0
	}
}

// Service is the Todoist integration.
type Service struct {
	cfg    Config
	st     *store.Store
	client *http.Client
	now    func() time.Time
	logger *slog.Logger
}

// Option customizes a Service.
type Option func(*Service)

// WithHTTPClient injects the HTTP client (fake servers in tests).
func WithHTTPClient(c *http.Client) Option { return func(s *Service) { s.client = c } }

// WithClock overrides the time source.
func WithClock(now func() time.Time) Option { return func(s *Service) { s.now = now } }

// WithLogger injects the logger.
func WithLogger(l *slog.Logger) Option { return func(s *Service) { s.logger = l } }

// New builds the Todoist service. Empty base URLs default to the real API.
func New(cfg Config, st *store.Store, opts ...Option) *Service {
	if cfg.APIBaseURL == "" {
		cfg.APIBaseURL = defaultAPIBase
	}
	if cfg.OAuthBaseURL == "" {
		cfg.OAuthBaseURL = defaultOAuthBase
	}
	if cfg.Filter == "" {
		cfg.Filter = "today | overdue"
	}
	s := &Service{
		cfg:    cfg,
		st:     st,
		client: &http.Client{Timeout: 20 * time.Second},
		now:    time.Now,
		logger: slog.Default(),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// AuthorizeURL builds the provider authorization URL.
func (s *Service) AuthorizeURL(state string) string {
	q := url.Values{}
	q.Set("client_id", s.cfg.ClientID)
	q.Set("scope", scope)
	q.Set("state", state)
	q.Set("redirect_uri", s.cfg.RedirectURL)
	return strings.TrimRight(s.cfg.OAuthBaseURL, "/") + "/oauth/authorize?" + q.Encode()
}

// Connect exchanges an authorization code and stores the token encrypted for
// the account.
func (s *Service) Connect(ctx context.Context, userID int64, code string) error {
	form := url.Values{}
	form.Set("client_id", s.cfg.ClientID)
	form.Set("client_secret", s.cfg.ClientSecret)
	form.Set("code", code)
	form.Set("redirect_uri", s.cfg.RedirectURL)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(s.cfg.OAuthBaseURL, "/")+"/oauth/access_token",
		strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("todoist token exchange: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%w: token exchange returned %d", ErrProvider, resp.StatusCode)
	}
	var tokenResp struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		Scope       string `json:"scope"`
	}
	if err := json.Unmarshal(body, &tokenResp); err != nil {
		return fmt.Errorf("todoist token exchange: %w", err)
	}
	if tokenResp.AccessToken == "" {
		return fmt.Errorf("%w: token response had no access token", ErrProvider)
	}
	tokenScope := tokenResp.Scope
	if tokenScope == "" {
		tokenScope = scope
	}
	return s.st.SaveTodoistToken(ctx, userID, tokenResp.AccessToken, tokenScope, s.now().Unix())
}

// Status reports the account's connection state.
func (s *Service) Status(ctx context.Context, userID int64) (store.TodoistConnection, error) {
	return s.st.TodoistConnection(ctx, userID)
}

// Disconnect marks the account disconnected without touching local sessions.
func (s *Service) Disconnect(ctx context.Context, userID int64) error {
	conn, err := s.st.TodoistConnection(ctx, userID)
	if err != nil {
		return err
	}
	if !conn.Connected {
		return nil
	}
	return s.st.MarkTodoistDisconnected(ctx, userID, s.now().Unix())
}

// Tasks lists the user's open tasks matching the configured filter, or a
// free-text search when query is non-empty.
func (s *Service) Tasks(ctx context.Context, userID int64, query string) ([]Task, error) {
	filter := s.cfg.Filter
	if q := strings.TrimSpace(query); q != "" {
		filter = "search: " + q
	}
	token, err := s.accountToken(ctx, userID)
	if err != nil {
		return nil, err
	}
	// API v1 evaluates filters only through the dedicated filter endpoint; the
	// plain tasks endpoint has no filter or search parameter.
	tasks, err := listAll[Task](s, ctx, userID, token, "/api/v1/tasks/filter",
		url.Values{"query": {filter}}, "tasks")
	if err != nil {
		return nil, err
	}
	if tasks == nil {
		tasks = []Task{}
	}
	return tasks, nil
}

// ProcessPending claims at most one pending write-back and attempts it.
// It returns false when nothing was due.
func (s *Service) ProcessPending(ctx context.Context) (bool, error) {
	sess, err := s.st.ClaimPendingWriteback(ctx, s.now().Unix())
	if err != nil {
		return false, err
	}
	if sess == nil {
		return false, nil
	}
	return true, s.process(ctx, *sess)
}

func (s *Service) process(ctx context.Context, sess store.Session) error {
	token, err := s.st.TodoistToken(ctx, sess.UserID)
	if errors.Is(err, store.ErrNotFound) {
		// Disconnected accounts stay pending until reconnected; the claim query
		// already skips them, so this is a narrow race.
		return s.st.RetryWritebackLater(ctx, sess.ID, nil)
	}
	if err != nil {
		return s.retryLater(ctx, sess, err)
	}

	marker := fmt.Sprintf("[focus-timer #%d]", sess.ID)
	if sess.WritebackAttempts > 1 {
		found, err := s.hasMarkerComment(ctx, sess.UserID, token, sess.TaskID, marker)
		if errors.Is(err, ErrDisconnected) {
			return s.st.RetryWritebackLater(ctx, sess.ID, nil)
		}
		if err != nil {
			return s.retryLater(ctx, sess, err)
		}
		if found {
			return s.st.MarkWritebackDone(ctx, sess.ID)
		}
	}

	comment := buildComment(sess, marker)
	err = s.postComment(ctx, sess.UserID, token, sess.TaskID, comment)
	if errors.Is(err, ErrDisconnected) {
		return s.st.RetryWritebackLater(ctx, sess.ID, nil)
	}
	if err != nil {
		return s.retryLater(ctx, sess, err)
	}
	return s.st.MarkWritebackDone(ctx, sess.ID)
}

// buildComment is the marker-carrying comment posted on the task.
func buildComment(sess store.Session, marker string) string {
	comment := fmt.Sprintf("Focused %s of %s planned.", formatDuration(sess.ActualS()), formatDuration(sess.PlannedS))
	if note := strings.TrimSpace(sess.Note); note != "" {
		comment += " " + note
	}
	return comment + " " + marker
}

func formatDuration(seconds int64) string {
	if seconds <= 0 {
		return "0m"
	}
	if seconds%3600 == 0 {
		return fmt.Sprintf("%dh", seconds/3600)
	}
	if seconds >= 3600 {
		return fmt.Sprintf("%dh %dm", seconds/3600, (seconds%3600)/60)
	}
	if seconds%60 == 0 {
		return fmt.Sprintf("%dm", seconds/60)
	}
	return fmt.Sprintf("%dm %ds", seconds/60, seconds%60)
}

// retryLater returns the session to pending with capped exponential backoff.
func (s *Service) retryLater(ctx context.Context, sess store.Session, cause error) error {
	attempts := sess.WritebackAttempts
	if attempts < 1 {
		attempts = 1
	}
	delay := time.Duration(math.Min(math.Pow(2, float64(attempts-1))*10, 300)) * time.Second
	next := s.now().Add(delay).Unix()
	if err := s.st.RetryWritebackLater(ctx, sess.ID, &next); err != nil {
		return err
	}
	s.logger.Warn("todoist write-back deferred",
		"session_id", sess.ID, "attempt", attempts, "retry_in", delay.String(), "error", cause)
	return cause
}

func (s *Service) hasMarkerComment(ctx context.Context, userID int64, token, taskID, marker string) (bool, error) {
	found := false
	err := walkPages[commentView](s, ctx, userID, token, "/api/v1/comments",
		url.Values{"task_id": {taskID}}, "comments", func(comments []commentView) bool {
			for _, c := range comments {
				if strings.Contains(c.Content, marker) {
					found = true
					return false
				}
			}
			return true
		})
	if err != nil {
		return false, err
	}
	return found, nil
}

func (s *Service) postComment(ctx context.Context, userID int64, token, taskID, content string) error {
	endpoint := strings.TrimRight(s.cfg.APIBaseURL, "/") + "/api/v1/comments"
	body := map[string]string{"task_id": taskID, "content": content}
	var created struct {
		ID string `json:"id"`
	}
	return s.doJSONWithToken(ctx, userID, token, http.MethodPost, endpoint, body, &created)
}

// accountToken returns the account's stored Todoist token, mapping a missing
// token to ErrDisconnected.
func (s *Service) accountToken(ctx context.Context, userID int64) (string, error) {
	token, err := s.st.TodoistToken(ctx, userID)
	if errors.Is(err, store.ErrNotFound) {
		return "", ErrDisconnected
	}
	if err != nil {
		return "", err
	}
	return token, nil
}

// walkPages reads a cursor-paginated v1 list page by page. It calls visit for
// each page and stops when the cursor is exhausted, visit returns false, or
// the page cap is reached. Hitting the cap logs a warning and returns what was
// collected rather than failing the request.
func walkPages[T any](s *Service, ctx context.Context, userID int64, token, path string, values url.Values, resource string, visit func([]T) bool) error {
	base := strings.TrimRight(s.cfg.APIBaseURL, "/") + path
	cursor := ""
	for page := 0; page < listMaxPages; page++ {
		q := make(url.Values, len(values)+2)
		for key, vals := range values {
			q[key] = append([]string(nil), vals...)
		}
		q.Set("limit", strconv.Itoa(listPageLimit))
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var envelope paginated[T]
		if err := s.doJSONWithToken(ctx, userID, token, http.MethodGet, base+"?"+q.Encode(), nil, &envelope); err != nil {
			return err
		}
		if visit != nil && !visit(envelope.Results) {
			return nil
		}
		if envelope.NextCursor == nil || *envelope.NextCursor == "" {
			return nil
		}
		cursor = *envelope.NextCursor
	}
	s.logger.Warn("todoist list truncated at page cap",
		"resource", resource, "pages", listMaxPages, "limit", listPageLimit)
	return nil
}

// listAll collects every page of a cursor-paginated v1 list.
func listAll[T any](s *Service, ctx context.Context, userID int64, token, path string, values url.Values, resource string) ([]T, error) {
	var out []T
	err := walkPages[T](s, ctx, userID, token, path, values, resource, func(page []T) bool {
		out = append(out, page...)
		return true
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) doJSONWithToken(ctx context.Context, userID int64, token, method, endpoint string, body, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = strings.NewReader(string(raw))
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("todoist request: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		s.markDisconnectedForAccount(ctx, userID)
		return ErrDisconnected
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%w: %s returned %d", ErrProvider, endpoint, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("todoist response decode: %w", err)
	}
	return nil
}

// markDisconnectedForAccount is used where the account id is known.
func (s *Service) markDisconnectedForAccount(ctx context.Context, userID int64) {
	if err := s.st.MarkTodoistDisconnected(ctx, userID, s.now().Unix()); err != nil {
		s.logger.Error("failed to mark todoist disconnected", "error", err)
	}
}

// RunWritebackWorker drains due write-backs until the context is cancelled.
// A kick channel may be used to wake it when a session completes.
func (s *Service) RunWritebackWorker(ctx context.Context, interval time.Duration, kick <-chan struct{}) {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-kick:
		}
		for {
			processed, err := s.ProcessPending(ctx)
			if err != nil {
				s.logger.Error("write-back attempt failed", "error", err)
			}
			if !processed || ctx.Err() != nil {
				break
			}
		}
	}
}
