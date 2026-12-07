//go:build !unix

package cli

import (
	"os"
	"os/exec"
	"syscall"
)

// setProcessGroup is a no-op where process groups are unavailable.
func setProcessGroup(*exec.Cmd) {}

// signalProcessGroup kills the process pid: other signals cannot be
// delivered where process groups are unavailable.
func signalProcessGroup(pid int, _ syscall.Signal) {
	killProcessGroup(pid)
}

// killProcessGroup kills the process pid; errors are ignored.
func killProcessGroup(pid int) {
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}
