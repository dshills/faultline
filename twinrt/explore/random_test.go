package explore

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dshills/faultline/twinrt"
	"github.com/dshills/faultline/twinrt/internal/fakemodel"
)

// determinismModels are the five models of the determinism acceptance test.
func determinismModels() map[string]*fakemodel.Spec {
	return map[string]*fakemodel.Spec{
		"lease":   fakemodel.Lease(2, 1),
		"queue":   fakemodel.Queue(4, 2),
		"lottery": fakemodel.Lottery(200, []string{"Low", "Seven"}, map[int64][]string{0: {"Low"}, 1: {"Low"}, 7: {"Low", "Seven"}}),
		"counter": fakemodel.Counter(6, -1, false),
		"grid":    fakemodel.Grid(),
	}
}

func TestDeterminismAcrossWorkers(t *testing.T) {
	for name, spec := range determinismModels() {
		for _, mode := range []Mode{ModeRandom, ModeSwarm, ModeExhaustive} {
			for _, stopAfter := range []int{0, 1, 2} {
				var want string
				for _, workers := range []int{1, 4, 8} {
					o := opts(mode, workers)
					o.Runs, o.Depth, o.StopAfter = 1500, 25, stopAfter
					o.Depth = 25
					if mode == ModeExhaustive {
						o.Depth = 80
					}
					r := Run(fakemodel.Factory(spec), o)
					mustPass(t, r)
					got := canon(t, r)
					if want == "" {
						want = got
						continue
					}
					if got != want {
						t.Fatalf("%s/%s/stop-after %d: report differs between workers 1 and %d:\n%s\n%s", name, mode, stopAfter, workers, want, got)
					}
				}
			}
		}
	}
}

func TestKnownViolationRunIndex(t *testing.T) {
	const k = 1000
	spec := fakemodel.Lottery(k, []string{"Jackpot"}, map[int64][]string{123: {"Jackpot"}})
	want := firstRun(42, k, func(v int64) bool { return v == 123 })
	for _, workers := range []int{1, 4, 8} {
		o := opts(ModeRandom, workers)
		o.Runs, o.Depth = 100000, 1
		r := Run(fakemodel.Factory(spec), o)
		mustPass(t, r)
		if len(r.Violations) != 1 || runOf(t, r.Violations[0]) != want {
			t.Fatalf("workers %d: violations %+v, want Jackpot at run %d", workers, r.Violations, want)
		}
		if r.Stats.RunsCompleted != want+1 || r.StopReason != StopAfter || r.Result != ResultFail {
			t.Fatalf("workers %d: runs_completed %d stop %q result %s, want %d stop_after fail", workers, r.Stats.RunsCompleted, r.StopReason, r.Result, want+1)
		}
		v := r.Violations[0]
		if v.Length != 1 || len(v.Trace) != 1 || v.Trace[0].Params["v"].AsInt() != 123 {
			t.Fatalf("workers %d: trace %v", workers, v.Trace)
		}
		if v.Seed == nil || *v.Seed != twinrt.RunSeed(42, want) {
			t.Fatalf("workers %d: seed %v", workers, v.Seed)
		}
	}
}

func TestStopAfterRepeatedNameThenNew(t *testing.T) {
	const k = 100
	spec := fakemodel.Lottery(k, []string{"Common", "Rare"}, func() map[int64][]string {
		m := map[int64][]string{99: {"Rare"}}
		for v := int64(0); v < 50; v++ {
			m[v] = []string{"Common"}
		}
		return m
	}())
	common := firstRun(42, k, func(v int64) bool { return v < 50 })
	rare := firstRun(42, k, func(v int64) bool { return v == 99 })
	if common >= rare {
		t.Fatalf("test setup: common %d rare %d", common, rare)
	}
	for _, workers := range []int{1, 4, 8} {
		o := opts(ModeRandom, workers)
		o.Runs, o.Depth, o.StopAfter = 100000, 1, 2
		r := Run(fakemodel.Factory(spec), o)
		mustPass(t, r)
		if !slices.Equal(names(r), []string{"Common", "Rare"}) {
			t.Fatalf("workers %d: names %v", workers, names(r))
		}
		if runOf(t, r.Violations[0]) != common || runOf(t, r.Violations[1]) != rare {
			t.Fatalf("workers %d: runs %d %d, want %d %d", workers, *r.Violations[0].Run, *r.Violations[1].Run, common, rare)
		}
		if r.Stats.RunsCompleted != rare+1 {
			t.Fatalf("workers %d: runs_completed %d want %d", workers, r.Stats.RunsCompleted, rare+1)
		}
	}
}

