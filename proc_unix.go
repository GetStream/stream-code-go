//go:build unix

package main

import (
	"os/exec"
	"syscall"
	"time"
)

// configureCommand isolates the child in its own process group so timeouts and
// Esc cancellations terminate the entire subprocess tree cleanly.
func configureCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
