package explore

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/dshills/faultline/twinrt"
	"github.com/dshills/faultline/twinrt/internal/fakemodel"
)

func exOpts(workers int) Options {
	o := opts(ModeExhaustive, workers)
	o.Depth, o.MaxStates = 100, 1000000
	return o
}

func TestExhaustiveShortestCounterexample(t *testing.T) {
	var want string
	for _, workers := range []int{1, 4, 8} {
		r := Run(fakemodel.Factory(fakemodel.Shortest3()), exOpts(workers))
		mustPass(t, r)
		if len(r.Violations) != 1 || r.Violations[0].Invariant != "NotFive" || r.Violations[0].Length != 3 {
			t.Fatalf("workers %d: %+v", workers, r.Violations)
		}
		if r.Violations[0].Run != nil || *r.Complete || r.StopReason != StopAfter {
			t.Fatalf("workers %d: run %v complete %v stop %q", workers, r.Violations[0].Run, *r.Complete, r.StopReason)
		}
		if got := canon(t, r); want == "" {
			want = got
		} else if got != want {
			t.Fatalf("workers %d differs", workers)
		}
	}
	// The lease violation needs a crash: shortest is 4 events.
	r := Run(fakemodel.Factory(fakemodel.Lease(2, 1)), exOpts(4))
	mustPass(t, r)
	if len(r.Violations) != 1 || r.Violations[0].Length != 4 || r.Violations[0].Trace[1].Type != twinrt.EventCrash {
		t.Fatalf("lease: %+v", r.Violations)
	}
}

func TestExhaustiveComplete1200(t *testing.T) {
	for _, workers := range []int{1, 8} {
		r := Run(fakemodel.Factory(fakemodel.Grid()), exOpts(workers))
		mustPass(t, r)
		if !*r.Complete || r.Stats.StatesChecked != 1200 || r.Result != ResultPass || r.StopReason != "" {
			t.Fatalf("workers %d: complete %v states %d result %s stop %q", workers, *r.Complete, r.Stats.StatesChecked, r.Result, r.StopReason)
		}
		if r.Coverage.Invariants["InRange"].Checked != 1200 || r.Coverage.Actions["IncX"].Fired != 1200 {
			t.Fatalf("coverage %+v", r.Coverage)
		}
	}
}

func TestExhaustiveDepthAndMaxStates(t *testing.T) {
	o := exOpts(4)
	o.Depth = 2 // levels: 1 + 2 + 3 states
	r := Run(fakemodel.Factory(fakemodel.Grid()), o)
	mustPass(t, r)
	if !*r.Complete || r.Stats.StatesChecked != 6 || r.Stats.LevelsCompleted != 2 {
		t.Fatalf("depth 2: complete %v states %d levels %d", *r.Complete, r.Stats.StatesChecked, r.Stats.LevelsCompleted)
	}
	o = exOpts(4)
	o.MaxStates = 500
	r = Run(fakemodel.Factory(fakemodel.Grid()), o)
	mustPass(t, r)
	if *r.Complete || r.Stats.StatesChecked != 500 || r.Result != ResultIncomplete || r.StopReason != StopMaxStates {
		t.Fatalf("max-states: complete %v states %d result %s stop %q", *r.Complete, r.Stats.StatesChecked, r.Result, r.StopReason)
	}
}

func TestExhaustiveHashCollisions(t *testing.T) {
	for name, h := range map[string]func([]byte) twinrt.Hash{
		"constant":   func([]byte) twinrt.Hash { return twinrt.Hash{} },
		"first-byte": func(b []byte) twinrt.Hash { return twinrt.Hash{Lo: uint64(b[0])} },
	} {
		o := exOpts(4)
		o.hooks = &hooks{hash: h}
		r := Run(fakemodel.Factory(fakemodel.Grid()), o)
		mustPass(t, r)
		if !*r.Complete || r.Stats.StatesChecked != 1200 {
			t.Fatalf("%s: complete %v states %d", name, *r.Complete, r.Stats.StatesChecked)
		}
	}
}

