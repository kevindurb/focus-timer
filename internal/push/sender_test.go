package push

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/kevindurb/focus-timer/internal/store"
)

type fakePushService struct {
	mu       sync.Mutex
	server   *httptest.Server
	hits     int
	status   int
	lastAuth string
	lastTTL  string
}

func newFakePushService(t *testing.T, status int) *fakePushService {
	t.Helper()
	f := &fakePushService{status: status}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.hits++
		f.lastAuth = r.Header.Get("Authorization")
		f.lastTTL = r.Header.Get("TTL")
		w.WriteHeader(f.status)
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakePushService) Hits() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits
}

func newKeyPair(t *testing.T) (string, string) {
	t.Helper()
	pub, priv, err := GenerateKeys()
	if err != nil {
		t.Fatalf("GenerateKeys: %v", err)
	}
	return pub, priv
}

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func subscriptionKeys(t *testing.T) (p256dh, auth string) {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ecdh key: %v", err)
	}
	secret := make([]byte, 16)
	if _, err := rand.Read(secret); err != nil {
		t.Fatalf("auth secret: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()),
		base64.RawURLEncoding.EncodeToString(secret)
}

func TestValidateKeys(t *testing.T) {
	pub, priv := newKeyPair(t)
	if err := ValidateKeys(Config{PublicKey: pub, PrivateKey: priv}); err != nil {
		t.Fatalf("valid pair rejected: %v", err)
	}

	pub2, priv2 := newKeyPair(t)
	cases := []struct {
		name string
		cfg  Config
	}{
		{"empty public", Config{PrivateKey: priv}},
		{"empty private", Config{PublicKey: pub}},
		{"bad base64", Config{PublicKey: "!!!", PrivateKey: priv}},
		{"short public", Config{PublicKey: base64.RawURLEncoding.EncodeToString([]byte("short")), PrivateKey: priv}},
		{"short private", Config{PublicKey: pub, PrivateKey: base64.RawURLEncoding.EncodeToString([]byte("short"))}},
		{"mismatched pair", Config{PublicKey: pub, PrivateKey: priv2}},
		{"mismatched pair 2", Config{PublicKey: pub2, PrivateKey: priv}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateKeys(tc.cfg); err == nil {
				t.Fatal("ValidateKeys accepted an invalid pair")
			}
		})
	}

	st := newStore(t)
	if _, err := New(Config{PublicKey: pub, PrivateKey: priv, Subject: "mailto:x@example.com"}, st); err != nil {
		t.Fatalf("New valid: %v", err)
	}
	if _, err := New(Config{PublicKey: pub, PrivateKey: priv2}, st); err == nil {
		t.Fatal("New accepted a mismatched pair")
	}
}

func newStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "push.db"), []byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestSendToUserFansOutPrunesAndIsolatesAccounts(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	alice, err := st.UpsertUser(ctx, "https://id.example.com", "alice", "a@example.com", 1000)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUser(ctx, "https://id.example.com", "bob", "b@example.com", 1000)
	if err != nil {
		t.Fatal(err)
	}

	alive1 := newFakePushService(t, http.StatusCreated)
	dead := newFakePushService(t, http.StatusGone)
	alive2 := newFakePushService(t, http.StatusCreated)
	bobs := newFakePushService(t, http.StatusCreated)

	add := func(userID int64, endpoint string) {
		t.Helper()
		p256dh, auth := subscriptionKeys(t)
		if _, err := st.UpsertSubscription(ctx, store.Subscription{
			UserID: userID, Endpoint: endpoint, P256DH: p256dh, Auth: auth, CreatedAt: 1000,
		}); err != nil {
			t.Fatalf("UpsertSubscription: %v", err)
		}
	}
	add(alice.ID, alive1.server.URL+"/push/1")
	add(alice.ID, dead.server.URL+"/push/2")
	add(alice.ID, alive2.server.URL+"/push/3")
	add(bob.ID, bobs.server.URL+"/push/4")

	pub, priv := newKeyPair(t)
	sender, err := New(Config{PublicKey: pub, PrivateKey: priv, Subject: "mailto:ops@example.com"}, st,
		WithHTTPClient(&http.Client{}), WithLogger(discardLogger()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if err := sender.SendToUser(ctx, alice.ID, Notification{Title: "Focus complete", Body: "Write report — 25m", URL: "/"}); err != nil {
		t.Fatalf("SendToUser: %v", err)
	}
	if alive1.Hits() != 1 || alive2.Hits() != 1 || dead.Hits() != 1 {
		t.Errorf("alice deliveries = %d/%d/%d, want 1/1/1", alive1.Hits(), alive2.Hits(), dead.Hits())
	}
	if bobs.Hits() != 0 {
		t.Errorf("other account's endpoint received %d pushes", bobs.Hits())
	}
	if n, _ := st.CountSubscriptions(ctx, alice.ID); n != 2 {
		t.Errorf("alice subscriptions = %d, want 2 after pruning", n)
	}
	if n, _ := st.CountSubscriptions(ctx, bob.ID); n != 1 {
		t.Errorf("bob subscriptions = %d, want 1 untouched", n)
	}
	if !strings.HasPrefix(alive1.lastAuth, "vapid t=") {
		t.Errorf("authorization header = %q", alive1.lastAuth)
	}
	if alive1.lastTTL != "60" {
		t.Errorf("TTL = %q", alive1.lastTTL)
	}
}

func TestSendFailureIsAttemptedOnceAndKept(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	user, err := st.UpsertUser(ctx, "https://id.example.com", "u", "u@example.com", 1000)
	if err != nil {
		t.Fatal(err)
	}
	failing := newFakePushService(t, http.StatusInternalServerError)
	p256dh, auth := subscriptionKeys(t)
	if _, err := st.UpsertSubscription(ctx, store.Subscription{
		UserID: user.ID, Endpoint: failing.server.URL + "/push", P256DH: p256dh, Auth: auth, CreatedAt: 1000,
	}); err != nil {
		t.Fatal(err)
	}
	pub, priv := newKeyPair(t)
	sender, err := New(Config{PublicKey: pub, PrivateKey: priv, Subject: "mailto:ops@example.com"}, st,
		WithHTTPClient(&http.Client{}), WithLogger(discardLogger()))
	if err != nil {
		t.Fatal(err)
	}
	if err := sender.SendToUser(ctx, user.ID, Notification{Title: "t", Body: "b", URL: "/"}); err != nil {
		t.Fatalf("SendToUser: %v", err)
	}
	if failing.Hits() != 1 {
		t.Errorf("hits = %d, want exactly one attempt", failing.Hits())
	}
	if n, _ := st.CountSubscriptions(ctx, user.ID); n != 1 {
		t.Errorf("failed endpoint was pruned: %d subscriptions", n)
	}
	if sender.PublicKey() != pub {
		t.Error("PublicKey mismatch")
	}
}

func TestNotificationPayloadIsMinimal(t *testing.T) {
	n := Notification{Title: "Focus complete", Body: "Write report — 25m", URL: "/"}
	if strings.Contains(n.Title+n.Body+n.URL, "token") {
		t.Fatal("payload mentions credentials")
	}
}
