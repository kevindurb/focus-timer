package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/kevindurb/focus-timer/internal/sessions"
	"github.com/kevindurb/focus-timer/internal/store"
)

func TestEveryProtectedRouteRequiresAuthentication(t *testing.T) {
	e := newTestEnv(t)
	routes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/"},
		{http.MethodGet, "/api/state"},
		{http.MethodGet, "/api/history"},
		{http.MethodGet, "/api/events"},
		{http.MethodGet, "/api/tasks"},
		{http.MethodGet, "/api/push/public-key"},
		{http.MethodGet, "/todoist/connect"},
		{http.MethodPost, "/api/sessions"},
		{http.MethodPost, "/api/sessions/1/extend"},
		{http.MethodPost, "/api/sessions/1/abandon"},
		{http.MethodPost, "/todoist/disconnect"},
		{http.MethodPost, "/api/push/subscribe"},
		{http.MethodDelete, "/api/push/subscribe"},
	}
	for _, route := range routes {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			resp := e.do(route.method, route.path, nil, nil)
			if strings.HasPrefix(route.path, "/api/") {
				if resp.StatusCode != http.StatusUnauthorized {
					t.Fatalf("status = %d, want 401", resp.StatusCode)
				}
				body := readBody(t, resp)
				if !strings.Contains(body, "authentication required") {
					t.Errorf("body = %q", body)
				}
				return
			}
			if resp.StatusCode != http.StatusFound {
				t.Fatalf("status = %d, want 302", resp.StatusCode)
			}
			if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, "/auth/login?return_to=") {
				t.Errorf("redirect = %q", loc)
			}
		})
	}
}

func TestPublicRoutesNeedNoAuthentication(t *testing.T) {
	e := newTestEnv(t)
	for _, path := range []string{"/healthz", "/static/app.js", "/sw.js", "/manifest.webmanifest", "/icons/icon.svg"} {
		resp := e.do(http.MethodGet, path, nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s status = %d, want 200", path, resp.StatusCode)
		}
		resp.Body.Close()
	}
	resp := e.do(http.MethodGet, "/healthz", nil, nil)
	var health map[string]string
	readJSON(t, resp, &health)
	if health["status"] != "ok" || health["version"] != "test" {
		t.Errorf("health = %v", health)
	}
}

