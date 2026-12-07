package cli

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dshills/faultline/internal/corpus"
	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/freeze"
	"github.com/dshills/faultline/internal/ir"
	"github.com/dshills/faultline/internal/report"
	"github.com/dshills/faultline/internal/version"
	"github.com/dshills/faultline/twinrt"
	"github.com/dshills/faultline/twinrt/explore"
)

func (a *App) runCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Compile if needed and explore the twin",
		Long: `Compile the twin if needed, replay the counterexample corpus
(.faultline/corpus), then explore with random, swarm, or exhaustive search
and fault injection. Violations are shrunk (unless --no-shrink), printed
with spec references, and saved to .faultline/corpus/<id>.trace.json.

Offline and deterministic: the same IR, seed, and flags (other than
--workers and --timeout) give the same report, unless --timeout cuts the
run short. The seed is always printed.

Exits 0 when no violation is found, 1 on an invariant violation, deadlock,
or failing corpus trace, 4 on a model or build error.`,
		Example: `  faultline run
  faultline run --seed 1 --runs 200000 --depth 40
  faultline run --mode exhaustive --max-states 500000
  faultline run --faults none --stop-after 0 --format json --out report.json`,
		Args: cobra.NoArgs,
	}
	exploreFlags(cmd)
	cmd.RunE = a.run(func(cmd *cobra.Command, _ []string) error {
		o, err := a.exploreOptions(cmd)
		if err != nil {
			return err
		}
		return a.explore(cmd.Context(), "run", o)
	})
	return cmd
}

// exploreOpts is the harness explore options record (§5.3).
type exploreOpts struct {
	Mode      string    `json:"mode"`
	Seed      uint64    `json:"seed"`
	Runs      int       `json:"runs"`
	Depth     int       `json:"depth"`
	Workers   int       `json:"workers"`
	TimeoutMS int64     `json:"timeout_ms"`
	MaxStates int       `json:"max_states"`
	Faults    *[]string `json:"faults"`
	FaultRate float64   `json:"fault_rate"`
	StopAfter int       `json:"stop_after"`
	NoShrink  bool      `json:"no_shrink"`
}

// exploreOptions resolves the §5.3 flags over config defaults. Every
// problem is a usage error, detected before any other work (§5.4).
func (a *App) exploreOptions(cmd *cobra.Command) (exploreOpts, error) {
	f := cmd.Flags()
	ex := a.Settings.Explore
	o := exploreOpts{
		Mode: ex.Mode, Runs: ex.Runs, Depth: ex.Depth, FaultRate: ex.FaultRate,
		TimeoutMS: ex.Timeout.Std().Milliseconds(),
	}
	var errs []error
	if f.Changed("mode") {
		o.Mode, _ = f.GetString("mode")
	}
	switch explore.Mode(o.Mode) {
	case explore.ModeRandom, explore.ModeSwarm, explore.ModeExhaustive:
	default:
		errs = append(errs, fmt.Errorf("--mode %q: must be random, swarm, or exhaustive", o.Mode))
	}
	if f.Changed("runs") {
		o.Runs, _ = f.GetInt("runs")
	}
	if f.Changed("depth") {
		o.Depth, _ = f.GetInt("depth")
	}
	o.Workers, _ = f.GetInt("workers")
	o.MaxStates, _ = f.GetInt("max-states")
	o.StopAfter, _ = f.GetInt("stop-after")
	o.NoShrink, _ = f.GetBool("no-shrink")
	for _, c := range []struct {
		name string
		v    int
	}{{"runs", o.Runs}, {"depth", o.Depth}, {"workers", o.Workers}, {"stop-after", o.StopAfter}} {
		if c.v < 0 {
			errs = append(errs, fmt.Errorf("--%s must be >= 0, got %d", c.name, c.v))
		}
	}
	if o.MaxStates <= 0 {
		errs = append(errs, fmt.Errorf("--max-states must be > 0, got %d", o.MaxStates))
	}
	if f.Changed("timeout") {
		d, _ := f.GetDuration("timeout")
		if d < 0 {
			errs = append(errs, fmt.Errorf("--timeout must be >= 0, got %s", d))
		}
		o.TimeoutMS = d.Milliseconds()
	}
	if f.Changed("fault-rate") {
		o.FaultRate, _ = f.GetFloat64("fault-rate")
	}
	if !(o.FaultRate >= 0 && o.FaultRate <= 1) {
		errs = append(errs, fmt.Errorf("--fault-rate must be in [0, 1], got %v", o.FaultRate))
	}
	if f.Changed("faults") {
		v, _ := f.GetString("faults")
		faults, err := parseFaults(v)
		if err != nil {
			errs = append(errs, err)
		}
		o.Faults = &faults
	}
	if err := errors.Join(errs...); err != nil {
		return o, exitcode.Wrap(exitcode.Usage, err)
	}
	if a.Settings.SeedSet {
		o.Seed = a.Settings.Seed
	} else {
		o.Seed = randomSeed()
	}
	return o, nil
}

