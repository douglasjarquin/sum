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

func rootUsage() string {
	return `sum - operate the optional Sum Thread application

usage:
  sum host setup|start|run|status|stop|uninstall
  sum connections ...
  sum routines ...
  sum tasks ...
  sum results ...
  sum backup [--json] [--runtime DIR] DEST
  sum restore [--json] [--runtime DIR] BACKUP
  sum engine login [MODEL] | sum engine logout
  sum tui [--space NAME]
  sum doctor [--json] [--export PATH]
  sum diagnostics [--json] [--export PATH]
  sum version

Use "sum COMMAND --help", "sum COMMAND -h", or "sum COMMAND help" for
command-specific usage. There is no separate "sum service" supervisor command;
use the sum host service commands shown by "sum service --help".`
}

func hostUsage() string {
	return `sum host - run and supervise the local host

usage:
  sum host setup      install and start the user-service definition
  sum host start      start the configured user service
  sum host run        run the host in the foreground
  sum host status     print supervisor and host socket status
  sum host stop       stop the supervised service or close foreground admission
  sum host uninstall  remove the user-service definition and retain state`
}

func hostSubcommandUsage(sub string) string {
	switch sub {
	case "setup":
		return "usage: sum host setup\n\nInstall and start the user-service definition. Stop a running compatible host before setup."
	case "start":
		return "usage: sum host start\n\nStart the configured user service. This is a no-op when a compatible host is already reachable."
	case "run":
		return "usage: sum host run\n\nRun the host in the foreground using the configured state directory."
	case "status":
		return "usage: sum host status\n\nPrint supervisor configuration, runtime state, session prerequisite, and host socket reachability."
	case "stop":
		return "usage: sum host stop\n\nStop a configured supervised service and close admission on a reachable foreground host."
	case "uninstall":
		return "usage: sum host uninstall\n\nRemove the user-service definition after stopping it. Application state is retained."
	default:
		return hostUsage()
	}
}

func engineUsage() string {
	return `sum engine - manage the isolated Pi engine credential

usage:
  sum engine login [MODEL]
  sum engine logout
  sum engine auth-lock --profile DIR`
}

func engineSubcommandUsage(sub string) string {
	if sub == "login" {
		return "usage: sum engine login [MODEL]\n\nStart the interactive isolated Pi sign-in. The default model is the application default when MODEL is omitted."
	}
	if sub == "logout" {
		return "usage: sum engine logout\n\nRemove the isolated local Pi credential. This does not revoke the provider authorization."
	}
	if sub == "auth-lock" {
		return "usage: sum engine auth-lock --profile DIR\n\nHold the kernel-managed isolated Pi credential lock until stdin closes. This is an internal sidecar helper command."
	}
	return engineUsage()
}

func tuiUsage() string {
	return `usage: sum tui [--space NAME]

Open the operator terminal UI. Without --space, sum tui first prompts for a space.
If no host is reachable, the TUI starts a configured supervised host when one exists.`
}

func serviceUsage() string {
	return `sum service - compatibility guidance

There is no separate "sum service" command in this distribution.
Use these host service commands instead:
  sum host setup      install and start the user-service definition
  sum host start      start the configured user service
  sum host stop       stop the supervised service or close foreground admission
  sum host status     print supervisor and host socket status
  sum host uninstall  remove the user-service definition and retain state`
}

func versionUsage() string {
	return "usage: sum version\n\nPrint the linked application version and commit metadata."
}

func doctorUsage() string {
	return "usage: sum doctor [--json] [--export PATH]\n       sum diagnostics [--json] [--export PATH]\n\nRun local health probes and optionally write a redacted diagnostic export."
}

func backupUsage() string {
	return "usage: sum backup [--json] [--runtime DIR] DEST\n\nWrite a verified backup of the host runtime to DEST."
}

func restoreUsage() string {
	return "usage: sum restore [--json] [--runtime DIR] BACKUP\n\nRestore a verified backup into the host runtime. Review reconciliation before starting the host."
}

func helpToken(arg string) bool {
	return arg == "--help" || arg == "-h" || arg == "help"
}

