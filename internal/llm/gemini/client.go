// Package gemini is a thin net/http client for the Gemini generateContent API.
//
// Gemini's responseSchema accepts only an OpenAPI subset of JSON Schema (no
// additionalProperties, $schema, $defs/$ref, ...), and the Twin IR schema
// relies on those keywords. Rather than translate the schema lossily, this
// client sets generationConfig.responseMimeType to application/json (which
// guarantees syntactically valid JSON) and appends "Return only a JSON object
// matching this JSON Schema: <schema>" to the user prompt. Conformance to the
// schema is enforced by the caller's local validation.
package gemini

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/dshills/faultline/internal/llm/internal/core"
)

// Name is the provider identifier.
const Name = "gemini"

// DefaultBaseURL is the API root used when Config.BaseURL is empty.
const DefaultBaseURL = "https://generativelanguage.googleapis.com"

// Client calls POST {base}/v1beta/models/{model}:generateContent.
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
	return &Client{
		model:   strings.TrimPrefix(cfg.Model, "models/"),
		apiKey:  cfg.APIKey,
		baseURL: base,
		http:    core.NewHTTP(Name, cfg),
	}
}

type part struct {
	Text string `json:"text"`
}

type content struct {
	Role  string `json:"role,omitempty"`
	Parts []part `json:"parts"`
}

type generationConfig struct {
	ResponseMIMEType string `json:"responseMimeType"`
	MaxOutputTokens  int    `json:"maxOutputTokens,omitempty"`
}

type generateRequest struct {
	SystemInstruction *content         `json:"systemInstruction,omitempty"`
	Contents          []content        `json:"contents"`
	GenerationConfig  generationConfig `json:"generationConfig"`
}

type generateResponse struct {
	Candidates []struct {
		Content      content `json:"content"`
		FinishReason string  `json:"finishReason"`
	} `json:"candidates"`
	PromptFeedback struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	UsageMetadata struct {
		PromptTokenCount     int `json:"promptTokenCount"`
		CandidatesTokenCount int `json:"candidatesTokenCount"`
		ThoughtsTokenCount   int `json:"thoughtsTokenCount"`
	} `json:"usageMetadata"`
}

// Generate implements core.Provider.
func (c *Client) Generate(ctx context.Context, req core.Request) (core.Response, error) {
	if err := core.ValidateRequest(req); err != nil {
		return core.Response{}, fmt.Errorf("%s: %w", Name, err)
	}
	body := generateRequest{
		Contents: []content{{Role: "user", Parts: []part{{Text: core.SchemaInstruction(req)}}}},
		GenerationConfig: generationConfig{
			ResponseMIMEType: "application/json",
			MaxOutputTokens:  req.MaxTokens,
		},
	}
	if req.System != "" {
		body.SystemInstruction = &content{Parts: []part{{Text: req.System}}}
	}
	h := http.Header{}
	h.Set("x-goog-api-key", c.apiKey)
	endpoint := c.baseURL + "/v1beta/models/" + url.PathEscape(c.model) + ":generateContent"

	data, err := c.http.PostJSON(ctx, endpoint, h, body)
	if err != nil {
		return core.Response{}, err
	}
	var gr generateResponse
	if err := json.Unmarshal(data, &gr); err != nil {
		return core.Response{}, fmt.Errorf("%s: %w: decoding response: %w", Name, core.ErrInvalidResponse, err)
	}
	if gr.PromptFeedback.BlockReason != "" {
		return core.Response{}, fmt.Errorf("%s: %w: prompt blocked: %s", Name, core.ErrInvalidResponse, gr.PromptFeedback.BlockReason)
	}
	if len(gr.Candidates) == 0 {
		return core.Response{}, fmt.Errorf("%s: %w: no candidates", Name, core.ErrInvalidResponse)
	}
	cand := gr.Candidates[0]
	switch cand.FinishReason {
	case "STOP", "":
		// Completed normally ("" occurs on some proxies and older models).
	case "MAX_TOKENS":
		return core.Response{}, fmt.Errorf("%s: %w: output truncated at the token limit", Name, core.ErrInvalidResponse)
	default:
		return core.Response{}, fmt.Errorf("%s: %w: generation stopped (finishReason %s)", Name, core.ErrInvalidResponse, cand.FinishReason)
	}
	var sb strings.Builder
	for _, p := range cand.Content.Parts {
		sb.WriteString(p.Text)
	}
	text, err := core.ExtractJSON(sb.String())
	if err != nil {
		return core.Response{}, fmt.Errorf("%s: %w", Name, err)
	}
	return core.Response{
		Text:        text,
		InputTokens: gr.UsageMetadata.PromptTokenCount,
		// Thinking models bill thoughts as output tokens but report them
		// separately.
		OutputTokens: gr.UsageMetadata.CandidatesTokenCount + gr.UsageMetadata.ThoughtsTokenCount,
	}, nil
}

var _ core.Provider = (*Client)(nil)
