package conformance_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dshills/faultline/conformance"
	"github.com/dshills/faultline/twinrt"
)

// counter is a minimal hand-written twin: one actor "c" whose Inc action
// adds 1 to x (x < 5) and returns the new x; crash/restart of c#0 with a
// budget of one crash. x == 5 is terminal. Observations: x, c#0.up.
type counter struct{}

var xT = twinrt.IntType(0, 5)

type cst struct {
	x       int64
	up      bool
	crashes int
}

var c0 = twinrt.InstanceRef{Actor: "c", Index: 0}

func (counter) Name() string       { return "counter" }
func (counter) IRSHA256() string   { return "feedface" }
func (counter) Init() twinrt.State { return cst{up: true, crashes: 1} }
func (counter) Enabled(s twinrt.State, _ twinrt.Mask) []twinrt.Event {
	S := s.(cst)
	var out []twinrt.Event
	if S.up && S.x < 5 {
		out = append(out, twinrt.Event{Type: twinrt.EventAction, Instance: c0, Action: "Inc"})
	}
	if S.up && S.crashes > 0 {
		out = append(out, twinrt.Event{Type: twinrt.EventCrash, Instance: c0})
	}
	if !S.up {
		out = append(out, twinrt.Event{Type: twinrt.EventRestart, Instance: c0})
	}
	return out
}
func (counter) Apply(s twinrt.State, e twinrt.Event) ([]twinrt.Outcome, error) {
	S := s.(cst)
	switch e.Type {
	case twinrt.EventAction:
		if !S.up || S.x >= 5 {
			return nil, errors.New("not enabled")
		}
		S.x++
		r := twinrt.Int(xT, S.x)
		return []twinrt.Outcome{{State: S, Return: &r}}, nil
	case twinrt.EventCrash:
		S.up = false
		S.crashes--
	case twinrt.EventRestart:
		S.up = true
	default:
		return nil, errors.New("not enabled")
	}
	return []twinrt.Outcome{{State: S}}, nil
}
func (counter) Invariants(twinrt.State) []twinrt.Violation { return nil }
func (counter) Terminal(s twinrt.State) (bool, *twinrt.ModelError) {
	return s.(cst).x == 5, nil
}
func (counter) Observe(s twinrt.State) twinrt.Observation {
	return twinrt.Observation{"x": twinrt.Int(xT, s.(cst).x), "c#0.up": twinrt.Bool(s.(cst).up)}
}
func (counter) Encode(s twinrt.State) []byte { return []byte(fmt.Sprint(s)) }
func (counter) Describe() twinrt.Schema {
	return twinrt.Schema{Name: "counter", Actors: []twinrt.ActorSchema{{Name: "c", Count: 1}},
		Actions: []twinrt.ActionSchema{{Name: "Inc", Actor: "c", Returns: xT}}, Observe: []string{"x"}}
}

// impl is a counter implementation; bugAt != 0 makes the Inc reaching
// bugAt leave x unchanged.
type impl struct {
	bugAt   int64
	blockOn int // the blockOn-th Apply blocks ignoring ctx
	release chan struct{}

	x  int64
	up bool

	mu      sync.Mutex
	applies int
	blocked time.Time
	calls   []time.Time
	ops     []string
}

func newImpl() *impl { return &impl{release: make(chan struct{})} }

func (a *impl) note(op string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, time.Now())
	a.ops = append(a.ops, op)
}

func (a *impl) Reset(context.Context) error { a.note("reset"); a.x, a.up = 0, true; return nil }
func (a *impl) Apply(_ context.Context, e twinrt.Event) (*twinrt.Value, error) {
	a.note("apply")
	a.mu.Lock()
	a.applies++
	block := a.applies == a.blockOn
	if block {
		a.blocked = time.Now()
	}
	a.mu.Unlock()
	if block {
		<-a.release
	}
	n := a.x + 1
	if n != a.bugAt {
		a.x = n
	}
	v := twinrt.Int(xT, n)
	return &v, nil
}
func (a *impl) Crash(context.Context, twinrt.InstanceRef) error {
	a.note("crash")
	a.up = false
	return nil
}
func (a *impl) Restart(context.Context, twinrt.InstanceRef) error {
	a.note("restart")
	a.up = true
	return nil
}
func (a *impl) GlobalCrash(context.Context) error { a.note("global_crash"); return nil }
func (a *impl) Observe(context.Context) (twinrt.Observation, error) {
	a.note("observe")
	return twinrt.Observation{"x": twinrt.Int(xT, a.x), "c#0.up": twinrt.Bool(a.up)}, nil
}

// recTB records what Run logs and reports instead of failing the real test.
type recTB struct {
	testing.TB
	mu     sync.Mutex
	logs   []string
	errors []string
}

func (r *recTB) Helper() {}
func (r *recTB) Log(args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, fmt.Sprint(args...))
}
func (r *recTB) Logf(f string, args ...any) { r.Log(fmt.Sprintf(f, args...)) }
func (r *recTB) Error(args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprint(args...))
}
func (r *recTB) Errorf(f string, args ...any) { r.Error(fmt.Sprintf(f, args...)) }
func (r *recTB) Fatal(args ...any)            { r.TB.Fatal(args...) }
func (r *recTB) Fatalf(f string, args ...any) { r.TB.Fatalf(f, args...) }

