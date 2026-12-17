package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/kevindurb/focus-timer/internal/store"
)

var (
	rsaOnce sync.Once
	rsaKey  *rsa.PrivateKey
	rsaErr  error
)

func testRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	rsaOnce.Do(func() {
		rsaKey, rsaErr = rsa.GenerateKey(rand.Reader, 2048)
	})
	if rsaErr != nil {
		t.Fatalf("generate RSA key: %v", rsaErr)
	}
	return rsaKey
}

type fakeOIDC struct {
	t           *testing.T
	server      *httptest.Server
	clientID    string
	nonce       string
	subject     string
	email       string
	groups      []string
	audience    string
	endSession  bool
	discoveryOK bool
}

func newFakeOIDC(t *testing.T) *fakeOIDC {
	t.Helper()
	f := &fakeOIDC{
		t:           t,
		clientID:    "test-client",
		subject:     "subject-1",
		email:       "user@example.com",
		groups:      []string{"focus-users"},
		audience:    "test-client",
		discoveryOK: true,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		if !f.discoveryOK {
			http.NotFound(w, r)
			return
		}
		doc := map[string]any{
			"issuer":                 f.server.URL,
			"authorization_endpoint": f.server.URL + "/authorize",
			"token_endpoint":         f.server.URL + "/token",
			"jwks_uri":               f.server.URL + "/keys",
		}
		if f.endSession {
			doc["end_session_endpoint"] = f.server.URL + "/end-session"
		}
		json.NewEncoder(w).Encode(doc)
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		key := testRSAKey(t)
		jwks := map[string]any{"keys": []map[string]string{{
			"kty": "RSA",
			"kid": "test-key",
			"use": "sig",
			"alg": "RS256",
			"n":   base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}}
		json.NewEncoder(w).Encode(jwks)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		key := testRSAKey(t)
		now := time.Now()
		claims := jwt.MapClaims{
			"iss":    f.server.URL,
			"aud":    f.audience,
			"iat":    now.Unix(),
			"exp":    now.Add(5 * time.Minute).Unix(),
			"sub":    f.subject,
			"email":  f.email,
			"nonce":  f.nonce,
			"groups": f.groups,
		}
		token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
		token.Header["kid"] = "test-key"
		signed, err := token.SignedString(key)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"access_token": "access-token",
			"token_type":   "Bearer",
			"id_token":     signed,
		})
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeOIDC) authConfig() Config {
	return Config{
		Issuer:        f.server.URL,
		ClientID:      f.clientID,
		ClientSecret:  "oidc-secret",
		RedirectURL:   "https://app.example.com/auth/callback",
		SessionSecret: []byte("test-session-secret"),
		PublicURL:     "https://app.example.com",
	}
}

func newTestAuth(t *testing.T, f *fakeOIDC, mutate func(*Config)) (*Auth, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "auth.db"), []byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := f.authConfig()
	if mutate != nil {
		mutate(&cfg)
	}
	a, err := New(context.Background(), cfg, st)
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	return a, st
}

func findCookie(resp *http.Response, name string) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func callbackRequest(t *testing.T, state, nonce, verifier, code string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?state="+url.QueryEscape(state)+"&code="+url.QueryEscape(code), nil)
	req.AddCookie(&http.Cookie{Name: stateCookieName, Value: state})
	req.AddCookie(&http.Cookie{Name: nonceCookieName, Value: nonce})
	req.AddCookie(&http.Cookie{Name: pkceCookieName, Value: verifier})
	return req
}

func TestNewDiscoveryAndStartupFailure(t *testing.T) {
	f := newFakeOIDC(t)
	a, _ := newTestAuth(t, f, nil)
	if a.Provider() == nil {
		t.Fatal("provider not initialized")
	}
	if a.oauth2.Endpoint.AuthURL != f.server.URL+"/authorize" {
		t.Errorf("auth endpoint = %q", a.oauth2.Endpoint.AuthURL)
	}

	f.discoveryOK = false
	st, err := store.Open(filepath.Join(t.TempDir(), "auth.db"), []byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := New(context.Background(), f.authConfig(), st); err == nil {
		t.Fatal("New succeeded with failed discovery, want error")
	}
}

func TestLoginRedirectsWithStateNonceAndPKCE(t *testing.T) {
	f := newFakeOIDC(t)
	a, _ := newTestAuth(t, f, nil)

	req := httptest.NewRequest(http.MethodGet, "/auth/login?return_to=%2Fhistory", nil)
	rec := httptest.NewRecorder()
	a.Login(rec, req)
	resp := rec.Result()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("Location: %v", err)
	}
	q := loc.Query()
	if q.Get("client_id") != f.clientID {
		t.Errorf("client_id = %q", q.Get("client_id"))
	}
	if q.Get("redirect_uri") != "https://app.example.com/auth/callback" {
		t.Errorf("redirect_uri = %q", q.Get("redirect_uri"))
	}
	if q.Get("response_type") != "code" {
		t.Errorf("response_type = %q", q.Get("response_type"))
	}
	if !strings.Contains(q.Get("scope"), "openid") {
		t.Errorf("scope = %q", q.Get("scope"))
	}
	if q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" {
		t.Errorf("PKCE params = %q / %q", q.Get("code_challenge"), q.Get("code_challenge_method"))
	}
	state := findCookie(resp, stateCookieName)
	nonce := findCookie(resp, nonceCookieName)
	verifier := findCookie(resp, pkceCookieName)
	if state == nil || nonce == nil || verifier == nil {
		t.Fatalf("transient cookies missing: %v", resp.Cookies())
	}
	if q.Get("state") != state.Value {
		t.Errorf("state param %q != cookie %q", q.Get("state"), state.Value)
	}
	if q.Get("nonce") != nonce.Value {
		t.Errorf("nonce param %q != cookie %q", q.Get("nonce"), nonce.Value)
	}
	for _, c := range []*http.Cookie{state, nonce, verifier} {
		if !c.HttpOnly || !c.Secure || c.Path != "/auth" || c.SameSite != http.SameSiteLaxMode || c.MaxAge != 600 {
			t.Errorf("cookie %s attributes = %+v", c.Name, c)
		}
	}
	if ret := findCookie(resp, returnCookieName); ret == nil || ret.Value != "/history" {
		t.Errorf("return_to cookie = %+v", ret)
	}
}

