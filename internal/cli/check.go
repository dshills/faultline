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
	cmd := &cobra.Command{Use: "check", Short: "Extract (if twin.yaml is missing), compile, and run", Args: cobra.NoArgs}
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
