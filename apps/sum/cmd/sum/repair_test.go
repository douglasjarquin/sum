package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
	"github.com/douglasjarquin/sum/apps/sum/internal/service"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func captureCLIOutput(t *testing.T, run func() error) (string, string, error) {
	t.Helper()
	oldStdout := os.Stdout
	oldStderr := os.Stderr
	stdoutReader, stdoutWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderrReader, stderrWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutBody := make(chan []byte, 1)
	stderrBody := make(chan []byte, 1)
	go func() {
		body, _ := io.ReadAll(stdoutReader)
		stdoutBody <- body
	}()
	go func() {
		body, _ := io.ReadAll(stderrReader)
		stderrBody <- body
	}()
	os.Stdout = stdoutWriter
	os.Stderr = stderrWriter
	runErr := run()
	os.Stdout = oldStdout
	os.Stderr = oldStderr
	if err = stdoutWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err = stderrWriter.Close(); err != nil {
		t.Fatal(err)
	}
	stdout := string(<-stdoutBody)
	stderr := string(<-stderrBody)
	if err = stdoutReader.Close(); err != nil {
		t.Fatal(err)
	}
	if err = stderrReader.Close(); err != nil {
		t.Fatal(err)
	}
	return stdout, stderr, runErr
}

func chdirForTest(t *testing.T, dir string) {
	t.Helper()
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(previous); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	})
}

