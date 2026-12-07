// Package openrouter is a thin net/http client for the OpenRouter
// OpenAI-compatible Chat Completions API.
//
// Requests ask for response_format json_schema structured output. Not every
// model routed by OpenRouter supports it: when the API rejects the request
// with HTTP 400 and an error mentioning response_format, the client retries
// once without response_format and instead appends the JSON Schema to the
// user prompt. Callers validate the returned object locally in either case.
package openrouter

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/dshills/faultline/internal/llm/internal/core"
	"github.com/dshills/faultline/internal/llm/internal/oaicompat"
)

// Name is the provider identifier.
const Name = "openrouter"

// DefaultBaseURL is the API root used when Config.BaseURL is empty.
const DefaultBaseURL = "https://openrouter.ai"

// Client calls POST {base}/api/v1/chat/completions.
type Client struct {
	model   string
	apiKey  string
	baseURL string
	http    *core.HTTP
}

// New returns a Client for cfg.
func New(cfg core.Config) *Client {
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		base = DefaultBaseURL
	}
	return &Client{model: cfg.Model, apiKey: cfg.APIKey, baseURL: base, http: core.NewHTTP(Name, cfg)}
}

// Generate implements core.Provider.
func (c *Client) Generate(ctx context.Context, req core.Request) (core.Response, error) {
	if err := core.ValidateRequest(req); err != nil {
		return core.Response{}, fmt.Errorf("%s: %w", Name, err)
	}
	url := c.baseURL + "/api/v1/chat/completions"
	h := http.Header{}
	h.Set("Authorization", "Bearer "+c.apiKey)

	opts := oaicompat.Options{StructuredOutput: true, LegacyMaxTokens: true}
	resp, err := oaicompat.Call(ctx, c.http, Name, url, h, oaicompat.BuildRequest(c.model, req, opts))
	if err == nil || !responseFormatUnsupported(err) {
		return resp, err
	}
	opts.StructuredOutput = false
	resp, err = oaicompat.Call(ctx, c.http, Name, url, h, oaicompat.BuildRequest(c.model, req, opts))
	if err != nil {
		return core.Response{}, fmt.Errorf("%s: retry without response_format: %w", Name, err)
	}
	return resp, nil
}

func responseFormatUnsupported(err error) bool {
	var apiErr *core.APIError
	return errors.As(err, &apiErr) &&
		apiErr.StatusCode == http.StatusBadRequest &&
		strings.Contains(strings.ToLower(apiErr.Message), "response_format")
}

var _ core.Provider = (*Client)(nil)
