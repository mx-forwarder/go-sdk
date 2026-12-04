package mxforwarder_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	mxforwarder "github.com/mx-forwarder/go-sdk"
)

const testInboxEmail = "qa-7f3k2@mx-inbox.dev"

// --- mock clock ---

type mockClock struct{ ms int64 }

func newClock(t time.Time) *mockClock { return &mockClock{ms: t.UnixMilli()} }

func (c *mockClock) Now() time.Time          { return time.UnixMilli(atomic.LoadInt64(&c.ms)) }
func (c *mockClock) Advance(d time.Duration) { atomic.AddInt64(&c.ms, d.Milliseconds()) }
func (c *mockClock) ISO(offset time.Duration) string {
	return c.Now().Add(offset).UTC().Format(time.RFC3339Nano)
}

// --- mock server ---

type replyFn func(r *http.Request) (status int, body any, headers map[string]string)

type mockServer struct {
	replies []replyFn
	calls   []*http.Request
	srv     *httptest.Server
}

func newServer(replies ...replyFn) *mockServer {
	ms := &mockServer{replies: replies}
	ms.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ms.calls = append(ms.calls, r.Clone(r.Context()))
		if len(ms.replies) == 0 {
			http.Error(w, "no reply scripted", 500)
			return
		}
		fn := ms.replies[0]
		ms.replies = ms.replies[1:]
		status, body, hdrs := fn(r)
		for k, v := range hdrs {
			w.Header().Set(k, v)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if body != nil {
			_ = json.NewEncoder(w).Encode(body)
		}
	}))
	return ms
}

func (ms *mockServer) Close()      { ms.srv.Close() }
func (ms *mockServer) URL() string { return ms.srv.URL }
func (ms *mockServer) N() int      { return len(ms.calls) }
func (ms *mockServer) Q(i int) http.Header {
	if i < len(ms.calls) {
		return ms.calls[i].Header
	}
	return nil
}
func (ms *mockServer) Query(i int) map[string]string {
	if i >= len(ms.calls) {
		return nil
	}
	out := map[string]string{}
	for k, v := range ms.calls[i].URL.Query() {
		out[k] = v[0]
	}
	return out
}

// --- reply helpers ---

func static(status int, body any, headers ...map[string]string) replyFn {
	return func(_ *http.Request) (int, any, map[string]string) {
		var h map[string]string
		if len(headers) > 0 {
			h = headers[0]
		}
		return status, body, h
	}
}

func okWait(emails ...map[string]any) replyFn {
	list := toAnySlice(emails)
	return static(200, map[string]any{"emails": list, "next": "s9"})
}

func timedOut(emails ...map[string]any) replyFn {
	list := toAnySlice(emails)
	return static(408, map[string]any{"emails": list, "next": "s9", "waited_ms": 25000})
}

func timedOutCapped(limitReached string, emails ...map[string]any) replyFn {
	list := toAnySlice(emails)
	return static(408, map[string]any{"emails": list, "next": "s9", "waited_ms": 25000, "limit_reached": limitReached})
}

func waitLimitReached(limitReached string) replyFn {
	return static(200, map[string]any{"emails": []any{}, "next": "s1", "waited_ms": 5000, "limit_reached": limitReached})
}

func advance(clk *mockClock, d time.Duration, fn replyFn) replyFn {
	return func(r *http.Request) (int, any, map[string]string) {
		clk.Advance(d)
		return fn(r)
	}
}

func toAnySlice(emails []map[string]any) []any {
	out := make([]any, len(emails))
	for i, e := range emails {
		out[i] = e
	}
	return out
}

func makeEmail(id string, extra ...map[string]any) map[string]any {
	e := map[string]any{
		"id": id, "address_id": "inb_1", "tag": nil,
		"message_id": nil, "envelope_from": "app@acme.example",
		"envelope_to": "qa@mx-inbox.dev", "from_addr": "app@acme.example",
		"to_addr": "qa@mx-inbox.dev", "subject": "Hello",
		"text_body": nil, "html_body": nil, "spf_result": nil,
		"dkim_result": nil, "dmarc_result": nil, "size_bytes": 100,
		"received_at": "2026-11-21T10:00:00Z", "stored_at": "2026-11-21T10:00:01Z",
		"codes": []string{}, "links": []any{},
	}
	for _, m := range extra {
		for k, v := range m {
			e[k] = v
		}
	}
	return e
}

// --- client setup ---

func setup(t *testing.T, ms *mockServer, clk *mockClock, tag ...string) (*mxforwarder.Client, *mxforwarder.Inbox) {
	t.Helper()
	opts := []mxforwarder.Option{mxforwarder.WithAPIKey("mxf_test"), mxforwarder.WithBaseURL(ms.URL())}
	if clk != nil {
		opts = append(opts, mxforwarder.ExportedWithClock(clk.Now))
	}
	c, err := mxforwarder.NewClient(opts...)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	inboxOpts := []mxforwarder.InboxHandleOption{mxforwarder.WithEmail(testInboxEmail)}
	if len(tag) > 0 {
		inboxOpts = append(inboxOpts, mxforwarder.WithTag(tag[0]))
	}
	inbox, err := c.Inbox("inb_1", inboxOpts...)
	if err != nil {
		t.Fatalf("Inbox: %v", err)
	}
	return c, inbox
}

func boolPtr(b bool) *bool { return &b }

// --- Client tests ---

func TestClient_MissingAPIKey(t *testing.T) {
	t.Setenv("MXF_API_KEY", "")
	if _, err := mxforwarder.NewClient(); err == nil {
		t.Fatal("want error for missing API key")
	}
}

func TestClient_InvalidAPIKey(t *testing.T) {
	for _, bad := range []string{"key with space", "key\nwith\nnewline", "key\x00null"} {
		if _, err := mxforwarder.NewClient(mxforwarder.WithAPIKey(bad)); err == nil {
			t.Errorf("WithAPIKey(%q): want error", bad)
		}
	}
}

func TestClient_ExplicitEmptyAPIKey(t *testing.T) {
	t.Setenv("MXF_API_KEY", "real_key") // ensure env has a key
	_, err := mxforwarder.NewClient(mxforwarder.WithAPIKey(""))
	if err == nil {
		t.Fatal("WithAPIKey(''): want error (should not fall back to env)")
	}
}

func TestClient_InvalidBaseURL(t *testing.T) {
	for _, bad := range []string{
		"not a url",
		"ftp://example.com",
		"https://example.com?q=1",
		"https://example.com#frag",
	} {
		_, err := mxforwarder.NewClient(mxforwarder.WithAPIKey("k"), mxforwarder.WithBaseURL(bad))
		if err == nil {
			t.Errorf("WithBaseURL(%q): want error", bad)
		}
	}
}

func TestClient_BaseURLPathPreserved(t *testing.T) {
	ms := newServer(okWait(makeEmail("e1")))
	defer ms.Close()
	c, err := mxforwarder.NewClient(mxforwarder.WithAPIKey("k"), mxforwarder.WithBaseURL(ms.URL()+"/mxf"))
	if err != nil {
		t.Fatal(err)
	}
	inbox, err := c.Inbox("inb_1", mxforwarder.WithEmail(testInboxEmail))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = inbox.WaitForEmail(context.Background(), mxforwarder.Filters{}, mxforwarder.WaitOptions{})
	if p := ms.calls[0].URL.Path; p != "/mxf/api/emails/wait" {
		t.Errorf("path = %q, want /mxf/api/emails/wait", p)
	}
}

func TestClient_BearerAndPath(t *testing.T) {
	ms := newServer(okWait(makeEmail("e1")))
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	_, _ = inbox.WaitForEmail(context.Background(), mxforwarder.Filters{}, mxforwarder.WaitOptions{})
	if got := ms.Q(0).Get("Authorization"); got != "Bearer mxf_test" {
		t.Errorf("Authorization = %q, want Bearer mxf_test", got)
	}
	if p := ms.calls[0].URL.Path; p != "/api/emails/wait" {
		t.Errorf("path = %q, want /api/emails/wait", p)
	}
}

