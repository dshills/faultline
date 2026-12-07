package conform

import (
	"fmt"

	"github.com/dshills/faultline/twinrt"
	"github.com/dshills/faultline/twinrt/shrink"
)

// ReturnPath is the diff path of an action's return value (§12.4).
const ReturnPath = "$return"

// Diff returns the field-level differences between an expected (twin) and
// an actual (implementation) result, sorted by path. Return values appear
// under ReturnPath; a nil return value is absent.
func Diff(expRet *twinrt.Value, expObs twinrt.Observation, actRet *twinrt.Value, actObs twinrt.Observation) []DiffEntry {
	return diffResults(expRet, expObs, actRet, actObs)
}

func diffResults(expRet *twinrt.Value, expObs twinrt.Observation, actRet *twinrt.Value, actObs twinrt.Observation) []DiffEntry {
	changes := twinrt.Diff(withReturn(expObs, expRet), withReturn(actObs, actRet))
	if len(changes) == 0 {
		return nil
	}
	out := make([]DiffEntry, len(changes))
	for i, c := range changes {
		out[i] = DiffEntry{Path: c.Path, Expected: c.Before, Actual: c.After}
	}
	return out
}

func withReturn(obs twinrt.Observation, ret *twinrt.Value) twinrt.Observation {
	if ret == nil {
		return obs
	}
	out := make(twinrt.Observation, len(obs)+1)
	for k, v := range obs {
		out[k] = v
	}
	out[ReturnPath] = *ret
	return out
}

func hasPath(d []DiffEntry, path string) bool {
	for _, x := range d {
		if x.Path == path {
			return true
		}
	}
	return false
}

// divergence records a divergence found after events (whose last event
// is the diverging one) and shrinks it (§12.4). A step-zero divergence has
// no events and is reported with an empty trace, unshrunk.
func (e *engine) divergence(w where, events []twinrt.Event, res stepResult) {
	d := &Divergence{
		Run: w.run, CorpusID: w.corpusID, Step: len(events), Path: res.path,
		OriginalLength: len(events), Length: len(events),
		Trace:    e.divergenceTrace(events, res.path),
		Expected: res.expected, Actual: res.actual,
	}
	e.rep.Result = ResultDivergence
	e.rep.Divergence = d
	if len(events) == 0 {
		d.Minimal = true
		return
	}
	e.shrinkDivergence(w, d, events)
}

func (e *engine) divergenceTrace(events []twinrt.Event, path string) twinrt.Trace {
	t := twinrt.Trace{
		TraceVersion: twinrt.TraceVersion, Twin: e.opts.Twin, Kind: twinrt.TraceDivergence,
		Events: append([]twinrt.Event{}, events...),
	}
	if len(events) > 0 {
		t.Path = path
	}
	return t
}

// repro is the outcome of replaying candidate events against both the
// twin and the implementation.
type repro struct {
	ok     bool
	n      int            // reproducing prefix length
	events []twinrt.Event // the twin events followed (normalized), length n
	res    stepResult     // the mismatch at step n
}

// reproduce replays events (compared with the twin's enabled set modulo
// choices) against the implementation and reports whether a step diverges
// on path (§12.4: validity = enabled in the twin; reproduction = the step
// mismatches on the same observable path). The first mismatching step
// ends the replay; a mismatch on another path, a step-zero mismatch, a
// twin failure, or a not-enabled event does not reproduce.
func (e *engine) reproduce(events []twinrt.Event, path string) (repro, *callError, error) {
	mis, ce := e.begin()
	if ce != nil {
		return repro{}, ce, nil
	}
	if mis != nil {
		return repro{}, nil, nil
	}
	s := e.init
	followed := make([]twinrt.Event, 0, len(events))
	for i, ev := range events {
		enabled, ge := e.enabledAt(s)
		if ge {
			return repro{}, nil, nil
		}
		cands := e.candidates(enabled, ev)
		if len(cands) == 0 {
			return repro{}, nil, nil
		}
		res, err := e.step(s, cands, ev)
		if err != nil {
			return repro{}, nil, err
		}
		switch res.kind {
		case stepAdapterError:
			return repro{}, res.aerr, nil
		case stepTwinFailure:
			return repro{}, nil, nil
		case stepMismatch:
			if !hasPath(res.expected[0].Diff, path) {
				return repro{}, nil, nil
			}
			return repro{ok: true, n: i + 1, events: append(followed, res.event), res: res}, nil, nil
		}
		followed = append(followed, res.event)
		s = res.next
	}
	return repro{}, nil, nil
}

// shrinkDivergence minimizes d's trace with twinrt/shrink, using the
// implementation as the reproduction oracle. Events are shrunk without
// choices (the implementation makes its own); the result is replayed once
// more to record the twin events it follows, which become the trace.
func (e *engine) shrinkDivergence(w where, d *Divergence, events []twinrt.Event) {
	stripped := make([]twinrt.Event, len(events))
	for i, ev := range events {
		stripped[i] = ev.WithoutChoices()
	}
	var stopErr *callError
	oracle := func(es []twinrt.Event) (int, bool, error) {
		r, ce, err := e.reproduce(es, d.Path)
		switch {
		case ce != nil:
			stopErr = ce
			return 0, false, fmt.Errorf("%s: %w", ce.op, ce.err)
		case err != nil:
			return 0, false, err
		}
		return r.n, r.ok, nil
	}
	base := d.Trace
	base.Events = stripped
	res, err := shrink.Shrink(e.m, base, shrink.Options{MaxReplays: e.opts.MaxShrinkReplays, Oracle: oracle})
	if err != nil {
		e.shrinkFailed(w, d, err, stopErr)
		return
	}
	r, ce, ferr := e.reproduce(res.Trace.Events, d.Path)
	switch {
	case ce != nil:
		e.shrinkFailed(w, d, fmt.Errorf("%s: %w", ce.op, ce.err), ce)
		return
	case ferr != nil:
		e.shrinkFailed(w, d, ferr, nil)
		return
	case !r.ok:
		d.ShrinkError = "shrunk trace no longer reproduces (nondeterministic implementation?); reporting the original"
		return
	}
	d.Trace = e.divergenceTrace(r.events, d.Path)
	d.Length = len(r.events)
	d.Shrunk = true
	d.Minimal = res.Minimal
	d.Expected = r.res.expected
	d.Actual = r.res.actual
}

// shrinkFailed keeps the unshrunk divergence and, if an adapter call
// failed while shrinking, records it too (the session is over).
func (e *engine) shrinkFailed(w where, d *Divergence, err error, ce *callError) {
	d.ShrinkError = err.Error()
	if ce != nil && !ce.interrupted {
		e.rep.AdapterError = &AdapterError{
			Run: w.run, CorpusID: w.corpusID, Op: ce.op, Message: ce.err.Error(),
			Timeout: ce.timeout, Events: []twinrt.Event{}, During: "shrink",
		}
	}
}
