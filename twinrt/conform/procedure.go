package conform

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/dshills/faultline/twinrt"
	"github.com/dshills/faultline/twinrt/shrink"
)

// Defaults for zero-valued Options fields (SPEC.md §12.3).
const (
	DefaultRuns             = 2000
	DefaultDepth            = 30
	DefaultFaultRate        = 0.05
	DefaultStepTimeout      = 5 * time.Second
	DefaultMaxShrinkReplays = 1000
)

// Adapter drives the real implementation (SPEC.md §12.3). It has the same
// method set as conformance.Adapter; the subprocess Client implements it
// too. Every call receives a context with the step deadline; adapters
// should return promptly when it is done.
type Adapter interface {
	Reset(ctx context.Context) error
	Apply(ctx context.Context, e twinrt.Event) (*twinrt.Value, error)
	Crash(ctx context.Context, inst twinrt.InstanceRef) error
	Restart(ctx context.Context, inst twinrt.InstanceRef) error
	GlobalCrash(ctx context.Context) error
	Observe(ctx context.Context) (twinrt.Observation, error)
}

// CorpusTrace is a corpus trace to replay before random runs.
type CorpusTrace struct {
	ID    string
	Trace twinrt.Trace
}

// Progress is reported after every completed random run.
type Progress struct {
	RunsCompleted int
	Steps         int64
}

// Options controls Run. Zero values select the defaults above.
type Options struct {
	Runs      int
	Depth     int
	Seed      uint64
	FaultRate float64
	// Unsupported lists event types the adapter cannot perform, in addition
	// to the types that are never supported in v1 (AlwaysUnsupported).
	Unsupported []twinrt.EventType
	// StepTimeout bounds every adapter call. A call still running at the
	// deadline is an adapter error that ends the session: no further
	// adapter method is called, and the call's goroutine is abandoned.
	StepTimeout time.Duration
	// Corpus traces are replayed, in the order given, before random runs.
	Corpus []CorpusTrace
	// Twin identifies the twin in traces the session produces.
	Twin twinrt.TraceTwin
	// MaxShrinkReplays bounds divergence shrinking (each replay is a full
	// adapter run).
	MaxShrinkReplays int
	// Progress, if non-nil, is called after every completed random run.
	Progress func(Progress)
}

// AlwaysUnsupported are the event types conformance never generates in v1
// (§12.3): partial and message faults need implementation hooks, and
// guard_error is a twin failure, not an implementation step.
var AlwaysUnsupported = []twinrt.EventType{
	twinrt.EventPartial, twinrt.EventDrop, twinrt.EventDuplicate, twinrt.EventReorder, twinrt.EventGuardError,
}

// Result is the session result, as logged in FAULTLINE-RESULT (§12.3).
type Result string

// Session results.
const (
	ResultPass         Result = "pass"
	ResultDivergence   Result = "divergence"
	ResultAdapterError Result = "adapter_error"
	ResultTwinFailure  Result = "twin_failure"
	// ResultInterrupted means ctx was cancelled before the session ended.
	ResultInterrupted Result = "interrupted"
)

// Disposition is the outcome of one corpus trace (§12.4).
type Disposition string

// Corpus dispositions. Only divergence, adapter_error, and twin_failure
// affect the session result.
const (
	DispositionPass         Disposition = "pass"
	DispositionDivergence   Disposition = "divergence"
	DispositionAdapterError Disposition = "adapter_error"
	DispositionTwinFailure  Disposition = "twin_failure"
	DispositionInterrupted  Disposition = "interrupted"
	// DispositionUnsupported: the trace contains an event the adapter
	// cannot perform; it was skipped (UnsupportedAt is the first one).
	DispositionUnsupported Disposition = "unsupported"
	// DispositionDivergedPath: the twin followed a different matching
	// outcome than recorded, and a later recorded event is not enabled.
	DispositionDivergedPath Disposition = "diverged_path"
	// DispositionObsolete: a recorded event is not enabled in the twin
	// although the twin followed the recorded path (§11.2).
	DispositionObsolete Disposition = "obsolete"
	// DispositionCapabilityExhausted: the run's enabled set was non-empty
	// but held only unsupported events. Counts as passing.
	DispositionCapabilityExhausted Disposition = "capability_exhausted"
)