func TestLoginRejectsOpenRedirectTargets(t *testing.T) {
	f := newFakeOIDC(t)
	a, _ := newTestAuth(t, f, nil)
	for _, target := range []string{"https://evil.example.com", "//evil.example.com", "\\\\evil", "relative"} {
		req := httptest.NewRequest(http.MethodGet, "/auth/login?return_to="+url.QueryEscape(target), nil)
		rec := httptest.NewRecorder()
		a.Login(rec, req)
		if c := findCookie(rec.Result(), returnCookieName); c != nil {
			t.Errorf("return_to %q was stored as %q", target, c.Value)
		}
	}
}

func TestCallbackSuccessProvisionsAndUpdatesAccount(t *testing.T) {
	f := newFakeOIDC(t)
	a, st := newTestAuth(t, f, nil)
	ctx := context.Background()

	const state, nonce, verifier = "state-abc", "nonce-abc", "verifier-abc"
	f.nonce = nonce
	rec := httptest.NewRecorder()
	a.Callback(rec, callbackRequest(t, state, nonce, verifier, "code-1"))
	resp := rec.Result()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d (%s), want 302", resp.StatusCode, rec.Body.String())
	}
	if loc := resp.Header.Get("Location"); loc != "/" {
		t.Errorf("redirect = %q, want /", loc)
	}
	session := findCookie(resp, SessionCookieName)
	if session == nil || session.Value == "" {
		t.Fatalf("session cookie missing: %v", resp.Cookies())
	}
	if !session.HttpOnly || !session.Secure || session.Path != "/" || session.SameSite != http.SameSiteLaxMode {
		t.Errorf("session cookie attributes = %+v", session)
	}
	userID, ok := a.parseSession(session.Value, time.Now())
	if !ok {
		t.Fatal("session cookie did not verify")
	}
	user, err := st.UserByID(ctx, userID)
	if err != nil {
		t.Fatalf("UserByID: %v", err)
	}
	if user.Subject != f.subject || user.Email != f.email || user.Issuer != f.server.URL {
		t.Errorf("provisioned user = %+v", user)
	}

	// Same identity, new email: same account, updated display email.
	f.email = "renamed@example.com"
	rec2 := httptest.NewRecorder()
	a.Callback(rec2, callbackRequest(t, "state-2", nonce, verifier, "code-2"))
	resp2 := rec2.Result()
	if resp2.StatusCode != http.StatusFound {
		t.Fatalf("second login status = %d (%s)", resp2.StatusCode, rec2.Body.String())
	}
	session2 := findCookie(resp2, SessionCookieName)
	userID2, ok := a.parseSession(session2.Value, time.Now())
	if !ok || userID2 != userID {
		t.Fatalf("second login user = %d (ok %v), want %d", userID2, ok, userID)
	}
	updated, err := st.UserByID(ctx, userID)
	if err != nil {
		t.Fatalf("UserByID: %v", err)
	}
	if updated.Email != "renamed@example.com" {
		t.Errorf("email after change = %q", updated.Email)
	}
}

