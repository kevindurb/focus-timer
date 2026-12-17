package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Session is one focus session. EndedAt is nil while the session is active.
type Session struct {
	ID                int64
	UserID            int64
	TaskID            string
	TaskTitle         string
	Note              string
	StartedAt         int64
	PlannedS          int64
	EndedAt           *int64
	Outcome           string
	WritebackState    string
	WritebackAttempts int
	WritebackNextAt   *int64
}

// Active reports whether the session has not been finalized.
func (s Session) Active() bool { return s.EndedAt == nil }

// EndsAt is the server-computed expiry instant.
func (s Session) EndsAt() int64 { return s.StartedAt + s.PlannedS }

// ActualS is the focused duration in seconds; it is meaningful only for a
// finalized session.
func (s Session) ActualS() int64 {
	if s.EndedAt == nil {
		return 0
	}
	d := *s.EndedAt - s.StartedAt
	if d < 0 {
		return 0
	}
	return d
}

const sessionColumns = `id, user_id, task_id, task_title, note, started_at, planned_s,
	ended_at, outcome, writeback_state, writeback_attempts, writeback_next_at`

func scanSession(row interface{ Scan(...any) error }) (Session, error) {
	var (
		s       Session
		endedAt sql.NullInt64
		outcome sql.NullString
		nextAt  sql.NullInt64
	)
	if err := row.Scan(&s.ID, &s.UserID, &s.TaskID, &s.TaskTitle, &s.Note, &s.StartedAt,
		&s.PlannedS, &endedAt, &outcome, &s.WritebackState, &s.WritebackAttempts, &nextAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Session{}, ErrNotFound
		}
		return Session{}, fmt.Errorf("scan session: %w", err)
	}
	if endedAt.Valid {
		s.EndedAt = &endedAt.Int64
	}
	if outcome.Valid {
		s.Outcome = outcome.String
	}
	if nextAt.Valid {
		s.WritebackNextAt = &nextAt.Int64
	}
	return s, nil
}

// CreateSession inserts an active session. A database-level partial unique
// index guarantees one active session per user; a violation maps to
// ErrActiveSession.
func (s *Store) CreateSession(ctx context.Context, in Session) (Session, error) {
	row := s.db.QueryRowContext(ctx, `
		INSERT INTO sessions (user_id, task_id, task_title, note, started_at, planned_s, writeback_state)
		VALUES (?, ?, ?, ?, ?, ?, 'none')
		RETURNING `+sessionColumns,
		in.UserID, in.TaskID, in.TaskTitle, in.Note, in.StartedAt, in.PlannedS)
	sess, err := scanSession(row)
	if err != nil {
		if isUniqueViolation(err) {
			return Session{}, ErrActiveSession
		}
		return Session{}, err
	}
	return sess, nil
}

// ActiveSession returns the user's active session or ErrNotFound.
func (s *Store) ActiveSession(ctx context.Context, userID int64) (Session, error) {
	return scanSession(s.db.QueryRowContext(ctx, `
		SELECT `+sessionColumns+` FROM sessions
		WHERE user_id = ? AND ended_at IS NULL`, userID))
}

// SessionByID loads a session scoped to its owner; another user's id is
// reported as ErrNotFound.
func (s *Store) SessionByID(ctx context.Context, userID, id int64) (Session, error) {
	return scanSession(s.db.QueryRowContext(ctx, `
		SELECT `+sessionColumns+` FROM sessions
		WHERE id = ? AND user_id = ?`, id, userID))
}

// ExtendSession adds seconds to an active session, atomically. It reports
// ErrSessionEnded when the session is no longer active and ErrNotFound when the
// id does not belong to the user.
func (s *Store) ExtendSession(ctx context.Context, userID, id, additionalS int64) (Session, error) {
	sess, err := scanSession(s.db.QueryRowContext(ctx, `
		UPDATE sessions SET planned_s = planned_s + ?
		WHERE id = ? AND user_id = ? AND ended_at IS NULL
		RETURNING `+sessionColumns, additionalS, id, userID))
	if err == nil {
		return sess, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return Session{}, err
	}
	if _, lookupErr := s.SessionByID(ctx, userID, id); lookupErr != nil {
		return Session{}, lookupErr
	}
	return Session{}, ErrSessionEnded
}

