package shrink

import (
	"errors"
	"testing"

	"github.com/dshills/faultline/twinrt"
)

// bigIncOracle reproduces when the candidate contains an Inc with by >= 2;
// the reproducing prefix ends at the first such event.
func bigIncOracle(calls *int) Oracle {
	return func(es []twinrt.Event) (int, bool, error) {
		*calls++
		for i, e := range es {
			if e.Action == "Inc" && e.Params["by"].AsInt() >= 2 {
				return i + 1, true, nil
			}
		}
		return 0, false, nil
	}
}

func TestShrinkWithOracle(t *testing.T) {
	calls := 0
	// Twin replay would reject this trace (no violation named), so the
	// oracle alone must decide.
	in := twinrt.Trace{TraceVersion: twinrt.TraceVersion, Kind: twinrt.TraceDivergence, Path: "x",
		Events: []twinrt.Event{noop(1), inc(2, 1), inc(2, 3), noop(0), inc(1, 1)}}
	r, err := Shrink(incModel{}, in, Options{Oracle: bigIncOracle(&calls)})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Minimal || r.OriginalLen != 5 || r.ShrunkLen != 1 || r.Replays != calls {
		t.Fatalf("result %+v (calls %d)", r, calls)
	}
	e := r.Trace.Events[0]
	if e.Action != "Inc" || e.Params["by"].AsInt() != 2 || e.Instance.Index != 0 {
		t.Fatalf("shrunk to %v", r.Trace.Events)
	}
	if r.Trace.Kind != twinrt.TraceDivergence || r.Trace.Path != "x" {
		t.Fatalf("trace metadata lost: %+v", r.Trace)
	}
}

func TestShrinkOracleNotReproducing(t *testing.T) {
	calls := 0
	_, err := Shrink(incModel{}, tr(noop(0), inc(0, 1)), Options{Oracle: bigIncOracle(&calls)})
	if !errors.Is(err, ErrNotReproducing) {
		t.Fatalf("err %v", err)
	}
}

func TestShrinkOracleError(t *testing.T) {
	boom := errors.New("adapter died")
	n := 0
	oracle := func(es []twinrt.Event) (int, bool, error) {
		n++
		if n == 3 {
			return 0, false, boom
		}
		return len(es), len(es) > 0, nil
	}
	_, err := Shrink(incModel{}, tr(noop(0), noop(1), noop(2), noop(0)), Options{Oracle: oracle})
	if !errors.Is(err, boom) || n != 3 {
		t.Fatalf("err %v after %d calls", err, n)
	}
}
