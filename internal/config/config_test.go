package config

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func validEnv() map[string]string {
	return map[string]string{
		"PUBLIC_URL":            "https://focus.example.com",
		"OIDC_ISSUER":           "https://id.example.com",
		"OIDC_CLIENT_ID":        "client",
		"OIDC_CLIENT_SECRET":    "oidc-secret-value",
		"SESSION_SECRET":        "session-secret",
		"TOKEN_ENCRYPTION_KEY":  base64.StdEncoding.EncodeToString(make([]byte, 32)),
		"TODOIST_CLIENT_ID":     "todoist-client",
		"TODOIST_CLIENT_SECRET": "todoist-secret",
		"VAPID_PUBLIC_KEY":      "public",
		"VAPID_PRIVATE_KEY":     "private",
		"VAPID_SUBJECT":         "mailto:ops@example.com",
	}
}

func loadMap(m map[string]string) (*Config, error) {
	return Load(func(k string) string { return m[k] })
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := loadMap(validEnv())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	checks := []struct {
		name string
		got  any
		want any
	}{
		{"OIDC redirect", cfg.OIDCRedirectURL, "https://focus.example.com/auth/callback"},
		{"Todoist redirect", cfg.TodoistRedirectURL, "https://focus.example.com/todoist/callback"},
		{"Todoist filter", cfg.TodoistFilter, "today | overdue"},
		{"default duration", cfg.DefaultDuration, 25 * time.Minute},
		{"min duration", cfg.MinDuration, time.Minute},
		{"max duration", cfg.MaxDuration, 8 * time.Hour},
		{"listen", cfg.ListenAddr, ":8080"},
		{"data dir", cfg.DataDir, "/data"},
		{"time zone", cfg.TZ, "UTC"},
		{"location", cfg.Location.String(), "UTC"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
	if len(cfg.OIDCAllowedEmails) != 0 {
		t.Errorf("allowed emails = %v, want none", cfg.OIDCAllowedEmails)
	}
}

func TestLoadOverridesAndLists(t *testing.T) {
	m := validEnv()
	m["OIDC_REDIRECT_URL"] = "https://focus.example.com/oidc/cb"
	m["TODOIST_FILTER"] = "today"
	m["DEFAULT_DURATION"] = "50m"
	m["MIN_DURATION"] = "5m"
	m["MAX_DURATION"] = "2h"
	m["LISTEN_ADDR"] = "127.0.0.1:9000"
	m["DATA_DIR"] = "/srv/data"
	m["TZ"] = "America/New_York"
	m["OIDC_ALLOWED_GROUP"] = "focus-users"
	m["OIDC_ALLOWED_EMAILS"] = "a@example.com, b@example.com"
	m["VAPID_SUBJECT"] = "https://example.com/contact"

	cfg, err := loadMap(m)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.OIDCRedirectURL != "https://focus.example.com/oidc/cb" {
		t.Errorf("redirect = %q", cfg.OIDCRedirectURL)
	}
	if cfg.TodoistFilter != "today" {
		t.Errorf("filter = %q", cfg.TodoistFilter)
	}
	if cfg.DefaultDuration != 50*time.Minute || cfg.MinDuration != 5*time.Minute || cfg.MaxDuration != 2*time.Hour {
		t.Errorf("durations = %v/%v/%v", cfg.DefaultDuration, cfg.MinDuration, cfg.MaxDuration)
	}
	if cfg.ListenAddr != "127.0.0.1:9000" || cfg.DataDir != "/srv/data" {
		t.Errorf("listen/data = %q/%q", cfg.ListenAddr, cfg.DataDir)
	}
	if cfg.Location.String() != "America/New_York" {
		t.Errorf("location = %v", cfg.Location)
	}
	if cfg.OIDCAllowedGroup != "focus-users" {
		t.Errorf("allowed group = %q", cfg.OIDCAllowedGroup)
	}
	if len(cfg.OIDCAllowedEmails) != 2 || cfg.OIDCAllowedEmails[0] != "a@example.com" || cfg.OIDCAllowedEmails[1] != "b@example.com" {
		t.Errorf("allowed emails = %v", cfg.OIDCAllowedEmails)
	}
}

func TestLoadErrors(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(map[string]string)
		wantKey string
	}{
		{"missing public url", func(m map[string]string) { delete(m, "PUBLIC_URL") }, "PUBLIC_URL is required"},
		{"missing issuer", func(m map[string]string) { delete(m, "OIDC_ISSUER") }, "OIDC_ISSUER is required"},
		{"missing client secret", func(m map[string]string) { delete(m, "OIDC_CLIENT_SECRET") }, "OIDC_CLIENT_SECRET is required"},
		{"missing session secret", func(m map[string]string) { delete(m, "SESSION_SECRET") }, "SESSION_SECRET is required"},
		{"missing encryption key", func(m map[string]string) { delete(m, "TOKEN_ENCRYPTION_KEY") }, "TOKEN_ENCRYPTION_KEY is required"},
		{"missing vapid private", func(m map[string]string) { delete(m, "VAPID_PRIVATE_KEY") }, "VAPID_PRIVATE_KEY is required"},
		{"http public url", func(m map[string]string) { m["PUBLIC_URL"] = "http://focus.example.com" }, "PUBLIC_URL must be an absolute https URL"},
		{"relative public url", func(m map[string]string) { m["PUBLIC_URL"] = "/focus" }, "PUBLIC_URL must be an absolute https URL"},
		{"bad redirect url", func(m map[string]string) { m["OIDC_REDIRECT_URL"] = "not a url" }, "OIDC_REDIRECT_URL must be an absolute https URL"},
		{"bad duration", func(m map[string]string) { m["DEFAULT_DURATION"] = "twenty five" }, "DEFAULT_DURATION must be a positive duration"},
		{"negative duration", func(m map[string]string) { m["MIN_DURATION"] = "-5m" }, "MIN_DURATION must be a positive duration"},
		{"min over max", func(m map[string]string) { m["MIN_DURATION"] = "9h" }, "MIN_DURATION must not exceed MAX_DURATION"},
		{"bad base64 key", func(m map[string]string) { m["TOKEN_ENCRYPTION_KEY"] = "!!!not-base64!!!" }, "TOKEN_ENCRYPTION_KEY must be base64-encoded"},
		{"short key", func(m map[string]string) {
			m["TOKEN_ENCRYPTION_KEY"] = base64.StdEncoding.EncodeToString([]byte("short"))
		}, "TOKEN_ENCRYPTION_KEY must decode to exactly 32 bytes"},
		{"bad tz", func(m map[string]string) { m["TZ"] = "Mars/Olympus" }, "TZ must be a valid IANA time zone name"},
		{"bad vapid subject", func(m map[string]string) { m["VAPID_SUBJECT"] = "ops@example.com" }, "VAPID_SUBJECT must be a mailto: or https: URL"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := validEnv()
			tc.mutate(m)
			_, err := loadMap(m)
			if err == nil {
				t.Fatalf("Load succeeded, want error containing %q", tc.wantKey)
			}
			if !strings.Contains(err.Error(), tc.wantKey) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.wantKey)
			}
		})
	}
}

func TestLoadAggregatesErrorsWithoutSecrets(t *testing.T) {
	m := validEnv()
	delete(m, "PUBLIC_URL")
	m["OIDC_CLIENT_SECRET"] = "super-secret-oidc"
	delete(m, "TODOIST_CLIENT_ID")
	m["TOKEN_ENCRYPTION_KEY"] = "super-secret-key"
	m["SESSION_SECRET"] = "super-secret-session"

	_, err := loadMap(m)
	if err == nil {
		t.Fatal("Load succeeded, want error")
	}
	msg := err.Error()
	for _, key := range []string{"PUBLIC_URL is required", "TODOIST_CLIENT_ID is required", "TOKEN_ENCRYPTION_KEY must"} {
		if !strings.Contains(msg, key) {
			t.Errorf("error %q missing %q", msg, key)
		}
	}
	for _, secret := range []string{"super-secret-oidc", "super-secret-key", "super-secret-session"} {
		if strings.Contains(msg, secret) {
			t.Errorf("error message leaked secret %q: %s", secret, msg)
		}
	}
}
