// Package coretest provides an httptest-based scripted provider server for
// the llm client tests.
package coretest

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/dshills/faultline/internal/llm/internal/core"
)

// Reply is one scripted HTTP response.
type Reply struct {
	Status int
	Body   string
	Header map[string]string
}

// Recorded is one request received by the Server.
type Recorded struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

// Server replays Replies in order (the last one repeats once exhausted) and
// records every request.
type Server struct {
	*httptest.Server
	mu      sync.Mutex
	replies []Reply
	reqs    []Recorded
}

// NewServer starts a Server closed at test cleanup.
func NewServer(t testing.TB, replies ...Reply) *Server {
	t.Helper()
	s := &Server{replies: replies}
	s.Server = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.Close)
	return s
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	idx := len(s.reqs)
	s.reqs = append(s.reqs, Recorded{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: body})
	var rep Reply
	switch {
	case len(s.replies) == 0:
		rep = Reply{Status: http.StatusInternalServerError}
	case idx < len(s.replies):
		rep = s.replies[idx]
	default:
		rep = s.replies[len(s.replies)-1]
	}
	s.mu.Unlock()
	for k, v := range rep.Header {
		w.Header().Set(k, v)
	}
	w.Header().Set("Content-Type", "application/json")
	if rep.Status == 0 {
		rep.Status = http.StatusOK
	}
	w.WriteHeader(rep.Status)
	_, _ = io.WriteString(w, rep.Body)
}

// Requests returns the requests received so far.
func (s *Server) Requests() []Recorded {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Recorded(nil), s.reqs...)
}

// Sleeps records the delays requested by a client without waiting.
type Sleeps struct {
	mu     sync.Mutex
	Delays []time.Duration
}

// Sleep is a core.SleepFunc that records d and returns immediately.
func (s *Sleeps) Sleep(ctx context.Context, d time.Duration) error {
	s.mu.Lock()
	s.Delays = append(s.Delays, d)
	s.mu.Unlock()
	return ctx.Err()
}

// Get returns a copy of the recorded delays.
func (s *Sleeps) Get() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Duration(nil), s.Delays...)
}

// Config returns a core.Config pointing at s with a recording sleeper.
func Config(s *Server, apiKey, model string) (core.Config, *Sleeps) {
	sl := &Sleeps{}
	return core.Config{
		APIKey:     apiKey,
		Model:      model,
		BaseURL:    s.URL,
		HTTPClient: s.Client(),
		Timeout:    5 * time.Second,
		Sleep:      sl.Sleep,
	}, sl
}

// Schema is a small JSON Schema used in tests.
const Schema = `{"type":"object","properties":{"name":{"type":"string"}},"required":["name"],"additionalProperties":false}`

// Request returns a test request using Schema.
func Request() core.Request {
	return core.Request{
		System:     "You are a modeler.",
		User:       "Extract the model.",
		JSONSchema: []byte(Schema),
		SchemaName: "twin_ir",
		MaxTokens:  1000,
	}
}
