package httpapi

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/kevindurb/focus-timer/internal/auth"
	"github.com/kevindurb/focus-timer/internal/sessions"
)

func (s *Server) handleStartSession(w http.ResponseWriter, r *http.Request) {
	uid, _ := auth.UserID(r.Context())
	var body struct {
		TaskID    string `json:"task_id"`
		TaskTitle string `json:"task_title"`
		Note      string `json:"note"`
		DurationS int64  `json:"duration_s"`
		Replace   bool   `json:"replace"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	sess, err := s.sessions.Start(r.Context(), uid, sessions.StartRequest{
		TaskID:    strings.TrimSpace(body.TaskID),
		TaskTitle: strings.TrimSpace(body.TaskTitle),
		Note:      strings.TrimSpace(body.Note),
		DurationS: body.DurationS,
		Replace:   body.Replace,
	})
	if err != nil {
		s.mapSessionError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, sessions.NewView(sess))
}

func (s *Server) handleExtendSession(w http.ResponseWriter, r *http.Request) {
	uid, _ := auth.UserID(r.Context())
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		AdditionalS int64 `json:"additional_s"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	sess, err := s.sessions.Extend(r.Context(), uid, id, body.AdditionalS)
	if err != nil {
		s.mapSessionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sessions.NewView(sess))
}

func (s *Server) handleAbandonSession(w http.ResponseWriter, r *http.Request) {
	uid, _ := auth.UserID(r.Context())
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	sess, err := s.sessions.Abandon(r.Context(), uid, id)
	if err != nil {
		s.mapSessionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sessions.NewView(sess))
}

// pathID parses the {id} path segment, answering 404 for a malformed id so a
// caller cannot distinguish it from another account's session.
func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusNotFound, "session not found")
		return 0, false
	}
	return id, true
}