// FinalizeSession conditionally closes an active session. The returned bool is
// true only for the caller that performed the transition, so completion side
// effects run exactly once even with concurrent finalizers. On a lost race the
// already-finalized session is returned with false.
func (s *Store) FinalizeSession(ctx context.Context, userID, id, now int64, outcome string) (Session, bool, error) {
	sess, err := scanSession(s.db.QueryRowContext(ctx, `
		UPDATE sessions SET
			ended_at = ?,
			outcome = ?,
			writeback_state = CASE
				WHEN ? = 'completed' AND task_id <> '' THEN 'pending'
				ELSE 'none'
			END,
			writeback_next_at = NULL
		WHERE id = ? AND user_id = ? AND ended_at IS NULL
		RETURNING `+sessionColumns, now, outcome, outcome, id, userID))
	if err == nil {
		return sess, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return Session{}, false, err
	}
	existing, lookupErr := s.SessionByID(ctx, userID, id)
	if lookupErr != nil {
		return Session{}, false, lookupErr
	}
	return existing, false, nil
}

// ListSessions returns the owner's sessions newest first.
func (s *Store) ListSessions(ctx context.Context, userID int64, limit int) ([]Session, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+sessionColumns+` FROM sessions
		WHERE user_id = ? ORDER BY started_at DESC, id DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// OverdueSessions returns active sessions whose end instant has passed.
func (s *Store) OverdueSessions(ctx context.Context, now int64) ([]Session, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+sessionColumns+` FROM sessions
		WHERE ended_at IS NULL AND started_at + planned_s <= ?
		ORDER BY started_at`, now)
	if err != nil {
		return nil, fmt.Errorf("find overdue sessions: %w", err)
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// ClaimPendingWriteback atomically moves one due pending write-back to
// 'sending' and returns it. Sessions whose account is disconnected are skipped
// so a failed credential never spins the worker.
func (s *Store) ClaimPendingWriteback(ctx context.Context, now int64) (*Session, error) {
	sess, err := scanSession(s.db.QueryRowContext(ctx, `
		UPDATE sessions SET
			writeback_state = 'sending',
			writeback_attempts = writeback_attempts + 1
		WHERE id = (
			SELECT se.id FROM sessions se
			JOIN todoist_accounts ta ON ta.user_id = se.user_id
			WHERE se.writeback_state = 'pending'
			  AND (se.writeback_next_at IS NULL OR se.writeback_next_at <= ?)
			  AND ta.disconnected_at IS NULL
			ORDER BY se.ended_at, se.id
			LIMIT 1
		)
		RETURNING `+sessionColumns, now))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &sess, nil
}

// MarkWritebackDone records a successfully delivered comment.
func (s *Store) MarkWritebackDone(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET writeback_state = 'done', writeback_next_at = NULL WHERE id = ?`, id)
	return err
}

// RetryWritebackLater returns a claimed session to pending with a next attempt
// time, or immediately when nextAt is nil.
func (s *Store) RetryWritebackLater(ctx context.Context, id int64, nextAt *int64) error {
	var err error
	if nextAt == nil {
		_, err = s.db.ExecContext(ctx,
			`UPDATE sessions SET writeback_state = 'pending', writeback_next_at = NULL WHERE id = ?`, id)
	} else {
		_, err = s.db.ExecContext(ctx,
			`UPDATE sessions SET writeback_state = 'pending', writeback_next_at = ? WHERE id = ?`, *nextAt, id)
	}
	return err
}

func isUniqueViolation(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") || strings.Contains(msg, "constraint failed: UNIQUE")
}
