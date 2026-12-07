// Package anthropic is a thin net/http client for the Anthropic Messages API.
// Structured output uses output_config.format (json_schema): the response's
// text is the JSON result. Forced tool use is not used: current models
// reject tool_choice "tool"/"any". If the API rejects the schema for
// structured outputs (HTTP 400 naming output_config or the schema), the
// client retries once without it, asking for JSON in the prompt instead;
// local validation is authoritative either way.
package anthropic

import (
	"context"
	"encoding/json"
	"errors"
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

type jsonFormat struct {
	Type   string          `json:"type"`
	Schema json.RawMessage `json:"schema"`
}

type outputConfig struct {
	Format jsonFormat `json:"format"`
}

type messagesRequest struct {
	Model        string        `json:"model"`
	MaxTokens    int           `json:"max_tokens"`
	System       string        `json:"system,omitempty"`
	Messages     []message     `json:"messages"`
	OutputConfig *outputConfig `json:"output_config,omitempty"`
}

type messagesResponse struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	StopReason  string `json:"stop_reason"`
	StopDetails *struct {
		Category    string `json:"category"`
		Explanation string `json:"explanation"`
	} `json:"stop_details"`
	Usage struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// Generate implements core.Provider.
func (c *Client) Generate(ctx context.Context, req core.Request) (core.Response, error) {
	if err := core.ValidateRequest(req); err != nil {
		return core.Response{}, fmt.Errorf("%s: %w", Name, err)
	}
	resp, err := c.call(ctx, req, true)
	if err == nil || !structuredOutputRejected(err) {
		return resp, err
	}
	resp, err = c.call(ctx, req, false)
	if err != nil {
		return core.Response{}, fmt.Errorf("%s: retry without output_config: %w", Name, err)
	}
	return resp, nil
}

// call sends one request, with structured output or with the schema in the
// prompt.
func (c *Client) call(ctx context.Context, req core.Request, structured bool) (core.Response, error) {
	maxTokens := req.MaxTokens
	if maxTokens == 0 {
		maxTokens = DefaultMaxTokens
	}
	body := messagesRequest{
		Model:     c.model,
		MaxTokens: maxTokens,
		System:    req.System,
		Messages:  []message{{Role: "user", Content: req.User}},
	}
	if structured {
		body.OutputConfig = &outputConfig{Format: jsonFormat{Type: "json_schema", Schema: req.JSONSchema}}
	} else {
		body.Messages[0].Content = core.SchemaInstruction(req)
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
	switch mr.StopReason {
	case "max_tokens":
		return core.Response{}, fmt.Errorf("%s: %w: output truncated at the token limit", Name, core.ErrInvalidResponse)
	case "refusal":
		why := "the model declined the request"
		if d := mr.StopDetails; d != nil && (d.Category != "" || d.Explanation != "") {
			why = strings.TrimSpace(fmt.Sprintf("the model declined the request (%s) %s", d.Category, d.Explanation))
		}
		return core.Response{}, fmt.Errorf("%s: %w: %s", Name, core.ErrInvalidResponse, why)
	}
	// Thinking blocks precede the answer; the JSON is in the text blocks.
	var text strings.Builder
	for _, blk := range mr.Content {
		if blk.Type == "text" {
			text.WriteString(blk.Text)
		}
	}
	if strings.TrimSpace(text.String()) == "" {
		return core.Response{}, fmt.Errorf("%s: %w: no text in response", Name, core.ErrInvalidResponse)
	}
	out, err := core.ExtractJSON(text.String())
	if err != nil {
		return core.Response{}, fmt.Errorf("%s: %w", Name, err)
	}
	return core.Response{Text: out, InputTokens: mr.Usage.InputTokens, OutputTokens: mr.Usage.OutputTokens}, nil
}

// structuredOutputRejected reports whether err is a 400 about the
// structured-output request (an unsupported schema feature, or a model
// without structured outputs).
func structuredOutputRejected(err error) bool {
	var apiErr *core.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		return false
	}
	m := strings.ToLower(apiErr.Message)
	return strings.Contains(m, "output_config") || strings.Contains(m, "json_schema") || strings.Contains(m, "schema")
}

var _ core.Provider = (*Client)(nil)