// CorpusResult is the disposition of one corpus trace.
type CorpusResult struct {
	ID          string      `json:"id"`
	Disposition Disposition `json:"disposition"`
	// UnsupportedAt is the index of the first unsupported event (only for
	// DispositionUnsupported) and NotEnabledAt the index of the recorded
	// event that is not enabled (diverged_path, obsolete).
	UnsupportedAt *int `json:"unsupported_at,omitempty"`
	NotEnabledAt  *int `json:"not_enabled_at,omitempty"`
	Steps         int  `json:"steps"`
}

// Coverage counts the events fired during random runs, per action name and
// per fault kind.
type Coverage struct {
	Actions map[string]int64 `json:"actions"`
	Faults  map[string]int64 `json:"faults"`
}

// DiffEntry is one differing observable path. Path "$return" is the
// action's return value. A nil side means the path is absent there.
type DiffEntry struct {
	Path     string        `json:"path"`
	Expected *twinrt.Value `json:"expected"`
	Actual   *twinrt.Value `json:"actual"`
}

// Expected is one twin outcome the implementation could have matched.
type Expected struct {
	// Event is the twin event (with its choices); nil at step zero.
	Event       *twinrt.Event      `json:"event,omitempty"`
	Return      *twinrt.Value      `json:"return"`
	Observation twinrt.Observation `json:"observation"`
	Diff        []DiffEntry        `json:"diff"`
}

// Actual is what the implementation produced.
type Actual struct {
	Return      *twinrt.Value      `json:"return"`
	Observation twinrt.Observation `json:"observation"`
}

// Divergence describes the implementation disagreeing with every twin
// outcome (§12.4). Expected, Actual, and Path describe the last step of
// Trace (after shrinking).
type Divergence struct {
	Run      int    `json:"run"` // random run index; -1 for a corpus trace
	CorpusID string `json:"corpus_id,omitempty"`
	// Step is the 1-based index of the diverging event in the original
	// run; 0 for a step-zero (initial observation) divergence.
	Step           int          `json:"step"`
	Path           string       `json:"path"`
	OriginalLength int          `json:"original_length"`
	Length         int          `json:"length"`
	Shrunk         bool         `json:"shrunk"`
	Minimal        bool         `json:"minimal"`
	ShrinkError    string       `json:"shrink_error,omitempty"`
	Trace          twinrt.Trace `json:"trace"`
	Expected       []Expected   `json:"expected"`
	Actual         Actual       `json:"actual"`
}

// TwinFailure is a violation reached by the twin itself during a
// conformance run (§12.4 step 5). Trace is a counterexample.
type TwinFailure struct {
	Run            int              `json:"run"`
	CorpusID       string           `json:"corpus_id,omitempty"`
	Violation      twinrt.Violation `json:"violation"`
	OriginalLength int              `json:"original_length"`
	Length         int              `json:"length"`
	Minimal        bool             `json:"minimal"`
	Trace          twinrt.Trace     `json:"trace"`
}

// AdapterError is a failed adapter call (§12.4): an error result, a
// non-ok response, a protocol violation, or a timeout.
type AdapterError struct {
	Run      int    `json:"run"`
	CorpusID string `json:"corpus_id,omitempty"`
	// Step is the number of events performed in the run before the call.
	Step    int    `json:"step"`
	Op      string `json:"op"`
	Message string `json:"message"`
	Timeout bool   `json:"timeout"`
	// Events are the events performed in the run before the call.
	Events []twinrt.Event `json:"events"`
	// During names the phase: "run", or "shrink" when the call failed while
	// shrinking a divergence (Divergence is then also set).
	During string `json:"during"`
}

// Report is the outcome of a session.
type Report struct {
	Result              Result         `json:"result"`
	Seed                uint64         `json:"seed"`
	RunsCompleted       int            `json:"runs_completed"`
	Steps               int64          `json:"steps"`
	CapabilityExhausted int            `json:"capability_exhausted"`
	Corpus              []CorpusResult `json:"corpus"`
	Coverage            Coverage       `json:"coverage"`
	Divergence          *Divergence    `json:"divergence,omitempty"`
	TwinFailure         *TwinFailure   `json:"twin_failure,omitempty"`
	AdapterError        *AdapterError  `json:"adapter_error,omitempty"`
}