func TestVisitedTruncate(t *testing.T) {
	v := newVisited()
	h := twinrt.Hash{Lo: 1}
	v.add(h, []byte{0}, -1, twinrt.Event{})
	v.add(h, []byte{1}, 0, twinrt.Event{})
	v.add(twinrt.Hash{Lo: 2}, []byte{2}, 1, twinrt.Event{})
	v.add(h, []byte{3}, 1, twinrt.Event{})
	v.truncate(2)
	if v.find(h, []byte{1}) != 1 || v.find(h, []byte{3}) != -1 || v.find(twinrt.Hash{Lo: 2}, []byte{2}) != -1 {
		t.Fatal("truncate left stale entries")
	}
	if id := v.add(h, []byte{3}, 1, twinrt.Event{}); id != 2 || v.find(h, []byte{3}) != 2 || v.find(h, []byte{0}) != 0 {
		t.Fatal("re-add after truncate")
	}
}

// wide has 4 levels; the last two have 1,024 states (4 batches), each with
// 32 successors carrying 512 padding bytes, so one batch emits ~4 MiB.
func wide() *fakemodel.Spec {
	s := fakemodel.FanOut(3, 32, 1024)
	s.Pad = 512
	return s
}

func TestExhaustiveQuota(t *testing.T) {
	ref := Run(fakemodel.Factory(wide()), exOpts(4))
	mustPass(t, ref)
	if ref.Stats.StatesChecked != 1+32+1024+1024 || !*ref.Complete {
		t.Fatalf("reference: states %d complete %v", ref.Stats.StatesChecked, *ref.Complete)
	}
	const cap1 = 1 << 20
	for _, workers := range []int{1, 4, 8} {
		stats := &hookStats{}
		waits := 0
		var mu sync.Mutex
		o := exOpts(workers)
		o.hooks = &hooks{
			quota: cap1,
			stats: stats,
			// The first batch of every level is delayed, so later batches fill
			// the quota while it runs; each batch alone exceeds the cap.
			beforeBatch: func(_, b int) {
				if b == 0 {
					time.Sleep(20 * time.Millisecond)
				}
			},
			quotaWait: func() { mu.Lock(); waits++; mu.Unlock() },
		}
		r := Run(fakemodel.Factory(wide()), o)
		mustPass(t, r)
		if canon(t, r) != canon(t, ref) {
			t.Fatalf("workers %d: capped run differs from uncapped", workers)
		}
		// Non-exempt reservations never exceed the cap.
		if stats.maxInflightQuota > cap1 {
			t.Fatalf("workers %d: in-flight %d bytes over cap %d", workers, stats.maxInflightQuota, cap1)
		}
		if workers > 1 && waits == 0 {
			t.Fatalf("workers %d: quota never blocked", workers)
		}
	}
}

func TestExhaustiveQuotaHighBranchingParent(t *testing.T) {
	// Each parent emits 300 padded successors (~230 KiB), reserved in
	// chunks; the capped run must equal the uncapped one.
	spec := func() *fakemodel.Spec { s := fakemodel.FanOut(2, 300, 600); s.Pad = 512; return s }
	ref := Run(fakemodel.Factory(spec()), exOpts(4))
	mustPass(t, ref)
	stats := &hookStats{}
	o := exOpts(4)
	o.hooks = &hooks{quota: 1 << 20, stats: stats}
	r := Run(fakemodel.Factory(spec()), o)
	mustPass(t, r)
	if canon(t, r) != canon(t, ref) {
		t.Fatal("capped run differs from uncapped")
	}
	if stats.maxInflightQuota > 1<<20 {
		t.Fatalf("in-flight %d bytes over cap", stats.maxInflightQuota)
	}
}

func TestExhaustiveQuotaWaitCancellable(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var once sync.Once
	cancelledAt := make(chan time.Time, 1)
	o := exOpts(4)
	o.hooks = &hooks{
		quota: 1 << 20,
		beforeBatch: func(_, b int) {
			if b == 0 {
				time.Sleep(200 * time.Millisecond) // keep the next batch busy
			}
		},
		quotaWait: func() {
			once.Do(func() {
				cancelledAt <- time.Now()
				go cancel()
			})
		},
	}
	r := RunContext(ctx, fakemodel.Factory(wide()), o)
	end := time.Now()
	select {
	case at := <-cancelledAt:
		if d := end.Sub(at); d > time.Second {
			t.Fatalf("returned %s after cancel", d)
		}
	default:
		t.Fatal("quota never blocked")
	}
	if r.StopReason != StopTimeout || *r.Complete || r.Result != ResultIncomplete {
		t.Fatalf("stop %q complete %v result %s", r.StopReason, *r.Complete, r.Result)
	}
}

