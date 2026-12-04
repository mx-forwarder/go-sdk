package mxforwarder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	clockSkew         = 5 * time.Second
	maxServerWait     = 25 * time.Second
	maxCount          = 100
	requestGrace      = 15 * time.Second
	transientPause    = time.Second
	noPauseDur        = 250 * time.Millisecond
	defaultTimeout    = 60 * time.Second
	defaultWithin     = 5 * time.Second
	defaultRetryAfter = 5 * time.Second
	// earlySlack is the max slack for classifying an answer as "early".
	// An answer is early when: elapsed < waitRequested - min(earlySlack, waitRequested/10).
	earlySlack = time.Second
)

var transientStatuses = map[int]bool{500: true, 502: true, 503: true, 504: true}

// Inbox is a handle for a test inbox. Handles may be shared across goroutines.
type Inbox struct {
	ID    string
	Label string
	// Tag is the handle's default tag for Address, waits, Purge and Ingest.
	Tag string
	// WebhookSecret is set on handles returned by CreateInbox when the server
	// includes a webhook_secret in the response. Use it with VerifyWebhook.
	WebhookSecret string

	email string
	http  *httpClient
	now   func() time.Time

	mu      sync.Mutex
	since   map[string]time.Time // key: tag, or "" for untagged
	created time.Time
}

func newInbox(h *httpClient, id, email, tag, label string, now func() time.Time) *Inbox {
	return &Inbox{
		ID:      id,
		Label:   label,
		Tag:     tag,
		email:   strings.ToLower(email),
		http:    h,
		now:     now,
		since:   make(map[string]time.Time),
		created: now().Add(-clockSkew),
	}
}

// Email returns the full inbox address (e.g. "qa-7f3k2@mx-inbox.dev").
// Returns an error if the handle was created without an address.
func (inbox *Inbox) Email() (string, error) {
	if inbox.email == "" {
		return "", fmt.Errorf("inbox %s has no address: use GetInbox or Client.Inbox with WithEmail", inbox.ID)
	}
	return inbox.email, nil
}

// Address returns the inbox address for the given tag, e.g. "qa-7f3k2+signup@mx-inbox.dev".
// Pass no argument to use the handle's default tag. Calling Address records the start time
// for this tag; subsequent waits see only mail received since then (minus 5 s skew).
func (inbox *Inbox) Address(tag ...string) (string, error) {
	t := inbox.Tag
	if len(tag) > 0 {
		// User explicitly passed a tag (even "") — validate it.
		t = tag[0]
		if err := assertTag(t, "tag"); err != nil {
			return "", err
		}
	} else if t != "" {
		// Using handle's default — only validate when non-empty.
		if err := assertTag(t, "tag"); err != nil {
			return "", err
		}
	}

	// Check inbox has an email before recording the start time.
	email, err := inbox.Email()
	if err != nil {
		return "", err
	}

	key := t
	inbox.mu.Lock()
	if _, ok := inbox.since[key]; !ok {
		inbox.since[key] = inbox.now().Add(-clockSkew)
	}
	inbox.mu.Unlock()

	if t == "" {
		return email, nil
	}
	local, domain, hasDomain := strings.Cut(email, "@")
	if !hasDomain {
		return email + "+" + t, nil
	}
	return local + "+" + t + "@" + domain, nil
}

// WaitForEmail waits for the first email matching filters and returns it.
func (inbox *Inbox) WaitForEmail(ctx context.Context, filters Filters, opts WaitOptions) (*Email, error) {
	emails, err := inbox.WaitForEmails(ctx, filters, WaitManyOptions{WaitOptions: opts, Count: 1})
	if err != nil {
		return nil, err
	}
	return emails[0], nil
}

