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
		Long: `Create .faultline/config.yaml with the built-in defaults and write
.faultline/.gitignore (build/ and cache/). An existing .gitignore keeps its
rules; missing entries are appended.

llm.model is left empty: set it (and llm.provider) before running extract
or check. init refuses to overwrite an existing config unless --force is
given. No LLM or network access.`,
		Example: `  faultline init
  faultline init --dir ./myservice --force`,
		Args: cobra.NoArgs,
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
		Long: `Print the faultline version, the commit it was built from, and the
version of the twinrt runtime embedded into generated harnesses.`,
		Args: cobra.NoArgs,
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
