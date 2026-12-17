package httpapi

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/kevindurb/focus-timer/internal/auth"
)

// handleEvents streams the current snapshot followed by session transitions
// and keep-alive pings. Slow clients are dropped by the hub and resynchronize
// when EventSource reconnects.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	uid, _ := auth.UserID(r.Context())
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	ch, cancel := s.sessions.Hub().Subscribe(uid)
	defer cancel()

	active, err := s.sessions.ActiveSession(r.Context(), uid)
	if err != nil {
		s.logger.Error("sse snapshot failed", "error", err)
		writeSSE(w, "error", map[string]string{"error": "internal error"})
		flusher.Flush()
		return
	}
	writeSSE(w, "snapshot", s.sessions.State(active))
	flusher.Flush()

	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, open := <-ch:
			if !open {
				writeSSE(w, "end", map[string]string{"reason": "server shutting down"})
				flusher.Flush()
				return
			}
			writeSSE(w, ev.Type, ev)
			flusher.Flush()
		case <-ping.C:
			writeSSE(w, "ping", map[string]int64{"server_now": s.sessions.ServerNow()})
			flusher.Flush()
		}
	}
}

// writeSSE writes one named event. Marshalling failures are impossible for the
// payload types used here; the fallback keeps the stream well-formed.
func writeSSE(w http.ResponseWriter, event string, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		raw = []byte(`{}`)
	}
	w.Write([]byte("event: " + event + "\n"))
	w.Write([]byte("data: "))
	w.Write(raw)
	w.Write([]byte("\n\n"))
}
