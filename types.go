package mxforwarder

import (
	"regexp"
	"time"
)

// CheckOnce is a Timeout/Within sentinel that makes exactly one immediate check
// (timeout=0 sent to the server) rather than waiting up to the default 60 s.
// Use it when you want a single non-blocking poll:
//
//	email, err := inbox.WaitForEmail(ctx, filters, mxforwarder.WaitOptions{Timeout: mxforwarder.CheckOnce})
const CheckOnce time.Duration = -time.Nanosecond

// Since specifies the start of a wait window.
// The zero value means "use the handle's recorded start time".
// Use SinceTime, SinceEpochMs, or SinceCursor to create one.
type Since struct{ val string }

// SinceTime creates a Since from a time.Time. Zero time returns the zero Since.
func SinceTime(t time.Time) Since {
	if t.IsZero() {
		return Since{}
	}
	return Since{t.UTC().Format(time.RFC3339Nano)}
}

// SinceEpochMs creates a Since from an epoch millisecond value.
func SinceEpochMs(ms int64) Since { return SinceTime(time.UnixMilli(ms)) }

// SinceCursor creates a Since from a next-cursor returned by a previous wait.
func SinceCursor(cursor string) Since { return Since{cursor} }

func (s Since) isZero() bool   { return s.val == "" }
func (s Since) String() string { return s.val }

// Filters selects emails on the server and/or client.
// String fields filter on the server; Regexp fields and Match filter client-side.
type Filters struct {
	// Tag filters by exact tag. Default: the handle's tag.
	Tag string
	// TagPrefix filters by tag prefix. Setting this clears the handle's default tag.
	TagPrefix string
	// To filters by envelope recipient or any To/Cc address, case-insensitive.
	// Setting this also clears the handle's default tag.
	To string
	// From filters by exact From address or envelope sender (server-side).
	From string
	// Subject filters by subject contains (server-side).
	Subject string
	// Q is a full-text search query.
	Q string
	// HasAttachments filters by attachment presence. nil = no filter.
	HasAttachments *bool
	// FromRegexp is tested against the From address (client-side). If set, From is ignored.
	FromRegexp *regexp.Regexp
	// SubjectRegexp is tested against the Subject (client-side). If set, Subject is ignored.
	SubjectRegexp *regexp.Regexp
	// Match is an arbitrary client-side filter.
	Match func(*Email) bool
}

// WaitOptions controls a WaitForEmail or WaitForEmails call.
type WaitOptions struct {
	// Timeout is the total wait budget. Zero means 60 s (the default).
	// Use CheckOnce for a single immediate check.
	// Negative values other than CheckOnce are invalid.
	Timeout time.Duration
	// Since overrides the start of the window. Default: when Address(tag) was first called.
	Since Since
}

// WaitManyOptions is like WaitOptions but adds a count.
type WaitManyOptions struct {
	WaitOptions
	// Count is how many matching emails to wait for (1–100). Default: 1.
	Count int
}

// ExpectNoEmailOptions controls ExpectNoEmail.
type ExpectNoEmailOptions struct {
	// Within is how long nothing may arrive. Zero means 5 s (the default).
	// Use CheckOnce for a single immediate check.
	// Negative values other than CheckOnce are invalid.
	Within time.Duration
	// Since overrides the start of the window.
	Since Since
}

// PurgeOptions controls Purge.
type PurgeOptions struct {
	// Tag specifies which tag to purge. nil = handle's default tag. Pointer to ""  = whole inbox.
	Tag *string
	// Before restricts deletion to mail received at or before this time. Zero = no restriction.
	Before time.Time
}

// PurgeResult is the response from Purge.
type PurgeResult struct {
	Deleted int `json:"deleted"`
	// JobID is set when the purge continues in the background (over 1 000 emails).
	JobID  string `json:"job_id,omitempty"`
	Before string `json:"before"`
}

// TestEmail is the payload for SendTestEmail.
type TestEmail struct {
	From    string   `json:"from"`
	To      []string `json:"to,omitempty"`
	CC      []string `json:"cc,omitempty"`
	Subject string   `json:"subject,omitempty"`
	Text    string   `json:"text,omitempty"`
	HTML    string   `json:"html,omitempty"`
}

// IngestOptions controls SendTestEmail and Ingest.
type IngestOptions struct {
	// Tag overrides the handle's default tag.
	Tag string
}

// IngestResult is the response from SendTestEmail and Ingest.
type IngestResult struct {
	EmailID string `json:"email_id"`
}

// CreateInboxParams are the parameters for Client.CreateInbox.
type CreateInboxParams struct {
	Label string
	// Tag becomes the handle's default tag. Must be a valid tag if set.
	Tag        string
	WebhookURL string
}
