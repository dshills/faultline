//go:build unix

package build

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/dshills/faultline/internal/exitcode"
)

// lockFile takes an exclusive advisory lock (flock) on path, waiting until
// ctx is done. The OS releases it if the process exits, so a crashed build
// never leaves a stale lock. The lock file itself is left in place.
func lockFile(ctx context.Context, path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, exitcode.Wrap(exitcode.IO, fmt.Errorf("lock %s: %w", path, err))
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			_ = f.Close()
			return nil, exitcode.Wrap(exitcode.IO, fmt.Errorf("lock %s: %w", path, err))
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, exitcode.Wrap(exitcode.IO, fmt.Errorf("lock %s: %w", path, ctx.Err()))
		case <-time.After(50 * time.Millisecond):
		}
	}
}
