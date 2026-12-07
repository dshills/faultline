// Package core holds the types, errors, HTTP retry logic, and JSON helpers
// shared by the provider clients under internal/llm. It exists so that the
// provider packages and the public llm package can share definitions without
// an import cycle; package llm re-exports everything callers need.
package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

// Provider generates a single structured JSON response for a prompt.
type Provider interface {
	// Generate sends req to the model and returns the JSON object it produced
	// as text. All failures are returned as errors wrapping one of the
	// sentinel errors below or an *APIError.
	Generate(ctx context.Context, req Request) (Response, error)
}

// Request is a single structured-output prompt.
type Request struct {
	System     string          // system prompt
	User       string          // user prompt
	JSONSchema json.RawMessage // JSON Schema the returned object must match
	SchemaName string          // short identifier for the schema; defaults to "output"
	MaxTokens  int             // output token limit; 0 selects the provider default
}

// Response is the model output.
type Response struct {
	Text         string // the JSON object, as text
	InputTokens  int
	OutputTokens int
}

// Sentinel errors. Every error produced by the llm packages wraps one of
// these or is an *APIError, so callers can categorize them (exit code 3).
var (
	// ErrUnknownProvider: the provider name is not supported.
	ErrUnknownProvider = errors.New("unknown LLM provider")
	// ErrMissingModel: no model was configured.
	ErrMissingModel = errors.New("LLM model not configured")
	// ErrMissingAPIKey: the provider's API key environment variable is unset.
	ErrMissingAPIKey = errors.New("LLM API key not set")
	// ErrInvalidRequest: the Request is malformed (e.g. empty or invalid schema).
	ErrInvalidRequest = errors.New("invalid LLM request")
	// ErrTransport: the HTTP request could not be completed.
	ErrTransport = errors.New("LLM transport error")
	// ErrRetriesExhausted: retryable failures persisted past the retry limit.
	ErrRetriesExhausted = errors.New("LLM retries exhausted")
	// ErrInvalidResponse: the provider answered but the response holds no
	// usable JSON object.
	ErrInvalidResponse = errors.New("invalid LLM response")
	// ErrExhausted: a replaying fake provider has no more recorded responses.
	ErrExhausted = errors.New("recorded LLM responses exhausted")
)

// APIError is a non-2xx HTTP response from a provider. Message is extracted
// from the response body and redacted; request headers are never included.
type APIError struct {
	Provider   string
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s API error: HTTP %d: %s", e.Provider, e.StatusCode, e.Message)
}

// Retryable reports whether the status is worth retrying (429 or 5xx).
func (e *APIError) Retryable() bool {
	return e.StatusCode == http.StatusTooManyRequests || e.StatusCode >= 500
}

// SleepFunc waits for d or until ctx is done, returning ctx.Err() in the
// latter case.
type SleepFunc func(ctx context.Context, d time.Duration) error

// Sleep is the default SleepFunc backed by a timer.
func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Config is the resolved configuration for one provider client.
type Config struct {
	APIKey     string
	Model      string
	BaseURL    string        // empty selects the provider's default
	HTTPClient *http.Client  // nil selects a fresh client
	Timeout    time.Duration // per-attempt timeout; 0 selects DefaultTimeout
	Sleep      SleepFunc     // nil selects Sleep
	Logger     *slog.Logger  // nil discards diagnostics
}

// ValidateRequest checks the fields every provider needs.
func ValidateRequest(req Request) error {
	if req.User == "" {
		return fmt.Errorf("%w: empty user prompt", ErrInvalidRequest)
	}
	if len(req.JSONSchema) == 0 {
		return fmt.Errorf("%w: missing JSON schema", ErrInvalidRequest)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(req.JSONSchema, &obj); err != nil {
		return fmt.Errorf("%w: JSON schema is not a JSON object: %w", ErrInvalidRequest, err)
	}
	if obj == nil { // the literal null decodes without error
		return fmt.Errorf("%w: JSON schema is not a JSON object", ErrInvalidRequest)
	}
	if req.MaxTokens < 0 {
		return fmt.Errorf("%w: negative MaxTokens", ErrInvalidRequest)
	}
	return nil
}

// SchemaName returns a provider-safe schema/tool name derived from
// req.SchemaName: only [A-Za-z0-9_-], at most 64 characters, default "output".
func SchemaName(req Request) string {
	b := make([]byte, 0, len(req.SchemaName))
	for i := 0; i < len(req.SchemaName) && len(b) < 64; i++ {
		c := req.SchemaName[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
			b = append(b, c)
		default:
			b = append(b, '_')
		}
	}
	if len(b) == 0 {
		return "output"
	}
	return string(b)
}

// SchemaInstruction returns the user prompt with an instruction to return only
// a JSON object matching the request's schema appended. It is used where a
// provider's native structured-output support is not used.
func SchemaInstruction(req Request) string {
	return req.User + "\n\nReturn only a JSON object matching this JSON Schema, with no prose and no code fences:\n" + string(req.JSONSchema)
}