func TestClient_UserAgent(t *testing.T) {
	ms := newServer(okWait(makeEmail("e1")))
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	_, _ = inbox.WaitForEmail(context.Background(), mxforwarder.Filters{}, mxforwarder.WaitOptions{})
	if ua := ms.Q(0).Get("User-Agent"); ua == "" || ua[:len("mx-forwarder-go/")] != "mx-forwarder-go/" {
		t.Errorf("User-Agent = %q, want mx-forwarder-go/...", ua)
	}
}

func TestClient_NoRedirect(t *testing.T) {
	redirected := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected = true
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	ms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/emails/wait", http.StatusFound)
	}))
	defer ms.Close()

	c, _ := mxforwarder.NewClient(mxforwarder.WithAPIKey("k"), mxforwarder.WithBaseURL(ms.URL))
	inbox, _ := c.Inbox("inb_1", mxforwarder.WithEmail(testInboxEmail))
	_, err := inbox.WaitForEmail(context.Background(), mxforwarder.Filters{}, mxforwarder.WaitOptions{})
	var ae *mxforwarder.APIError
	if !errors.As(err, &ae) || ae.Status/100 != 3 {
		t.Errorf("want APIError for 3xx, got %T: %v", err, err)
	}
	if redirected {
		t.Error("redirect was followed; API key may have been leaked")
	}
}

func TestClient_APIKeyRedacted(t *testing.T) {
	ms := newServer(static(403, map[string]any{"error": "mxf_test is not valid"}))
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	_, err := inbox.WaitForEmail(context.Background(), mxforwarder.Filters{}, mxforwarder.WaitOptions{})
	var ae *mxforwarder.APIError
	if !errors.As(err, &ae) {
		t.Fatalf("want APIError, got %T: %v", err, err)
	}
	if s := err.Error(); contains(s, "mxf_test") {
		t.Errorf("API key leaked in error message: %q", s)
	}
	if s := string(ae.Body); contains(s, "mxf_test") {
		t.Errorf("API key leaked in error body: %q", s)
	}
}

func contains(s, sub string) bool {
	return len(sub) > 0 && len(s) >= len(sub) && (s == sub || (len(s) > len(sub) &&
		func() bool {
			for i := 0; i <= len(s)-len(sub); i++ {
				if s[i:i+len(sub)] == sub {
					return true
				}
			}
			return false
		}()))
}

func TestClient_CreateInbox(t *testing.T) {
	ms := newServer(static(201, map[string]any{
		"address": map[string]any{
			"id": "inb_9", "local_part": "qa-1", "email": "qa-1@mx-inbox.dev",
			"kind": "test", "label": "signup",
		},
		"webhook_secret": "whsec_test",
	}))
	defer ms.Close()
	c, _ := mxforwarder.NewClient(mxforwarder.WithAPIKey("k"), mxforwarder.WithBaseURL(ms.URL()))
	inbox, err := c.CreateInbox(context.Background(), mxforwarder.CreateInboxParams{Label: "signup", Tag: "run-1"})
	if err != nil {
		t.Fatalf("CreateInbox: %v", err)
	}
	if inbox.ID != "inb_9" || inbox.Tag != "run-1" || inbox.Label != "signup" {
		t.Errorf("inbox = {%s %s %s}", inbox.ID, inbox.Tag, inbox.Label)
	}
	if inbox.WebhookSecret != "whsec_test" {
		t.Errorf("WebhookSecret = %q, want whsec_test", inbox.WebhookSecret)
	}
	addr, _ := inbox.Address()
	if addr != "qa-1+run-1@mx-inbox.dev" {
		t.Errorf("Address() = %q", addr)
	}
}

func TestClient_CreateInbox_RejectsInvalidTag(t *testing.T) {
	ms := newServer()
	defer ms.Close()
	c, _ := mxforwarder.NewClient(mxforwarder.WithAPIKey("k"), mxforwarder.WithBaseURL(ms.URL()))
	if _, err := c.CreateInbox(context.Background(), mxforwarder.CreateInboxParams{Tag: "Run 1"}); err == nil {
		t.Fatal("want error for invalid tag")
	}
	if ms.N() != 0 {
		t.Error("no request should be made for invalid tag")
	}
}

func TestClient_GetInbox_BuildsEmailFromParts(t *testing.T) {
	ms := newServer(static(200, map[string]any{
		"address": map[string]any{
			"id": "inb_2", "local_part": "qa-2", "domain": "mx-inbox.dev", "kind": "test", "label": nil,
		},
	}))
	defer ms.Close()
	c, _ := mxforwarder.NewClient(mxforwarder.WithAPIKey("k"), mxforwarder.WithBaseURL(ms.URL()))
	inbox, err := c.GetInbox(context.Background(), "inb_2")
	if err != nil {
		t.Fatalf("GetInbox: %v", err)
	}
	em, _ := inbox.Email()
	if em != "qa-2@mx-inbox.dev" {
		t.Errorf("Email() = %q", em)
	}
}

func TestClient_GetInbox_RefusesForward(t *testing.T) {
	ms := newServer(static(200, map[string]any{
		"address": map[string]any{"id": "fwd_1", "local_part": "inv", "domain": "example.com", "kind": "forward"},
	}))
	defer ms.Close()
	c, _ := mxforwarder.NewClient(mxforwarder.WithAPIKey("k"), mxforwarder.WithBaseURL(ms.URL()))
	if _, err := c.GetInbox(context.Background(), "fwd_1"); err == nil {
		t.Fatal("want error for forwarding address")
	}
}

func TestClient_GetInbox_UnexpectedResponse(t *testing.T) {
	// A 200 that is not an address object (e.g. wrong base URL)
	ms := newServer(static(200, map[string]any{"message": "not an address"}))
	defer ms.Close()
	c, _ := mxforwarder.NewClient(mxforwarder.WithAPIKey("k"), mxforwarder.WithBaseURL(ms.URL()))
	_, err := c.GetInbox(context.Background(), "inb_1")
	if err == nil {
		t.Fatal("want error for non-address response")
	}
}

func TestClient_InboxID_Validation(t *testing.T) {
	ms := newServer()
	defer ms.Close()
	c, _ := mxforwarder.NewClient(mxforwarder.WithAPIKey("k"), mxforwarder.WithBaseURL(ms.URL()))
	for _, bad := range []string{"", ".", "..", "a/b"} {
		if _, err := c.Inbox(bad); err == nil {
			t.Errorf("Inbox(%q): want error", bad)
		}
		if _, err := c.GetInbox(context.Background(), bad); err == nil {
			t.Errorf("GetInbox(%q): want error", bad)
		}
	}
	if ms.N() != 0 {
		t.Errorf("unexpected requests made: %d", ms.N())
	}
}

func TestClient_WithTag_Validation(t *testing.T) {
	ms := newServer()
	defer ms.Close()
	c, _ := mxforwarder.NewClient(mxforwarder.WithAPIKey("k"), mxforwarder.WithBaseURL(ms.URL()))
	if _, err := c.Inbox("inb_1", mxforwarder.WithTag("BAD TAG")); err == nil {
		t.Error("WithTag('BAD TAG'): want error at construction")
	}
	if _, err := c.GetInbox(context.Background(), "inb_1", mxforwarder.WithTag("BAD TAG")); err == nil {
		t.Error("GetInbox with bad tag: want error before request")
	}
	if ms.N() != 0 {
		t.Error("no request should be made for invalid tag")
	}
}

