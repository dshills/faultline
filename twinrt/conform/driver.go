package conform

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dshills/faultline/twinrt"
)

// callError is a failed adapter call.
type callError struct {
	op          string
	err         error
	timeout     bool
	interrupted bool // the session context was cancelled
}

// errSessionOver is returned for calls attempted after the session ended.
var errSessionOver = errors.New("conform: adapter session already ended")

// driver calls the adapter with a per-call deadline (§12.3 Timeouts). Once
// any call fails, the driver is dead: no further adapter method is called.
// A call that has not returned by its deadline is abandoned in its own
// goroutine.
type driver struct {
	a       Adapter
	ctx     context.Context
	timeout time.Duration
	dead    bool
}

type callResult struct {
	ret *twinrt.Value
	obs twinrt.Observation
	err error
}

// call runs f with a deadline. It returns without waiting for f once the
// deadline passes or the session context is cancelled.
func (d *driver) call(op string, f func(ctx context.Context) callResult) (callResult, *callError) {
	if d.dead {
		return callResult{}, &callError{op: op, err: errSessionOver}
	}
	if err := d.ctx.Err(); err != nil {
		d.dead = true
		return callResult{}, &callError{op: op, err: err, interrupted: true}
	}
	ctx, cancel := context.WithTimeout(d.ctx, d.timeout)
	defer cancel()
	done := make(chan callResult, 1) // buffered: an abandoned call never blocks
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- callResult{err: fmt.Errorf("adapter panicked: %v", p)}
			}
		}()
		done <- f(ctx)
	}()
	var r callResult
	select {
	case r = <-done:
	case <-ctx.Done():
		d.dead = true
		if d.ctx.Err() != nil {
			return callResult{}, &callError{op: op, err: d.ctx.Err(), interrupted: true}
		}
		return callResult{}, &callError{op: op, err: fmt.Errorf("%s did not return within the step timeout (%s)", op, d.timeout), timeout: true}
	}
	if r.err != nil {
		d.dead = true
		ce := &callError{op: op, err: r.err}
		switch {
		case d.ctx.Err() != nil:
			ce.interrupted = true
		case ctx.Err() != nil || errors.Is(r.err, context.DeadlineExceeded) || errors.Is(r.err, ErrTimeout):
			ce.timeout = true
		}
		return callResult{}, ce
	}
	return r, nil
}

func (d *driver) reset() *callError {
	_, ce := d.call("reset", func(ctx context.Context) callResult { return callResult{err: d.a.Reset(ctx)} })
	return ce
}

func (d *driver) observe() (twinrt.Observation, *callError) {
	r, ce := d.call("observe", func(ctx context.Context) callResult {
		o, err := d.a.Observe(ctx)
		return callResult{obs: o, err: err}
	})
	if ce == nil && r.obs == nil {
		r.obs = twinrt.Observation{}
	}
	return r.obs, ce
}

// perform routes ev to the adapter (§12.3 Event routing) and then observes
// the implementation.
func (d *driver) perform(ev twinrt.Event) (*twinrt.Value, twinrt.Observation, *callError) {
	var r callResult
	var ce *callError
	switch ev.Type {
	case twinrt.EventAction:
		r, ce = d.call("apply", func(ctx context.Context) callResult {
			v, err := d.a.Apply(ctx, ev)
			return callResult{ret: v, err: err}
		})
	case twinrt.EventCrash:
		r, ce = d.call("crash", func(ctx context.Context) callResult { return callResult{err: d.a.Crash(ctx, ev.Instance)} })
	case twinrt.EventRestart:
		r, ce = d.call("restart", func(ctx context.Context) callResult { return callResult{err: d.a.Restart(ctx, ev.Instance)} })
	case twinrt.EventGlobalCrash:
		r, ce = d.call("global_crash", func(ctx context.Context) callResult { return callResult{err: d.a.GlobalCrash(ctx)} })
	default:
		d.dead = true
		return nil, nil, &callError{op: string(ev.Type), err: fmt.Errorf("event type %s cannot be sent to an adapter", ev.Type)}
	}
	if ce != nil {
		return nil, nil, ce
	}
	obs, ce := d.observe()
	if ce != nil {
		return nil, nil, ce
	}
	return r.ret, obs, nil
}
