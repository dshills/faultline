//go:build unix

package fake

import (
	"path/filepath"
	"syscall"
	"testing"
)

func TestNewRejectsNonRegularFiles(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "001.json", `{}`)
	if err := syscall.Mkfifo(filepath.Join(dir, "002.json"), 0o600); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}
	if _, err := New(dir); err == nil {
		t.Fatal("expected error for FIFO response file")
	}
}
