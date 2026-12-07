package explore

import (
	"testing"

	"github.com/dshills/faultline/twinrt"
	"github.com/dshills/faultline/twinrt/internal/fakemodel"
)

func testWorker(t *testing.T, spec *fakemodel.Spec, faults []string) *worker {
	t.Helper()
	base, err := baseMask(faults)
	if err != nil {
		t.Fatal(err)
	}
	m := fakemodel.New(spec)
	schema := m.Describe()
	e := &explorer{opts: opts(ModeSwarm, 1), newModel: fakemodel.Factory(spec), schema: &schema, base: base, actIdx: map[string]int{}}
	for i, a := range schema.Actions {
		e.actIdx[a.Name] = i
	}
	return e.newWorker()
}

func leaseEvent(typ twinrt.EventType, action string) twinrt.Event {
	return twinrt.Event{Type: typ, Action: action, Instance: twinrt.InstanceRef{Actor: "node"}, Cut: 1}
}

func TestMaskingRules(t *testing.T) {
	w := testWorker(t, fakemodel.Lease(2, 1), nil)
	acquire, release := 0, 1
	partial := leaseEvent(twinrt.EventPartial, "Acquire")
	restart := leaseEvent(twinrt.EventRestart, "")
	crash := leaseEvent(twinrt.EventCrash, "")
	act := leaseEvent(twinrt.EventAction, "Acquire")

	sm := swarmMask{active: true, actions: []bool{true, true, true}}
	for i := range sm.faults {
		sm.faults[i] = true
	}
	if !w.allowed(&partial, &sm) || !w.allowed(&act, &sm) {
		t.Fatal("unmasked events must be allowed")
	}
	// Masking an action masks it and its partial faults.
	sm.actions[acquire] = false
	if w.allowed(&act, &sm) || w.allowed(&partial, &sm) {
		t.Fatal("masked action or its partial allowed")
	}
	sm.actions[acquire] = true
	sm.actions[release] = false
	if !w.allowed(&partial, &sm) {
		t.Fatal("partial of an unmasked action must stay allowed")
	}
	// Masking partial_write masks all partial faults.
	sm.faults[faultIndex(twinrt.EventPartial)] = false
	if w.allowed(&partial, &sm) {
		t.Fatal("partial allowed with partial_write masked")
	}
	// restart is never masked: drawMask always keeps it.
	r := twinrt.NewRand(1)
	for i := 0; i < 200; i++ {
		drawMask(r, 3, &sm)
		if !sm.faults[restartIndex] || !w.allowed(&restart, &sm) {
			t.Fatal("restart masked")
		}
	}
	sm.faults = [numFaultKinds]bool{}
	sm.faults[restartIndex] = true
	if w.allowed(&crash, &sm) || !w.allowed(&restart, &sm) {
		t.Fatal("fault mask not applied")
	}
}

func TestMaskRedraw(t *testing.T) {
	// Only A is enabled initially, so a mask that drops A must be redrawn;
	// after 8 redraws the run goes unmasked.
	w := testWorker(t, chain(), nil)
	m := fakemodel.New(chain())
	evs := m.Enabled(m.Init(), twinrt.Mask{})
	unmasked := 0
	for i := 0; i < 20000; i++ {
		r := twinrt.ForRun(9, i)
		var sm swarmMask
		w.chooseMask(r, evs, &sm)
		if !sm.active {
			unmasked++
			continue
		}
		if !sm.actions[0] {
			t.Fatalf("run %d: mask leaves the initial enabled set empty", i)
		}
	}
	// P(9 consecutive draws drop A) = 2^-9: about 39 of 20000.
	if unmasked < 10 || unmasked > 90 {
		t.Fatalf("unmasked runs %d, want about 39", unmasked)
	}
	// An empty initial enabled set gets no mask.
	var sm swarmMask
	w.chooseMask(twinrt.NewRand(1), nil, &sm)
	if sm.active {
		t.Fatal("mask drawn for an empty enabled set")
	}
}

