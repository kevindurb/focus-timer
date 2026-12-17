package httpapi

import (
	"bufio"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/kevindurb/focus-timer/internal/sessions"
	"github.com/kevindurb/focus-timer/internal/todoist"
)

func TestSSESnapshotStartEventAndResync(t *testing.T) {
	e := newTestEnv(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.server.URL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(e.cookie(e.user))
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("events request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content type = %q", ct)
	}
	reader := bufio.NewReader(resp.Body)

	name, data := readSSEEvent(t, reader)
	if name != "snapshot" {
		t.Fatalf("first event = %q, want snapshot", name)
	}
	var snapshot sessions.State
	if err := json.Unmarshal(data, &snapshot); err != nil {
		t.Fatalf("snapshot decode: %v", err)
	}
	if snapshot.Session != nil || snapshot.ServerNow == 0 {
		t.Fatalf("snapshot = %+v", snapshot)
	}

	startResp := e.do(http.MethodPost, "/api/sessions", &e.user, map[string]any{"task_title": "Live", "duration_s": 600})
	if startResp.StatusCode != http.StatusCreated {
		t.Fatalf("start = %d", startResp.StatusCode)
	}
	var started sessions.View
	readJSON(t, startResp, &started)

	name, data = readSSEEvent(t, reader)
	if name != "session.started" {
		t.Fatalf("event = %q, want session.started", name)
	}
	var ev sessions.Event
	if err := json.Unmarshal(data, &ev); err != nil {
		t.Fatalf("event decode: %v", err)
	}
	if ev.Session == nil || ev.Session.ID != started.ID || ev.ServerNow == 0 {
		t.Fatalf("event = %+v", ev)
	}

	// Drop the stream and reconnect: the snapshot carries the authoritative
	// session instead of relying on the missed event.
	resp.Body.Close()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel2()
	req2, _ := http.NewRequestWithContext(ctx2, http.MethodGet, e.server.URL+"/api/events", nil)
	req2.AddCookie(e.cookie(e.user))
	resp2, err := e.client.Do(req2)
	if err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	defer resp2.Body.Close()
	name, data = readSSEEvent(t, bufio.NewReader(resp2.Body))
	if name != "snapshot" {
		t.Fatalf("reconnect first event = %q", name)
	}
	var resynced sessions.State
	if err := json.Unmarshal(data, &resynced); err != nil {
		t.Fatal(err)
	}
	if resynced.Session == nil || resynced.Session.ID != started.ID {
		t.Fatalf("resynced snapshot = %+v", resynced)
	}
}

func readSSEEvent(t *testing.T, r *bufio.Reader) (string, []byte) {
	t.Helper()
	var name string
	var data []byte
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("read event: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			if name != "" || data != nil {
				return name, data
			}
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = append(data, []byte(strings.TrimPrefix(line, "data: "))...)
		}
	}
}

func (e *testEnv) noRedirectClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       10 * time.Second,
	}
}

