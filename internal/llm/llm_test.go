package llm_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dshills/faultline/internal/llm"
	"github.com/dshills/faultline/internal/llm/internal/coretest"
)

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func noSleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

func TestNewErrors(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		model    string
		env      map[string]string
		want     error
		contains string
	}{
		{"unknown provider", "bard", "m", nil, llm.ErrUnknownProvider, "bard"},
		{"missing model", "openai", "  ", map[string]string{"OPENAI_API_KEY": "k"}, llm.ErrMissingModel, "llm.model"},
		{"missing anthropic key", "anthropic", "m", nil, llm.ErrMissingAPIKey, "ANTHROPIC_API_KEY"},
		{"missing openai key", "openai", "m", nil, llm.ErrMissingAPIKey, "OPENAI_API_KEY"},
		{"empty gemini key", "gemini", "m", map[string]string{"GEMINI_API_KEY": " "}, llm.ErrMissingAPIKey, "GEMINI_API_KEY"},
		{"missing openrouter key", "openrouter", "m", map[string]string{"OPENAI_API_KEY": "k"}, llm.ErrMissingAPIKey, "OPENROUTER_API_KEY"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := llm.New(tt.provider, tt.model, llm.Options{Env: env(tt.env)})
			if p != nil || !errors.Is(err, tt.want) || !strings.Contains(err.Error(), tt.contains) {
				t.Fatalf("New() = %v, %v", p, err)
			}
		})
	}
}

// providerCase describes each provider's wire format for the shared tests.
type providerCase struct {
	name, keyVar, path, authHeader, authPrefix, okBody string
}

var providerCases = []providerCase{
	{"anthropic", "ANTHROPIC_API_KEY", "/v1/messages", "x-api-key", "",
		`{"content":[{"type":"tool_use","name":"twin_ir","input":{"name":"a"}}],"stop_reason":"tool_use"}`},
	{"openai", "OPENAI_API_KEY", "/v1/chat/completions", "Authorization", "Bearer ",
		`{"choices":[{"message":{"content":"{\"name\":\"a\"}"},"finish_reason":"stop"}]}`},
	{"gemini", "GEMINI_API_KEY", "/v1beta/models/m-1:generateContent", "x-goog-api-key", "",
		`{"candidates":[{"content":{"parts":[{"text":"{\"name\":\"a\"}"}]},"finishReason":"STOP"}]}`},
	{"openrouter", "OPENROUTER_API_KEY", "/api/v1/chat/completions", "Authorization", "Bearer ",
		`{"choices":[{"message":{"content":"{\"name\":\"a\"}"},"finish_reason":"stop"}]}`},
}

func TestProvidersViaNew(t *testing.T) {
	for _, pc := range providerCases {
		t.Run(pc.name, func(t *testing.T) {
			key := "key-for-" + pc.name + "-0123456789"
			srv := coretest.NewServer(t,
				coretest.Reply{Status: http.StatusTooManyRequests},
				coretest.Reply{Body: pc.okBody},
			)
			var slept int
			p, err := llm.New(pc.name, "m-1", llm.Options{
				Env:        env(map[string]string{pc.keyVar: key}),
				BaseURL:    srv.URL,
				HTTPClient: srv.Client(),
				Timeout:    5 * time.Second,
				Sleep:      func(ctx context.Context, d time.Duration) error { slept++; return noSleep(ctx, d) },
			})
			if err != nil {
				t.Fatal(err)
			}
			resp, err := p.Generate(context.Background(), coretest.Request())
			if err != nil {
				t.Fatal(err)
			}
			if resp.Text != `{"name":"a"}` {
				t.Errorf("Text = %q", resp.Text)
			}
			reqs := srv.Requests()
			if len(reqs) != 2 || slept != 1 {
				t.Fatalf("requests = %d, sleeps = %d", len(reqs), slept)
			}
			for _, r := range reqs {
				if r.Path != pc.path {
					t.Errorf("path = %s, want %s", r.Path, pc.path)
				}
				if got := r.Header.Get(pc.authHeader); got != pc.authPrefix+key {
					t.Errorf("%s = %q", pc.authHeader, got)
				}
				if !strings.Contains(string(r.Body), `"m-1"`) && pc.name != "gemini" {
					t.Errorf("model missing from body: %s", r.Body)
				}
			}
		})
	}
}

func TestProvidersNeverLeakKeyInErrors(t *testing.T) {
	for _, pc := range providerCases {
		for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusInternalServerError} {
			t.Run(pc.name+"/"+http.StatusText(status), func(t *testing.T) {
				key := "leaky-key-" + pc.name + "-0123456789"
				srv := coretest.NewServer(t, coretest.Reply{
					Status: status,
					Body:   `{"error":{"message":"bad credentials ` + key + ` for response_format"}}`,
				})
				p, err := llm.New(pc.name, "m-1", llm.Options{
					Env:        env(map[string]string{pc.keyVar: key}),
					BaseURL:    srv.URL,
					HTTPClient: srv.Client(),
					Sleep:      noSleep,
				})
				if err != nil {
					t.Fatal(err)
				}
				_, err = p.Generate(context.Background(), coretest.Request())
				if err == nil {
					t.Fatal("expected error")
				}
				if strings.Contains(err.Error(), key) {
					t.Fatalf("key leaked: %v", err)
				}
				var apiErr *llm.APIError
				if !errors.As(err, &apiErr) || apiErr.StatusCode != status {
					t.Fatalf("err = %v", err)
				}
			})
		}
	}
}

func TestContextCancelled(t *testing.T) {
	srv := coretest.NewServer(t, coretest.Reply{Status: http.StatusServiceUnavailable})
	p, err := llm.New("openai", "m", llm.Options{
		Env:        env(map[string]string{"OPENAI_API_KEY": "k-0123456789"}),
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = p.Generate(ctx, coretest.Request())
	if !errors.Is(err, context.Canceled) || !errors.Is(err, llm.ErrTransport) {
		t.Fatalf("err = %v", err)
	}
}

func TestAPIKeyEnv(t *testing.T) {
	for _, name := range llm.Providers {
		if v, ok := llm.APIKeyEnv(name); !ok || !strings.HasSuffix(v, "_API_KEY") {
			t.Errorf("APIKeyEnv(%s) = %q, %v", name, v, ok)
		}
	}
	if _, ok := llm.APIKeyEnv("x"); ok {
		t.Error("unknown provider accepted")
	}
}