func TestFaultRate(t *testing.T) {
	// A counter with Inc and Dec always has an action enabled; its single
	// instance may crash once (no partials: atomic actions).
	spec := fakemodel.Counter(4, -1, false)
	spec.Actions = append(spec.Actions, fakemodel.Action{
		Name: "Dec", Actor: "c", Atomic: true,
		Guard: func(s *fakemodel.State, _ int, _ int64) (bool, string) { return s.V[0] > 0, "" },
		Effect: func(s *fakemodel.State, _ int, _ int64) fakemodel.Result {
			return fakemodel.Result{Writes: []fakemodel.Write{{Var: 0, Val: s.V[0] - 1}}}
		},
	})
	spec.CrashActors, spec.CrashBudget = []string{"c"}, 1

	o := opts(ModeRandom, 2)
	o.Runs, o.StopAfter, o.FaultRate = 400, 0, 0
	r := Run(fakemodel.Factory(spec), o)
	mustPass(t, r)
	if c := r.Coverage.Faults["crash"]; c.Fired != 0 || c.Enabled == 0 {
		t.Fatalf("rate 0: crash %+v", c)
	}
	// Rate 1: whenever a fault is enabled it is chosen, so every run starts
	// with crash, then restart (the only enabled event), then actions.
	o.FaultRate = 1
	r = Run(fakemodel.Factory(spec), o)
	mustPass(t, r)
	if r.Coverage.Faults["crash"].Fired != 400 || r.Coverage.Faults["restart"].Fired != 400 {
		t.Fatalf("rate 1: %+v", r.Coverage)
	}
	// Only the fault class is enabled after the crash, whatever the rate, so
	// restart follows every crash that is not at the depth limit.
	o.FaultRate = 0.5
	r = Run(fakemodel.Factory(spec), o)
	mustPass(t, r)
	if c := r.Coverage.Faults; c["restart"].Fired > c["crash"].Fired || c["restart"].Fired < c["crash"].Fired-20 || c["crash"].Fired == 0 {
		t.Fatalf("rate 0.5: %+v", c)
	}
}

func TestFaultBudgets(t *testing.T) {
	for _, budget := range []int{0, 1, 3} {
		o := opts(ModeRandom, 4)
		o.Runs, o.StopAfter, o.FaultRate, o.Depth = 600, 0, 0.6, 30
		r := Run(fakemodel.Factory(fakemodel.Lease(budget, 1)), o)
		mustPass(t, r)
		c := r.Coverage.Faults
		used := c["crash"].Fired + c["partial"].Fired
		if used > int64(budget*o.Runs) || c["global_crash"].Fired > int64(o.Runs) {
			t.Fatalf("budget %d: crash+partial %d global %d over %d runs", budget, used, c["global_crash"].Fired, o.Runs)
		}
		if budget == 0 && used != 0 {
			t.Fatalf("budget 0 but %d crash events", used)
		}
		if budget > 0 && (c["crash"].Fired == 0 || c["partial"].Fired == 0) {
			t.Fatalf("budget %d: crash/partial never fired: %+v", budget, c)
		}
	}
}

func TestRestartWithoutBudget(t *testing.T) {
	// The only crash spends the budget; restart must still be enabled.
	// OnRestart records restarts that happen with no budget left.
	spec := fakemodel.Counter(3, -1, true)
	spec.Init = []int64{0, 0}
	spec.CrashActors, spec.CrashBudget = []string{"c"}, 1
	spec.OnRestart = func(s *fakemodel.State, _ int) []fakemodel.Write {
		if s.CrashLeft == 0 {
			return []fakemodel.Write{{Var: 1, Val: 1}}
		}
		return nil
	}
	spec.Invariants = append(spec.Invariants, fakemodel.Invariant{Name: "NoRestartWithoutBudget", Check: func(s *fakemodel.State) bool { return s.V[1] == 0 }})
	for _, mode := range []Mode{ModeRandom, ModeExhaustive} {
		r := Run(fakemodel.Factory(spec), opts(mode, 2))
		mustPass(t, r)
		if len(r.Violations) != 1 || r.Violations[0].Invariant != "NoRestartWithoutBudget" {
			t.Fatalf("%s: %+v", mode, r.Violations)
		}
		tr := r.Violations[0].Trace
		if tr[len(tr)-1].Type != twinrt.EventRestart {
			t.Fatalf("%s: trace %v", mode, tr)
		}
	}
}