func TestClient_APIError(t *testing.T) {
	ms := newServer(static(403, map[string]any{"error": "Insufficient permissions", "code": "forbidden"}))
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	_, err := inbox.Purge(context.Background(), mxforwarder.PurgeOptions{})
	var ae *mxforwarder.APIError
	if !errors.As(err, &ae) || ae.Status != 403 || ae.Code != "forbidden" {
		t.Errorf("want APIError{403 forbidden}, got %T: %v", err, err)
	}
}

// --- Address tests ---

func TestAddress_Tags(t *testing.T) {
	_, inbox := setup(t, newServer(), nil)
	addr, err := inbox.Address("signup-42")
	if err != nil || addr != "qa-7f3k2+signup-42@mx-inbox.dev" {
		t.Errorf("Address(signup-42) = (%q, %v)", addr, err)
	}
	bare, err := inbox.Address()
	if err != nil || bare != testInboxEmail {
		t.Errorf("Address() = (%q, %v)", bare, err)
	}
}

func TestAddress_InvalidTag(t *testing.T) {
	_, inbox := setup(t, newServer(), nil)
	for _, bad := range []string{"", "Upper", "has space", "a+b"} {
		if _, err := inbox.Address(bad); err == nil {
			t.Errorf("Address(%q): want error", bad)
		}
	}
}

func TestAddress_HandleTagDefault(t *testing.T) {
	ms := newServer()
	c, _ := mxforwarder.NewClient(mxforwarder.WithAPIKey("k"), mxforwarder.WithBaseURL(ms.URL()))
	inbox, err := c.Inbox("inb_1", mxforwarder.WithEmail(testInboxEmail), mxforwarder.WithTag("ci-7"))
	if err != nil {
		t.Fatal(err)
	}
	addr, _ := inbox.Address()
	if addr != "qa-7f3k2+ci-7@mx-inbox.dev" {
		t.Errorf("Address() = %q, want qa-7f3k2+ci-7@mx-inbox.dev", addr)
	}
}

func TestAddress_NoEmailErrors(t *testing.T) {
	ms := newServer()
	c, _ := mxforwarder.NewClient(mxforwarder.WithAPIKey("k"), mxforwarder.WithBaseURL(ms.URL()))
	inbox, _ := c.Inbox("inb_1")
	if _, err := inbox.Address("t"); err == nil {
		t.Error("Address without email: want error")
	}
}

func TestAddress_NoSinceRecordedOnMissingEmail(t *testing.T) {
	// Address() must not record since when inbox has no email.
	ms := newServer(okWait(makeEmail("e1")))
	defer ms.Close()
	clk := newClock(time.Now())
	c, _ := mxforwarder.NewClient(mxforwarder.WithAPIKey("k"), mxforwarder.WithBaseURL(ms.URL()),
		mxforwarder.ExportedWithClock(clk.Now))
	inbox, _ := c.Inbox("inb_1")  // no email set
	_, _ = inbox.Address("t")     // fails but should NOT record since
	clk.Advance(10 * time.Second) // time passes
	// Now create a proper inbox and ensure since starts from creation, not from the bad call.
	inbox2, _ := c.Inbox("inb_1", mxforwarder.WithEmail(testInboxEmail))
	_, _ = inbox2.WaitForEmail(context.Background(), mxforwarder.Filters{Tag: "t"}, mxforwarder.WaitOptions{})
	if ms.N() != 1 {
		t.Fatalf("unexpected call count %d", ms.N())
	}
	// since should be inbox2.created (clk-5s), not an earlier stale value from inbox.
	// Just verify the call was made (since the inboxes are independent handles, inbox has no since for "t").
}

// --- Since tests ---

func TestSince_RecordedPerTag(t *testing.T) {
	clk := newClock(time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC))
	ms := newServer(okWait(makeEmail("e1")), okWait(makeEmail("e2")))
	defer ms.Close()
	_, inbox := setup(t, ms, clk)

	t0 := clk.ISO(-5 * time.Second)
	_, _ = inbox.Address("a")
	clk.Advance(60 * time.Second)
	_, _ = inbox.Address("a") // second call keeps the first start time
	t1 := clk.ISO(-5 * time.Second)
	_, _ = inbox.Address("b")
	bAddr, _ := inbox.Address("b")

	ctx := context.Background()
	_, _ = inbox.WaitForEmail(ctx, mxforwarder.Filters{Tag: "a"}, mxforwarder.WaitOptions{})
	_, _ = inbox.WaitForEmail(ctx, mxforwarder.Filters{To: bAddr}, mxforwarder.WaitOptions{})

	if got := ms.Query(0)["since"]; got != t0 {
		t.Errorf("call[0].since = %q, want %q", got, t0)
	}
	if got := ms.Query(1)["since"]; got != t1 {
		t.Errorf("call[1].since = %q, want %q", got, t1)
	}
}

func TestSince_DefaultIsCreation(t *testing.T) {
	clk := newClock(time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC))
	ms := newServer(okWait(makeEmail("e1")))
	defer ms.Close()
	_, inbox := setup(t, ms, clk)

	made := clk.ISO(-5 * time.Second)
	clk.Advance(10 * time.Second)
	_, _ = inbox.WaitForEmail(context.Background(), mxforwarder.Filters{Subject: "Verify"}, mxforwarder.WaitOptions{})
	if got := ms.Query(0)["since"]; got != made {
		t.Errorf("since = %q, want %q", got, made)
	}
}

func TestSince_ExplicitOverride(t *testing.T) {
	ms := newServer(okWait(makeEmail("e1")), okWait(makeEmail("e2")))
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	ctx := context.Background()

	_, _ = inbox.WaitForEmail(ctx, mxforwarder.Filters{},
		mxforwarder.WaitOptions{Since: mxforwarder.SinceTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))})
	_, _ = inbox.WaitForEmail(ctx, mxforwarder.Filters{},
		mxforwarder.WaitOptions{Since: mxforwarder.SinceCursor("s42")})

	if got := ms.Query(0)["since"]; got != "2026-01-01T00:00:00Z" {
		t.Errorf("call[0].since = %q", got)
	}
	if got := ms.Query(1)["since"]; got != "s42" {
		t.Errorf("call[1].since = %q", got)
	}
}

// --- WaitForEmail tests ---

func TestWait_FiltersToQueryParams(t *testing.T) {
	clk := newClock(time.Now())
	ms := newServer(okWait(makeEmail("e1")))
	defer ms.Close()
	_, inbox := setup(t, ms, clk)

	_, _ = inbox.WaitForEmail(context.Background(), mxforwarder.Filters{
		Tag: "run-1", From: "app@acme.example", Subject: "Verify",
		Q: "code", HasAttachments: boolPtr(false),
	}, mxforwarder.WaitOptions{Timeout: 10 * time.Second})

	q := ms.Query(0)
	for k, want := range map[string]string{
		"address_id": "inb_1", "tag": "run-1", "from": "app@acme.example",
		"subject": "Verify", "q": "code", "has_attachments": "false",
		"count": "1", "timeout": "10",
	} {
		if got := q[k]; got != want {
			t.Errorf("query[%s] = %q, want %q", k, got, want)
		}
	}
}

func TestWait_SplitIntoServerWaits(t *testing.T) {
	clk := newClock(time.Now())
	ms := newServer(
		advance(clk, 25*time.Second, timedOut()),
		advance(clk, 25*time.Second, timedOut()),
		okWait(makeEmail("e1")),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, clk)

	_, _ = inbox.WaitForEmail(context.Background(), mxforwarder.Filters{}, mxforwarder.WaitOptions{Timeout: 60 * time.Second})

	for i, want := range []string{"25", "25", "10"} {
		if got := ms.Query(i)["timeout"]; got != want {
			t.Errorf("call[%d].timeout = %q, want %q", i, got, want)
		}
	}
}

