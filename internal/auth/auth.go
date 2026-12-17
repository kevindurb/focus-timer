// Package auth implements OIDC login, signed session cookies, and the
// middleware that guards every authenticated route.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/kevindurb/focus-timer/internal/store"
)

// Cookie names. The transient cookies are scoped to /auth so they are never
// sent to application routes.
const (
	SessionCookieName = "focus_session"
	stateCookieName   = "focus_oidc_state"
	nonceCookieName   = "focus_oidc_nonce"
	pkceCookieName    = "focus_oidc_pkce"
	returnCookieName  = "focus_oidc_return"

	sessionTTL   = 7 * 24 * time.Hour
	transientTTL = 10 * time.Minute
)

// Config is the auth-specific configuration.
type Config struct {
	Issuer        string
	ClientID      string
	ClientSecret  string
	RedirectURL   string
	AllowedGroup  string
	AllowedEmails []string
	SessionSecret []byte
	PublicURL     string
}

// Auth owns the OIDC provider, the cookie codec, and the login handlers.
type Auth struct {
	cfg                Config
	provider           *oidc.Provider
	verifier           *oidc.IDTokenVerifier
	oauth2             *oauth2.Config
	endSessionEndpoint string
	store              *store.Store
	now                func() time.Time
}

// New performs OIDC discovery at startup. A failure is fatal to the caller.
func New(ctx context.Context, cfg Config, st *store.Store) (*Auth, error) {
	if len(cfg.SessionSecret) == 0 {
		return nil, fmt.Errorf("session secret is required")
	}
	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("OIDC discovery for %s failed: %w", cfg.Issuer, err)
	}
	a := &Auth{
		cfg:      cfg,
		provider: provider,
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
		oauth2: &oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			RedirectURL:  cfg.RedirectURL,
			Endpoint:     provider.Endpoint(),
			Scopes:       []string{oidc.ScopeOpenID, "profile", "email"},
		},
		store: st,
		now:   time.Now,
	}
	var discovery struct {
		EndSessionEndpoint string `json:"end_session_endpoint"`
	}
	if err := provider.Claims(&discovery); err == nil {
		a.endSessionEndpoint = discovery.EndSessionEndpoint
	}
	return a, nil
}

// Provider exposes the discovered provider (used by tests and diagnostics).
func (a *Auth) Provider() *oidc.Provider { return a.provider }

// Login sets transient state/nonce/PKCE cookies and redirects to the provider.
func (a *Auth) Login(w http.ResponseWriter, r *http.Request) {
	state := randomToken()
	nonce := randomToken()
	verifier := randomToken()
	returnTo := safeReturnTo(r.URL.Query().Get("return_to"))

	a.setTransientCookie(w, stateCookieName, state)
	a.setTransientCookie(w, nonceCookieName, nonce)
	a.setTransientCookie(w, pkceCookieName, verifier)
	if returnTo != "/" {
		a.setTransientCookie(w, returnCookieName, returnTo)
	}

	authURL := a.oauth2.AuthCodeURL(state,
		oidc.Nonce(nonce),
		oauth2.S256ChallengeOption(verifier),
	)
	http.Redirect(w, r, authURL, http.StatusFound)
}

