package core

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestExtractJSON(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"bare", `{"a":1}`, `{"a":1}`, false},
		{"whitespace", "\n  {\"a\":1}\n", `{"a":1}`, false},
		{"json fence", "```json\n{\"a\":1}\n```", `{"a":1}`, false},
		{"plain fence", "```\n{\"a\":1}\n```", `{"a":1}`, false},
		{"fence with prose", "Here you go:\n```json\n{\"a\":{\"b\":[1,2]}}\n```\nDone.", `{"a":{"b":[1,2]}}`, false},
		{"unterminated fence", "```json\n{\"a\":1}", `{"a":1}`, false},
		{"prose around", `Result: {"a":"}"} thanks`, `{"a":"}"}`, false},
		{"empty", "  ", "", true},
		{"array", `[1,2]`, "", true},
		{"invalid", `{"a":}`, "", true},
		{"two objects first wins", `{"a":1} {"b":2}`, `{"a":1}`, false},
		{"unrelated fence first", "Example:\n```text\nnot JSON\n```\nFinal answer: {\"name\":\"a\"}", `{"name":"a"}`, false},
		{"second fence holds object", "```text\nhi\n```\nand\n```json\n{\"b\":2}\n```", `{"b":2}`, false},
		{"braces in prose", `Here is {the result}: {"name":"a"}`, `{"name":"a"}`, false},
		{"fenced object with backticks", "```json\n{\"c\":\"```\"}\n```", "{\"c\":\"```\"}", false},
		{"no object", `just {prose} here`, "", true},
		{"array containing object", `[{"a":1}]`, "", true},
		{"fenced array", "```json\n[{\"a\":1}]\n```", "", true},
		{"string", `"{\"a\":1}"`, "", true},
		{"backticks inside bare object", "{\n  \"code\": \"```go\\nx\\n```\"\n}", "{\n  \"code\": \"```go\\nx\\n```\"\n}", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ExtractJSON(tt.in)
			if tt.wantErr {
				if !errors.Is(err, ErrInvalidResponse) {
					t.Fatalf("ExtractJSON() err = %v, want ErrInvalidResponse", err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("ExtractJSON() = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestValidateRequest(t *testing.T) {
	ok := Request{User: "u", JSONSchema: []byte(`{"type":"object"}`)}
	tests := []struct {
		name string
		mod  func(*Request)
		ok   bool
	}{
		{"valid", func(*Request) {}, true},
		{"empty user", func(r *Request) { r.User = "" }, false},
		{"no schema", func(r *Request) { r.JSONSchema = nil }, false},
		{"schema not object", func(r *Request) { r.JSONSchema = []byte(`[1]`) }, false},
		{"null schema", func(r *Request) { r.JSONSchema = []byte(`null`) }, false},
		{"negative tokens", func(r *Request) { r.MaxTokens = -1 }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := ok
			tt.mod(&r)
			err := ValidateRequest(r)
			if tt.ok != (err == nil) {
				t.Fatalf("ValidateRequest() = %v", err)
			}
			if err != nil && !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("want ErrInvalidRequest, got %v", err)
			}
		})
	}
}

func TestSchemaName(t *testing.T) {
	tests := map[string]string{
		"":                              "output",
		"twin_ir":                       "twin_ir",
		"twin ir.v1":                    "twin_ir_v1",
		strings.Repeat("a", 100):        strings.Repeat("a", 64),
		"Twin-IR_2":                     "Twin-IR_2",
		"été":                           "__t__", // each é is two bytes
		"x/y":                           "x_y",
		"model\x00name":                 "model_name",
		strings.Repeat("ab", 40):        strings.Repeat("ab", 32),
		"ok-" + strings.Repeat("z", 61): "ok-" + strings.Repeat("z", 61),
	}
	for in, want := range tests {
		if got := SchemaName(Request{SchemaName: in}); got != want {
			t.Errorf("SchemaName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBackoff(t *testing.T) {
	if got := backoff(0, 0); got != time.Second {
		t.Errorf("backoff(0) = %v", got)
	}
	if got := backoff(2, 0); got != 4*time.Second {
		t.Errorf("backoff(2) = %v", got)
	}
	if got := backoff(10, 0); got != MaxDelay {
		t.Errorf("backoff(10) = %v", got)
	}
	if got := backoff(0, 7*time.Second); got != 7*time.Second {
		t.Errorf("backoff with Retry-After = %v", got)
	}
}

func TestParseRetryAfter(t *testing.T) {
	tests := map[string]time.Duration{
		"":                              0,
		"3":                             3 * time.Second,
		" 2 ":                           2 * time.Second,
		"-1":                            0,
		"abc":                           0,
		"Wed, 21 Oct 2015 07:28:00 GMT": 0,
		"9999":                          MaxRetryAfter,
	}
	for in, want := range tests {
		if got := parseRetryAfter(in); got != want {
			t.Errorf("parseRetryAfter(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestErrorMessage(t *testing.T) {
	tests := []struct {
		body, want string
	}{
		{`{"error":{"type":"invalid_request_error","message":"bad schema"}}`, "invalid_request_error: bad schema"},
		{`{"error":{"message":"m","code":400}}`, "m"},
		{`[{"error":{"code":400,"message":"gem"}}]`, "gem"},
		{`{"error":"plain"}`, "plain"},
		{`{"message":"top"}`, "top"},
		{`not json`, "not json"},
		{``, "400 Bad Request"},
	}
	for _, tt := range tests {
		if got := errorMessage([]byte(tt.body), "400 Bad Request"); got != tt.want {
			t.Errorf("errorMessage(%q) = %q, want %q", tt.body, got, tt.want)
		}
	}
	long := strings.Repeat("x", 2000)
	if got := truncate(errorMessage([]byte(long), "")); len(got) != maxMessageBytes+3 {
		t.Errorf("not truncated: %d", len(got))
	}
}

type recSleep struct{ delays []time.Duration }

func (r *recSleep) sleep(ctx context.Context, d time.Duration) error {
	r.delays = append(r.delays, d)
	return ctx.Err()
}

func TestPostJSONRetryAfterHonored(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	rs := &recSleep{}
	h := NewHTTP("p", Config{HTTPClient: srv.Client(), Sleep: rs.sleep})
	if _, err := h.PostJSON(context.Background(), srv.URL, nil, map[string]int{}); err != nil {
		t.Fatal(err)
	}
	if len(rs.delays) != 1 || rs.delays[0] != 5*time.Second {
		t.Fatalf("delays = %v", rs.delays)
	}
}

func TestPostJSONExponentialBackoff(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	rs := &recSleep{}
	h := NewHTTP("p", Config{HTTPClient: srv.Client(), Sleep: rs.sleep})
	_, err := h.PostJSON(context.Background(), srv.URL, nil, struct{}{})
	if !errors.Is(err, ErrRetriesExhausted) {
		t.Fatalf("err = %v", err)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("want wrapped APIError 503, got %v", err)
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
	if len(rs.delays) != len(want) {
		t.Fatalf("delays = %v", rs.delays)
	}
	for i := range want {
		if rs.delays[i] != want[i] {
			t.Fatalf("delays = %v, want %v", rs.delays, want)
		}
	}
}

func TestPostJSONContextCancelledDuringSleep(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	h := NewHTTP("p", Config{HTTPClient: srv.Client(), Sleep: func(ctx context.Context, d time.Duration) error {
		cancel()
		return Sleep(ctx, d)
	}})
	_, err := h.PostJSON(ctx, srv.URL, nil, struct{}{})
	if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrTransport) {
		t.Fatalf("err = %v", err)
	}
}

func TestPostJSONTransportErrorRedacted(t *testing.T) {
	const key = "sk-secret-transport-key"
	rs := &recSleep{}
	h := NewHTTP("p", Config{APIKey: key, Sleep: rs.sleep})
	// Unroutable URL containing the key: the error must not echo it.
	_, err := h.PostJSON(context.Background(), "http://127.0.0.1:1/"+key, nil, struct{}{})
	if !errors.Is(err, ErrTransport) || !errors.Is(err, ErrRetriesExhausted) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), key) {
		t.Fatalf("key leaked: %v", err)
	}
	if len(rs.delays) != MaxRetries {
		t.Fatalf("delays = %v", rs.delays)
	}
}

func TestPostJSONPerAttemptTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	rs := &recSleep{}
	h := NewHTTP("p", Config{HTTPClient: srv.Client(), Sleep: rs.sleep, Timeout: 20 * time.Millisecond})
	_, err := h.PostJSON(context.Background(), srv.URL, nil, struct{}{})
	if !errors.Is(err, ErrRetriesExhausted) || !errors.Is(err, ErrTransport) {
		t.Fatalf("err = %v", err)
	}
}

func TestSleep(t *testing.T) {
	if err := Sleep(context.Background(), time.Millisecond); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestSchemaInstruction(t *testing.T) {
	got := SchemaInstruction(Request{User: "u", JSONSchema: []byte(`{"type":"object"}`)})
	if !strings.HasPrefix(got, "u\n\n") || !strings.HasSuffix(got, `{"type":"object"}`) {
		t.Fatalf("SchemaInstruction() = %q", got)
	}
}

func TestErrorMessageDeepNestingBounded(t *testing.T) {
	deep := strings.Repeat("[", 5000) + strings.Repeat("]", 5000)
	start := time.Now()
	got := errorMessage([]byte(deep), "400 Bad Request")
	if got != deep {
		t.Errorf("expected raw fallback")
	}
	if time.Since(start) > time.Second {
		t.Errorf("errorMessage took %v", time.Since(start))
	}
	if got := errorMessage([]byte(`[[{"error":{"message":"inner"}}]]`), "s"); got == "inner" {
		t.Errorf("nested arrays must not be followed: %q", got)
	}
}

func serve(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestPostJSONRedactsBeforeTruncating(t *testing.T) {
	const key = "sk-boundary-key-0123456789"
	// Place the key so it straddles the truncation boundary.
	msg := strings.Repeat("x", maxMessageBytes-5) + key
	srv := serve(t, http.StatusBadRequest, `{"error":{"message":"`+msg+`"}}`)
	h := NewHTTP("p", Config{APIKey: key, HTTPClient: srv.Client()})
	_, err := h.PostJSON(context.Background(), srv.URL, nil, struct{}{})
	if err == nil || strings.Contains(err.Error(), key[:5]) {
		t.Fatalf("key prefix leaked: %v", err)
	}
}

type badMarshal struct{ secret string }

func (b badMarshal) MarshalJSON() ([]byte, error) {
	return nil, errors.New("cannot encode " + b.secret)
}

func TestPostJSONMarshalErrorRedacted(t *testing.T) {
	const key = "sk-marshal-key-0123456789"
	h := NewHTTP("p", Config{APIKey: key})
	_, err := h.PostJSON(context.Background(), "http://unused.invalid", nil, badMarshal{secret: key})
	if !errors.Is(err, ErrInvalidRequest) || strings.Contains(err.Error(), key) {
		t.Fatalf("err = %v", err)
	}
	for e := errors.Unwrap(err); e != nil; e = errors.Unwrap(e) {
		if strings.Contains(e.Error(), key) {
			t.Fatalf("unredacted error reachable via Unwrap: %v", e)
		}
	}
}

func TestPostJSONSleepErrorRedacted(t *testing.T) {
	const key = "sk-sleep-key-0123456789"
	srv := serve(t, http.StatusServiceUnavailable, "")
	h := NewHTTP("p", Config{APIKey: key, HTTPClient: srv.Client(), Sleep: func(context.Context, time.Duration) error {
		return errors.New("sleeper failed with " + key)
	}})
	_, err := h.PostJSON(context.Background(), srv.URL, nil, struct{}{})
	if !errors.Is(err, ErrTransport) || strings.Contains(err.Error(), key) {
		t.Fatalf("err = %v", err)
	}
}

func TestPostJSONPermanentErrorsNotRetried(t *testing.T) {
	t.Run("invalid url", func(t *testing.T) {
		rs := &recSleep{}
		h := NewHTTP("p", Config{Sleep: rs.sleep})
		_, err := h.PostJSON(context.Background(), "://bad url", nil, struct{}{})
		if !errors.Is(err, ErrInvalidRequest) || len(rs.delays) != 0 {
			t.Fatalf("err = %v, delays = %v", err, rs.delays)
		}
	})
	t.Run("oversized 4xx keeps status", func(t *testing.T) {
		var n atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(strings.Repeat("e", maxErrorBodyBytes*4)))
		}))
		defer srv.Close()
		rs := &recSleep{}
		h := NewHTTP("p", Config{HTTPClient: srv.Client(), Sleep: rs.sleep})
		_, err := h.PostJSON(context.Background(), srv.URL, nil, struct{}{})
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest || n.Load() != 1 {
			t.Fatalf("err = %v, requests = %d", err, n.Load())
		}
		if len(apiErr.Message) > maxMessageBytes+3 {
			t.Fatalf("message not truncated: %d", len(apiErr.Message))
		}
	})
	t.Run("oversized 2xx", func(t *testing.T) {
		var n atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n.Add(1)
			_, _ = w.Write([]byte(strings.Repeat(" ", maxBodyBytes+10)))
		}))
		defer srv.Close()
		rs := &recSleep{}
		h := NewHTTP("p", Config{HTTPClient: srv.Client(), Sleep: rs.sleep})
		_, err := h.PostJSON(context.Background(), srv.URL, nil, struct{}{})
		if !errors.Is(err, ErrInvalidResponse) || n.Load() != 1 {
			t.Fatalf("err = %v, requests = %d", err, n.Load())
		}
	})
}

