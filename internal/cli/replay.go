package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/ir"
	"github.com/dshills/faultline/internal/report"
	"github.com/dshills/faultline/internal/version"
)

func (a *App) replayCmd() *cobra.Command {
	var full bool
	cmd := &cobra.Command{
		Use:   "replay <trace-file>",
		Short: "Re-execute a saved trace step by step",
		Long: `Re-execute a saved trace against the current twin and print each step and
the state it changed (--full prints the complete state after every step).

If the trace was recorded against a different IR, a warning is printed and
replay proceeds. Exits 1 if the trace still fails as recorded, 0 if it
completes without the recorded failure, and 4 if an event is not enabled
at its position (the state and reason are printed).`,
		Example: `  faultline replay .faultline/corpus/3f2a9c01b7de.trace.json
  faultline replay --full .faultline/corpus/3f2a9c01b7de.trace.json`,
		Args: cobra.ExactArgs(1),
	}
	cmd.Flags().BoolVar(&full, "full", false, "print the complete state after each step")
	cmd.RunE = a.run(func(cmd *cobra.Command, args []string) error {
		return a.replay(cmd, args[0], full)
	})
	return cmd
}

// traceHeader is the schema-independent part of a trace file (§15.3).
type traceHeader struct {
	Twin struct {
		Name     string `json:"name"`
		IRSHA256 string `json:"ir_sha256"`
	} `json:"twin"`
	Kind      string            `json:"kind"`
	Violation string            `json:"violation"`
	Path      string            `json:"path"`
	Events    []json.RawMessage `json:"events"`
}

func parseTraceHeader(raw json.RawMessage) traceHeader {
	var h traceHeader
	_ = json.Unmarshal(raw, &h)
	return h
}

// harnessReplay is the harness replay-mode report.
type harnessReplay struct {
	IRMatch    bool     `json:"ir_match"`
	Valid      bool     `json:"valid"`
	InvalidAt  int      `json:"invalid_at"`
	Applied    int      `json:"applied"`
	Reproduced bool     `json:"reproduced"`
	Violations []string `json:"violations"`
	Details    []struct {
		Name   string `json:"name"`
		Kind   string `json:"kind"`
		Detail string `json:"detail"`
	} `json:"details"`
	Steps []struct {
		Event   json.RawMessage            `json:"event"`
		Enabled bool                       `json:"enabled"`
		Return  json.RawMessage            `json:"return,omitempty"`
		Diff    []report.Change            `json:"diff"`
		State   map[string]json.RawMessage `json:"state,omitempty"`
	} `json:"steps"`
	StopState map[string]json.RawMessage `json:"stop_state"`
	Error     string                     `json:"error"`
}

// replay implements `faultline replay` (§5.1): exit 1 if the trace still
// fails, 0 if it completes without failure, 4 if an event is not enabled
// at its position or the trace does not fit the current twin.
func (a *App) replay(cmd *cobra.Command, arg string, full bool) error {
	path, raw, err := a.readTraceArg(arg)
	if err != nil {
		return err
	}
	c, err := a.compile(cmd.Context())
	if err != nil {
		return err
	}
	hdr := parseTraceHeader(raw)
	out, err := a.runHarness(cmd.Context(), harnessRun{
		Binary:  c.Harness.Binary,
		Options: map[string]any{"mode": "replay", "ir_sha256": c.IRSHA256, "trace": raw, "full": full},
	})
	if err != nil {
		return err
	}
	var h harnessReplay
	if err := json.Unmarshal(out, &h); err != nil {
		return internalErr(fmt.Errorf("decode harness report: %w", err))
	}

	rep := report.Report{
		FaultlineVersion: version.Version, Command: "replay",
		Twin: report.Twin{Name: c.Twin.Name, IRSHA256: c.IRSHA256},
	}
	if !h.IRMatch && h.Error == "" {
		w := irMismatchWarning(hdr.Twin.IRSHA256, c.IRSHA256)
		rep.Warnings = append(rep.Warnings, w)
		if !a.G.Quiet {
			_, _ = fmt.Fprintf(a.Stderr, "warning: %s\n", w)
		}
	}
	var errs []error
	switch {
	case h.Error != "" && h.Applied == 0 && len(h.Steps) == 0:
		rep.Result, rep.Error = "error", h.Error
		errs = append(errs, exitcode.Errorf(exitcode.Model, "trace %s does not fit the current twin: %s", arg, h.Error))
	case h.Error != "":
		rep.Result, rep.Error = "error", h.Error
		errs = append(errs, internalErr(fmt.Errorf("replay: %s", h.Error)))
	case !h.Valid:
		rep.Result = "error"
		rep.Error = fmt.Sprintf("event %d is not enabled at its position", h.InvalidAt+1)
		errs = append(errs, exitcode.Errorf(exitcode.Model, "replay stopped: %s", rep.Error))
	case len(h.Violations) > 0:
		rep.Result = "fail"
		errs = append(errs, exitcode.Errorf(exitcode.Violation, "trace fails: %s", strings.Join(h.Violations, ", ")))
	default:
		rep.Result = "pass"
	}

	steps := make([]report.Step, 0, len(h.Steps))
	for i, s := range h.Steps {
		if s.Enabled {
			steps = append(steps, report.Step{Index: i + 1, Event: s.Event, Diff: s.Diff})
		}
	}
	invRefs := irInvariantRefs(c.Twin)
	for _, d := range h.Details {
		v := report.Violation{
			Invariant: d.Name, Kind: d.Kind, OriginalLength: len(hdr.Events), Length: h.Applied,
			Steps: steps, Refs: invRefs[d.Name], Details: detailLines(d.Detail),
			ActionRefs: stepActionRefs(steps, irActionRefs(c.Twin)), TraceFile: a.rel(path),
		}
		rep.Violations = append(rep.Violations, v)
	}
	rep.ExitCode = exitcode.FromError(errors.Join(errs...))

	var emitErr error
	if a.G.Format == "json" {
		section := map[string]any{
			"trace_file": a.rel(path), "ir_match": h.IRMatch, "recorded_violation": hdr.Violation,
			"valid": h.Valid, "applied": h.Applied, "reproduced": h.Reproduced,
			"observed": nonNil(h.Violations), "steps": h.Steps,
		}
		if !h.Valid {
			section["invalid_at"] = h.InvalidAt
			section["stop_state"] = h.StopState
		}
		emitErr = a.emitReport(rep, map[string]any{"replay": section})
	} else {
		emitErr = a.emit([]byte(replayText(a.rel(path), c, hdr, &h, full)))
	}
	if emitErr != nil {
		errs = append(errs, emitErr)
	}
	return errors.Join(errs...)
}