func TestStopAfterTwoInvariantsOneState(t *testing.T) {
	const k = 50
	spec := fakemodel.Lottery(k, []string{"A", "B"}, map[int64][]string{7: {"A", "B"}})
	want := firstRun(42, k, func(v int64) bool { return v == 7 })
	for _, stopAfter := range []int{1, 2} {
		o := opts(ModeRandom, 4)
		o.Runs, o.Depth, o.StopAfter = 100000, 1, stopAfter
		r := Run(fakemodel.Factory(spec), o)
		mustPass(t, r)
		if !slices.Equal(names(r), []string{"A", "B"}) {
			t.Fatalf("stop-after %d: names %v", stopAfter, names(r))
		}
		for _, v := range r.Violations {
			if runOf(t, v) != want || v.Length != 1 {
				t.Fatalf("stop-after %d: %s at run %d length %d, want run %d", stopAfter, v.Invariant, *v.Run, v.Length, want)
			}
		}
		if r.Violations[0].StateHash != r.Violations[1].StateHash {
			t.Fatal("violations in one state should share the final state")
		}
		if r.Stats.RunsCompleted != want+1 {
			t.Fatalf("stop-after %d: runs_completed %d want %d", stopAfter, r.Stats.RunsCompleted, want+1)
		}
	}
}

func TestStopAfterZeroRunsAll(t *testing.T) {
	spec := fakemodel.Lottery(10, []string{"A", "B"}, map[int64][]string{1: {"A"}, 2: {"B"}})
	o := opts(ModeRandom, 4)
	o.Runs, o.Depth, o.StopAfter = 3000, 1, 0
	r := Run(fakemodel.Factory(spec), o)
	mustPass(t, r)
	if r.Stats.RunsCompleted != 3000 || r.StopReason != StopRuns || r.Result != ResultFail {
		t.Fatalf("runs_completed %d stop %q result %s", r.Stats.RunsCompleted, r.StopReason, r.Result)
	}
	if !slices.Equal(names(r), []string{"A", "B"}) && !slices.Equal(names(r), []string{"B", "A"}) {
		t.Fatalf("names %v", names(r))
	}
}

func TestInitialStateViolation(t *testing.T) {
	for _, mode := range []Mode{ModeRandom, ModeSwarm, ModeExhaustive} {
		r := Run(fakemodel.Factory(fakemodel.Counter(5, 0, true)), opts(mode, 4))
		mustPass(t, r)
		if len(r.Violations) != 1 {
			t.Fatalf("%s: violations %+v", mode, r.Violations)
		}
		v := r.Violations[0]
		if v.Invariant != "Below" || v.Length != 0 || len(v.Trace) != 0 {
			t.Fatalf("%s: %+v", mode, v)
		}
		if mode != ModeExhaustive && runOf(t, v) != 0 {
			t.Fatalf("%s: run %d", mode, *v.Run)
		}
	}
}

func TestDeadlockAndTerminal(t *testing.T) {
	for _, mode := range []Mode{ModeRandom, ModeExhaustive} {
		r := Run(fakemodel.Factory(fakemodel.Counter(3, -1, false)), opts(mode, 2))
		mustPass(t, r)
		if !slices.Equal(names(r), []string{"Deadlock"}) || r.Violations[0].Length != 3 || r.Violations[0].Kind != twinrt.ViolationDeadlock {
			t.Fatalf("%s: %+v", mode, r.Violations)
		}
		r = Run(fakemodel.Factory(fakemodel.Counter(3, -1, true)), opts(mode, 2))
		mustPass(t, r)
		if len(r.Violations) != 0 || r.Result != ResultPass {
			t.Fatalf("%s terminal: %+v %s", mode, r.Violations, r.Result)
		}
	}
}

