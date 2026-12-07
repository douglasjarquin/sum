package service

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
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
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`)
	escaped := replacer.Replace(executable)
	return []byte("[Unit]\nDescription=Sum Thread host\n\n[Service]\nEnvironment=\"SUM_STATE_DIR=" + replacer.Replace(state) + "\"\nExecStart=\"" + escaped + "\" host run\nRestart=on-failure\n\n[Install]\nWantedBy=default.target\n"), nil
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
	if err = systemctl("daemon-reload"); err != nil {
		return err
	}
	name, err := serviceName(strings.TrimSuffix(unitName, ".service"))
	if err != nil {
		return err
	}
	return systemctl("enable", "--now", name+".service")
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