// result returns the single FAULTLINE-RESULT line.
func (r *recTB) result(t *testing.T) conformance.ResultLine {
	t.Helper()
	var out []conformance.ResultLine
	for _, l := range r.logs {
		if rest, ok := strings.CutPrefix(l, conformance.ResultPrefix); ok {
			var rl conformance.ResultLine
			if err := json.Unmarshal([]byte(rest), &rl); err != nil {
				t.Fatalf("bad result line %q: %v", l, err)
			}
			out = append(out, rl)
		}
	}
	if len(out) != 1 {
		t.Fatalf("%d result lines in %q", len(out), r.logs)
	}
	return out[0]
}

func TestRunPass(t *testing.T) {
	rec := &recTB{TB: t}
	dir := t.TempDir()
	conformance.Run(rec, counter{}, newImpl(), conformance.Options{Runs: 50, Depth: 10, Seed: 3, FaultRate: 0.3, CorpusDir: dir})
	rl := rec.result(t)
	if rl.Result != "pass" || rl.TraceFile != nil || rl.Seed != 3 || rl.RunsCompleted != 50 || len(rec.errors) != 0 {
		t.Fatalf("result %+v errors %q", rl, rec.errors)
	}
}

func TestRunRandomSeedLogged(t *testing.T) {
	rec := &recTB{TB: t}
	conformance.Run(rec, counter{}, newImpl(), conformance.Options{Runs: 2, NoCorpus: true, CorpusDir: t.TempDir()})
	rl := rec.result(t)
	if rl.Seed == 0 || !strings.Contains(strings.Join(rec.logs, "\n"), fmt.Sprintf("seed %d", rl.Seed)) {
		t.Fatalf("seed not logged: %q", rec.logs)
	}
}

func TestRunDivergenceWritesTraceAndCorpusReplays(t *testing.T) {
	dir := t.TempDir()
	rec := &recTB{TB: t}
	bad := newImpl()
	bad.bugAt = 3
	conformance.Run(rec, counter{}, bad, conformance.Options{Runs: 50, Depth: 10, Seed: 1, CorpusDir: dir})
	rl := rec.result(t)
	if rl.Result != "divergence" || rl.TraceFile == nil || len(rec.errors) != 1 {
		t.Fatalf("result %+v errors %q", rl, rec.errors)
	}
	if !strings.HasPrefix(filepath.Base(*rl.TraceFile), "divergence-") || filepath.Dir(*rl.TraceFile) != dir {
		t.Fatalf("trace file %s", *rl.TraceFile)
	}
	data, err := os.ReadFile(*rl.TraceFile)
	if err != nil {
		t.Fatal(err)
	}
	s := counter{}.Describe()
	tr, err := twinrt.UnmarshalTrace(&s, data)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Kind != twinrt.TraceDivergence || tr.Path != "x" || len(tr.Events) != 3 || tr.Twin.IRSHA256 != "feedface" {
		t.Fatalf("trace %+v", tr)
	}
	if !strings.Contains(rec.errors[0], "divergence on x") || !strings.Contains(rec.errors[0], "expected 3, actual 2") {
		t.Fatalf("summary %q", rec.errors[0])
	}

	// The fixed implementation replays the corpus trace and passes.
	rec = &recTB{TB: t}
	good := newImpl()
	conformance.Run(rec, counter{}, good, conformance.Options{Runs: 1, Depth: 1, Seed: 1, CorpusDir: dir})
	if rl := rec.result(t); rl.Result != "pass" {
		t.Fatalf("result %+v", rl)
	}
	// The corpus run (reset + observe + 3 x (apply + observe)) precedes the
	// single random run.
	if n := len(good.ops); n < 8 {
		t.Fatalf("corpus not replayed: ops %v", good.ops)
	}

	// With the corpus disabled only the random run executes.
	good = newImpl()
	conformance.Run(&recTB{TB: t}, counter{}, good, conformance.Options{Runs: 1, Depth: 1, Seed: 1, CorpusDir: dir, NoCorpus: true})
	if n := len(good.ops); n != 4 {
		t.Fatalf("ops %v", good.ops)
	}
}

func TestRunCooperativeTimeout(t *testing.T) {
	rec := &recTB{TB: t}
	a := newImpl()
	a.blockOn = 2
	t.Cleanup(func() { close(a.release) })
	const timeout = 100 * time.Millisecond
	conformance.Run(rec, counter{}, a, conformance.Options{Runs: 10, Depth: 5, Seed: 1, StepTimeout: timeout, NoCorpus: true, CorpusDir: t.TempDir()})
	returned := time.Now()
	rl := rec.result(t)
	if rl.Result != "adapter_error" || rl.TraceFile != nil || !strings.Contains(rl.Message, "step timeout") {
		t.Fatalf("result %+v", rl)
	}
	a.mu.Lock()
	blocked := a.blocked
	a.mu.Unlock()
	if el := returned.Sub(blocked); el > timeout+100*time.Millisecond {
		t.Fatalf("Run returned %s after the call blocked", el)
	}
	time.Sleep(2 * timeout)
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, at := range a.calls {
		if at.After(blocked) {
			t.Fatalf("%s called after the timed-out Apply", a.ops[i])
		}
	}
}

func TestRunUnsupported(t *testing.T) {
	rec := &recTB{TB: t}
	a := newImpl()
	conformance.Run(rec, counter{}, a, conformance.Options{
		Runs: 50, Depth: 10, Seed: 2, FaultRate: 0.9, NoCorpus: true, CorpusDir: t.TempDir(),
		Unsupported: []twinrt.EventType{twinrt.EventRestart},
	})
	rl := rec.result(t)
	if rl.Result != "pass" || rl.CapabilityExhausted == 0 {
		t.Fatalf("result %+v", rl)
	}
	for _, op := range a.ops {
		if op == "restart" {
			t.Fatal("restart sent although unsupported")
		}
	}
}
