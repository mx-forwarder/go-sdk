package mxforwarder

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	defaultBaseURL = "https://mx-forwarder.com"
	sdkVersion     = "0.1.0"
)

// Client is an authenticated MX Forwarder API client.
type Client struct {
	baseURL string
	http    *httpClient
	now     func() time.Time
}

// Option configures a Client.
type Option func(*clientConfig)

type clientConfig struct {
	apiKey     string
	apiKeySet  bool // true when WithAPIKey was called explicitly
	baseURL    string
	httpClient *http.Client
	now        func() time.Time
}

// WithAPIKey sets the API key. Default: MXF_API_KEY env var.
// An explicitly empty key is an error.
func WithAPIKey(key string) Option {
	return func(c *clientConfig) { c.apiKey = key; c.apiKeySet = true }
}

// WithBaseURL sets the API base URL. Default: MXF_BASE_URL env var, else https://mx-forwarder.com.
// The path prefix is preserved, e.g. "https://gw.example/mxf" → "https://gw.example/mxf/api/...".
// The URL must use http or https and must not contain a query string or fragment.
func WithBaseURL(u string) Option {
	return func(c *clientConfig) { c.baseURL = u }
}

// WithHTTPClient sets the underlying HTTP client.
func WithHTTPClient(c *http.Client) Option {
	return func(cfg *clientConfig) { cfg.httpClient = c }
}

// withClock is an unexported option used in tests to control time.
func withClock(fn func() time.Time) Option {
	return func(c *clientConfig) { c.now = fn }
}

// NewClient creates a Client. Returns an error when the API key is missing or invalid,
// or when the base URL is invalid.
func NewClient(opts ...Option) (*Client, error) {
	cfg := &clientConfig{}
	for _, o := range opts {
		o(cfg)
	}

	// API key: use explicit value or fall back to env.
	apiKey := cfg.apiKey
	if !cfg.apiKeySet {
		apiKey = os.Getenv("MXF_API_KEY")
	}
	if apiKey == "" {
		return nil, fmt.Errorf("MX Forwarder API key missing: use WithAPIKey or set MXF_API_KEY")
	}
	if !isValidAPIKey(apiKey) {
		return nil, fmt.Errorf("the API key contains a space, line break, control or non-ASCII character; check MXF_API_KEY")
	}

	// Base URL.
	rawURL := cfg.baseURL
	if rawURL == "" {
		rawURL = os.Getenv("MXF_BASE_URL")
	}
	if rawURL == "" {
		rawURL = defaultBaseURL
	}
	rawURL = strings.TrimRight(rawURL, "/")
	if err := validateBaseURL(rawURL); err != nil {
		return nil, err
	}

	// HTTP client: use a shallow copy so we can set CheckRedirect without
	// mutating a caller-supplied client.
	hc := cfg.httpClient
	if hc == nil {
		hc = &http.Client{}
	}
	hc2 := *hc
	hc2.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		// Refuse all redirects; a 3xx will be returned as an APIError.
		return http.ErrUseLastResponse
	}

	now := cfg.now
	if now == nil {
		now = time.Now
	}
	return &Client{
		baseURL: rawURL,
		http: &httpClient{
			baseURL: rawURL,
			apiKey:  apiKey,
			version: sdkVersion,
			client:  &hc2,
		},
		now: now,
	}, nil
}

// CreateInbox creates a test inbox. The returned handle uses params.Tag as its default tag.
// The handle exposes WebhookSecret when the server returns one.
func (c *Client) CreateInbox(ctx context.Context, params CreateInboxParams) (*Inbox, error) {
	if params.Tag != "" {
		if err := assertTag(params.Tag, "tag"); err != nil {
			return nil, err
		}
	}
	reqBody := map[string]any{"kind": "test"}
	if params.Label != "" {
		reqBody["label"] = params.Label
	}
	if params.WebhookURL != "" {
		reqBody["webhook_url"] = params.WebhookURL
	}
	resp, err := c.http.doJSON(ctx, "POST", "/api/addresses", nil, reqBody)
	if err != nil {
		return nil, err
	}
	var body createInboxResponse
	if decErr := resp.decode(&body); decErr != nil || body.Address.ID == "" {
		return nil, fmt.Errorf("unexpected response, not an address: check the base URL")
	}
	inbox := c.handleFromRow(body.Address, params.Tag)
	inbox.WebhookSecret = body.WebhookSecret
	return inbox, nil
}

