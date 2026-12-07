package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/fsutil"
	"github.com/dshills/faultline/internal/ir"
	"github.com/dshills/faultline/internal/validate"
)

func (a *App) validateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "validate",
		Short: "Run static checks on twin.yaml",
		Long: `Run the static checks of SPEC.md section 7 on .faultline/twin.yaml:
expression-language safety, types and structure, spec/plan references, and
warnings. Each diagnostic has an ID, severity, IR path, and position. The
state-space upper bound is also reported.

Exits 4 if any error is found; warnings alone exit 0.`,
		Example: `  faultline validate
  faultline validate --format json`,
		Args: cobra.NoArgs,
		RunE: a.run(func(*cobra.Command, []string) error { return a.validate() }),
	}
}

// validationReport is the JSON form of `faultline validate` output.
type validationReport struct {
	OK              bool             `json:"ok"`
	Errors          int              `json:"errors"`
	Warnings        int              `json:"warnings"`
	StateSpaceBound string           `json:"state_space_bound,omitempty"`
	StateSpaceBits  int              `json:"state_space_bits,omitempty"`
	Diagnostics     []diagnosticJSON `json:"diagnostics"`
}

type diagnosticJSON struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Path     string `json:"path"`
	Line     int    `json:"line,omitempty"`
	Col      int    `json:"col,omitempty"`
	FileLine int    `json:"file_line,omitempty"`
	FileCol  int    `json:"file_col,omitempty"`
	Message  string `json:"message"`
}

// validate implements `faultline validate`: exit 4 on any error, 0
// otherwise; missing twin or spec files are usage errors (2).
func (a *App) validate() error {
	in, err := a.validationInputs()
	if err != nil {
		return err
	}
	var (
		diags []expr.Diagnostic
		res   *validate.Result
	)
	t, err := ir.Load(a.Layout.Twin())
	if err != nil {
		ds, ok := validate.LoadDiagnostics(err)
		if !ok {
			return err
		}
		diags = ds
	} else {
		res = validate.Validate(t, in)
		diags = res.Diagnostics
	}

	rep := validationReport{Diagnostics: make([]diagnosticJSON, 0, len(diags))}
	for _, d := range diags {
		if d.Severity == expr.Error {
			rep.Errors++
		} else {
			rep.Warnings++
		}
		rep.Diagnostics = append(rep.Diagnostics, diagnosticJSON{
			ID: d.ID, Severity: string(d.Severity), Path: d.Path, Line: d.Line, Col: d.Col,
			FileLine: d.File.Line, FileCol: d.File.Col, Message: d.Msg,
		})
	}
	rep.OK = rep.Errors == 0
	if res != nil {
		rep.StateSpaceBound = validate.FormatBound(res.StateSpace)
		rep.StateSpaceBits = res.StateSpace.BitLen()
	}

	var buf bytes.Buffer
	if a.G.Format == "json" {
		enc := json.NewEncoder(&buf)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return exitcode.Wrap(exitcode.Internal, err)
		}
	} else {
		writeValidationText(&buf, a.Layout.Twin(), diags, rep)
	}
	if err := a.emit(buf.Bytes()); err != nil {
		return err
	}
	if rep.Errors > 0 {
		return exitcode.Errorf(exitcode.Model, "validation failed: %d error(s)", rep.Errors)
	}
	return nil
}

func writeValidationText(w io.Writer, twin string, diags []expr.Diagnostic, rep validationReport) {
	for _, d := range diags {
		_, _ = fmt.Fprintf(w, "%s: %s\n", twin, d.String())
	}
	_, _ = fmt.Fprintf(w, "%d error(s), %d warning(s)\n", rep.Errors, rep.Warnings)
	if rep.StateSpaceBound != "" {
		_, _ = fmt.Fprintf(w, "state-space bound: %s\n", rep.StateSpaceBound)
	}
}

// emit writes a report to --out or stdout.
func (a *App) emit(data []byte) error {
	if a.G.Out != "" {
		return fsutil.WriteFileAtomic(a.Layout.Abs(a.G.Out), data, 0o644)
	}
	_, err := a.Stdout.Write(data)
	return err
}

// validationInputs reads the spec and (optional) plan. A missing spec or a
// configured plan that cannot be read is a usage error.
func (a *App) validationInputs() (validate.Inputs, error) {
	var in validate.Inputs
	read := func(p, what string) (*validate.Document, error) {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, exitcode.Wrap(exitcode.Usage, fmt.Errorf("read %s %s: %w", what, p, err))
		}
		name := p
		if rel, err := filepath.Rel(a.Layout.Root, p); err == nil && filepath.IsLocal(rel) {
			name = rel
		}
		return &validate.Document{Name: filepath.ToSlash(name), Data: data}, nil
	}
	var err error
	if in.Spec, err = read(a.SpecPath, "spec"); err != nil {
		return in, err
	}
	if a.PlanPath != "" {
		if in.Plan, err = read(a.PlanPath, "plan"); err != nil {
			return in, err
		}
	}
	return in, nil
}