func TestCallbackRejectsStateMismatch(t *testing.T) {
	f := newFakeOIDC(t)
	a, st := newTestAuth(t, f, nil)
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?state=wrong&code=code", nil)
	req.AddCookie(&http.Cookie{Name: stateCookieName, Value: "right-state"})
	req.AddCookie(&http.Cookie{Name: nonceCookieName, Value: "n"})
	req.AddCookie(&http.Cookie{Name: pkceCookieName, Value: "v"})
	rec := httptest.NewRecorder()
	a.Callback(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if c := findCookie(rec.Result(), SessionCookieName); c != nil {
		t.Fatal("session cookie set despite state mismatch")
	}
	_ = st
}

func TestCallbackRejectsInvalidIDToken(t *testing.T) {
	f := newFakeOIDC(t)
	a, _ := newTestAuth(t, f, nil)

	t.Run("nonce mismatch", func(t *testing.T) {
		f.nonce = "provider-nonce"
		rec := httptest.NewRecorder()
		a.Callback(rec, callbackRequest(t, "s1", "cookie-nonce", "v", "code"))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})
	t.Run("audience mismatch", func(t *testing.T) {
		f.nonce = "n"
		f.audience = "some-other-client"
		rec := httptest.NewRecorder()
		a.Callback(rec, callbackRequest(t, "s2", "n", "v", "code"))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
		f.audience = f.clientID
	})
}

func TestCallbackDeniesNonMember(t *testing.T) {
	f := newFakeOIDC(t)
	a, st := newTestAuth(t, f, func(c *Config) {
		c.AllowedGroup = "focus-users"
	})
	f.nonce = "n"
	f.groups = []string{"some-other-group"}
	rec := httptest.NewRecorder()
	a.Callback(rec, callbackRequest(t, "s", "n", "v", "code"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d (%s), want 403", rec.Code, rec.Body.String())
	}
	if c := findCookie(rec.Result(), SessionCookieName); c != nil {
		t.Fatal("session cookie set for denied user")
	}
	var count int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Errorf("denied login created %d accounts", count)
	}
}

func TestAllowedEmailRestriction(t *testing.T) {
	f := newFakeOIDC(t)
	a, _ := newTestAuth(t, f, func(c *Config) {
		c.AllowedEmails = []string{"boss@example.com"}
	})
	f.nonce = "n"
	f.email = "someone@example.com"
	rec := httptest.NewRecorder()
	a.Callback(rec, callbackRequest(t, "s", "n", "v", "code"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}

	f.email = "BOSS@example.com"
	rec = httptest.NewRecorder()
	a.Callback(rec, callbackRequest(t, "s2", "n", "v", "code"))
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302", rec.Code)
	}
}

func TestSessionCookieSigning(t *testing.T) {
	f := newFakeOIDC(t)
	a, _ := newTestAuth(t, f, nil)
	now := time.Unix(1_700_000_000, 0)

	value := a.signSession(42, now)
	if id, ok := a.parseSession(value, now); !ok || id != 42 {
		t.Fatalf("parse = %d/%v", id, ok)
	}
	tampered := value[:len(value)-1] + string(flipChar(value[len(value)-1]))
	if _, ok := a.parseSession(tampered, now); ok {
		t.Fatal("tampered cookie verified")
	}
	if _, ok := a.parseSession(value, now.Add(sessionTTL+time.Second)); ok {
		t.Fatal("expired cookie verified")
	}
	other, _ := newTestAuth(t, f, func(c *Config) { c.SessionSecret = []byte("another-secret") })
	if _, ok := other.parseSession(value, now); ok {
		t.Fatal("cookie verified under a different secret")
	}
}

func flipChar(b byte) byte {
	if b == 'A' {
		return 'B'
	}
	return 'A'
}

func TestSameOriginMiddleware(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	cases := []struct {
		name    string
		method  string
		headers map[string]string
		want    int
	}{
		{"same-origin fetch", http.MethodPost, map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusOK},
		{"cross-site fetch", http.MethodPost, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"foreign origin", http.MethodPost, map[string]string{"Origin": "https://evil.example.com"}, http.StatusForbidden},
		{"matching origin", http.MethodPost, map[string]string{"Origin": "http://example.com"}, http.StatusOK},
		{"read is unrestricted", http.MethodGet, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "http://example.com/api/sessions", nil)
			req.Host = "example.com"
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			SameOrigin(next).ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

func TestRequireAuth(t *testing.T) {
	f := newFakeOIDC(t)
	a, _ := newTestAuth(t, f, nil)
	handler := a.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := UserID(r.Context())
		if !ok || id != 7 {
			t.Errorf("context user = %d/%v", id, ok)
		}
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("api status = %d, want 401", rec.Code)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/history", nil))
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "/auth/login?return_to=") {
		t.Fatalf("page status/location = %d %q", rec.Code, rec.Header().Get("Location"))
	}

	req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: a.signSession(7, time.Now())})
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authenticated status = %d", rec.Code)
	}
}

func TestLogout(t *testing.T) {
	f := newFakeOIDC(t)
	a, _ := newTestAuth(t, f, nil)

	req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	rec := httptest.NewRecorder()
	a.Logout(rec, req)
	resp := rec.Result()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("logout = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if c := findCookie(resp, SessionCookieName); c == nil || c.MaxAge >= 0 {
		t.Fatalf("session cookie not cleared: %+v", c)
	}

	f.endSession = true
	a2, _ := newTestAuth(t, f, nil)
	rec = httptest.NewRecorder()
	a2.Logout(rec, req)
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("Location: %v", err)
	}
	if !strings.HasSuffix(loc.Path, "/end-session") {
		t.Fatalf("logout redirect = %q, want provider end-session", loc.String())
	}
	q := loc.Query()
	if q.Get("client_id") != f.clientID || q.Get("post_logout_redirect_uri") != "https://app.example.com" {
		t.Errorf("end-session params = %v", q)
	}
}
