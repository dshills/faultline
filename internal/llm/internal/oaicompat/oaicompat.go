// Package oaicompat implements the OpenAI Chat Completions call shape shared
// by the OpenAI and OpenRouter clients.
package oaicompat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/dshills/faultline/internal/llm/internal/core"
)

// Message is a chat message.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// JSONSchemaFormat is the json_schema member of response_format.
type JSONSchemaFormat struct {
	Name   string          `json:"name"`
	Schema json.RawMessage `json:"schema"`
	Strict bool            `json:"strict"`
}

// ResponseFormat requests structured output.
type ResponseFormat struct {
	Type       string            `json:"type"`
	JSONSchema *JSONSchemaFormat `json:"json_schema,omitempty"`
}

// ChatRequest is the request body.
type ChatRequest struct {
	Model               string          `json:"model"`
	Messages            []Message       `json:"messages"`
	ResponseFormat      *ResponseFormat `json:"response_format,omitempty"`
	MaxCompletionTokens int             `json:"max_completion_tokens,omitempty"`
	MaxTokens           int             `json:"max_tokens,omitempty"`
}

// ChatResponse is the subset of the response body that is used.
type ChatResponse struct {
	Choices []struct {
		Message struct {
			Content *string `json:"content"`
			Refusal *string `json:"refusal"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

// Options select the variant of the call.
type Options struct {
	// StructuredOutput sends response_format json_schema. When false the
	// schema is appended to the user prompt instead.
	StructuredOutput bool
	// LegacyMaxTokens sends max_tokens instead of max_completion_tokens.
	LegacyMaxTokens bool
}

// BuildRequest assembles the request body for req.
func BuildRequest(model string, req core.Request, opts Options) ChatRequest {
	user := req.User
	var rf *ResponseFormat
	if opts.StructuredOutput {
		rf = &ResponseFormat{
			Type: "json_schema",
			JSONSchema: &JSONSchemaFormat{
				Name:   core.SchemaName(req),
				Schema: req.JSONSchema,
				Strict: false,
			},
		}
	} else {
		user = core.SchemaInstruction(req)
	}
	msgs := make([]Message, 0, 2)
	if req.System != "" {
		msgs = append(msgs, Message{Role: "system", Content: req.System})
	}
	msgs = append(msgs, Message{Role: "user", Content: user})
	cr := ChatRequest{Model: model, Messages: msgs, ResponseFormat: rf}
	if opts.LegacyMaxTokens {
		cr.MaxTokens = req.MaxTokens
	} else {
		cr.MaxCompletionTokens = req.MaxTokens
	}
	return cr
}

// Call posts a chat completion to url and returns the extracted JSON object.
func Call(ctx context.Context, h *core.HTTP, provider, url string, headers http.Header, body ChatRequest) (core.Response, error) {
	data, err := h.PostJSON(ctx, url, headers, body)
	if err != nil {
		return core.Response{}, err
	}
	return ParseResponse(provider, data)
}

// ParseResponse decodes a chat completion body.
func ParseResponse(provider string, data []byte) (core.Response, error) {
	var cr ChatResponse
	if err := json.Unmarshal(data, &cr); err != nil {
		return core.Response{}, fmt.Errorf("%s: %w: decoding response: %w", provider, core.ErrInvalidResponse, err)
	}
	if len(cr.Choices) == 0 {
		return core.Response{}, fmt.Errorf("%s: %w: no choices", provider, core.ErrInvalidResponse)
	}
	ch := cr.Choices[0]
	if ch.Message.Refusal != nil && *ch.Message.Refusal != "" {
		// The refusal text is provider-controlled; it is deliberately not
		// included so that nothing unredacted reaches the error.
		return core.Response{}, fmt.Errorf("%s: %w: model refused", provider, core.ErrInvalidResponse)
	}
	switch ch.FinishReason {
	case "length":
		return core.Response{}, fmt.Errorf("%s: %w: output truncated at the token limit", provider, core.ErrInvalidResponse)
	case "content_filter", "error":
		return core.Response{}, fmt.Errorf("%s: %w: generation stopped (finish_reason %s)", provider, core.ErrInvalidResponse, ch.FinishReason)
	}
	if ch.Message.Content == nil {
		return core.Response{}, fmt.Errorf("%s: %w: empty message content", provider, core.ErrInvalidResponse)
	}
	text, err := core.ExtractJSON(*ch.Message.Content)
	if err != nil {
		return core.Response{}, fmt.Errorf("%s: %w", provider, err)
	}
	return core.Response{
		Text:         text,
		InputTokens:  cr.Usage.PromptTokens,
		OutputTokens: cr.Usage.CompletionTokens,
	}, nil
}