// WaitForEmails waits for opts.Count (default 1) matching emails, oldest-first.
// Returns WaitTimeoutError with the partial list when the deadline is exceeded.
func (inbox *Inbox) WaitForEmails(ctx context.Context, filters Filters, opts WaitManyOptions) ([]*Email, error) {
	count := opts.Count
	if count == 0 {
		count = 1
	}
	if count < 1 || count > maxCount {
		return nil, fmt.Errorf("count must be 1 to %d", maxCount)
	}

	checkOnce := opts.Timeout == CheckOnce
	if !checkOnce && opts.Timeout < 0 {
		return nil, fmt.Errorf("timeout must be >= 0 (or CheckOnce for an immediate check)")
	}
	timeout := opts.Timeout
	if checkOnce {
		timeout = 0
	} else if timeout == 0 {
		timeout = defaultTimeout
	}

	query, effectiveTag, err := inbox.buildQuery(filters)
	if err != nil {
		return nil, err
	}
	since := inbox.sinceFor(filters, effectiveTag, opts.Since)
	keep := clientFilter(filters)
	deadline := inbox.now().Add(timeout)
	if checkOnce {
		deadline = inbox.now()
	}

	seen := make(map[string]struct{})
	var found []*Email
	var limitReached string
	var lastErr error
	lastChance := false
	// answeredAt is the time the last valid (non-failed) answer arrived.
	// -infinity equivalent: use a zero time.
	var answeredAt time.Time
	// saturated: last 200 had as many rows as we requested AND brought new IDs.
	saturated := false

	for first := true; ; first = false {
		remaining := deadline.Sub(inbox.now())
		if !first && remaining <= 0 && !saturated {
			// Stop only when the last answer arrived at or after the deadline (R1).
			if lastErr == nil && !answeredAt.IsZero() && !answeredAt.Before(deadline) {
				break
			}
			// Unanswered or answered before the deadline: one last immediate check.
			if lastChance {
				break
			}
			lastChance = true
		}

		want := len(seen) + (count - len(found))
		if want > maxCount {
			return nil, fmt.Errorf(
				"over %d emails matched server-side filters but not client-side ones (FromRegexp, SubjectRegexp or Match): narrow them with Tag, To or a Subject string",
				maxCount-count)
		}

		// Round to ms to avoid truncation artefacts with real clocks.
		remMs := remaining.Round(time.Millisecond).Milliseconds()
		if remMs < 0 {
			remMs = 0
		}
		res, fatal := inbox.doWait(ctx, since, query, want, remMs, false, deadline)
		if fatal != nil {
			return nil, fatal
		}
		if res.failed != nil {
			lastErr = res.failed
			saturated = false
			continue
		}
		lastErr = nil
		answeredAt = res.answeredAt

		prevSeen := len(seen)
		for _, em := range res.body.Emails {
			if _, ok := seen[em.ID]; ok {
				continue
			}
			seen[em.ID] = struct{}{}
			if keep == nil || keep(em) {
				found = append(found, em)
			}
		}
		if len(found) >= count {
			return found[:count], nil
		}

		if res.status == 408 {
			if res.body.LimitReached != "" && limitReached == "" {
				limitReached = res.body.LimitReached
			}
		}

		// Saturated: last 200 had a full page AND brought new IDs (R4).
		saturated = keep != nil && res.status == 200 && len(res.body.Emails) >= want && len(seen) > prevSeen

		// Floor pause only for early no-progress responses (R5).
		if !saturated && len(seen) == prevSeen && (res.status == 200 || res.early) {
			d := noPauseDur
			if rem := deadline.Sub(inbox.now()); rem < d {
				d = rem
			}
			if d > 0 {
				if sErr := sleepCtx(ctx, d); sErr != nil {
					return nil, sErr
				}
			}
		}
	}

	msg := fmt.Sprintf("timed out after %s waiting for %d email(s) in %s matching %s: got %d",
		timeout, count, inbox.ID, describeFilters(filters, effectiveTag), len(found))
	if limitReached != "" {
		msg += fmt.Sprintf("; the account hit its %s cap, so mail is being refused", limitReached)
	}
	if lastErr != nil {
		msg += fmt.Sprintf("; the server did not answer the last check (%s)", lastErr)
	}
	return nil, &WaitTimeoutError{Received: found, LimitReached: limitReached, Cause: lastErr, msg: msg}
}

