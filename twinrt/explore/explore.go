package explore

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
	"time"

	"github.com/dshills/faultline/twinrt"
)

// Mode is an exploration strategy (§8.3).
type Mode string

// Exploration modes.
const (
	ModeRandom     Mode = "random"
	ModeSwarm      Mode = "swarm"
	ModeExhaustive Mode = "exhaustive"
)

// Fault kind names accepted in Options.Faults (§5.3). restart is not
// selectable: a down instance can always restart (§6.10).
const (
	FaultCrash        = "crash"
	FaultPartialWrite = "partial_write"
	FaultGlobalCrash  = "global_crash"
	FaultDrop         = "drop"
	FaultDuplicate    = "duplicate"
	FaultReorder      = "reorder"
)

// FaultKinds lists the selectable fault kinds in canonical order.
var FaultKinds = []string{FaultCrash, FaultPartialWrite, FaultGlobalCrash, FaultDrop, FaultDuplicate, FaultReorder}

// Default option values (§5.3).
const (
	DefaultRuns      = 100000
	DefaultDepth     = 50
	DefaultTimeout   = 60 * time.Second
	DefaultMaxStates = 1000000
	DefaultFaultRate = 0.05
	DefaultStopAfter = 1
)

// PreReplayFunc replays the corpus before exploration (§11.2). It receives a
// model instance owned by the caller of Run. Its section is stored verbatim
// in Report.Corpus; failed marks a corpus trace that still fails, which makes
// the result "fail". Corpus results never affect stats, coverage, or
// --stop-after accounting.
type PreReplayFunc func(ctx context.Context, m twinrt.Model) (section any, failed bool)

// Options configures one exploration (§5.3).
type Options struct {
	Mode      Mode
	Seed      uint64
	Runs      int           // random/swarm: number of runs
	Depth     int           // maximum events per run / BFS depth
	Workers   int           // 0 means runtime.NumCPU()
	Timeout   time.Duration // 0 means no wall-clock budget
	MaxStates int           // exhaustive state cap; must be > 0 in exhaustive mode
	// Faults selects the enabled fault kinds among FaultKinds. nil keeps
	// every fault event the model offers (the IR's selection); an empty
	// non-nil slice disables all faults except restart.
	Faults    []string
	FaultRate float64 // probability of a fault step when both classes are enabled (§8.4)
	StopAfter int     // distinct violation names to stop after; 0 collects all
	// PreReplay, if set, runs once before exploration (Phase 7 corpus hook).
	PreReplay PreReplayFunc
	// Progress, if set, is called from the consumer goroutine after every
	// 1,024 committed runs and after every completed BFS level.
	Progress func(Progress)

	hooks *hooks // test hooks; nil in production
}

// Progress is a snapshot reported through Options.Progress.
type Progress struct {
	RunsCompleted int   `json:"runs_completed"`
	StatesChecked int64 `json:"states_checked"`
	Violations    int   `json:"violations"`
	Level         int   `json:"level,omitempty"`
}

// DefaultOptions returns the §5.3 defaults with the given seed.
func DefaultOptions(seed uint64) Options {
	return Options{
		Mode:      ModeSwarm,
		Seed:      seed,
		Runs:      DefaultRuns,
		Depth:     DefaultDepth,
		Timeout:   DefaultTimeout,
		MaxStates: DefaultMaxStates,
		FaultRate: DefaultFaultRate,
		StopAfter: DefaultStopAfter,
	}
}

// hooks are test-only injection points.
type hooks struct {
	hash        func([]byte) twinrt.Hash // exhaustive state hash
	quota       int64                    // in-flight encoding cap; 0 = default
	beforeRun   func(i int)              // called by a worker before run i
	windowFull  func()                   // called when a worker blocks on a full window
	beforeBatch func(level, batch int)   // called by a worker before expanding a batch
	quotaWait   func()                   // called when a worker blocks on the quota
	afterCommit func(level, batch int)   // called by the committer after each batch
	stats       *hookStats               // filled in when non-nil
}

// hookStats records peak buffer occupancy for tests.
type hookStats struct {
	mu                sync.Mutex
	maxBufferedRuns   int
	maxBufferedSuccs  int64
	maxInflightQuota  int64
	bufferedSuccsLive int64
}

func (h *hookStats) addSuccs(n int64) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.bufferedSuccsLive += n
	if h.bufferedSuccsLive > h.maxBufferedSuccs {
		h.maxBufferedSuccs = h.bufferedSuccsLive
	}
	h.mu.Unlock()
}

const defaultQuota = 256 << 20 // 256 MiB of in-flight successor encodings

// Run explores the model built by newModel. newModel is called once per
// worker and once for the caller's own bookkeeping, so each worker owns an
// independent model and AbortFlag.
func Run(newModel func() twinrt.Model, opts Options) Report {
	return RunContext(context.Background(), newModel, opts)
}

