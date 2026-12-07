package shrink

import (
	"fmt"
	"testing"

	"github.com/dshills/faultline/twinrt"
)

// incModel: actor w with 3 instances. Inc(by int[1..3]) adds by to a global
// x (guard x+by <= 9); Noop does nothing; Crash/Partial faults of Inc are
// modelled: a partial Inc with cut 1 applies the add then crashes. The
// invariant "Small" requires x < 3.
type incModel struct{}

var (
	xT  = twinrt.IntType(0, 9)
	byT = twinrt.IntType(1, 3)
)

type st struct {
	x  int64
	up [3]bool
}

func (incModel) Name() string       { return "inc" }
func (incModel) Init() twinrt.State { return st{up: [3]bool{true, true, true}} }
func (incModel) Enabled(s twinrt.State, _ twinrt.Mask) []twinrt.Event {
	S := s.(st)
	var out []twinrt.Event
	for i := 0; i < 3; i++ {
		if !S.up[i] {
			continue
		}
		in := twinrt.InstanceRef{Actor: "w", Index: i}
		for by := int64(1); by <= 3; by++ {
			if S.x+by <= 9 {
				out = append(out, twinrt.Event{Type: twinrt.EventAction, Instance: in, Action: "Inc",
					Params: map[string]twinrt.Value{"by": twinrt.Int(byT, by)}})
			}
		}
		out = append(out, twinrt.Event{Type: twinrt.EventAction, Instance: in, Action: "Noop"})
	}
	for i := 0; i < 3; i++ {
		in := twinrt.InstanceRef{Actor: "w", Index: i}
		if S.up[i] {
			out = append(out, twinrt.Event{Type: twinrt.EventCrash, Instance: in})
			for by := int64(1); by <= 3; by++ {
				if S.x+by <= 9 {
					out = append(out, twinrt.Event{Type: twinrt.EventPartial, Instance: in, Action: "Inc",
						Params: map[string]twinrt.Value{"by": twinrt.Int(byT, by)}, Cut: 1})
				}
			}
		} else {
			out = append(out, twinrt.Event{Type: twinrt.EventRestart, Instance: in})
		}
	}
	return out
}
func (incModel) Apply(s twinrt.State, e twinrt.Event) ([]twinrt.Outcome, error) {
	S := s.(st)
	switch e.Type {
	case twinrt.EventCrash:
		S.up[e.Instance.Index] = false
	case twinrt.EventRestart:
		S.up[e.Instance.Index] = true
	case twinrt.EventPartial:
		S.x += e.Params["by"].AsInt()
		S.up[e.Instance.Index] = false
	default:
		if e.Action == "Inc" {
			S.x += e.Params["by"].AsInt()
		}
	}
	return []twinrt.Outcome{{State: S}}, nil
}
func (incModel) Invariants(s twinrt.State) []twinrt.Violation {
	if s.(st).x >= 3 {
		return []twinrt.Violation{{Name: "Small", Kind: twinrt.ViolationInvariant}}
	}
	return nil
}
func (incModel) Terminal(twinrt.State) (bool, *twinrt.ModelError) { return true, nil }
func (incModel) Observe(s twinrt.State) twinrt.Observation {
	return twinrt.Observation{"x": twinrt.Int(xT, s.(st).x)}
}
func (incModel) Encode(s twinrt.State) []byte { return []byte(fmt.Sprint(s)) }
func (incModel) Describe() twinrt.Schema {
	return twinrt.Schema{Name: "inc", Actors: []twinrt.ActorSchema{{Name: "w", Count: 3}},
		Actions: []twinrt.ActionSchema{
			{Name: "Inc", Actor: "w", Params: []twinrt.FieldRef{{Name: "by", Type: *byT}}},
			{Name: "Noop", Actor: "w"},
		}}
}

func inc(i int, by int64) twinrt.Event {
	return twinrt.Event{Type: twinrt.EventAction, Instance: twinrt.InstanceRef{Actor: "w", Index: i}, Action: "Inc",
		Params: map[string]twinrt.Value{"by": twinrt.Int(byT, by)}}
}

func noop(i int) twinrt.Event {
	return twinrt.Event{Type: twinrt.EventAction, Instance: twinrt.InstanceRef{Actor: "w", Index: i}, Action: "Noop"}
}

func tr(es ...twinrt.Event) twinrt.Trace {
	return twinrt.Trace{TraceVersion: twinrt.TraceVersion, Kind: twinrt.TraceCounterexample, Violation: "Small", Events: es}
}

