package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/buildinfo"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/service"
	"github.com/douglasjarquin/sum/apps/sum/internal/tui"
	"github.com/douglasjarquin/sum/apps/sum/internal/update"
)

// firstSpace is the space a launch opens when the host has none yet.
const firstSpace = "main"

// supervisor is the user-service surface a launch drives.
type supervisor struct {
	configured, running           func() (bool, error)
	setup, start, stop, uninstall func() error
}

var hostService = supervisor{
	configured: service.Configured,
	running: func() (bool, error) {
		status, err := service.Status()
		return status.Running, err
	},
	setup: service.Setup, start: service.Start, stop: service.Stop, uninstall: service.Uninstall,
}

// launchSpace reads the space from the arguments of a launch: none, or --space NAME.
func launchSpace(args []string) (string, bool) {
	if len(args) == 0 {
		return "", true
	}
	if len(args) == 2 && args[0] == "--space" && args[1] != "" {
		return args[1], true
	}
	return "", false
}

// launch opens the terminal UI, first bringing the installation and its host up to date.
func launch(base, dir, space string) error {
	if err := selfUpdate(base); err != nil {
		return err
	}
	socket := filepath.Join(dir, "host.sock")
	executable, err := os.Executable()
	if err == nil {
		executable, err = filepath.EvalSymlinks(executable)
	}
	if err != nil {
		return err
	}
	err = tui.Intro(func(status func(string)) error {
		return ensureHost(socket, buildinfo.String(), executable, hostService, status)
	})
	if errors.Is(err, tui.ErrCanceled) {
		return nil
	}
	if err != nil {
		return err
	}
	if space == "" {
		if space, err = chooseSpace(socket); err != nil || space == "" {
			return err
		}
	}
	return tui.Run(socket, space)
}

// selfUpdate replaces a released installation with the newest release and
// re-executes it. A development build, an unmanaged layout, and a failed or
// offline check all continue with the running version.
func selfUpdate(base string) error {
	prefix, managed := update.Prefix()
	if buildinfo.Version == "dev" || !managed {
		return nil
	}
	if !update.Due(filepath.Join(base, "sum", "update-check"), time.Now()) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	latest, err := update.Latest(ctx, prefix)
	cancel()
	current := strings.TrimPrefix(buildinfo.Version, "v")
	if err != nil || latest == current {
		return nil
	}
	fmt.Fprintf(os.Stderr, "Updating sum %s to %s\n", current, latest)
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Minute)
	err = update.Install(ctx, prefix)
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Update failed; continuing with sum %s: %v\n", current, err)
		return nil
	}
	executable := filepath.Join(prefix, "bin", "sum")
	return syscall.Exec(executable, append([]string{executable}, os.Args[1:]...), os.Environ())
}

// ensureHost leaves a host answering on socket. It installs the user service
// on first use and starts a stopped one. It restarts a running host only when
// that host is the supervised service running executable at another build,
// which is the state an update leaves; any other running host is used as it is.
func ensureHost(socket, build, executable string, sv supervisor, status func(string)) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	response, err := protocol.Call(ctx, socket, protocol.Request{Command: "status"})
	cancel()
	if err != nil && !hostSocketAbsent(err) {
		return fmt.Errorf("cannot safely determine existing host state before starting the service: %w", err)
	}
	configured, configuredErr := sv.configured()
	if configuredErr != nil {
		return configuredErr
	}
	if err == nil {
		if response.HostBuild == build || response.HostExecutable != executable || !configured {
			return nil
		}
		if running, runningErr := sv.running(); runningErr != nil || !running {
			return runningErr
		}
		status("Restarting the host")
		if err = sv.stop(); err != nil && !errors.Is(err, service.ErrNotRunning) {
			return err
		}
		if err = waitForHostStop(socket, 10*time.Second); err != nil {
			return err
		}
	}
	if configured {
		status("Starting the host")
		err = sv.start()
	} else {
		status("Setting up the host")
		if err = sv.setup(); err != nil {
			// A definition that cannot start would fail every later launch the same way.
			_ = sv.uninstall()
		}
	}
	if err != nil {
		return fmt.Errorf("the host user service did not start: %w\nRun \"sum host run\" in another terminal to use Sum without the service", err)
	}
	return waitForHost(socket, 10*time.Second)
}

func waitForHostStop(socket string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		_, err := protocol.Call(ctx, socket, protocol.Request{Command: "status"})
		cancel()
		if hostSocketAbsent(err) {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("host did not stop for its restart")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// chooseSpace opens the only space, prompts among several, and names the first one.
func chooseSpace(socket string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	response, err := protocol.Call(ctx, socket, protocol.Request{Command: "list-spaces"})
	if err != nil {
		return "", err
	}
	switch len(response.Spaces) {
	case 0:
		return firstSpace, nil
	case 1:
		return response.Spaces[0], nil
	}
	return tui.Select(socket)
}
