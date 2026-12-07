package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/dshills/faultline/internal/build"
	"github.com/dshills/faultline/internal/corpus"
	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/freeze"
	"github.com/dshills/faultline/internal/ir"
	"github.com/dshills/faultline/internal/report"
	"github.com/dshills/faultline/internal/shellwords"
	"github.com/dshills/faultline/internal/version"
)

func (a *App) conformCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "conform",
		Short: "Differential-test an implementation against the frozen twin",
		Long: `Drive the real implementation through an adapter and compare its return
values and observable state with the frozen twin, step by step. Corpus
traces are replayed first, then --runs random traces from --seed.

Exactly one adapter is required:
  --cmd "<command>"     subprocess adapter speaking the JSONL protocol
                        (conformance/protocol.schema.json); split with POSIX
                        shell-word rules, no shell is invoked
  --go-test <pattern>   runs go test -json -run <pattern> ./... in the project
                        root; the test calls conformance.Run with a Go adapter
                        (--runs, --depth, --seed, --step-timeout are ignored;
                        set conformance.Options in the test instead)

Requires a fresh .faultline/faultline.lock (see freeze): no lock, or a
changed twin or generated file, exits 5. Spec or plan drift since freeze is
only a warning unless --strict is given.

Exits 1 on divergence, adapter error, or twin failure; 7 when go test fails
for a reason other than a conformance result.`,
		Example: `  faultline conform --cmd ./bin/adapter
  faultline conform --cmd "python3 adapter.py" --runs 500 --seed 7 --step-timeout 10s
  faultline conform --go-test TestConformance`,
		Args: cobra.NoArgs,
	}
	f := cmd.Flags()
	f.String("cmd", "", "subprocess adapter command")
	f.String("go-test", "", "run go test -run <pattern> with the Go adapter")
	f.Bool("strict", false, "fail on spec/plan drift since freeze")
	f.Duration("step-timeout", 0, "per-request adapter timeout (default from config)")
	f.Int("runs", 0, "random conformance runs (default from config)")
	f.Int("depth", 0, "events per conformance run (default from config)")
	f.Uint64("seed", 0, "master seed (default random)")
	cmd.RunE = a.run(func(cmd *cobra.Command, _ []string) error {
		o, err := a.conformOptions(cmd)
		if err != nil {
			return err
		}
		return a.conform(cmd.Context(), o)
	})
	return cmd
}

// conformOpts are the resolved conform flags.
type conformOpts struct {
	Argv        []string
	CmdLine     string
	GoTest      string
	Strict      bool
	Runs, Depth int
	Seed        uint64
	StepTimeout time.Duration
	// ignored lists flags given with --go-test that only the subprocess
	// adapter uses.
	ignored []string
}

// conformOptions resolves and checks the conform flags; every problem is
// a usage error (§5.4).
func (a *App) conformOptions(cmd *cobra.Command) (conformOpts, error) {
	f := cmd.Flags()
	var o conformOpts
	o.CmdLine, _ = f.GetString("cmd")
	o.GoTest, _ = f.GetString("go-test")
	o.Strict, _ = f.GetBool("strict")
	cf := a.Settings.Conform
	o.Runs, o.Depth, o.StepTimeout = cf.Runs, cf.Depth, cf.StepTimeout.Std()
	var errs []error
	if f.Changed("runs") {
		o.Runs, _ = f.GetInt("runs")
		if o.Runs <= 0 {
			errs = append(errs, fmt.Errorf("--runs must be > 0, got %d", o.Runs))
		}
	}
	if f.Changed("depth") {
		o.Depth, _ = f.GetInt("depth")
		if o.Depth <= 0 {
			errs = append(errs, fmt.Errorf("--depth must be > 0, got %d", o.Depth))
		}
	}
	if f.Changed("step-timeout") {
		o.StepTimeout, _ = f.GetDuration("step-timeout")
		if o.StepTimeout <= 0 {
			errs = append(errs, fmt.Errorf("--step-timeout must be > 0, got %s", o.StepTimeout))
		}
	}
	cmdSet, goSet := f.Changed("cmd"), f.Changed("go-test")
	switch {
	case cmdSet && goSet:
		errs = append(errs, errors.New("--cmd and --go-test are mutually exclusive"))
	case !cmdSet && !goSet:
		errs = append(errs, errors.New("one of --cmd or --go-test is required"))
	case cmdSet:
		argv, err := shellwords.Split(o.CmdLine)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("--cmd: %w", err))
		case len(argv) == 0:
			errs = append(errs, errors.New("--cmd: empty command"))
		}
		o.Argv = argv
	case strings.TrimSpace(o.GoTest) == "":
		errs = append(errs, errors.New("--go-test: empty pattern"))
	default:
		for _, n := range []string{"runs", "depth", "seed", "step-timeout"} {
			if f.Changed(n) {
				o.ignored = append(o.ignored, "--"+n)
			}
		}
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

