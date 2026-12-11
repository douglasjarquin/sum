//go:build darwin || linux

package route

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

func configureHelperProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		err := unix.Kill(-cmd.Process.Pid, unix.SIGKILL)
		if err == nil || err == unix.ESRCH {
			return nil
		}
		return cmd.Process.Kill()
	}
}
