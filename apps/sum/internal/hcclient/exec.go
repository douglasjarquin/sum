package hcclient

import (
	"bytes"
	"context"
	"os/exec"
)

func Exec(ctx context.Context, bin string, args []string) (stdout, stderr string, exit int, err error) {
	if bin == "" {
		bin = "hc"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err = cmd.Run()
	stdout = out.String()
	stderr = errOut.String()
	if err == nil {
		return stdout, stderr, 0, nil
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		return stdout, stderr, exitErr.ExitCode(), nil
	}
	return stdout, stderr, -1, err
}
