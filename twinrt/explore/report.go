package explore

import (
	"fmt"
	"time"

	"github.com/dshills/faultline/twinrt"
)

// Result is the overall outcome (§15.2).
type Result string

// Results.
const (
	ResultPass            Result = "pass"
	ResultFail            Result = "fail"
	ResultBudgetExhausted Result = "budget_exhausted" // random/swarm timeout
	ResultIncomplete      Result = "incomplete"       // exhaustive cap or timeout
	ResultError           Result = "error"
)

// Stop reasons.
const (
	StopRuns      = ""           // random/swarm: all --runs finished
	StopAfter     = "stop_after" // --stop-after distinct names reached
	StopTimeout   = "timeout"    // --timeout or cancellation
	StopMaxStates = "max_states" // exhaustive --max-states reached
	StopError     = "error"      // model misuse; see Report.Error
)

// Report is the explorer's part of the §15.2 JSON report. The CLI adds
// faultline_version, command, twin, exit_code, and shrinking results.
// Timing fields are Stats.DurationMS, Stats.RunsPerSec, and
// Stats.StatesPerSec; everything else except Config.Workers is
// deterministic.
type Report struct {
	Config     Config      `json:"config"`
	Result     Result      `json:"result"`
	Complete   *bool       `json:"complete,omitempty"` // exhaustive only
	StopReason string      `json:"stop_reason,omitempty"`
	Stats      Stats       `json:"stats"`
	Coverage   Coverage    `json:"coverage"`
	Violations []Violation `json:"violations"`
	Warnings   []string    `json:"warnings"`
	Corpus     any         `json:"corpus,omitempty"`
	Error      string      `json:"error,omitempty"`
}

// Config echoes the effective options.
type Config struct {
	Mode      Mode     `json:"mode"`
	Seed      uint64   `json:"seed"`
	Runs      int      `json:"runs"`
	Depth     int      `json:"depth"`
	Workers   int      `json:"workers"`
	Faults    []string `json:"faults"` // null: the model's own selection
	FaultRate float64  `json:"fault_rate"`
	StopAfter int      `json:"stop_after"`
	MaxStates int      `json:"max_states,omitempty"`
	TimeoutMS int64    `json:"timeout_ms"`
}

// Stats summarizes the work in the reported prefix (§8.5).
type Stats struct {
	RunsCompleted   int   `json:"runs_completed"`
	StatesChecked   int64 `json:"states_checked"`
	MaskedEnds      int   `json:"masked_ends"`
	LevelsCompleted int   `json:"levels_completed,omitempty"` // exhaustive
	DurationMS      int64 `json:"duration_ms"`
	RunsPerSec      int64 `json:"runs_per_sec"`
	StatesPerSec    int64 `json:"states_per_sec"`
}

// Coverage is the §8.8 coverage section. Maps marshal with sorted keys.
type Coverage struct {
	Actions    map[string]Count          `json:"actions"`
	Faults     map[string]Count          `json:"faults"` // keyed by fault event type
	Invariants map[string]InvariantCount `json:"invariants"`
	Unreached  []string                  `json:"unreached"` // actions that never fired, declaration order
}

// Count is an enabled/fired pair.
type Count struct {
	Enabled int64 `json:"enabled"`
	Fired   int64 `json:"fired"`
}

// InvariantCount counts states an invariant was checked in.
type InvariantCount struct {
	Checked int64 `json:"checked"`
}

// Violation is one unshrunk counterexample (§15.2). Later phases fill in
// original_length, minimal, trace_file, and steps.
type Violation struct {
	Invariant string         `json:"invariant"` // violation name (§5.3)
	Kind      string         `json:"kind"`      // invariant | deadlock | model_error | fail
	Run       *int           `json:"run,omitempty"`
	Seed      *uint64        `json:"seed,omitempty"` // run seed, random/swarm only
	Length    int            `json:"length"`
	Trace     []twinrt.Event `json:"trace"`
	StateHash string         `json:"state_hash"` // xxh3-128 of the final state's encoding
	Refs      []string       `json:"refs"`
	Detail    string         `json:"detail,omitempty"`
}

func configOf(o Options) Config {
	c := Config{
		Mode: o.Mode, Seed: o.Seed, Runs: o.Runs, Depth: o.Depth, Workers: o.Workers,
		FaultRate: o.FaultRate, StopAfter: o.StopAfter, TimeoutMS: o.Timeout.Milliseconds(),
	}
	if o.Faults != nil {
		c.Faults = append([]string{}, o.Faults...)
	}
	if o.Mode == ModeExhaustive {
		c.MaxStates = o.MaxStates
		c.Runs = 0
	}
	return c
}

// record adds v (found with trace at the given final state) to the report
// if its name is new, and reports whether --stop-after is now reached.
func (e *explorer) record(rep *Report, v twinrt.Violation, run *int, trace []twinrt.Event, stateHash string) bool {
	if e.seen == nil {
		e.seen = map[string]bool{}
	}
	if e.seen[v.Name] {
		return false
	}
	e.seen[v.Name] = true
	refs := v.Refs
	if refs == nil {
		refs = []string{}
	}
	out := Violation{
		Invariant: v.Name, Kind: v.Kind, Run: run, Length: len(trace),
		Trace: append([]twinrt.Event{}, trace...), StateHash: stateHash, Refs: refs, Detail: v.Detail,
	}
	if run != nil {
		seed := twinrt.RunSeed(e.opts.Seed, *run)
		out.Seed = &seed
	}
	rep.Violations = append(rep.Violations, out)
	return e.opts.StopAfter > 0 && len(e.seen) >= e.opts.StopAfter
}

// finish fills the result, stats, coverage, and warnings.
func (e *explorer) finish(rep *Report, corpusFailed bool, dur time.Duration) {
	rep.Stats.RunsCompleted = e.runsCompleted
	rep.Stats.StatesChecked = e.statesChecked
	rep.Stats.MaskedEnds = e.maskedEnds
	rep.Stats.DurationMS = dur.Milliseconds()
	if secs := dur.Seconds(); secs > 0 {
		rep.Stats.RunsPerSec = int64(float64(e.runsCompleted) / secs)
		rep.Stats.StatesPerSec = int64(float64(e.statesChecked) / secs)
	}
	rep.Coverage = e.cov.report(e.schema)
	for _, a := range rep.Coverage.Unreached {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("action %s never fired (unreached): its guard may be wrong or the model incomplete", a))
	}
	if rep.Result == ResultError {
		return
	}
	switch {
	case len(rep.Violations) > 0 || corpusFailed:
		rep.Result = ResultFail
	case rep.StopReason == StopTimeout && e.opts.Mode != ModeExhaustive:
		rep.Result = ResultBudgetExhausted
	case rep.StopReason == StopTimeout || rep.StopReason == StopMaxStates:
		rep.Result = ResultIncomplete
	default:
		rep.Result = ResultPass
	}
	if rep.StopReason == StopTimeout {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("time budget exhausted: report covers %s", e.prefixDesc(rep)))
	}
}

func (e *explorer) prefixDesc(rep *Report) string {
	if e.opts.Mode == ModeExhaustive {
		return fmt.Sprintf("%d completed BFS levels", rep.Stats.LevelsCompleted)
	}
	return fmt.Sprintf("runs 0..%d of %d", e.runsCompleted-1, e.opts.Runs)
}