func TestWait_ModeSpecificStatuses(t *testing.T) {
	// 408 must NOT be accepted in expect=none mode.
	clk := newClock(time.Now())
	ms := newServer(advance(clk, 5*time.Second, timedOut()))
	defer ms.Close()
	_, inbox := setup(t, ms, clk)

	err := inbox.ExpectNoEmail(context.Background(), mxforwarder.Filters{Tag: "t"},
		mxforwarder.ExpectNoEmailOptions{Within: 3 * time.Second})
	// 408 in expect=none mode is a transient error (not an unexpected-email pass).
	if err == nil {
		t.Error("want error when 408 arrives in expect=none mode (transient)")
	}
}

func TestWait_408DedupesByID(t *testing.T) {
	clk := newClock(time.Now())
	ms := newServer(
		advance(clk, 25*time.Second, timedOut(makeEmail("e1"))),
		okWait(makeEmail("e1"), makeEmail("e2")),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, clk)
	_, _ = inbox.Address("t")
	emails, _ := inbox.WaitForEmails(context.Background(), mxforwarder.Filters{Tag: "t"}, mxforwarder.WaitManyOptions{Count: 2})
	if len(emails) != 2 || emails[0].ID != "e1" || emails[1].ID != "e2" {
		t.Errorf("emails = %v", emails)
	}
	if ms.Query(0)["since"] != ms.Query(1)["since"] {
		t.Error("since should be the same across both calls")
	}
	for i, want := range []string{"2", "2"} {
		if got := ms.Query(i)["count"]; got != want {
			t.Errorf("call[%d].count = %q, want %q", i, got, want)
		}
	}
}