// Callback validates the authorization response, provisions the account, and
// establishes the application session.
func (a *Auth) Callback(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	state, err := r.Cookie(stateCookieName)
	if err != nil || state.Value == "" {
		http.Error(w, "authentication failed: missing login state", http.StatusBadRequest)
		return
	}
	if subtle.ConstantTimeCompare([]byte(state.Value), []byte(query.Get("state"))) != 1 {
		http.Error(w, "authentication failed: state mismatch", http.StatusBadRequest)
		return
	}
	if providerErr := query.Get("error"); providerErr != "" {
		http.Error(w, "authentication failed: provider returned "+providerErr, http.StatusUnauthorized)
		return
	}
	nonceCookie, err := r.Cookie(nonceCookieName)
	if err != nil || nonceCookie.Value == "" {
		http.Error(w, "authentication failed: missing nonce", http.StatusBadRequest)
		return
	}
	pkceCookie, err := r.Cookie(pkceCookieName)
	if err != nil || pkceCookie.Value == "" {
		http.Error(w, "authentication failed: missing PKCE verifier", http.StatusBadRequest)
		return
	}
	code := query.Get("code")
	if code == "" {
		http.Error(w, "authentication failed: missing authorization code", http.StatusBadRequest)
		return
	}

	token, err := a.oauth2.Exchange(r.Context(), code, oauth2.VerifierOption(pkceCookie.Value))
	if err != nil {
		http.Error(w, "authentication failed: code exchange failed", http.StatusUnauthorized)
		return
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		http.Error(w, "authentication failed: token response has no ID token", http.StatusUnauthorized)
		return
	}
	idToken, err := a.verifier.Verify(r.Context(), rawIDToken)
	if err != nil {
		http.Error(w, "authentication failed: invalid ID token", http.StatusUnauthorized)
		return
	}
	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(nonceCookie.Value)) != 1 {
		http.Error(w, "authentication failed: nonce mismatch", http.StatusUnauthorized)
		return
	}

	var claims idClaims
	if err := idToken.Claims(&claims); err != nil {
		http.Error(w, "authentication failed: unreadable claims", http.StatusUnauthorized)
		return
	}
	if !a.permitted(claims) {
		http.Error(w, "access is not permitted", http.StatusForbidden)
		return
	}

	user, err := a.store.UpsertUser(r.Context(), idToken.Issuer, idToken.Subject, claims.Email, a.now().Unix())
	if err != nil {
		http.Error(w, "authentication failed: could not provision account", http.StatusInternalServerError)
		return
	}

	http.SetCookie(w, a.sessionCookie(a.signSession(user.ID, a.now()), int(sessionTTL.Seconds())))
	a.clearTransientCookies(w)

	returnTo := "/"
	if c, err := r.Cookie(returnCookieName); err == nil {
		returnTo = safeReturnTo(c.Value)
	}
	http.Redirect(w, r, returnTo, http.StatusFound)
}

type idClaims struct {
	Email  string   `json:"email"`
	Groups []string `json:"groups"`
	Group  string   `json:"group"`
	Roles  []string `json:"roles"`
}

// permitted applies the optional group and email restrictions. When neither is
// configured, every authenticated identity is admitted.
func (a *Auth) permitted(claims idClaims) bool {
	if a.cfg.AllowedGroup != "" {
		found := claims.Group == a.cfg.AllowedGroup
		for _, g := range claims.Groups {
			if g == a.cfg.AllowedGroup {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if len(a.cfg.AllowedEmails) > 0 {
		found := false
		for _, allowed := range a.cfg.AllowedEmails {
			if strings.EqualFold(allowed, claims.Email) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// Logout clears the local session and, when the provider advertises an
// end-session endpoint, redirects the browser there.
func (a *Auth) Logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, a.sessionCookie("", -1))
	if a.endSessionEndpoint == "" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	target, err := url.Parse(a.endSessionEndpoint)
	if err != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	q := target.Query()
	q.Set("client_id", a.cfg.ClientID)
	if a.cfg.PublicURL != "" {
		q.Set("post_logout_redirect_uri", strings.TrimRight(a.cfg.PublicURL, "/"))
	}
	target.RawQuery = q.Encode()
	http.Redirect(w, r, target.String(), http.StatusSeeOther)
}

// SessionFromRequest returns the authenticated user id when the session cookie
// verifies and has not expired.
func (a *Auth) SessionFromRequest(r *http.Request) (int64, bool) {
	c, err := r.Cookie(SessionCookieName)
	if err != nil || c.Value == "" {
		return 0, false
	}
	return a.parseSession(c.Value, a.now())
}

func (a *Auth) setTransientCookie(w http.ResponseWriter, name, value string) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/auth",
		MaxAge:   int(transientTTL.Seconds()),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (a *Auth) clearTransientCookies(w http.ResponseWriter) {
	for _, name := range []string{stateCookieName, nonceCookieName, pkceCookieName, returnCookieName} {
		http.SetCookie(w, &http.Cookie{
			Name:     name,
			Value:    "",
			Path:     "/auth",
			MaxAge:   -1,
			HttpOnly: true,
			Secure:   true,
			SameSite: http.SameSiteLaxMode,
		})
	}
}

func (a *Auth) sessionCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     SessionCookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	}
}

func randomToken() string {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

// safeReturnTo only allows local absolute paths, preventing open redirects.
func safeReturnTo(raw string) string {
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.HasPrefix(raw, "/\\") {
		return "/"
	}
	u, err := url.Parse(raw)
	if err != nil || u.IsAbs() || u.Host != "" {
		return "/"
	}
	return raw
}
