package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// User is a local account provisioned from an OIDC identity.
type User struct {
	ID        int64
	Issuer    string
	Subject   string
	Email     string
	CreatedAt int64
}

// UpsertUser creates an account keyed by (issuer, subject) or updates the
// display email on an existing one. Email changes never create a new account.
func (s *Store) UpsertUser(ctx context.Context, issuer, subject, email string, now int64) (User, error) {
	row := s.db.QueryRowContext(ctx, `
		INSERT INTO users (issuer, subject, email, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (issuer, subject) DO UPDATE SET email = excluded.email
		RETURNING id, issuer, subject, email, created_at`,
		issuer, subject, email, now)
	return scanUser(row)
}

func scanUser(row interface{ Scan(...any) error }) (User, error) {
	var u User
	if err := row.Scan(&u.ID, &u.Issuer, &u.Subject, &u.Email, &u.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return User{}, ErrNotFound
		}
		return User{}, fmt.Errorf("scan user: %w", err)
	}
	return u, nil
}

// UserByID loads one account.
func (s *Store) UserByID(ctx context.Context, id int64) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx,
		`SELECT id, issuer, subject, email, created_at FROM users WHERE id = ?`, id))
}