// parseFaults parses --faults: a comma-separated list of fault kinds, or
// "none" for no faults (restart stays possible, §6.10).
func parseFaults(v string) ([]string, error) {
	v = strings.TrimSpace(v)
	if v == "none" {
		return []string{}, nil
	}
	if v == "" {
		return nil, errors.New(`--faults: empty list (use "none" to disable all faults)`)
	}
	var out []string
	for _, k := range strings.Split(v, ",") {
		k = strings.TrimSpace(k)
		switch {
		case k == "restart":
			return nil, errors.New("--faults: restart is not selectable; a down instance can always restart")
		case !slices.Contains(explore.FaultKinds, k):
			return nil, fmt.Errorf("--faults: unknown fault kind %q (choose from %s, or none)", k, strings.Join(explore.FaultKinds, ", "))
		case !slices.Contains(out, k):
			out = append(out, k)
		}
	}
	return out, nil
}

func randomSeed() uint64 {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return uint64(time.Now().UnixNano())
	}
	return binary.LittleEndian.Uint64(b[:])
}

// harnessExplore is the harness explore-mode report.
type harnessExplore struct {
	Explore struct {
		Config     json.RawMessage `json:"config"`
		Result     string          `json:"result"`
		Complete   *bool           `json:"complete"`
		StopReason string          `json:"stop_reason"`
		Stats      json.RawMessage `json:"stats"`
		Coverage   json.RawMessage `json:"coverage"`
		Violations []struct {
			Invariant string   `json:"invariant"`
			Kind      string   `json:"kind"`
			Run       *int     `json:"run"`
			Seed      *uint64  `json:"seed"`
			Length    int      `json:"length"`
			Refs      []string `json:"refs"`
			Detail    string   `json:"detail"`
		} `json:"violations"`
		Warnings []string             `json:"warnings"`
		Corpus   []report.CorpusEntry `json:"corpus"`
		Error    string               `json:"error"`
	} `json:"explore"`
	Shrunk      []harnessShrunk `json:"shrunk"`
	Interrupted bool            `json:"interrupted"`
}

// harnessShrunk is a (possibly shrunk) counterexample with its per-step
// diffs, as produced by the harness explore and shrink modes.
type harnessShrunk struct {
	Invariant string        `json:"invariant"`
	Steps     []report.Step `json:"steps"`
	Final     []struct {
		Name   string `json:"name"`
		Kind   string `json:"kind"`
		Detail string `json:"detail"`
	} `json:"final"`
	Trace          json.RawMessage `json:"trace"`
	OriginalLength int             `json:"original_length"`
	Length         int             `json:"length"`
	Minimal        bool            `json:"minimal"`
	Error          string          `json:"error"`
}

// detail returns the detail lines of the final violation named name.
func (s *harnessShrunk) detail(name, fallback string) []string {
	d := fallback
	for _, f := range s.Final {
		if f.Name == name && f.Detail != "" {
			d = f.Detail
			break
		}
	}
	return detailLines(d)
}

