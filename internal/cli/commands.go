package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dshills/faultline/internal/config"
	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/fsutil"
	"github.com/dshills/faultline/internal/version"
	"github.com/dshills/faultline/twinrt"
)

const gitignoreContent = "build/\ncache/\n"

func (a *App) initCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Create .faultline/config.yaml and .faultline/.gitignore",
		Args:  cobra.NoArgs,
	}
	cmd.Flags().BoolVar(&force, "force", false, "overwrite an existing config")
	cmd.RunE = a.run(func(*cobra.Command, []string) error {
		if fsutil.Exists(a.Layout.Config()) && !force {
			return exitcode.Errorf(exitcode.Usage, "%s already exists (use --force to overwrite)", a.Layout.Config())
		}
		c := config.Defaults()
		c.LLM.Model = ""
		data, err := config.Marshal(c)
		if err != nil {
			return exitcode.Wrap(exitcode.Internal, err)
		}
		if err := fsutil.WriteFileAtomic(a.Layout.Config(), data, 0o644); err != nil {
			return err
		}
		if err := a.writeGitignore(); err != nil {
			return err
		}
		if !a.G.Quiet {
			_, _ = fmt.Fprintf(a.Stderr, "created %s\n", a.Layout.Config())
		}
		return nil
	})
	return cmd
}

// writeGitignore creates .faultline/.gitignore or appends the required
// entries missing from an existing one, preserving user rules.
func (a *App) writeGitignore() error {
	existing, err := os.ReadFile(a.Layout.GitIgnore())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return exitcode.Wrap(exitcode.IO, fmt.Errorf("read %s: %w", a.Layout.GitIgnore(), err))
	}
	have := map[string]bool{}
	for _, line := range strings.Split(string(existing), "\n") {
		have[strings.TrimSpace(line)] = true
	}
	out := string(existing)
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	for _, entry := range strings.Split(strings.TrimSpace(gitignoreContent), "\n") {
		if !have[entry] {
			out += entry + "\n"
		}
	}
	return fsutil.WriteFileAtomic(a.Layout.GitIgnore(), []byte(out), 0o644)
}

func (a *App) versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version, commit, and twinrt version",
		Args:  cobra.NoArgs,
		RunE: a.run(func(*cobra.Command, []string) error {
			_, err := fmt.Fprintf(a.Stdout, "faultline %s (%s) twinrt %s\n", version.Version, version.Commit, twinrt.Version)
			return err
		}),
	}
}

func llmFlags(cmd *cobra.Command) {
	cmd.Flags().String("provider", "", "LLM provider: anthropic, openai, gemini, openrouter")
	cmd.Flags().String("model", "", "LLM model")
}

func (a *App) extractCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "extract", Short: "Generate twin.yaml from the spec and plan (uses an LLM)", Args: cobra.NoArgs}
	llmFlags(cmd)
	cmd.Flags().Bool("force", false, "overwrite an existing twin.yaml (saved to twin.yaml.bak)")
	cmd.Flags().Bool("no-cache", false, "bypass the extraction cache")
	cmd.RunE = a.notImplemented("extract")
	return cmd
}

func (a *App) validateCmd() *cobra.Command {
	return &cobra.Command{Use: "validate", Short: "Run static checks on twin.yaml", Args: cobra.NoArgs, RunE: a.notImplemented("validate")}
}

func (a *App) compileCmd() *cobra.Command {
	return &cobra.Command{Use: "compile", Short: "Validate, generate Go, and build the harness", Args: cobra.NoArgs, RunE: a.notImplemented("compile")}
}

func (a *App) runCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "run", Short: "Compile if needed and explore the twin", Args: cobra.NoArgs}
	exploreFlags(cmd)
	cmd.RunE = a.notImplemented("run")
	return cmd
}

func (a *App) checkCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "check", Short: "Extract (if twin.yaml is missing), compile, and run", Args: cobra.NoArgs}
	exploreFlags(cmd)
	llmFlags(cmd)
	cmd.RunE = a.notImplemented("check")
	return cmd
}

func (a *App) replayCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "replay <trace-file>", Short: "Re-execute a saved trace step by step", Args: cobra.ExactArgs(1)}
	cmd.Flags().Bool("full", false, "print the complete state after each step")
	cmd.RunE = a.notImplemented("replay")
	return cmd
}

func (a *App) shrinkCmd() *cobra.Command {
	return &cobra.Command{Use: "shrink <trace-file>", Short: "Re-shrink a saved counterexample", Args: cobra.ExactArgs(1), RunE: a.notImplemented("shrink")}
}

func (a *App) freezeCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "freeze", Short: "Record the passing twin as the conformance oracle", Args: cobra.NoArgs}
	cmd.Flags().Bool("accept-drift", false, "freeze even if the spec or plan changed since extraction")
	cmd.RunE = a.notImplemented("freeze")
	return cmd
}

func (a *App) statusCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "status", Short: "Report extraction, freeze, and staleness state", Args: cobra.NoArgs}
	cmd.Flags().Bool("strict", false, "treat document drift as stale")
	cmd.RunE = a.notImplemented("status")
	return cmd
}

func (a *App) conformCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "conform", Short: "Differential-test an implementation against the frozen twin", Args: cobra.NoArgs}
	f := cmd.Flags()
	f.String("cmd", "", "subprocess adapter command")
	f.String("go-test", "", "run go test -run <pattern> with the Go adapter")
	f.Bool("strict", false, "fail on spec/plan drift since freeze")
	f.Duration("step-timeout", 0, "per-request adapter timeout (default from config)")
	f.Int("runs", 0, "random conformance runs (default from config)")
	f.Int("depth", 0, "events per conformance run (default from config)")
	f.Uint64("seed", 0, "master seed (default random)")
	cmd.RunE = a.notImplemented("conform")
	return cmd
}

func (a *App) explainCmd() *cobra.Command {
	return &cobra.Command{Use: "explain <name>", Short: "Show an IR element with its spec and plan references", Args: cobra.ExactArgs(1), RunE: a.notImplemented("explain")}
}

func exploreFlags(cmd *cobra.Command) {
	f := cmd.Flags()
	f.Uint64("seed", 0, "master seed (default random; always printed)")
	f.Int("runs", 0, "number of random runs (default from config)")
	f.Int("depth", 0, "maximum events per run (default from config)")
	f.Int("workers", 0, "parallel explorer goroutines (default NumCPU)")
	f.Duration("timeout", 0, "wall-clock budget (default from config)")
	f.String("mode", "", "random, swarm, or exhaustive (default from config)")
	f.Int("max-states", 1000000, "state cap for exhaustive mode")
	f.String("faults", "", "override enabled fault kinds, e.g. crash,partial_write,drop; none disables all")
	f.Float64("fault-rate", -1, "probability a step is a fault event (default from config)")
	f.Int("stop-after", 1, "stop after this many distinct violation names; 0 collects all")
	f.Bool("no-shrink", false, "report counterexamples without shrinking")
}
