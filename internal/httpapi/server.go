package httpapi

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/kevindurb/focus-timer/internal/auth"
	"github.com/kevindurb/focus-timer/internal/config"
	"github.com/kevindurb/focus-timer/internal/push"
	"github.com/kevindurb/focus-timer/internal/sessions"
	"github.com/kevindurb/focus-timer/internal/store"
	"github.com/kevindurb/focus-timer/internal/todoist"
	"github.com/kevindurb/focus-timer/ui"
)

// Deps are the collaborators the HTTP layer needs.
type Deps struct {
	Config   *config.Config
	Store    *store.Store
	Auth     *auth.Auth
	Sessions *sessions.Service
	Todoist  *todoist.Service
	Push     *push.Sender
	Logger   *slog.Logger
	Version  string
}

// Server owns routing and handlers.
type Server struct {
	cfg      *config.Config
	st       *store.Store
	auth     *auth.Auth
	sessions *sessions.Service
	todoist  *todoist.Service
	push     *push.Sender
	logger   *slog.Logger
	version  string
}

// New builds a server.
func New(d Deps) *Server {
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	version := d.Version
	if version == "" {
		version = "dev"
	}
	return &Server{
		cfg:      d.Config,
		st:       d.Store,
		auth:     d.Auth,
		sessions: d.Sessions,
		todoist:  d.Todoist,
		push:     d.Push,
		logger:   logger,
		version:  version,
	}
}

// Handler returns the complete middleware-wrapped HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.handleHealth)

	mux.HandleFunc("GET /auth/login", s.auth.Login)
	mux.HandleFunc("GET /auth/callback", s.auth.Callback)
	mux.HandleFunc("POST /auth/logout", s.auth.Logout)

	protected := func(pattern string, h http.HandlerFunc) {
		mux.Handle(pattern, s.auth.RequireAuth(h))
	}
	protected("GET /", s.handleIndex)
	protected("GET /api/state", s.handleState)
	protected("GET /api/events", s.handleEvents)
	protected("GET /api/history", s.handleHistory)
	protected("POST /api/sessions", s.handleStartSession)
	protected("POST /api/sessions/{id}/extend", s.handleExtendSession)
	protected("POST /api/sessions/{id}/abandon", s.handleAbandonSession)
	protected("GET /api/tasks", s.handleTasks)
	protected("GET /api/push/public-key", s.handlePushPublicKey)
	protected("POST /api/push/subscribe", s.handlePushSubscribe)
	protected("DELETE /api/push/subscribe", s.handlePushUnsubscribe)
	protected("GET /todoist/connect", s.handleTodoistConnect)
	protected("GET /todoist/callback", s.handleTodoistCallback)
	protected("POST /todoist/disconnect", s.handleTodoistDisconnect)

	// Public PWA assets. The shell itself requires authentication; the assets
	// contain no user data and the service worker must be installable.
	mux.HandleFunc("GET /static/", s.handleStatic)
	mux.HandleFunc("GET /icons/", s.handleIcons)
	mux.HandleFunc("GET /sw.js", s.handleServiceWorker)
	mux.HandleFunc("GET /manifest.webmanifest", s.handleManifest)

	handler := auth.SameOrigin(mux)
	handler = Recover(s.logger, handler)
	return RequestLogger(s.logger, handler)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.st.Ping(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unhealthy"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": s.version})
}

// handleIndex serves the authenticated app shell with the build version
// substituted into cache-busting asset URLs.
func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	raw, err := ui.FS.ReadFile("index.html")
	if err != nil {
		s.logger.Error("embedded index missing", "error", err)
		http.Error(w, "not found", http.StatusInternalServerError)
		return
	}
	raw = bytes.ReplaceAll(raw, []byte("{{VERSION}}"), []byte(s.version))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(raw)
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	s.serveAsset(w, r, strings.TrimPrefix(r.URL.Path, "/static/"), true)
}

func (s *Server) handleIcons(w http.ResponseWriter, r *http.Request) {
	s.serveAsset(w, r, path.Join("icons", strings.TrimPrefix(r.URL.Path, "/icons/")), true)
}

func (s *Server) handleServiceWorker(w http.ResponseWriter, r *http.Request) {
	s.serveAsset(w, r, "sw.js", false)
}

func (s *Server) handleManifest(w http.ResponseWriter, r *http.Request) {
	s.serveAsset(w, r, "manifest.webmanifest", false)
}

func (s *Server) serveAsset(w http.ResponseWriter, r *http.Request, name string, immutable bool) {
	if name == "" || strings.Contains(name, "..") || strings.HasPrefix(name, "/") {
		http.NotFound(w, r)
		return
	}
	raw, err := ui.FS.ReadFile(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if immutable {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	w.Write(raw)
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	uid, _ := auth.UserID(ctx)

	user, err := s.st.UserByID(ctx, uid)
	if err != nil {
		s.logger.Error("load user failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	active, err := s.sessions.ActiveSession(ctx, uid)
	if err != nil {
		s.logger.Error("load active session failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	conn, err := s.todoist.Status(ctx, uid)
	if err != nil {
		s.logger.Error("load todoist status failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	state := s.sessions.State(active)
	defaults := map[string]int64{
		"duration_s": int64(s.cfg.DefaultDuration.Seconds()),
		"min_s":      int64(s.cfg.MinDuration.Seconds()),
		"max_s":      int64(s.cfg.MaxDuration.Seconds()),
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"server_now": state.ServerNow,
		"user":       map[string]string{"email": user.Email},
		"session":    state.Session,
		"defaults":   defaults,
		"todoist": map[string]any{
			"connected":       conn.Connected,
			"connected_at":    conn.ConnectedAt,
			"disconnected_at": conn.DisconnectedAt,
		},
	})
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	uid, _ := auth.UserID(r.Context())
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := parsePositiveInt(raw); err == nil {
			limit = n
		} else {
			writeError(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
	}
	if limit > 200 {
		limit = 200
	}
	history, err := s.sessions.History(r.Context(), uid, limit)
	if err != nil {
		s.logger.Error("history failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, history)
}

func parsePositiveInt(raw string) (int, error) {
	n := 0
	for _, c := range raw {
		if c < '0' || c > '9' {
			return 0, errors.New("not an integer")
		}
		n = n*10 + int(c-'0')
		if n > 100000 {
			return 0, errors.New("too large")
		}
	}
	if n <= 0 {
		return 0, errors.New("not positive")
	}
	return n, nil
}