// ExpectNoEmail resolves when no matching email arrives within opts.Within (default 5 s).
// Returns UnexpectedEmailError if a matching email arrives.
// Returns the last API error when the server never confirmed the full window (429, 5xx, network).
// Returns WaitTimeoutError (LimitReached set) when an account cap refuses mail.
func (inbox *Inbox) ExpectNoEmail(ctx context.Context, filters Filters, opts ExpectNoEmailOptions) error {
	checkOnce := opts.Within == CheckOnce
	if !checkOnce && opts.Within < 0 {
		return fmt.Errorf("within must be >= 0 (or CheckOnce for an immediate check)")
	}
	within := opts.Within
	if checkOnce {
		within = 0
	} else if within == 0 {
		within = defaultWithin
	}

	_, effectiveTag, err := inbox.buildQuery(filters)
	if err != nil {
		return err
	}

	// Client-side filters: the server can't confirm "none", so look for one and invert.
	// Pass through CheckOnce (or the computed within) as the timeout.
	if hasClientFilter(filters) {
		var waitTimeout time.Duration
		if checkOnce {
			waitTimeout = CheckOnce
		} else {
			waitTimeout = within
		}
		emails, werr := inbox.WaitForEmails(ctx, filters, WaitManyOptions{
			WaitOptions: WaitOptions{Timeout: waitTimeout, Since: opts.Since},
			Count:       1,
		})
		if werr == nil {
			return &UnexpectedEmailError{
				Emails: emails,
				msg:    unexpectedMsg(inbox.ID, filters, effectiveTag, emails),
			}
		}
		var te *WaitTimeoutError
		if errors.As(werr, &te) {
			if te.Cause != nil {
				return te.Cause
			}
			if te.LimitReached != "" {
				return te
			}
			return nil // timed out with no match = good
		}
		return werr
	}

	// Server-filtered path: passes only on a valid 200 expect=none answer at or after the deadline.
	query, _, _ := inbox.buildQuery(filters)
	since := inbox.sinceFor(filters, effectiveTag, opts.Since)
	deadline := inbox.now().Add(within)
	if checkOnce {
		deadline = inbox.now()
	}
	var lastErr error
	lastChance := false
	var answeredAt time.Time

	for first := true; ; first = false {
		remaining := deadline.Sub(inbox.now())
		if !first && remaining <= 0 {
			// Pass only when the last answer arrived at or after the deadline (R1).
			if lastErr == nil && !answeredAt.IsZero() && !answeredAt.Before(deadline) {
				return nil
			}
			if checkOnce {
				// No lastChance for CheckOnce: return whatever we have.
				if lastErr != nil {
					return lastErr
				}
				return nil
			}
			if lastChance {
				if lastErr != nil {
					return lastErr
				}
				return fmt.Errorf("expectNoEmail: no answer from the server at the deadline for %s", inbox.ID)
			}
			lastChance = true
		}

		remMs := remaining.Round(time.Millisecond).Milliseconds()
		if remMs < 0 {
			remMs = 0
		}
		res, fatal := inbox.doWait(ctx, since, query, 1, remMs, true, deadline)
		if fatal != nil {
			return fatal
		}
		if res.failed != nil {
			lastErr = res.failed
			continue
		}
		lastErr = nil
		answeredAt = res.answeredAt

		if res.status == 409 || len(res.body.Emails) > 0 {
			return &UnexpectedEmailError{
				Emails: res.body.Emails,
				msg:    unexpectedMsg(inbox.ID, filters, effectiveTag, res.body.Emails),
			}
		}
		if res.body.LimitReached != "" {
			return &WaitTimeoutError{
				LimitReached: res.body.LimitReached,
				msg: fmt.Sprintf("can't confirm no email in %s matching %s; the account hit its %s cap, so mail is being refused",
					inbox.ID, describeFilters(filters, effectiveTag), res.body.LimitReached),
			}
		}

		// Floor pause only for early responses (R5).
		if res.early {
			if rem := deadline.Sub(inbox.now()); rem > 0 {
				d := noPauseDur
				if rem < d {
					d = rem
				}
				if sErr := sleepCtx(ctx, d); sErr != nil {
					return sErr
				}
			}
		}
	}
}

// Purge deletes mail from the inbox. By default it uses the handle's tag.
// Set opts.Tag to a pointer-to-empty-string to purge the entire inbox.
func (inbox *Inbox) Purge(ctx context.Context, opts PurgeOptions) (*PurgeResult, error) {
	q := url.Values{}
	tag := inbox.Tag
	if opts.Tag != nil {
		tag = *opts.Tag
	}
	if tag != "" {
		if err := assertTag(tag, "tag"); err != nil {
			return nil, err
		}
		q.Set("tag", tag)
	}
	if !opts.Before.IsZero() {
		q.Set("before", opts.Before.UTC().Format(time.RFC3339Nano))
	}
	resp, err := inbox.http.doJSON(ctx, "DELETE", "/api/addresses/"+url.PathEscape(inbox.ID)+"/emails", q, nil)
	if err != nil {
		return nil, err
	}
	var result PurgeResult
	if err := resp.decode(&result); err != nil {
		return nil, err
	}
	return &result, nil
}

