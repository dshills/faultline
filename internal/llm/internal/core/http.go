package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dshills/faultline/internal/redact"
)

// Retry policy.
const (
	MaxRetries    = 3
	BaseDelay     = time.Second
	MaxDelay      = 30 * time.Second
	MaxRetryAfter = 60 * time.Second

	// DefaultTimeout bounds each attempt when Config.Timeout is 0, so an
	// unresponsive server cannot block forever.
	DefaultTimeout = 180 * time.Second

	maxBodyBytes      = 16 << 20 // 2xx response bodies larger than this are rejected
	maxErrorBodyBytes = 64 << 10 // only this much of a non-2xx body is read
	maxMessageBytes   = 512      // error message excerpt length
)

// HTTP posts JSON to a provider with retries, per-attempt timeouts, and
// secret redaction of every error it returns.
type HTTP struct {
	provider string
	client   *http.Client
	timeout  time.Duration
	sleep    SleepFunc
	logger   *slog.Logger
	secrets  []string
}

// NewHTTP builds the HTTP helper for provider from cfg.
func NewHTTP(provider string, cfg Config) *HTTP {
	h := &HTTP{
		provider: provider,
		client:   cfg.HTTPClient,
		timeout:  cfg.Timeout,
		sleep:    cfg.Sleep,
		logger:   cfg.Logger,
	}
	// Never follow redirects: provider API keys travel in custom headers
	// (x-api-key, x-goog-api-key) that net/http would forward to another
	// host. Work on a copy so the caller's client is never mutated.
	var c http.Client
	if h.client != nil {
		c = *h.client
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	h.client = &c
	if h.timeout <= 0 {
		h.timeout = DefaultTimeout
	}
	if h.sleep == nil {
		h.sleep = Sleep
	}
	if h.logger == nil {
		h.logger = slog.New(discardHandler{})
	}
	if cfg.APIKey != "" {
		h.secrets = []string{cfg.APIKey}
	}
	return h
}

// Redact scrubs the configured API key from s.
func (h *HTTP) Redact(s string) string { return redact.String(s, h.secrets) }

// PostJSON marshals body, POSTs it to url with headers, and returns the 2xx
// response body. Responses with status 429 or 5xx and transport failures are
// retried up to MaxRetries times with exponential backoff (honoring a
// Retry-After header given in seconds). Other non-2xx responses return an
// *APIError immediately; other permanent failures (unencodable body, invalid
// URL, oversized 2xx body) are not retried either. Redirects are never
// followed; a 3xx response is a non-retryable *APIError. Every returned error is
// redacted and never wraps an unredacted error, except context errors.
func (h *HTTP) PostJSON(ctx context.Context, endpoint string, headers http.Header, body any) ([]byte, error) {
	if err := validateEndpoint(endpoint); err != nil {
		return nil, fmt.Errorf("%s: %w: %s", h.provider, ErrInvalidRequest, h.Redact(err.Error()))
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("%s: %w: encoding request: %s", h.provider, ErrInvalidRequest, h.Redact(err.Error()))
	}
	var lastErr error
	for attempt := 0; ; attempt++ {
		res := h.do(ctx, endpoint, headers, payload)
		if res.err == nil {
			return res.body, nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("%s: %w: %w", h.provider, ErrTransport, ctxErr)
		}
		if !res.retryable {
			return nil, res.err
		}
		lastErr = res.err
		if attempt >= MaxRetries {
			break
		}
		delay := backoff(attempt, res.retryAfter)
		h.logger.LogAttrs(ctx, slog.LevelDebug, "llm request failed; retrying",
			slog.String("provider", h.provider),
			slog.Int("attempt", attempt+1),
			slog.Duration("delay", delay),
			slog.String("error", res.err.Error()))
		if err := h.sleep(ctx, delay); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, fmt.Errorf("%s: %w: %w", h.provider, ErrTransport, ctxErr)
			}
			return nil, fmt.Errorf("%s: %w: waiting to retry: %s", h.provider, ErrTransport, h.Redact(err.Error()))
		}
	}
	return nil, fmt.Errorf("%s: %w after %d attempts: %w", h.provider, ErrRetriesExhausted, MaxRetries+1, lastErr)
}

// validateEndpoint rejects URLs that can never succeed, so they are not
// retried as transport failures.
func validateEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil {
		return fmt.Errorf("invalid endpoint URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("endpoint URL %q: scheme must be http or https", endpoint)
	}
	if u.Host == "" {
		return fmt.Errorf("endpoint URL %q: missing host", endpoint)
	}
	return nil
}

