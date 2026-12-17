package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// TodoistConnection is the client-visible connection status. The token itself
// is never exposed outside the store.
type TodoistConnection struct {
	Connected      bool
	Scope          string
	ConnectedAt    int64
	DisconnectedAt *int64
}

// SaveTodoistToken encrypts and stores a token, marking the account connected.
func (s *Store) SaveTodoistToken(ctx context.Context, userID int64, token, scope string, now int64) error {
	if s.vault == nil {
		return ErrNotConfigured
	}
	enc, err := s.vault.Encrypt([]byte(token))
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO todoist_accounts (user_id, token_enc, scope, connected_at, disconnected_at)
		VALUES (?, ?, ?, ?, NULL)
		ON CONFLICT (user_id) DO UPDATE SET
			token_enc = excluded.token_enc,
			scope = excluded.scope,
			connected_at = excluded.connected_at,
			disconnected_at = NULL`,
		userID, enc, scope, now)
	if err != nil {
		return fmt.Errorf("save todoist token: %w", err)
	}
	return nil
}

// TodoistToken decrypts and returns the connected account's token. A missing
// or disconnected account is ErrNotFound.
func (s *Store) TodoistToken(ctx context.Context, userID int64) (string, error) {
	if s.vault == nil {
		return "", ErrNotConfigured
	}
	var enc []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT token_enc FROM todoist_accounts
		WHERE user_id = ? AND disconnected_at IS NULL`, userID).Scan(&enc)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("load todoist token: %w", err)
	}
	plain, err := s.vault.Decrypt(enc)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// TodoistConnection reports whether the account is connected.
func (s *Store) TodoistConnection(ctx context.Context, userID int64) (TodoistConnection, error) {
	var (
		scope  string
		connAt int64
		discAt sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT scope, connected_at, disconnected_at FROM todoist_accounts WHERE user_id = ?`,
		userID).Scan(&scope, &connAt, &discAt)
	if errors.Is(err, sql.ErrNoRows) {
		return TodoistConnection{}, nil
	}
	if err != nil {
		return TodoistConnection{}, fmt.Errorf("load todoist connection: %w", err)
	}
	c := TodoistConnection{Connected: !discAt.Valid, Scope: scope, ConnectedAt: connAt}
	if discAt.Valid {
		c.DisconnectedAt = &discAt.Int64
	}
	return c, nil
}

// MarkTodoistDisconnected flags the account after a rejected credential. Local
// sessions and history are untouched.
func (s *Store) MarkTodoistDisconnected(ctx context.Context, userID, now int64) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE todoist_accounts SET disconnected_at = ?
		WHERE user_id = ? AND disconnected_at IS NULL`, now, userID)
	return err
}
