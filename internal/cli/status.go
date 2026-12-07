package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/freeze"
	"github.com/dshills/faultline/internal/ir"
)

func (a *App) statusCmd() *cobra.Command {
	var strict bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Report extraction, freeze, and staleness state",
		Long: `Report whether twin.yaml exists and validates, whether the generated
package exists, and the freeze state: not_frozen, fresh, or stale (twin
changed, generated code edited, or documents changed).

A stale or missing lock is only reported. With --strict, status exits 5
unless the lock is fresh, document drift included.`,
		Example: `  faultline status
  faultline status --strict --format json`,
		Args: cobra.NoArgs,
	}
	cmd.Flags().BoolVar(&strict, "strict", false, "exit 5 unless the lock is fresh (document drift included)")
	cmd.RunE = a.run(func(*cobra.Command, []string) error { return a.status(strict) })
	return cmd
}

type statusReport struct {
	Twin struct {
		Path      string `json:"path"`
		Exists    bool   `json:"exists"`
		Valid     bool   `json:"valid"`
		Name      string `json:"name,omitempty"`
		IRSHA256  string `json:"ir_sha256,omitempty"`
		LoadError string `json:"load_error,omitempty"`
	} `json:"twin"`
	Generated struct {
		Path   string `json:"path"`
		Exists bool   `json:"exists"`
	} `json:"generated"`
	Freeze struct {
		State    string   `json:"state"`
		Reasons  []string `json:"reasons"`
		FrozenAt string   `json:"frozen_at,omitempty"`
		Drift    bool     `json:"accepted_drift,omitempty"`
	} `json:"freeze"`
}

// generatedPath is the generated twin file (§4, §10.1).
func (a *App) generatedPath() string {
	return filepath.Join(a.Layout.Abs(a.Settings.Codegen.PackageDir), "twin_gen.go")
}

// status implements `faultline status` (§11.3). It always reports; with
// --strict it exits 5 when the project is not frozen or the lock is stale
// for any reason, document drift included (the conform --strict rule).
func (a *App) status(strict bool) error {
	var rep statusReport
	rep.Twin.Path = a.Layout.Twin()
	data, err := os.ReadFile(rep.Twin.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return exitcode.Wrap(exitcode.IO, fmt.Errorf("read %s: %w", rep.Twin.Path, err))
	default:
		rep.Twin.Exists = true
		t, err := ir.Parse(data, ir.FormatForPath(rep.Twin.Path))
		if err != nil {
			rep.Twin.LoadError = err.Error()
		} else {
			rep.Twin.Valid = true
			rep.Twin.Name = t.Name
			rep.Twin.IRSHA256 = ir.Hash(t)
		}
	}
	rep.Generated.Path = a.generatedPath()
	if _, err := os.Stat(rep.Generated.Path); err == nil {
		rep.Generated.Exists = true
	}
	st, err := freeze.Evaluate(freeze.Current{LockPath: a.Layout.Lock(), IRSHA256: rep.Twin.IRSHA256, GeneratedPath: rep.Generated.Path, Root: a.Layout.Root})
	if err != nil {
		return err
	}
	rep.Freeze.State = string(st.State)
	rep.Freeze.Reasons = []string{}
	for _, r := range st.Reasons {
		rep.Freeze.Reasons = append(rep.Freeze.Reasons, string(r))
	}
	if st.Lock != nil {
		rep.Freeze.FrozenAt = st.Lock.FrozenAt
		rep.Freeze.Drift = st.Lock.AcceptedDrift
	}

	var buf bytes.Buffer
	if a.G.Format == "json" {
		enc := json.NewEncoder(&buf)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return exitcode.Wrap(exitcode.Internal, err)
		}
	} else {
		switch {
		case !rep.Twin.Exists:
			_, _ = fmt.Fprintf(&buf, "twin:      not extracted (%s missing)\n", rep.Twin.Path)
		case !rep.Twin.Valid:
			_, _ = fmt.Fprintf(&buf, "twin:      %s does not load: %s\n", rep.Twin.Path, rep.Twin.LoadError)
		default:
			_, _ = fmt.Fprintf(&buf, "twin:      %s (ir_sha256 %s)\n", rep.Twin.Name, short(rep.Twin.IRSHA256))
		}
		gen := "not generated"
		if rep.Generated.Exists {
			gen = "present"
		}
		_, _ = fmt.Fprintf(&buf, "generated: %s (%s)\n", gen, rep.Generated.Path)
		_, _ = fmt.Fprintf(&buf, "freeze:    %s\n", rep.Freeze.State)
		if rep.Freeze.FrozenAt != "" {
			_, _ = fmt.Fprintf(&buf, "frozen at: %s\n", rep.Freeze.FrozenAt)
		}
		for _, r := range rep.Freeze.Reasons[min(1, len(rep.Freeze.Reasons)):] {
			_, _ = fmt.Fprintf(&buf, "           also %s\n", r)
		}
	}
	if err := a.emit(buf.Bytes()); err != nil {
		return err
	}
	if strict && st.State != freeze.Fresh {
		return exitcode.Errorf(exitcode.FreezeState, "status: %s", st.State)
	}
	return nil
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}