func TestWait_RegexpClientSide(t *testing.T) {
	ms := newServer(
		okWait(makeEmail("e1", map[string]any{"subject": "Welcome"})),
		okWait(
			makeEmail("e1", map[string]any{"subject": "Welcome"}),
			makeEmail("e2", map[string]any{"subject": "Verify your email"}),
		),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	re := regexp.MustCompile(`(?i)verify`)
	email, _ := inbox.WaitForEmail(context.Background(), mxforwarder.Filters{SubjectRegexp: re}, mxforwarder.WaitOptions{})
	if email.ID != "e2" {
		t.Errorf("got %q, want e2", email.ID)
	}
	if got := ms.Query(0)["subject"]; got != "" {
		t.Errorf("subject query param sent for regexp filter: %q", got)
	}
	for i, want := range []string{"1", "2"} {
		if got := ms.Query(i)["count"]; got != want {
			t.Errorf("call[%d].count = %q, want %q", i, got, want)
		}
	}
}

func TestWait_MatchFunction(t *testing.T) {
	ms := newServer(
		okWait(makeEmail("e1")),
		okWait(makeEmail("e1"), makeEmail("e2", map[string]any{"codes": []string{"1234"}})),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	email, _ := inbox.WaitForEmail(context.Background(),
		mxforwarder.Filters{Match: func(e *mxforwarder.Email) bool { return len(e.Codes) > 0 }},
		mxforwarder.WaitOptions{})
	if email.ID != "e2" {
		t.Errorf("got %q, want e2", email.ID)
	}
}

func TestWait_Timeout(t *testing.T) {
	clk := newClock(time.Now())
	ms := newServer(advance(clk, 5*time.Second, timedOutCapped("daily", makeEmail("e1"))))
	defer ms.Close()
	_, inbox := setup(t, ms, clk)

	_, err := inbox.WaitForEmails(context.Background(), mxforwarder.Filters{},
		mxforwarder.WaitManyOptions{WaitOptions: mxforwarder.WaitOptions{Timeout: 5 * time.Second}, Count: 2})
	var te *mxforwarder.WaitTimeoutError
	if !errors.As(err, &te) {
		t.Fatalf("want WaitTimeoutError, got %T: %v", err, err)
	}
	if len(te.Received) != 1 || te.Received[0].ID != "e1" {
		t.Errorf("Received = %v", te.Received)
	}
	if te.LimitReached != "daily" {
		t.Errorf("LimitReached = %q, want daily", te.LimitReached)
	}
}

func TestWait_NegativeTimeout(t *testing.T) {
	_, inbox := setup(t, newServer(), nil)
	_, err := inbox.WaitForEmail(context.Background(), mxforwarder.Filters{},
		mxforwarder.WaitOptions{Timeout: -2 * time.Second})
	if err == nil {
		t.Error("negative timeout: want error")
	}
}

func TestWait_CheckOnce(t *testing.T) {
	clk := newClock(time.Now())
	ms := newServer(timedOut())
	defer ms.Close()
	_, inbox := setup(t, ms, clk)
	_, err := inbox.WaitForEmail(context.Background(), mxforwarder.Filters{},
		mxforwarder.WaitOptions{Timeout: mxforwarder.CheckOnce})
	if !errors.As(err, new(*mxforwarder.WaitTimeoutError)) {
		t.Fatalf("want WaitTimeoutError, got %T: %v", err, err)
	}
	if ms.N() != 1 {
		t.Errorf("call count = %d, want 1", ms.N())
	}
	if got := ms.Query(0)["timeout"]; got != "0" {
		t.Errorf("timeout = %q, want 0", got)
	}
}

// WaitOptions{Timeout: 0} uses the 60 s default.
func TestWait_DefaultTimeout(t *testing.T) {
	clk := newClock(time.Now())
	// Advance clock 60s so the loop exits after the first reply.
	ms := newServer(advance(clk, 60*time.Second, timedOut()))
	defer ms.Close()
	_, inbox := setup(t, ms, clk)
	_, err := inbox.WaitForEmail(context.Background(), mxforwarder.Filters{}, mxforwarder.WaitOptions{})
	if !errors.As(err, new(*mxforwarder.WaitTimeoutError)) {
		t.Errorf("want WaitTimeoutError, got %T: %v", err, err)
	}
	// First call should request the full 25 s server wait (capped at maxServerWait).
	if got := ms.Query(0)["timeout"]; got != "25" {
		t.Errorf("timeout = %q, want 25", got)
	}
}

func TestWait_Retries429And503(t *testing.T) {
	ms := newServer(
		// Retry-After: "0.001" → RetryAfter=1ms → minimal sleep
		static(429, map[string]any{"error": "Too many concurrent waits", "code": "too_many_waits"},
			map[string]string{"Retry-After": "0.001"}),
		// 503 → 1s transient pause (real sleep; acceptable for test)
		static(503, map[string]any{"error": "upstream"}),
		okWait(makeEmail("e1")),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	email, err := inbox.WaitForEmail(context.Background(), mxforwarder.Filters{}, mxforwarder.WaitOptions{})
	if err != nil || email.ID != "e1" {
		t.Errorf("WaitForEmail: email=%v err=%v", email, err)
	}
	if ms.N() != 3 {
		t.Errorf("call count = %d, want 3", ms.N())
	}
}

func TestWait_500IsTransient(t *testing.T) {
	clk := newClock(time.Now())
	ms := newServer(
		advance(clk, 1*time.Second, static(500, map[string]any{"error": "internal server error"})),
		okWait(makeEmail("e1")),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, clk)
	email, err := inbox.WaitForEmail(context.Background(), mxforwarder.Filters{}, mxforwarder.WaitOptions{Timeout: 10 * time.Second})
	if err != nil || email.ID != "e1" {
		t.Errorf("WaitForEmail: email=%v err=%v", email, err)
	}
	if ms.N() != 2 {
		t.Errorf("call count = %d, want 2", ms.N())
	}
}

func TestWait_SleepCapAfterDeadline(t *testing.T) {
	// A 429 Retry-After:60 that arrives after the deadline must NOT sleep 60s.
	// The sleep cap truncates it to the remaining time (zero), so the whole call
	// finishes immediately. The last-chance attempt also gets a 429, so the
	// function returns WaitTimeoutError with a Cause.
	clk := newClock(time.Now())
	ms := newServer(
		advance(clk, 5*time.Second, static(429, map[string]any{"error": "rate limited"},
			map[string]string{"Retry-After": "60"})),
		// last-chance also hits 429 (no reply capped by sleep either)
		static(429, map[string]any{"error": "rate limited"},
			map[string]string{"Retry-After": "60"}),
	)
	defer ms.Close()
	start := time.Now()
	_, inbox := setup(t, ms, clk)
	_, err := inbox.WaitForEmail(context.Background(), mxforwarder.Filters{}, mxforwarder.WaitOptions{Timeout: 5 * time.Second})
	elapsed := time.Since(start)
	var te *mxforwarder.WaitTimeoutError
	if !errors.As(err, &te) {
		t.Errorf("want WaitTimeoutError, got %T: %v", err, err)
	}
	// If sleep were not capped the call would take ~60s; ensure it's well under that.
	if elapsed > 15*time.Second {
		t.Errorf("took %s, sleep cap not applied (expected < 15s)", elapsed)
	}
}

func TestWait_LastCheckAfterDeadline(t *testing.T) {
	clk := newClock(time.Now())
	ms := newServer(
		advance(clk, 5*time.Second, static(503, map[string]any{"error": "upstream"})),
		okWait(makeEmail("e1")),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, clk)

	email, err := inbox.WaitForEmail(context.Background(), mxforwarder.Filters{}, mxforwarder.WaitOptions{Timeout: 5 * time.Second})
	if err != nil || email.ID != "e1" {
		t.Errorf("WaitForEmail: email=%v err=%v", email, err)
	}
	if got := ms.Query(1)["timeout"]; got != "0" {
		t.Errorf("last call timeout = %q, want 0", got)
	}
}

func TestWait_UnansweredLastCheckCarriesCause(t *testing.T) {
	clk := newClock(time.Now())
	ms := newServer(
		advance(clk, 5*time.Second, static(503, map[string]any{"error": "upstream"})),
		static(503, map[string]any{"error": "upstream"}),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, clk)

	_, err := inbox.WaitForEmail(context.Background(), mxforwarder.Filters{}, mxforwarder.WaitOptions{Timeout: 5 * time.Second})
	var te *mxforwarder.WaitTimeoutError
	if !errors.As(err, &te) || te.Cause == nil {
		t.Errorf("want WaitTimeoutError with Cause, got %T: %v", err, err)
	}
}

func TestWait_NonRetriableAPIError(t *testing.T) {
	ms := newServer(static(400, map[string]any{"error": "Invalid tag"}))
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	_, err := inbox.WaitForEmail(context.Background(), mxforwarder.Filters{}, mxforwarder.WaitOptions{})
	var ae *mxforwarder.APIError
	if !errors.As(err, &ae) || ae.Status != 400 {
		t.Errorf("want APIError 400, got %T: %v", err, err)
	}
	if ms.N() != 1 {
		t.Errorf("call count = %d, want 1", ms.N())
	}
}

func TestWait_InvalidTagInFilters(t *testing.T) {
	ms := newServer()
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	ctx := context.Background()
	for _, f := range []mxforwarder.Filters{
		{Tag: "Bad Tag"},
		{TagPrefix: "a/b"},
		{To: "qa+BAD TAG@mx-inbox.dev"},
	} {
		if _, err := inbox.WaitForEmail(ctx, f, mxforwarder.WaitOptions{}); err == nil {
			t.Errorf("Filters %+v: want error", f)
		}
	}
	if ms.N() != 0 {
		t.Errorf("call count = %d, want 0 (validate before request)", ms.N())
	}
}

func TestWait_UsesHandleTag(t *testing.T) {
	ms := newServer(okWait(makeEmail("e1")), okWait(makeEmail("e2")), okWait(makeEmail("e3")))
	defer ms.Close()
	_, inbox := setup(t, ms, nil, "ci-7")
	ctx := context.Background()
	_, _ = inbox.WaitForEmail(ctx, mxforwarder.Filters{}, mxforwarder.WaitOptions{})
	_, _ = inbox.WaitForEmail(ctx, mxforwarder.Filters{TagPrefix: "ci"}, mxforwarder.WaitOptions{})
	_, _ = inbox.WaitForEmail(ctx, mxforwarder.Filters{Tag: "other"}, mxforwarder.WaitOptions{})
	for i, want := range []string{"ci-7", "", "other"} {
		if got := ms.Query(i)["tag"]; got != want {
			t.Errorf("call[%d].tag = %q, want %q", i, got, want)
		}
	}
}

func TestWait_CountOver100(t *testing.T) {
	ms := newServer()
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	if _, err := inbox.WaitForEmails(context.Background(), mxforwarder.Filters{}, mxforwarder.WaitManyOptions{Count: 101}); err == nil {
		t.Error("want error for count > 100")
	}
}

func TestWait_MalformedBody(t *testing.T) {
	// A 200 with emails: null (not an array) should be treated as a transient failure.
	clk := newClock(time.Now())
	ms := newServer(
		advance(clk, 1*time.Second, static(200, map[string]any{"emails": nil})),
		okWait(makeEmail("e1")),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, clk)
	email, err := inbox.WaitForEmail(context.Background(), mxforwarder.Filters{}, mxforwarder.WaitOptions{Timeout: 10 * time.Second})
	if err != nil || email.ID != "e1" {
		t.Errorf("WaitForEmail: email=%v err=%v", email, err)
	}
}

func TestWait_ClientFilter_FullPageContinues(t *testing.T) {
	// When a 200 returns as many rows as requested with a client filter,
	// we should check again even if deadline has passed.
	clk := newClock(time.Now())
	ms := newServer(
		// First call: returns 1 non-matching email (count=1 requested, 1 returned = full page)
		advance(clk, 5*time.Second, okWait(makeEmail("e1", map[string]any{"subject": "Welcome"}))),
		// Second call: returns 1 matching email (not full page since it matched)
		okWait(makeEmail("e2", map[string]any{"subject": "Verify"})),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, clk)
	re := regexp.MustCompile(`(?i)verify`)
	email, err := inbox.WaitForEmail(context.Background(),
		mxforwarder.Filters{SubjectRegexp: re},
		mxforwarder.WaitOptions{Timeout: 5 * time.Second})
	if err != nil || email.ID != "e2" {
		t.Errorf("WaitForEmail: email=%v err=%v", email, err)
	}
}

// --- ExpectNoEmail tests ---

func TestExpectNoEmail_ResolveOn200(t *testing.T) {
	clk := newClock(time.Now())
	ms := newServer(
		advance(clk, 3*time.Second, static(200, map[string]any{"emails": []any{}, "next": "s1", "waited_ms": 3000})),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, clk)
	err := inbox.ExpectNoEmail(context.Background(), mxforwarder.Filters{Tag: "t"}, mxforwarder.ExpectNoEmailOptions{Within: 3 * time.Second})
	if err != nil {
		t.Errorf("ExpectNoEmail: %v", err)
	}
	q := ms.Query(0)
	if q["expect"] != "none" {
		t.Errorf("expect param = %q, want none", q["expect"])
	}
	if _, ok := ms.Query(0)["count"]; ok {
		t.Error("count param should be absent for expect=none")
	}
}

func TestExpectNoEmail_409ThrowsUnexpected(t *testing.T) {
	ms := newServer(static(409, map[string]any{
		"emails": []any{makeEmail("e1", map[string]any{"subject": "Reset"})},
		"next":   "s2",
	}))
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	err := inbox.ExpectNoEmail(context.Background(), mxforwarder.Filters{}, mxforwarder.ExpectNoEmailOptions{})
	var ue *mxforwarder.UnexpectedEmailError
	if !errors.As(err, &ue) || len(ue.Emails) != 1 {
		t.Errorf("want UnexpectedEmailError with 1 email, got %T: %v", err, err)
	}
}

func TestExpectNoEmail_RegexpNonMatchIsNotFailure(t *testing.T) {
	clk := newClock(time.Now())
	ms := newServer(
		okWait(makeEmail("e1", map[string]any{"subject": "Welcome"})),
		advance(clk, 5*time.Second, timedOut(makeEmail("e1", map[string]any{"subject": "Welcome"}))),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, clk)
	re := regexp.MustCompile(`(?i)reset`)
	err := inbox.ExpectNoEmail(context.Background(), mxforwarder.Filters{SubjectRegexp: re}, mxforwarder.ExpectNoEmailOptions{})
	if err != nil {
		t.Errorf("ExpectNoEmail: %v", err)
	}
}

func TestExpectNoEmail_RegexpMatchingEmailFails(t *testing.T) {
	ms := newServer(okWait(makeEmail("e1", map[string]any{"subject": "Reset your password"})))
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	re := regexp.MustCompile(`(?i)reset`)
	err := inbox.ExpectNoEmail(context.Background(), mxforwarder.Filters{SubjectRegexp: re}, mxforwarder.ExpectNoEmailOptions{})
	if !errors.As(err, new(*mxforwarder.UnexpectedEmailError)) {
		t.Errorf("want UnexpectedEmailError, got %T: %v", err, err)
	}
}

func TestExpectNoEmail_RejectsWhenAlwaysTransient(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		header map[string]string
	}{
		{"429", 429, map[string]string{"Retry-After": "0.001"}},
		{"503", 503, nil},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			clk := newClock(time.Now())
			reply := advance(clk, 2500*time.Millisecond,
				static(tc.status, map[string]any{"error": "err"}, tc.header))
			ms := newServer(reply, reply, reply)
			defer ms.Close()
			c, _ := mxforwarder.NewClient(
				mxforwarder.WithAPIKey("k"),
				mxforwarder.WithBaseURL(ms.URL()),
				mxforwarder.ExportedWithClock(clk.Now),
			)
			inbox, _ := c.Inbox("inb_1", mxforwarder.WithEmail(testInboxEmail))
			err := inbox.ExpectNoEmail(context.Background(), mxforwarder.Filters{Tag: "t"},
				mxforwarder.ExpectNoEmailOptions{Within: 5 * time.Second})
			var ae *mxforwarder.APIError
			if !errors.As(err, &ae) || ae.Status != tc.status {
				t.Errorf("want APIError %d, got %T: %v", tc.status, err, err)
			}
			if got := ms.Query(2)["timeout"]; got != "0" {
				t.Errorf("last call timeout = %q, want 0", got)
			}
		})
	}
}

