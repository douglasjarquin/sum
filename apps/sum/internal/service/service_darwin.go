// Package service manages the optional per-user host service.
package service

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const label = "org.sum.thread-host"

func definition(executable string) ([]byte, error) {
	if !filepath.IsAbs(executable) || strings.ContainsAny(executable, "\x00\r\n") {
		return nil, errors.New("host executable path must be absolute and contain no line breaks")
	}
	name, err := serviceName(label)
	if err != nil {
		return nil, err
	}
	state, err := StateDir()
	if err != nil {
		return nil, err
	}
	environment := []string{state, os.Getenv("SUM_HELPER_CHECKOUT"), "", os.Getenv("SUM_JUDGE_PIN"), os.Getenv("SUM_JUDGE_HOOKS"), os.Getenv("SUM_JUDGMENT_GRANTS"), os.Getenv("SUM_ACCOUNT_EVIDENCE"), os.Getenv("SUM_REMAINDER_BIN")}
	if err = validateServiceEnvironment(environment...); err != nil {
		return nil, err
	}
	if environment[2], err = routeInterpreter(environment[1]); err != nil {
		return nil, err
	}
	return []byte(darwinPlist(name, executable, environment[0], environment[1], environment[2], environment[3], environment[4], environment[5], environment[6], environment[7])), nil
}

func agentPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	name, err := serviceName(label)
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", name+".plist"), nil
}
func domain() string { return "gui/" + strconv.Itoa(os.Getuid()) }
func Setup() error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	data, err := definition(executable)
	if err != nil {
		return err
	}
	path, err := agentPath()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	state, stateErr := StateDir()
	if stateErr != nil {
		return stateErr
	}
	if err = os.MkdirAll(filepath.Join(state, "sum", "logs"), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("create service definition: %w", err)
	}
	if _, err = file.Write(data); err != nil {
		file.Close()
		os.Remove(path)
		return err
	}
	if err = file.Close(); err != nil {
		os.Remove(path)
		return err
	}
	if err = Start(); err != nil {
		// A definition that cannot start would make every later start fail the same way.
		os.Remove(path)
		return err
	}
	return nil
}
func Start() error {
	path, err := agentPath()
	if err != nil {
		return err
	}
	name, err := serviceName(label)
	if err != nil {
		return err
	}
	target := domain() + "/" + name
	if err = exec.Command("launchctl", "print", target).Run(); err == nil {
		out, err := exec.Command("launchctl", "kickstart", target).CombinedOutput()
		if err != nil {
			return fmt.Errorf("launchctl kickstart: %w: %s", err, bytes.TrimSpace(out))
		}
		return nil
	}
	out, err := exec.Command("launchctl", "bootstrap", domain(), path).CombinedOutput()
	if err != nil {
		if checkErr := exec.Command("launchctl", "print", target).Run(); checkErr == nil {
			return nil
		}
		return fmt.Errorf("launchctl bootstrap: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}
func Configured() (bool, error) {
	path, err := agentPath()
	if err != nil {
		return false, err
	}
	_, err = os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
func Stop() error {
	name, err := serviceName(label)
	if err != nil {
		return err
	}
	out, err := exec.Command("launchctl", "bootout", domain()+"/"+name).CombinedOutput()
	if err != nil {
		if bytes.Contains(out, []byte("Could not find service")) || bytes.Contains(out, []byte("No such process")) {
			return ErrNotRunning
		}
		return fmt.Errorf("launchctl bootout: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

func Status() (SupervisorStatus, error) {
	name, err := serviceName(label)
	if err != nil {
		return SupervisorStatus{}, err
	}
	path, err := agentPath()
	if err != nil {
		return SupervisorStatus{}, err
	}
	status := SupervisorStatus{Platform: "darwin", Label: name, DefinitionPath: path, Enabled: EnabledStateNotApplicable, Linger: "not_applicable", State: "unconfigured", SessionRequirement: "logged-in graphical Aqua user session", Prerequisites: darwinPrerequisites()}
	if _, err = os.Lstat(path); err == nil {
		status.Configured = true
		status.State = "configured_not_loaded"
	} else if !errors.Is(err, os.ErrNotExist) {
		return status, err
	}
	out, err := exec.Command("launchctl", "print", domain()+"/"+name).CombinedOutput()
	if err != nil {
		status.Detail = strings.TrimSpace(string(out))
		if status.Detail == "" {
			status.Detail = err.Error()
		}
		return status, nil
	}
	status.Loaded, status.Running, status.State = parseLaunchdPrint(string(out))
	if !status.Configured && status.Loaded {
		if status.Running {
			status.State = "orphaned_running"
		} else {
			status.State = "orphaned_loaded"
		}
	}
	return status, nil
}

func Uninstall() error {
	if err := Stop(); err != nil && !errors.Is(err, ErrNotRunning) {
		return err
	}
	path, err := agentPath()
	if err != nil {
		return err
	}
	if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