// conform implements `faultline conform` (§12): the freeze gate (§11.3),
// then the subprocess adapter through the harness or `go test`.
func (a *App) conform(ctx context.Context, o conformOpts) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var warnings []string
	irSHA, name := "", ""
	if t, err := ir.Load(a.Layout.Twin()); err == nil {
		irSHA, name = ir.Hash(t), t.Name
	}
	st, err := freeze.Evaluate(freeze.Current{LockPath: a.Layout.Lock(), IRSHA256: irSHA, GeneratedPath: a.generatedPath(), Root: a.Layout.Root})
	if err != nil {
		return err
	}
	w, err := freeze.Gate(st, o.Strict)
	if err != nil {
		return err
	}
	if w != "" {
		warnings = append(warnings, w)
		if !a.G.Quiet {
			_, _ = fmt.Fprintf(a.Stderr, "warning: %s\n", w)
		}
	}
	if o.GoTest != "" {
		return a.conformGoTest(ctx, o, report.Twin{Name: name, IRSHA256: irSHA}, warnings)
	}
	return a.conformCmdAdapter(ctx, o, warnings)
}

// conformSection is the "conform" section of the JSON report.
type conformSection struct {
	Adapter     string               `json:"adapter"` // "cmd" or "go_test"
	Command     []string             `json:"command,omitempty"`
	Session     json.RawMessage      `json:"session,omitempty"`
	Unsupported []string             `json:"unsupported,omitempty"`
	Skipped     []report.CorpusEntry `json:"skipped,omitempty"`
	TraceFile   string               `json:"trace_file,omitempty"`
	GoTest      *goTestResult        `json:"go_test,omitempty"`
}

// harnessConform is the harness conform-mode report.
type harnessConform struct {
	Session          json.RawMessage      `json:"session"`
	Unsupported      []string             `json:"unsupported"`
	Skipped          []report.CorpusEntry `json:"skipped"`
	DivergenceTrace  json.RawMessage      `json:"divergence_trace"`
	TwinFailureTrace json.RawMessage      `json:"twin_failure_trace"`
	Error            string               `json:"error"`
}

