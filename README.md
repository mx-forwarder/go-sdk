# go-sdk — MX Forwarder Go SDK

Email testing for end-to-end tests, on [MX Forwarder](https://mx-forwarder.com) test inboxes.
Trigger a flow that sends email, wait for it, read the OTP code or magic link, or assert that nothing was sent.

Standard library only. Go 1.22+.

```sh
go get github.com/mx-forwarder/go-sdk
```

## Quick start

```go
import (
    "context"
    "os"
    "testing"
    "time"
    mxforwarder "github.com/mx-forwarder/go-sdk"
)

func TestSignup(t *testing.T) {
    ctx := context.Background()
    mxf, err := mxforwarder.NewClient() // reads MXF_API_KEY
    if err != nil { t.Fatal(err) }

    // Reuse a pre-created inbox or create one:
    //   inbox, _ := mxf.CreateInbox(ctx, mxforwarder.CreateInboxParams{Label: "signup e2e"})
    inbox, err := mxf.GetInbox(ctx, os.Getenv("MXF_INBOX_ID"))
    if err != nil { t.Fatal(err) }

    tag := mxforwarder.UniqueTag("signup")
    to, err := inbox.Address(tag) // "qa-7f3k2+signup-…@mx-inbox.dev"
    if err != nil { t.Fatal(err) }

    triggerSignup(to) // your app sends the email

    email, err := inbox.WaitForEmail(ctx,
        mxforwarder.Filters{To: to},
        mxforwarder.WaitOptions{Timeout: 60 * time.Second},
    )
    if err != nil { t.Fatal(err) }
    code, err := mxforwarder.GetCode(email, nil)
    if err != nil { t.Fatal(err) }
    _ = code // use code…
}
```

Create an API key in Dashboard > API keys (a `member` key can create inboxes, wait, ingest, and purge) and set `MXF_API_KEY`.

## Tags

`inbox+tag@mx-inbox.dev` is delivered to `inbox` with tag `tag`. Tags are free and unlimited, so give each test (or parallel CI run) its own tag instead of its own inbox.

A tag is 1–64 characters of `a-z 0-9 . _ -`. The SDK rejects anything else before making a request. `UniqueTag(prefix)` makes a valid, unique one.

```go
tag := mxforwarder.UniqueTag("reset")  // e.g. "reset-1q2w3e-4r5t6y"
mxforwarder.ValidTag(tag)              // true
mxforwarder.TagOfAddress("qa+reset-1q2w3e-4r5t6y@mx-inbox.dev")
// => ("reset-1q2w3e-4r5t6y", true)
```

## Inbox handles

```go
// From an existing inbox ID (fetches address from server):
inbox, err := mxf.GetInbox(ctx, os.Getenv("MXF_INBOX_ID"))

// Lightweight handle (no network, supply email yourself):
local, err := mxf.Inbox("inb_1", mxforwarder.WithEmail("qa@mx-inbox.dev"))

// With a default tag applied to all calls on this handle:
tagged, err := mxf.Inbox("inb_1",
    mxforwarder.WithEmail("qa@mx-inbox.dev"),
    mxforwarder.WithTag("ci-7"),
)
```

`Client.Inbox` returns `(*Inbox, error)` and validates the inbox ID and tag at construction.

## Creating, sending and cleaning up

```go
// A new test inbox (key with write access). WebhookURL is optional.
inbox, err := mxf.CreateInbox(ctx, mxforwarder.CreateInboxParams{Label: "signup e2e", Tag: "ci-7"})
// inbox.WebhookSecret: the webhook signing secret, returned only at creation.

// Send through HTTP ingest (no SMTP needed); same pipeline and limits as MX mail.
_, err = inbox.SendTestEmail(ctx, mxforwarder.TestEmail{
    From:    "Acme <app@acme.example>",
    Subject: "Verify your email",
    Text:    "Your code is 482913",
}, mxforwarder.IngestOptions{})

// A raw RFC 822 message.
_, err = inbox.Ingest(ctx, rawMessage, mxforwarder.IngestOptions{Tag: "ci-7"})

// Delete the handle's tag (Tag nil), one tag, or the whole inbox (Tag pointing to "").
all := ""
_, err = inbox.Purge(ctx, mxforwarder.PurgeOptions{Tag: &all})

// Delete the inbox and its mail (admin key).
err = inbox.Delete(ctx)
```

### Simulate a bounce

Mail to `inbox+reject@mx-inbox.dev`, or a tag starting with `reject-` (for example `mxforwarder.UniqueTag("reject")`), is refused at SMTP with a permanent error, like a hard bounce. Nothing is stored or counted. Over HTTP ingest the same tag returns an `*APIError` with status 422 and code `simulated_rejection`.

## Waiting and filters

```go
// First matching email, up to 60 s.
email, err := inbox.WaitForEmail(ctx, mxforwarder.Filters{
    Tag:     tag,
    Subject: "Verify",        // server-side: subject contains
    From:    "noreply@acme.example",
}, mxforwarder.WaitOptions{Timeout: 90 * time.Second})

// Multiple emails.
emails, err := inbox.WaitForEmails(ctx, filters, mxforwarder.WaitManyOptions{Count: 3})

// Assert nothing arrives within 5 s.
err = inbox.ExpectNoEmail(ctx, mxforwarder.Filters{Tag: tag}, mxforwarder.ExpectNoEmailOptions{})

// Immediate check: one request, timeout=0 sent to server.
email, err = inbox.WaitForEmail(ctx, filters, mxforwarder.WaitOptions{Timeout: mxforwarder.CheckOnce})
```

**Filter reference**

| Field | Server or client | Matches |
|---|---|---|
| `Tag`, `TagPrefix` | server | exact tag or prefix |
| `To` | server | envelope recipient or any To/Cc address |
| `From` | server | exact From address or envelope sender |
| `FromRegexp` | client | regexp tested on the From address |
| `Subject` | server | "subject contains" |
| `SubjectRegexp` | client | regexp tested on the subject |
| `Q` | server | full-text search |
| `HasAttachments` | server | attachment presence |
| `Match` | client | `func(*Email) bool` |

String filters run on the server. Regexp and `Match` filters run in the SDK, which skips non-matching emails and continues waiting.

### How waiting works

Each server wait lasts at most 25 s; `WaitForEmail` repeats them until its own timeout. Every call starts again from the original `since`, and emails already seen are skipped by id, so nothing between two calls is lost. A `408` from the server (its wait timed out) is not an error: the SDK continues. When the account hit its daily, monthly or storage cap, the `*WaitTimeoutError` says so (`LimitReached`), so refused mail isn't read as "no email".

A `429` is retried after `Retry-After` (5 s when it is missing), and a 500/502/503/504, network error or malformed answer after 1 s. Pauses never run past your timeout. When the deadline passes on such a failure, the SDK checks once more; if that fails too, the timeout error wraps it. With `FromRegexp`, `SubjectRegexp` or `Match`, the SDK keeps checking past the deadline while the server still returns full pages, so a matching email already in the inbox is never missed. Cancelling `ctx` stops a wait at once.

Requests never follow redirects, and errors never include your API key.

### Since and clock skew

A wait only sees mail received after `since`. By default, `since` is the first time `inbox.Address(tag)` was called for that tag, minus 5 s to absorb clock skew. Pass `WaitOptions{Since: mxforwarder.SinceTime(t)}` to override.

## Helpers

```go
// Best OTP code from the email.
code, err := mxforwarder.GetCode(email, nil)

// With a regexp (matches extracted codes first, then falls back to subject/body).
code, err = mxforwarder.GetCode(email, regexp.MustCompile(`\d{6}`))

// First action link (verify, sign-in, reset, invite).
link, err := mxforwarder.GetLink(email)

// By URL substring, regexp, anchor text, kind, or action flag.
action := true
link, err = mxforwarder.GetLink(email, mxforwarder.LinkMatch{
    URL:    "/verify",
    Action: &action,
})
```

## Verifying webhooks

The signing secret comes from the dashboard or from `inbox.WebhookSecret` returned by `CreateInbox`.

```go
http.HandleFunc("/webhook", func(w http.ResponseWriter, r *http.Request) {
    // Limit body before reading; keep the full bytes for HMAC.
    body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
    if err != nil {
        http.Error(w, "unreadable body", http.StatusBadRequest)
        return
    }
    if err := mxforwarder.VerifyWebhook(body, r.Header, os.Getenv("WEBHOOK_SECRET")); err != nil {
        http.Error(w, "unauthorized", http.StatusUnauthorized)
        return
    }
    // process payload…
    w.WriteHeader(http.StatusOK)
})
```

Headers verified: `X-MailForwarder-Delivery-ID`, `X-MailForwarder-Timestamp`, `X-MailForwarder-Signature-V2`.
Tolerance: ±300 s. During secret rotation, the header carries two `v2=` entries; either one matching is sufficient.

**Sentinel errors** (use `errors.Is`):

| Error | Meaning |
|---|---|
| `ErrInvalidSignature` | HMAC mismatch, empty secret, or missing delivery ID |
| `ErrTimestampOutOfRange` | timestamp is not pure digits, or outside tolerance |
| `ErrInvalidTolerance` | negative tolerance passed to `WithTolerance` |

## Errors

Test `*WaitTimeoutError` before `*APIError`; `WaitTimeoutError` wraps an `*APIError` in its `Cause` field.

```go
var ae *mxforwarder.APIError
var te *mxforwarder.WaitTimeoutError
var ue *mxforwarder.UnexpectedEmailError

switch {
case errors.As(err, &te):  // check WaitTimeoutError first
    fmt.Println("partial results:", te.Received)
    if te.LimitReached != "" {
        fmt.Println("account cap:", te.LimitReached)
    }
    if te.Cause != nil {
        fmt.Println("last check failed:", te.Cause)
    }

case errors.As(err, &ae):
    fmt.Println(ae.Status, ae.Code)

case errors.As(err, &ue):
    fmt.Println("unexpected emails:", ue.Emails)
}
```

## Configuration

| Option | Default |
|---|---|
| `WithAPIKey(key)` | `MXF_API_KEY` env var |
| `WithBaseURL(url)` | `MXF_BASE_URL` env var, else `https://mx-forwarder.com` |
| `WithHTTPClient(c)` | `&http.Client{}` |

## Full API reference

https://mx-forwarder.com/docs