// SendTestEmail ingests a JSON message via HTTP (no SMTP needed).
func (inbox *Inbox) SendTestEmail(ctx context.Context, msg TestEmail, opts IngestOptions) (*IngestResult, error) {
	q, err := inbox.ingestQuery(opts)
	if err != nil {
		return nil, err
	}
	resp, err := inbox.http.doJSON(ctx, "POST", "/api/addresses/"+url.PathEscape(inbox.ID)+"/messages", q, msg)
	if err != nil {
		return nil, err
	}
	var result IngestResult
	if err := resp.decode(&result); err != nil {
		return nil, err
	}
	return &result, nil
}

// Ingest ingests a raw RFC 822 message.
func (inbox *Inbox) Ingest(ctx context.Context, raw []byte, opts IngestOptions) (*IngestResult, error) {
	q, err := inbox.ingestQuery(opts)
	if err != nil {
		return nil, err
	}
	resp, err := inbox.http.doRaw(ctx, "POST", "/api/addresses/"+url.PathEscape(inbox.ID)+"/messages", q, raw, "message/rfc822")
	if err != nil {
		return nil, err
	}
	var result IngestResult
	if err := resp.decode(&result); err != nil {
		return nil, err
	}
	return &result, nil
}

// Delete permanently removes the inbox and all its mail (requires an admin key).
func (inbox *Inbox) Delete(ctx context.Context) error {
	_, err := inbox.http.doJSON(ctx, "DELETE", "/api/addresses/"+url.PathEscape(inbox.ID), nil, nil)
	return err
}

// --- internal ---

type waitBody struct {
	Emails       []*Email `json:"emails"`
	Next         string   `json:"next"`
	WaitedMS     int64    `json:"waited_ms"`
	LimitReached string   `json:"limit_reached"`
}

type doWaitResult struct {
	ok         bool
	status     int
	body       waitBody
	early      bool      // true when the answer arrived well before the requested wait
	answeredAt time.Time // when this result was received
	failed     error     // set when ok=false (retriable; sleep already done)
}

// doWait makes one server-side wait. Retriable failures are slept off and returned as failed.
// Fatal errors (non-retriable, ctx cancelled) are returned as the second value.
func (inbox *Inbox) doWait(ctx context.Context, since string, query url.Values, count int, remainingMs int64, expectNone bool, deadline time.Time) (doWaitResult, error) {
	waitDur := time.Duration(remainingMs) * time.Millisecond
	if waitDur > maxServerWait {
		waitDur = maxServerWait
	}

	q := make(url.Values, len(query)+5)
	for k, v := range query {
		q[k] = v
	}
	q.Set("since", since)
	if expectNone {
		q.Set("expect", "none")
	} else {
		q.Set("count", strconv.Itoa(count))
	}
	// Timeout in seconds: format without trailing zeros.
	timeoutSecs := float64(waitDur.Milliseconds()) / 1000
	q.Set("timeout", strconv.FormatFloat(timeoutSecs, 'f', -1, 64))

	// Mode-specific accepted statuses: 408 for normal waits, 409 for expect=none.
	var accepted int
	if expectNone {
		accepted = 409
	} else {
		accepted = 408
	}

	reqCtx, cancel := context.WithTimeout(ctx, waitDur+requestGrace)
	defer cancel()

	started := inbox.now()
	resp, err := inbox.http.doJSON(reqCtx, "GET", "/api/emails/wait", q, nil, accepted)
	isMalformed := false
	if err == nil {
		// Exact status per mode: another 2xx (a proxy's 201 or 204) is an error at once, never a pass.
		if resp.status != 200 && resp.status != accepted {
			return doWaitResult{}, &APIError{
				Status:     resp.status,
				RetryAfter: -1,
				msg:        fmt.Sprintf("GET /api/emails/wait → %d: unexpected status", resp.status),
			}
		} else {
			body, bodyErr := decodeWaitBody(resp.raw)
			if bodyErr != nil {
				err = bodyErr
				isMalformed = true
			} else {
				elapsed := inbox.now().Sub(started)
				slack := min(earlySlack, waitDur/10)
				early := waitDur > 0 && elapsed < waitDur-slack
				return doWaitResult{
					ok:         true,
					status:     resp.status,
					body:       body,
					early:      early,
					answeredAt: inbox.now(),
				}, nil
			}
		}
	}

	// Outer context cancelled → fatal (caller cancellation is never retried).
	if ctx.Err() != nil {
		return doWaitResult{}, ctx.Err()
	}

	// Classify: retriable or fatal?
	var pause time.Duration
	var apiErr *APIError
	if isMalformed {
		// R3/Go-only: malformed accepted response → 1s transient pause (bounded by deadline).
		pause = transientPause
	} else if errors.As(err, &apiErr) {
		switch {
		case apiErr.Status == 429:
			pause = retryAfterDur(apiErr)
		case transientStatuses[apiErr.Status]:
			pause = transientPause
		default:
			return doWaitResult{}, err
		}
	} else if isBodyOrNetworkError(err) {
		pause = transientPause
	} else {
		return doWaitResult{}, err
	}

	// Cap sleep to remaining time computed AFTER the request (R, E4).
	afterRemaining := deadline.Sub(inbox.now())
	if afterRemaining <= 0 {
		// Past deadline — don't sleep.
		return doWaitResult{failed: err}, nil
	}
	if pause > afterRemaining {
		pause = afterRemaining
	}
	if pause > 0 {
		if sErr := sleepCtx(ctx, pause); sErr != nil {
			return doWaitResult{}, sErr
		}
	}
	return doWaitResult{failed: err}, nil
}

