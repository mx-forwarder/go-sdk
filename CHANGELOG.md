# Changelog

## [Unreleased] — v0.1.0

Initial release.

- `Client`: `NewClient`, `CreateInbox`, `GetInbox`, `Inbox`
- `Inbox`: `Address`, `WaitForEmail`, `WaitForEmails`, `ExpectNoEmail`, `Purge`, `SendTestEmail`, `Ingest`, `Delete`
- Helpers: `GetCode`, `GetLink`, `ValidTag`, `UniqueTag`, `TagOfAddress`
- Webhooks: `VerifyWebhook` with `ErrInvalidSignature` / `ErrTimestampOutOfRange`
- Errors: `*APIError`, `*WaitTimeoutError`, `*UnexpectedEmailError`