// session is the subset of twinrt/conform.Report the CLI renders.
type session struct {
	Result              string `json:"result"`
	Seed                uint64 `json:"seed"`
	RunsCompleted       int    `json:"runs_completed"`
	Steps               int64  `json:"steps"`
	CapabilityExhausted int    `json:"capability_exhausted"`
	Corpus              []struct {
		ID          string `json:"id"`
		Disposition string `json:"disposition"`
	} `json:"corpus"`
	Divergence *struct {
		Run            int                                `json:"run"`
		CorpusID       string                             `json:"corpus_id"`
		Step           int                                `json:"step"`
		Path           string                             `json:"path"`
		OriginalLength int                                `json:"original_length"`
		Length         int                                `json:"length"`
		Minimal        bool                               `json:"minimal"`
		ShrinkError    string                             `json:"shrink_error"`
		Trace          struct{ Events []json.RawMessage } `json:"trace"`
		Expected       []struct {
			Diff []struct {
				Path     string          `json:"path"`
				Expected json.RawMessage `json:"expected"`
				Actual   json.RawMessage `json:"actual"`
			} `json:"diff"`
		} `json:"expected"`
	} `json:"divergence"`
	TwinFailure *struct {
		Run       int    `json:"run"`
		CorpusID  string `json:"corpus_id"`
		Violation struct {
			Name   string   `json:"name"`
			Kind   string   `json:"kind"`
			Refs   []string `json:"refs"`
			Detail string   `json:"detail"`
		} `json:"violation"`
		OriginalLength int                                `json:"original_length"`
		Length         int                                `json:"length"`
		Minimal        bool                               `json:"minimal"`
		Trace          struct{ Events []json.RawMessage } `json:"trace"`
	} `json:"twin_failure"`
	AdapterError *struct {
		Run     int    `json:"run"`
		Step    int    `json:"step"`
		Op      string `json:"op"`
		Message string `json:"message"`
		Timeout bool   `json:"timeout"`
		During  string `json:"during"`
	} `json:"adapter_error"`
}

// conformCmdAdapter runs the harness in conform mode against the
// subprocess adapter (PLAN.md Phase 12 Execution Architecture).
func (a *App) conformCmdAdapter(ctx context.Context, o conformOpts, warnings []string) error {
	c, err := a.compile(ctx)
	if err != nil {
		return err
	}
	files, bad, corpusWarnings := a.loadCorpusFiles(corpus.All)
	warnings = append(warnings, corpusWarnings...)
	if !a.G.Quiet {
		_, _ = fmt.Fprintf(a.Stderr, "conformance: %s against %s: seed %d, runs %d, depth %d\n", strings.Join(o.Argv, " "), c.Twin.Name, o.Seed, o.Runs, o.Depth)
	}
	ctx, stop := a.notifyContext(ctx)
	defer stop()
	pp := &progressPrinter{a: a, f: func(raw json.RawMessage) string {
		var p struct {
			Runs  int   `json:"runs_completed"`
			Steps int64 `json:"steps"`
		}
		if json.Unmarshal(raw, &p) != nil {
			return ""
		}
		return fmt.Sprintf("%d runs, %d steps", p.Runs, p.Steps)
	}}
	raw, err := a.runHarness(ctx, harnessRun{
		Binary: c.Harness.Binary,
		Options: map[string]any{
			"mode": "conform", "ir_sha256": c.IRSHA256, "corpus": files,
			"conform": map[string]any{
				"argv": o.Argv, "dir": a.Layout.Root, "runs": o.Runs, "depth": o.Depth,
				"seed": o.Seed, "step_timeout_ms": o.StepTimeout.Milliseconds(),
			},
		},
		Progress:   pp.record,
		PassStderr: true,
	})
	if err != nil {
		return err
	}
	var h harnessConform
	if err := json.Unmarshal(raw, &h); err != nil {
		return internalErr(fmt.Errorf("decode harness report: %w", err))
	}
	if h.Error != "" || len(h.Session) == 0 || string(h.Session) == "null" {
		msg := h.Error
		if msg == "" {
			msg = "no session report"
		}
		return internalErr(fmt.Errorf("conformance engine: %s", msg))
	}
	var s session
	if err := json.Unmarshal(h.Session, &s); err != nil {
		return internalErr(fmt.Errorf("decode conformance session: %w", err))
	}

	rep := report.Report{
		FaultlineVersion: version.Version, Command: "conform",
		Twin:     report.Twin{Name: c.Twin.Name, IRSHA256: c.IRSHA256},
		Config:   mustJSON(map[string]any{"seed": s.Seed, "runs": o.Runs, "depth": o.Depth}),
		Stats:    mustJSON(map[string]any{"runs_completed": s.RunsCompleted, "steps": s.Steps, "capability_exhausted": s.CapabilityExhausted}),
		Warnings: warnings,
		Seed:     s.Seed,
	}
	sec := conformSection{Adapter: "cmd", Command: o.Argv, Session: h.Session, Unsupported: h.Unsupported, Skipped: mergeCorpus(h.Skipped, bad)}
	var errs []error
	if hasJSON(h.DivergenceTrace) {
		p, err := a.writeCorpusTrace(h.DivergenceTrace, true)
		if err != nil {
			errs = append(errs, err)
			rep.Warnings = append(rep.Warnings, err.Error())
		}
		sec.TraceFile = p
	}
	if hasJSON(h.TwinFailureTrace) && s.TwinFailure != nil {
		p, err := a.writeCorpusTrace(h.TwinFailureTrace, false)
		if err != nil {
			errs = append(errs, err)
			rep.Warnings = append(rep.Warnings, err.Error())
		}
		sec.TraceFile = p
		tf := s.TwinFailure
		steps := make([]report.Step, 0, len(tf.Trace.Events))
		for i, ev := range tf.Trace.Events {
			steps = append(steps, report.Step{Index: i + 1, Event: ev})
		}
		rep.Violations = append(rep.Violations, report.Violation{
			Invariant: tf.Violation.Name, Kind: tf.Violation.Kind, OriginalLength: tf.OriginalLength,
			Length: tf.Length, Minimal: tf.Minimal, TraceFile: p, Steps: steps, Refs: tf.Violation.Refs,
			Details: detailLines(tf.Violation.Detail),
		})
	}
	switch s.Result {
	case "pass":
		rep.Result = "pass"
	case "interrupted":
		rep.Result = "interrupted"
		errs = append(errs, exitcode.Wrap(exitcode.Violation, errInterrupted))
	default: // divergence, adapter_error, twin_failure (§5.4: all exit 1)
		rep.Result = "fail"
		errs = append(errs, exitcode.Errorf(exitcode.Violation, "conformance %s", strings.ReplaceAll(s.Result, "_", " ")))
	}
	rep.ExitCode = exitcode.FromError(errors.Join(errs...))
	var emitErr error
	if a.G.Format == "json" {
		emitErr = a.emitReport(rep, map[string]any{"conform": sec})
	} else {
		emitErr = a.emit([]byte(conformText(c, &s, sec, rep.Warnings)))
	}
	if emitErr != nil {
		errs = append(errs, emitErr)
	}
	return errors.Join(errs...)
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("{}")
	}
	return b
}