// decodeWaitBody validates and decodes a wait response body.
// Every element must be a JSON object with a non-empty string "id".
func decodeWaitBody(raw json.RawMessage) (waitBody, error) {
	// First pass: check the shape of the emails field.
	var partial struct {
		Emails []json.RawMessage `json:"emails"`
	}
	if err := json.Unmarshal(raw, &partial); err != nil {
		return waitBody{}, fmt.Errorf("malformed wait response: %w", err)
	}
	// {} or null is not "no email": `"emails": []` decodes to a non-nil slice.
	if partial.Emails == nil {
		return waitBody{}, errors.New("malformed wait response: no emails array")
	}
	// Validate every row is an object with a non-empty id.
	for i, row := range partial.Emails {
		trimmed := strings.TrimSpace(string(row))
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return waitBody{}, fmt.Errorf("malformed wait response: emails[%d] is not an object", i)
		}
		var rowCheck struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(row, &rowCheck); err != nil || rowCheck.ID == "" {
			return waitBody{}, fmt.Errorf("malformed wait response: emails[%d] is missing a non-empty id", i)
		}
	}
	var body waitBody
	if err := json.Unmarshal(raw, &body); err != nil {
		return waitBody{}, fmt.Errorf("malformed wait response: %w", err)
	}
	return body, nil
}

func (inbox *Inbox) buildQuery(filters Filters) (url.Values, string, error) {
	if filters.Tag != "" {
		if err := assertTag(filters.Tag, "tag"); err != nil {
			return nil, "", err
		}
	}
	if filters.TagPrefix != "" {
		if err := assertTag(filters.TagPrefix, "tagPrefix"); err != nil {
			return nil, "", err
		}
	}
	if filters.To != "" {
		if toTag, ok := TagOfAddress(filters.To); ok {
			if err := assertTag(toTag, "tag in To address"); err != nil {
				return nil, "", err
			}
		}
	}

	var effectiveTag string
	if filters.Tag != "" {
		effectiveTag = filters.Tag
	} else if filters.To == "" && filters.TagPrefix == "" {
		effectiveTag = inbox.Tag
	}

	// Validate the effective tag (catches bad inbox.Tag values).
	if effectiveTag != "" {
		if err := assertTag(effectiveTag, "tag"); err != nil {
			return nil, "", err
		}
	}

	q := url.Values{}
	q.Set("address_id", inbox.ID)
	if effectiveTag != "" {
		q.Set("tag", effectiveTag)
	}
	if filters.TagPrefix != "" {
		q.Set("tag_prefix", filters.TagPrefix)
	}
	if filters.To != "" {
		q.Set("to", filters.To)
	}
	// String From/Subject are server-side; regexp variants are client-side only.
	if filters.From != "" && filters.FromRegexp == nil {
		q.Set("from", filters.From)
	}
	if filters.Subject != "" && filters.SubjectRegexp == nil {
		q.Set("subject", filters.Subject)
	}
	if filters.Q != "" {
		q.Set("q", filters.Q)
	}
	if filters.HasAttachments != nil {
		if *filters.HasAttachments {
			q.Set("has_attachments", "true")
		} else {
			q.Set("has_attachments", "false")
		}
	}
	return q, effectiveTag, nil
}

