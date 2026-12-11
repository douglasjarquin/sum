//go:build !darwin && !linux

package route

import "os/exec"

func configureHelperProcess(cmd *exec.Cmd) {}
