package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/report"
	"github.com/dshills/faultline/internal/version"
)

func (a *App) shrinkCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "shrink <trace-file>",
		Short: "Re-shrink a saved counterexample",
		Long: `Minimize a saved counterexample against the current twin and write the
shrunk trace to .faultline/corpus. Prints the same IR-mismatch warning as
replay. If the trace is invalid or does not reproduce in the current twin,
shrink exits 4 without writing anything.`,
		Example: `  faultline shrink .faultline/corpus/3f2a9c01b7de.trace.json`,
		Args:    cobra.ExactArgs(1),
		RunE: a.run(func(cmd *cobra.Command, args []string) error {
			return a.shrink(cmd, args[0])
		}),
	}
}

// harnessShrink is the harness shrink-mode report.
type harnessShrink struct {
	IRMatch bool          `json:"ir_match"`
	Valid   bool          `json:"valid"`
	Result  harnessShrunk `json:"result"`
}

// shrink implements `faultline shrink` (§5.1): the trace must be valid and
// reproduce in the current twin, otherwise exit 4 without writing. On
// success the shrunk trace is written to the corpus (exit 8 on failure)
// and reported in the §15.1 format; the command itself exits 0.
func (a *App) shrink(cmd *cobra.Command, arg string) error {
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
		Options: map[string]any{"mode": "shrink", "ir_sha256": c.IRSHA256, "trace": raw},
	})
	if err != nil {
		return err
	}
	var h harnessShrink
	if err := json.Unmarshal(out, &h); err != nil {
		return internalErr(fmt.Errorf("decode harness report: %w", err))
	}
	rep := report.Report{
		FaultlineVersion: version.Version, Command: "shrink",
		Twin: report.Twin{Name: c.Twin.Name, IRSHA256: c.IRSHA256},
	}
	if !h.IRMatch && hdr.Twin.IRSHA256 != "" && hdr.Twin.IRSHA256 != c.IRSHA256 {
		w := irMismatchWarning(hdr.Twin.IRSHA256, c.IRSHA256)
		rep.Warnings = append(rep.Warnings, w)
		if !a.G.Quiet {
			_, _ = fmt.Fprintf(a.Stderr, "warning: %s\n", w)
		}
	}
	if !h.Valid {
		msg := h.Result.Error
		if msg == "" {
			msg = "the trace is not valid or does not reproduce its failure"
		}
		return exitcode.Errorf(exitcode.Model, "shrink %s: %s; nothing written", a.rel(path), msg)
	}
	var errs []error
	s := &h.Result
	v := report.Violation{
		Invariant: s.Invariant, Kind: violationKind(s), OriginalLength: s.OriginalLength, Length: s.Length,
		Minimal: s.Minimal, Steps: s.Steps, Refs: irInvariantRefs(c.Twin)[s.Invariant],
		Details: s.detail(s.Invariant, ""),
	}
	v.ActionRefs = stepActionRefs(v.Steps, irActionRefs(c.Twin))
	if s.Error != "" {
		rep.Warnings = append(rep.Warnings, s.Error)
	}
	if p, err := a.writeCorpusTrace(s.Trace, false); err != nil {
		errs = append(errs, err)
		rep.Warnings = append(rep.Warnings, err.Error())
	} else {
		v.TraceFile = p
	}
	rep.Violations = []report.Violation{v}
	rep.Result = "fail"
	rep.ExitCode = exitcode.FromError(errors.Join(errs...))
	var emitErr error
	if a.G.Format == "json" {
		emitErr = a.emitReport(rep, map[string]any{"shrink": map[string]any{"input": a.rel(path)}})
	} else {
		// A re-shrunk trace has no seed or mode: name the input instead.
		txt := report.Text(rep, report.TextOptions{Color: a.color()})
		txt = strings.Replace(txt, "seed 0   mode    ", "shrunk from "+a.rel(path)+"   ", 1)
		emitErr = a.emit([]byte(txt))
	}
	if emitErr != nil {
		errs = append(errs, emitErr)
	}
	return errors.Join(errs...)
}

// violationKind returns the kind of the shrunk trace's final violation.
func violationKind(s *harnessShrunk) string {
	for _, f := range s.Final {
		if f.Name == s.Invariant && f.Kind != "" {
			return f.Kind
		}
	}
	return "invariant"
}