// RunContext is Run with a parent context; cancelling it stops exploration
// like a timeout does.
func RunContext(ctx context.Context, newModel func() twinrt.Model, opts Options) Report {
	start := time.Now()
	if opts.Workers == 0 {
		opts.Workers = runtime.NumCPU()
	}
	if opts.Mode == "" {
		opts.Mode = ModeSwarm
	}
	rep := Report{Config: configOf(opts), Violations: []Violation{}, Warnings: []string{}}
	if err := opts.validate(); err != nil {
		rep.Result = ResultError
		rep.Error = err.Error()
		return rep
	}
	base, err := baseMask(opts.Faults)
	if err != nil {
		rep.Result = ResultError
		rep.Error = err.Error()
		return rep
	}

	// The wall-clock budget covers model construction and the corpus too.
	if opts.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, start.Add(opts.Timeout))
		defer cancel()
	}

	own := newModel()
	schema := own.Describe()
	e := &explorer{
		opts:     opts,
		newModel: newModel,
		schema:   &schema,
		base:     base,
		actIdx:   make(map[string]int, len(schema.Actions)),
		hooks:    opts.hooks,
	}
	for i, a := range schema.Actions {
		e.actIdx[a.Name] = i
	}
	e.cov = newCoverage(len(schema.Actions))

	var corpusFailed bool
	if opts.PreReplay != nil {
		rep.Corpus, corpusFailed = opts.PreReplay(ctx, own)
	}

	switch opts.Mode {
	case ModeExhaustive:
		e.exhaustive(ctx, own, &rep)
	default:
		e.random(ctx, &rep)
	}
	e.finish(&rep, corpusFailed, time.Since(start))
	return rep
}

func (o Options) validate() error {
	var errs []error
	switch o.Mode {
	case ModeRandom, ModeSwarm, ModeExhaustive:
	default:
		errs = append(errs, fmt.Errorf("unknown mode %q", o.Mode))
	}
	if o.Runs < 0 {
		errs = append(errs, fmt.Errorf("runs must be >= 0, got %d", o.Runs))
	}
	if o.Depth < 0 {
		errs = append(errs, fmt.Errorf("depth must be >= 0, got %d", o.Depth))
	}
	if o.Workers < 0 {
		errs = append(errs, fmt.Errorf("workers must be >= 0, got %d", o.Workers))
	}
	if o.Timeout < 0 {
		errs = append(errs, fmt.Errorf("timeout must be >= 0, got %s", o.Timeout))
	}
	if o.Mode == ModeExhaustive && o.MaxStates <= 0 {
		errs = append(errs, fmt.Errorf("max-states must be > 0, got %d", o.MaxStates))
	}
	if math.IsNaN(o.FaultRate) || o.FaultRate < 0 || o.FaultRate > 1 {
		errs = append(errs, fmt.Errorf("fault-rate must be in [0, 1], got %v", o.FaultRate))
	}
	if o.StopAfter < 0 {
		errs = append(errs, fmt.Errorf("stop-after must be >= 0, got %d", o.StopAfter))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("explore options: %w", err)
	}
	return nil
}

// explorer holds the state shared by one Run.
type explorer struct {
	opts     Options
	newModel func() twinrt.Model
	schema   *twinrt.Schema
	base     faultSet
	actIdx   map[string]int
	hooks    *hooks

	// Consumer-owned results.
	cov           coverage
	seen          map[string]bool
	statesChecked int64
	runsCompleted int
	maskedEnds    int
}

// worker is one exploration goroutine's private state.
type worker struct {
	e     *explorer
	m     twinrt.Model
	flag  *twinrt.AbortFlag
	mask  twinrt.Mask // --faults selection passed to the model
	trace []twinrt.Event
	eff   []twinrt.Event
	acts  []int32
	flts  []int32
	hash  func([]byte) twinrt.Hash
}

func (e *explorer) newWorker() *worker {
	m := e.newModel()
	flag := &twinrt.AbortFlag{}
	if a, ok := m.(twinrt.Abortable); ok {
		a.SetAbort(flag)
	}
	w := &worker{e: e, m: m, flag: flag, mask: e.base.mask(), hash: twinrt.Hash128}
	if e.hooks != nil && e.hooks.hash != nil {
		w.hash = e.hooks.hash
	}
	return w
}

// newWorkers creates n workers and arranges for their abort flags to be set
// when ctx is done. wake, if non-nil, is called after the flags are set so
// blocked workers notice. The returned stop function releases the
// registration.
func (e *explorer) newWorkers(ctx context.Context, n int, wake func()) ([]*worker, func() bool) {
	ws := make([]*worker, n)
	for i := range ws {
		ws[i] = e.newWorker()
	}
	stop := context.AfterFunc(ctx, func() {
		for _, w := range ws {
			w.flag.Set()
		}
		if wake != nil {
			wake()
		}
	})
	return ws, stop
}

// errMisuse wraps an Apply error that is not ErrAborted.
func errMisuse(e twinrt.Event, err error) error {
	return fmt.Errorf("apply %s: %w", e.String(), err)
}

// guardErrorViolation turns a guard_error event at s into a violation by
// asking the model for the error kind (see package doc).
func (w *worker) guardErrorViolation(s twinrt.State, ge twinrt.Event) (twinrt.Violation, bool, error) {
	outs, err := w.m.Apply(s, ge)
	if err != nil {
		if errors.Is(err, twinrt.ErrAborted) || w.flag.IsSet() {
			return twinrt.Violation{}, true, nil
		}
		return twinrt.Violation{}, false, errMisuse(ge, err)
	}
	if len(outs) != 1 || outs[0].Err == nil {
		return twinrt.Violation{}, false, fmt.Errorf("apply %s: guard_error event did not report a model error", ge.String())
	}
	return modelErrorViolation(outs[0].Err), false, nil
}

func modelErrorViolation(me *twinrt.ModelError) twinrt.Violation {
	return twinrt.Violation{Name: me.ViolationName(), Kind: twinrt.ViolationModelError, Detail: me.Error()}
}

func deadlockViolation() twinrt.Violation {
	return twinrt.Violation{Name: "Deadlock", Kind: twinrt.ViolationDeadlock, Detail: "no event is enabled and terminal is false"}
}

func failViolation(v *twinrt.Violation) twinrt.Violation {
	out := *v
	if out.Kind == "" {
		out.Kind = twinrt.ViolationFail
	}
	return out
}