// assertOneMinimal checks every single-event deletion fails (§16.1).
func assertOneMinimal(t *testing.T, m twinrt.Model, r Result) {
	t.Helper()
	es := r.Trace.Events
	for i := range es {
		cand := r.Trace
		cand.Events = without(es, i)
		rr, err := twinrt.Replay(m, cand, twinrt.ReplayOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if rr.Valid && rr.Reproduced {
			t.Fatalf("deleting event %d still reproduces: %v", i, es)
		}
	}
}

func TestShrinkDeletesNoiseAndRenames(t *testing.T) {
	in := tr(noop(2), inc(2, 1), noop(1), inc(1, 1), noop(0), inc(2, 1))
	r, err := Shrink(incModel{}, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Minimal || r.ShrunkLen != 3 || r.OriginalLen != 6 {
		t.Fatalf("result %+v", r)
	}
	// Relabeling is a permutation: instances appear in order 0, 1, ...
	next := 0
	seen := map[int]bool{}
	for _, e := range r.Trace.Events {
		if !seen[e.Instance.Index] {
			if e.Instance.Index != next {
				t.Fatalf("instances not renamed to lowest first: %v", r.Trace.Events)
			}
			seen[e.Instance.Index] = true
			next++
		}
	}
	assertOneMinimal(t, incModel{}, r)
}

func TestShrinkParamsAndPartial(t *testing.T) {
	// One partial Inc(3) with cut 1 already reproduces; a plain crash does
	// not, so the partial stays; its param 3 is already the only value
	// that reproduces alone.
	p := twinrt.Event{Type: twinrt.EventPartial, Instance: twinrt.InstanceRef{Actor: "w", Index: 1}, Action: "Inc",
		Params: map[string]twinrt.Value{"by": twinrt.Int(byT, 3)}, Cut: 1}
	r, err := Shrink(incModel{}, tr(noop(0), p), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.ShrunkLen != 1 || r.Trace.Events[0].Type != twinrt.EventPartial || r.Trace.Events[0].Instance.Index != 0 {
		t.Fatalf("got %v", r.Trace.Events)
	}
	// Inc(2), Inc(3): param simplification lowers the first to 1? No: 1+3
	// still reproduces, and ddmin removes it entirely.
	r, err = Shrink(incModel{}, tr(inc(0, 2), inc(0, 3)), Options{})
	if err != nil || r.ShrunkLen != 1 {
		t.Fatalf("%v %v", r.Trace.Events, err)
	}
}

func TestShrinkTruncatesAfterFailure(t *testing.T) {
	// The failure is observed after the first event; truncation (§9 step
	// 5) cuts the trailing event.
	r, err := Shrink(incModel{}, tr(inc(0, 3), noop(0)), Options{})
	if err != nil || r.ShrunkLen != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := Shrink(incModel{}, tr(noop(0)), Options{}); err == nil {
		t.Fatal("non-reproducing input accepted")
	}
}

func TestShrinkBudget(t *testing.T) {
	in := tr(noop(2), inc(2, 1), noop(1), inc(1, 1), noop(0), inc(2, 1))
	r, err := Shrink(incModel{}, in, Options{MaxReplays: 3})
	if err != nil {
		t.Fatal(err)
	}
	if r.Minimal || r.Replays > 3 {
		t.Fatalf("budget not respected: %+v", r)
	}
	rr, _ := twinrt.Replay(incModel{}, r.Trace, twinrt.ReplayOptions{})
	if !rr.Valid || !rr.Reproduced {
		t.Fatal("budget result does not reproduce")
	}
}

func TestShrinkExhaustiveSkipsDeletion(t *testing.T) {
	in := tr(noop(1), inc(1, 3))
	r, err := Shrink(incModel{}, in, Options{Exhaustive: true})
	if err != nil {
		t.Fatal(err)
	}
	if r.ShrunkLen != 2 {
		t.Fatalf("exhaustive mode deleted events: %v", r.Trace.Events)
	}
}

func TestSmallerSamplesLargeDomain(t *testing.T) {
	ty := twinrt.IntType(0, 1000)
	c := smaller(ty, twinrt.Int(ty, 1000))
	if len(c) > maxCandidatesPerValue || c[0].AsInt() != 0 || c[len(c)-1].AsInt() != 999 {
		t.Fatalf("candidates %v", c)
	}
	for i := 1; i < len(c); i++ {
		if twinrt.Compare(c[i-1], c[i]) >= 0 {
			t.Fatalf("not increasing at %d: %v", i, c)
		}
	}
}
