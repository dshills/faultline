package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/spf13/cobra"

	"github.com/dshills/faultline/internal/exitcode"
)

func (a *App) checkCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Extract (if twin.yaml is missing), compile, and run",
		Long: `The default one-shot command: extract the twin if .faultline/twin.yaml is
missing, then compile and explore it exactly like run.

Only the extraction step uses an LLM and the network; once twin.yaml exists,
check is offline. All flags are checked before any work starts.

Exits 1 when an invariant violation or deadlock is found, 3 when extraction
fails, 4 on a model or build error.`,
		Example: `  faultline check
  faultline check --provider openai --model <model>
  faultline check --seed 42 --runs 20000 --faults crash,drop`,
		Args: cobra.NoArgs,
	}
	exploreFlags(cmd)
	llmFlags(cmd)
	cmd.RunE = a.run(func(cmd *cobra.Command, _ []string) error {
		// All flags are resolved first so usage errors precede any work,
		// extraction included (§5.4).
		o, err := a.exploreOptions(cmd)
		if err != nil {
			return err
		}
		_, err = os.Stat(a.Layout.Twin())
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// The only path that touches the network (§3.2).
			if _, err := a.extract(cmd.Context(), false, false); err != nil {
				return err
			}
		case err != nil:
			return exitcode.Wrap(exitcode.Usage, fmt.Errorf("stat %s: %w", a.Layout.Twin(), err))
		}
		return a.explore(cmd.Context(), "check", o)
	})
	return cmd
}