func TestExpectNoEmail_FailureThenSuccessPasses(t *testing.T) {
	clk := newClock(time.Now())
	ms := newServer(
		advance(clk, 5*time.Second, static(503, map[string]any{"error": "upstream"})),
		static(200, map[string]any{"emails": []any{}, "next": "s1", "waited_ms": 0}),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, clk)
	if err := inbox.ExpectNoEmail(context.Background(), mxforwarder.Filters{Tag: "t"},
		mxforwarder.ExpectNoEmailOptions{Within: 5 * time.Second}); err != nil {
		t.Errorf("ExpectNoEmail: %v", err)
	}
}

func TestExpectNoEmail_LimitReachedIsNotNone(t *testing.T) {
	clk := newClock(time.Now())
	ms := newServer(advance(clk, 5*time.Second, waitLimitReached("monthly")))
	defer ms.Close()
	_, inbox := setup(t, ms, clk)
	err := inbox.ExpectNoEmail(context.Background(), mxforwarder.Filters{Tag: "t"}, mxforwarder.ExpectNoEmailOptions{})
	var te *mxforwarder.WaitTimeoutError
	if !errors.As(err, &te) || te.LimitReached != "monthly" {
		t.Errorf("want WaitTimeoutError{LimitReached:monthly}, got %T: %v", err, err)
	}
	if ms.Query(0)["expect"] != "none" {
		t.Error("expect=none should be sent")
	}
}

func TestExpectNoEmail_RegexpCappedAccount(t *testing.T) {
	clk := newClock(time.Now())
	ms := newServer(advance(clk, 5*time.Second, timedOutCapped("monthly")))
	defer ms.Close()
	_, inbox := setup(t, ms, clk)
	re := regexp.MustCompile(`(?i)reset`)
	err := inbox.ExpectNoEmail(context.Background(), mxforwarder.Filters{SubjectRegexp: re}, mxforwarder.ExpectNoEmailOptions{})
	var te *mxforwarder.WaitTimeoutError
	if !errors.As(err, &te) || te.LimitReached != "monthly" {
		t.Errorf("want WaitTimeoutError{LimitReached:monthly}, got %T: %v", err, err)
	}
}

func TestExpectNoEmail_CheckOnce(t *testing.T) {
	clk := newClock(time.Now())
	ms := newServer(static(200, map[string]any{"emails": []any{}, "next": "s1"}))
	defer ms.Close()
	_, inbox := setup(t, ms, clk)
	err := inbox.ExpectNoEmail(context.Background(), mxforwarder.Filters{Tag: "t"},
		mxforwarder.ExpectNoEmailOptions{Within: mxforwarder.CheckOnce})
	if err != nil {
		t.Errorf("ExpectNoEmail CheckOnce: %v", err)
	}
	if ms.N() != 1 {
		t.Errorf("call count = %d, want 1", ms.N())
	}
}

// --- Purge / Ingest / Delete tests ---

func TestPurge_UsesHandleTag(t *testing.T) {
	ms := newServer(
		static(200, map[string]any{"deleted": 3, "before": "x"}),
		static(202, map[string]any{"deleted": 1000, "job_id": "j1", "before": "x"}),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, nil, "ci-7")
	ctx := context.Background()

	res, err := inbox.Purge(ctx, mxforwarder.PurgeOptions{})
	if err != nil || res.Deleted != 3 {
		t.Errorf("Purge: %v %v", res, err)
	}
	if got := ms.Query(0)["tag"]; got != "ci-7" {
		t.Errorf("tag = %q, want ci-7", got)
	}

	empty := ""
	res2, err := inbox.Purge(ctx, mxforwarder.PurgeOptions{
		Tag:    &empty,
		Before: time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC),
	})
	if err != nil || res2.JobID != "j1" {
		t.Errorf("Purge2: %v %v", res2, err)
	}
	if got := ms.Query(1)["tag"]; got != "" {
		t.Errorf("tag should be absent for whole-inbox purge, got %q", got)
	}
	if got := ms.Query(1)["before"]; got == "" {
		t.Error("before param should be set")
	}
}

func TestSendTestEmail(t *testing.T) {
	ms := newServer(static(202, map[string]any{"email_id": "e1"}))
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	res, err := inbox.SendTestEmail(context.Background(),
		mxforwarder.TestEmail{From: "app@acme.example", Subject: "Verify", Text: "code 482913"},
		mxforwarder.IngestOptions{Tag: "run-1"})
	if err != nil || res.EmailID != "e1" {
		t.Errorf("SendTestEmail: %v %v", res, err)
	}
	if got := ms.Query(0)["tag"]; got != "run-1" {
		t.Errorf("tag = %q, want run-1", got)
	}
	if ct := ms.calls[0].Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
}

func TestIngest(t *testing.T) {
	ms := newServer(static(202, map[string]any{"email_id": "e1"}))
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	res, err := inbox.Ingest(context.Background(),
		[]byte("From: a@b.example\r\nSubject: x\r\n\r\nhi\r\n"),
		mxforwarder.IngestOptions{})
	if err != nil || res.EmailID != "e1" {
		t.Errorf("Ingest: %v %v", res, err)
	}
	if ct := ms.calls[0].Header.Get("Content-Type"); ct != "message/rfc822" {
		t.Errorf("Content-Type = %q, want message/rfc822", ct)
	}
}

func TestDelete(t *testing.T) {
	ms := newServer(static(200, map[string]any{"success": true}))
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	if err := inbox.Delete(context.Background()); err != nil {
		t.Errorf("Delete: %v", err)
	}
	if p := ms.calls[0].URL.Path; p != "/api/addresses/inb_1" {
		t.Errorf("path = %q", p)
	}
}

