// Package fake provides an llm.Provider that replays recorded responses
// instead of calling a network API. It is intended for tests and the e2e
// build only.
package fake

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/dshills/faultline/internal/llm"
)

// Provider replays responses in order, one per Generate call, and records
// every request it receives. It is safe for concurrent use.
type Provider struct {
	mu        sync.Mutex
	responses []source
	next      int
	requests  []llm.Request
}

type source struct {
	path string // file to read, or "" for text
	text string
}

// New returns a Provider replaying the files in dir named NNN.json (any
// number of decimal digits, e.g. 001.json, 002.json), in numeric order. Each
// file holds the raw JSON object to return as Response.Text. Files are read
// lazily, at the call that consumes them.
func New(dir string) (*Provider, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("fake llm: reading %s: %w", dir, err)
	}
	type numbered struct {
		n    int
		path string
	}
	var files []numbered
	for _, e := range entries {
		name := e.Name()
		stem, ok := strings.CutSuffix(name, ".json")
		if !ok || stem == "" || strings.Trim(stem, "0123456789") != "" {
			continue
		}
		// Only regular files (following symlinks): a FIFO or device could
		// block a read forever.
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("fake llm: %w", err)
		}
		if info.IsDir() {
			continue
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("fake llm: %s is not a regular file", filepath.Join(dir, name))
		}
		n, err := strconv.Atoi(stem)
		if err != nil {
			continue
		}
		files = append(files, numbered{n: n, path: filepath.Join(dir, name)})
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("fake llm: no NNN.json response files in %s", dir)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].n < files[j].n })
	p := &Provider{}
	for _, f := range files {
		p.responses = append(p.responses, source{path: f.path})
	}
	return p, nil
}

// NewFromTexts returns a Provider replaying texts in order.
func NewFromTexts(texts ...string) *Provider {
	p := &Provider{}
	for _, t := range texts {
		p.responses = append(p.responses, source{text: t})
	}
	return p
}

// Generate records req and returns the next recorded response. When all
// responses are consumed it returns an error wrapping llm.ErrExhausted.
func (p *Provider) Generate(ctx context.Context, req llm.Request) (llm.Response, error) {
	if err := ctx.Err(); err != nil {
		return llm.Response{}, fmt.Errorf("fake llm: %w: %w", llm.ErrTransport, err)
	}
	src, err := p.claim(ctx, req)
	if err != nil {
		return llm.Response{}, err
	}
	text := src.text
	if src.path != "" {
		// Read outside the lock so a slow read never blocks other calls.
		data, err := os.ReadFile(src.path)
		if err != nil {
			return llm.Response{}, fmt.Errorf("fake llm: reading %s: %w", src.path, err)
		}
		text = string(data)
	}
	return llm.Response{Text: strings.TrimSpace(text)}, nil
}

// claim records req and reserves the next response under the lock.
func (p *Provider) claim(ctx context.Context, req llm.Request) (source, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Re-check: the context may have been cancelled while waiting for the lock.
	if err := ctx.Err(); err != nil {
		return source{}, fmt.Errorf("fake llm: %w: %w", llm.ErrTransport, err)
	}
	p.requests = append(p.requests, cloneRequest(req))
	if p.next >= len(p.responses) {
		return source{}, fmt.Errorf("fake llm: call %d: %w (%d recorded)", len(p.requests), llm.ErrExhausted, len(p.responses))
	}
	src := p.responses[p.next]
	p.next++
	return src, nil
}

// Requests returns a copy of the requests received so far, in call order.
func (p *Provider) Requests() []llm.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]llm.Request, len(p.requests))
	for i, r := range p.requests {
		out[i] = cloneRequest(r)
	}
	return out
}

// Remaining reports how many recorded responses have not been consumed.
func (p *Provider) Remaining() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.responses) - p.next
}

func cloneRequest(r llm.Request) llm.Request {
	r.JSONSchema = append([]byte(nil), r.JSONSchema...)
	return r
}

var _ llm.Provider = (*Provider)(nil)
