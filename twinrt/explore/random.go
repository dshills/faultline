package explore

import (
	"context"
	"errors"
	"sync"

	"github.com/dshills/faultline/twinrt"
)

// windowPerWorker bounds how far dispatch may run ahead of the consumer
// (PLAN.md Phase 6 task 5).
const windowPerWorker = 64

// progressEvery is the number of committed runs between Progress calls.
const progressEvery = 1024

// runResult is the outcome of one random or swarm run.
type runResult struct {
	aborted    bool
	err        error
	violations []twinrt.Violation
	trace      []twinrt.Event // set only when violations is non-empty
	stateHash  string
	maskedEnd  bool
	states     int64
	cov        coverage
}

// random runs random or swarm exploration (§8.3) with the prefix rules of
// §8.5.
func (e *explorer) random(ctx context.Context, rep *Report) {
	runCtx, cancelRuns := context.WithCancel(ctx)
	defer cancelRuns()

	window := e.opts.Workers * windowPerWorker
	sched := newOrdered[runResult](e.opts.Runs, window)
	if e.hooks != nil {
		sched.onFull = e.hooks.windowFull
	}
	ws, release := e.newWorkers(runCtx, e.opts.Workers, nil)
	defer release()

	var wg sync.WaitGroup
	for _, w := range ws {
		wg.Add(1)
		go func(w *worker) {
			defer wg.Done()
			for {
				i, ok := sched.take()
				if !ok {
					return
				}
				if e.hooks != nil && e.hooks.beforeRun != nil {
					e.hooks.beforeRun(i)
				}
				sched.put(i, w.runOne(i))
			}
		}(w)
	}

	// The consumer: results strictly in run-index order.
	for {
		r, i, ok := sched.next()
		if !ok {
			break
		}
		if r.aborted {
			rep.StopReason = StopTimeout
			sched.stop(i)
			break
		}
		if r.err != nil {
			rep.Result, rep.Error, rep.StopReason = ResultError, r.err.Error(), StopError
			sched.stop(i)
			break
		}
		e.runsCompleted++
		e.statesChecked += r.states
		e.cov.add(&r.cov)
		if r.maskedEnd {
			e.maskedEnds++
		}
		reached := false
		for _, v := range r.violations {
			run := i
			if e.record(rep, v, &run, r.trace, r.stateHash) {
				reached = true
			}
		}
		if reached {
			rep.StopReason = StopAfter
			sched.stop(i + 1)
			break
		}
		if e.opts.Progress != nil && e.runsCompleted%progressEvery == 0 {
			e.opts.Progress(Progress{RunsCompleted: e.runsCompleted, StatesChecked: e.statesChecked, Violations: len(rep.Violations)})
		}
	}
	cancelRuns() // abort in-flight runs beyond the reported prefix
	sched.stop(0)
	wg.Wait()
	if e.hooks != nil && e.hooks.stats != nil {
		e.hooks.stats.mu.Lock()
		e.hooks.stats.maxBufferedRuns = sched.maxBuffered
		e.hooks.stats.mu.Unlock()
	}
}

// runOne executes run i (§8.3, §8.4, §8.6). It checks the worker's abort
// flag before every event; an interrupted run is returned as aborted and
// is never part of the reported prefix.
func (w *worker) runOne(i int) *runResult {
	e := w.e
	res := &runResult{cov: newCoverage(len(e.schema.Actions))}
	if w.flag.IsSet() {
		res.aborted = true
		return res
	}
	r := twinrt.ForRun(e.opts.Seed, i)
	w.trace = w.trace[:0]
	var sm swarmMask

	s := w.m.Init()
	if end, aborted := w.checkState(s, res); aborted {
		return abortedRun()
	} else if end {
		return w.finishRun(res, s)
	}
	for step := 0; step < e.opts.Depth; step++ {
		if w.flag.IsSet() {
			return abortedRun()
		}
		evs := w.m.Enabled(s, w.mask)
		if w.flag.IsSet() {
			return abortedRun()
		}
		if isGuardError(evs) {
			v, aborted, err := w.guardErrorViolation(s, evs[0])
			switch {
			case aborted:
				return abortedRun()
			case err != nil:
				res.err = err
				return res
			}
			w.trace = append(w.trace, evs[0])
			res.violations = append(res.violations, v)
			return w.finishRun(res, s)
		}
		if step == 0 && e.opts.Mode == ModeSwarm {
			w.chooseMask(r, evs, &sm)
		}
		w.filter(evs, &sm)
		for k := range w.eff {
			res.cov.enable(e.actIdx, &w.eff[k])
		}
		if len(w.eff) == 0 {
			if sm.active && w.anyAllowedUnmasked(evs) {
				res.maskedEnd = true
				return res
			}
			term, merr := w.m.Terminal(s)
			if w.flag.IsSet() {
				return abortedRun()
			}
			switch {
			case merr != nil:
				res.violations = append(res.violations, modelErrorViolation(merr))
			case !term:
				res.violations = append(res.violations, deadlockViolation())
			}
			return w.finishRun(res, s)
		}
		ev := w.choose(r, e.opts.FaultRate)
		outs, err := w.m.Apply(s, ev)
		if err != nil {
			if errors.Is(err, twinrt.ErrAborted) || w.flag.IsSet() {
				return abortedRun()
			}
			res.err = errMisuse(ev, err)
			return res
		}
		if w.flag.IsSet() {
			return abortedRun()
		}
		if len(outs) != 1 {
			res.err = errMisuse(ev, errors.New("model returned no outcome"))
			return res
		}
		w.trace = append(w.trace, ev)
		res.cov.fire(e.actIdx, &ev)
		o := outs[0]
		s = o.State
		switch {
		case o.Err != nil:
			res.violations = append(res.violations, modelErrorViolation(o.Err))
			return w.finishRun(res, s)
		case o.Fail != nil:
			res.violations = append(res.violations, failViolation(o.Fail))
			return w.finishRun(res, s)
		}
		if end, aborted := w.checkState(s, res); aborted {
			return abortedRun()
		} else if end {
			return w.finishRun(res, s)
		}
	}
	return res
}

func abortedRun() *runResult { return &runResult{aborted: true} }

// anyAllowedUnmasked reports whether some event passes the --faults
// selection, i.e. the swarm mask alone emptied the enabled set (§8.6).
func (w *worker) anyAllowedUnmasked(evs []twinrt.Event) bool {
	none := swarmMask{}
	for k := range evs {
		if evs[k].Type != twinrt.EventGuardError && w.allowed(&evs[k], &none) {
			return true
		}
	}
	return false
}

// checkState evaluates the invariants at s, recording violations. It
// reports whether the run ends, and whether the abort flag was set while
// the invariants ran (their result is then discarded with the run).
func (w *worker) checkState(s twinrt.State, res *runResult) (end, aborted bool) {
	res.states++
	res.cov.invChecked++
	vs := w.m.Invariants(s)
	if w.flag.IsSet() {
		return false, true
	}
	if len(vs) == 0 {
		return false, false
	}
	res.violations = append(res.violations, vs...)
	return true, false
}

// finishRun captures the trace and final state hash of a violating run.
func (w *worker) finishRun(res *runResult, s twinrt.State) *runResult {
	if len(res.violations) > 0 {
		res.trace = append([]twinrt.Event{}, w.trace...)
		res.stateHash = twinrt.Hash128(w.m.Encode(s)).String()
	}
	return res
}