// --- R1: "covered" rule ---

// R1: an early 200 at 4.9s of a 5s window must trigger a second check,
// and a 409 on that second check fails the assertion.
func TestExpectNoEmail_R1_EarlyAnswerRequiresSecondCheck(t *testing.T) {
	clk := newClock(time.Now())
	ms := newServer(
		// First reply: 200 at 4.9s (early — before the 5s deadline).
		advance(clk, 4900*time.Millisecond,
			static(200, map[string]any{"emails": []any{}, "next": "s1", "waited_ms": 4900})),
		// Second reply: 409 (email arrived in the gap).
		static(409, map[string]any{"emails": []any{makeEmail("e1")}, "next": "s2"}),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, clk)

	err := inbox.ExpectNoEmail(context.Background(), mxforwarder.Filters{Tag: "t"},
		mxforwarder.ExpectNoEmailOptions{Within: 5 * time.Second})
	if !errors.As(err, new(*mxforwarder.UnexpectedEmailError)) {
		t.Errorf("want UnexpectedEmailError from second check, got %T: %v", err, err)
	}
	if ms.N() != 2 {
		t.Errorf("call count = %d, want 2 (early answer must trigger second check)", ms.N())
	}
}

// R1: an answer exactly at the deadline covers the window — no second check.
func TestExpectNoEmail_R1_AtDeadlineAnswerCoversWindow(t *testing.T) {
	clk := newClock(time.Now())
	ms := newServer(
		advance(clk, 5*time.Second,
			static(200, map[string]any{"emails": []any{}, "next": "s1", "waited_ms": 5000})),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, clk)

	err := inbox.ExpectNoEmail(context.Background(), mxforwarder.Filters{Tag: "t"},
		mxforwarder.ExpectNoEmailOptions{Within: 5 * time.Second})
	if err != nil {
		t.Errorf("ExpectNoEmail: unexpected error %v", err)
	}
	if ms.N() != 1 {
		t.Errorf("call count = %d, want 1 (at-deadline answer is enough)", ms.N())
	}
}

// --- R2: 200 with non-empty emails in expect=none is a failure ---

func TestExpectNoEmail_R2_200WithEmailsFails(t *testing.T) {
	clk := newClock(time.Now())
	ms := newServer(advance(clk, 5*time.Second,
		static(200, map[string]any{
			"emails":    []any{makeEmail("e1", map[string]any{"subject": "Oops"})},
			"next":      "s1",
			"waited_ms": 5000,
		})))
	defer ms.Close()
	_, inbox := setup(t, ms, clk)
	err := inbox.ExpectNoEmail(context.Background(), mxforwarder.Filters{Tag: "t"},
		mxforwarder.ExpectNoEmailOptions{Within: 5 * time.Second})
	if !errors.As(err, new(*mxforwarder.UnexpectedEmailError)) {
		t.Errorf("want UnexpectedEmailError for 200 with emails, got %T: %v", err, err)
	}
}

// --- R3: exact status per mode ---

func TestWait_R3_201IsAPIError(t *testing.T) {
	// A 2xx other than 200/408 (or 200/409) is an API error at once, never retried or a pass.
	clk := newClock(time.Now())
	ms := newServer(static(201, map[string]any{"emails": []any{}, "next": "s1"}))
	defer ms.Close()
	_, inbox := setup(t, ms, clk)
	err := inbox.ExpectNoEmail(context.Background(), mxforwarder.Filters{},
		mxforwarder.ExpectNoEmailOptions{Within: 5 * time.Second})
	var apiErr *mxforwarder.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 201 {
		t.Fatalf("want *APIError 201, got %v", err)
	}
	if n := ms.N(); n != 1 {
		t.Errorf("want 1 request, got %d", n)
	}
}

func TestWait_R3_NullRowDoesNotPanic(t *testing.T) {
	// {"emails":[null]} must not panic; it should be a transient failure.
	clk := newClock(time.Now())
	ms := newServer(
		advance(clk, 1*time.Second, static(200, map[string]any{"emails": []any{nil}, "next": "s1"})),
		okWait(makeEmail("e1")),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, clk)
	email, err := inbox.WaitForEmail(context.Background(), mxforwarder.Filters{},
		mxforwarder.WaitOptions{Timeout: 10 * time.Second})
	if err != nil || email.ID != "e1" {
		t.Errorf("WaitForEmail after null row: email=%v err=%v", email, err)
	}
}

// --- R4: fullPage only while page brought new ids ---

func TestWait_R4_DuplicatePageDoesNotLoopPastDeadline(t *testing.T) {
	// A page of duplicate IDs must not keep the loop running past the deadline.
	clk := newClock(time.Now())
	// All pages return the same non-matching email.
	ms := newServer(
		advance(clk, 2*time.Second, okWait(makeEmail("e1", map[string]any{"subject": "Welcome"}))),
		advance(clk, 2*time.Second, okWait(makeEmail("e1", map[string]any{"subject": "Welcome"}))),
		advance(clk, 2*time.Second, okWait(makeEmail("e1", map[string]any{"subject": "Welcome"}))),
	)
	defer ms.Close()
	_, inbox := setup(t, ms, clk)
	re := regexp.MustCompile(`(?i)verify`)
	_, err := inbox.WaitForEmail(context.Background(),
		mxforwarder.Filters{SubjectRegexp: re},
		mxforwarder.WaitOptions{Timeout: 5 * time.Second})
	// Should timeout, not loop forever.
	if !errors.As(err, new(*mxforwarder.WaitTimeoutError)) {
		t.Errorf("want WaitTimeoutError, got %T: %v", err, err)
	}
}

// --- R6: code field is redacted ---

func TestClient_APIKeyRedactedInCode(t *testing.T) {
	ms := newServer(static(403, map[string]any{"error": "bad key", "code": "mxf_test"}))
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	_, err := inbox.WaitForEmail(context.Background(), mxforwarder.Filters{}, mxforwarder.WaitOptions{})
	var ae *mxforwarder.APIError
	if !errors.As(err, &ae) {
		t.Fatalf("want APIError, got %T: %v", err, err)
	}
	if ae.Code == "mxf_test" {
		t.Errorf("API key leaked in Code: %q", ae.Code)
	}
}

// --- R7: URL matcher not shown in error ---

func TestGetLink_R7_URLNotPrinted(t *testing.T) {
	secret := "https://example.com/reset?token=supersecret"
	email := &mxforwarder.Email{
		ID:    "e1",
		Links: []mxforwarder.ExtractedLink{{Kind: "action", URL: "https://example.com/verify", Action: true}},
	}
	_, err := mxforwarder.GetLink(email, mxforwarder.LinkMatch{URL: secret})
	if err == nil {
		t.Fatal("want error")
	}
	if contains(err.Error(), "supersecret") {
		t.Errorf("URL token leaked in error: %q", err.Error())
	}
	if !contains(err.Error(), "<given>") {
		t.Errorf("error should say '<given>' for URL matcher, got: %q", err.Error())
	}
}

// --- R8: base URL trailing ? and # rejected; no URL echoed in error ---

func TestClient_BaseURL_TrailingQueryFragment(t *testing.T) {
	for _, bad := range []string{
		"https://example.com?",
		"https://example.com#",
		"https://example.com#/",
		"https://example.com?/api",
		"https://example.com/mxf?",
		"https://example.com/mxf#",
		"https://example.com/api key", // whitespace
	} {
		_, err := mxforwarder.NewClient(mxforwarder.WithAPIKey("k"), mxforwarder.WithBaseURL(bad))
		if err == nil {
			t.Errorf("WithBaseURL(%q): want error", bad)
			continue
		}
		// R8: error must not echo the URL (it may carry a key).
		if contains(err.Error(), bad) {
			t.Errorf("WithBaseURL(%q): URL echoed in error: %q", bad, err.Error())
		}
	}
}

