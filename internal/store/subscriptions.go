package store

import (
	"context"
	"fmt"
)

// Subscription is one browser push endpoint belonging to an account.
type Subscription struct {
	ID        int64
	UserID    int64
	Endpoint  string
	P256DH    string
	Auth      string
	UserAgent string
	CreatedAt int64
}

// UpsertSubscription stores a subscription, idempotently for the same
// endpoint. If the endpoint is already registered, the latest keys and owner
// win (the device is now signed in as that account).
func (s *Store) UpsertSubscription(ctx context.Context, in Subscription) (Subscription, error) {
	var out Subscription
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO push_subscriptions (user_id, endpoint, p256dh, auth, user_agent, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (endpoint) DO UPDATE SET
			user_id = excluded.user_id,
			p256dh = excluded.p256dh,
			auth = excluded.auth,
			user_agent = excluded.user_agent
		RETURNING id, user_id, endpoint, p256dh, auth, user_agent, created_at`,
		in.UserID, in.Endpoint, in.P256DH, in.Auth, in.UserAgent, in.CreatedAt,
	).Scan(&out.ID, &out.UserID, &out.Endpoint, &out.P256DH, &out.Auth, &out.UserAgent, &out.CreatedAt)
	if err != nil {
		return Subscription{}, fmt.Errorf("upsert subscription: %w", err)
	}
	return out, nil
}

// DeleteSubscription removes one endpoint for its owner. Deleting an absent
// subscription is not an error.
func (s *Store) DeleteSubscription(ctx context.Context, userID int64, endpoint string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM push_subscriptions WHERE user_id = ? AND endpoint = ?`, userID, endpoint)
	return err
}

// DeleteSubscriptionByEndpoint prunes an endpoint reported gone by the push
// service.
func (s *Store) DeleteSubscriptionByEndpoint(ctx context.Context, endpoint string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM push_subscriptions WHERE endpoint = ?`, endpoint)
	return err
}

// ListSubscriptions returns every endpoint of one account.
func (s *Store) ListSubscriptions(ctx context.Context, userID int64) ([]Subscription, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, user_id, endpoint, p256dh, auth, user_agent, created_at
		FROM push_subscriptions WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, fmt.Errorf("list subscriptions: %w", err)
	}
	defer rows.Close()
	var out []Subscription
	for rows.Next() {
		var sub Subscription
		if err := rows.Scan(&sub.ID, &sub.UserID, &sub.Endpoint, &sub.P256DH, &sub.Auth, &sub.UserAgent, &sub.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, sub)
	}
	return out, rows.Err()
}

// CountSubscriptions is a convenience for tests and status reporting.
func (s *Store) CountSubscriptions(ctx context.Context, userID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM push_subscriptions WHERE user_id = ?`, userID).Scan(&n)
	return n, err
}
