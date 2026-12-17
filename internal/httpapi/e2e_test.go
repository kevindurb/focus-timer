package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/kevindurb/focus-timer/internal/auth"
	"github.com/kevindurb/focus-timer/internal/config"
	"github.com/kevindurb/focus-timer/internal/push"
	"github.com/kevindurb/focus-timer/internal/sessions"
	"github.com/kevindurb/focus-timer/internal/store"
	"github.com/kevindurb/focus-timer/internal/todoist"
)

// TestEndToEnd runs the real handler stack against fake OIDC, Todoist, and push
// servers: login, session start, sweeper completion, one write-back comment,
// and one push per subscribed device.
func TestEndToEnd(t *testing.T) {
	clock := &testClock{t: time.Unix(1_700_000_000, 0)}
	ctx := context.Background()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const clientID = "e2e-client"
	const nonceHolder = "pending"
	var mu sync.Mutex
	nonce := nonceHolder

	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(map[string]any{
				"issuer":                 "http://" + r.Host,
				"authorization_endpoint": "http://" + r.Host + "/authorize",
				"token_endpoint":         "http://" + r.Host + "/token",
				"jwks_uri":               "http://" + r.Host + "/keys",
			})
		case "/keys":
			json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
				"kty": "RSA", "kid": "e2e", "use": "sig", "alg": "RS256",
				"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
			}}})
		case "/authorize":
			q := r.URL.Query()
			mu.Lock()
			nonce = q.Get("nonce")
			mu.Unlock()
			target, err := url.Parse(q.Get("redirect_uri"))
			if err != nil {
				http.Error(w, "bad redirect", http.StatusBadRequest)
				return
			}
			qv := target.Query()
			qv.Set("state", q.Get("state"))
			qv.Set("code", "e2e-code")
			target.RawQuery = qv.Encode()
			http.Redirect(w, r, target.String(), http.StatusFound)
		case "/token":
			mu.Lock()
			tokenNonce := nonce
			mu.Unlock()
			now := time.Now()
			token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
				"iss":   "http://" + r.Host,
				"aud":   clientID,
				"iat":   now.Unix(),
				"exp":   now.Add(5 * time.Minute).Unix(),
				"sub":   "e2e-user",
				"email": "e2e@example.com",
				"nonce": tokenNonce,
			})
			token.Header["kid"] = "e2e"
			signed, err := token.SignedString(key)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{
				"access_token": "idp-access-token", "token_type": "Bearer", "id_token": signed,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "e2e.db"), []byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Bind the app listener first so the redirect URL is exact.
	appServer := httptest.NewUnstartedServer(nil)
	port := appServer.Listener.Addr().(*net.TCPAddr).Port
	// TLS keeps the Secure session cookie usable on every Go release (older
	// cookiejar versions do not treat http://localhost as a secure origin).
	appURL := "https://127.0.0.1:" + strconv.Itoa(port)

	authSvc, err := auth.New(ctx, auth.Config{
		Issuer: provider.URL, ClientID: clientID, ClientSecret: "e2e-secret",
		RedirectURL: appURL + "/auth/callback", SessionSecret: []byte("e2e-session-secret"),
		PublicURL: appURL,
	}, st)
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}

	todoAPI := newFakeTodoistAPI(t)
	todoAPI.tasks = []todoist.Task{{
		ID: "task-e2e", Content: "E2E report", Duration: &todoist.TaskDuration{Amount: 15, Unit: "minute"},
	}}
	todoSvc := todoist.New(todoist.Config{
		ClientID: "todo-client", ClientSecret: "todo-secret",
		RedirectURL: appURL + "/todoist/callback", Filter: "today | overdue",
		APIBaseURL: todoAPI.server.URL, OAuthBaseURL: todoAPI.server.URL,
	}, st, todoist.WithClock(clock.Now), todoist.WithHTTPClient(todoAPI.server.Client()),
		todoist.WithLogger(discardLogger()))

	pub, priv, err := push.GenerateKeys()
	if err != nil {
		t.Fatal(err)
	}
	pushSvc, err := push.New(push.Config{PublicKey: pub, PrivateKey: priv, Subject: "mailto:e2e@example.com"}, st,
		push.WithHTTPClient(&http.Client{}), push.WithLogger(discardLogger()))
	if err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		PublicURL: appURL, DefaultDuration: 25 * time.Minute,
		MinDuration: time.Minute, MaxDuration: 8 * time.Hour, Location: time.UTC, TZ: "UTC",
	}
	sessSvc := sessions.New(st, sessions.Config{
		DefaultDuration: cfg.DefaultDuration, MinDuration: cfg.MinDuration,
		MaxDuration: cfg.MaxDuration, Location: cfg.Location,
	}, sessions.WithClock(clock.Now), sessions.WithLogger(discardLogger()),
		sessions.WithCompletionHook(func(ctx context.Context, s store.Session) {
			_ = pushSvc.SendToUser(ctx, s.UserID, push.Notification{
				Title: "Focus complete", Body: fmt.Sprintf("%s — 1 min focused", s.TaskTitle), URL: "/",
			})
			_, _ = todoSvc.ProcessPending(ctx)
		}))

	api := New(Deps{
		Config: cfg, Store: st, Auth: authSvc, Sessions: sessSvc, Todoist: todoSvc,
		Push: pushSvc, Logger: discardLogger(), Version: "e2e",
	})
	appServer.Config.Handler = api.Handler()
	appServer.StartTLS()
	defer appServer.Close()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := appServer.Client()
	client.Jar = jar
	client.Timeout = 10 * time.Second

	// Login: the fake provider completes the authorization redirect, the real
	// callback exchanges the code, and the session cookie is stored.
	login, err := client.Get(appURL + "/auth/login?return_to=%2F")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	loginBody := readBody(t, login)
	if login.StatusCode != http.StatusOK || !strings.Contains(loginBody, "Focus Timer") {
		t.Fatalf("login flow ended with %d: %s", login.StatusCode, loginBody)
	}

	var userID int64
	if err := st.DB().QueryRowContext(ctx, `SELECT id FROM users WHERE subject = 'e2e-user'`).Scan(&userID); err != nil {
		t.Fatalf("provisioned user: %v", err)
	}

	// Two subscribed devices for the same account.
	pushes := []*fakePushEndpoint{
		newFakePushEndpoint(t, http.StatusCreated),
		newFakePushEndpoint(t, http.StatusCreated),
	}
	for i, endpoint := range pushes {
		p256dh, authKey := subscriptionKeys(t)
		body, _ := json.Marshal(map[string]any{
			"endpoint": endpoint.server.URL + "/push/" + string(rune('a'+i)),
			"keys":     map[string]string{"p256dh": p256dh, "auth": authKey},
		})
		resp, err := client.Post(appURL+"/api/push/subscribe", "application/json", strings.NewReader(string(body)))
		if err != nil {
			t.Fatalf("subscribe: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("subscribe status = %d", resp.StatusCode)
		}
	}

	if err := st.SaveTodoistToken(ctx, userID, todoAPI.token, "data:read_write", clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}

	// Start a linked task session through the API.
	startBody, _ := json.Marshal(map[string]any{
		"task_id": "task-e2e", "task_title": "E2E report", "duration_s": 60, "note": "e2e note",
	})
	start, err := client.Post(appURL+"/api/sessions", "application/json", strings.NewReader(string(startBody)))
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	var started sessions.View
	readJSON(t, start, &started)
	if started.ID == 0 || started.TaskTitle != "E2E report" {
		t.Fatalf("started = %+v", started)
	}

	// The sweeper completes it, then write-back and push side effects run once.
	clock.Advance(61 * time.Second)
	n, err := sessSvc.SweepOnce(ctx)
	if err != nil || n != 1 {
		t.Fatalf("SweepOnce = %d, %v", n, err)
	}
	if todoAPI.PostCount() != 1 {
		t.Fatalf("write-back comments = %d, want 1", todoAPI.PostCount())
	}
	wantMarker := "[focus-timer #" + itoa(started.ID) + "]"
	if !strings.Contains(todoAPI.commentPosts[0]["content"], wantMarker) {
		t.Errorf("comment = %q, missing %q", todoAPI.commentPosts[0]["content"], wantMarker)
	}
	for i, endpoint := range pushes {
		if endpoint.Hits() != 1 {
			t.Errorf("device %d pushes = %d, want 1", i, endpoint.Hits())
		}
	}
}
