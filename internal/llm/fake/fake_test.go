package fake

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/dshills/faultline/internal/llm"
)

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReplayInOrder(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "002.json", `{"n":2}`)
	write(t, dir, "001.json", "{\"n\":1}\n")
	write(t, dir, "010.json", `{"n":10}`)
	write(t, dir, "notes.txt", "ignored")
	write(t, dir, "abc.json", `{"ignored":true}`)
	if err := os.Mkdir(filepath.Join(dir, "003.json"), 0o755); err != nil {
		t.Fatal(err)
	}

	p, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p.Remaining() != 3 {
		t.Fatalf("Remaining() = %d", p.Remaining())
	}
	ctx := context.Background()
	for i, want := range []string{`{"n":1}`, `{"n":2}`, `{"n":10}`} {
		resp, err := p.Generate(ctx, llm.Request{User: "call", JSONSchema: []byte(`{}`), MaxTokens: i})
		if err != nil || resp.Text != want {
			t.Fatalf("call %d: %+v, %v", i, resp, err)
		}
	}
	_, err = p.Generate(ctx, llm.Request{User: "extra"})
	if !errors.Is(err, llm.ErrExhausted) {
		t.Fatalf("err = %v", err)
	}
	reqs := p.Requests()
	if len(reqs) != 4 || reqs[1].MaxTokens != 1 || reqs[3].User != "extra" {
		t.Fatalf("requests = %+v", reqs)
	}
	// Returned requests are copies.
	reqs[0].JSONSchema[0] = 'X'
	if string(p.Requests()[0].JSONSchema) != `{}` {
		t.Fatal("Requests() must return copies")
	}
}

func TestNewErrors(t *testing.T) {
	if _, err := New(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("expected error for missing dir")
	}
	if _, err := New(t.TempDir()); err == nil {
		t.Fatal("expected error for empty dir")
	}
}

func TestFileRemovedAfterNew(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "001.json", `{}`)
	p, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "001.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Generate(context.Background(), llm.Request{}); err == nil {
		t.Fatal("expected read error")
	}
}

func TestNewFromTextsConcurrent(t *testing.T) {
	p := NewFromTexts(`{"a":1}`, `{"a":2}`, `{"a":3}`)
	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := p.Generate(context.Background(), llm.Request{})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	var ok, exhausted int
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, llm.ErrExhausted):
			exhausted++
		}
	}
	if ok != 3 || exhausted != 2 || len(p.Requests()) != 5 {
		t.Fatalf("ok=%d exhausted=%d requests=%d", ok, exhausted, len(p.Requests()))
	}
}

func TestCancelledContext(t *testing.T) {
	p := NewFromTexts(`{}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Generate(ctx, llm.Request{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if p.Remaining() != 1 {
		t.Fatal("cancelled call must not consume a response")
	}
}

func TestCancelledWhileWaitingForLock(t *testing.T) {
	p := NewFromTexts(`{}`)
	ctx, cancel := context.WithCancel(context.Background())
	p.mu.Lock()
	done := make(chan error, 1)
	go func() {
		_, err := p.Generate(ctx, llm.Request{})
		done <- err
	}()
	time.Sleep(20 * time.Millisecond) // let the call block on the mutex
	cancel()
	p.mu.Unlock()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if p.Remaining() != 1 || len(p.Requests()) != 0 {
		t.Fatal("cancelled call must not consume or record")
	}
}
