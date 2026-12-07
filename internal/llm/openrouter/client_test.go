package openrouter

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
	testKey   = "sk-or-test-key-0123456789"
	testModel = "vendor/model-test"
	okBody    = `{"choices":[{"message":{"content":"{\"name\":\"orders\"}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":3}}`
)

type chatBody struct {
	Model    string `json:"model"`
	Messages []struct {
		Role, Content string
	} `json:"messages"`
	ResponseFormat *struct {
		Type       string `json:"type"`
		JSONSchema struct {
			Name   string          `json:"name"`
			Schema json.RawMessage `json:"schema"`
		} `json:"json_schema"`
	} `json:"response_format"`
	MaxTokens int `json:"max_tokens"`
}

func decode(t *testing.T, b []byte) chatBody {
	t.Helper()
	var cb chatBody
	if err := json.Unmarshal(b, &cb); err != nil {
		t.Fatal(err)
	}
	return cb
}

func TestGenerateRequestShapeAndSuccess(t *testing.T) {
	srv := coretest.NewServer(t, coretest.Reply{Body: okBody})
	cfg, _ := coretest.Config(srv, testKey, testModel)
	resp, err := New(cfg).Generate(context.Background(), coretest.Request())
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != `{"name":"orders"}` || resp.InputTokens != 9 || resp.OutputTokens != 3 {
		t.Fatalf("resp = %+v", resp)
	}
	r := srv.Requests()[0]
	if r.Method != http.MethodPost || r.Path != "/api/v1/chat/completions" {
		t.Errorf("got %s %s", r.Method, r.Path)
	}
	if r.Header.Get("Authorization") != "Bearer "+testKey {
		t.Errorf("auth header = %q", r.Header.Get("Authorization"))
	}
	b := decode(t, r.Body)
	if b.Model != testModel || b.MaxTokens != 1000 {
		t.Errorf("body = %+v", b)
	}
	if b.ResponseFormat == nil || b.ResponseFormat.Type != "json_schema" ||
		b.ResponseFormat.JSONSchema.Name != "twin_ir" || string(b.ResponseFormat.JSONSchema.Schema) != coretest.Schema {
		t.Errorf("response_format = %+v", b.ResponseFormat)
	}
	if last := b.Messages[len(b.Messages)-1]; last.Content != "Extract the model." {
		t.Errorf("user prompt altered: %q", last.Content)
	}
}

func TestGenerateFallbackWhenResponseFormatUnsupported(t *testing.T) {
	srv := coretest.NewServer(t,
		coretest.Reply{Status: http.StatusBadRequest, Body: `{"error":{"code":400,"message":"Provider does not support response_format json_schema"}}`},
		coretest.Reply{Body: okBody},
	)
	cfg, sl := coretest.Config(srv, testKey, testModel)
	resp, err := New(cfg).Generate(context.Background(), coretest.Request())
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != `{"name":"orders"}` {
		t.Fatalf("resp = %+v", resp)
	}
	reqs := srv.Requests()
	if len(reqs) != 2 || len(sl.Get()) != 0 {
		t.Fatalf("requests = %d, delays = %v", len(reqs), sl.Get())
	}
	first, second := decode(t, reqs[0].Body), decode(t, reqs[1].Body)
	if first.ResponseFormat == nil {
		t.Error("first attempt must send response_format")
	}
	if second.ResponseFormat != nil {
		t.Error("fallback must omit response_format")
	}
	if user := second.Messages[len(second.Messages)-1].Content; !strings.HasPrefix(user, "Extract the model.") || !strings.HasSuffix(user, coretest.Schema) {
		t.Errorf("fallback prompt lacks schema: %q", user)
	}
}

func TestGenerateFallbackOnlyOnce(t *testing.T) {
	srv := coretest.NewServer(t, coretest.Reply{Status: http.StatusBadRequest, Body: `{"error":{"message":"response_format is not supported"}}`})
	cfg, _ := coretest.Config(srv, testKey, testModel)
	_, err := New(cfg).Generate(context.Background(), coretest.Request())
	var apiErr *core.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("err = %v", err)
	}
	if n := len(srv.Requests()); n != 2 {
		t.Fatalf("requests = %d, want 2", n)
	}
}

func TestGenerateOther400NoFallback(t *testing.T) {
	srv := coretest.NewServer(t, coretest.Reply{Status: http.StatusBadRequest, Body: `{"error":{"message":"model not found; key ` + testKey + `"}}`})
	cfg, _ := coretest.Config(srv, testKey, testModel)
	_, err := New(cfg).Generate(context.Background(), coretest.Request())
	if err == nil || !strings.Contains(err.Error(), "model not found") || strings.Contains(err.Error(), testKey) {
		t.Fatalf("err = %v", err)
	}
	if n := len(srv.Requests()); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
}

func TestGenerateRetryOn429(t *testing.T) {
	srv := coretest.NewServer(t,
		coretest.Reply{Status: http.StatusTooManyRequests, Header: map[string]string{"Retry-After": "1"}},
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
	srv := coretest.NewServer(t, coretest.Reply{Status: http.StatusServiceUnavailable})
	cfg, _ := coretest.Config(srv, testKey, testModel)
	_, err := New(cfg).Generate(context.Background(), coretest.Request())
	if !errors.Is(err, core.ErrRetriesExhausted) || len(srv.Requests()) != core.MaxRetries+1 {
		t.Fatalf("err = %v, requests = %d", err, len(srv.Requests()))
	}
}
