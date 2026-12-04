package mxforwarder

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Sentinel errors returned by VerifyWebhook.
var (
	ErrInvalidSignature    = errors.New("invalid webhook signature")
	ErrTimestampOutOfRange = errors.New("webhook timestamp out of tolerance range")
)

const webhookTolerance = 300 * time.Second

// VerifyOption configures VerifyWebhook.
type VerifyOption func(*verifyConfig)

type verifyConfig struct {
	tolerance time.Duration
	now       func() time.Time
}

// WithTolerance overrides the default ±300 s timestamp tolerance.
// A negative duration causes VerifyWebhook to return ErrInvalidTolerance.
func WithTolerance(d time.Duration) VerifyOption {
	return func(c *verifyConfig) { c.tolerance = d }
}

// WithNow overrides the clock used for timestamp validation (useful in tests).
func WithNow(fn func() time.Time) VerifyOption {
	return func(c *verifyConfig) {
		if fn != nil {
			c.now = fn
		}
	}
}

// VerifyWebhook verifies the signature on an MX Forwarder webhook delivery.
//
// It reads the three MX Forwarder headers from h:
//
//	X-MailForwarder-Delivery-ID
//	X-MailForwarder-Timestamp
//	X-MailForwarder-Signature-V2
//
// Header lookup is case-insensitive and works with both net/http canonical headers
// and manually-constructed http.Header map literals using the documented names.
//
// It returns nil when the signature is valid, ErrInvalidSignature when the
// HMAC does not match, ErrTimestampOutOfRange when the timestamp is outside the
// tolerance window, and ErrInvalidTolerance when the configured tolerance is negative.
// An empty secret always returns ErrInvalidSignature.
func VerifyWebhook(body []byte, h http.Header, secret string, opts ...VerifyOption) error {
	cfg := &verifyConfig{tolerance: webhookTolerance, now: time.Now}
	for _, o := range opts {
		o(cfg)
	}

	if cfg.tolerance < 0 {
		return ErrInvalidTolerance
	}

	if secret == "" {
		return ErrInvalidSignature
	}

	deliveryID := whGet(h, "X-MailForwarder-Delivery-ID")
	if deliveryID == "" {
		return ErrInvalidSignature
	}

	timestamp := whGet(h, "X-MailForwarder-Timestamp")

	// Timestamp must be pure ASCII digits (no sign, no decimal).
	if !isASCIIDigits(timestamp) {
		return ErrTimestampOutOfRange
	}
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return ErrTimestampOutOfRange
	}

	// Compare at full clock precision (sub-second now is supported).
	tsTime := time.Unix(ts, 0)
	age := cfg.now().Sub(tsTime)
	if age > cfg.tolerance || age < -cfg.tolerance {
		return ErrTimestampOutOfRange
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(deliveryID + "." + timestamp + "."))
	mac.Write(body)
	expected := []byte(hex.EncodeToString(mac.Sum(nil)))

	// Collect all signature header values (handles multiple header lines from HTTP/2
	// or rotation with two v2= entries). whValues is comma-joined for splitting.
	sigHeader := strings.Join(whValues(h, "X-MailForwarder-Signature-V2"), ",")
	for _, part := range strings.Split(sigHeader, ",") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "v2=") {
			if hmac.Equal([]byte(part[3:]), expected) {
				return nil
			}
		}
	}
	return ErrInvalidSignature
}

// whGet is a case-insensitive single-value header reader.
// It handles both canonical net/http headers and raw map literals with the
// documented (non-canonical) header names, e.g. "X-MailForwarder-Delivery-ID".
func whGet(h http.Header, key string) string {
	// Fast path: standard canonical lookup.
	if v := h.Get(key); v != "" {
		return v
	}
	// Check if the canonical key is present but with an empty value
	// (e.g. h.Set("X-MailForwarder-Delivery-ID", "")), which h.Get returns as "".
	// In that case we don't need the scan: "" is the right answer.
	//
	// Slow path: case-insensitive scan for non-canonical map keys.
	keyLower := strings.ToLower(key)
	for k, v := range h {
		if strings.ToLower(k) == keyLower {
			if len(v) > 0 {
				return v[0]
			}
			return ""
		}
	}
	return ""
}

// whValues returns all values for key, case-insensitively, merging values from
// all matching map entries (e.g. both "X-Foo" and "x-foo" keys). R10.
func whValues(h http.Header, key string) []string {
	keyLower := strings.ToLower(key)
	var out []string
	for k, v := range h {
		if strings.ToLower(k) == keyLower {
			out = append(out, v...)
		}
	}
	return out
}

// isASCIIDigits reports whether s is non-empty and contains only '0'–'9'.
func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
