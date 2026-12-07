//go:build !unix

package build

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/dshills/faultline/internal/exitcode"
)

// lockFile takes an exclusive lock by creating path with O_EXCL, waiting
// until ctx is done. Platforms without flock rely on the process removing
// the file; a crashed build leaves it behind and the error names the file
// to delete.
func lockFile(ctx context.Context, path string) (func(), error) {
	deadline := time.Now().Add(5 * time.Minute)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, exitcode.Wrap(exitcode.IO, fmt.Errorf("lock %s: %w", path, err))
		}
		if time.Now().After(deadline) {
			return nil, exitcode.Errorf(exitcode.IO, "lock %s is held; if no other faultline is running, delete it", path)
		}
		select {
		case <-ctx.Done():
			return nil, exitcode.Wrap(exitcode.IO, fmt.Errorf("lock %s: %w", path, ctx.Err()))
		case <-time.After(50 * time.Millisecond):
		}
	}
}
