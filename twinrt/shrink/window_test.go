package shrink

import (
	"testing"

	"github.com/dshills/faultline/twinrt"
	"github.com/dshills/faultline/twinrt/internal/fakemodel"
)

// gateSpec: Bump (x++) is enabled only while the gate is closed; Open and
// Close toggle it. NoTwoBumps fails at x == 2. In Bump, Open, Close, Bump
// no single event can be removed (Open alone disables Close; Close alone
// leaves the gate open, disabling the second Bump), and no ddmin chunk is
// the Open/Close pair, so only block removal reaches Bump, Bump.
func gateSpec() *fakemodel.Spec {
	act := func(name string, guard func(s *fakemodel.State) bool, eff func(s *fakemodel.State) []fakemodel.Write) fakemodel.Action {
		return fakemodel.Action{Name: name, Actor: "c", Atomic: true,
			Guard:  func(s *fakemodel.State, _ int, _ int64) (bool, string) { return guard(s), "" },
			Effect: func(s *fakemodel.State, _ int, _ int64) fakemodel.Result { return fakemodel.Result{Writes: eff(s)} },
		}
	}
	return &fakemodel.Spec{
		Name:   "gate",
		Actors: []twinrt.ActorSchema{{Name: "c", Count: 1}},
		Init:   []int64{0, 0}, // open, x
		Actions: []fakemodel.Action{
			act("Bump", func(s *fakemodel.State) bool { return s.V[0] == 0 }, func(s *fakemodel.State) []fakemodel.Write {
				return []fakemodel.Write{{Var: 1, Val: s.V[1] + 1}}
			}),
			act("Open", func(s *fakemodel.State) bool { return s.V[0] == 0 }, func(*fakemodel.State) []fakemodel.Write {
				return []fakemodel.Write{{Var: 0, Val: 1}}
			}),
			act("Close", func(s *fakemodel.State) bool { return s.V[0] == 1 }, func(*fakemodel.State) []fakemodel.Write {
				return []fakemodel.Write{{Var: 0, Val: 0}}
			}),
		},
		Invariants: []fakemodel.Invariant{{Name: "NoTwoBumps", Check: func(s *fakemodel.State) bool { return s.V[1] < 2 }}},
		Terminal:   func(*fakemodel.State) (bool, string) { return true, "" },
	}
}

func TestShrinkRemovesContiguousBlocks(t *testing.T) {
	ev := func(a string) twinrt.Event {
		return twinrt.Event{Type: twinrt.EventAction, Instance: twinrt.InstanceRef{Actor: "c"}, Action: a}
	}
	m := fakemodel.New(gateSpec())
	in := twinrt.Trace{Violation: "NoTwoBumps", Events: []twinrt.Event{ev("Bump"), ev("Open"), ev("Close"), ev("Bump")}}
	r, err := Shrink(m, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.ShrunkLen != 2 || !r.Minimal || r.Trace.Events[0].Action != "Bump" || r.Trace.Events[1].Action != "Bump" {
		t.Fatalf("got %d events %v (minimal %v), want Bump, Bump", r.ShrunkLen, r.Trace.Events, r.Minimal)
	}
}
