package todoist

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kevindurb/focus-timer/internal/store"
)

type fakeTodoist struct {
	mu               sync.Mutex
	server           *httptest.Server
	token            string
	tasks            []Task
	taskPages        [][]Task
	commentPages     [][]string
	lastQuery        string
	lastPath         string
	lastLimit        string
	commentPosts     []map[string]string
	existing         []string
	tasksStatus      int
	taskCursorStatus int
	commentStatus    int
	postStatus       int
	exchangeCode     string
	tasksCalls       int
	commentGets      int
}

func newFakeTodoist(t *testing.T) *fakeTodoist {
	t.Helper()
	f := &fakeTodoist{token: "todoist-access-token", exchangeCode: "good-code", tasksStatus: 200, commentStatus: 200, postStatus: 201}
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("code") != f.exchangeCode {
			http.Error(w, `{"error":"bad code"}`, http.StatusBadRequest)
			return
		}
		if r.Form.Get("client_id") != "todoist-client" || r.Form.Get("client_secret") != "todoist-secret" {
			http.Error(w, "bad client", http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"access_token": f.token, "token_type": "Bearer"})
	})
	mux.HandleFunc("/api/v1/tasks/filter", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.tasksCalls++
		f.lastPath = r.URL.Path
		f.lastQuery = r.URL.Query().Get("query")
		f.lastLimit = r.URL.Query().Get("limit")
		cursor := r.URL.Query().Get("cursor")
		if cursor != "" && f.taskCursorStatus != 0 {
			http.Error(w, "rejected", f.taskCursorStatus)
			return
		}
		if f.tasksStatus != 200 {
			http.Error(w, "rejected", f.tasksStatus)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+f.token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		pages := f.taskPages
		if pages == nil {
			pages = [][]Task{f.tasks}
		}
		idx, err := pageIndex(cursor)
		if err != nil || idx >= len(pages) {
			http.Error(w, "bad cursor", http.StatusBadRequest)
			return
		}
		results := pages[idx]
		if results == nil {
			results = []Task{}
		}
		json.NewEncoder(w).Encode(map[string]any{
			"results":     results,
			"next_cursor": nextCursor(idx, len(pages)),
		})
	})
	mux.HandleFunc("/api/v1/comments", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+f.token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.Method {
		case http.MethodGet:
			f.commentGets++
			if f.commentStatus != 200 {
				http.Error(w, "rejected", f.commentStatus)
				return
			}
			pages := f.commentPages
			if pages == nil {
				pages = [][]string{f.existing}
			}
			idx, err := pageIndex(r.URL.Query().Get("cursor"))
			if err != nil || idx >= len(pages) {
				http.Error(w, "bad cursor", http.StatusBadRequest)
				return
			}
			out := make([]map[string]string, 0, len(pages[idx]))
			for i, content := range pages[idx] {
				out = append(out, map[string]string{"id": string(rune('a' + i)), "content": content})
			}
			json.NewEncoder(w).Encode(map[string]any{
				"results":     out,
				"next_cursor": nextCursor(idx, len(pages)),
			})
		case http.MethodPost:
			if f.postStatus < 200 || f.postStatus >= 300 {
				http.Error(w, "failed", f.postStatus)
				return
			}
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			f.commentPosts = append(f.commentPosts, body)
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]string{"id": "new-comment"})
		default:
			http.Error(w, "method", http.StatusMethodNotAllowed)
		}
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeTodoist) config() Config {
	return Config{
		ClientID:     "todoist-client",
		ClientSecret: "todoist-secret",
		RedirectURL:  "https://app.example.com/todoist/callback",
		Filter:       "today | overdue",
		APIBaseURL:   f.server.URL,
		OAuthBaseURL: f.server.URL,
	}
}

