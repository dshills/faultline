package conform_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dshills/faultline/twinrt"
	"github.com/dshills/faultline/twinrt/conform"
	"github.com/dshills/faultline/twinrt/internal/fakemodel"
)

var twin = twinrt.TraceTwin{Name: "reg", IRSHA256: "abc123"}

func opts(runs, depth int, seed uint64) conform.Options {
	return conform.Options{Runs: runs, Depth: depth, Seed: seed, FaultRate: 0.2, StepTimeout: 2 * time.Second, Twin: twin}
}

func run(t *testing.T, m twinrt.Model, a conform.Adapter, o conform.Options) *conform.Report {
	t.Helper()
	rep, err := conform.Run(context.Background(), m, a, o)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return rep
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPass(t *testing.T) {
	m := fakemodel.NewReg(fakemodel.DefaultReg())
	impl := newImpl(m, 2)
	var progress int
	o := opts(300, 20, 7)
	o.Progress = func(p conform.Progress) { progress = p.RunsCompleted }
	rep := run(t, m, impl, o)
	if rep.Result != conform.ResultPass {
		t.Fatalf("result %s: %s", rep.Result, mustJSON(t, rep))
	}
	if rep.RunsCompleted != 300 || progress != 300 {
		t.Fatalf("runs completed %d, progress %d", rep.RunsCompleted, progress)
	}
	for _, a := range []string{"Inc", "Flip"} {
		if rep.Coverage.Actions[a] == 0 {
			t.Errorf("action %s never fired: %v", a, rep.Coverage)
		}
	}
	for _, f := range []string{"crash", "restart", "global_crash"} {
		if rep.Coverage.Faults[f] == 0 {
			t.Errorf("fault %s never fired: %v", f, rep.Coverage)
		}
	}
	// The impl alternates its Flip choice, so both twin choices matched.
	if rep.Steps == 0 {
		t.Fatal("no steps")
	}
}

func TestDefaults(t *testing.T) {
	m := fakemodel.NewReg(fakemodel.DefaultReg())
	rep := run(t, m, newImpl(m, 2), conform.Options{Seed: 3})
	if rep.Result != conform.ResultPass || rep.RunsCompleted != conform.DefaultRuns {
		t.Fatalf("result %s runs %d", rep.Result, rep.RunsCompleted)
	}
	if _, err := conform.Run(context.Background(), m, newImpl(m, 2), conform.Options{Runs: -1}); err == nil {
		t.Fatal("negative runs accepted")
	}
}

func TestDivergenceShrunkAndDeterministic(t *testing.T) {
	var first string
	for i := 0; i < 2; i++ {
		m := fakemodel.NewReg(fakemodel.DefaultReg())
		impl := newImpl(m, 2)
		impl.incBug = 5
		rep := run(t, m, impl, opts(500, 30, 11))
		if rep.Result != conform.ResultDivergence || rep.Divergence == nil {
			t.Fatalf("result %s", rep.Result)
		}
		d := rep.Divergence
		if d.Path != "x" || d.Trace.Path != "x" || d.Trace.Kind != twinrt.TraceDivergence {
			t.Fatalf("path %q trace path %q kind %s", d.Path, d.Trace.Path, d.Trace.Kind)
		}
		if !d.Shrunk || !d.Minimal || d.Length != len(d.Trace.Events) || d.Length > d.OriginalLength {
			t.Fatalf("shrink: %+v", d)
		}
		// Shrinking yields a 1-minimal trace relative to the implementation
		// (whose Flip alternates), e.g. Flip, Flip, Inc(2), Inc(2).
		if d.Length > 4 {
			t.Fatalf("shrunk length %d: %v", d.Length, d.Trace.Events)
		}
		last := d.Trace.Events[len(d.Trace.Events)-1]
		if last.Action != "Inc" {
			t.Fatalf("last event %s", last.String())
		}
		if len(d.Expected) != 1 || !hasDiff(d.Expected[0].Diff, "x") || hasDiff(d.Expected[0].Diff, conform.ReturnPath) {
			t.Fatalf("expected diff %s", mustJSON(t, d.Expected))
		}
		if d.Expected[0].Observation["x"].AsInt() != 5 || d.Actual.Observation["x"].AsInt() == 5 {
			t.Fatalf("expected/actual: %s / %s", mustJSON(t, d.Expected), mustJSON(t, d.Actual))
		}
		id, err := twinrt.TraceID(d.Trace)
		if err != nil || !strings.HasPrefix(id, "divergence-") {
			t.Fatalf("trace id %q %v", id, err)
		}
		// The trace is replayable in the twin alone (events are twin events).
		if r, err := twinrt.Replay(m, d.Trace, twinrt.ReplayOptions{}); err != nil || !r.Valid || r.Applied != d.Length {
			t.Fatalf("replay: %+v %v", r, err)
		}
		// And it round-trips through the trace file format.
		b, err := twinrt.MarshalTrace(d.Trace)
		if err != nil {
			t.Fatal(err)
		}
		s := m.Describe()
		if _, err := twinrt.UnmarshalTrace(&s, b); err != nil {
			t.Fatal(err)
		}
		got := mustJSON(t, rep)
		if i == 0 {
			first = got
		} else if got != first {
			t.Fatalf("nondeterministic report:\n%s\n%s", first, got)
		}
	}
}

func hasDiff(d []conform.DiffEntry, path string) bool {
	for _, x := range d {
		if x.Path == path {
			return true
		}
	}
	return false
}

func TestReturnValueDivergence(t *testing.T) {
	m := fakemodel.NewReg(fakemodel.DefaultReg())
	impl := newImpl(m, 2)
	impl.retBug = 4
	rep := run(t, m, impl, opts(500, 30, 5))
	d := rep.Divergence
	if rep.Result != conform.ResultDivergence || d == nil || d.Path != conform.ReturnPath {
		t.Fatalf("result %s divergence %s", rep.Result, mustJSON(t, d))
	}
	if d.Length > 3 || !d.Minimal {
		t.Fatalf("length %d minimal %v: %v", d.Length, d.Minimal, d.Trace.Events)
	}
	if d.Actual.Return == nil || d.Actual.Return.AsInt() != 3 || d.Expected[0].Return.AsInt() != 4 {
		t.Fatalf("returns: %s", mustJSON(t, d))
	}
}

func TestStepZeroDivergence(t *testing.T) {
	m := fakemodel.NewReg(fakemodel.DefaultReg())
	impl := newImpl(m, 2)
	impl.initX = 1
	rep := run(t, m, impl, opts(10, 10, 1))
	d := rep.Divergence
	if rep.Result != conform.ResultDivergence || d == nil {
		t.Fatalf("result %s", rep.Result)
	}
	if d.Step != 0 || len(d.Trace.Events) != 0 || d.Shrunk || d.Path != "x" || d.Trace.Path != "" || d.Run != 0 {
		t.Fatalf("step-zero divergence: %s", mustJSON(t, d))
	}
	if d.Expected[0].Event != nil {
		t.Fatal("step-zero expectation has an event")
	}
	// Reported once: only one reset and one observe happened.
	if n := len(impl.callsSnapshot()); n != 2 {
		t.Fatalf("%d adapter calls, want 2", n)
	}
}

func TestChoicesMatchedModuloChoices(t *testing.T) {
	// The impl always flips to 1; the twin's first Flip outcome (c=0) does
	// not match, the second does, and the run continues from it.
	spec := fakemodel.DefaultReg()
	m := fakemodel.NewReg(spec)
	impl := newImpl(m, 2)
	impl.flipTo = 1
	rep := run(t, m, impl, opts(200, 20, 2))
	if rep.Result != conform.ResultPass {
		t.Fatalf("result %s: %s", rep.Result, mustJSON(t, rep.Divergence))
	}
}

func TestAdapterApplyError(t *testing.T) {
	m := fakemodel.NewReg(fakemodel.DefaultReg())
	impl := newImpl(m, 2)
	impl.failOn, impl.failOnN = "apply", 4
	rep := run(t, m, impl, opts(50, 20, 1))
	ae := rep.AdapterError
	if rep.Result != conform.ResultAdapterError || ae == nil {
		t.Fatalf("result %s", rep.Result)
	}
	if ae.Op != "apply" || ae.Timeout || !strings.Contains(ae.Message, "injected apply failure") || ae.During != "run" {
		t.Fatalf("adapter error %+v", ae)
	}
	calls := impl.callsSnapshot()
	if last := calls[len(calls)-1]; last.op != "apply" {
		t.Fatalf("call after failed apply: %s", last.op)
	}
}

func TestAdapterResetError(t *testing.T) {
	m := fakemodel.NewReg(fakemodel.DefaultReg())
	impl := newImpl(m, 2)
	impl.failOn, impl.failOnN = "reset", 3
	rep := run(t, m, impl, opts(50, 5, 1))
	if rep.Result != conform.ResultAdapterError || rep.AdapterError.Op != "reset" || rep.AdapterError.Run != 2 {
		t.Fatalf("report %s", mustJSON(t, rep))
	}
}

func TestCooperativeTimeout(t *testing.T) {
	m := fakemodel.NewReg(fakemodel.DefaultReg())
	impl := newImpl(m, 2)
	impl.blockOn = 3
	t.Cleanup(func() { close(impl.release) })
	const timeout = 150 * time.Millisecond
	o := opts(50, 20, 1)
	o.StepTimeout = timeout
	rep := run(t, m, impl, o)
	returned := time.Now()
	ae := rep.AdapterError
	if rep.Result != conform.ResultAdapterError || ae == nil || !ae.Timeout || ae.Op != "apply" {
		t.Fatalf("report %s", mustJSON(t, rep))
	}
	impl.mu.Lock()
	blocked := impl.blocked
	impl.mu.Unlock()
	if el := returned.Sub(blocked); el > timeout+100*time.Millisecond {
		t.Fatalf("Run returned %s after the call blocked (timeout %s)", el, timeout)
	}
	time.Sleep(timeout) // give a misbehaving engine time to call again
	for _, c := range impl.callsSnapshot() {
		if c.at.After(blocked) {
			t.Fatalf("adapter method %s called after the timed-out call", c.op)
		}
	}
}

func TestInterrupted(t *testing.T) {
	m := fakemodel.NewReg(fakemodel.DefaultReg())
	impl := newImpl(m, 2)
	impl.blockOn = 2
	t.Cleanup(func() { close(impl.release) })
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	rep, err := conform.Run(ctx, m, impl, opts(10, 10, 1))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != conform.ResultInterrupted || rep.AdapterError != nil {
		t.Fatalf("report %s", mustJSON(t, rep))
	}
}

func TestTwinFailures(t *testing.T) {
	tests := []struct {
		name      string
		mod       func(*fakemodel.RegSpec)
		violation string
		kind      string
		lastType  twinrt.EventType
	}{
		{"invariant", func(s *fakemodel.RegSpec) { s.BadAt = 4 }, "XNotBad", twinrt.ViolationInvariant, twinrt.EventAction},
		{"deadlock", func(s *fakemodel.RegSpec) { s.DeadlockAt = 3 }, "Deadlock", twinrt.ViolationDeadlock, twinrt.EventAction},
		{"guard error", func(s *fakemodel.RegSpec) { s.GuardErrorAt = 3 }, "ModelError.range", twinrt.ViolationModelError, twinrt.EventGuardError},
		{"fail", func(s *fakemodel.RegSpec) { s.FailAt = 4 }, "Inc.fail", twinrt.ViolationFail, twinrt.EventAction},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := fakemodel.DefaultReg()
			spec.Flip = false
			tt.mod(&spec)
			m := fakemodel.NewReg(spec)
			rep := run(t, m, newImpl(m, 2), opts(200, 20, 3))
			tf := rep.TwinFailure
			if rep.Result != conform.ResultTwinFailure || tf == nil {
				t.Fatalf("result %s", rep.Result)
			}
			if tf.Violation.Name != tt.violation || tf.Violation.Kind != tt.kind || tf.Trace.Violation != tt.violation || tf.Trace.Kind != twinrt.TraceCounterexample {
				t.Fatalf("twin failure %s", mustJSON(t, tf))
			}
			if n := len(tf.Trace.Events); n == 0 || tf.Trace.Events[n-1].Type != tt.lastType {
				t.Fatalf("trace %v", tf.Trace.Events)
			}
			r, err := twinrt.Replay(m, tf.Trace, twinrt.ReplayOptions{})
			if err != nil || !r.Reproduced {
				t.Fatalf("counterexample does not reproduce: %+v %v", r, err)
			}
			if !tf.Minimal || tf.Length > tf.OriginalLength {
				t.Fatalf("not shrunk: %+v", tf)
			}
		})
	}
}