// Run executes a conformance session (SPEC.md §12.4): corpus traces first,
// then opts.Runs random runs, all sequentially on model m. It stops at the
// first divergence, twin failure, or adapter error. The returned error is
// reserved for misuse of the model (Apply rejecting an enabled event) and
// invalid options; adapter failures are reported in the Report.
func Run(ctx context.Context, m twinrt.Model, a Adapter, opts Options) (*Report, error) {
	opts = withDefaults(opts)
	if opts.Runs < 0 || opts.Depth < 0 || opts.FaultRate < 0 || opts.FaultRate > 1 {
		return nil, fmt.Errorf("conform: invalid options (runs %d, depth %d, fault rate %g)", opts.Runs, opts.Depth, opts.FaultRate)
	}
	e := &engine{
		m:      m,
		schema: m.Describe(),
		opts:   opts,
		drv:    &driver{a: a, ctx: ctx, timeout: opts.StepTimeout},
		rep: &Report{
			Result:   ResultPass,
			Seed:     opts.Seed,
			Corpus:   []CorpusResult{},
			Coverage: Coverage{Actions: map[string]int64{}, Faults: map[string]int64{}},
		},
		unsupported: map[twinrt.EventType]bool{},
	}
	for _, t := range AlwaysUnsupported {
		e.unsupported[t] = true
	}
	for _, t := range opts.Unsupported {
		e.unsupported[t] = true
	}
	if err := e.session(); err != nil {
		return nil, err
	}
	return e.rep, nil
}

func withDefaults(o Options) Options {
	if o.Runs == 0 {
		o.Runs = DefaultRuns
	}
	if o.Depth == 0 {
		o.Depth = DefaultDepth
	}
	if o.FaultRate == 0 {
		o.FaultRate = DefaultFaultRate
	}
	if o.StepTimeout <= 0 {
		o.StepTimeout = DefaultStepTimeout
	}
	if o.MaxShrinkReplays <= 0 {
		o.MaxShrinkReplays = DefaultMaxShrinkReplays
	}
	return o
}

type engine struct {
	m           twinrt.Model
	schema      twinrt.Schema
	opts        Options
	drv         *driver
	rep         *Report
	unsupported map[twinrt.EventType]bool
	init        twinrt.State
}

// where identifies the run being executed.
type where struct {
	run      int // -1 for corpus
	corpusID string
}

// stop is the reason a run ended the session.
type stop int

const (
	cont stop = iota
	halt
)

func (e *engine) session() error {
	e.init = e.m.Init()
	// A violation in the initial state is a twin failure independent of the
	// implementation; report it without touching the adapter.
	if vs := e.m.Invariants(e.init); len(vs) > 0 {
		e.twinFailure(where{run: -1}, vs[0], nil)
		return nil
	}
	for _, ct := range e.opts.Corpus {
		st, err := e.corpusRun(ct)
		if err != nil || st == halt {
			return err
		}
	}
	for i := 0; i < e.opts.Runs; i++ {
		st, err := e.randomRun(i)
		if err != nil || st == halt {
			return err
		}
		e.rep.RunsCompleted++
		if e.opts.Progress != nil {
			e.opts.Progress(Progress{RunsCompleted: e.rep.RunsCompleted, Steps: e.rep.Steps})
		}
	}
	return nil
}

// stepKind classifies the outcome of performing one event.
type stepKind int

const (
	stepMatch stepKind = iota
	stepMismatch
	stepTwinFailure
	stepAdapterError
)

// stepResult is the outcome of one conformance step.
type stepResult struct {
	kind stepKind
	// stepMatch: the matching twin event and its next state.
	event twinrt.Event
	next  twinrt.State
	// stepMismatch: the twin outcomes and the implementation's results.
	expected []Expected
	actual   Actual
	path     string // first differing path against the first outcome
	// stepTwinFailure.
	violation twinrt.Violation
	// stepAdapterError.
	aerr *callError
}

// candidates returns the events of enabled equal to ev modulo choices, in
// canonical (enabled-set) order.
func (e *engine) candidates(enabled []twinrt.Event, ev twinrt.Event) []twinrt.Event {
	base := ev.WithoutChoices()
	var out []twinrt.Event
	for _, c := range enabled {
		if twinrt.EventsEqual(&e.schema, c.WithoutChoices(), base) {
			out = append(out, c)
		}
	}
	return out
}