// chain enables A at x=0, then only B at x=1; x=2 is terminal.
func chain() *fakemodel.Spec {
	step := func(name string, from int64) fakemodel.Action {
		return fakemodel.Action{
			Name: name, Actor: "c", Atomic: true,
			Guard: func(s *fakemodel.State, _ int, _ int64) (bool, string) { return s.V[0] == from, "" },
			Effect: func(*fakemodel.State, int, int64) fakemodel.Result {
				return fakemodel.Result{Writes: []fakemodel.Write{{Var: 0, Val: from + 1}}}
			},
		}
	}
	return &fakemodel.Spec{
		Name: "chain", Actors: []twinrt.ActorSchema{{Name: "c", Count: 1}}, Init: []int64{0},
		Actions:  []fakemodel.Action{step("A", 0), step("B", 1)},
		Terminal: func(s *fakemodel.State) (bool, string) { return s.V[0] == 2, "" },
	}
}

func TestMaskedEndsAreNotDeadlocks(t *testing.T) {
	o := opts(ModeSwarm, 4)
	o.Runs, o.StopAfter = 2000, 0
	r := Run(fakemodel.Factory(chain()), o)
	mustPass(t, r)
	if len(r.Violations) != 0 {
		t.Fatalf("violations %+v", r.Violations)
	}
	// B is masked with probability 1/2 in runs whose mask keeps A.
	if r.Stats.MaskedEnds < 700 || r.Stats.MaskedEnds > 1300 {
		t.Fatalf("masked_ends %d, want about 1000", r.Stats.MaskedEnds)
	}
	o.Mode = ModeRandom
	r = Run(fakemodel.Factory(chain()), o)
	if r.Stats.MaskedEnds != 0 || len(r.Violations) != 0 {
		t.Fatalf("random: masked_ends %d violations %+v", r.Stats.MaskedEnds, r.Violations)
	}
}

// errCounter is Counter(5) whose step at x == at produces the given failure.
func errCounter(kind string, at int64) *fakemodel.Spec {
	s := fakemodel.Counter(5, -1, true)
	a := &s.Actions[0]
	switch kind {
	case "guard":
		a.Guard = func(s *fakemodel.State, _ int, _ int64) (bool, string) {
			if s.V[0] == at {
				return false, twinrt.ErrDivZero
			}
			return s.V[0] < 5, ""
		}
	case "effect":
		a.Effect = func(s *fakemodel.State, _ int, _ int64) fakemodel.Result {
			r := fakemodel.Result{Writes: []fakemodel.Write{{Var: 0, Val: s.V[0] + 1}}}
			if s.V[0] == at {
				r.Err = twinrt.ErrRange
			}
			return r
		}
	case "fail":
		a.Effect = func(s *fakemodel.State, _ int, _ int64) fakemodel.Result {
			r := fakemodel.Result{Writes: []fakemodel.Write{{Var: 0, Val: s.V[0] + 1}}}
			if s.V[0] == at {
				r.Fail = "boom"
			}
			return r
		}
	case "invariant":
		s.Invariants[0].Err = func(s *fakemodel.State) string {
			if s.V[0] == at {
				return twinrt.ErrIndex
			}
			return ""
		}
	case "terminal":
		s.Terminal = func(s *fakemodel.State) (bool, string) {
			if s.V[0] == 5 {
				return false, twinrt.ErrNone
			}
			return false, ""
		}
	}
	return s
}

