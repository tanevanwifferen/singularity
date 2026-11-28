//go:build unix

package local

import (
	"os/exec"
	"syscall"
)

// inGroup runs cmd in a process group of its own, and a cancel kills the
// whole group: a check command's children (make, go test) must not live on
// after its timeout.
func inGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