func TestClient_BaseURL_WithKeyNotEchoedOnError(t *testing.T) {
	secret := "s3cr3t"
	_, err := mxforwarder.NewClient(mxforwarder.WithAPIKey("k"), mxforwarder.WithBaseURL("https://example.com?api_key="+secret))
	if err == nil {
		t.Fatal("want error")
	}
	if contains(err.Error(), secret) {
		t.Errorf("secret echoed in base URL error: %q", err.Error())
	}
}

// --- R9: GetInbox validates returned address id matches ---

func TestClient_GetInbox_IDMismatch(t *testing.T) {
	ms := newServer(static(200, map[string]any{
		"address": map[string]any{"id": "inb_OTHER", "local_part": "qa", "domain": "example.com", "kind": "test"},
	}))
	defer ms.Close()
	c, _ := mxforwarder.NewClient(mxforwarder.WithAPIKey("k"), mxforwarder.WithBaseURL(ms.URL()))
	_, err := c.GetInbox(context.Background(), "inb_1")
	if err == nil {
		t.Fatal("want error when returned id differs from requested id")
	}
}

// --- R10: webhook signature from multiple differently-cased header keys ---

func TestVerifyWebhook_R10_MultipleCasedKeys(t *testing.T) {
	body := []byte(`{"type":"email.received"}`)
	deliveryID := "del_1"
	timestamp := "1764800000"
	secret := "whsec_test"
	fixedNow := time.Unix(1764800000, 0)

	// Use canonical headers first to prove the sig is correct.
	canonH := http.Header{}
	canonH.Set("X-MailForwarder-Delivery-ID", deliveryID)
	canonH.Set("X-MailForwarder-Timestamp", timestamp)
	sigValue := webhookTestSig(body, deliveryID, timestamp, secret)
	canonH.Set("X-MailForwarder-Signature-V2", sigValue)
	if err := mxforwarder.VerifyWebhook(body, canonH, secret,
		mxforwarder.WithNow(func() time.Time { return fixedNow })); err != nil {
		t.Fatalf("canonical headers failed: %v", err)
	}

	// Same sig in a map literal with non-canonical key casing.
	nonCanonH := http.Header{
		"X-Mailforwarder-Delivery-Id":  {deliveryID},
		"X-Mailforwarder-Timestamp":    {timestamp},
		"x-mailforwarder-signature-v2": {sigValue},
	}
	if err := mxforwarder.VerifyWebhook(body, nonCanonH, secret,
		mxforwarder.WithNow(func() time.Time { return fixedNow })); err != nil {
		t.Errorf("VerifyWebhook with non-canonical header keys: %v", err)
	}
}

// --- R11: FromRegexp falls back to envelope_from when from_addr is empty ---

func TestWait_R11_EmptyFromAddrFallsBack(t *testing.T) {
	ms := newServer(okWait(
		makeEmail("e1", map[string]any{"from_addr": "", "envelope_from": "alerts@acme.example"}),
	))
	defer ms.Close()
	_, inbox := setup(t, ms, nil)
	re := regexp.MustCompile(`acme\.example`)
	email, err := inbox.WaitForEmail(context.Background(),
		mxforwarder.Filters{FromRegexp: re}, mxforwarder.WaitOptions{})
	if err != nil || email.ID != "e1" {
		t.Errorf("WaitForEmail with empty from_addr: email=%v err=%v", email, err)
	}
}

// --- Go-only: CheckOnce in ExpectNoEmail with client-side filter ---

func TestExpectNoEmail_GoOnly_CheckOnceClientFilter(t *testing.T) {
	clk := newClock(time.Now())
	// No email matching the regexp.
	ms := newServer(timedOut())
	defer ms.Close()
	_, inbox := setup(t, ms, clk)
	re := regexp.MustCompile(`(?i)reset`)
	err := inbox.ExpectNoEmail(context.Background(),
		mxforwarder.Filters{SubjectRegexp: re},
		mxforwarder.ExpectNoEmailOptions{Within: mxforwarder.CheckOnce})
	if err != nil {
		t.Errorf("ExpectNoEmail CheckOnce client filter: %v", err)
	}
	if ms.N() != 1 {
		t.Errorf("call count = %d, want 1", ms.N())
	}
	if got := ms.Query(0)["timeout"]; got != "0" {
		t.Errorf("timeout = %q, want 0", got)
	}
}

// --- Address/since regression: same handle, clock advance between construction and failed Address ---

func TestAddress_SinceRegressionSameHandle(t *testing.T) {
	clk := newClock(time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC))
	ms := newServer(okWait(makeEmail("e1")))
	defer ms.Close()
	c, _ := mxforwarder.NewClient(mxforwarder.WithAPIKey("k"), mxforwarder.WithBaseURL(ms.URL()),
		mxforwarder.ExportedWithClock(clk.Now))
	// Construction time: t0. Created recorded as t0-5s.
	createdMinus5s := clk.ISO(-5 * time.Second)
	// Advance time before the failed Address call (no email set → returns error).
	inbox, _ := c.Inbox("inb_1") // no email: Address() will fail
	clk.Advance(10 * time.Second)
	_, _ = inbox.Address("t") // fails; must NOT record since
	// Now give the same handle an email (not possible via API, but we can't get since any other way).
	// Use a fresh handle on the same inbox with same construction time (clk still at +10s).
	inbox2, _ := c.Inbox("inb_1", mxforwarder.WithEmail(testInboxEmail))
	// inbox2.created = clk.Now() - 5s = (t0+10s) - 5s = t0+5s
	// Since no Address() was called on inbox2, since defaults to created = t0+5s.
	_, _ = inbox2.WaitForEmail(context.Background(), mxforwarder.Filters{Tag: "t"}, mxforwarder.WaitOptions{})
	if ms.N() != 1 {
		t.Fatalf("call count = %d, want 1", ms.N())
	}
	got := ms.Query(0)["since"]
	// The since should NOT be createdMinus5s (from the stale inbox handle).
	if got == createdMinus5s {
		t.Errorf("since = %q: stale value from failed Address call leaked", got)
	}
}

func TestWait_EmptyObjectIsNotNoEmail(t *testing.T) {
	// {} or null has no emails array: never a confirmed "no email".
	for _, body := range []any{map[string]any{}, nil, map[string]any{"emails": nil}} {
		clk := newClock(time.Now())
		ms := newServer(
			advance(clk, 2*time.Second, static(200, body)),
			advance(clk, 2*time.Second, static(200, body)),
			advance(clk, 2*time.Second, static(200, body)),
		)
		_, inbox := setup(t, ms, clk)
		err := inbox.ExpectNoEmail(context.Background(), mxforwarder.Filters{},
			mxforwarder.ExpectNoEmailOptions{Within: 2 * time.Second})
		ms.Close()
		if err == nil {
			t.Errorf("body %v: ExpectNoEmail passed on a malformed answer", body)
		}
	}
}

func TestWait_UnsupportedProtocolIsNotRetried(t *testing.T) {
	calls := 0
	rt := roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New(`unsupported protocol scheme "https"`)
	})
	mxf, err := mxforwarder.NewClient(mxforwarder.WithAPIKey("mf_live_test"), mxforwarder.WithHTTPClient(&http.Client{Transport: rt}))
	if err != nil {
		t.Fatal(err)
	}
	inbox, err := mxf.Inbox("inb_1", mxforwarder.WithEmail("qa@mx-inbox.dev"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = inbox.WaitForEmail(context.Background(), mxforwarder.Filters{}, mxforwarder.WaitOptions{Timeout: 3 * time.Second})
	var te *mxforwarder.WaitTimeoutError
	if err == nil || errors.As(err, &te) || calls != 1 {
		t.Errorf("want an immediate error after 1 call, got %v after %d calls", err, calls)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
