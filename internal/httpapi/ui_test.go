package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

func TestIndexShellEmbedsCompleteUI(t *testing.T) {
	e := newTestEnv(t)

	resp := e.do(http.MethodGet, "/", &e.user, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("shell status = %d", resp.StatusCode)
	}
	body := readBody(t, resp)
	for _, want := range []string{
		"/static/app.js?v=test",
		"/static/styles.css?v=test",
		"/manifest.webmanifest",
		`id="clock"`,
		`id="task-list"`,
		`id="history-list"`,
		`id="push-btn"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("shell missing %q", want)
		}
	}
	if strings.Contains(body, "http://") || strings.Contains(body, "https://") {
		t.Error("shell references external assets")
	}

	assets := map[string]string{
		"/static/app.js?v=test":     "EventSource",
		"/static/styles.css?v=test": "--accent",
		"/sw.js":                    "addEventListener('push'",
		"/manifest.webmanifest":     "icon-maskable-512.png",
		"/icons/icon.svg":           "<svg",
	}
	for path, marker := range assets {
		resp := e.do(http.MethodGet, path, nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s status = %d", path, resp.StatusCode)
			resp.Body.Close()
			continue
		}
		content := readBody(t, resp)
		if !strings.Contains(content, marker) {
			t.Errorf("%s missing %q", path, marker)
		}
	}

	resp = e.do(http.MethodGet, "/manifest.webmanifest", nil, nil)
	var manifest struct {
		Name  string `json:"name"`
		Start string `json:"start_url"`
		Icons []struct {
			Src   string `json:"src"`
			Sizes string `json:"sizes"`
		} `json:"icons"`
	}
	readJSON(t, resp, &manifest)
	if manifest.Name != "Focus Timer" || manifest.Start != "/" || len(manifest.Icons) < 2 {
		t.Fatalf("manifest = %+v", manifest)
	}
	for _, icon := range manifest.Icons {
		resp := e.do(http.MethodGet, icon.Src, nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("icon %s status = %d", icon.Src, resp.StatusCode)
		}
		raw := readBody(t, resp)
		if !strings.HasPrefix(icon.Src, "/icons/") || len(raw) < 100 {
			t.Errorf("icon %s invalid", icon.Src)
		}
	}
}

func TestStaticAssetsAreVersionBustable(t *testing.T) {
	e := newTestEnv(t)
	resp := e.do(http.MethodGet, "/static/app.js?v=other", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if cache := resp.Header.Get("Cache-Control"); !strings.Contains(cache, "immutable") {
		t.Errorf("cache control = %q, want immutable for versioned assets", cache)
	}
	resp.Body.Close()

	resp = e.do(http.MethodGet, "/sw.js", nil, nil)
	if cache := resp.Header.Get("Cache-Control"); !strings.Contains(cache, "no-cache") {
		t.Errorf("service worker cache control = %q", cache)
	}
	resp.Body.Close()
}

func TestStateIncludesDurationDefaults(t *testing.T) {
	e := newTestEnv(t)
	resp := e.do(http.MethodGet, "/api/state", &e.user, nil)
	var state struct {
		Defaults struct {
			DurationS int64 `json:"duration_s"`
			MinS      int64 `json:"min_s"`
			MaxS      int64 `json:"max_s"`
		} `json:"defaults"`
	}
	readJSON(t, resp, &state)
	if state.Defaults.DurationS != 1500 || state.Defaults.MinS != 60 || state.Defaults.MaxS != 28800 {
		t.Fatalf("defaults = %+v", state.Defaults)
	}
}

func TestHealthReportsUnhealthyDatabase(t *testing.T) {
	e := newTestEnv(t)
	if err := e.st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	resp := e.do(http.MethodGet, "/healthz", nil, nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("health status = %d, want 503", resp.StatusCode)
	}
	var health map[string]string
	readJSON(t, resp, &health)
	if health["status"] != "unhealthy" {
		t.Fatalf("health = %v", health)
	}
}