func (inbox *Inbox) sinceFor(filters Filters, effectiveTag string, explicit Since) string {
	if !explicit.isZero() {
		return explicit.String()
	}
	key := effectiveTag
	if key == "" && filters.To != "" {
		key, _ = TagOfAddress(filters.To)
	}

	inbox.mu.Lock()
	t, ok := inbox.since[key]
	inbox.mu.Unlock()

	if !ok {
		return inbox.created.UTC().Format(time.RFC3339Nano)
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func (inbox *Inbox) ingestQuery(opts IngestOptions) (url.Values, error) {
	tag := opts.Tag
	if tag == "" {
		tag = inbox.Tag
	}
	q := url.Values{}
	if tag != "" {
		if err := assertTag(tag, "tag"); err != nil {
			return nil, err
		}
		q.Set("tag", tag)
	}
	return q, nil
}

// clientFilter returns a function that tests an email against client-side filters (nil if none).
func clientFilter(f Filters) func(*Email) bool {
	type chk func(*Email) bool
	var checks []chk
	if f.FromRegexp != nil {
		re := f.FromRegexp
		checks = append(checks, func(e *Email) bool {
			// R11: fall back to envelope_from when from_addr is nil or empty.
			addr := e.EnvelopeFrom
			if e.FromAddr != nil && *e.FromAddr != "" {
				addr = *e.FromAddr
			}
			return re.MatchString(addr)
		})
	}
	if f.SubjectRegexp != nil {
		re := f.SubjectRegexp
		checks = append(checks, func(e *Email) bool {
			if e.Subject == nil {
				return re.MatchString("")
			}
			return re.MatchString(*e.Subject)
		})
	}
	if f.Match != nil {
		fn := f.Match
		checks = append(checks, fn)
	}
	if len(checks) == 0 {
		return nil
	}
	return func(e *Email) bool {
		for _, c := range checks {
			if !c(e) {
				return false
			}
		}
		return true
	}
}

func hasClientFilter(f Filters) bool {
	return f.FromRegexp != nil || f.SubjectRegexp != nil || f.Match != nil
}

func describeFilters(f Filters, effectiveTag string) string {
	parts := []string{fmt.Sprintf("tag=%q", effectiveTag)}
	if f.To != "" {
		parts = append(parts, fmt.Sprintf("to=%q", f.To))
	}
	if f.From != "" {
		parts = append(parts, fmt.Sprintf("from=%q", f.From))
	}
	if f.Subject != "" {
		parts = append(parts, fmt.Sprintf("subject=%q", f.Subject))
	}
	if f.FromRegexp != nil {
		parts = append(parts, fmt.Sprintf("from_regexp=%v", f.FromRegexp))
	}
	if f.SubjectRegexp != nil {
		parts = append(parts, fmt.Sprintf("subject_regexp=%v", f.SubjectRegexp))
	}
	return "{" + strings.Join(parts, " ") + "}"
}

func unexpectedMsg(id string, f Filters, effectiveTag string, emails []*Email) string {
	subjects := make([]string, 0, len(emails))
	for _, e := range emails {
		if e.Subject != nil {
			subjects = append(subjects, fmt.Sprintf("%q", *e.Subject))
		} else {
			subjects = append(subjects, "<no subject>")
		}
	}
	return fmt.Sprintf("expected no email in %s matching %s, got %d: %s",
		id, describeFilters(f, effectiveTag), len(emails), strings.Join(subjects, ", "))
}

func retryAfterDur(e *APIError) time.Duration {
	// RetryAfter == -1 means header absent or invalid; use the default.
	if e.RetryAfter >= 0 {
		return e.RetryAfter
	}
	return defaultRetryAfter
}

// isBodyOrNetworkError reports whether err is a retriable body-read or network error.
// Caller ctx cancellation is handled separately and is never retriable.
func isBodyOrNetworkError(err error) bool {
	// Explicit body-read wrapper.
	var bre *bodyReadError
	if errors.As(err, &bre) {
		return true
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	// Local configuration errors first: *url.Error is also a net.Error.
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		s := urlErr.Err.Error()
		if strings.HasPrefix(s, "unsupported protocol") || strings.Contains(s, "invalid header") {
			return false
		}
	}
	// net.Error covers timeouts and temporary errors (e.g. per-request deadline exceeded).
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	return errors.As(err, &urlErr)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
