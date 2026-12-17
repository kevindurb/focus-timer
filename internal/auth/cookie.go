package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"
)

// ErrInvalidSession marks a missing, malformed, tampered, or expired cookie.
var ErrInvalidSession = errors.New("invalid session cookie")

// signSession produces value || "." || base64(HMAC-SHA256(value)), where value
// is user_id|issued_at|expires_at in Unix seconds.
func (a *Auth) signSession(userID int64, now time.Time) string {
	issued := now.Unix()
	expires := now.Add(sessionTTL).Unix()
	payload := strconv.FormatInt(userID, 10) + "|" +
		strconv.FormatInt(issued, 10) + "|" +
		strconv.FormatInt(expires, 10)
	mac := hmac.New(sha256.New, a.cfg.SessionSecret)
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." +
		base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// parseSession verifies the signature and expiry and returns the user id.
func (a *Auth) parseSession(value string, now time.Time) (int64, bool) {
	parts := strings.Split(value, ".")
	if len(parts) != 2 {
		return 0, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return 0, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0, false
	}
	mac := hmac.New(sha256.New, a.cfg.SessionSecret)
	mac.Write(payload)
	if subtle.ConstantTimeCompare(sig, mac.Sum(nil)) != 1 {
		return 0, false
	}

	fields := strings.Split(string(payload), "|")
	if len(fields) != 3 {
		return 0, false
	}
	userID, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || userID <= 0 {
		return 0, false
	}
	expires, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		return 0, false
	}
	if now.Unix() >= expires {
		return 0, false
	}
	return userID, true
}

// SessionToken returns a signed session cookie value for the account. Browsers
// only receive this from the callback handler; tests and trusted tooling use it
// to mint a session without a full login round-trip.
func (a *Auth) SessionToken(userID int64, now time.Time) string {
	return a.signSession(userID, now)
}
