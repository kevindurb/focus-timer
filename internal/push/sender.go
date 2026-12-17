// Package push validates VAPID keys, fans notifications out to every
// subscription of an account, and prunes dead endpoints.
package push

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/kevindurb/focus-timer/internal/store"
)

// Config holds the VAPID key pair and contact subject.
type Config struct {
	PublicKey  string
	PrivateKey string
	Subject    string
}

// Notification is the minimal push payload: task title, duration, and a link.
type Notification struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	URL   string `json:"url"`
}

// Sender fans notifications out to an account's devices.
type Sender struct {
	cfg    Config
	st     *store.Store
	client *http.Client
	logger *slog.Logger
}

// Option customizes a Sender.
type Option func(*Sender)

// WithHTTPClient injects the HTTP client used for push requests.
func WithHTTPClient(c *http.Client) Option { return func(s *Sender) { s.client = c } }

// WithLogger injects the logger.
func WithLogger(l *slog.Logger) Option { return func(s *Sender) { s.logger = l } }

// New validates the VAPID key pair and builds a sender. An invalid pair is a
// fatal startup error.
func New(cfg Config, st *store.Store, opts ...Option) (*Sender, error) {
	if err := ValidateKeys(cfg); err != nil {
		return nil, err
	}
	s := &Sender{
		cfg:    cfg,
		st:     st,
		client: &http.Client{Timeout: 15 * time.Second},
		logger: slog.Default(),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s, nil
}

// PublicKey returns the configured VAPID public key for clients.
func (s *Sender) PublicKey() string { return s.cfg.PublicKey }

// ValidateKeys checks the key pair's encoding, lengths, and correspondence.
func ValidateKeys(cfg Config) error {
	pub, err := decodeKey(cfg.PublicKey)
	if err != nil {
		return fmt.Errorf("VAPID_PUBLIC_KEY must be base64-encoded: %w", err)
	}
	priv, err := decodeKey(cfg.PrivateKey)
	if err != nil {
		return fmt.Errorf("VAPID_PRIVATE_KEY must be base64-encoded: %w", err)
	}
	if len(pub) != 65 || pub[0] != 4 {
		return fmt.Errorf("VAPID_PUBLIC_KEY must be an uncompressed P-256 point (65 bytes)")
	}
	if len(priv) != 32 {
		return fmt.Errorf("VAPID_PRIVATE_KEY must be a 32-byte P-256 scalar")
	}
	d := new(big.Int).SetBytes(priv)
	x, y := elliptic.P256().ScalarBaseMult(d.FillBytes(make([]byte, 32)))
	derived := elliptic.Marshal(elliptic.P256(), x, y)
	if !equal(derived, pub) {
		return fmt.Errorf("VAPID key pair does not match")
	}
	return nil
}

func decodeKey(raw string) ([]byte, error) {
	if b, err := base64.URLEncoding.DecodeString(raw); err == nil {
		return b, nil
	}
	return base64.RawURLEncoding.DecodeString(raw)
}

func equal(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// SendToUser attempts one delivery to every subscription of the account. Dead
// endpoints (404/410) are deleted; other failures are logged and not retried
// here so a push outage can never block session finalization.
func (s *Sender) SendToUser(ctx context.Context, userID int64, n Notification) error {
	subs, err := s.st.ListSubscriptions(ctx, userID)
	if err != nil {
		return err
	}
	if len(subs) == 0 {
		return nil
	}
	payload, err := json.Marshal(n)
	if err != nil {
		return err
	}
	for _, sub := range subs {
		resp, err := webpush.SendNotificationWithContext(ctx, payload, &webpush.Subscription{
			Endpoint: sub.Endpoint,
			Keys:     webpush.Keys{P256dh: sub.P256DH, Auth: sub.Auth},
		}, &webpush.Options{
			HTTPClient:      s.client,
			Subscriber:      s.cfg.Subject,
			VAPIDPublicKey:  s.cfg.PublicKey,
			VAPIDPrivateKey: s.cfg.PrivateKey,
			TTL:             60,
		})
		if err != nil {
			s.logger.Warn("push delivery failed", "user_id", userID, "endpoint", sub.Endpoint, "error", err)
			continue
		}
		resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
			if err := s.st.DeleteSubscriptionByEndpoint(ctx, sub.Endpoint); err != nil {
				s.logger.Error("failed to prune dead subscription", "error", err)
			}
		case resp.StatusCode < 200 || resp.StatusCode >= 300:
			s.logger.Warn("push service rejected notification", "user_id", userID, "status", resp.StatusCode)
		}
	}
	return nil
}

// GenerateKeys is a helper for operators and tests; it returns base64url keys.
func GenerateKeys() (publicKey, privateKey string, err error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	derived := elliptic.Marshal(elliptic.P256(), priv.X, priv.Y)
	return base64.RawURLEncoding.EncodeToString(derived),
		base64.RawURLEncoding.EncodeToString(priv.D.FillBytes(make([]byte, 32))),
		nil
}