func TestTwinFailureInInitialState(t *testing.T) {
	spec := fakemodel.DefaultReg()
	spec.BadAt = 0
	m := fakemodel.NewReg(spec)
	impl := newImpl(m, 2)
	rep := run(t, m, impl, opts(10, 10, 1))
	if rep.Result != conform.ResultTwinFailure || len(rep.TwinFailure.Trace.Events) != 0 {
		t.Fatalf("report %s", mustJSON(t, rep))
	}
	if len(impl.callsSnapshot()) != 0 {
		t.Fatal("adapter called for an initial-state twin failure")
	}
}

func TestCapabilityExhausted(t *testing.T) {
	spec := fakemodel.DefaultReg()
	spec.Nodes, spec.Flip, spec.Crashes, spec.GlobalCrashes = 1, false, 1, 1
	m := fakemodel.NewReg(spec)
	impl := newImpl(m, 1)
	o := opts(100, 20, 9)
	o.FaultRate = 0.5
	o.Unsupported = []twinrt.EventType{twinrt.EventRestart, twinrt.EventGlobalCrash}
	rep := run(t, m, impl, o)
	if rep.Result != conform.ResultPass || rep.CapabilityExhausted == 0 || rep.RunsCompleted != 100 {
		t.Fatalf("report result %s exhausted %d", rep.Result, rep.CapabilityExhausted)
	}
	if rep.Coverage.Faults["crash"] == 0 {
		t.Fatal("no crash fired")
	}
	for _, c := range impl.callsSnapshot() {
		if c.op == "restart" || c.op == "global_crash" {
			t.Fatalf("unsupported %s sent to adapter", c.op)
		}
	}
}