func detailLines(d string) []string {
	var out []string
	for _, l := range strings.Split(d, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// explore implements `run` (and the run half of `check`): compile, replay
// the counterexample corpus, explore, shrink, write new counterexamples to
// the corpus, record last-run.json, and report (§5.1, §11.2, §15).
func (a *App) explore(ctx context.Context, command string, o exploreOpts) error {
	if ctx == nil {
		ctx = context.Background()
	}
	// A previous passing record must not outlive a run that is interrupted
	// or fails before writing its own (§11.1): remove it first.
	if err := os.Remove(a.Layout.LastRun()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return exitcode.Wrap(exitcode.IO, fmt.Errorf("remove stale %s: %w", a.Layout.LastRun(), err))
	}
	c, err := a.compile(ctx)
	if err != nil {
		return err
	}
	files, badCorpus, corpusWarnings := a.loadCorpusFiles(corpus.Counterexamples)
	if !a.G.Quiet {
		budget := fmt.Sprintf("runs %d", o.Runs)
		if o.Mode == string(explore.ModeExhaustive) {
			budget = fmt.Sprintf("max-states %d", o.MaxStates)
		}
		_, _ = fmt.Fprintf(a.Stderr, "exploring %s: mode %s, seed %d, %s, depth %d\n", c.Twin.Name, o.Mode, o.Seed, budget, o.Depth)
	}
	ctx, stop := a.notifyContext(ctx)
	defer stop()
	pp := &progressPrinter{a: a, f: func(raw json.RawMessage) string {
		var p explore.Progress
		if json.Unmarshal(raw, &p) != nil {
			return ""
		}
		if o.Mode == string(explore.ModeExhaustive) {
			return fmt.Sprintf("level %d, %d states, %d violation(s)", p.Level, p.StatesChecked, p.Violations)
		}
		return fmt.Sprintf("%d runs, %d states, %d violation(s)", p.RunsCompleted, p.StatesChecked, p.Violations)
	}}
	raw, err := a.runHarness(ctx, harnessRun{
		Binary:   c.Harness.Binary,
		Options:  map[string]any{"mode": "explore", "ir_sha256": c.IRSHA256, "explore": o, "corpus": files},
		Progress: pp.record,
	})
	if err != nil {
		return err
	}
	var h harnessExplore
	if err := json.Unmarshal(raw, &h); err != nil {
		return internalErr(fmt.Errorf("decode harness report: %w", err))
	}
	interrupted := h.Interrupted || ctx.Err() != nil

	rep := report.Report{
		FaultlineVersion: version.Version,
		Command:          command,
		Twin:             report.Twin{Name: c.Twin.Name, IRSHA256: c.IRSHA256},
		Config:           h.Explore.Config,
		Result:           h.Explore.Result,
		Complete:         h.Explore.Complete,
		StopReason:       h.Explore.StopReason,
		Stats:            h.Explore.Stats,
		Coverage:         h.Explore.Coverage,
		Corpus:           mergeCorpus(h.Explore.Corpus, badCorpus),
		Warnings:         append(corpusWarnings, h.Explore.Warnings...),
		Error:            h.Explore.Error,
		Mode:             o.Mode,
		Seed:             o.Seed,
	}
	var errs []error
	actionRefs := irActionRefs(c.Twin)
	for i, v := range h.Explore.Violations {
		rv := report.Violation{
			Invariant: v.Invariant, Kind: v.Kind, Run: v.Run, Seed: v.Seed,
			OriginalLength: v.Length, Length: v.Length, Refs: v.Refs, Details: detailLines(v.Detail),
		}
		if i < len(h.Shrunk) {
			s := &h.Shrunk[i]
			rv.Length, rv.Minimal, rv.Steps = s.Length, s.Minimal, s.Steps
			rv.Details = s.detail(v.Invariant, v.Detail)
			if s.Error != "" {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("%s: counterexample not shrunk: %s", v.Invariant, s.Error))
			}
			if len(s.Trace) > 0 {
				path, err := a.writeCorpusTrace(s.Trace, false)
				if err != nil {
					errs = append(errs, err)
					rep.Warnings = append(rep.Warnings, err.Error())
				} else {
					rv.TraceFile = path
				}
			}
		}
		rv.ActionRefs = stepActionRefs(rv.Steps, actionRefs)
		rep.Violations = append(rep.Violations, rv)
	}

	switch {
	case interrupted:
		rep.Result = "interrupted"
		rep.Warnings = append(rep.Warnings, "interrupted: the report covers only the work finished before the signal")
		errs = append(errs, exitcode.Wrap(exitcode.Violation, errInterrupted))
	case rep.Result == string(explore.ResultFail):
		errs = append(errs, exitcode.Errorf(exitcode.Violation, "%s", failSummary(rep)))
	case rep.Result == string(explore.ResultError):
		errs = append(errs, internalErr(fmt.Errorf("exploration failed: %s", rep.Error)))
	}
	switch {
	case interrupted || rep.Result == string(explore.ResultError):
	case len(badCorpus) > 0:
		// Unreadable corpus traces were not replayed: freeze must not
		// treat this run as evidence (§11.1).
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("%d corpus trace(s) could not be read; this run is not recorded for freeze", len(badCorpus)))
	default:
		if err := a.writeLastRun(c, o, h); err != nil {
			_, _ = fmt.Fprintf(a.Stderr, "warning: %v\n", err)
		}
	}
	return a.finishReport(&rep, errs)
}

