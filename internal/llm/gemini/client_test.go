package gemini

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
	testKey   = "gemini-test-key-0123456789"
	testModel = "gemini-test"
	okBody    = `{"candidates":[{"content":{"role":"model","parts":[{"text":"{\"name\":"},{"text":"\"orders\"}"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":30,"candidatesTokenCount":4}}`
)

func TestGenerateRequestShapeAndSuccess(t *testing.T) {
	srv := coretest.NewServer(t, coretest.Reply{Body: okBody})
	cfg, _ := coretest.Config(srv, testKey, "models/"+testModel)
	resp, err := New(cfg).Generate(context.Background(), coretest.Request())
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != `{"name":"orders"}` || resp.InputTokens != 30 || resp.OutputTokens != 4 {
		t.Fatalf("resp = %+v", resp)
	}
	r := srv.Requests()[0]
	if r.Method != http.MethodPost || r.Path != "/v1beta/models/"+testModel+":generateContent" {
		t.Errorf("got %s %s", r.Method, r.Path)
	}
	if r.Header.Get("x-goog-api-key") != testKey {
		t.Errorf("api key header = %q", r.Header.Get("x-goog-api-key"))
	}
	if strings.Contains(r.Path, testKey) {
		t.Error("key must not be in the URL")
	}
	var body struct {
		SystemInstruction struct {
			Parts []struct{ Text string } `json:"parts"`
		} `json:"systemInstruction"`
		Contents []struct {
			Role  string                  `json:"role"`
			Parts []struct{ Text string } `json:"parts"`
		} `json:"contents"`
		GenerationConfig map[string]json.RawMessage `json:"generationConfig"`
	}
	if err := json.Unmarshal(r.Body, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.SystemInstruction.Parts) != 1 || body.SystemInstruction.Parts[0].Text != "You are a modeler." {
		t.Errorf("systemInstruction = %+v", body.SystemInstruction)
	}
	if len(body.Contents) != 1 || body.Contents[0].Role != "user" {
		t.Fatalf("contents = %+v", body.Contents)
	}
	user := body.Contents[0].Parts[0].Text
	if !strings.HasPrefix(user, "Extract the model.") || !strings.HasSuffix(user, coretest.Schema) {
		t.Errorf("schema not appended to prompt: %q", user)
	}
	if string(body.GenerationConfig["responseMimeType"]) != `"application/json"` || string(body.GenerationConfig["maxOutputTokens"]) != "1000" {
		t.Errorf("generationConfig = %v", body.GenerationConfig)
	}
	if _, ok := body.GenerationConfig["responseSchema"]; ok {
		t.Error("responseSchema must not be sent (see package doc)")
	}
}

func TestGenerateRetryOn429(t *testing.T) {
	srv := coretest.NewServer(t,
		coretest.Reply{Status: http.StatusTooManyRequests, Body: `{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED"}}`},
		coretest.Reply{Body: okBody},
	)
	cfg, sl := coretest.Config(srv, testKey, testModel)
	if _, err := New(cfg).Generate(context.Background(), coretest.Request()); err != nil {
		t.Fatal(err)
	}
	if len(sl.Get()) != 1 || len(srv.Requests()) != 2 {
		t.Fatalf("delays = %v, requests = %d", sl.Get(), len(srv.Requests()))
	}
}

func TestGenerate5xxExhaustion(t *testing.T) {
	srv := coretest.NewServer(t, coretest.Reply{Status: http.StatusInternalServerError, Body: `{"error":{"code":500,"message":"internal"}}`})
	cfg, _ := coretest.Config(srv, testKey, testModel)
	_, err := New(cfg).Generate(context.Background(), coretest.Request())
	if !errors.Is(err, core.ErrRetriesExhausted) || len(srv.Requests()) != core.MaxRetries+1 {
		t.Fatalf("err = %v, requests = %d", err, len(srv.Requests()))
	}
}

func TestGenerate400SurfacesMessageWithoutKey(t *testing.T) {
	srv := coretest.NewServer(t, coretest.Reply{
		Status: http.StatusBadRequest,
		Body:   `[{"error":{"code":400,"message":"API key not valid: ` + testKey + `","status":"INVALID_ARGUMENT"}}]`,
	})
	cfg, _ := coretest.Config(srv, testKey, testModel)
	_, err := New(cfg).Generate(context.Background(), coretest.Request())
	var apiErr *core.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "API key not valid") || strings.Contains(err.Error(), testKey) {
		t.Errorf("err = %v", err)
	}
}

func TestGenerateInvalidResponses(t *testing.T) {
	tests := map[string]string{
		"no candidates": `{"candidates":[]}`,
		"blocked":       `{"promptFeedback":{"blockReason":"SAFETY"}}`,
		"truncated":     `{"candidates":[{"content":{"parts":[{"text":"{"}]},"finishReason":"MAX_TOKENS"}]}`,
		"safety":        `{"candidates":[{"content":{"parts":[{"text":"{\"a\":1}"}]},"finishReason":"SAFETY"}]}`,
		"recitation":    `{"candidates":[{"content":{"parts":[{"text":"{\"a\":1}"}]},"finishReason":"RECITATION"}]}`,
		"not object":    `{"candidates":[{"content":{"parts":[{"text":"[1]"}]},"finishReason":"STOP"}]}`,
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

func TestGenerateCountsThoughtTokens(t *testing.T) {
	srv := coretest.NewServer(t, coretest.Reply{Body: `{"candidates":[{"content":{"parts":[{"text":"{\"a\":1}"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":4,"thoughtsTokenCount":100}}`})
	cfg, _ := coretest.Config(srv, testKey, testModel)
	resp, err := New(cfg).Generate(context.Background(), coretest.Request())
	if err != nil {
		t.Fatal(err)
	}
	if resp.InputTokens != 10 || resp.OutputTokens != 104 {
		t.Fatalf("resp = %+v", resp)
	}
}
