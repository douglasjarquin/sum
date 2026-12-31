// Package update installs and updates the released application.
//
// The embedded install.sh is the one implementation of finding, verifying, and
// installing a release. The website serves the same file for first installs.
package update

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

//go:embed install.sh
var script string

const checkInterval = 24 * time.Hour

// Prefix returns the installation prefix when the running executable is a
// release installed as PREFIX/lib/sum/sum, the only layout this package replaces.
func Prefix() (string, bool) {
	executable, err := os.Executable()
	if err != nil {
		return "", false
	}
	if executable, err = filepath.EvalSymlinks(executable); err != nil {
		return "", false
	}
	return prefixOf(executable)
}

func prefixOf(executable string) (string, bool) {
	prefix, ok := strings.CutSuffix(executable, filepath.Join("lib", "sum", "sum"))
	if !ok || !strings.HasSuffix(prefix, string(filepath.Separator)) || len(prefix) < 2 {
		return "", false
	}
	return filepath.Clean(prefix), true
}

// Due reports whether a release check is due and records the attempt, so a
// failing or slow check delays a launch at most once per interval.
func Due(stamp string, now time.Time) bool {
	if info, err := os.Stat(stamp); err == nil && now.Sub(info.ModTime()) < checkInterval && !info.ModTime().After(now) {
		return false
	}
	if err := os.MkdirAll(filepath.Dir(stamp), 0700); err != nil {
		return false
	}
	if err := os.WriteFile(stamp, nil, 0600); err != nil {
		return false
	}
	return os.Chtimes(stamp, now, now) == nil
}

func run(ctx context.Context, prefix, mode string) (string, error) {
	cmd := exec.CommandContext(ctx, "sh", "-s", "--", mode)
	cmd.Stdin = strings.NewReader(script)
	cmd.Env = append(os.Environ(), "SUM_INSTALL_PREFIX="+prefix)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if message := strings.TrimSpace(stderr.String()); message != "" {
			return "", errors.New(message)
		}
		return "", fmt.Errorf("sum install: %w", err)
	}
	return strings.TrimSpace(stdout.String()), nil
}

// Latest returns the newest released version for this platform.
func Latest(ctx context.Context, prefix string) (string, error) {
	return run(ctx, prefix, "latest")
}

// Install replaces the installation under prefix with the newest release,
// stopping a running host first.
func Install(ctx context.Context, prefix string) error {
	_, err := run(ctx, prefix, "install")
	return err
}
