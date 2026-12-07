package explore

import (
	"bytes"
	"testing"
	"time"

	"github.com/dshills/faultline/twinrt/internal/fakemodel"
)

const abortTimeout = 200 * time.Millisecond

func checkStopsInTime(t *testing.T, name string, spec *fakemodel.Spec, mode Mode, workers int) Report {
	t.Helper()
	o := opts(mode, workers)
	o.Runs, o.StopAfter, o.Timeout = 1000000, 0, abortTimeout
	start := time.Now()
	r := Run(fakemodel.Factory(spec), o)
	if el := time.Since(start); el > abortTimeout+time.Second {
		t.Fatalf("%s/%s: stopped after %s, want <= %s", name, mode, el, abortTimeout+time.Second)
	}
	mustPass(t, r)
	if r.StopReason != StopTimeout {
		t.Fatalf("%s/%s: stop %q", name, mode, r.StopReason)
	}
	return r
}

func TestAbortLongEnabled(t *testing.T) {
	// One Enabled call enumerates 10^7 bindings at ~1 ns x 300 each: about
	// 3 s without cancellation.
	spec := fakemodel.Counter(5, -1, true)
	spec.EnabledBindings, spec.BindingWork = 10_000_000, 300
	for _, mode := range []Mode{ModeSwarm, ModeExhaustive} {
		r := checkStopsInTime(t, "enabled", spec, mode, 2)
		if r.Stats.RunsCompleted != 0 || len(r.Violations) != 0 {
			t.Fatalf("%s: interrupted work reported: %+v", mode, r.Stats)
		}
	}
}

func TestAbortLongApply(t *testing.T) {
	// One Apply runs a 3x10^9-iteration loop: seconds without cancellation.
	spec := fakemodel.Counter(5, -1, true)
	spec.ApplyLoops = 3_000_000_000
	for _, mode := range []Mode{ModeRandom, ModeExhaustive} {
		r := checkStopsInTime(t, "apply", spec, mode, 2)
		if r.Stats.RunsCompleted != 0 || r.Stats.LevelsCompleted != 0 {
			t.Fatalf("%s: interrupted work reported: %+v", mode, r.Stats)
		}
	}
}

func TestConcurrentAbortRace(t *testing.T) {
	// Eight workers abort together (run under -race). States produced before
	// the abort must keep their encoding: Apply never mutates its input.
	spec := fakemodel.Lease(2, 1)
	spec.ApplyLoops = 200_000
	spec.Record = true
	f := &trackingFactory{spec: spec}
	o := opts(ModeSwarm, 8)
	o.Runs, o.StopAfter, o.Timeout = 1000000, 0, abortTimeout
	r := Run(f.New, o)
	mustPass(t, r)
	if r.StopReason != StopTimeout {
		t.Fatalf("stop %q", r.StopReason)
	}
	if len(f.models) != 9 {
		t.Fatalf("factory called %d times, want workers+1", len(f.models))
	}
	n := 0
	for _, m := range f.models {
		for _, rec := range m.Recorded() {
			n++
			if !bytes.Equal(m.Encode(rec.State), rec.Enc) {
				t.Fatal("state encoding changed after abort")
			}
		}
	}
	if n == 0 {
		t.Fatal("no states recorded")
	}
}