// begin resets the implementation and compares the initial observation
// (§12.4 steps 1-2). It returns a non-nil mismatch for a step-zero
// divergence.
func (e *engine) begin() (*stepResult, *callError) {
	if err := e.drv.reset(); err != nil {
		return nil, err
	}
	obs, err := e.drv.observe()
	if err != nil {
		return nil, err
	}
	want := e.m.Observe(e.init)
	diff := diffResults(nil, want, nil, obs)
	if len(diff) == 0 {
		return nil, nil
	}
	return &stepResult{
		kind:     stepMismatch,
		expected: []Expected{{Observation: want, Diff: diff}},
		actual:   Actual{Observation: obs},
		path:     diff[0].Path,
	}, nil
}

// step performs ev on the implementation and matches the result against
// every twin outcome of cands (§12.4 step 3).
func (e *engine) step(s twinrt.State, cands []twinrt.Event, ev twinrt.Event) (stepResult, error) {
	type twinOut struct {
		ev  twinrt.Event
		o   twinrt.Outcome
		obs twinrt.Observation
	}
	outs := make([]twinOut, 0, len(cands))
	for _, c := range cands {
		res, err := e.m.Apply(s, c)
		if err != nil {
			return stepResult{}, fmt.Errorf("conform: twin rejected enabled event %s: %w", c.String(), err)
		}
		if len(res) != 1 {
			return stepResult{}, fmt.Errorf("conform: twin returned %d outcomes for %s, want 1", len(res), c.String())
		}
		outs = append(outs, twinOut{ev: c, o: res[0], obs: e.m.Observe(res[0].State)})
	}
	ret, obs, aerr := e.drv.perform(ev.WithoutChoices())
	if aerr != nil {
		return stepResult{kind: stepAdapterError, aerr: aerr}, nil
	}
	failure := func(t twinOut) (twinrt.Violation, bool) {
		switch {
		case t.o.Err != nil:
			return twinrt.Violation{Name: t.o.Err.ViolationName(), Kind: twinrt.ViolationModelError, Detail: t.o.Err.Error()}, true
		case t.o.Fail != nil:
			v := *t.o.Fail
			if v.Kind == "" {
				v.Kind = twinrt.ViolationFail
			}
			return v, true
		}
		if vs := e.m.Invariants(t.o.State); len(vs) > 0 {
			return vs[0], true
		}
		return twinrt.Violation{}, false
	}
	for _, t := range outs {
		if len(diffResults(t.o.Return, t.obs, ret, obs)) != 0 {
			continue
		}
		if v, bad := failure(t); bad {
			return stepResult{kind: stepTwinFailure, event: t.ev, violation: v}, nil
		}
		return stepResult{kind: stepMatch, event: t.ev, next: t.o.State}, nil
	}
	// No outcome matches. If the twin itself fails on one of them, the
	// twin is wrong before the implementation can be judged.
	for _, t := range outs {
		if v, bad := failure(t); bad {
			return stepResult{kind: stepTwinFailure, event: t.ev, violation: v}, nil
		}
	}
	res := stepResult{kind: stepMismatch, actual: Actual{Return: ret, Observation: obs}}
	for _, t := range outs {
		ev := t.ev
		res.expected = append(res.expected, Expected{
			Event: &ev, Return: t.o.Return, Observation: t.obs,
			Diff: diffResults(t.o.Return, t.obs, ret, obs),
		})
	}
	res.path = res.expected[0].Diff[0].Path
	res.event = outs[0].ev
	return res, nil
}

// enabledAt returns the unfiltered enabled set at s, and whether it is the
// guard-error convention (§12.1).
func (e *engine) enabledAt(s twinrt.State) ([]twinrt.Event, bool) {
	evs := e.m.Enabled(s, twinrt.Mask{})
	return evs, len(evs) == 1 && evs[0].Type == twinrt.EventGuardError
}

// guardError applies a guard_error event to learn its model error.
func (e *engine) guardError(s twinrt.State, ge twinrt.Event) (twinrt.Violation, error) {
	outs, err := e.m.Apply(s, ge)
	if err != nil {
		return twinrt.Violation{}, fmt.Errorf("conform: twin rejected %s: %w", ge.String(), err)
	}
	if len(outs) != 1 || outs[0].Err == nil {
		return twinrt.Violation{}, fmt.Errorf("conform: guard_error event %s did not report a model error", ge.String())
	}
	me := outs[0].Err
	return twinrt.Violation{Name: me.ViolationName(), Kind: twinrt.ViolationModelError, Detail: me.Error()}, nil
}

