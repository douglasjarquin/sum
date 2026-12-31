package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/service"
	"github.com/douglasjarquin/sum/apps/sum/internal/tui"
)

// runDevelopmentTUI opens the development TUI on the private host's socket.
// Tests replace it, because the real one needs a terminal.
var runDevelopmentTUI = tui.RunDevelopment

func devUsage() string {
	return `usage: sum dev SPACE
       sum dev --state-dir

Run a private host and the development TUI for SPACE in this terminal.
Its state root is SUM_TUI_STATE_DIR, or ~/.sum/tui-dev when that is unset;
SUM_STATE_DIR does not choose it. With symlinks resolved, a root that is,
contains or lies inside the regular state root is refused before anything
is created. --state-dir prints that root; the ./tui launcher signs in there.
The host stops when the TUI exits. Outside the palette, F5 exits with
status 75 so the ./tui launcher rebuilds and reopens it, unless the
composer holds a draft or a host request or typed read is still unanswered.`
}

// devStateDir is the development state root: SUM_TUI_STATE_DIR, or
// ~/.sum/tui-dev. It never follows SUM_STATE_DIR. With symlinks resolved in
// both paths, it refuses a root that is the root an ordinary command would
// use, lies inside it, or contains it, before anything is created or printed.
// Links inside the development root are not followed. When the ordinary root
// cannot be determined there is nothing to compare, and dev proceeds.
func devStateDir() (string, error) {
	base := os.Getenv("SUM_TUI_STATE_DIR")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".sum", "tui-dev")
	} else if !filepath.IsAbs(base) || strings.ContainsAny(base, "\x00\r\n") {
		return "", errors.New("SUM_TUI_STATE_DIR must be an absolute path without line breaks")
	}
	base = filepath.Clean(base)
	ordinary, err := service.StateDir()
	if err != nil {
		return base, nil
	}
	ordinaryReal, err := resolvePath(ordinary)
	if err != nil {
		return base, nil
	}
	devReal, err := resolvePath(base)
	if err != nil {
		return "", fmt.Errorf("development state root %s: %w", base, err)
	}
	if within(ordinaryReal, devReal) || within(devReal, ordinaryReal) {
		return "", fmt.Errorf("development state root %s resolves to %s, which overlaps the regular state root %s; set SUM_TUI_STATE_DIR to a separate directory", base, devReal, ordinaryReal)
	}
	return base, nil
}

// resolvePath resolves symlinks in path. When path does not exist yet, it
// resolves the nearest existing ancestor and appends the missing names.
func resolvePath(path string) (string, error) {
	var missing []string
	for {
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			return filepath.Join(append([]string{resolved}, missing...)...), nil
		}
		if _, statErr := os.Lstat(path); !errors.Is(statErr, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(path)
		if parent == path {
			return "", err
		}
		missing = append([]string{filepath.Base(path)}, missing...)
		path = parent
	}
}

// within reports whether path is parent or lies inside it.
func within(parent, path string) bool {
	rel, err := filepath.Rel(parent, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func runDev(args []string) error {
	if helpRequested(args) {
		printCLIUsage(devUsage())
		return nil
	}
	if len(args) != 1 {
		return errors.New(devUsage())
	}
	base, err := devStateDir()
	if err != nil {
		return err
	}
	if args[0] == "--state-dir" {
		printCLIUsage(base)
		return nil
	}
	dir := filepath.Join(base, "sum", "runtime")
	h, err := host.Open(dir)
	if err != nil {
		return err
	}
	if err = configureEngine(h, base); err != nil {
		return errors.Join(err, h.Close())
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	socket := filepath.Join(dir, "host.sock")
	err = waitForHost(socket, 5*time.Second)
	if err == nil {
		err = runDevelopmentTUI(socket, args[0])
	}
	if shutdown := errors.Join(h.Close(), <-done); shutdown != nil {
		return errors.Join(err, shutdown)
	}
	return err
}
