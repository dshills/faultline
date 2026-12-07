package openai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/dshills/faultline/internal/llm/internal/core"
	"github.com/dshills/faultline/internal/llm/internal/coretest"
)

const (
	testKey   = "sk-openai-test-key-0123456789"
	testModel = "gpt-test"
	okBody    = `{"choices":[{"message":{"role":"assistant","content":"{\"name\":\"orders\"}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":5}}`
)

func TestGenerateRequestShapeAndSuccess(t *testing.T) {
	srv := coretest.NewServer(t, coretest.Reply{Body: okBody})
	cfg, _ := coretest.Config(srv, testKey, testModel)
	resp, err := New(cfg).Generate(context.Background(), coretest.Request())
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != `{"name":"orders"}` || resp.InputTokens != 20 || resp.OutputTokens != 5 {
		t.Fatalf("resp = %+v", resp)
	}
	r := srv.Requests()[0]
	if r.Method != http.MethodPost || r.Path != "/v1/chat/completions" {
		t.Errorf("got %s %s", r.Method, r.Path)
	}
	if r.Header.Get("Authorization") != "Bearer "+testKey {
		t.Errorf("auth header = %q", r.Header.Get("Authorization"))
	}
	var body struct {
		Model    string `json:"model"`
		Messages []struct {
			Role, Content string
		} `json:"messages"`
		ResponseFormat struct {
			Type       string `json:"type"`
			JSONSchema struct {
				Name   string          `json:"name"`
				Schema json.RawMessage `json:"schema"`
				Strict *bool           `json:"strict"`
			} `json:"json_schema"`
		} `json:"response_format"`
		MaxCompletionTokens int `json:"max_completion_tokens"`
	}
	if err := json.Unmarshal(r.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body.Model != testModel || body.MaxCompletionTokens != 1000 {
		t.Errorf("body = %+v", body)
	}
	if len(body.Messages) != 2 || body.Messages[0].Role != "system" || body.Messages[1].Role != "user" || body.Messages[1].Content != "Extract the model." {
		t.Errorf("messages = %+v", body.Messages)
	}
	rf := body.ResponseFormat
	if rf.Type != "json_schema" || rf.JSONSchema.Name != "twin_ir" || string(rf.JSONSchema.Schema) != coretest.Schema ||
		rf.JSONSchema.Strict == nil || *rf.JSONSchema.Strict {
		t.Errorf("response_format = %+v", rf)
	}
}

func TestGenerateStripsFences(t *testing.T) {
	srv := coretest.NewServer(t, coretest.Reply{Body: `{"choices":[{"message":{"content":"` + "```json\\n{\\\"name\\\":\\\"x\\\"}\\n```" + `"},"finish_reason":"stop"}]}`})
	cfg, _ := coretest.Config(srv, testKey, testModel)
	resp, err := New(cfg).Generate(context.Background(), coretest.Request())
	if err != nil || resp.Text != `{"name":"x"}` {
		t.Fatalf("resp = %+v, err = %v", resp, err)
	}
}

func TestGenerateRetryOn429(t *testing.T) {
	srv := coretest.NewServer(t,
		coretest.Reply{Status: http.StatusTooManyRequests, Body: `{"error":{"message":"rate limited"}}`},
		coretest.Reply{Body: okBody},
	)
	cfg, sl := coretest.Config(srv, testKey, testModel)
	if _, err := New(cfg).Generate(context.Background(), coretest.Request()); err != nil {
		t.Fatal(err)
	}
	if d := sl.Get(); len(d) != 1 || d[0] != core.BaseDelay {
		t.Fatalf("delays = %v", d)
	}
}

func TestGenerate5xxExhaustion(t *testing.T) {
	srv := coretest.NewServer(t, coretest.Reply{Status: http.StatusBadGateway, Body: `{"error":{"message":"upstream"}}`})
	cfg, _ := coretest.Config(srv, testKey, testModel)
	_, err := New(cfg).Generate(context.Background(), coretest.Request())
	if !errors.Is(err, core.ErrRetriesExhausted) || len(srv.Requests()) != core.MaxRetries+1 {
		t.Fatalf("err = %v, requests = %d", err, len(srv.Requests()))
	}
}

func TestGenerate400SurfacesMessageWithoutKey(t *testing.T) {
	srv := coretest.NewServer(t, coretest.Reply{
		Status: http.StatusBadRequest,
		Body:   `{"error":{"message":"Invalid schema for response_format 'twin_ir' (Bearer ` + testKey + `)","type":"invalid_request_error"}}`,
	})
	cfg, _ := coretest.Config(srv, testKey, testModel)
	_, err := New(cfg).Generate(context.Background(), coretest.Request())
	var apiErr *core.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "Invalid schema") || strings.Contains(err.Error(), testKey) {
		t.Errorf("err = %v", err)
	}
	if len(srv.Requests()) != 1 {
		t.Error("400 must not be retried")
	}
}

func TestGenerateInvalidResponses(t *testing.T) {
	tests := map[string]string{
		"no choices": `{"choices":[]}`,
		"refusal":    `{"choices":[{"message":{"content":null,"refusal":"no"}}]}`,
		"truncated":  `{"choices":[{"message":{"content":"{\"a\":"},"finish_reason":"length"}]}`,
		"filtered":   `{"choices":[{"message":{"content":"{\"a\":1}"},"finish_reason":"content_filter"}]}`,
		"error":      `{"choices":[{"message":{"content":"{\"a\":1}"},"finish_reason":"error"}]}`,
		"null":       `{"choices":[{"message":{"content":null}}]}`,
		"prose":      `{"choices":[{"message":{"content":"sorry"},"finish_reason":"stop"}]}`,
		"garbage":    `<html>`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			srv := coretest.NewServer(t, coretest.Reply{Body: body})
			cfg, _ := coretest.Config(srv, testKey, testModel)
			if _, err := New(cfg).Generate(context.Background(), coretest.Request()); !errors.Is(err, core.ErrInvalidResponse) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestGenerateRefusalTextNotInError(t *testing.T) {
	srv := coretest.NewServer(t, coretest.Reply{Body: `{"choices":[{"message":{"content":null,"refusal":"I won't; your key is ` + testKey + `"}}]}`})
	cfg, _ := coretest.Config(srv, testKey, testModel)
	_, err := New(cfg).Generate(context.Background(), coretest.Request())
	if !errors.Is(err, core.ErrInvalidResponse) || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), "I won't") {
		t.Fatalf("refusal text leaked: %v", err)
	}
}