// finishReport sets the exit code, renders and emits the report, and
// returns the joined errors (lowest non-zero code wins, §5.4).
func (a *App) finishReport(rep *report.Report, errs []error) error {
	rep.ExitCode = exitcode.FromError(errors.Join(errs...))
	if err := a.emitReport(*rep, nil); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// emitReport renders rep as JSON (with extra top-level sections merged in)
// or as §15.1 text.
func (a *App) emitReport(rep report.Report, extra map[string]any) error {
	if a.G.Format == "json" {
		b, err := report.JSON(rep)
		if err != nil {
			return internalErr(err)
		}
		if len(extra) > 0 {
			var m map[string]json.RawMessage
			if err := json.Unmarshal(b, &m); err != nil {
				return internalErr(err)
			}
			for k, v := range extra {
				eb, err := json.Marshal(v)
				if err != nil {
					return internalErr(err)
				}
				m[k] = eb
			}
			return a.emitJSON(m)
		}
		return a.emit(b)
	}
	return a.emit([]byte(report.Text(rep, report.TextOptions{Color: a.color()})))
}

// color reports whether text output may use ANSI color: not disabled, not
// written to a file, and stdout is a terminal.
func (a *App) color() bool {
	if a.G.NoColor || a.G.Out != "" {
		return false
	}
	f, ok := a.Stdout.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func failSummary(rep report.Report) string {
	names := make([]string, 0, len(rep.Violations))
	for _, v := range rep.Violations {
		names = append(names, v.Invariant)
	}
	if len(names) == 0 {
		return "corpus traces still fail"
	}
	return "violation found: " + strings.Join(names, ", ")
}

// mergeCorpus combines harness corpus results with entries the CLI could
// not pass on, ordered by ID.
func mergeCorpus(h, local []report.CorpusEntry) []report.CorpusEntry {
	out := append(append([]report.CorpusEntry{}, h...), local...)
	slices.SortStableFunc(out, func(x, y report.CorpusEntry) int { return strings.Compare(x.ID, y.ID) })
	if len(out) == 0 {
		return nil
	}
	return out
}

// irActionRefs maps action names to their refs.
func irActionRefs(t *ir.Twin) map[string][]string {
	m := make(map[string][]string, len(t.Actions))
	for _, act := range t.Actions {
		refs := make([]string, 0, len(act.Refs))
		for _, r := range act.Refs {
			refs = append(refs, r.String())
		}
		m[act.Name] = refs
	}
	return m
}

// stepActionRefs lists each action in the steps once, in order of first
// appearance, with its refs (the §15.1 "Actions" line).
func stepActionRefs(steps []report.Step, refs map[string][]string) []report.NamedRefs {
	var out []report.NamedRefs
	seen := map[string]bool{}
	for _, s := range steps {
		var e struct {
			Action string `json:"action"`
		}
		if json.Unmarshal(s.Event, &e) != nil || e.Action == "" || seen[e.Action] {
			continue
		}
		seen[e.Action] = true
		out = append(out, report.NamedRefs{Name: e.Action, Refs: refs[e.Action]})
	}
	return out
}

// writeLastRun records the run for freeze (§11.1 conditions 2-3). It is a
// cache file: failure is only a warning.
func (a *App) writeLastRun(c *compiled, o exploreOpts, h harnessExplore) error {
	var st struct {
		RunsCompleted int `json:"runs_completed"`
	}
	_ = json.Unmarshal(h.Explore.Stats, &st)
	lr := &freeze.LastRun{
		FaultlineVersion: version.Version,
		TwinrtVersion:    twinrt.Version,
		IRSHA256:         c.IRSHA256,
		GeneratedSHA256:  c.GeneratedSHA256,
		Mode:             o.Mode,
		Seed:             o.Seed,
		Runs:             o.Runs,
		Depth:            o.Depth,
		Faults:           runFaults(c.Twin, o),
		Result:           h.Explore.Result,
		RunsCompleted:    st.RunsCompleted,
		Complete:         h.Explore.Complete != nil && *h.Explore.Complete,
		Violations:       len(h.Explore.Violations),
	}
	if lr.Mode == string(explore.ModeExhaustive) {
		lr.Runs = 0
	}
	if err := freeze.WriteLastRun(a.Layout.LastRun(), lr); err != nil {
		return fmt.Errorf("could not record %s: %w", a.Layout.LastRun(), err)
	}
	return nil
}

// runFaults lists the fault kinds the run could actually inject: none for
// a random or swarm run with --fault-rate 0, which never injects faults.
func runFaults(t *ir.Twin, o exploreOpts) []string {
	if o.Mode != string(explore.ModeExhaustive) && o.FaultRate == 0 {
		return []string{}
	}
	// A --faults selection overrides the IR's enable flags (§5.1) but can
	// name kinds the twin cannot exhibit at all (no crashable actor, no
	// channel, a zero per-run limit): keep only those it can.
	capable := capableFaults(t)
	out := []string{}
	for _, k := range effectiveFaults(t, o.Faults) {
		if capable[k] {
			out = append(out, k)
		}
	}
	return out
}

// capableFaults reports which fault kinds the twin's structure and per-run
// limits allow, whatever the enable flags say.
func capableFaults(t *ir.Twin) map[string]bool {
	f := t.Faults
	crash := len(t.CrashActors()) > 0 && f.CrashRestart.MaxPerRun > 0
	msgs := len(t.MessageFaultChannels()) > 0 && len(t.Channels) > 0 && f.Messages.MaxPerRun > 0
	return map[string]bool{
		explore.FaultCrash:        crash,
		explore.FaultPartialWrite: crash,
		explore.FaultGlobalCrash:  f.GlobalCrash.MaxPerRun > 0,
		explore.FaultDrop:         msgs,
		explore.FaultDuplicate:    msgs,
		explore.FaultReorder:      msgs,
	}
}

// effectiveFaults lists the fault kinds a run had enabled, in canonical
// order: the --faults selection, or what the IR enables (§6.10).
func effectiveFaults(t *ir.Twin, sel *[]string) []string {
	if sel != nil {
		out := []string{}
		for _, k := range explore.FaultKinds {
			if slices.Contains(*sel, k) {
				out = append(out, k)
			}
		}
		return out
	}
	f := t.Faults
	crash := len(t.CrashActors()) > 0 && f.CrashRestart.MaxPerRun > 0
	msgs := len(t.MessageFaultChannels()) > 0 && len(t.Channels) > 0 && f.Messages.MaxPerRun > 0
	on := map[string]bool{
		explore.FaultCrash:        crash,
		explore.FaultPartialWrite: crash && f.PartialWrite.Enabled,
		explore.FaultGlobalCrash:  f.GlobalCrash.Enabled && f.GlobalCrash.MaxPerRun > 0,
		explore.FaultDrop:         msgs && f.Messages.Drop,
		explore.FaultDuplicate:    msgs && f.Messages.Duplicate,
		explore.FaultReorder:      msgs && f.Messages.Reorder,
	}
	out := []string{}
	for _, k := range explore.FaultKinds {
		if on[k] {
			out = append(out, k)
		}
	}
	return out
}