// attempt is the outcome of one HTTP request.
type attempt struct {
	body       []byte
	err        error
	retryable  bool
	retryAfter time.Duration // non-zero when the server sent a usable Retry-After
}

// do performs a single attempt.
func (h *HTTP) do(ctx context.Context, endpoint string, headers http.Header, payload []byte) attempt {
	if h.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, h.timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return attempt{err: fmt.Errorf("%s: %w: building request: %s", h.provider, ErrInvalidRequest, h.Redact(err.Error()))}
	}
	for k, vs := range headers {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := h.client.Do(req)
	if err != nil {
		// The error string may contain the URL; redact it and do not wrap
		// the original so no unredacted text is reachable via Unwrap.
		return attempt{err: fmt.Errorf("%s: %w: %s", h.provider, ErrTransport, h.Redact(err.Error())), retryable: true}
	}
	defer func() { _ = resp.Body.Close() }()

	ok := resp.StatusCode >= 200 && resp.StatusCode < 300
	limit := int64(maxBodyBytes + 1)
	if !ok {
		limit = maxErrorBodyBytes
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil && ok {
		return attempt{err: fmt.Errorf("%s: %w: reading response: %s", h.provider, ErrTransport, h.Redact(err.Error())), retryable: true}
	}
	h.logger.LogAttrs(ctx, slog.LevelDebug, "llm response",
		slog.String("provider", h.provider),
		slog.Int("status", resp.StatusCode),
		slog.Int("bytes", len(data)))
	if !ok {
		// Classify by status even if the error body was cut short or
		// unreadable: only 429/5xx are retried.
		apiErr := &APIError{
			Provider:   h.provider,
			StatusCode: resp.StatusCode,
			Message:    truncate(h.Redact(errorMessage(data, resp.Status))),
		}
		return attempt{err: apiErr, retryable: apiErr.Retryable(), retryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
	}
	if len(data) > maxBodyBytes {
		return attempt{err: fmt.Errorf("%s: %w: response body exceeds %d bytes", h.provider, ErrInvalidResponse, maxBodyBytes)}
	}
	return attempt{body: data}
}

// backoff returns the delay before retry number attempt+1.
func backoff(attempt int, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		return min(retryAfter, MaxRetryAfter)
	}
	d := BaseDelay << attempt
	if d <= 0 || d > MaxDelay {
		return MaxDelay
	}
	return d
}

func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0
	}
	if n > int(MaxRetryAfter/time.Second) {
		return MaxRetryAfter
	}
	return time.Duration(n) * time.Second
}

// errorMessage extracts a human-readable message from a provider error body.
// It understands {"error":{"message":...}}, {"error":"..."}, {"message":...},
// and a top-level array whose first element is one of those (Gemini sometimes
// wraps errors in an array); otherwise it falls back to the raw body, then to
// status. The result is not truncated so that it can be redacted first.
func errorMessage(body []byte, status string) string {
	if msg := jsonErrorMessage(body); msg != "" {
		return msg
	}
	if s := strings.TrimSpace(string(body)); s != "" {
		return s
	}
	return status
}

type errorBody struct {
	Error   json.RawMessage `json:"error"`
	Message string          `json:"message"`
}

// jsonErrorMessage decodes body at most twice (once as a single-level array,
// once as an object); nested arrays are not followed.
func jsonErrorMessage(body []byte) string {
	var v errorBody
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var arr []errorBody
		if err := json.Unmarshal(trimmed, &arr); err != nil || len(arr) == 0 {
			return ""
		}
		v = arr[0]
	} else if err := json.Unmarshal(trimmed, &v); err != nil {
		return ""
	}
	if len(v.Error) > 0 {
		var s string
		if json.Unmarshal(v.Error, &s) == nil && s != "" {
			return s
		}
		var obj struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		}
		if json.Unmarshal(v.Error, &obj) == nil && obj.Message != "" {
			if obj.Type != "" {
				return obj.Type + ": " + obj.Message
			}
			return obj.Message
		}
	}
	return v.Message
}

func truncate(s string) string {
	if len(s) <= maxMessageBytes {
		return s
	}
	return s[:maxMessageBytes] + "..."
}

// discardHandler drops all records (slog.DiscardHandler needs Go 1.24).
type discardHandler struct{}

func (discardHandler) Enabled(context.Context, slog.Level) bool  { return false }
func (discardHandler) Handle(context.Context, slog.Record) error { return nil }
func (d discardHandler) WithAttrs([]slog.Attr) slog.Handler      { return d }
func (d discardHandler) WithGroup(string) slog.Handler           { return d }