// conformText renders a subprocess conformance session.
func conformText(c *compiled, s *session, sec conformSection, warnings []string) string {
	var b strings.Builder
	ctx := fmt.Sprintf("seed %d   twin %s (ir %s)", s.Seed, c.Twin.Name, short(c.IRSHA256))
	switch s.Result {
	case "pass":
		fmt.Fprintf(&b, "PASS  conformance: %d runs, %d steps, no divergence\n      %s\n", s.RunsCompleted, s.Steps, ctx)
	case "interrupted":
		fmt.Fprintf(&b, "INTERRUPTED  conformance stopped after %d runs\n      %s\n", s.RunsCompleted, ctx)
	case "divergence":
		d := s.Divergence
		where := fmt.Sprintf("run %d", d.Run)
		if d.CorpusID != "" {
			where = "corpus trace " + d.CorpusID
		}
		if d.Step == 0 {
			fmt.Fprintf(&b, "FAIL  divergence in the initial state on %s (%s)\n      %s\n\n", d.Path, where, ctx)
		} else {
			shrunk := ""
			if d.OriginalLength != d.Length {
				shrunk = fmt.Sprintf(" (shrunk from %d)", d.OriginalLength)
			}
			fmt.Fprintf(&b, "FAIL  divergence on %s after %d %s%s\n      %s   %s\n\n", d.Path, d.Length, plural(d.Length, "event"), shrunk, where, ctx)
		}
		b.WriteString("  #  event\n  0  (init)\n")
		for i, ev := range d.Trace.Events {
			fmt.Fprintf(&b, "  %-3d%s\n", i+1, report.EventText(ev))
		}
		for i, ex := range d.Expected {
			if len(d.Expected) > 1 {
				fmt.Fprintf(&b, "     twin outcome %d:\n", i+1)
			}
			for _, df := range ex.Diff {
				fmt.Fprintf(&b, "     ✗ %s: twin %s, implementation %s\n", df.Path, report.ValueText(df.Expected), report.ValueText(df.Actual))
			}
		}
		b.WriteByte('\n')
		fmt.Fprintf(&b, "  %-10s %s\n", "Minimal", yesNo(d.Minimal))
		if d.ShrinkError != "" {
			fmt.Fprintf(&b, "  %-10s %s\n", "Shrink", d.ShrinkError)
		}
		if sec.TraceFile != "" {
			fmt.Fprintf(&b, "  %-10s %s\n", "Trace", sec.TraceFile)
		}
	case "twin_failure":
		tf := s.TwinFailure
		fmt.Fprintf(&b, "FAIL  twin failure: %s (%s) after %d %s; the frozen twin is wrong, not the implementation\n      %s\n\n",
			tf.Violation.Name, tf.Violation.Kind, tf.Length, plural(tf.Length, "event"), ctx)
		b.WriteString("  #  event\n  0  (init)\n")
		for i, ev := range tf.Trace.Events {
			fmt.Fprintf(&b, "  %-3d%s\n", i+1, report.EventText(ev))
		}
		for _, l := range detailLines(tf.Violation.Detail) {
			fmt.Fprintf(&b, "         %s\n", l)
		}
		if sec.TraceFile != "" {
			fmt.Fprintf(&b, "\n  %-10s faultline replay %s\n", "Replay", sec.TraceFile)
		}
	case "adapter_error":
		ae := s.AdapterError
		kind := "adapter error"
		if ae.Timeout {
			kind = "adapter timeout"
		}
		where := fmt.Sprintf("run %d, after %d %s", ae.Run, ae.Step, plural(ae.Step, "event"))
		if ae.Run < 0 {
			where = "before any run"
		}
		fmt.Fprintf(&b, "FAIL  %s in %s (%s): %s\n      %s\n", kind, ae.Op, where, ae.Message, ctx)
	default:
		fmt.Fprintf(&b, "%s\n      %s\n", strings.ToUpper(s.Result), ctx)
	}
	if s.CapabilityExhausted > 0 {
		fmt.Fprintf(&b, "\n  %d run(s) ended early: only unsupported events were enabled (capability_exhausted)\n", s.CapabilityExhausted)
	}
	counts := map[string]int{}
	for _, e := range s.Corpus {
		counts[e.Disposition]++
	}
	for _, e := range sec.Skipped {
		counts[e.Disposition]++
	}
	if len(counts) > 0 {
		keys := make([]string, 0, len(counts))
		for k := range counts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%d %s", counts[k], k))
		}
		fmt.Fprintf(&b, "\n  Corpus     %s\n", strings.Join(parts, ", "))
	}
	for _, w := range warnings {
		fmt.Fprintf(&b, "\n  warning: %s\n", w)
	}
	return b.String()
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// goTestResult is the outcome of `conform --go-test`.
type goTestResult struct {
	Pattern  string           `json:"pattern"`
	Results  []goTestLine     `json:"results"`
	Failures []string         `json:"failures"`
	Problems []string         `json:"problems"`
	Tests    int              `json:"tests_run"`
	Exit     int              `json:"go_test_exit"`
	lines    map[string][]int // test key -> indexes into Results
	// buildFailures counts package-level failures with no failing test.
	buildFailures int
}

