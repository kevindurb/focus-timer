package httpapi

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLoggerRedactsRegisteredSecrets(t *testing.T) {
	var buf bytes.Buffer
	redactor := &Redactor{}
	logger := NewLogger(&buf, redactor)
	const secret = "tok_2f8a9c_SUPER_SECRET"
	redactor.Add(secret)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logger.Info("upstream", "token", secret, "error", errors.New("failed with "+secret))
		w.WriteHeader(http.StatusNoContent)
	})
	req := httptest.NewRequest(http.MethodPost, "/todoist/callback?code="+secret, nil)
	RequestLogger(logger, handler).ServeHTTP(httptest.NewRecorder(), req)

	out := buf.String()
	if strings.Contains(out, secret) {
		t.Fatalf("log output leaked secret:\n%s", out)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("log output did not show redaction:\n%s", out)
	}
	if !strings.Contains(out, `"path":"/todoist/callback"`) {
		t.Fatalf("request was not logged:\n%s", out)
	}
	if strings.Contains(out, "code=") {
		t.Fatalf("query string was logged:\n%s", out)
	}
}

func TestRedactorIgnoresEmptyShortAndDuplicateValues(t *testing.T) {
	r := &Redactor{}
	r.Add("")
	r.Add("abc")
	r.Add("secret-value")
	r.Add("secret-value")
	if got := r.Redact("secret-value and abc"); got != "[REDACTED] and abc" {
		t.Fatalf("Redact = %q", got)
	}
	if len(r.secrets) != 1 {
		t.Fatalf("secrets = %v, want one", r.secrets)
	}
}

func TestRequestLoggerRecordsStatus(t *testing.T) {
	var buf bytes.Buffer
	logger := NewLogger(&buf, &Redactor{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusTeapot)
	})
	RequestLogger(logger, handler).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
	out := buf.String()
	if !strings.Contains(out, `"status":"418"`) {
		t.Fatalf("status missing from log: %s", out)
	}
	if !strings.Contains(out, `"level":"INFO"`) {
		t.Fatalf("level missing from log: %s", out)
	}
	_ = slog.LevelInfo
}