func newTestService(t *testing.T, f *fakeTodoist, clock *fakeClock) (*Service, *store.Store, store.User) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "todoist.db"), []byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	user, err := st.UpsertUser(context.Background(), "https://id.example.com", "subject-1", "u@example.com", clock.Now().Unix())
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}
	svc := New(f.config(), st, WithClock(clock.Now), WithHTTPClient(f.server.Client()))
	return svc, st, user
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestConnectStoresEncryptedToken(t *testing.T) {
	f := newFakeTodoist(t)
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	svc, st, user := newTestService(t, f, clock)
	ctx := context.Background()

	authURL, err := url.Parse(svc.AuthorizeURL("state-123"))
	if err != nil {
		t.Fatalf("AuthorizeURL: %v", err)
	}
	q := authURL.Query()
	if q.Get("client_id") != "todoist-client" || q.Get("state") != "state-123" ||
		q.Get("redirect_uri") != "https://app.example.com/todoist/callback" ||
		q.Get("scope") != "data:read_write" {
		t.Errorf("authorize params = %v", q)
	}

	if err := svc.Connect(ctx, user.ID, "bad-code"); !errors.Is(err, ErrProvider) {
		t.Fatalf("bad code error = %v, want ErrProvider", err)
	}
	if _, err := st.TodoistToken(ctx, user.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("failed exchange stored a token")
	}

	if err := svc.Connect(ctx, user.ID, "good-code"); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	token, err := st.TodoistToken(ctx, user.ID)
	if err != nil || token != f.token {
		t.Fatalf("token = %q, err %v", token, err)
	}
	var raw []byte
	if err := st.DB().QueryRowContext(ctx, `SELECT token_enc FROM todoist_accounts WHERE user_id = ?`, user.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), f.token) {
		t.Fatal("token stored in plaintext")
	}
}

