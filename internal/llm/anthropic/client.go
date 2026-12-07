// Package anthropic is a thin net/http client for the Anthropic Messages API.
// Structured output is obtained by forcing a single tool call whose
// input_schema is the requested JSON Schema; the tool input is the result.
package anthropic

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/dshills/faultline/internal/llm/internal/core"
)

// Name is the provider identifier.
const Name = "anthropic"

// DefaultBaseURL is the API root used when Config.BaseURL is empty.
const DefaultBaseURL = "https://api.anthropic.com"

// APIVersion is sent as the anthropic-version header.
const APIVersion = "2023-06-01"

// DefaultMaxTokens is used when Request.MaxTokens is 0 (the API requires it).
// It is within the output limit of every current Claude model; callers that
// need longer output set Request.MaxTokens explicitly.
const DefaultMaxTokens = 8192

// Client calls POST {base}/v1/messages.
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

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type toolChoice struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

type messagesRequest struct {
	Model      string     `json:"model"`
	MaxTokens  int        `json:"max_tokens"`
	System     string     `json:"system,omitempty"`
	Messages   []message  `json:"messages"`
	Tools      []tool     `json:"tools"`
	ToolChoice toolChoice `json:"tool_choice"`
}

type messagesResponse struct {
	Content []struct {
		Type  string          `json:"type"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
		Text  string          `json:"text"`
	} `json:"content"`
	StopReason string `json:"stop_reason"`
	Usage      struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// Generate implements core.Provider.
func (c *Client) Generate(ctx context.Context, req core.Request) (core.Response, error) {
	if err := core.ValidateRequest(req); err != nil {
		return core.Response{}, fmt.Errorf("%s: %w", Name, err)
	}
	name := core.SchemaName(req)
	maxTokens := req.MaxTokens
	if maxTokens == 0 {
		maxTokens = DefaultMaxTokens
	}
	body := messagesRequest{
		Model:     c.model,
		MaxTokens: maxTokens,
		System:    req.System,
		Messages:  []message{{Role: "user", Content: req.User}},
		Tools: []tool{{
			Name:        name,
			Description: "Return the result as a JSON object matching the input schema.",
			InputSchema: req.JSONSchema,
		}},
		ToolChoice: toolChoice{Type: "tool", Name: name},
	}
	h := http.Header{}
	h.Set("x-api-key", c.apiKey)
	h.Set("anthropic-version", APIVersion)

	data, err := c.http.PostJSON(ctx, c.baseURL+"/v1/messages", h, body)
	if err != nil {
		return core.Response{}, err
	}
	var mr messagesResponse
	if err := json.Unmarshal(data, &mr); err != nil {
		return core.Response{}, fmt.Errorf("%s: %w: decoding response: %w", Name, core.ErrInvalidResponse, err)
	}
	if mr.StopReason == "max_tokens" {
		return core.Response{}, fmt.Errorf("%s: %w: output truncated at the token limit", Name, core.ErrInvalidResponse)
	}
	for _, blk := range mr.Content {
		if blk.Type != "tool_use" || blk.Name != name {
			continue
		}
		text, err := core.ExtractJSON(string(blk.Input))
		if err != nil {
			return core.Response{}, fmt.Errorf("%s: tool input: %w", Name, err)
		}
		return core.Response{Text: text, InputTokens: mr.Usage.InputTokens, OutputTokens: mr.Usage.OutputTokens}, nil
	}
	return core.Response{}, fmt.Errorf("%s: %w: no %q tool_use block in response", Name, core.ErrInvalidResponse, name)
}

var _ core.Provider = (*Client)(nil)