// goTestLine is one FAULTLINE-RESULT line with where it was logged.
type goTestLine struct {
	Package   string  `json:"package"`
	Test      string  `json:"test"`
	Result    string  `json:"result"`
	TraceFile *string `json:"trace_file"`
	Seed      uint64  `json:"seed,omitempty"`
	Message   string  `json:"message,omitempty"`
}

// resultPrefix starts the conformance.Run result line (§12.3).
const resultPrefix = "FAULTLINE-RESULT "

// goTestEnv is the environment of `go test`: the invocation environment
// with GOPROXY=off, GOFLAGS=-mod=mod and GOTOOLCHAIN=local replacing any
// inherited values (PLAN.md Phase 12).
func (a *App) goTestEnv() []string {
	drop := map[string]bool{"GOPROXY": true, "GOFLAGS": true, "GOTOOLCHAIN": true}
	var out []string
	for _, kv := range a.environ() {
		k, _, _ := strings.Cut(kv, "=")
		if !drop[k] {
			out = append(out, kv)
		}
	}
	return append(out, "GOPROXY=off", "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local")
}

// conformGoTest implements `conform --go-test` (§12.3): exit 0 when all
// tests pass, 1 for any non-pass FAULTLINE-RESULT, 7 for a build failure,
// no matching test, or a failing test without a result line.
func (a *App) conformGoTest(ctx context.Context, o conformOpts, twin report.Twin, warnings []string) error {
	for _, f := range o.ignored {
		w := f + " has no effect with --go-test; set conformance.Options in the test"
		warnings = append(warnings, w)
		if !a.G.Quiet {
			_, _ = fmt.Fprintf(a.Stderr, "warning: %s\n", w)
		}
	}
	tc, err := build.DetectToolchain(ctx, a.getenv, exec.LookPath)
	if err != nil {
		return err
	}
	ctx, stop := a.notifyContext(ctx)
	defer stop()
	cmd := exec.CommandContext(ctx, tc.Path, "test", "-json", "-count=1", "-run", o.GoTest, "./...")
	cmd.Dir = a.Layout.Root
	cmd.Env = a.goTestEnv()
	cmd.WaitDelay = harnessKillDelay
	// go test and the test binaries it starts share a new process group,
	// so cancellation stops all of them, not just the go command.
	setProcessGroup(cmd)
	cmd.Cancel = func() error {
		signalProcessGroup(cmd.Process.Pid, syscall.SIGTERM)
		time.AfterFunc(harnessKillDelay, func() { killProcessGroup(cmd.Process.Pid) })
		return nil
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	// An io.Pipe (not StdoutPipe) lets WaitDelay close stdout when a test's
	// descendant keeps it open, so parsing always finishes.
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	if !a.G.Quiet {
		_, _ = fmt.Fprintf(a.Stderr, "conformance: go test -json -run %s ./...\n", o.GoTest)
	}
	if err := cmd.Start(); err != nil {
		return exitcode.Errorf(exitcode.External, "start go test: %v", err)
	}
	parsed := make(chan *goTestResult, 1)
	go func() {
		defer func() { _ = pr.Close() }()
		parsed <- parseGoTest(pr)
	}()
	waitErr := cmd.Wait()
	_ = pw.Close()
	res := <-parsed
	res.Pattern = o.GoTest
	var ee *exec.ExitError
	switch {
	case waitErr == nil:
	case errors.As(waitErr, &ee):
		res.Exit = ee.ExitCode()
	default:
		res.Exit = -1
		res.Problems = append(res.Problems, fmt.Sprintf("go test: %v", waitErr))
	}
	if s := strings.TrimSpace(stderr.String()); s != "" {
		res.Problems = append(res.Problems, s)
	}

	var errs []error
	if ctx.Err() != nil {
		errs = append(errs, exitcode.Wrap(exitcode.Violation, errInterrupted))
	}
	nonPass := 0
	for _, l := range res.Results {
		if l.Result != "pass" {
			nonPass++
		}
	}
	if nonPass > 0 {
		errs = append(errs, exitcode.Errorf(exitcode.Violation, "conformance failed in %d test(s)", nonPass))
	}
	if res.buildFailures > 0 || (res.Exit != 0 && strings.TrimSpace(stderr.String()) != "") {
		errs = append(errs, exitcode.Errorf(exitcode.External, "go test failed to build or run: %s", firstLine(res.Problems)))
	}
	if res.Tests == 0 {
		errs = append(errs, exitcode.Errorf(exitcode.External, "go test: no test matched -run %q", o.GoTest))
	} else if len(res.Results) == 0 {
		errs = append(errs, exitcode.Errorf(exitcode.External, "go test: no test matching -run %q produced a FAULTLINE-RESULT line", o.GoTest))
	}
	if unexplained := res.unexplained(); len(unexplained) > 0 {
		errs = append(errs, exitcode.Errorf(exitcode.External, "go test: %s failed without a FAULTLINE-RESULT line", strings.Join(unexplained, ", ")))
	}
	if res.Exit != 0 && len(errs) == 0 {
		errs = append(errs, exitcode.Errorf(exitcode.External, "go test exited with status %d", res.Exit))
	}

	rep := report.Report{
		FaultlineVersion: version.Version, Command: "conform", Twin: twin,
		Warnings: warnings, Result: "pass",
	}
	if len(errs) > 0 {
		rep.Result = "fail"
	}
	if ctx.Err() != nil {
		rep.Result = "interrupted"
	}
	rep.ExitCode = exitcode.FromError(errors.Join(errs...))
	if res.Results == nil {
		res.Results = []goTestLine{}
	}
	var emitErr error
	if a.G.Format == "json" {
		emitErr = a.emitReport(rep, map[string]any{"conform": conformSection{Adapter: "go_test", GoTest: res}})
	} else {
		emitErr = a.emit([]byte(goTestText(res, rep)))
	}
	if emitErr != nil {
		errs = append(errs, emitErr)
	}
	return errors.Join(errs...)
}

func firstLine(ss []string) string {
	if len(ss) == 0 {
		return ""
	}
	l, _, _ := strings.Cut(ss[0], "\n")
	return l
}

// testEvent is one `go test -json` record.
type testEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
	Output  string `json:"Output"`
}

