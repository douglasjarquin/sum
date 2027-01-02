package service

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
)

const unitName = "sum-thread-host.service"

func definition(executable string) ([]byte, error) {
	if !filepath.IsAbs(executable) || strings.ContainsAny(executable, "\x00\r\n") {
		return nil, errors.New("host executable path must be absolute and contain no line breaks")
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
	return []byte(linuxUnit(executable, environment[0], environment[1], environment[2], environment[3], environment[4], environment[5], environment[6], environment[7])), nil
}
func unitPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	name, err := serviceName(strings.TrimSuffix(unitName, ".service"))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "systemd", "user", name+".service"), nil
}
func systemctl(args ...string) error {
	out, err := exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}
func Setup() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	data, err := definition(exe)
	if err != nil {
		return err
	}
	path, err := unitPath()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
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
	name, err := serviceName(strings.TrimSuffix(unitName, ".service"))
	if err != nil {
		os.Remove(path)
		return err
	}
	if err = systemctl("daemon-reload"); err == nil {
		err = systemctl("enable", "--now", name+".service")
	}
	if err != nil {
		// A definition that cannot start would make every later start fail the same way.
		_ = systemctl("disable", name+".service")
		os.Remove(path)
		_ = systemctl("daemon-reload")
		return err
	}
	return nil
}
func Start() error {
	name, err := serviceName(strings.TrimSuffix(unitName, ".service"))
	if err != nil {
		return err
	}
	return systemctl("start", name+".service")
}
func Stop() error {
	name, err := serviceName(strings.TrimSuffix(unitName, ".service"))
	if err != nil {
		return err
	}
	unit := name + ".service"
	if err = systemctl("stop", unit); err == nil {
		return nil
	}
	probe := exec.Command("systemctl", "--user", "is-active", "--quiet", unit).Run()
	var exit *exec.ExitError
	if errors.As(probe, &exit) && (exit.ExitCode() == 3 || exit.ExitCode() == 4) {
		return ErrNotRunning
	}
	return err
}
func Configured() (bool, error) {
	path, err := unitPath()
	if err != nil {
		return false, err
	}
	_, err = os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func lingerState() string {
	userName := ""
	if current, err := user.Current(); err == nil {
		userName = current.Username
	}
	if userName == "" {
		userName = os.Getenv("USER")
	}
	if userName == "" {
		return "unknown"
	}
	out, err := exec.Command("loginctl", "show-user", userName, "-p", "Linger", "--value").Output()
	if err != nil {
		return "unknown"
	}
	return parseLinger(string(out))
}

func systemdEnabledState(output string) string {
	switch strings.TrimSpace(output) {
	case "enabled", "enabled-runtime":
		return EnabledStateEnabled
	case "disabled":
		return EnabledStateDisabled
	case "static", "indirect", "generated", "transient", "alias":
		return EnabledStateNotApplicable
	default:
		return EnabledStateUnknown
	}
}

func Status() (SupervisorStatus, error) {
	base := strings.TrimSuffix(unitName, ".service")
	name, err := serviceName(base)
	if err != nil {
		return SupervisorStatus{}, err
	}
	unit := name + ".service"
	path, err := unitPath()
	if err != nil {
		return SupervisorStatus{}, err
	}
	status := SupervisorStatus{Platform: "linux", Label: unit, DefinitionPath: path, Enabled: EnabledStateUnknown, Linger: lingerState(), State: "unconfigured", SessionRequirement: "systemd user manager; linger is required to survive logout or start at boot before login", Prerequisites: linuxPrerequisites()}
	if _, err = os.Lstat(path); err == nil {
		status.Configured = true
		status.State = "configured_inactive"
	} else if !errors.Is(err, os.ErrNotExist) {
		return status, err
	}
	loadOut, loadErr := exec.Command("systemctl", "--user", "show", unit, "-p", "LoadState", "--value").Output()
	if loadErr == nil {
		loadState := strings.TrimSpace(string(loadOut))
		status.Loaded = loadState == "loaded"
		status.Detail = "load_state=" + loadState
	} else {
		status.State = "unknown"
		status.Detail = loadErr.Error()
	}
	enabledOut, _ := exec.Command("systemctl", "--user", "is-enabled", unit).Output()
	status.Enabled = systemdEnabledState(string(enabledOut))
	activeOut, activeErr := exec.Command("systemctl", "--user", "is-active", unit).Output()
	if activeErr == nil || len(bytes.TrimSpace(activeOut)) != 0 {
		running, activeState := parseSystemdActive(string(activeOut))
		if status.Configured || status.Loaded || running {
			status.Running = running
			status.State = activeState
		}
	} else if status.State != "unknown" {
		status.Detail = strings.TrimSpace(status.Detail + " " + activeErr.Error())
	}
	if !status.Configured && status.Loaded {
		if status.Running {
			status.State = "orphaned_active"
		} else {
			status.State = "orphaned_loaded"
		}
	}
	return status, nil
}

func Uninstall() error {
	base := strings.TrimSuffix(unitName, ".service")
	name, err := serviceName(base)
	if err != nil {
		return err
	}
	unit := name + ".service"
	if err = Stop(); err != nil && !errors.Is(err, ErrNotRunning) {
		return err
	}
	_ = systemctl("disable", unit)
	path, err := unitPath()
	if err != nil {
		return err
	}
	if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return systemctl("daemon-reload")
}