func TestApprovedBackupRestoreCLIAcceptsRelativeDestination(t *testing.T) {
	root := t.TempDir()
	runtimeDir := filepath.Join(root, "runtime")
	if err := os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(filepath.Join(runtimeDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = database.Send(context.Background(), "ops", "relative-cli", "relative backup fixture"); err != nil {
		t.Fatal(err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	chdirForTest(t, root)
	for _, destination := range []string{"relative-dir", "bak"} {
		if err = runBackup("", []string{"--runtime", runtimeDir, destination}); err != nil {
			t.Fatalf("relative CLI backup %s: %v", destination, err)
		}
	}
	restored := filepath.Join(root, "restored")
	if err = runRestore("", []string{"--runtime", restored, filepath.Join(root, "bak")}); err != nil {
		t.Fatalf("relative CLI backup is not restorable: %v", err)
	}
	info, err := store.Inspect(context.Background(), filepath.Join(restored, "state.sqlite"))
	if err != nil || !info.Exists || info.UserVersion != store.SchemaVersion || info.SpaceCount != 1 {
		t.Fatalf("relative CLI restore invalid: %+v %v", info, err)
	}
}

func TestApprovedDoctorJSONExportStdoutIsSingleJSONDocument(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "state")
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := exectest.WriteFile(filepath.Join(bin, "launchctl"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	export := filepath.Join(root, "doctor-export.json")
	stdout, stderr, err := captureCLIOutput(t, func() error {
		return runDoctor(base, []string{"--json", "--export", export})
	})
	if err != nil {
		t.Fatal(err)
	}
	var report map[string]any
	decoder := json.NewDecoder(strings.NewReader(stdout))
	if err = decoder.Decode(&report); err != nil {
		t.Fatalf("doctor --json stdout does not start with a valid JSON document: %v\n%s", err, stdout)
	}
	var trailing any
	if err = decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		t.Fatalf("doctor --json stdout has trailing non-whitespace output after the JSON document: %v\n%s", err, stdout)
	}
	if report["schema"] != "sum-doctor-v1" {
		t.Fatalf("doctor JSON schema: %+v", report)
	}
	if strings.Contains(stdout, "diagnostic export written") {
		t.Fatalf("doctor export acknowledgement polluted stdout: %q", stdout)
	}
	if !strings.Contains(stderr, "diagnostic export written: "+export) {
		t.Fatalf("doctor export acknowledgement missing from stderr: %q", stderr)
	}
}

func TestApprovedDoctorOutputNeverDisclosesExportPathOrCommandStderr(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state-token=CANARY123")
	if err := os.MkdirAll(filepath.Join(stateDir, "sum", "runtime"), 0700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s\\n' 'UNLABELED-STDERR-SECRET-999' >&2\nexit 2\n"
	if err := exectest.WriteFile(filepath.Join(bin, "remainder"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("SUM_STATE_DIR", stateDir)
	t.Setenv("HC_SOCKET", "")
	t.Setenv("EDITOR", "")
	export := filepath.Join(stateDir, "report")
	stdout, stderr, err := captureCLIOutput(t, func() error {
		return runDoctor("", []string{"--json", "--export", export})
	})
	if err != nil {
		t.Fatal(err)
	}
	exported, err := os.ReadFile(export)
	if err != nil {
		t.Fatal(err)
	}
	combined := stdout + stderr + string(exported)
	for _, canary := range []string{"CANARY123", "UNLABELED-STDERR-SECRET-999"} {
		if strings.Contains(combined, canary) {
			t.Fatalf("doctor output leaked canary %q:\nstdout:\n%s\nstderr:\n%s\nexport:\n%s", canary, stdout, stderr, exported)
		}
	}
	var report map[string]any
	if err = json.Unmarshal([]byte(stdout), &report); err != nil || report["schema"] != "sum-doctor-v1" {
		t.Fatalf("doctor stdout is not the expected JSON report: %v\n%s", err, stdout)
	}
	if !strings.Contains(stderr, "diagnostic export written: ") || !strings.Contains(stderr, "token=[redacted]") {
		t.Fatalf("doctor export acknowledgement missing or not redacted: %q", stderr)
	}
}

func TestApprovedDoctorExportErrorRedactsSensitivePath(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state-token=CANARY123")
	protected := filepath.Join(stateDir, "protected")
	if err := os.MkdirAll(filepath.Join(stateDir, "sum", "runtime"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(protected, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(protected, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(protected, 0700); err != nil {
			t.Errorf("restore protected fixture permissions: %v", err)
		}
	})
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("SUM_STATE_DIR", stateDir)
	t.Setenv("HC_SOCKET", "")
	t.Setenv("EDITOR", "")
	export := filepath.Join(protected, "report")
	_, _, err := captureCLIOutput(t, func() error {
		return runDoctor("", []string{"--json", "--export", export})
	})
	if err == nil {
		t.Fatal("doctor export unexpectedly succeeded in an unwritable directory")
	}
	if strings.Contains(err.Error(), "CANARY123") {
		t.Fatalf("doctor export error leaked sensitive path: %v", err)
	}
	if !strings.Contains(err.Error(), "token=[redacted]") {
		t.Fatalf("doctor export error was not redacted: %v", err)
	}
}

func TestApprovedBackupRestoreJSONOutputRedactsSensitivePaths(t *testing.T) {
	root := t.TempDir()
	runtimeDir := filepath.Join(root, "state-token=secret-canary-123", "runtime")
	if err := os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(filepath.Join(runtimeDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	backupDir := filepath.Join(root, "backup-token=secret-canary-123")
	stdout, _, err := captureCLIOutput(t, func() error {
		return runBackup("", []string{"--runtime", runtimeDir, "--json", backupDir})
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout, "secret-canary-123") || !strings.Contains(stdout, "[redacted]") {
		t.Fatalf("backup JSON leaked or failed to redact a sensitive path:\n%s", stdout)
	}
	var backupReport map[string]any
	if err = json.Unmarshal([]byte(stdout), &backupReport); err != nil {
		t.Fatalf("backup JSON invalid: %v", err)
	}
	target := filepath.Join(root, "restored-token=secret-canary-123")
	stdout, _, err = captureCLIOutput(t, func() error {
		return runRestore("", []string{"--runtime", target, "--json", backupDir})
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout, "secret-canary-123") || !strings.Contains(stdout, "[redacted]") {
		t.Fatalf("restore JSON leaked or failed to redact a sensitive path:\n%s", stdout)
	}
	var restoreReport map[string]any
	if err = json.Unmarshal([]byte(stdout), &restoreReport); err != nil {
		t.Fatalf("restore JSON invalid: %v", err)
	}
}

func TestApprovedDarwinHostStatusNeverPrintsMisleadingEnabledFalse(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("darwin launchd status regression")
	}
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("SUM_SERVICE_LABEL", "org.sum.test-status-output")
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nif [ \"$1\" = print ]; then printf 'state = running\\n\\tpid = 441\\n'; exit 0; fi\nexit 1\n"
	if err := exectest.WriteFile(filepath.Join(bin, "launchctl"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	stdout, _, err := captureCLIOutput(t, printSupervisorStatus)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout, "enabled=false") || !strings.Contains(stdout, "enabled="+service.EnabledStateNotApplicable) {
		t.Fatalf("darwin host status enablement output is misleading: %q", stdout)
	}
}
