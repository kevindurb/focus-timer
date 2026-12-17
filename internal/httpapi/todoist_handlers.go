package httpapi

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/kevindurb/focus-timer/internal/auth"
	"github.com/kevindurb/focus-timer/internal/todoist"
)

const todoistStateCookie = "focus_todoist_state"

func (s *Server) handleTodoistConnect(w http.ResponseWriter, r *http.Request) {
	state := randomURLToken()
	http.SetCookie(w, &http.Cookie{
		Name:     todoistStateCookie,
		Value:    state,
		Path:     "/todoist",
		MaxAge:   600,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, s.todoist.AuthorizeURL(state), http.StatusFound)
}

func (s *Server) handleTodoistCallback(w http.ResponseWriter, r *http.Request) {
	uid, _ := auth.UserID(r.Context())
	query := r.URL.Query()

	cookie, err := r.Cookie(todoistStateCookie)
	if err != nil || cookie.Value == "" ||
		subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(query.Get("state"))) != 1 {
		clearTodoistStateCookie(w)
		http.Error(w, "connection was not completed: state mismatch", http.StatusBadRequest)
		return
	}

	if providerErr := query.Get("error"); providerErr != "" {
		clearTodoistStateCookie(w)
		s.logger.Warn("todoist authorization declined", "error", providerErr)
		http.Redirect(w, r, "/?todoist=error", http.StatusSeeOther)
		return
	}
	code := query.Get("code")
	if code == "" {
		clearTodoistStateCookie(w)
		http.Error(w, "connection was not completed: missing authorization code", http.StatusBadRequest)
		return
	}

	if err := s.todoist.Connect(r.Context(), uid, code); err != nil {
		// Never include the provider's response body: it may echo credentials.
		s.logger.Error("todoist connection failed", "error", err)
		clearTodoistStateCookie(w)
		http.Error(w, "could not complete the Todoist connection", http.StatusBadGateway)
		return
	}
	clearTodoistStateCookie(w)
	http.Redirect(w, r, "/?todoist=connected", http.StatusSeeOther)
}

func (s *Server) handleTodoistDisconnect(w http.ResponseWriter, r *http.Request) {
	uid, _ := auth.UserID(r.Context())
	if err := s.todoist.Disconnect(r.Context(), uid); err != nil {
		s.logger.Error("todoist disconnect failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleTasks(w http.ResponseWriter, r *http.Request) {
	uid, _ := auth.UserID(r.Context())
	tasks, err := s.todoist.Tasks(r.Context(), uid, r.URL.Query().Get("q"))
	if errors.Is(err, todoist.ErrDisconnected) {
		writeJSON(w, http.StatusOK, map[string]any{"connected": false, "tasks": []any{}})
		return
	}
	if err != nil {
		s.logger.Error("todoist task listing failed", "error", err)
		writeError(w, http.StatusBadGateway, "could not load Todoist tasks")
		return
	}
	type taskView struct {
		ID          string `json:"id"`
		Content     string `json:"content"`
		Description string `json:"description"`
		ProjectID   string `json:"project_id"`
		DurationS   int64  `json:"duration_s"`
	}
	views := make([]taskView, 0, len(tasks))
	for _, t := range tasks {
		views = append(views, taskView{
			ID:          t.ID,
			Content:     t.Content,
			Description: t.Description,
			ProjectID:   t.ProjectID,
			DurationS:   t.DurationSeconds(),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"connected": true, "tasks": views})
}

func clearTodoistStateCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     todoistStateCookie,
		Value:    "",
		Path:     "/todoist",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

func randomURLToken() string {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

// validEndpoint rejects non-HTTP push endpoints.
func validEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && !strings.HasPrefix(raw, " ")
}
