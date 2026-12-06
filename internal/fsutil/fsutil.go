// Package fsutil holds small file-system helpers shared by Faultline commands.
package fsutil

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/dshills/faultline/internal/exitcode"
)

// WriteFileAtomic writes data to path by writing a temporary file in the same
// directory and renaming it into place. Parent directories are created.
// Failures are categorized as exitcode.IO and name the path.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return exitcode.Wrap(exitcode.IO, fmt.Errorf("create directory %s: %w", dir, err))
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return exitcode.Wrap(exitcode.IO, fmt.Errorf("write %s: %w", path, err))
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return exitcode.Wrap(exitcode.IO, fmt.Errorf("write %s: %w", path, err))
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		cleanup()
		return exitcode.Wrap(exitcode.IO, fmt.Errorf("write %s: %w", path, err))
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return exitcode.Wrap(exitcode.IO, fmt.Errorf("write %s: %w", path, err))
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return exitcode.Wrap(exitcode.IO, fmt.Errorf("write %s: %w", path, err))
	}
	return nil
}

// Exists reports whether path exists.
func Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
