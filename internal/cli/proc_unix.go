//go:build unix

package cli

import (
	"os/exec"
	"syscall"
)

// setProcessGroup starts cmd in a new process group whose ID is its pid.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// signalProcessGroup sends sig to the process group pgid; errors (such as
// the group no longer existing) are ignored.
func signalProcessGroup(pgid int, sig syscall.Signal) {
	_ = syscall.Kill(-pgid, sig)
}

// killProcessGroup sends SIGKILL to the process group pgid; errors are
// ignored.
func killProcessGroup(pgid int) {
	signalProcessGroup(pgid, syscall.SIGKILL)
}
