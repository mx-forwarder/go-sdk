package mxforwarder

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	defaultRequestTimeout = 30 * time.Second
)

type httpClient struct {
	baseURL string
	apiKey  string
	version string
	client  *http.Client
}

type httpResponse struct {
	status  int
	headers http.Header
	raw     json.RawMessage
}

// doJSON makes a request with an optional JSON body and returns the response.
// accept lists status codes that are returned as success instead of error.
func (h *httpClient) doJSON(ctx context.Context, method, path string, query url.Values, body any, accept ...int) (*httpResponse, error) {
	return h.do(ctx, method, path, query, body, "application/json", accept...)
}

// doRaw makes a request with a raw (non-JSON) body, e.g. message/rfc822.
func (h *httpClient) doRaw(ctx context.Context, method, path string, query url.Values, body []byte, contentType string) (*httpResponse, error) {
	return h.do(ctx, method, path, query, body, contentType)
}

func (h *httpClient) do(ctx context.Context, method, path string, query url.Values, body any, contentType string, accept ...int) (*httpResponse, error) {
	// Add a default deadline for callers with no deadline (not for wait calls, which set their own).
	if _, ok := ctx.Deadline(); !ok {
		var cancel func()
		ctx, cancel = context.WithTimeout(ctx, defaultRequestTimeout)
		defer cancel()
	}

	u, err := url.Parse(h.baseURL + path)
	if err != nil {
		return nil, err
	}
	if len(query) > 0 {
		u.RawQuery = query.Encode()
	}

	var bodyReader io.Reader
	var reqContentType string
	switch v := body.(type) {
	case nil:
		// no body
	case []byte:
		bodyReader = bytes.NewReader(v)
		reqContentType = contentType
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(b)
		reqContentType = "application/json"
	}

	req, err := http.NewRequestWithContext(ctx, method, u.String(), bodyReader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+h.apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "mx-forwarder-go/"+h.version)
	if reqContentType != "" {
		req.Header.Set("Content-Type", reqContentType)
	}

	resp, err := h.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		// Wrap so callers can classify as retriable body-read error.
		return nil, &bodyReadError{cause: readErr}
	}

	acceptSet := make(map[int]bool, len(accept))
	for _, s := range accept {
		acceptSet[s] = true
	}

	if resp.StatusCode/100 == 2 || acceptSet[resp.StatusCode] {
		return &httpResponse{status: resp.StatusCode, headers: resp.Header, raw: raw}, nil
	}

	// Parse error body. Redact before truncating (R6).
	var errObj struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	_ = json.Unmarshal(raw, &errObj)

	// Redact key from decoded fields too (R6: recursive redaction of error strings).
	errObjError := redact(errObj.Error, h.apiKey)
	errObjCode := redact(errObj.Code, h.apiKey)

	rawStr := redact(string(raw), h.apiKey) // redact before length-capping
	msg := errObjError
	if msg == "" {
		if len(rawStr) > 0 && len(rawStr) <= 200 {
			msg = rawStr
		} else {
			msg = resp.Status
		}
	}

	safeBody := json.RawMessage([]byte(rawStr))

	apiErr := &APIError{
		Status:     resp.StatusCode,
		Code:       errObjCode,
		Body:       safeBody,
		RetryAfter: -1, // absent until proven otherwise
		msg:        redact(fmt.Sprintf("%s %s → %d: %s", method, path, resp.StatusCode, msg), h.apiKey),
	}
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		if f, err := strconv.ParseFloat(ra, 64); err == nil && f > 0 && !math.IsNaN(f) && !math.IsInf(f, 0) {
			apiErr.RetryAfter = time.Duration(f * float64(time.Second))
		}
		// empty / non-numeric / NaN / Inf / <= 0 → stays -1 (default 5 s used by retryAfterDur)
	}
	return nil, apiErr
}

// decode unmarshals the response body into dst.
// An empty body is an error when JSON is expected.
func (r *httpResponse) decode(dst any) error {
	return json.Unmarshal(r.raw, dst)
}

func redact(s, key string) string {
	if key == "" {
		return s
	}
	return strings.ReplaceAll(s, key, "[redacted]")
}

// bodyReadError wraps a body-read failure so isBodyOrNetworkError can identify it.
type bodyReadError struct{ cause error }

func (e *bodyReadError) Error() string { return "read response body: " + e.cause.Error() }
func (e *bodyReadError) Unwrap() error { return e.cause }