func irMismatchWarning(traceIR, current string) string {
	return fmt.Sprintf("trace was recorded against ir %s but the current twin is ir %s; replaying anyway", short(traceIR), short(current))
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// irInvariantRefs maps invariant names to their refs.
func irInvariantRefs(t *ir.Twin) map[string][]string {
	m := make(map[string][]string, len(t.Invariants))
	for _, inv := range t.Invariants {
		refs := make([]string, 0, len(inv.Refs))
		for _, r := range inv.Refs {
			refs = append(refs, r.String())
		}
		m[inv.Name] = refs
	}
	return m
}

// replayText renders the step-by-step replay (§5.1, §15.1 layout).
func replayText(file string, c *compiled, hdr traceHeader, h *harnessReplay, full bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "replay %s   twin %s (ir %s)\n\n", file, c.Twin.Name, short(c.IRSHA256))
	fmt.Fprintf(&b, "  #  %-46s%s\n", "event", "changed state")
	b.WriteString("  0  (init)\n")
	for i, s := range h.Steps {
		ev := report.EventText(s.Event)
		if !s.Enabled {
			fmt.Fprintf(&b, "  %-3d%-46s%s\n", i+1, ev, "✗ not enabled here")
			continue
		}
		var changes []string
		for _, ch := range s.Diff {
			changes = append(changes, fmt.Sprintf("%s: %s → %s", ch.Path, report.ValueText(ch.Before), report.ValueText(ch.After)))
		}
		if len(s.Return) > 0 && string(s.Return) != "null" {
			changes = append(changes, "returns "+report.ValueText(s.Return))
		}
		first := ""
		if len(changes) > 0 {
			first = changes[0]
		}
		b.WriteString(strings.TrimRight(fmt.Sprintf("  %-3d%-46s%s", i+1, ev, first), " ") + "\n")
		for _, ch := range changes[min(1, len(changes)):] {
			fmt.Fprintf(&b, "%s%s\n", strings.Repeat(" ", 51), ch)
		}
		if full && s.State != nil {
			writeState(&b, s.State, "       ")
		}
	}
	b.WriteByte('\n')
	recorded := hdr.Violation
	switch {
	case h.Error != "":
		fmt.Fprintf(&b, "ERROR  %s\n", h.Error)
	case !h.Valid:
		fmt.Fprintf(&b, "STOPPED  event %d is not enabled at its position in the current twin\n", h.InvalidAt+1)
		b.WriteString("  state at that point:\n")
		writeState(&b, h.StopState, "    ")
	case h.Reproduced:
		fmt.Fprintf(&b, "FAIL  %s reproduced after %d %s, as recorded\n", recorded, h.Applied, plural(h.Applied, "event"))
	case len(h.Violations) > 0:
		fmt.Fprintf(&b, "FAIL  trace fails with %s after %d %s", strings.Join(h.Violations, ", "), h.Applied, plural(h.Applied, "event"))
		if recorded != "" {
			fmt.Fprintf(&b, " (recorded: %s)", recorded)
		}
		b.WriteByte('\n')
	default:
		b.WriteString("PASS  trace completed without")
		if recorded != "" {
			fmt.Fprintf(&b, " the recorded failure (%s)", recorded)
		} else {
			b.WriteString(" a failure")
		}
		b.WriteByte('\n')
	}
	for _, d := range h.Details {
		fmt.Fprintf(&b, "     ✗ %s\n", d.Name)
		for _, l := range detailLines(d.Detail) {
			fmt.Fprintf(&b, "         %s\n", l)
		}
	}
	return b.String()
}

func writeState(b *strings.Builder, st map[string]json.RawMessage, indent string) {
	keys := make([]string, 0, len(st))
	for k := range st {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(b, "%s%s = %s\n", indent, k, report.ValueText(st[k]))
	}
}

func plural(n int, s string) string {
	if n == 1 {
		return s
	}
	return s + "s"
}
