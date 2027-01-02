package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeLinuxFakeCommand(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestApprovedLinuxSetupStatusAndUninstallUseUserSystemdAndLingerEvidence(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "systemctl.log")
	writeLinuxFakeCommand(t, bin, "systemctl", `
printf '%s\n' "$*" >> '`+log+`'
case " $* " in
  *" show "*) printf 'loaded\n'; exit 0 ;;
  *" is-enabled "*) printf 'enabled\n'; exit 0 ;;
  *" is-active "*) printf 'active\n'; exit 0 ;;
esac
exit 0
`)
	writeLinuxFakeCommand(t, bin, "loginctl", `
if [ "$1" = show-user ]; then printf 'yes\n'; exit 0; fi
exit 1
`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("SUM_STATE_DIR", filepath.Join(root, "state"))
	t.Setenv("SUM_SERVICE_LABEL", "sum.test-linux")
	t.Setenv("SUM_HELPER_CHECKOUT", filepath.Join(root, "helper checkout"))
	writeLinuxFakeCommand(t, bin, "python3", "echo /opt/python/3.13.5/bin/python3.13\necho 3.13.5\n")
	t.Setenv("SUM_ROUTE_PYTHON", "")
	t.Setenv("SUM_JUDGE_PIN", "sha256:test")
	t.Setenv("SUM_JUDGE_HOOKS", "review,routine")
	t.Setenv("SUM_JUDGMENT_GRANTS", filepath.Join(root, "grants", "$HOME", "100%sure.json"))
	t.Setenv("SUM_ACCOUNT_EVIDENCE", "work-account")
	t.Setenv("SUM_REMAINDER_BIN", "/opt/remainder/bin/remainder")
	t.Setenv("USER", "sumtest")

	if err := Setup(); err != nil {
		t.Fatal(err)
	}
	unitPath := filepath.Join(root, "config", "systemd", "user", "sum.test-linux.service")
	info, err := os.Lstat(unitPath)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		t.Fatalf("unit mode=%o", info.Mode().Perm())
	}
	body, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, want := range []string{
		"ExecStart=\"",
		" host run\n",
		"Restart=on-failure",
		"RestartSec=2",
		"UMask=0077",
		"StandardOutput=journal",
		"StandardError=journal",
		"WantedBy=default.target",
		`Environment="SUM_STATE_DIR=` + filepath.Join(root, "state") + `"`,
		`Environment="SUM_ACCOUNT_EVIDENCE=work-account"`,
		`Environment="SUM_ROUTE_PYTHON=/opt/python/3.13.5/bin/python3.13"`,
		`Environment="SUM_REMAINDER_BIN=/opt/remainder/bin/remainder"`,
		`Environment="SUM_JUDGMENT_GRANTS=` + filepath.Join(root, "grants", "$HOME", "100%%sure.json") + `"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("unit missing %q:\n%s", want, text)
		}
	}
	status, err := Status()
	if err != nil {
		t.Fatal(err)
	}
	if !status.Configured || !status.Loaded || !status.Running || status.Enabled != EnabledStateEnabled || status.Linger != "enabled" || status.Platform != "linux" || status.State != "active" {
		t.Fatalf("linux supervisor status: %+v", status)
	}
	if !strings.Contains(status.SessionRequirement, "linger") || len(status.Prerequisites) == 0 {
		t.Fatalf("linux supervisor prerequisites missing: %+v", status)
	}
	if err = Uninstall(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Lstat(unitPath); !os.IsNotExist(err) {
		t.Fatalf("unit remains after uninstall: %v", err)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"daemon-reload", "enable --now sum.test-linux.service", "stop sum.test-linux.service", "disable sum.test-linux.service"} {
		if !strings.Contains(string(calls), want) {
			t.Fatalf("systemctl calls missing %q:\n%s", want, calls)
		}
	}
}

func TestApprovedLinuxStatusReportsOrphanedRunningJob(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	writeLinuxFakeCommand(t, bin, "systemctl", `
case " $* " in
  *" show "*) printf 'loaded\n'; exit 0 ;;
  *" is-enabled "*) printf 'transient\n'; exit 0 ;;
  *" is-active "*) printf 'active\n'; exit 0 ;;
esac
exit 1
`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("SUM_SERVICE_LABEL", "sum.test-orphan")
	t.Setenv("USER", "sumtest")
	status, err := Status()
	if err != nil {
		t.Fatal(err)
	}
	if status.Configured || !status.Loaded || !status.Running || status.State != "orphaned_active" {
		t.Fatalf("orphaned systemd job status: %+v", status)
	}
	if status.Enabled != EnabledStateNotApplicable {
		t.Fatalf("transient orphaned unit enablement: %+v", status)
	}
}

func TestApprovedSystemdEnabledStateIsExplicit(t *testing.T) {
	for output, want := range map[string]string{
		"enabled\n":   EnabledStateEnabled,
		"disabled\n":  EnabledStateDisabled,
		"transient\n": EnabledStateNotApplicable,
		"unexpected":  EnabledStateUnknown,
	} {
		if got := systemdEnabledState(output); got != want {
			t.Fatalf("systemd enablement %q = %q, want %q", output, got, want)
		}
	}
}

func TestLinuxSetupLeavesNoDefinitionWhenTheServiceCannotStart(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\necho 'Failed to connect to bus: No medium found' >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("SUM_STATE_DIR", filepath.Join(root, "state"))
	t.Setenv("SUM_SERVICE_LABEL", "org.sum.test-cannot-start")
	t.Setenv("SUM_HELPER_CHECKOUT", "")
	if err := Setup(); err == nil {
		t.Fatal("setup without a user service manager succeeded")
	}
	if configured, err := Configured(); err != nil || configured {
		t.Fatalf("a definition that cannot start was kept: %t, %v", configured, err)
	}
}
