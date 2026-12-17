package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/kevindurb/focus-timer/internal/sessions"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v != nil {
		if err := json.NewEncoder(w).Encode(v); err != nil {
			return
		}
	}
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

// decodeJSON reads a size-limited JSON body, writing a 400 itself on failure.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	defer r.Body.Close()
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

// mapSessionError converts service errors to HTTP responses.
func (s *Server) mapSessionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sessions.ErrInvalidDuration):
		writeError(w, http.StatusBadRequest, "duration is outside the allowed range")
	case errors.Is(err, sessions.ErrConflict):
		writeError(w, http.StatusConflict, "an active session already exists")
	case errors.Is(err, sessions.ErrEnded):
		writeError(w, http.StatusConflict, "the session has already ended")
	case errors.Is(err, sessions.ErrNotFound):
		writeError(w, http.StatusNotFound, "session not found")
	default:
		s.logger.Error("session request failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}