func TestFaultsOverride(t *testing.T) {
	o := opts(ModeRandom, 4)
	o.Runs, o.StopAfter, o.FaultRate = 500, 0, 0.5
	o.Faults = []string{FaultCrash}
	r := Run(fakemodel.Factory(fakemodel.Lease(2, 1)), o)
	mustPass(t, r)
	c := r.Coverage.Faults
	if c["crash"].Fired == 0 || c["restart"].Fired == 0 || c["partial"].Enabled != 0 || c["global_crash"].Enabled != 0 {
		t.Fatalf("crash only: %+v", c)
	}
	for _, none := range [][]string{{}, {"none"}} {
		o.Faults = none
		r = Run(fakemodel.Factory(fakemodel.Queue(4, 2)), o)
		mustPass(t, r)
		for k, v := range r.Coverage.Faults {
			if v.Enabled != 0 {
				t.Fatalf("faults %v: %s enabled %d", none, k, v.Enabled)
			}
		}
		if len(r.Violations) != 0 {
			t.Fatalf("faults %v: queue without faults violated: %+v", none, r.Violations)
		}
	}
	o.Faults = []string{FaultDuplicate}
	r = Run(fakemodel.Factory(fakemodel.Queue(4, 2)), o)
	mustPass(t, r)
	if c := r.Coverage.Faults; c["duplicate"].Fired == 0 || c["drop"].Enabled != 0 || c["reorder"].Enabled != 0 {
		t.Fatalf("duplicate only: %+v", c)
	}
	if len(r.Violations) != 1 || r.Violations[0].Invariant != "InOrder" {
		t.Fatalf("duplicate should break InOrder: %+v", r.Violations)
	}
	// The mask passed to the model encodes the selection.
	fs, _ := baseMask([]string{FaultPartialWrite})
	m := fs.mask()
	if !m.FaultOn(twinrt.EventPartial) || m.FaultOn(twinrt.EventCrash) || !m.FaultOn(twinrt.EventRestart) {
		t.Fatalf("mask %+v", m)
	}
	if all, _ := baseMask(nil); all.mask().Faults != nil {
		t.Fatal("nil selection must pass an all-enabled mask")
	}
}

func TestCoverageCountsAndUnreached(t *testing.T) {
	spec := fakemodel.Lease(0, 0) // no faults: Expire is unreachable
	o := opts(ModeRandom, 2)
	o.Runs, o.Depth, o.StopAfter = 50, 4, 0
	r := Run(fakemodel.Factory(spec), o)
	mustPass(t, r)
	cov := r.Coverage
	// Each run: Acquire#0/#1 enabled at step 0 (2 events), then Release by
	// the holder; the four steps alternate Acquire (2 enabled) and Release (1).
	if cov.Actions["Acquire"].Enabled != 50*4 || cov.Actions["Acquire"].Fired != 50*2 || cov.Actions["Release"].Enabled != 50*2 {
		t.Fatalf("coverage %+v", cov.Actions)
	}
	if len(cov.Unreached) != 1 || cov.Unreached[0] != "Expire" || len(r.Warnings) != 1 {
		t.Fatalf("unreached %v warnings %v", cov.Unreached, r.Warnings)
	}
	if cov.Invariants["MutualExclusion"].Checked != r.Stats.StatesChecked || r.Stats.StatesChecked != 50*5 {
		t.Fatalf("checked %d states %d", cov.Invariants["MutualExclusion"].Checked, r.Stats.StatesChecked)
	}
}
