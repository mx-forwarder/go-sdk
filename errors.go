package mxforwarder

import (
	"encoding/json"
	"time"
)

// APIError is returned for non-2xx responses.
type APIError struct {
	Status int
	// Code is the API's machine-readable code, e.g. "too_many_waits". Empty when absent.
	Code string
	// Body is the raw response body (API key redacted).
	Body json.RawMessage
	// RetryAfter is the value of the Retry-After header. -1 means the header was absent
	// or invalid; use it only to inspect the value, not to decide whether to retry.
	RetryAfter time.Duration
	msg        string
}

func (e *APIError) Error() string { return e.msg }

// WaitTimeoutError is returned by WaitForEmail/WaitForEmails when the timeout expires.
//
// Use errors.As to test for WaitTimeoutError before testing for *APIError, because
// WaitTimeoutError.Unwrap() exposes the last check's error (which may be an *APIError).
//
// Received holds any emails matched so far. LimitReached is set when an account cap
// refused mail. Cause is set when the last check got no answer (retryable error).
type WaitTimeoutError struct {
	Received     []*Email
	LimitReached string
	Cause        error
	msg          string
}

func (e *WaitTimeoutError) Error() string { return e.msg }
func (e *WaitTimeoutError) Unwrap() error { return e.Cause }

// UnexpectedEmailError is returned by ExpectNoEmail when a matching email arrives.
type UnexpectedEmailError struct {
	Emails []*Email
	msg    string
}

func (e *UnexpectedEmailError) Error() string { return e.msg }

// ErrInvalidTolerance is returned by VerifyWebhook when WithTolerance is called
// with a negative duration.
var ErrInvalidTolerance = errInvalidTolerance("webhook tolerance must be finite and non-negative")

type errInvalidTolerance string

func (e errInvalidTolerance) Error() string { return string(e) }