func TestRedirectsNeverFollowed(t *testing.T) {
	const key = "sk-redirect-key-0123456789"
	var leaked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "" || r.Header.Get("x-goog-api-key") != "" || r.Header.Get("Authorization") != "" {
			leaked.Add(1)
		}
		leaked.Add(100) // any request at all is a failure
		_, _ = w.Write([]byte(`{}`))
	}))
	defer other.Close()
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+"/steal", status)
		}))
		caller := &http.Client{} // caller-supplied client with default redirect policy
		rs := &recSleep{}
		h := NewHTTP("p", Config{APIKey: key, HTTPClient: caller, Sleep: rs.sleep})
		hdr := http.Header{}
		hdr.Set("x-api-key", key)
		hdr.Set("x-goog-api-key", key)
		_, err := h.PostJSON(context.Background(), srv.URL, hdr, struct{}{})
		srv.Close()
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != status || len(rs.delays) != 0 {
			t.Fatalf("status %d: err = %v, delays = %v", status, err, rs.delays)
		}
		if caller.CheckRedirect != nil {
			t.Fatal("caller's client was mutated")
		}
	}
	if leaked.Load() != 0 {
		t.Fatalf("redirect target was contacted (%d)", leaked.Load())
	}
}

func TestDefaultTimeout(t *testing.T) {
	if h := NewHTTP("p", Config{}); h.timeout != DefaultTimeout {
		t.Fatalf("timeout = %v", h.timeout)
	}
	if h := NewHTTP("p", Config{Timeout: time.Second}); h.timeout != time.Second {
		t.Fatalf("timeout = %v", h.timeout)
	}
}

func TestInvalidEndpointsNotRetried(t *testing.T) {
	for _, ep := range []string{"example.com/v1", "ftp://host/x", "http:///nohost", "://bad url"} {
		rs := &recSleep{}
		h := NewHTTP("p", Config{Sleep: rs.sleep})
		_, err := h.PostJSON(context.Background(), ep, nil, struct{}{})
		if !errors.Is(err, ErrInvalidRequest) || len(rs.delays) != 0 {
			t.Errorf("%q: err = %v, delays = %v", ep, err, rs.delays)
		}
	}
}