func TestTasksFilterSearchAndDurations(t *testing.T) {
	f := newFakeTodoist(t)
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	svc, st, user := newTestService(t, f, clock)
	ctx := context.Background()
	if err := st.SaveTodoistToken(ctx, user.ID, f.token, "data:read_write", clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	f.tasks = []Task{
		{ID: "1", Content: "Planned", Duration: &TaskDuration{Amount: 25, Unit: "minute"}},
		{ID: "2", Content: "Unplanned"},
		{ID: "3", Content: "Full day", Duration: &TaskDuration{Amount: 1, Unit: "day"}},
	}

	tasks, err := svc.Tasks(ctx, user.ID, "")
	if err != nil {
		t.Fatalf("Tasks: %v", err)
	}
	if f.lastPath != "/api/v1/tasks/filter" {
		t.Errorf("request path = %q", f.lastPath)
	}
	if f.lastQuery != "today | overdue" {
		t.Errorf("default filter = %q", f.lastQuery)
	}
	if f.lastLimit != strconv.Itoa(listPageLimit) {
		t.Errorf("limit = %q", f.lastLimit)
	}
	if len(tasks) != 3 {
		t.Fatalf("tasks = %+v", tasks)
	}
	if tasks[0].DurationSeconds() != 1500 {
		t.Errorf("minute duration = %d", tasks[0].DurationSeconds())
	}
	if tasks[1].DurationSeconds() != 0 {
		t.Errorf("no duration = %d", tasks[1].DurationSeconds())
	}
	if tasks[2].DurationSeconds() != 86400 {
		t.Errorf("day duration = %d", tasks[2].DurationSeconds())
	}

	if _, err := svc.Tasks(ctx, user.ID, "report"); err != nil {
		t.Fatalf("search: %v", err)
	}
	if f.lastQuery != "search: report" {
		t.Errorf("search filter = %q", f.lastQuery)
	}
}

func TestTasksWalksEveryPage(t *testing.T) {
	f := newFakeTodoist(t)
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	svc, st, user := newTestService(t, f, clock)
	ctx := context.Background()
	if err := st.SaveTodoistToken(ctx, user.ID, f.token, "data:read_write", clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	f.taskPages = [][]Task{
		{{ID: "1", Content: "one"}},
		{{ID: "2", Content: "two"}},
		{{ID: "3", Content: "three"}},
	}

	tasks, err := svc.Tasks(ctx, user.ID, "")
	if err != nil {
		t.Fatalf("Tasks: %v", err)
	}
	if len(tasks) != 3 || tasks[0].ID != "1" || tasks[1].ID != "2" || tasks[2].ID != "3" {
		t.Fatalf("tasks = %+v", tasks)
	}
	if f.tasksCalls != 3 {
		t.Errorf("page requests = %d, want 3", f.tasksCalls)
	}
}

func TestTasksStopsAtPageCap(t *testing.T) {
	f := newFakeTodoist(t)
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	svc, st, user := newTestService(t, f, clock)
	ctx := context.Background()
	if err := st.SaveTodoistToken(ctx, user.ID, f.token, "data:read_write", clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	svc.logger = slog.New(slog.NewTextHandler(&logs, nil))
	f.taskPages = make([][]Task, listMaxPages+2)
	for i := range f.taskPages {
		f.taskPages[i] = []Task{{ID: itoa(int64(i)), Content: "task"}}
	}

	tasks, err := svc.Tasks(ctx, user.ID, "")
	if err != nil {
		t.Fatalf("Tasks: %v", err)
	}
	if len(tasks) != listMaxPages {
		t.Errorf("tasks = %d, want %d", len(tasks), listMaxPages)
	}
	if f.tasksCalls != listMaxPages {
		t.Errorf("page requests = %d, want %d", f.tasksCalls, listMaxPages)
	}
	if !strings.Contains(logs.String(), "truncated at page cap") {
		t.Errorf("no truncation warning: %s", logs.String())
	}
}

func TestTasksAuthFailureOnLaterPageDisconnects(t *testing.T) {
	f := newFakeTodoist(t)
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	svc, st, user := newTestService(t, f, clock)
	ctx := context.Background()
	if err := st.SaveTodoistToken(ctx, user.ID, f.token, "data:read_write", clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	f.taskPages = [][]Task{{{ID: "1"}}, {{ID: "2"}}}
	f.taskCursorStatus = http.StatusUnauthorized

	tasks, err := svc.Tasks(ctx, user.ID, "")
	if !errors.Is(err, ErrDisconnected) {
		t.Fatalf("error = %v, want ErrDisconnected", err)
	}
	if tasks != nil {
		t.Errorf("partial results returned: %+v", tasks)
	}
	if f.tasksCalls != 2 {
		t.Errorf("page requests = %d, want 2", f.tasksCalls)
	}
	conn, err := st.TodoistConnection(ctx, user.ID)
	if err != nil || conn.Connected {
		t.Fatalf("connection = %+v, err %v", conn, err)
	}
}

func TestTasksEmptyResultIsNotAnError(t *testing.T) {
	f := newFakeTodoist(t)
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	svc, st, user := newTestService(t, f, clock)
	ctx := context.Background()
	if err := st.SaveTodoistToken(ctx, user.ID, f.token, "data:read_write", clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}

	tasks, err := svc.Tasks(ctx, user.ID, "")
	if err != nil {
		t.Fatalf("Tasks: %v", err)
	}
	if tasks == nil || len(tasks) != 0 {
		t.Fatalf("tasks = %#v, want empty non-nil slice", tasks)
	}
}

func TestTasksAuthRejectionDisconnectsButKeepsSessions(t *testing.T) {
	f := newFakeTodoist(t)
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	svc, st, user := newTestService(t, f, clock)
	ctx := context.Background()
	if err := st.SaveTodoistToken(ctx, user.ID, f.token, "data:read_write", clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	sess, err := st.CreateSession(ctx, store.Session{UserID: user.ID, TaskID: "1", TaskTitle: "Keep me", StartedAt: 1000, PlannedS: 600})
	if err != nil {
		t.Fatal(err)
	}

	f.tasksStatus = http.StatusUnauthorized
	if _, err := svc.Tasks(ctx, user.ID, ""); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("error = %v, want ErrDisconnected", err)
	}
	conn, err := svc.Status(ctx, user.ID)
	if err != nil || conn.Connected {
		t.Fatalf("connection = %+v, err %v", conn, err)
	}
	active, err := st.ActiveSession(ctx, user.ID)
	if err != nil || active.ID != sess.ID {
		t.Fatalf("session was touched: %+v, %v", active, err)
	}
	if _, err := svc.Tasks(ctx, user.ID, ""); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("second call error = %v", err)
	}
}

func completedSession(t *testing.T, st *store.Store, userID int64, taskID string, started, planned, actual int64) store.Session {
	t.Helper()
	ctx := context.Background()
	sess, err := st.CreateSession(ctx, store.Session{
		UserID: userID, TaskID: taskID, TaskTitle: "Task title", Note: "note", StartedAt: started, PlannedS: planned,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sess, claimed, err := st.FinalizeSession(ctx, userID, sess.ID, started+actual, "completed")
	if err != nil || !claimed {
		t.Fatalf("FinalizeSession: %v %v", err, claimed)
	}
	return sess
}

func TestWritebackPostsOneMarkerComment(t *testing.T) {
	f := newFakeTodoist(t)
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	svc, st, user := newTestService(t, f, clock)
	ctx := context.Background()
	if err := st.SaveTodoistToken(ctx, user.ID, f.token, "data:read_write", clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	sess := completedSession(t, st, user.ID, "task-1", 1000, 300, 60)

	processed, err := svc.ProcessPending(ctx)
	if err != nil || !processed {
		t.Fatalf("ProcessPending = %v, %v", processed, err)
	}
	if len(f.commentPosts) != 1 {
		t.Fatalf("comment posts = %d, want 1", len(f.commentPosts))
	}
	body := f.commentPosts[0]
	if body["task_id"] != "task-1" {
		t.Errorf("task_id = %q", body["task_id"])
	}
	want := "Focused 1m of 5m planned. note [focus-timer #" + itoa(sess.ID) + "]"
	if body["content"] != want {
		t.Errorf("comment = %q, want %q", body["content"], want)
	}
	saved, err := st.SessionByID(ctx, user.ID, sess.ID)
	if err != nil || saved.WritebackState != "done" || saved.WritebackAttempts != 1 {
		t.Fatalf("session = %+v, err %v", saved, err)
	}
	if processed, _ := svc.ProcessPending(ctx); processed {
		t.Fatal("write-back processed twice")
	}
}

func TestWritebackRetriesTransientFailureWithBackoff(t *testing.T) {
	f := newFakeTodoist(t)
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	svc, st, user := newTestService(t, f, clock)
	ctx := context.Background()
	if err := st.SaveTodoistToken(ctx, user.ID, f.token, "data:read_write", clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	sess := completedSession(t, st, user.ID, "task-2", 1000, 300, 60)

	f.postStatus = http.StatusInternalServerError
	processed, err := svc.ProcessPending(ctx)
	if !processed || err == nil {
		t.Fatalf("transient attempt = %v, %v; want processed with error", processed, err)
	}
	saved, _ := st.SessionByID(ctx, user.ID, sess.ID)
	if saved.WritebackState != "pending" || saved.WritebackAttempts != 1 || saved.WritebackNextAt == nil {
		t.Fatalf("after failure = %+v", saved)
	}
	firstDue := *saved.WritebackNextAt
	if firstDue <= clock.Now().Unix() {
		t.Fatalf("retry not delayed: due %d now %d", firstDue, clock.Now().Unix())
	}
	if processed, _ := svc.ProcessPending(ctx); processed {
		t.Fatal("retried before backoff elapsed")
	}

	clock.Advance(11 * time.Second)
	f.postStatus = http.StatusCreated
	processed, err = svc.ProcessPending(ctx)
	if !processed || err != nil {
		t.Fatalf("retry = %v, %v", processed, err)
	}
	if len(f.commentPosts) != 1 {
		t.Fatalf("successful comments = %d, want 1", len(f.commentPosts))
	}
	saved, _ = st.SessionByID(ctx, user.ID, sess.ID)
	if saved.WritebackState != "done" || saved.WritebackAttempts != 2 {
		t.Fatalf("final = %+v", saved)
	}
}

func TestWritebackSuppressesDuplicateAfterAmbiguousFailure(t *testing.T) {
	f := newFakeTodoist(t)
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	svc, st, user := newTestService(t, f, clock)
	ctx := context.Background()
	if err := st.SaveTodoistToken(ctx, user.ID, f.token, "data:read_write", clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	sess := completedSession(t, st, user.ID, "task-3", 1000, 300, 60)

	// An ambiguous first attempt: the comment reached Todoist but the response
	// was lost, so the store still says pending.
	f.postStatus = http.StatusGatewayTimeout
	if _, err := svc.ProcessPending(ctx); err == nil {
		t.Fatal("expected transient error")
	}
	marker := "[focus-timer #" + itoa(sess.ID) + "]"
	f.existing = []string{"Focused 1m of 5m planned. " + marker}
	f.postStatus = http.StatusCreated
	clock.Advance(11 * time.Second)

	processed, err := svc.ProcessPending(ctx)
	if !processed || err != nil {
		t.Fatalf("retry = %v, %v", processed, err)
	}
	if f.commentGets != 1 {
		t.Errorf("comment scan calls = %d, want 1", f.commentGets)
	}
	if len(f.commentPosts) != 0 {
		t.Errorf("duplicate comment posted: %+v", f.commentPosts)
	}
	saved, _ := st.SessionByID(ctx, user.ID, sess.ID)
	if saved.WritebackState != "done" {
		t.Errorf("state = %q, want done", saved.WritebackState)
	}
}

func TestWritebackDuplicateCheckSpansCommentPages(t *testing.T) {
	f := newFakeTodoist(t)
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	svc, st, user := newTestService(t, f, clock)
	ctx := context.Background()
	if err := st.SaveTodoistToken(ctx, user.ID, f.token, "data:read_write", clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	sess := completedSession(t, st, user.ID, "task-6", 1000, 300, 60)
	marker := "[focus-timer #" + itoa(sess.ID) + "]"

	// First attempt is ambiguous, so the write-back will inspect comments.
	f.postStatus = http.StatusGatewayTimeout
	if _, err := svc.ProcessPending(ctx); err == nil {
		t.Fatal("expected transient error")
	}
	f.commentPages = [][]string{{"unrelated comment"}, {"Focused 1m of 5m planned. " + marker}}
	f.postStatus = http.StatusCreated
	clock.Advance(11 * time.Second)

	processed, err := svc.ProcessPending(ctx)
	if !processed || err != nil {
		t.Fatalf("retry = %v, %v", processed, err)
	}
	if f.commentGets != 2 {
		t.Errorf("comment page requests = %d, want 2", f.commentGets)
	}
	if len(f.commentPosts) != 0 {
		t.Errorf("duplicate comment posted: %+v", f.commentPosts)
	}
	saved, _ := st.SessionByID(ctx, user.ID, sess.ID)
	if saved.WritebackState != "done" {
		t.Errorf("state = %q, want done", saved.WritebackState)
	}
}

func TestWritebackDuplicateCheckStopsOnFirstMatchingPage(t *testing.T) {
	f := newFakeTodoist(t)
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	svc, st, user := newTestService(t, f, clock)
	ctx := context.Background()
	if err := st.SaveTodoistToken(ctx, user.ID, f.token, "data:read_write", clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	sess := completedSession(t, st, user.ID, "task-7", 1000, 300, 60)
	marker := "[focus-timer #" + itoa(sess.ID) + "]"

	f.postStatus = http.StatusGatewayTimeout
	if _, err := svc.ProcessPending(ctx); err == nil {
		t.Fatal("expected transient error")
	}
	f.commentPages = [][]string{{"Focused 1m of 5m planned. " + marker}, {"unrelated comment"}}
	f.postStatus = http.StatusCreated
	clock.Advance(11 * time.Second)

	processed, err := svc.ProcessPending(ctx)
	if !processed || err != nil {
		t.Fatalf("retry = %v, %v", processed, err)
	}
	if f.commentGets != 1 {
		t.Errorf("comment page requests = %d, want 1", f.commentGets)
	}
	if len(f.commentPosts) != 0 {
		t.Errorf("duplicate comment posted: %+v", f.commentPosts)
	}
}

func TestWritebackSkipsAbandonedAndFreeSessions(t *testing.T) {
	f := newFakeTodoist(t)
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	svc, st, user := newTestService(t, f, clock)
	ctx := context.Background()
	if err := st.SaveTodoistToken(ctx, user.ID, f.token, "data:read_write", clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}

	withTask, err := st.CreateSession(ctx, store.Session{UserID: user.ID, TaskID: "t", TaskTitle: "x", StartedAt: 1000, PlannedS: 300})
	if err != nil {
		t.Fatal(err)
	}
	if _, claimed, err := st.FinalizeSession(ctx, user.ID, withTask.ID, 1060, "abandoned"); err != nil || !claimed {
		t.Fatalf("abandon: %v %v", err, claimed)
	}
	free := completedSession(t, st, user.ID, "", 1100, 300, 300)

	if processed, err := svc.ProcessPending(ctx); err != nil || processed {
		t.Fatalf("ProcessPending = %v, %v; want nothing to do", processed, err)
	}
	for _, id := range []int64{withTask.ID, free.ID} {
		saved, _ := st.SessionByID(ctx, user.ID, id)
		if saved.WritebackState != "none" {
			t.Errorf("session %d state = %q, want none", id, saved.WritebackState)
		}
	}
	if len(f.commentPosts) != 0 || f.tasksCalls != 0 || f.commentGets != 0 {
		t.Errorf("requests made for skipped sessions: posts=%d tasks=%d gets=%d", len(f.commentPosts), f.tasksCalls, f.commentGets)
	}
}

func TestWritebackStopsOnAuthFailureAndResumesAfterReconnect(t *testing.T) {
	f := newFakeTodoist(t)
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	svc, st, user := newTestService(t, f, clock)
	ctx := context.Background()
	if err := st.SaveTodoistToken(ctx, user.ID, f.token, "data:read_write", clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	sess := completedSession(t, st, user.ID, "task-4", 1000, 300, 60)

	f.postStatus = http.StatusUnauthorized
	processed, err := svc.ProcessPending(ctx)
	if !processed || err != nil {
		t.Fatalf("auth failure = %v, %v", processed, err)
	}
	conn, _ := st.TodoistConnection(ctx, user.ID)
	if conn.Connected {
		t.Fatal("account not marked disconnected")
	}
	saved, _ := st.SessionByID(ctx, user.ID, sess.ID)
	if saved.WritebackState != "pending" {
		t.Errorf("state = %q, want pending", saved.WritebackState)
	}
	if processed, _ := svc.ProcessPending(ctx); processed {
		t.Fatal("worker kept retrying a disconnected account")
	}

	// Reconnect: a new token, then the pending comment goes out.
	if err := st.SaveTodoistToken(ctx, user.ID, f.token, "data:read_write", clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	f.postStatus = http.StatusCreated
	processed, err = svc.ProcessPending(ctx)
	if !processed || err != nil {
		t.Fatalf("after reconnect = %v, %v", processed, err)
	}
	if len(f.commentPosts) != 1 {
		t.Fatalf("comments after reconnect = %d", len(f.commentPosts))
	}
}

func TestWritebackBackoffIsCapped(t *testing.T) {
	f := newFakeTodoist(t)
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	svc, st, user := newTestService(t, f, clock)
	ctx := context.Background()
	if err := st.SaveTodoistToken(ctx, user.ID, f.token, "data:read_write", clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	sess := completedSession(t, st, user.ID, "task-5", 1000, 300, 60)
	if _, err := st.DB().ExecContext(ctx, `UPDATE sessions SET writeback_attempts = 20 WHERE id = ?`, sess.ID); err != nil {
		t.Fatal(err)
	}
	f.postStatus = http.StatusInternalServerError
	if _, err := svc.ProcessPending(ctx); err == nil {
		t.Fatal("expected failure")
	}
	saved, _ := st.SessionByID(ctx, user.ID, sess.ID)
	if saved.WritebackNextAt == nil {
		t.Fatal("no retry time")
	}
	if delay := *saved.WritebackNextAt - clock.Now().Unix(); delay > 300 {
		t.Fatalf("backoff = %ds, want capped at 300s", delay)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// pageIndex maps the fake's cursor (a page index) to a page slice index.
func pageIndex(cursor string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	return strconv.Atoi(cursor)
}

// nextCursor returns the cursor for the following page, or nil when this is
// the last page.
func nextCursor(idx, pages int) any {
	if idx+1 < pages {
		return strconv.Itoa(idx + 1)
	}
	return nil
}