// corpusTrace builds a trace and round-trips it through the file format so
// choices are raw, as when loaded from disk.
func corpusTrace(t *testing.T, m twinrt.Model, kind twinrt.TraceKind, events ...twinrt.Event) twinrt.Trace {
	t.Helper()
	tr := twinrt.Trace{TraceVersion: twinrt.TraceVersion, Twin: twin, Kind: kind, Events: events}
	if kind == twinrt.TraceCounterexample {
		tr.Violation = "XNotBad"
	} else {
		tr.Path = "x"
	}
	b, err := twinrt.MarshalTrace(tr)
	if err != nil {
		t.Fatal(err)
	}
	s := m.Describe()
	out, err := twinrt.UnmarshalTrace(&s, b)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCorpusDispositions(t *testing.T) {
	spec := fakemodel.DefaultReg()
	spec.Max = 2
	m := fakemodel.NewReg(spec)
	n0 := twinrt.InstanceRef{Actor: "node", Index: 0}
	inc := func(by int64) twinrt.Event {
		return twinrt.Event{Type: twinrt.EventAction, Instance: n0, Action: "Inc", Params: map[string]twinrt.Value{"by": twinrt.Int(m.ByType(), by)}}
	}
	flip := func(c int64) twinrt.Event {
		return twinrt.Event{Type: twinrt.EventAction, Instance: n0, Action: "Flip", Choices: []twinrt.Value{twinrt.Int(twinrt.IntType(0, 1), c)}}
	}
	crash := twinrt.Event{Type: twinrt.EventCrash, Instance: n0}
	restart := twinrt.Event{Type: twinrt.EventRestart, Instance: n0}
	partial := inc(1)
	partial.Type, partial.Cut = twinrt.EventPartial, 1

	ce := twinrt.TraceCounterexample
	corpus := []conform.CorpusTrace{
		{ID: "a-pass", Trace: corpusTrace(t, m, ce, inc(1), crash, restart, inc(1))},
		{ID: "b-partial", Trace: corpusTrace(t, m, ce, inc(1), partial)},
		{ID: "c-restart", Trace: corpusTrace(t, m, ce, crash, restart)},
		{ID: "d-obsolete", Trace: corpusTrace(t, m, ce, inc(2), inc(1))},
		// The impl flips to 1, so the twin follows c=1 instead of the
		// recorded c=0, and Inc(2) is then no longer enabled.
		{ID: "e-diverged", Trace: corpusTrace(t, m, ce, flip(0), inc(2))},
	}
	impl := newImpl(m, 2)
	impl.flipTo = 1
	o := opts(20, 10, 1)
	o.Unsupported = []twinrt.EventType{twinrt.EventRestart}
	o.Corpus = corpus
	rep := run(t, m, impl, o)
	if rep.Result != conform.ResultPass {
		t.Fatalf("result %s: %s", rep.Result, mustJSON(t, rep))
	}
	type disp struct {
		id   string
		d    conform.Disposition
		unAt int
		neAt int
	}
	var got []disp
	for _, c := range rep.Corpus {
		x := disp{id: c.ID, d: c.Disposition, unAt: -1, neAt: -1}
		if c.UnsupportedAt != nil {
			x.unAt = *c.UnsupportedAt
		}
		if c.NotEnabledAt != nil {
			x.neAt = *c.NotEnabledAt
		}
		got = append(got, x)
	}
	want := []disp{
		{"a-pass", conform.DispositionUnsupported, 2, -1}, // restart unsupported here
		{"b-partial", conform.DispositionUnsupported, 1, -1},
		{"c-restart", conform.DispositionUnsupported, 1, -1},
		{"d-obsolete", conform.DispositionObsolete, -1, 1},
		{"e-diverged", conform.DispositionDivergedPath, -1, 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dispositions\n got %+v\nwant %+v", got, want)
	}

	// With restart supported, the first trace passes.
	o.Unsupported = nil
	o.Corpus = corpus[:1]
	rep = run(t, m, newImpl(m, 2), o)
	if rep.Corpus[0].Disposition != conform.DispositionPass || rep.Corpus[0].Steps != 4 {
		t.Fatalf("corpus %+v", rep.Corpus)
	}
}

func TestCorpusDivergence(t *testing.T) {
	m := fakemodel.NewReg(fakemodel.DefaultReg())
	n1 := twinrt.InstanceRef{Actor: "node", Index: 1}
	inc := func(by int64) twinrt.Event {
		return twinrt.Event{Type: twinrt.EventAction, Instance: n1, Action: "Inc", Params: map[string]twinrt.Value{"by": twinrt.Int(m.ByType(), by)}}
	}
	crash := twinrt.Event{Type: twinrt.EventCrash, Instance: twinrt.InstanceRef{Actor: "node", Index: 0}}
	tr := corpusTrace(t, m, twinrt.TraceDivergence, inc(1), crash, inc(1), inc(2), inc(1))
	impl := newImpl(m, 2)
	impl.incBug = 4
	o := opts(20, 10, 1)
	o.Corpus = []conform.CorpusTrace{{ID: "divergence-x", Trace: tr}}
	rep := run(t, m, impl, o)
	d := rep.Divergence
	if rep.Result != conform.ResultDivergence || d == nil || d.CorpusID != "divergence-x" || d.Run != -1 || d.Step != 4 {
		t.Fatalf("report %s", mustJSON(t, rep))
	}
	if rep.Corpus[0].Disposition != conform.DispositionDivergence {
		t.Fatalf("corpus %+v", rep.Corpus)
	}
	// Shrunk: the crash is dropped and node#1 renamed to node#0.
	if d.Length != 3 || !d.Minimal {
		t.Fatalf("shrunk trace %v", d.Trace.Events)
	}
	for _, ev := range d.Trace.Events {
		if ev.Type != twinrt.EventAction || ev.Instance.Index != 0 {
			t.Fatalf("shrunk trace %v", d.Trace.Events)
		}
	}
	if rep.RunsCompleted != 0 {
		t.Fatal("random runs executed after a corpus divergence")
	}
}

func TestDiffHelper(t *testing.T) {
	xt := twinrt.IntType(0, 9)
	r1, r2 := twinrt.Int(xt, 1), twinrt.Int(xt, 2)
	d := conform.Diff(&r1, twinrt.Observation{"a": r1, "b": r1}, &r2, twinrt.Observation{"a": r1, "c": r1})
	var paths []string
	for _, x := range d {
		paths = append(paths, x.Path)
	}
	if !reflect.DeepEqual(paths, []string{"$return", "b", "c"}) {
		t.Fatalf("paths %v", paths)
	}
	if d[1].Actual != nil || d[2].Expected != nil {
		t.Fatalf("absent sides: %+v", d)
	}
	if conform.Diff(nil, twinrt.Observation{"a": r1}, nil, twinrt.Observation{"a": r1}) != nil {
		t.Fatal("equal results differ")
	}
	if len(conform.Diff(&r1, nil, nil, nil)) != 1 {
		t.Fatal("missing return not reported")
	}
}
