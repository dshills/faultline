package cli

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/freeze"
	"github.com/dshills/faultline/internal/ir"
	"github.com/dshills/faultline/internal/validate"
	"github.com/dshills/faultline/internal/version"
	"github.com/dshills/faultline/twinrt"
)

func (a *App) freezeCmd() *cobra.Command {
	var acceptDrift bool
	cmd := &cobra.Command{
		Use:   "freeze",
		Short: "Record the passing twin as the conformance oracle",
		Long: `Write .faultline/faultline.lock, recording the current twin as the oracle
for conform. All preconditions must hold, otherwise freeze exits 5 and names
the failing one:

  1. twin.yaml validates with no errors.
  2. The last run passed for the current IR with at least freeze.min_runs
     runs (random or swarm), or a complete exhaustive run.
  3. The generated twin file matches what codegen produces now (not hand
     edited) and is the source that last run was built from.
  4. The spec and plan match the hashes in twin.yaml sources
     (--accept-drift overrides this and records accepted_drift: true).`,
		Example: `  faultline run --runs 100000 && faultline freeze
  faultline freeze --accept-drift`,
		Args: cobra.NoArgs,
	}
	cmd.Flags().BoolVar(&acceptDrift, "accept-drift", false, "freeze even if the spec or plan changed since extraction")
	cmd.RunE = a.run(func(*cobra.Command, []string) error { return a.freeze(acceptDrift) })
	return cmd
}

// freeze implements `faultline freeze` (§11.1). Code is regenerated in
// memory and compared with the on-disk generated file (condition 3); every
// refused precondition is exit 5.
func (a *App) freeze(acceptDrift bool) error {
	in, err := a.validationInputs()
	if err != nil {
		return err
	}
	refuse := func(format string, args ...any) error {
		return exitcode.Errorf(exitcode.FreezeState, "freeze refused (condition 1): %s", fmt.Sprintf(format, args...))
	}
	t, err := ir.Load(a.Layout.Twin())
	if err != nil {
		if ds, ok := validate.LoadDiagnostics(err); ok {
			a.printDiagnostics(ds)
			return refuse("%s does not load (%d error(s))", a.Layout.Twin(), len(ds))
		}
		return refuse("%v", err)
	}
	res := validate.Validate(t, in)
	irSHA := ir.Hash(t)
	fin := freeze.Inputs{
		IRSHA256: irSHA,
		Validate: func() error {
			var msgs []string
			for _, d := range res.Diagnostics {
				if d.Severity == expr.Error {
					msgs = append(msgs, d.String())
				}
			}
			if len(msgs) == 0 {
				return nil
			}
			if len(msgs) > 3 {
				msgs = append(msgs[:3], fmt.Sprintf("and %d more", len(msgs)-3))
			}
			return errors.New(strings.Join(msgs, "; "))
		},
		Generate: func() ([]byte, error) {
			g, err := a.generate(t, res.Checked, irSHA)
			if err != nil {
				return nil, err
			}
			return g.Source, nil
		},
		GeneratedPath:    a.generatedPath(),
		LastRunPath:      a.Layout.LastRun(),
		MinRuns:          a.Settings.Freeze.MinRuns,
		SpecPath:         a.SpecPath,
		PlanPath:         a.PlanPath,
		AcceptDrift:      acceptDrift,
		FaultlineVersion: version.Version,
		TwinrtVersion:    twinrt.Version,
		Now:              time.Now,
	}
	if t.Sources.Spec != nil {
		fin.SourceSpecSHA = t.Sources.Spec.SHA256
	}
	if t.Sources.Plan != nil {
		fin.SourcePlanSHA = t.Sources.Plan.SHA256
	}
	for _, o := range t.Observe {
		fin.Observe = append(fin.Observe, o.Text)
	}
	if fin.Observe == nil {
		fin.Observe = []string{}
	}
	lock, err := freeze.Freeze(fin)
	if err != nil {
		return err
	}
	// Document paths are recorded relative to the project root, so the
	// lock is portable and status resolves them against --dir.
	lock.Spec.Path = a.rel(lock.Spec.Path)
	if lock.Plan != nil {
		lock.Plan.Path = a.rel(lock.Plan.Path)
	}
	if err := freeze.WriteLock(a.Layout.Lock(), lock); err != nil {
		return err
	}
	if a.G.Format == "json" {
		return a.emitJSON(lock)
	}
	ev := lock.Evidence
	var b strings.Builder
	fmt.Fprintf(&b, "frozen %s (ir %s) in %s\n", t.Name, short(lock.IRSHA256), a.rel(a.Layout.Lock()))
	if ev.Mode == "exhaustive" {
		fmt.Fprintf(&b, "evidence: complete exhaustive run, depth %d, seed %d\n", ev.Depth, ev.Seed)
	} else {
		fmt.Fprintf(&b, "evidence: %d %s runs, depth %d, seed %d\n", ev.Runs, ev.Mode, ev.Depth, ev.Seed)
	}
	if lock.AcceptedDrift {
		b.WriteString("warning: spec or plan changed since extraction; drift accepted (--accept-drift)\n")
	}
	return a.emit([]byte(b.String()))
}