// parseGoTest reads `go test -json` output and collects result lines,
// failed tests, and package-level failures (build errors).
func parseGoTest(r io.Reader) *goTestResult {
	res := &goTestResult{lines: map[string][]int{}}
	output := map[string]*strings.Builder{} // package or package/test -> output
	failedTests := map[string]bool{}
	pending := map[string]string{} // package/test -> unterminated output
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	for sc.Scan() {
		var ev testEvent
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			// Not a JSON event (e.g. a build error printed directly).
			res.Problems = append(res.Problems, sc.Text())
			continue
		}
		key := ev.Package
		if ev.Test != "" {
			key += " " + ev.Test
		}
		if ev.Test != "" && (ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip") && pending[key] != "" {
			res.resultLine(key, ev.Package, ev.Test, pending[key])
			delete(pending, key)
		}
		switch ev.Action {
		case "run":
			if ev.Test != "" {
				res.Tests++
			}
		case "output", "build-output":
			if output[key] == nil {
				output[key] = &strings.Builder{}
			}
			output[key].WriteString(ev.Output)
			if ev.Test == "" {
				continue
			}
			// test2json may split a long printed line across events:
			// reassemble complete lines per test before parsing them.
			pending[key] += ev.Output
			for {
				line, rest, ok := strings.Cut(pending[key], "\n")
				if !ok {
					break
				}
				pending[key] = rest
				res.resultLine(key, ev.Package, ev.Test, line)
			}
		case "fail", "build-fail":
			if ev.Test != "" {
				failedTests[key] = true
				continue
			}
			// A package failure with no failing test is a build or setup
			// failure (or a TestMain failure).
			if !hasTestIn(failedTests, ev.Package) {
				msg := "package " + ev.Package + " failed"
				if out := output[key]; out != nil && strings.TrimSpace(out.String()) != "" {
					msg += ":\n" + strings.TrimSpace(out.String())
				}
				res.Problems = append(res.Problems, msg)
				res.buildFailures++
			}
		}
	}
	if err := sc.Err(); err != nil {
		// Keep draining so go test never blocks writing to the pipe, and
		// count the unread output as a build/run failure.
		res.Problems = append(res.Problems, fmt.Sprintf("read go test output: %v", err))
		res.buildFailures++
		_, _ = io.Copy(io.Discard, r)
	}
	for k := range failedTests {
		res.Failures = append(res.Failures, k)
	}
	sort.Strings(res.Failures)
	return res
}

