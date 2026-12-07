package twinrt

import (
	"fmt"
	"slices"
)

// ReplayOptions controls Replay.
type ReplayOptions struct {
	// Steps records per-step detail (diffs, and full states if Full).
	Steps bool
	// Full records the full inspected state after each step (needs the
	// model to implement Inspector).
	Full bool
	// Abort, if non-nil, is polled between events; when set Replay returns
	// ErrAborted.
	Abort *AbortFlag
}

// ReplayStep is the per-event detail recorded when ReplayOptions.Steps is
// set.
type ReplayStep struct {
	Event   Event
	Enabled bool
	Return  *Value
	Diff    []Change
	State   Observation // only with Full
}

// ReplayResult is the outcome of replaying a trace (§9 validity and
// reproduction).
type ReplayResult struct {
	// Valid is false if some event was not enabled at its position;
	// InvalidAt is then its index (otherwise -1).
	Valid     bool
	InvalidAt int
	// Applied is the number of events applied before replay stopped (at
	// the first violation, an invalid event, or the end of the trace).
	Applied int
	// Violations are the failures observed when replay stopped; empty if
	// the trace ran to completion with no failure.
	Violations []Violation
	// Reproduced reports that the trace ends in a violation named
	// Trace.Violation: replay stopped at a violation exactly at the last
	// event (or in the initial state for an empty trace) and one of the
	// observed names matches.
	Reproduced bool
	Steps      []ReplayStep
}

// Names returns the violation names observed.
func (r ReplayResult) Names() []string {
	out := make([]string, len(r.Violations))
	for i, v := range r.Violations {
		out[i] = v.Name
	}
	return out
}

// Replay re-executes trace t from m.Init() (§9). Every event must be in
// the model's enabled set (unmasked) at its position, compared with
// EventsEqual; the enabled-set copy of the event is what gets applied, so
// raw choices from a trace file are decoded by the model's own types.
//
// A trailing guard_error event is valid if computing the enabled set at the
// final state yields that same guard_error event; applying it (by the §12.1
// convention, Apply on a guard_error event re-evaluates the guard and
// returns its ModelError in Outcome.Err) gives the violation.
//
// Replay stops at the first state with a violation: an invariant failure
// (including the initial state), a model error or fail while applying, or
// after the last event a deadlock (no enabled event and terminal not true)
// or a model error in terminal.
func Replay(m Model, t Trace, opts ReplayOptions) (ReplayResult, error) {
	res := ReplayResult{Valid: true, InvalidAt: -1}
	insp, _ := m.(Inspector)
	schema := m.Describe()
	s := m.Init()
	var prev Observation
	if opts.Steps && insp != nil {
		prev = insp.Inspect(s)
	}
	if vs := m.Invariants(s); len(vs) > 0 {
		res.Violations = vs
		res.Reproduced = len(t.Events) == 0 && hasName(vs, t.Violation)
		return res, nil
	}
	for i, ev := range t.Events {
		if opts.Abort.IsSet() {
			return res, ErrAborted
		}
		enabled := m.Enabled(s, Mask{})
		match := -1
		for k := range enabled {
			if EventsEqual(&schema, enabled[k], ev) {
				match = k
				break
			}
		}
		if match < 0 {
			res.Valid, res.InvalidAt = false, i
			if opts.Steps {
				res.Steps = append(res.Steps, ReplayStep{Event: ev})
			}
			return res, nil
		}
		ev = enabled[match]
		outs, err := m.Apply(s, ev)
		if err != nil {
			return res, err
		}
		if len(outs) != 1 {
			// v1 models return exactly one outcome (§12.1); the trace format
			// has no field selecting among several.
			return res, fmt.Errorf("twinrt: Apply returned %d outcomes, want 1", len(outs))
		}
		o := outs[0]
		s = o.State
		res.Applied = i + 1
		if opts.Steps {
			st := ReplayStep{Event: ev, Enabled: true, Return: o.Return}
			if insp != nil {
				cur := insp.Inspect(s)
				st.Diff = Diff(prev, cur)
				if opts.Full {
					st.State = cur
				}
				prev = cur
			}
			res.Steps = append(res.Steps, st)
		}
		last := i == len(t.Events)-1
		var vs []Violation
		switch {
		case o.Err != nil:
			vs = []Violation{{Name: o.Err.ViolationName(), Kind: ViolationModelError, Detail: o.Err.Error()}}
		case o.Fail != nil:
			vs = []Violation{*o.Fail}
		default:
			vs = m.Invariants(s)
		}
		if len(vs) > 0 {
			res.Violations = vs
			res.Reproduced = last && hasName(vs, t.Violation)
			return res, nil
		}
	}
	// End of trace with no failure. As in the explorer (§8.6), terminal is
	// evaluated only when no event is enabled: a deadlock unless terminal
	// holds, or a model error raised by terminal.
	if len(m.Enabled(s, Mask{})) == 0 {
		term, merr := m.Terminal(s)
		switch {
		case merr != nil:
			res.Violations = []Violation{{Name: merr.ViolationName(), Kind: ViolationModelError, Detail: merr.Error()}}
		case !term:
			res.Violations = []Violation{{Name: "Deadlock", Kind: ViolationDeadlock}}
		}
	}
	res.Reproduced = len(res.Violations) > 0 && hasName(res.Violations, t.Violation)
	return res, nil
}

func hasName(vs []Violation, name string) bool {
	return name != "" && slices.ContainsFunc(vs, func(v Violation) bool { return v.Name == name })
}
