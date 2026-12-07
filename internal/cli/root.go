// Package cli implements the faultline command-line interface (SPEC.md §5).
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/dshills/faultline/internal/config"
	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/fsutil"
	"github.com/dshills/faultline/internal/llm"
	"github.com/dshills/faultline/internal/project"
)

// Globals holds the global flag values (§5.2).
type Globals struct {
	Dir     string
	Spec    string
	Plan    string
	PlanSet bool
	Format  string
	Out     string
	Quiet   bool
	NoColor bool
	Verbose bool
}

// App carries per-invocation state shared by commands.
type App struct {
	Stdout io.Writer
	Stderr io.Writer
	Env    config.Env

	G        Globals
	Layout   project.Layout
	Settings config.Settings
	// SpecPath and PlanPath are absolute; PlanPath is "" when no plan is used.
	SpecPath string
	PlanPath string

	// NewProvider, if set, replaces LLM provider construction (tests).
	NewProvider func(provider, model string) (llm.Provider, error)
	// NotifyContext, if set, replaces the SIGINT/SIGTERM context used by
	// long-running commands (tests simulate an interrupt with it).
	NotifyContext func(parent context.Context) (context.Context, context.CancelFunc)

	ran bool // a command's RunE started; parse errors happen before this
}

// NewApp returns an App writing to the given streams.
func NewApp(stdout, stderr io.Writer, env config.Env) *App {
	return &App{Stdout: stdout, Stderr: stderr, Env: env}
}

// Execute runs the CLI with args and returns the error to map to an exit code.
func (a *App) Execute(args []string) error {
	root := a.newRoot()
	root.SetArgs(args)
	root.SetOut(a.Stdout)
	root.SetErr(a.Stderr)
	err := root.Execute()
	if err != nil && !a.ran {
		var ce *exitcode.Error
		if !errors.As(err, &ce) {
			err = exitcode.Wrap(exitcode.Usage, err)
		}
	}
	return err
}

func (a *App) newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:   "faultline",
		Short: "Fuzz and break an architecture from its spec before writing production code",
		Long: `Faultline turns specs/SPEC.md (and optionally specs/PLAN.md) into a small
executable behavioral model, the twin (.faultline/twin.yaml), and explores it
with randomized interleavings, crash-restarts, partial writes, and message
faults. Violations are reported as shrunk, replayable counterexample traces
that point back to spec lines. A passing twin can be frozen and used to
differential-test the real implementation (conform).

Only extract (and check, when twin.yaml is missing) call an LLM. Every other
command is offline, and exploration is reproducible from the printed seed.

Exit codes: 0 ok, 1 violation/divergence, 2 usage, 3 extraction failure,
4 model error, 5 freeze state, 6 internal, 7 external tool, 8 I/O.`,
		Example: `  faultline init
  faultline check
  faultline replay .faultline/corpus/<id>.trace.json
  faultline freeze
  faultline conform --cmd ./bin/adapter`,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			return a.prepare(cmd)
		},
	}
	root.CompletionOptions.DisableDefaultCmd = true
	pf := root.PersistentFlags()
	pf.StringVar(&a.G.Dir, "dir", ".", "project root")
	pf.StringVar(&a.G.Spec, "spec", "", "spec file (default specs/SPEC.md)")
	pf.StringVar(&a.G.Plan, "plan", "", `plan file (default specs/PLAN.md if it exists; --plan="" disables)`)
	pf.StringVar(&a.G.Format, "format", "text", "output format: text or json")
	pf.StringVar(&a.G.Out, "out", "", "write the report to a file instead of stdout")
	pf.BoolVar(&a.G.Quiet, "quiet", false, "suppress progress output on stderr")
	pf.BoolVar(&a.G.NoColor, "no-color", false, "disable ANSI color")
	pf.BoolVar(&a.G.Verbose, "verbose", false, "verbose diagnostics on stderr")
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return exitcode.Wrap(exitcode.Usage, err)
	})

	root.AddCommand(
		a.initCmd(), a.extractCmd(), a.validateCmd(), a.compileCmd(), a.runCmd(),
		a.checkCmd(), a.replayCmd(), a.shrinkCmd(), a.freezeCmd(), a.statusCmd(),
		a.conformCmd(), a.explainCmd(), a.versionCmd(),
	)
	return root
}

// prepare resolves globals, config, and paths before any command runs, so
// usage errors never coexist with other exit codes (§5.4).
func (a *App) prepare(cmd *cobra.Command) error {
	a.G.PlanSet = cmd.Flags().Changed("plan")
	if a.G.Format != "text" && a.G.Format != "json" {
		return exitcode.Errorf(exitcode.Usage, "--format %q: must be text or json", a.G.Format)
	}
	if _, ok := a.Env["NO_COLOR"]; ok {
		a.G.NoColor = true
	}
	l, err := project.New(a.G.Dir)
	if err != nil {
		return exitcode.Wrap(exitcode.Usage, fmt.Errorf("--dir %s: %w", a.G.Dir, err))
	}
	a.Layout = l
	cfg, err := config.Load(l.Config())
	if err != nil {
		if cmd.Name() != "init" {
			return err
		}
		cfg = config.Defaults() // init --force may replace an invalid config
	}
	o, err := overridesFrom(cmd)
	if err != nil {
		return err
	}
	s, err := config.Resolve(cfg, a.Env, o)
	if err != nil {
		return err
	}
	a.Settings = s

	spec := s.Spec
	if a.G.Spec != "" {
		spec = a.G.Spec
	}
	a.SpecPath = l.Abs(spec)
	switch {
	case a.G.PlanSet:
		if a.G.Plan != "" {
			a.PlanPath = l.Abs(a.G.Plan)
		}
	case s.Plan != nil && *s.Plan != "":
		if p := l.Abs(*s.Plan); fsutil.Exists(p) {
			a.PlanPath = p
		}
	}
	return nil
}

func overridesFrom(cmd *cobra.Command) (config.Overrides, error) {
	var o config.Overrides
	f := cmd.Flags()
	if f.Lookup("provider") != nil && f.Changed("provider") {
		v, _ := f.GetString("provider")
		o.Provider = &v
	}
	if f.Lookup("model") != nil && f.Changed("model") {
		v, _ := f.GetString("model")
		o.Model = &v
	}
	if f.Lookup("seed") != nil && f.Changed("seed") {
		v, err := f.GetUint64("seed")
		if err != nil {
			return o, exitcode.Wrap(exitcode.Usage, err)
		}
		o.Seed = &v
	}
	return o, nil
}

// run wraps a command body so Execute can tell parse errors from run errors.
func (a *App) run(fn func(cmd *cobra.Command, args []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		a.ran = true
		return fn(cmd, args)
	}
}

// Main is the process entry point used by cmd/faultline.
func Main() int {
	app := NewApp(os.Stdout, os.Stderr, processEnv(os.LookupEnv))
	err := app.Execute(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "faultline:", err)
	}
	return exitcode.FromError(err)
}

// processEnv collects the variables the CLI reads: the FAULTLINE_*
// settings, NO_COLOR, and every provider's API key (§13). Commands look
// variables up in App.Env only, so a key missing here is invisible to
// extraction.
func processEnv(lookup func(string) (string, bool)) config.Env {
	env := config.OSEnv()
	if _, ok := lookup("NO_COLOR"); ok {
		env["NO_COLOR"] = "1"
	}
	for _, p := range llm.Providers {
		if k, ok := llm.APIKeyEnv(p); ok {
			if v, ok := lookup(k); ok {
				env[k] = v
			}
		}
	}
	return env
}