// highFanOut: 300 successors per state, levels of 300, 600, 600 states.
func highFanOut() *fakemodel.Spec { return fakemodel.FanOut(3, 300, 600) }

func TestExhaustiveHighFanOut(t *testing.T) {
	var want string
	for _, workers := range []int{1, 4, 8} {
		stats := &hookStats{}
		o := exOpts(workers)
		o.MaxStates = 1000 // cut inside level 3
		o.hooks = &hooks{stats: stats}
		r := Run(fakemodel.Factory(highFanOut()), o)
		mustPass(t, r)
		if r.StopReason != StopMaxStates || r.Stats.StatesChecked != 1000 {
			t.Fatalf("workers %d: stop %q states %d", workers, r.StopReason, r.Stats.StatesChecked)
		}
		if bound := int64(workers * batchesPerWorker * batchSize * 300); stats.maxBufferedSuccs > bound {
			t.Fatalf("workers %d: buffered %d successors, bound %d", workers, stats.maxBufferedSuccs, bound)
		}
		if got := canon(t, r); want == "" {
			want = got
		} else if got != want {
			t.Fatalf("workers %d: report differs", workers)
		}
	}
}

func TestExhaustiveDeadlineDuringLevel(t *testing.T) {
	spec := highFanOut()
	spec.ApplyLoops = 20000 // slow, abortable Apply
	o := exOpts(4)
	o.Timeout = 300 * time.Millisecond
	start := time.Now()
	r := Run(fakemodel.Factory(spec), o)
	if el := time.Since(start); el > o.Timeout+time.Second {
		t.Fatalf("took %s", el)
	}
	mustPass(t, r)
	if r.StopReason != StopTimeout || *r.Complete || r.Result != ResultIncomplete {
		t.Fatalf("stop %q complete %v result %s", r.StopReason, *r.Complete, r.Result)
	}
	t.Logf("levels completed %d, states %d", r.Stats.LevelsCompleted, r.Stats.StatesChecked)
	// Only completed levels are reported: the same as a run bounded to
	// that depth.
	o2 := exOpts(4)
	o2.Depth = r.Stats.LevelsCompleted
	r2 := Run(fakemodel.Factory(highFanOut()), o2)
	if r.Stats.StatesChecked != r2.Stats.StatesChecked || r.Coverage.Actions["Pick"] != r2.Coverage.Actions["Pick"] {
		t.Fatalf("levels %d: states %d vs %d, coverage %+v vs %+v", r.Stats.LevelsCompleted, r.Stats.StatesChecked, r2.Stats.StatesChecked, r.Coverage.Actions, r2.Coverage.Actions)
	}
}

func TestExhaustiveDeadlineDuringFinalCommit(t *testing.T) {
	// The deadline expires while the committer handles the last batch of
	// level 2; no worker sees it, but the level must still be discarded.
	o := exOpts(2)
	o.Timeout = 100 * time.Millisecond
	o.hooks = &hooks{afterCommit: func(level, _ int) {
		if level == 2 {
			time.Sleep(200 * time.Millisecond)
		}
	}}
	r := Run(fakemodel.Factory(fakemodel.Grid()), o)
	mustPass(t, r)
	if r.StopReason != StopTimeout || r.Stats.LevelsCompleted != 2 || r.Stats.StatesChecked != 6 {
		t.Fatalf("stop %q levels %d states %d", r.StopReason, r.Stats.LevelsCompleted, r.Stats.StatesChecked)
	}
}

func TestExhaustiveCoverageAtMaxStatesCut(t *testing.T) {
	// The root has IncX and IncY enabled; the cut lands on IncY's state.
	o := exOpts(1)
	o.MaxStates = 2
	r := Run(fakemodel.Factory(fakemodel.Grid()), o)
	mustPass(t, r)
	a := r.Coverage.Actions
	if a["IncX"] != (Count{Enabled: 1, Fired: 1}) || a["IncY"] != (Count{Enabled: 1, Fired: 0}) {
		t.Fatalf("coverage %+v", a)
	}
}