func hasTestIn(failed map[string]bool, pkg string) bool {
	for k := range failed {
		if strings.HasPrefix(k, pkg+" ") {
			return true
		}
	}
	return false
}

// unexplained returns failed tests with no FAULTLINE-RESULT line logged by
// the test itself, one of its subtests, or one of its parents.
func (r *goTestResult) unexplained() []string {
	var out []string
	for _, f := range r.Failures {
		explained := false
		for k := range r.lines {
			if k == f || strings.HasPrefix(k, f+"/") || strings.HasPrefix(f, k+"/") {
				explained = true
				break
			}
		}
		if !explained {
			out = append(out, f)
		}
	}
	return out
}

// goTestText renders a --go-test session.
func goTestText(res *goTestResult, rep report.Report) string {
	var b strings.Builder
	switch rep.Result {
	case "pass":
		fmt.Fprintf(&b, "PASS  conformance via go test -run %s: %d result(s), all pass\n", res.Pattern, len(res.Results))
	default:
		fmt.Fprintf(&b, "%s  conformance via go test -run %s\n", strings.ToUpper(rep.Result), res.Pattern)
	}
	for _, l := range res.Results {
		fmt.Fprintf(&b, "  %-14s %s %s", l.Result, l.Package, l.Test)
		if l.TraceFile != nil {
			fmt.Fprintf(&b, "  trace %s", *l.TraceFile)
		}
		if l.Message != "" {
			fmt.Fprintf(&b, "  (%s)", l.Message)
		}
		b.WriteByte('\n')
	}
	for _, f := range res.unexplained() {
		fmt.Fprintf(&b, "  failed         %s (no FAULTLINE-RESULT line)\n", f)
	}
	if res.Tests == 0 {
		b.WriteString("  no test matched the pattern\n")
	}
	for _, p := range res.Problems {
		fmt.Fprintf(&b, "  %s\n", strings.ReplaceAll(p, "\n", "\n  "))
	}
	for _, w := range rep.Warnings {
		fmt.Fprintf(&b, "\n  warning: %s\n", w)
	}
	return b.String()
}

// hasJSON reports whether raw holds a value other than JSON null.
func hasJSON(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) > 0 && !bytes.Equal(t, []byte("null"))
}

// resultLine records line if it is a FAULTLINE-RESULT line. A result line
// that does not decode is a run problem: its verdict would otherwise be lost.
func (res *goTestResult) resultLine(key, pkg, test, line string) {
	i := strings.Index(line, resultPrefix)
	if i < 0 {
		return
	}
	var l goTestLine
	if err := json.Unmarshal([]byte(strings.TrimSpace(line[i+len(resultPrefix):])), &l); err != nil || l.Result == "" {
		res.Problems = append(res.Problems, fmt.Sprintf("%s %s: malformed %s line", pkg, test, strings.TrimSpace(resultPrefix)))
		res.buildFailures++
		return
	}
	l.Package, l.Test = pkg, test
	res.lines[key] = append(res.lines[key], len(res.Results))
	res.Results = append(res.Results, l)
}