func TestTodoistConnectCallbackTasksAndDisconnect(t *testing.T) {
	e := newTestEnv(t)
	e.todoAPI.tasks = []todoist.Task{{ID: "1", Content: "Plan the day", Duration: &todoist.TaskDuration{Amount: 25, Unit: "minute"}}}
	ctx := context.Background()

	// Before connecting: the picker is told to offer a connection.
	resp := e.do(http.MethodGet, "/api/tasks", &e.user, nil)
	var before struct {
		Connected bool  `json:"connected"`
		Tasks     []any `json:"tasks"`
	}
	readJSON(t, resp, &before)
	if before.Connected || len(before.Tasks) != 0 {
		t.Fatalf("before connect = %+v", before)
	}

	// Connect flow.
	req, _ := http.NewRequest(http.MethodGet, e.server.URL+"/todoist/connect", nil)
	req.AddCookie(e.cookie(e.user))
	connectResp, err := e.noRedirectClient().Do(req)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	connectResp.Body.Close()
	if connectResp.StatusCode != http.StatusFound {
		t.Fatalf("connect status = %d", connectResp.StatusCode)
	}
	loc, err := url.Parse(connectResp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	state := loc.Query().Get("state")
	if state == "" || loc.Query().Get("client_id") != "todoist-client" ||
		loc.Query().Get("redirect_uri") != "https://app.example.com/todoist/callback" {
		t.Fatalf("authorize URL = %s", loc)
	}
	var stateCookie *http.Cookie
	for _, c := range connectResp.Cookies() {
		if c.Name == todoistStateCookie {
			stateCookie = c
		}
	}
	if stateCookie == nil || stateCookie.Value != state || !stateCookie.HttpOnly || !stateCookie.Secure || stateCookie.Path != "/todoist" {
		t.Fatalf("state cookie = %+v", stateCookie)
	}

	// Provider declines: no credential stored, user is told.
	declineReq, _ := http.NewRequest(http.MethodGet, e.server.URL+"/todoist/callback?state="+url.QueryEscape(state)+"&error=access_denied", nil)
	declineReq.AddCookie(e.cookie(e.user))
	declineReq.AddCookie(stateCookie)
	declineResp, _ := e.noRedirectClient().Do(declineReq)
	declineBody := readBody(t, declineResp)
	if declineResp.StatusCode != http.StatusSeeOther || !strings.Contains(declineResp.Header.Get("Location"), "todoist=error") {
		t.Fatalf("decline = %d %q %s", declineResp.StatusCode, declineResp.Header.Get("Location"), declineBody)
	}
	if _, err := e.st.TodoistToken(ctx, e.user.ID); err == nil {
		t.Fatal("declined authorization stored a token")
	}

	// Successful callback.
	cbReq, _ := http.NewRequest(http.MethodGet, e.server.URL+"/todoist/callback?state="+url.QueryEscape(state)+"&code=good-code", nil)
	cbReq.AddCookie(e.cookie(e.user))
	cbReq.AddCookie(stateCookie)
	cbResp, err := e.noRedirectClient().Do(cbReq)
	if err != nil {
		t.Fatalf("callback: %v", err)
	}
	cbBody := readBody(t, cbResp)
	if cbResp.StatusCode != http.StatusSeeOther || !strings.Contains(cbResp.Header.Get("Location"), "todoist=connected") {
		t.Fatalf("callback = %d %q %s", cbResp.StatusCode, cbResp.Header.Get("Location"), cbBody)
	}
	if strings.Contains(cbBody, e.todoAPI.token) {
		t.Fatal("token leaked in callback response")
	}
	token, err := e.st.TodoistToken(ctx, e.user.ID)
	if err != nil || token != e.todoAPI.token {
		t.Fatalf("stored token = %q, %v", token, err)
	}

	// Task list with default filter and with search.
	resp = e.do(http.MethodGet, "/api/tasks", &e.user, nil)
	var after struct {
		Connected bool `json:"connected"`
		Tasks     []struct {
			ID        string `json:"id"`
			Content   string `json:"content"`
			DurationS int64  `json:"duration_s"`
		} `json:"tasks"`
	}
	readJSON(t, resp, &after)
	if !after.Connected || len(after.Tasks) != 1 || after.Tasks[0].DurationS != 1500 {
		t.Fatalf("tasks = %+v", after)
	}
	if e.todoAPI.lastPath != "/api/v1/tasks/filter" {
		t.Errorf("request path = %q", e.todoAPI.lastPath)
	}
	if e.todoAPI.lastQuery != "today | overdue" {
		t.Errorf("filter = %q", e.todoAPI.lastQuery)
	}
	resp = e.do(http.MethodGet, "/api/tasks?q=report", &e.user, nil)
	resp.Body.Close()
	if e.todoAPI.lastQuery != "search: report" {
		t.Errorf("search filter = %q", e.todoAPI.lastQuery)
	}

	// Connection status is reflected in state, without any credential.
	resp = e.do(http.MethodGet, "/api/state", &e.user, nil)
	stateBody := readBody(t, resp)
	if !strings.Contains(stateBody, `"connected":true`) {
		t.Errorf("state = %s", stateBody)
	}
	if strings.Contains(stateBody, e.todoAPI.token) {
		t.Fatal("token leaked in state response")
	}

	// A rejected token disconnects the account.
	e.todoAPI.tasksStatus = http.StatusUnauthorized
	resp = e.do(http.MethodGet, "/api/tasks", &e.user, nil)
	var rejected struct {
		Connected bool `json:"connected"`
	}
	readJSON(t, resp, &rejected)
	if rejected.Connected {
		t.Fatal("401 did not disconnect the account")
	}

	// Reconnect and then disconnect explicitly.
	req2, _ := http.NewRequest(http.MethodGet, e.server.URL+"/todoist/connect", nil)
	req2.AddCookie(e.cookie(e.user))
	reconnect, _ := e.noRedirectClient().Do(req2)
	var reconnectCookie *http.Cookie
	for _, c := range reconnect.Cookies() {
		if c.Name == todoistStateCookie {
			reconnectCookie = c
		}
	}
	reconnect.Body.Close()
	e.todoAPI.tasksStatus = 200
	cbReq2, _ := http.NewRequest(http.MethodGet, e.server.URL+"/todoist/callback?state="+url.QueryEscape(reconnectCookie.Value)+"&code=good-code", nil)
	cbReq2.AddCookie(e.cookie(e.user))
	cbReq2.AddCookie(reconnectCookie)
	cbResp2, _ := e.noRedirectClient().Do(cbReq2)
	cbResp2.Body.Close()

	resp = e.do(http.MethodPost, "/todoist/disconnect", &e.user, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("disconnect status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = e.do(http.MethodGet, "/api/tasks", &e.user, nil)
	var disconnected struct {
		Connected bool `json:"connected"`
	}
	readJSON(t, resp, &disconnected)
	if disconnected.Connected {
		t.Fatal("explicit disconnect left the account connected")
	}
}

func TestTasksEndpointReturnsEveryProviderPage(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	if err := e.st.SaveTodoistToken(ctx, e.user.ID, e.todoAPI.token, "data:read_write", e.clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	e.todoAPI.taskPages = [][]todoist.Task{
		{{ID: "1", Content: "first"}},
		{{ID: "2", Content: "second", Duration: &todoist.TaskDuration{Amount: 10, Unit: "minute"}}},
	}

	resp := e.do(http.MethodGet, "/api/tasks", &e.user, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var out struct {
		Connected bool `json:"connected"`
		Tasks     []struct {
			ID        string `json:"id"`
			DurationS int64  `json:"duration_s"`
		} `json:"tasks"`
	}
	readJSON(t, resp, &out)
	if !out.Connected || len(out.Tasks) != 2 {
		t.Fatalf("tasks = %+v", out)
	}
	if out.Tasks[0].ID != "1" || out.Tasks[1].ID != "2" || out.Tasks[1].DurationS != 600 {
		t.Errorf("tasks = %+v", out.Tasks)
	}
	if e.todoAPI.lastPath != "/api/v1/tasks/filter" {
		t.Errorf("request path = %q", e.todoAPI.lastPath)
	}
}

func TestTodoistCallbackStateMismatchAndExchangeFailure(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()

	mismatch, _ := http.NewRequest(http.MethodGet, e.server.URL+"/todoist/callback?state=wrong&code=good-code", nil)
	mismatch.AddCookie(e.cookie(e.other))
	mismatch.AddCookie(&http.Cookie{Name: todoistStateCookie, Value: "right"})
	mismatchResp, _ := e.noRedirectClient().Do(mismatch)
	body := readBody(t, mismatchResp)
	if mismatchResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("mismatch status = %d (%s)", mismatchResp.StatusCode, body)
	}
	if _, err := e.st.TodoistToken(ctx, e.other.ID); err == nil {
		t.Fatal("state mismatch stored a token")
	}

	fail, _ := http.NewRequest(http.MethodGet, e.server.URL+"/todoist/callback?state=ok&code=bad-code", nil)
	fail.AddCookie(e.cookie(e.other))
	fail.AddCookie(&http.Cookie{Name: todoistStateCookie, Value: "ok"})
	failResp, _ := e.noRedirectClient().Do(fail)
	failBody := readBody(t, failResp)
	if failResp.StatusCode != http.StatusBadGateway {
		t.Fatalf("exchange failure status = %d (%s)", failResp.StatusCode, failBody)
	}
	for _, secret := range []string{e.todoAPI.token, "todoist-client-secret"} {
		if strings.Contains(failBody, secret) {
			t.Fatalf("failure response leaked %q: %s", secret, failBody)
		}
	}
}

func subscriptionKeys(t *testing.T) (p256dh, authKey string) {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	secret := make([]byte, 16)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()),
		base64.RawURLEncoding.EncodeToString(secret)
}

func TestPushHandlers(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	pushEndpoint := newFakePushEndpoint(t, http.StatusCreated)
	endpoint := pushEndpoint.server.URL + "/push/device-1"
	p256dh, authKey := subscriptionKeys(t)

	resp := e.do(http.MethodGet, "/api/push/public-key", &e.user, nil)
	var keyResp struct {
		PublicKey string `json:"public_key"`
	}
	readJSON(t, resp, &keyResp)
	if keyResp.PublicKey != e.pubKey {
		t.Fatalf("public key = %q", keyResp.PublicKey)
	}

	subBody := map[string]any{"endpoint": endpoint, "keys": map[string]string{"p256dh": p256dh, "auth": authKey}}
	resp = e.do(http.MethodPost, "/api/push/subscribe", &e.user, subBody)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("subscribe status = %d (%s)", resp.StatusCode, readBody(t, resp))
	}
	resp.Body.Close()
	resp = e.do(http.MethodPost, "/api/push/subscribe", &e.user, subBody)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("repeat subscribe status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	if n, _ := e.st.CountSubscriptions(ctx, e.user.ID); n != 1 {
		t.Fatalf("subscriptions = %d, want 1", n)
	}

	resp = e.do(http.MethodPost, "/api/push/subscribe", &e.user, map[string]any{"endpoint": "not a url"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid subscription status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// Another account cannot remove this device.
	resp = e.do(http.MethodDelete, "/api/push/subscribe", &e.other, map[string]string{"endpoint": endpoint})
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("foreign unsubscribe status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	if n, _ := e.st.CountSubscriptions(ctx, e.user.ID); n != 1 {
		t.Fatal("another account deleted the subscription")
	}

	resp = e.do(http.MethodDelete, "/api/push/subscribe", &e.user, map[string]string{"endpoint": endpoint})
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("unsubscribe status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	if n, _ := e.st.CountSubscriptions(ctx, e.user.ID); n != 0 {
		t.Fatal("unsubscribe left the subscription")
	}
}

func TestCompletionSendsOneCommentAndOnePushOnlyForCompleted(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	pushEndpoint := newFakePushEndpoint(t, http.StatusCreated)
	p256dh, authKey := subscriptionKeys(t)
	subBody := map[string]any{
		"endpoint": pushEndpoint.server.URL + "/push/device",
		"keys":     map[string]string{"p256dh": p256dh, "auth": authKey},
	}
	resp := e.do(http.MethodPost, "/api/push/subscribe", &e.user, subBody)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("subscribe: %d", resp.StatusCode)
	}
	resp.Body.Close()
	if err := e.st.SaveTodoistToken(ctx, e.user.ID, e.todoAPI.token, "data:read_write", e.clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}

	start := e.do(http.MethodPost, "/api/sessions", &e.user, map[string]any{
		"task_id": "task-42", "task_title": "Finish the thing", "duration_s": 60,
	})
	if start.StatusCode != http.StatusCreated {
		t.Fatalf("start: %d", start.StatusCode)
	}
	start.Body.Close()

	e.clock.Advance(61 * time.Second)
	n, err := e.sess.SweepOnce(ctx)
	if err != nil || n != 1 {
		t.Fatalf("SweepOnce = %d, %v", n, err)
	}
	if e.todoAPI.PostCount() != 1 {
		t.Fatalf("comments = %d, want exactly 1", e.todoAPI.PostCount())
	}
	if pushEndpoint.Hits() != 1 {
		t.Fatalf("pushes = %d, want 1", pushEndpoint.Hits())
	}

	// A second sweep does not repeat side effects.
	if n, _ := e.sess.SweepOnce(ctx); n != 0 {
		t.Fatalf("second sweep finalized %d", n)
	}
	if e.todoAPI.PostCount() != 1 || pushEndpoint.Hits() != 1 {
		t.Fatal("side effects repeated on a later tick")
	}

	// Abandon sends neither a comment nor a push.
	second := e.do(http.MethodPost, "/api/sessions", &e.user, map[string]any{
		"task_id": "task-43", "task_title": "Abandoned", "duration_s": 60,
	})
	var started sessions.View
	readJSON(t, second, &started)
	abandon := e.do(http.MethodPost, "/api/sessions/"+itoa(started.ID)+"/abandon", &e.user, nil)
	abandon.Body.Close()
	e.clock.Advance(61 * time.Second)
	if n, _ := e.sess.SweepOnce(ctx); n != 0 {
		t.Fatalf("abandoned session was swept as completed: %d", n)
	}
	if e.todoAPI.PostCount() != 1 || pushEndpoint.Hits() != 1 {
		t.Fatal("abandon produced a comment or push")
	}
}

func TestShutdownClosesStreamsAndPreservesActiveSession(t *testing.T) {
	e := newTestEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	resp := e.do(http.MethodPost, "/api/sessions", &e.user, map[string]any{"task_title": "Survives", "duration_s": 600})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("start: %d", resp.StatusCode)
	}
	var started sessions.View
	readJSON(t, resp, &started)

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.server.URL+"/api/events", nil)
	req.AddCookie(e.cookie(e.user))
	stream, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	defer stream.Body.Close()
	reader := bufio.NewReader(stream.Body)
	if name, _ := readSSEEvent(t, reader); name != "snapshot" {
		t.Fatalf("first event = %q", name)
	}

	// This is what main does on SIGTERM before closing the database.
	e.sess.Hub().Shutdown()
	name, data := readSSEEvent(t, reader)
	if name != "end" {
		t.Fatalf("shutdown event = %q (%s)", name, data)
	}

	active, err := e.st.ActiveSession(context.Background(), e.user.ID)
	if err != nil || active.ID != started.ID {
		t.Fatalf("active session after shutdown = %+v, %v", active, err)
	}
	if active.StartedAt != started.StartedAt || active.EndsAt() != started.EndsAt {
		t.Errorf("session instants changed across shutdown: %+v", active)
	}
}
