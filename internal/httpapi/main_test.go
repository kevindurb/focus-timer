package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/kevindurb/focus-timer/internal/auth"
	"github.com/kevindurb/focus-timer/internal/config"
	"github.com/kevindurb/focus-timer/internal/push"
	"github.com/kevindurb/focus-timer/internal/sessions"
	"github.com/kevindurb/focus-timer/internal/store"
	"github.com/kevindurb/focus-timer/internal/todoist"
)

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type fakeTodoistAPI struct {
	mu           sync.Mutex
	server       *httptest.Server
	token        string
	tasks        []todoist.Task
	taskPages    [][]todoist.Task
	lastQuery    string
	lastPath     string
	tasksCalls   int
	commentPosts []map[string]string
	tasksStatus  int
	postStatus   int
	commentList  []string
	commentPages [][]string
}

func newFakeTodoistAPI(t *testing.T) *fakeTodoistAPI {
	t.Helper()
	f := &fakeTodoistAPI{token: "todoist-secret-access-token", tasksStatus: 200, postStatus: 201}
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/authorize", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("code") != "good-code" {
			http.Error(w, `{"error":"bad code"}`, http.StatusBadRequest)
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
		if f.tasksStatus != 200 {
			http.Error(w, "rejected", f.tasksStatus)
			return
		}
		pages := f.taskPages
		if pages == nil {
			pages = [][]todoist.Task{f.tasks}
		}
		idx, err := pageIndex(r.URL.Query().Get("cursor"))
		if err != nil || idx >= len(pages) {
			http.Error(w, "bad cursor", http.StatusBadRequest)
			return
		}
		results := pages[idx]
		if results == nil {
			results = []todoist.Task{}
		}
		json.NewEncoder(w).Encode(map[string]any{
			"results":     results,
			"next_cursor": nextCursor(idx, len(pages)),
		})
	})
	mux.HandleFunc("/api/v1/comments", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			pages := f.commentPages
			if pages == nil {
				pages = [][]string{f.commentList}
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
			json.NewEncoder(w).Encode(map[string]string{"id": "c"})
		}
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeTodoistAPI) PostCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.commentPosts)
}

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

type fakePushEndpoint struct {
	mu     sync.Mutex
	server *httptest.Server
	hits   int
	status int
}

func newFakePushEndpoint(t *testing.T, status int) *fakePushEndpoint {
	t.Helper()
	f := &fakePushEndpoint{status: status}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.hits++
		w.WriteHeader(f.status)
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakePushEndpoint) Hits() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits
}

type testEnv struct {
	t       *testing.T
	st      *store.Store
	auth    *auth.Auth
	sess    *sessions.Service
	todo    *todoist.Service
	push    *push.Sender
	cfg     *config.Config
	clock   *testClock
	todoAPI *fakeTodoistAPI
	server  *httptest.Server
	client  *http.Client
	user    store.User
	other   store.User
	pubKey  string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	discovery := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 "http://" + r.Host,
			"authorization_endpoint": "http://" + r.Host + "/authorize",
			"token_endpoint":         "http://" + r.Host + "/token",
			"jwks_uri":               "http://" + r.Host + "/keys",
		})
	}))
	t.Cleanup(discovery.Close)

	st, err := store.Open(filepath.Join(t.TempDir(), "api.db"), []byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	clock := &testClock{t: time.Unix(1_700_000_000, 0)}
	ctx := context.Background()
	user, err := st.UpsertUser(ctx, "https://id.example.com", "alice", "alice@example.com", clock.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.UpsertUser(ctx, "https://id.example.com", "bob", "bob@example.com", clock.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}

	a, err := auth.New(ctx, auth.Config{
		Issuer:        discovery.URL,
		ClientID:      "client",
		ClientSecret:  "client-secret",
		RedirectURL:   "https://app.example.com/auth/callback",
		SessionSecret: []byte("session-secret"),
		PublicURL:     "https://app.example.com",
	}, st)
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}

	todoAPI := newFakeTodoistAPI(t)
	todo := todoist.New(todoist.Config{
		ClientID:     "todoist-client",
		ClientSecret: "todoist-client-secret",
		RedirectURL:  "https://app.example.com/todoist/callback",
		Filter:       "today | overdue",
		APIBaseURL:   todoAPI.server.URL,
		OAuthBaseURL: todoAPI.server.URL,
	}, st, todoist.WithClock(clock.Now), todoist.WithHTTPClient(todoAPI.server.Client()),
		todoist.WithLogger(discardLogger()))

	pub, priv, err := push.GenerateKeys()
	if err != nil {
		t.Fatalf("push.GenerateKeys: %v", err)
	}
	sender, err := push.New(push.Config{PublicKey: pub, PrivateKey: priv, Subject: "mailto:ops@example.com"}, st,
		push.WithHTTPClient(&http.Client{Timeout: 5 * time.Second}), push.WithLogger(discardLogger()))
	if err != nil {
		t.Fatalf("push.New: %v", err)
	}

	cfg := &config.Config{
		PublicURL:       "https://app.example.com",
		DefaultDuration: 25 * time.Minute,
		MinDuration:     time.Minute,
		MaxDuration:     8 * time.Hour,
		Location:        time.UTC,
		TZ:              "UTC",
	}

	// Mirror the production completion hook: push then one write-back.
	sessSvc := sessions.New(st, sessions.Config{
		DefaultDuration: cfg.DefaultDuration,
		MinDuration:     cfg.MinDuration,
		MaxDuration:     cfg.MaxDuration,
		Location:        cfg.Location,
	}, sessions.WithClock(clock.Now), sessions.WithLogger(discardLogger()),
		sessions.WithCompletionHook(func(ctx context.Context, s store.Session) {
			_ = sender.SendToUser(ctx, s.UserID, push.Notification{Title: "Focus complete", Body: s.TaskTitle, URL: "/"})
			_, _ = todo.ProcessPending(ctx)
		}))

	apiServer := New(Deps{
		Config:   cfg,
		Store:    st,
		Auth:     a,
		Sessions: sessSvc,
		Todoist:  todo,
		Push:     sender,
		Logger:   discardLogger(),
		Version:  "test",
	})
	ts := httptest.NewServer(apiServer.Handler())
	t.Cleanup(ts.Close)
	client := ts.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	return &testEnv{
		t: t, st: st, auth: a, sess: sessSvc, todo: todo, push: sender, cfg: cfg,
		clock: clock, todoAPI: todoAPI, server: ts, client: client,
		user: user, other: other, pubKey: pub,
	}
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func (e *testEnv) cookie(user store.User) *http.Cookie {
	return &http.Cookie{Name: auth.SessionCookieName, Value: e.auth.SessionToken(user.ID, time.Now())}
}

type requestOpt func(*http.Request)

func (e *testEnv) do(method, path string, user *store.User, body any, opts ...requestOpt) *http.Response {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			e.t.Fatalf("marshal: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, e.server.URL+path, reader)
	if err != nil {
		e.t.Fatalf("request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if user != nil {
		req.AddCookie(e.cookie(*user))
	}
	for _, opt := range opts {
		opt(req)
	}
	client := e.client
	resp, err := client.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

func readJSON(t *testing.T, resp *http.Response, dst any) {
	t.Helper()
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		t.Fatalf("decode %q: %v", string(raw), err)
	}
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(raw)
}
