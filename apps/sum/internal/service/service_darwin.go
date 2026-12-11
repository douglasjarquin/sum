// Package service manages the optional per-user host service.
package service

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

const label = "org.sum.thread-host"

func definition(executable string) ([]byte, error) {
	if !filepath.IsAbs(executable) {
		return nil, errors.New("host executable path must be absolute")
	}
	name, err := serviceName(label)
	if err != nil {
		return nil, err
	}
	state, err := StateDir()
	if err != nil {
		return nil, err
	}
	var escaped, escapedState bytes.Buffer
	if err := xml.EscapeText(&escapedState, []byte(state)); err != nil {
		return nil, err
	}
	if err := xml.EscapeText(&escaped, []byte(executable)); err != nil {
		return nil, err
	}
	helper := xmlEscape(os.Getenv("SUM_HELPER_CHECKOUT"))
	pin := xmlEscape(os.Getenv("SUM_JUDGE_PIN"))
	hooks := xmlEscape(os.Getenv("SUM_JUDGE_HOOKS"))
	grants := xmlEscape(os.Getenv("SUM_JUDGMENT_GRANTS"))
	accounts := xmlEscape(os.Getenv("SUM_ACCOUNT_EVIDENCE"))
	return []byte(xml.Header + `<plist version="1.0"><dict><key>Label</key><string>` + name + `</string><key>ProgramArguments</key><array><string>` + escaped.String() + `</string><string>host</string><string>run</string></array><key>EnvironmentVariables</key><dict><key>SUM_STATE_DIR</key><string>` + escapedState.String() + `</string><key>SUM_HELPER_CHECKOUT</key><string>` + helper + `</string><key>SUM_JUDGE_PIN</key><string>` + pin + `</string><key>SUM_JUDGE_HOOKS</key><string>` + hooks + `</string><key>SUM_JUDGMENT_GRANTS</key><string>` + grants + `</string><key>SUM_ACCOUNT_EVIDENCE</key><string>` + accounts + `</string></dict><key>RunAtLoad</key><true/><key>KeepAlive</key><true/></dict></plist>`), nil
}
func xmlEscape(value string) string {
	var escaped bytes.Buffer
	_ = xml.EscapeText(&escaped, []byte(value))
	return escaped.String()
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
	return Start()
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