func TestModelErrorsAndFail(t *testing.T) {
	cases := []struct {
		kind, name, vkind string
		length            int
		lastType          twinrt.EventType
	}{
		{"guard", "ModelError.div_zero", twinrt.ViolationModelError, 3, twinrt.EventGuardError},
		{"effect", "ModelError.range", twinrt.ViolationModelError, 3, twinrt.EventAction},
		{"fail", "Inc.fail", twinrt.ViolationFail, 3, twinrt.EventAction},
		{"invariant", "ModelError.index", twinrt.ViolationModelError, 2, twinrt.EventAction},
		{"terminal", "ModelError.none", twinrt.ViolationModelError, 5, twinrt.EventAction},
	}
	for _, c := range cases {
		for _, mode := range []Mode{ModeRandom, ModeExhaustive} {
			r := Run(fakemodel.Factory(errCounter(c.kind, 2)), opts(mode, 3))
			mustPass(t, r)
			if len(r.Violations) != 1 {
				t.Fatalf("%s/%s: %+v", c.kind, mode, r.Violations)
			}
			v := r.Violations[0]
			if v.Invariant != c.name || v.Kind != c.vkind || v.Length != c.length || v.Trace[len(v.Trace)-1].Type != c.lastType {
				t.Fatalf("%s/%s: got %s %s len %d last %s", c.kind, mode, v.Invariant, v.Kind, v.Length, v.Trace[len(v.Trace)-1].Type)
			}
		}
	}
}

func TestTimeoutPrefixReplays(t *testing.T) {
	spec := fakemodel.Lease(2, 1)
	spec.ApplySleep = 100 * time.Microsecond
	o := opts(ModeSwarm, 4)
	o.Runs, o.Depth, o.StopAfter, o.Timeout = 1000000, 20, 0, 300*time.Millisecond
	start := time.Now()
	r := Run(fakemodel.Factory(spec), o)
	if el := time.Since(start); el > o.Timeout+time.Second {
		t.Fatalf("took %s", el)
	}
	mustPass(t, r)
	m := r.Stats.RunsCompleted
	t.Logf("prefix %d runs, %d violations", m, len(r.Violations))
	if r.StopReason != StopTimeout || m == 0 || m >= o.Runs {
		t.Fatalf("stop %q runs_completed %d", r.StopReason, m)
	}
	if r.Result != ResultBudgetExhausted && r.Result != ResultFail {
		t.Fatalf("result %s", r.Result)
	}
	for _, v := range r.Violations {
		if runOf(t, v) >= m {
			t.Fatalf("violation at run %d outside prefix %d", *v.Run, m)
		}
	}
	// Every reported run replays identically: the untimed exploration of
	// runs 0..m-1 yields the same stats, coverage, and violations.
	o2 := o
	o2.Runs, o2.Timeout = m, 0
	spec.ApplySleep = 0
	r2 := Run(fakemodel.Factory(spec), o2)
	mustPass(t, r2)
	r.Config, r2.Config = Config{}, Config{}
	r.StopReason, r.Result, r.Warnings = r2.StopReason, r2.Result, r2.Warnings
	if canon(t, r) != canon(t, r2) {
		t.Fatalf("timed prefix differs from untimed replay:\n%s\n%s", canon(t, r), canon(t, r2))
	}
}

func TestBackpressureWindow(t *testing.T) {
	const workers = 4
	release := make(chan struct{})
	var once sync.Once
	var stuck atomic.Bool
	stats := &hookStats{}
	o := opts(ModeRandom, workers)
	o.Runs, o.StopAfter = 3000, 0
	o.hooks = &hooks{
		stats: stats,
		beforeRun: func(i int) {
			if i == 0 {
				select {
				case <-release:
				case <-time.After(10 * time.Second):
					stuck.Store(true) // the window never filled; fail below
				}
			}
		},
		windowFull: func() { once.Do(func() { close(release) }) },
	}
	spec := fakemodel.Counter(10, -1, true)
	r := Run(fakemodel.Factory(spec), o)
	mustPass(t, r)
	if stuck.Load() {
		t.Fatal("window never filled")
	}
	if stats.maxBufferedRuns > workers*windowPerWorker {
		t.Fatalf("buffered %d results, bound %d", stats.maxBufferedRuns, workers*windowPerWorker)
	}
	o.hooks = nil
	if canon(t, r) != canon(t, Run(fakemodel.Factory(spec), o)) {
		t.Fatal("blocked run changed the report")
	}
}