// GetInbox loads an existing test inbox by id.
func (c *Client) GetInbox(ctx context.Context, id string, opts ...InboxHandleOption) (*Inbox, error) {
	if err := validateInboxID(id); err != nil {
		return nil, err
	}
	cfg := applyInboxHandleOpts(opts)
	if cfg.err != nil {
		return nil, cfg.err
	}
	if cfg.tag != "" {
		if err := assertTag(cfg.tag, "tag"); err != nil {
			return nil, err
		}
	}
	resp, err := c.http.doJSON(ctx, "GET", "/api/addresses/"+url.PathEscape(id), nil, nil)
	if err != nil {
		return nil, err
	}
	var body struct {
		Address addressRow `json:"address"`
	}
	if decErr := resp.decode(&body); decErr != nil || body.Address.ID == "" {
		return nil, fmt.Errorf("unexpected response, not an address: check the base URL")
	}
	if body.Address.ID != id {
		return nil, fmt.Errorf("unexpected response: the response is for another address")
	}
	if body.Address.Kind != "" && body.Address.Kind != "test" {
		return nil, fmt.Errorf("address %s is a forwarding address, not a test inbox", id)
	}
	return c.handleFromRow(body.Address, cfg.tag), nil
}

// Inbox returns a handle for an existing inbox without making a request.
// Address() requires the email to be set via WithEmail.
// Returns an error if WithTag is passed an invalid tag, or if the id is invalid.
func (c *Client) Inbox(id string, opts ...InboxHandleOption) (*Inbox, error) {
	if err := validateInboxID(id); err != nil {
		return nil, err
	}
	cfg := applyInboxHandleOpts(opts)
	if cfg.err != nil {
		return nil, cfg.err
	}
	return newInbox(c.http, id, cfg.email, cfg.tag, "", c.now), nil
}

type createInboxResponse struct {
	Address       addressRow `json:"address"`
	WebhookSecret string     `json:"webhook_secret"`
}

type addressRow struct {
	ID        string  `json:"id"`
	LocalPart string  `json:"local_part"`
	Domain    string  `json:"domain"`
	Email     string  `json:"email"`
	Kind      string  `json:"kind"`
	Label     *string `json:"label"`
}

func (c *Client) handleFromRow(row addressRow, tag string) *Inbox {
	email := row.Email
	if email == "" && row.Domain != "" {
		email = row.LocalPart + "@" + row.Domain
	}
	label := ""
	if row.Label != nil {
		label = *row.Label
	}
	return newInbox(c.http, row.ID, email, tag, label, c.now)
}

// InboxHandleOption configures the Inbox and GetInbox methods.
type InboxHandleOption func(*inboxHandleCfg)

type inboxHandleCfg struct {
	tag   string
	email string
	err   error
}

func applyInboxHandleOpts(opts []InboxHandleOption) inboxHandleCfg {
	var cfg inboxHandleCfg
	for _, o := range opts {
		o(&cfg)
	}
	return cfg
}

// WithTag sets the handle's default tag. Returns an error at construction time
// (via GetInbox or Inbox) if the tag is invalid.
func WithTag(tag string) InboxHandleOption {
	return func(c *inboxHandleCfg) {
		if c.err != nil {
			return
		}
		if err := assertTag(tag, "tag"); err != nil {
			c.err = err
			return
		}
		c.tag = tag
	}
}

// WithEmail sets the email address for a handle created via Client.Inbox.
func WithEmail(email string) InboxHandleOption {
	return func(c *inboxHandleCfg) { c.email = email }
}

// --- validation helpers ---

// isValidAPIKey reports whether key contains only visible ASCII (0x21–0x7e).
func isValidAPIKey(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		if key[i] < 0x21 || key[i] > 0x7e {
			return false
		}
	}
	return true
}

// validateBaseURL checks scheme, host, and that there is no query/fragment/whitespace.
// R8: does not echo the URL in the error message (it may carry a key).
func validateBaseURL(rawURL string) error {
	// Reject whitespace and control characters (may survive URL parsing).
	for i := 0; i < len(rawURL); i++ {
		c := rawURL[i]
		if c <= 0x20 || c == 0x7f {
			return fmt.Errorf("invalid base URL: it must be an http(s) URL without credentials, query or fragment")
		}
	}
	// Reject bare ? or # delimiters before url.Parse normalises them.
	if strings.Contains(rawURL, "?") || strings.Contains(rawURL, "#") {
		return fmt.Errorf("invalid base URL: it must be an http(s) URL without credentials, query or fragment")
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("invalid base URL: it must be an http(s) URL without credentials, query or fragment")
	}
	return nil
}

// validateInboxID rejects ids that would produce invalid URL paths.
func validateInboxID(id string) error {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\x00") {
		return fmt.Errorf("invalid inbox id %q: must not be empty, '.', '..', or contain '/'", id)
	}
	return nil
}