// endOfEnabled handles an empty unfiltered enabled set: a terminal state
// ends the run normally; otherwise the twin deadlocked or its terminal
// expression failed (§8.6, §12.4).
func (e *engine) endOfEnabled(s twinrt.State) (twinrt.Violation, bool) {
	term, merr := e.m.Terminal(s)
	switch {
	case merr != nil:
		return twinrt.Violation{Name: merr.ViolationName(), Kind: twinrt.ViolationModelError, Detail: merr.Error()}, true
	case !term:
		return twinrt.Violation{Name: "Deadlock", Kind: twinrt.ViolationDeadlock, Detail: "no event is enabled and terminal is false"}, true
	}
	return twinrt.Violation{}, false
}

func (e *engine) supported(t twinrt.EventType) bool { return !e.unsupported[t] }

// randomRun executes random run i (§12.4 step 4).
func (e *engine) randomRun(i int) (stop, error) {
	w := where{run: i}
	r := twinrt.ForRun(e.opts.Seed, i)
	if st, done := e.start(w); done {
		return st, nil
	}
	s := e.init
	var events []twinrt.Event
	for step := 0; step < e.opts.Depth; step++ {
		enabled, ge := e.enabledAt(s)
		if ge {
			v, err := e.guardError(s, enabled[0])
			if err != nil {
				return halt, err
			}
			e.twinFailure(w, v, append(events, enabled[0]))
			return halt, nil
		}
		if len(enabled) == 0 {
			if v, bad := e.endOfEnabled(s); bad {
				e.twinFailure(w, v, events)
				return halt, nil
			}
			return cont, nil
		}
		acts, flts := e.classes(enabled)
		if len(acts) == 0 && len(flts) == 0 {
			e.rep.CapabilityExhausted++
			return cont, nil
		}
		ev := pick(r, acts, flts, e.opts.FaultRate)
		res, err := e.step(s, e.candidates(enabled, ev), ev)
		if err != nil {
			return halt, err
		}
		e.rep.Steps++
		e.cover(ev)
		switch res.kind {
		case stepAdapterError:
			e.adapterError(w, len(events), res.aerr, events, "run")
			return halt, nil
		case stepTwinFailure:
			e.twinFailure(w, res.violation, append(events, res.event))
			return halt, nil
		case stepMismatch:
			e.divergence(w, append(events, res.event), res)
			return halt, nil
		}
		events = append(events, res.event)
		s = res.next
	}
	return cont, nil
}

// start runs §12.4 steps 1-2 for a run; done reports that the session
// ended (adapter error or step-zero divergence).
func (e *engine) start(w where) (stop, bool) {
	mis, aerr := e.begin()
	switch {
	case aerr != nil:
		e.adapterError(w, 0, aerr, nil, "run")
		return halt, true
	case mis != nil:
		e.divergence(w, nil, *mis)
		return halt, true
	}
	return cont, false
}

// classes returns the supported events of enabled, one per class of events
// equal modulo choices (the first in canonical order), split into actions
// and faults.
func (e *engine) classes(enabled []twinrt.Event) (acts, flts []twinrt.Event) {
	for _, ev := range enabled {
		if !e.supported(ev.Type) {
			continue
		}
		dst := &flts
		if ev.Type == twinrt.EventAction {
			dst = &acts
		}
		base := ev.WithoutChoices()
		if slices.ContainsFunc(*dst, func(x twinrt.Event) bool { return twinrt.EventsEqual(&e.schema, x.WithoutChoices(), base) }) {
			continue
		}
		*dst = append(*dst, ev)
	}
	return acts, flts
}

// pick chooses an event as the explorer does: a fault with probability
// rate when both classes are non-empty, then uniformly within the class.
func pick(r *twinrt.Rand, acts, flts []twinrt.Event, rate float64) twinrt.Event {
	class := acts
	switch {
	case len(acts) > 0 && len(flts) > 0:
		if r.Float64() < rate {
			class = flts
		}
	case len(acts) == 0:
		class = flts
	}
	return class[r.Pick(len(class))]
}

func (e *engine) cover(ev twinrt.Event) {
	if ev.Type == twinrt.EventAction {
		e.rep.Coverage.Actions[ev.Action]++
		return
	}
	e.rep.Coverage.Faults[string(ev.Type)]++
}

