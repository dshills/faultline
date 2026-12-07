// Package openai is a thin net/http client for the OpenAI Chat Completions
// API using response_format json_schema structured output.
package openai

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/dshills/faultline/internal/llm/internal/core"
	"github.com/dshills/faultline/internal/llm/internal/oaicompat"
)

// Name is the provider identifier.
const Name = "openai"

// DefaultBaseURL is the API root used when Config.BaseURL is empty.
const DefaultBaseURL = "https://api.openai.com"

// Client calls POST {base}/v1/chat/completions.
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
	body := oaicompat.BuildRequest(c.model, req, oaicompat.Options{StructuredOutput: true})
	h := http.Header{}
	h.Set("Authorization", "Bearer "+c.apiKey)
	return oaicompat.Call(ctx, c.http, Name, c.baseURL+"/v1/chat/completions", h, body)
}

var _ core.Provider = (*Client)(nil)