func TestStateStartExtendAbandonHistory(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()

	resp := e.do(http.MethodGet, "/api/state", &e.user, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("state status = %d (%s)", resp.StatusCode, readBody(t, resp))
	}
	var state struct {
		ServerNow int64 `json:"server_now"`
		User      struct {
			Email string `json:"email"`
		} `json:"user"`
		Session *sessions.View `json:"session"`
		Todoist struct {
			Connected bool `json:"connected"`
		} `json:"todoist"`
	}
	readJSON(t, resp, &state)
	if state.ServerNow != e.clock.Now().Unix() || state.User.Email != "alice@example.com" {
		t.Errorf("state = %+v", state)
	}
	if state.Session != nil || state.Todoist.Connected {
		t.Errorf("initial state = %+v", state)
	}

	startBody := map[string]any{
		"task_id": "task-1", "task_title": "Write the report", "note": "deep work", "duration_s": 600,
	}
	resp = e.do(http.MethodPost, "/api/sessions", &e.user, startBody)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("start status = %d (%s)", resp.StatusCode, readBody(t, resp))
	}
	var started sessions.View
	readJSON(t, resp, &started)
	if started.ID == 0 || started.PlannedS != 600 || started.EndsAt != started.StartedAt+600 || !started.Active {
		t.Fatalf("started = %+v", started)
	}
	if started.TaskTitle != "Write the report" || started.Note != "deep work" {
		t.Errorf("snapshot = %+v", started)
	}

	resp = e.do(http.MethodPost, "/api/sessions", &e.user, startBody)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("conflict status = %d, want 409", resp.StatusCode)
	}
	resp.Body.Close()

	replaceBody := map[string]any{"task_title": "Replacement", "duration_s": 900, "replace": true}
	resp = e.do(http.MethodPost, "/api/sessions", &e.user, replaceBody)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("replace status = %d (%s)", resp.StatusCode, readBody(t, resp))
	}
	var replaced sessions.View
	readJSON(t, resp, &replaced)
	if replaced.PlannedS != 900 {
		t.Errorf("replacement = %+v", replaced)
	}

	resp = e.do(http.MethodPost, "/api/sessions/"+itoa(started.ID)+"/extend", &e.user, map[string]any{"additional_s": 300})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("extend replaced status = %d, want 409", resp.StatusCode)
	}
	resp.Body.Close()

	resp = e.do(http.MethodPost, "/api/sessions/"+itoa(replaced.ID)+"/extend", &e.user, map[string]any{"additional_s": 300})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("extend status = %d (%s)", resp.StatusCode, readBody(t, resp))
	}
	var extended sessions.View
	readJSON(t, resp, &extended)
	if extended.PlannedS != 1200 {
		t.Errorf("extended = %+v", extended)
	}

	resp = e.do(http.MethodPost, "/api/sessions/"+itoa(replaced.ID)+"/extend", &e.user, map[string]any{"additional_s": 5})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("short extend status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	resp = e.do(http.MethodPost, "/api/sessions/"+itoa(replaced.ID)+"/abandon", &e.user, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("abandon status = %d (%s)", resp.StatusCode, readBody(t, resp))
	}
	var abandoned sessions.View
	readJSON(t, resp, &abandoned)
	if abandoned.Outcome != "abandoned" || abandoned.Active {
		t.Errorf("abandoned = %+v", abandoned)
	}

	resp = e.do(http.MethodPost, "/api/sessions/"+itoa(replaced.ID)+"/abandon", &e.user, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("second abandon status = %d, want 409", resp.StatusCode)
	}
	resp.Body.Close()

	resp = e.do(http.MethodPost, "/api/sessions", &e.user, map[string]any{"duration_s": 5})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid duration status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	resp = e.do(http.MethodPost, "/api/sessions", &e.user, "not-an-object")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad json status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// A completed session adds to daily totals; abandoned sessions do not.
	completed, err := e.st.CreateSession(ctx, store.Session{UserID: e.user.ID, TaskTitle: "Done", StartedAt: 1_700_000_000, PlannedS: 600})
	if err != nil {
		t.Fatal(err)
	}
	if _, claimed, err := e.st.FinalizeSession(ctx, e.user.ID, completed.ID, 1_700_000_600, "completed"); err != nil || !claimed {
		t.Fatalf("finalize: %v %v", err, claimed)
	}

	resp = e.do(http.MethodGet, "/api/history?limit=10", &e.user, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("history status = %d", resp.StatusCode)
	}
	var history sessions.History
	readJSON(t, resp, &history)
	if len(history.Sessions) != 3 {
		t.Fatalf("history sessions = %d, want 3", len(history.Sessions))
	}
	if len(history.DailyTotals) != 1 || history.DailyTotals[0].Seconds != 600 {
		t.Errorf("daily totals = %+v", history.DailyTotals)
	}

	// Another account's session id is reported as absent.
	otherSession, err := e.st.CreateSession(ctx, store.Session{UserID: e.other.ID, TaskTitle: "Bob", StartedAt: 1_700_000_000, PlannedS: 600})
	if err != nil {
		t.Fatal(err)
	}
	resp = e.do(http.MethodPost, "/api/sessions/"+itoa(otherSession.ID)+"/abandon", &e.user, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-user abandon status = %d, want 404", resp.StatusCode)
	}
	resp.Body.Close()
	resp = e.do(http.MethodPost, "/api/sessions/not-a-number/extend", &e.user, map[string]any{"additional_s": 60})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("malformed id status = %d, want 404", resp.StatusCode)
	}
	resp.Body.Close()

	resp = e.do(http.MethodGet, "/api/history?limit=nope", &e.user, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad limit status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestStateReflectsActiveSession(t *testing.T) {
	e := newTestEnv(t)
	resp := e.do(http.MethodPost, "/api/sessions", &e.user, map[string]any{"task_title": "Live", "duration_s": 600})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("start: %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = e.do(http.MethodGet, "/api/state", &e.user, nil)
	var state struct {
		ServerNow int64          `json:"server_now"`
		Session   *sessions.View `json:"session"`
	}
	readJSON(t, resp, &state)
	if state.Session == nil || state.Session.TaskTitle != "Live" || state.Session.EndsAt != state.Session.StartedAt+600 {
		t.Fatalf("state = %+v", state)
	}
	if state.ServerNow < state.Session.StartedAt {
		t.Errorf("server_now = %d", state.ServerNow)
	}
}

func itoa(n int64) string {
	raw, _ := json.Marshal(n)
	return string(raw)
}