func TestOrderedWindowBound(t *testing.T) {
	// Direct check: with the consumer stalled, take never hands out an index
	// window or more ahead of it.
	o := newOrdered[int](1000, 8)
	got := 0
	done := make(chan struct{})
	o.onFull = func() {
		select {
		case <-done:
		default:
			close(done)
		}
	}
	go func() {
		for {
			i, ok := o.take()
			if !ok {
				return
			}
			v := i
			o.put(i, &v)
		}
	}()
	<-done
	o.mu.Lock()
	if o.dispatch != 8 || o.buffered > 8 {
		t.Errorf("dispatch %d buffered %d", o.dispatch, o.buffered)
	}
	o.mu.Unlock()
	for {
		r, i, ok := o.next()
		if !ok {
			break
		}
		if *r != i {
			t.Fatalf("out of order: %d at %d", *r, i)
		}
		got++
	}
	if got != 1000 {
		t.Fatalf("consumed %d", got)
	}
}

func TestOptionsValidation(t *testing.T) {
	bad := []func(*Options){
		func(o *Options) { o.Mode = "bogus" },
		func(o *Options) { o.Runs = -1 },
		func(o *Options) { o.Depth = -1 },
		func(o *Options) { o.FaultRate = 1.5 },
		func(o *Options) { o.StopAfter = -1 },
		func(o *Options) { o.Faults = []string{"restart"} },
		func(o *Options) { o.Faults = []string{"none", "crash"} },
		func(o *Options) { o.Mode, o.MaxStates = ModeExhaustive, 0 },
	}
	for i, f := range bad {
		o := opts(ModeRandom, 1)
		f(&o)
		r := Run(fakemodel.Factory(fakemodel.Counter(3, -1, true)), o)
		if r.Result != ResultError || r.Error == "" {
			t.Errorf("case %d: result %s error %q", i, r.Result, r.Error)
		}
	}
	d := DefaultOptions(7)
	if d.Mode != ModeSwarm || d.Runs != 100000 || d.Depth != 50 || d.FaultRate != 0.05 || d.StopAfter != 1 || d.MaxStates != 1000000 || d.Timeout != time.Minute {
		t.Fatalf("defaults %+v", d)
	}
}

func TestPreReplayAndProgress(t *testing.T) {
	o := opts(ModeRandom, 2)
	o.Runs = 3000
	var called bool
	o.PreReplay = func(_ context.Context, m twinrt.Model) (any, bool) {
		called = m.Name() == "counter"
		return map[string]int{"traces": 3}, true
	}
	var progress int
	o.Progress = func(Progress) { progress++ }
	r := Run(fakemodel.Factory(fakemodel.Counter(3, -1, true)), o)
	mustPass(t, r)
	if !called || r.Corpus == nil || r.Result != ResultFail || len(r.Violations) != 0 {
		t.Fatalf("called %v corpus %v result %s", called, r.Corpus, r.Result)
	}
	if r.Stats.RunsCompleted != 3000 || progress != 3000/progressEvery {
		t.Fatalf("runs %d progress %d", r.Stats.RunsCompleted, progress)
	}
}

func TestMisuseIsAnError(t *testing.T) {
	// A guard_error event whose Apply reports no model error violates the
	// explorer's contract with the model.
	spec := errCounter("guard", 1)
	r := Run(func() twinrt.Model { return noGuardKind{fakemodel.New(spec)} }, opts(ModeRandom, 2))
	if r.Result != ResultError || r.StopReason != StopError {
		t.Fatalf("result %s stop %q", r.Result, r.StopReason)
	}
}

type noGuardKind struct{ *fakemodel.Model }

func (m noGuardKind) Apply(s twinrt.State, e twinrt.Event) ([]twinrt.Outcome, error) {
	if e.Type == twinrt.EventGuardError {
		return []twinrt.Outcome{{State: s}}, nil
	}
	return m.Model.Apply(s, e)
}
