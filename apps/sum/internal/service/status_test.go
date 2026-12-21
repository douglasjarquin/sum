package service

import (
	"strings"
	"testing"
)

func TestApprovedSupervisorStatusParsing(t *testing.T) {
	loaded, running, state := parseLaunchdPrint("org.sum.thread-host\n\tstate = running\n\tpid = 432\n")
	if !loaded || !running || state != "running" {
		t.Fatalf("launchd print parse loaded=%v running=%v state=%q", loaded, running, state)
	}
	_, running, state = parseLaunchdPrint("\tstate = not running\n\tpid = 0\n")
	if running || state != "not running" {
		t.Fatalf("stopped launchd parse running=%v state=%q", running, state)
	}
	running, state = parseSystemdActive("active\n")
	if !running || state != "active" {
		t.Fatalf("systemd active parse running=%v state=%q", running, state)
	}
	running, state = parseSystemdActive("inactive\n")
	if running || state != "inactive" {
		t.Fatalf("systemd inactive parse running=%v state=%q", running, state)
	}
	for input, want := range map[string]string{"yes\n": "enabled", "no\n": "disabled", "true": "enabled", "false": "disabled", "unexpected": "unknown"} {
		if got := parseLinger(input); got != want {
			t.Fatalf("linger %q = %q, want %q", input, got, want)
		}
	}
}

func TestApprovedLinuxUnitSupervisionAndLogoutGuidance(t *testing.T) {
	unit := linuxUnit("/opt/sum/bin/sum", "/var/lib/sum-state", "", "", "", "", "", "", "")
	for _, want := range []string{"Restart=on-failure", "RestartSec=2", "UMask=0077", "StandardOutput=journal", "StandardError=journal", "WantedBy=default.target", `Environment="SUM_STATE_DIR=/var/lib/sum-state"`} {
		if !strings.Contains(unit, want) {
			t.Fatalf("linux unit missing %q:\n%s", want, unit)
		}
	}
	escaped := linuxUnit("/opt/sum 100%/$bin/sum", "/var/lib/sum-state", "", "", "", "", "", "", "")
	if !strings.Contains(escaped, `ExecStart="/opt/sum 100%%/$$bin/sum" host run`) {
		t.Fatalf("linux unit did not preserve executable characters safely:\n%s", escaped)
	}
	prereqs := linuxPrerequisites()
	joined := strings.Join(prereqs, "\n")
	for _, want := range []string{"loginctl enable-linger", "after logout", "reboot", "KillUserProcesses=yes"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("linux prerequisite guidance missing %q: %q", want, joined)
		}
	}
	darwin := strings.Join(darwinPrerequisites(), "\n")
	for _, want := range []string{"graphical Aqua session", "FileVault", "log back in", "detached shell"} {
		if !strings.Contains(darwin, want) {
			t.Fatalf("darwin prerequisite guidance missing %q: %q", want, darwin)
		}
	}
}
