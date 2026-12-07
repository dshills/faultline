package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dshills/faultline/internal/llm/internal/core"
	"github.com/dshills/faultline/internal/llm/internal/coretest"
)

const (
	testKey   = "sk-ant-test-key-0123456789"
	testModel = "claude-test"
	okBody    = `{"content":[{"type":"text","text":"ignored"},{"type":"tool_use","id":"t1","name":"twin_ir","input":{"name":"orders"}}],"stop_reason":"tool_use","usage":{"input_tokens":12,"output_tokens":7}}`
)

func TestGenerateRequestShapeAndSuccess(t *testing.T) {
	srv := coretest.NewServer(t, coretest.Reply{Body: okBody})
	cfg, _ := coretest.Config(srv, testKey, testModel)
	resp, err := New(cfg).Generate(context.Background(), coretest.Request())
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != `{"name":"orders"}` || resp.InputTokens != 12 || resp.OutputTokens != 7 {
		t.Fatalf("resp = %+v", resp)
	}

	reqs := srv.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d", len(reqs))
	}
	r := reqs[0]
	if r.Method != http.MethodPost || r.Path != "/v1/messages" {
		t.Errorf("got %s %s", r.Method, r.Path)
	}
	if r.Header.Get("x-api-key") != testKey || r.Header.Get("anthropic-version") != APIVersion {
		t.Errorf("headers = %v", r.Header)
	}
	var body struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		System    string `json:"system"`
		Messages  []struct {
			Role, Content string
		} `json:"messages"`
		Tools []struct {
			Name        string          `json:"name"`
			InputSchema json.RawMessage `json:"input_schema"`
		} `json:"tools"`
		ToolChoice struct {
			Type, Name string
		} `json:"tool_choice"`
	}
	if err := json.Unmarshal(r.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body.Model != testModel || body.MaxTokens != 1000 || body.System != "You are a modeler." {
		t.Errorf("body = %+v", body)
	}
	if len(body.Messages) != 1 || body.Messages[0].Role != "user" || body.Messages[0].Content != "Extract the model." {
		t.Errorf("messages = %+v", body.Messages)
	}
	if len(body.Tools) != 1 || body.Tools[0].Name != "twin_ir" || string(body.Tools[0].InputSchema) != coretest.Schema {
		t.Errorf("tools = %+v", body.Tools)
	}
	if body.ToolChoice.Type != "tool" || body.ToolChoice.Name != "twin_ir" {
		t.Errorf("tool_choice = %+v", body.ToolChoice)
	}
}

func TestGenerateDefaultMaxTokens(t *testing.T) {
	srv := coretest.NewServer(t, coretest.Reply{Body: okBody})
	cfg, _ := coretest.Config(srv, testKey, testModel)
	req := coretest.Request()
	req.MaxTokens = 0
	if _, err := New(cfg).Generate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(srv.Requests()[0].Body), `"max_tokens":8192`) {
		t.Errorf("body = %s", srv.Requests()[0].Body)
	}
}

func TestGenerateRetryOn429(t *testing.T) {
	srv := coretest.NewServer(t,
		coretest.Reply{Status: http.StatusTooManyRequests, Body: `{"error":{"type":"rate_limit_error","message":"slow down"}}`, Header: map[string]string{"Retry-After": "2"}},
		coretest.Reply{Body: okBody},
	)
	cfg, sl := coretest.Config(srv, testKey, testModel)
	if _, err := New(cfg).Generate(context.Background(), coretest.Request()); err != nil {
		t.Fatal(err)
	}
	if d := sl.Get(); len(d) != 1 || d[0] != 2*time.Second {
		t.Fatalf("delays = %v", d)
	}
	if n := len(srv.Requests()); n != 2 {
		t.Fatalf("requests = %d", n)
	}
}

func TestGenerate5xxExhaustion(t *testing.T) {
	srv := coretest.NewServer(t, coretest.Reply{Status: 529, Body: `{"error":{"type":"overloaded_error","message":"Overloaded"}}`})
	cfg, sl := coretest.Config(srv, testKey, testModel)
	_, err := New(cfg).Generate(context.Background(), coretest.Request())
	if !errors.Is(err, core.ErrRetriesExhausted) {
		t.Fatalf("err = %v", err)
	}
	if n := len(srv.Requests()); n != core.MaxRetries+1 {
		t.Fatalf("requests = %d", n)
	}
	if len(sl.Get()) != core.MaxRetries {
		t.Fatalf("delays = %v", sl.Get())
	}
	if !strings.Contains(err.Error(), "Overloaded") {
		t.Errorf("message not surfaced: %v", err)
	}
}

func TestGenerate400SurfacesMessageWithoutKey(t *testing.T) {
	srv := coretest.NewServer(t, coretest.Reply{
		Status: http.StatusBadRequest,
		Body:   `{"type":"error","error":{"type":"invalid_request_error","message":"tools.0.input_schema: invalid (key ` + testKey + `)"}}`,
	})
	cfg, _ := coretest.Config(srv, testKey, testModel)
	_, err := New(cfg).Generate(context.Background(), coretest.Request())
	var apiErr *core.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "input_schema: invalid") {
		t.Errorf("message not surfaced: %v", err)
	}
	if strings.Contains(err.Error(), testKey) {
		t.Errorf("key leaked: %v", err)
	}
	if len(srv.Requests()) != 1 {
		t.Errorf("400 must not be retried")
	}
}

func TestGenerateInvalidResponses(t *testing.T) {
	tests := map[string]string{
		"no tool block": `{"content":[{"type":"text","text":"{}"}],"stop_reason":"end_turn"}`,
		"truncated":     `{"content":[],"stop_reason":"max_tokens"}`,
		"not json":      `oops`,
		"wrong tool":    `{"content":[{"type":"tool_use","name":"other","input":{}}]}`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			srv := coretest.NewServer(t, coretest.Reply{Body: body})
			cfg, _ := coretest.Config(srv, testKey, testModel)
			_, err := New(cfg).Generate(context.Background(), coretest.Request())
			if !errors.Is(err, core.ErrInvalidResponse) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestGenerateInvalidRequest(t *testing.T) {
	srv := coretest.NewServer(t)
	cfg, _ := coretest.Config(srv, testKey, testModel)
	req := coretest.Request()
	req.JSONSchema = nil
	if _, err := New(cfg).Generate(context.Background(), req); !errors.Is(err, core.ErrInvalidRequest) {
		t.Fatalf("err = %v", err)
	}
	if len(srv.Requests()) != 0 {
		t.Fatal("no request expected")
	}
}