// corpusRun replays one corpus trace (§12.4, §11.2).
func (e *engine) corpusRun(ct CorpusTrace) (stop, error) {
	cr := CorpusResult{ID: ct.ID}
	add := func(d Disposition) {
		cr.Disposition = d
		e.rep.Corpus = append(e.rep.Corpus, cr)
	}
	for i, ev := range ct.Trace.Events {
		if !e.supported(ev.Type) {
			idx := i
			cr.UnsupportedAt = &idx
			add(DispositionUnsupported)
			return cont, nil
		}
	}
	w := where{run: -1, corpusID: ct.ID}
	if st, done := e.start(w); done {
		add(e.sessionDisposition())
		return st, nil
	}
	s := e.init
	var events []twinrt.Event
	deviated := false
	for i, rec := range ct.Trace.Events {
		enabled, ge := e.enabledAt(s)
		if ge {
			v, err := e.guardError(s, enabled[0])
			if err != nil {
				return halt, err
			}
			e.twinFailure(w, v, append(events, enabled[0]))
			add(DispositionTwinFailure)
			return halt, nil
		}
		if len(enabled) == 0 {
			// The twin itself is stuck here: a deadlock or a terminal
			// model error is a twin failure, not an obsolete trace.
			if v, bad := e.endOfEnabled(s); bad {
				e.twinFailure(w, v, events)
				add(DispositionTwinFailure)
				return halt, nil
			}
		}
		cands := e.candidates(enabled, rec)
		if len(cands) == 0 {
			idx := i
			cr.NotEnabledAt = &idx
			if deviated {
				add(DispositionDivergedPath)
			} else {
				add(DispositionObsolete)
			}
			return cont, nil
		}
		res, err := e.step(s, cands, rec)
		if err != nil {
			return halt, err
		}
		cr.Steps++
		switch res.kind {
		case stepAdapterError:
			e.adapterError(w, len(events), res.aerr, events, "run")
			add(DispositionAdapterError)
			return halt, nil
		case stepTwinFailure:
			e.twinFailure(w, res.violation, append(events, res.event))
			add(DispositionTwinFailure)
			return halt, nil
		case stepMismatch:
			e.divergence(w, append(events, res.event), res)
			add(e.sessionDisposition())
			return halt, nil
		}
		if !twinrt.EventsEqual(&e.schema, res.event, rec) {
			deviated = true
		}
		events = append(events, res.event)
		s = res.next
	}
	add(DispositionPass)
	return cont, nil
}

// sessionDisposition maps the session result after a halting corpus run.
func (e *engine) sessionDisposition() Disposition {
	switch e.rep.Result {
	case ResultDivergence:
		return DispositionDivergence
	case ResultTwinFailure:
		return DispositionTwinFailure
	case ResultInterrupted:
		return DispositionInterrupted
	}
	return DispositionAdapterError
}

// adapterError records a failed adapter call and ends the session.
func (e *engine) adapterError(w where, step int, ce *callError, events []twinrt.Event, during string) {
	if ce.interrupted {
		e.rep.Result = ResultInterrupted
		return
	}
	e.rep.Result = ResultAdapterError
	e.rep.AdapterError = &AdapterError{
		Run: w.run, CorpusID: w.corpusID, Step: step, Op: ce.op, Message: ce.err.Error(),
		Timeout: ce.timeout, Events: append([]twinrt.Event{}, events...), During: during,
	}
}

// twinFailure records a twin violation. The counterexample trace is shrunk
// against the twin alone (§9); if shrinking fails the original is kept.
func (e *engine) twinFailure(w where, v twinrt.Violation, events []twinrt.Event) {
	t := twinrt.Trace{
		TraceVersion: twinrt.TraceVersion, Twin: e.opts.Twin, Kind: twinrt.TraceCounterexample,
		Violation: v.Name, Events: append([]twinrt.Event{}, events...),
	}
	tf := &TwinFailure{Run: w.run, CorpusID: w.corpusID, Violation: v, OriginalLength: len(events), Length: len(events), Trace: t}
	if len(events) > 0 {
		if res, err := shrink.Shrink(e.m, t, shrink.Options{}); err == nil {
			tf.Trace = res.Trace
			tf.Length = res.ShrunkLen
			tf.Minimal = res.Minimal
		}
	}
	e.rep.Result = ResultTwinFailure
	e.rep.TwinFailure = tf
}