func helpFlagPresent(args []string) bool {
	for _, arg := range args {
		if arg == "--help" || arg == "-h" {
			return true
		}
	}
	return false
}

func helpRequested(args []string) bool {
	return len(args) != 0 && args[0] == "help" || helpFlagPresent(args)
}

func printCLIUsage(text string) {
	fmt.Fprintln(cliStdout, text)
}

func validHostSubcommand(sub string) bool {
	switch sub {
	case "setup", "start", "run", "status", "stop", "uninstall":
		return true
	default:
		return false
	}
}

func hostHelp(args []string) bool {
	if len(args) < 2 || args[0] != "host" {
		return false
	}
	if helpToken(args[1]) {
		printCLIUsage(hostUsage())
		return true
	}
	if validHostSubcommand(args[1]) && helpRequested(args[2:]) {
		printCLIUsage(hostSubcommandUsage(args[1]))
		return true
	}
	return false
}

func engineHelp(args []string) bool {
	if len(args) == 0 || args[0] != "engine" {
		return false
	}
	if len(args) >= 2 && helpToken(args[1]) {
		printCLIUsage(engineUsage())
		return true
	}
	if len(args) >= 2 && (args[1] == "login" || args[1] == "logout" || args[1] == "auth-lock") && helpRequested(args[2:]) {
		printCLIUsage(engineSubcommandUsage(args[1]))
		return true
	}
	return false
}

func run(args []string) error {
	base, err := service.StateDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(base, "sum", "runtime")
	if len(args) != 0 && helpToken(args[0]) {
		printCLIUsage(rootUsage())
		return nil
	}
	if len(args) >= 1 && args[0] == "version" {
		if helpRequested(args[1:]) {
			printCLIUsage(versionUsage())
			return nil
		}
		if len(args) == 1 {
			fmt.Println(buildinfo.String())
			return nil
		}
		return errors.New(versionUsage())
	}
	if len(args) >= 1 && (args[0] == "doctor" || args[0] == "diagnostics") {
		if helpRequested(args[1:]) {
			printCLIUsage(doctorUsage())
			return nil
		}
		return runDoctor(base, args[1:])
	}
	if len(args) >= 1 && args[0] == "backup" {
		if helpRequested(args[1:]) {
			printCLIUsage(backupUsage())
			return nil
		}
		return runBackup(dir, args[1:])
	}
	if len(args) >= 1 && args[0] == "connections" {
		err := runConnections(dir, args[1:])
		if errors.Is(err, errHelpRequested) {
			return nil
		}
		return err
	}
	if len(args) >= 1 && args[0] == "routines" {
		err := runRoutines(dir, args[1:])
		if errors.Is(err, errHelpRequested) {
			return nil
		}
		return err
	}
	if len(args) >= 1 && args[0] == "tasks" {
		err := runTasks(dir, args[1:])
		if errors.Is(err, errHelpRequested) {
			return nil
		}
		return err
	}
	if len(args) >= 1 && args[0] == "results" {
		err := runResults(dir, args[1:])
		if errors.Is(err, errHelpRequested) {
			return nil
		}
		return err
	}
	if len(args) >= 1 && args[0] == "restore" {
		if helpRequested(args[1:]) {
			printCLIUsage(restoreUsage())
			return nil
		}
		return runRestore(dir, args[1:])
	}
	if len(args) >= 1 && args[0] == "service" {
		if len(args) == 1 || helpRequested(args[1:]) {
			printCLIUsage(serviceUsage())
			return nil
		}
		return errors.New(serviceUsage())
	}
	if len(args) >= 1 && args[0] == "tui" && helpRequested(args[1:]) {
		printCLIUsage(tuiUsage())
		return nil
	}
	if hostHelp(args) || engineHelp(args) {
		return nil
	}
	if len(args) >= 2 && args[0] == "engine" {
		switch args[1] {
		case "auth-lock":
			return runEngineAuthLock(args[2:])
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
		return errors.New(rootUsage())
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
		return errors.New(hostUsage())
	}
}
