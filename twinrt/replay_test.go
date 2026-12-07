package twinrt

import (
	"errors"
	"testing"
)

// counterModel: one global x in [0..3]; action Inc(x < limit) adds 1;
// action Reset sets 0. Invariant "NotTwo": x != 2. Terminal when x == 3.
type counterModel struct {
	limit  int64
	failAt int64 // Inc executes fail when x == failAt (if > 0)
}

var counterT = IntType(0, 3)

func (counterModel) Name() string { return "counter" }
func (counterModel) Init() State  { return Int(counterT, 0) }
func (m counterModel) Enabled(s State, _ Mask) []Event {
	x := s.(Value).AsInt()
	var out []Event
	if x < m.limit {
		out = append(out, Event{Type: EventAction, Instance: InstanceRef{Actor: "c"}, Action: "Inc"})
	}
	if x > 0 {
		out = append(out, Event{Type: EventAction, Instance: InstanceRef{Actor: "c"}, Action: "Reset"})
	}
	return out
}
func (m counterModel) Apply(s State, e Event) ([]Outcome, error) {
	x := s.(Value).AsInt()
	if e.Action == "Reset" {
		return []Outcome{{State: Int(counterT, 0)}}, nil
	}
	if m.failAt > 0 && x == m.failAt {
		return []Outcome{{State: s, Fail: &Violation{Name: "Inc.fail", Kind: ViolationFail}}}, nil
	}
	return []Outcome{{State: Int(counterT, x+1)}}, nil
}
func (counterModel) Invariants(s State) []Violation {
	if s.(Value).AsInt() == 2 {
		return []Violation{{Name: "NotTwo", Kind: ViolationInvariant}}
	}
	return nil
}
func (counterModel) Terminal(s State) (bool, *ModelError) { return s.(Value).AsInt() == 3, nil }
func (counterModel) Observe(s State) Observation          { return Observation{"x": s.(Value)} }
func (m counterModel) Inspect(s State) Observation        { return m.Observe(s) }
func (counterModel) Encode(s State) []byte                { return EncodeValue(s.(Value)) }
func (counterModel) Describe() Schema {
	return Schema{Name: "counter", Actors: []ActorSchema{{Name: "c", Count: 1}},
		Actions: []ActionSchema{{Name: "Inc", Actor: "c"}, {Name: "Reset", Actor: "c"}}}
}

func ev(a string) Event {
	return Event{Type: EventAction, Instance: InstanceRef{Actor: "c"}, Action: a}
}

func ctrace(v string, es ...Event) Trace {
	return Trace{TraceVersion: TraceVersion, Kind: TraceCounterexample, Violation: v, Events: es}
}

func TestReplayReproduces(t *testing.T) {
	r, err := Replay(counterModel{limit: 3}, ctrace("NotTwo", ev("Inc"), ev("Inc")), ReplayOptions{Steps: true})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Valid || !r.Reproduced || r.Applied != 2 || len(r.Steps) != 2 {
		t.Fatalf("%+v", r)
	}
	if d := r.Steps[1].Diff; len(d) != 1 || d[0].Path != "x" || d[0].After.AsInt() != 2 {
		t.Fatalf("diff %+v", d)
	}
}

func TestReplayStopsAtFirstViolation(t *testing.T) {
	r, _ := Replay(counterModel{limit: 3}, ctrace("NotTwo", ev("Inc"), ev("Inc"), ev("Reset")), ReplayOptions{})
	if r.Reproduced || r.Applied != 2 || len(r.Violations) != 1 {
		t.Fatalf("violation not at last event must not reproduce: %+v", r)
	}
}

func TestReplayInvalidEvent(t *testing.T) {
	r, _ := Replay(counterModel{limit: 3}, ctrace("NotTwo", ev("Reset")), ReplayOptions{})
	if r.Valid || r.InvalidAt != 0 || r.Reproduced {
		t.Fatalf("%+v", r)
	}
}

func TestReplayDeadlockAndFail(t *testing.T) {
	r, _ := Replay(counterModel{limit: 1}, ctrace("Deadlock", ev("Inc"), ev("Reset")), ReplayOptions{})
	if r.Reproduced {
		t.Fatalf("not deadlocked at x=0: %+v", r)
	}
	// limit 0 => at x=0 nothing is enabled and terminal is false.
	r, _ = Replay(counterModel{limit: 0}, ctrace("Deadlock"), ReplayOptions{})
	if !r.Reproduced {
		t.Fatalf("deadlock: %+v", r)
	}
	r, _ = Replay(counterModel{limit: 3, failAt: 1}, ctrace("Inc.fail", ev("Inc"), ev("Inc")), ReplayOptions{})
	if !r.Reproduced || r.Applied != 2 {
		t.Fatalf("fail: %+v", r)
	}
}

func TestReplayAbort(t *testing.T) {
	var f AbortFlag
	f.Set()
	if _, err := Replay(counterModel{limit: 3}, ctrace("NotTwo", ev("Inc")), ReplayOptions{Abort: &f}); !errors.Is(err, ErrAborted) {
		t.Fatalf("err = %v", err)
	}
}
