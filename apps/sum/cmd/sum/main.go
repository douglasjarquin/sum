package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/buildinfo"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/redact"
	"github.com/douglasjarquin/sum/apps/sum/internal/service"
	"github.com/douglasjarquin/sum/apps/sum/internal/tui"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		if err == tui.ErrReload {
			os.Exit(75)
		}
		fmt.Fprintln(os.Stderr, redact.String(err.Error()))
		os.Exit(1)
	}
}

func waitForHost(socket string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		callCtx, stop := context.WithTimeout(ctx, 250*time.Millisecond)
		_, err := protocol.Call(callCtx, socket, protocol.Request{Command: "status"})
		stop()
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("host did not become ready: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func printSupervisorStatus() error {
	status, err := service.Status()
	if err != nil {
		return err
	}
	fmt.Printf("supervisor: platform=%s configured=%t loaded=%t running=%t enabled=%s state=%s linger=%s\n", status.Platform, status.Configured, status.Loaded, status.Running, status.Enabled, status.State, status.Linger)
	fmt.Printf("supervisor session: %s\n", status.SessionRequirement)
	return nil
}

func hostSocketAbsent(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

func probeExistingHost(socket string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := protocol.Call(ctx, socket, protocol.Request{Command: "status"})
	if err == nil {
		return true, nil
	}
	if hostSocketAbsent(err) {
		return false, nil
	}
	return false, fmt.Errorf("cannot safely determine existing host state before service operation: %w", err)
}

func run(args []string) error {
	base, err := service.StateDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(base, "sum", "runtime")
	if len(args) == 2 && args[0] == "dev" {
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
			err = tui.RunDevelopment(socket, args[1])
		}
		if shutdown := errors.Join(h.Close(), <-done); shutdown != nil {
			return errors.Join(err, shutdown)
		}
		return err
	}
	if len(args) == 1 && args[0] == "version" {
		fmt.Println(buildinfo.String())
		return nil
	}
	if len(args) >= 1 && (args[0] == "doctor" || args[0] == "diagnostics") {
		return runDoctor(base, args[1:])
	}
	if len(args) >= 1 && args[0] == "backup" {
		return runBackup(dir, args[1:])
	}
	if len(args) >= 1 && args[0] == "restore" {
		return runRestore(dir, args[1:])
	}
	if len(args) >= 2 && args[0] == "engine" {
		switch args[1] {
		case "login":
			if len(args) > 3 {
				return errors.New("usage: sum engine login [MODEL]")
			}
			model := defaultModel
			if len(args) == 3 {
				model = args[2]
			}
			return loginEngine(base, model)
		case "logout":
			if len(args) != 2 {
				return errors.New("usage: sum engine logout")
			}
			profile := filepath.Join(base, "sum", "engine")
			if err := privateDirectory(profile); errors.Is(err, os.ErrNotExist) {
				fmt.Println("isolated local credential removed")
				return nil
			} else if err != nil {
				return err
			}
			err := os.Remove(filepath.Join(profile, "auth.json"))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			fmt.Println("isolated local credential removed")
			return nil
		}
		return errors.New("usage: sum engine login [MODEL] | logout")
	}
	if (len(args) == 1 && args[0] == "tui") || (len(args) == 3 && args[0] == "tui" && args[1] == "--space" && args[2] != "") {
		socket := filepath.Join(dir, "host.sock")
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, statusErr := protocol.Call(ctx, socket, protocol.Request{Command: "status"})
		cancel()
		if statusErr != nil {
			if !hostSocketAbsent(statusErr) {
				return fmt.Errorf("cannot safely determine existing host state before starting the service: %w", statusErr)
			}
			configured, err := service.Configured()
			if err != nil {
				return err
			}
			if !configured {
				return errors.New("host is not running; start it or opt in with sum host setup")
			}
			if err = service.Start(); err != nil {
				return err
			}
			if err = waitForHost(socket, 5*time.Second); err != nil {
				return err
			}
		}
		space := ""
		if len(args) == 3 {
			space = args[2]
		} else {
			space, err = tui.Select(socket)
			if err != nil {
				return err
			}
			if space == "" {
				return nil
			}
		}
		return tui.Run(socket, space)
	}
	if len(args) != 2 || args[0] != "host" {
		return errors.New("usage: sum host setup|start|run|status|stop|uninstall | sum backup [--json] [--runtime DIR] DEST | sum restore [--json] [--runtime DIR] BACKUP | sum engine login [MODEL]|logout | sum tui [--space NAME] | sum doctor [--json] [--export PATH] | sum version")
	}
	switch args[1] {
	case "setup":
		running, err := probeExistingHost(filepath.Join(dir, "host.sock"))
		if err != nil {
			return err
		}
		if running {
			return errors.New("host is already running; stop it before installing a supervised service definition")
		}
		return service.Setup()
	case "start":
		running, err := probeExistingHost(filepath.Join(dir, "host.sock"))
		if err != nil {
			return err
		}
		if running {
			fmt.Println("host is already running")
			return nil
		}
		return service.Start()
	case "uninstall":
		if err := service.Uninstall(); err != nil {
			return err
		}
		fmt.Println("host service uninstalled; application state retained")
		return nil
	case "run":
		h, err := host.Open(dir)
		if err != nil {
			return err
		}
		if err = configureEngine(h, base); err != nil {
			return errors.Join(err, h.Close())
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		done := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				h.Close()
			case <-done:
			}
		}()
		err = h.Serve()
		close(done)
		return errors.Join(err, h.Close())
	case "status", "stop":
		var serviceErr error
		serviceStopped := false
		if args[1] == "stop" {
			configured, err := service.Configured()
			if err != nil {
				return err
			}
			if configured {
				serviceErr = service.Stop()
				if serviceErr == nil {
					serviceStopped = true
				} else if errors.Is(serviceErr, service.ErrNotRunning) {
					serviceErr = nil
				}
			}
		}
		if args[1] == "status" {
			if err := printSupervisorStatus(); err != nil {
				return err
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err = protocol.Call(ctx, filepath.Join(dir, "host.sock"), protocol.Request{Command: args[1]})
		if err != nil {
			if serviceStopped && (errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)) {
				fmt.Println("host service stopped")
				return serviceErr
			}
			return errors.Join(serviceErr, err)
		}
		if args[1] == "status" {
			fmt.Println("host is running")
		} else if serviceStopped {
			fmt.Println("host service stopped; foreground host admission closed")
		} else {
			fmt.Println("foreground host admission closed")
		}
		return serviceErr
	default:
		return errors.New("usage: sum host setup|start|run|status|stop|uninstall")
	}
}
