// Package llm is Faultline's provider-neutral interface to large language
// models (SPEC.md §14, PLAN.md D8). A Provider turns one prompt plus a JSON
// Schema into one JSON object, using each provider's structured-output
// mechanism. Clients are thin net/http implementations in the provider
// subpackages; New selects one by name.
//
// API keys are read only from the providers' standard environment variables
// and never appear in returned errors or log records.
package llm

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/dshills/faultline/internal/llm/anthropic"
	"github.com/dshills/faultline/internal/llm/gemini"
	"github.com/dshills/faultline/internal/llm/internal/core"
	"github.com/dshills/faultline/internal/llm/openai"
	"github.com/dshills/faultline/internal/llm/openrouter"
)

// Provider generates a single structured JSON response for a prompt.
type Provider = core.Provider

// Request is a single structured-output prompt.
type Request = core.Request

// Response is the model output; Text holds the JSON object.
type Response = core.Response

// APIError is a non-2xx HTTP response from a provider.
type APIError = core.APIError

// SleepFunc waits for a duration or until the context is done.
type SleepFunc = core.SleepFunc

// Errors. Every error returned by New or Provider.Generate wraps one of these
// sentinels or an *APIError (or a context error, wrapped with
// ErrTransport); all of them are extraction failures (exit code 3).
var (
	ErrUnknownProvider  = core.ErrUnknownProvider
	ErrMissingModel     = core.ErrMissingModel
	ErrMissingAPIKey    = core.ErrMissingAPIKey
	ErrInvalidRequest   = core.ErrInvalidRequest
	ErrTransport        = core.ErrTransport
	ErrRetriesExhausted = core.ErrRetriesExhausted
	ErrInvalidResponse  = core.ErrInvalidResponse
	ErrExhausted        = core.ErrExhausted
)

// Supported provider names.
const (
	Anthropic  = anthropic.Name
	OpenAI     = openai.Name
	Gemini     = gemini.Name
	OpenRouter = openrouter.Name
)

// Providers lists the supported provider names.
var Providers = []string{Anthropic, OpenAI, Gemini, OpenRouter}

// APIKeyEnv returns the environment variable holding provider's API key.
func APIKeyEnv(provider string) (string, bool) {
	switch provider {
	case Anthropic:
		return "ANTHROPIC_API_KEY", true
	case OpenAI:
		return "OPENAI_API_KEY", true
	case Gemini:
		return "GEMINI_API_KEY", true
	case OpenRouter:
		return "OPENROUTER_API_KEY", true
	}
	return "", false
}

// Options configure a Provider. The zero value is usable.
type Options struct {
	// Timeout bounds each HTTP attempt; 0 selects a 180s default.
	Timeout time.Duration
	// HTTPClient is used for requests (a copy that never follows redirects);
	// nil selects a fresh http.Client.
	HTTPClient *http.Client
	// BaseURL overrides the provider's API root (tests).
	BaseURL string
	// Env looks up environment variables; nil selects os.LookupEnv.
	Env func(string) (string, bool)
	// Logger receives debug diagnostics (provider, attempt, status); nil
	// discards them. Wrap it with redact.NewHandler before passing it in.
	Logger *slog.Logger
	// Sleep waits between retries; nil selects a real timer (tests inject a
	// no-op to run fast).
	Sleep SleepFunc
}

// New returns the Provider for provider ("anthropic", "openai", "gemini",
// "openrouter") using model. It fails if the provider is unknown, the model
// is empty, or the provider's API key environment variable is unset or empty.
func New(provider, model string, opts Options) (Provider, error) {
	keyVar, ok := APIKeyEnv(provider)
	if !ok {
		return nil, fmt.Errorf("%w %q: must be one of %s", ErrUnknownProvider, provider, strings.Join(Providers, ", "))
	}
	if strings.TrimSpace(model) == "" {
		return nil, fmt.Errorf("%w for provider %s: set llm.model in .faultline/config.yaml or FAULTLINE_LLM_MODEL", ErrMissingModel, provider)
	}
	env := opts.Env
	if env == nil {
		env = os.LookupEnv
	}
	key, _ := env(keyVar)
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, fmt.Errorf("%w: environment variable %s is not set", ErrMissingAPIKey, keyVar)
	}
	cfg := core.Config{
		APIKey:     key,
		Model:      model,
		BaseURL:    opts.BaseURL,
		HTTPClient: opts.HTTPClient,
		Timeout:    opts.Timeout,
		Sleep:      opts.Sleep,
		Logger:     opts.Logger,
	}
	switch provider {
	case Anthropic:
		return anthropic.New(cfg), nil
	case OpenAI:
		return openai.New(cfg), nil
	case Gemini:
		return gemini.New(cfg), nil
	default:
		return openrouter.New(cfg), nil
	}
}
