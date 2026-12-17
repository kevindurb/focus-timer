// Package config parses and validates the process configuration from the
// environment. Every setting is read from the environment; secrets are never
// included in error messages.
package config

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Getenv looks up an environment variable, returning "" when it is unset.
type Getenv func(string) string

// Config is the complete runtime configuration.
type Config struct {
	PublicURL string

	OIDCIssuer        string
	OIDCClientID      string
	OIDCClientSecret  string
	OIDCRedirectURL   string
	OIDCAllowedGroup  string
	OIDCAllowedEmails []string

	SessionSecret []byte

	TokenEncryptionKey []byte

	TodoistClientID     string
	TodoistClientSecret string
	TodoistRedirectURL  string
	TodoistFilter       string

	VAPIDPublicKey  string
	VAPIDPrivateKey string
	VAPIDSubject    string

	DefaultDuration time.Duration
	MinDuration     time.Duration
	MaxDuration     time.Duration

	ListenAddr string
	DataDir    string
	TZ         string
	Location   *time.Location
}

// ValidationError aggregates every configuration problem found. Messages name
// keys, never values.
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string {
	return "invalid configuration: " + strings.Join(e.Problems, "; ")
}

// Load reads and validates configuration. All problems are aggregated so the
// operator can fix them in one pass.
func Load(getenv Getenv) (*Config, error) {
	var problems []string
	fail := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	cfg := &Config{
		PublicURL:           strings.TrimSpace(getenv("PUBLIC_URL")),
		OIDCIssuer:          strings.TrimSpace(getenv("OIDC_ISSUER")),
		OIDCClientID:        strings.TrimSpace(getenv("OIDC_CLIENT_ID")),
		OIDCClientSecret:    getenv("OIDC_CLIENT_SECRET"),
		OIDCRedirectURL:     strings.TrimSpace(getenv("OIDC_REDIRECT_URL")),
		OIDCAllowedGroup:    strings.TrimSpace(getenv("OIDC_ALLOWED_GROUP")),
		TodoistClientID:     strings.TrimSpace(getenv("TODOIST_CLIENT_ID")),
		TodoistClientSecret: getenv("TODOIST_CLIENT_SECRET"),
		TodoistRedirectURL:  strings.TrimSpace(getenv("TODOIST_REDIRECT_URL")),
		TodoistFilter:       strings.TrimSpace(getenv("TODOIST_FILTER")),
		VAPIDPublicKey:      strings.TrimSpace(getenv("VAPID_PUBLIC_KEY")),
		VAPIDPrivateKey:     strings.TrimSpace(getenv("VAPID_PRIVATE_KEY")),
		VAPIDSubject:        strings.TrimSpace(getenv("VAPID_SUBJECT")),
		ListenAddr:          strings.TrimSpace(getenv("LISTEN_ADDR")),
		DataDir:             strings.TrimSpace(getenv("DATA_DIR")),
		TZ:                  strings.TrimSpace(getenv("TZ")),
	}

	// Required plain settings.
	required := []struct {
		key   string
		value string
	}{
		{"PUBLIC_URL", cfg.PublicURL},
		{"OIDC_ISSUER", cfg.OIDCIssuer},
		{"OIDC_CLIENT_ID", cfg.OIDCClientID},
		{"OIDC_CLIENT_SECRET", cfg.OIDCClientSecret},
		{"SESSION_SECRET", getenv("SESSION_SECRET")},
		{"TOKEN_ENCRYPTION_KEY", getenv("TOKEN_ENCRYPTION_KEY")},
		{"TODOIST_CLIENT_ID", cfg.TodoistClientID},
		{"TODOIST_CLIENT_SECRET", cfg.TodoistClientSecret},
		{"VAPID_PUBLIC_KEY", cfg.VAPIDPublicKey},
		{"VAPID_PRIVATE_KEY", cfg.VAPIDPrivateKey},
		{"VAPID_SUBJECT", cfg.VAPIDSubject},
	}
	for _, r := range required {
		if r.value == "" {
			fail("%s is required", r.key)
		}
	}

	if cfg.PublicURL != "" {
		if err := validateHTTPSURL(cfg.PublicURL, false); err != nil {
			fail("PUBLIC_URL %s", err)
		}
	}
	if cfg.OIDCIssuer != "" {
		if err := validateHTTPSURL(cfg.OIDCIssuer, false); err != nil {
			fail("OIDC_ISSUER %s", err)
		}
	}

	cfg.SessionSecret = []byte(getenv("SESSION_SECRET"))

	if raw := getenv("TOKEN_ENCRYPTION_KEY"); raw != "" {
		key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(raw))
		if err != nil {
			if key2, err2 := base64.RawURLEncoding.DecodeString(strings.TrimSpace(raw)); err2 == nil {
				key = key2
				err = nil
			}
		}
		if err != nil {
			fail("TOKEN_ENCRYPTION_KEY must be base64-encoded (32 bytes)")
		} else if len(key) != 32 {
			fail("TOKEN_ENCRYPTION_KEY must decode to exactly 32 bytes")
		} else {
			cfg.TokenEncryptionKey = key
		}
	}

	// Defaults that depend on PUBLIC_URL.
	base := strings.TrimRight(cfg.PublicURL, "/")
	if cfg.OIDCRedirectURL == "" && base != "" {
		cfg.OIDCRedirectURL = base + "/auth/callback"
	}
	if cfg.TodoistRedirectURL == "" && base != "" {
		cfg.TodoistRedirectURL = base + "/todoist/callback"
	}
	if cfg.TodoistFilter == "" {
		cfg.TodoistFilter = "today | overdue"
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = ":8080"
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "/data"
	}
	if cfg.TZ == "" {
		cfg.TZ = "UTC"
	}
	if cfg.OIDCRedirectURL != "" {
		if err := validateHTTPSURL(cfg.OIDCRedirectURL, false); err != nil {
			fail("OIDC_REDIRECT_URL %s", err)
		}
	}
	if cfg.TodoistRedirectURL != "" {
		if err := validateHTTPSURL(cfg.TodoistRedirectURL, false); err != nil {
			fail("TODOIST_REDIRECT_URL %s", err)
		}
	}
	if cfg.VAPIDSubject != "" {
		if !strings.HasPrefix(cfg.VAPIDSubject, "mailto:") && !strings.HasPrefix(cfg.VAPIDSubject, "https://") {
			fail("VAPID_SUBJECT must be a mailto: or https: URL")
		}
	}

	// Allowed emails.
	if raw := getenv("OIDC_ALLOWED_EMAILS"); strings.TrimSpace(raw) != "" {
		for _, e := range strings.Split(raw, ",") {
			if e = strings.TrimSpace(e); e != "" {
				cfg.OIDCAllowedEmails = append(cfg.OIDCAllowedEmails, e)
			}
		}
	}

	// Durations.
	dur := func(key, def string) time.Duration {
		raw := strings.TrimSpace(getenv(key))
		if raw == "" {
			raw = def
		}
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			fail("%s must be a positive duration such as 25m", key)
			return 0
		}
		return d
	}
	cfg.DefaultDuration = dur("DEFAULT_DURATION", "25m")
	cfg.MinDuration = dur("MIN_DURATION", "1m")
	cfg.MaxDuration = dur("MAX_DURATION", "8h")
	if cfg.MinDuration > 0 && cfg.MaxDuration > 0 && cfg.MinDuration > cfg.MaxDuration {
		fail("MIN_DURATION must not exceed MAX_DURATION")
	}
	if cfg.DefaultDuration > 0 && cfg.MaxDuration > 0 && cfg.DefaultDuration > cfg.MaxDuration {
		fail("DEFAULT_DURATION must not exceed MAX_DURATION")
	}
	if cfg.DefaultDuration > 0 && cfg.MinDuration > 0 && cfg.DefaultDuration < cfg.MinDuration {
		fail("DEFAULT_DURATION must be at least MIN_DURATION")
	}

	// Time zone.
	loc, err := time.LoadLocation(cfg.TZ)
	if err != nil {
		fail("TZ must be a valid IANA time zone name")
	} else {
		cfg.Location = loc
	}

	if len(problems) > 0 {
		return nil, &ValidationError{Problems: problems}
	}
	return cfg, nil
}

func validateHTTPSURL(raw string, allowPath bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("must be an absolute https URL")
	}
	if !allowPath && u.RawQuery != "" {
		return fmt.Errorf("must not contain a query string")
	}
	return nil
}
