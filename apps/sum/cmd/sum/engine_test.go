package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestApprovedEngineProfileRequiresPrivateOwnedFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := privateDirectory(dir); err != nil {
		t.Fatal(err)
	}
	auth := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(auth, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privateFile(auth); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(auth, 0644); err != nil {
		t.Fatal(err)
	}
	if err := privateFile(auth); err == nil {
		t.Fatal("public credential file accepted")
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := privateDirectory(dir); err == nil {
		t.Fatal("public profile directory accepted")
	}
}

func TestApprovedEngineModelNameStaysAName(t *testing.T) {
	if !validModel("gpt-6.1-terra") {
		t.Fatal("catalog model rejected")
	}
	for _, name := range []string{"", "../model", "model/name", "model\nother"} {
		if validModel(name) {
			t.Fatalf("unsafe model name accepted: %q", name)
		}
	}
}

func writeExecutionProfile(t *testing.T, body string) string {
	t.Helper()
	profile := t.TempDir()
	if err := os.Chmod(profile, 0700); err != nil {
		t.Fatal(err)
	}
	if body != "" {
		if err := os.WriteFile(filepath.Join(profile, "execution.json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return profile
}

const validExecutionJSON = `{"provider":"openai-codex","account":"opaque:test-account","model":"gpt-6.1-terra","route":"included-allowance","template":"gpt-6-1-terra-worker","credential_sha256":"49941ee8b4d51dea1852da3d0dd96e932b123b555c89162927761b9516c875c1"}`

func TestExecutionIdentityStrictLoading(t *testing.T) {
	valid, err := engineExecutionIdentity(writeExecutionProfile(t, validExecutionJSON))
	if err != nil {
		t.Fatalf("valid execution identity refused: %v", err)
	}
	if valid.Provider != "openai-codex" || valid.Account != "opaque:test-account" || valid.Model != "gpt-6.1-terra" || valid.Route != "included-allowance" || valid.Template != "gpt-6-1-terra-worker" || valid.CredentialSHA256 != "49941ee8b4d51dea1852da3d0dd96e932b123b555c89162927761b9516c875c1" {
		t.Fatalf("valid execution identity misread: %+v", valid)
	}
	absent, err := engineExecutionIdentity(writeExecutionProfile(t, ""))
	if err != nil || absent != (engineExecutionConfig{}) {
		t.Fatalf("absent execution identity must stay unconfigured: %+v %v", absent, err)
	}
	for name, mutate := range map[string]func(string) string{
		"unknown field": func(v string) string { return v[:len(v)-1] + `,"injected":true}` },
		"omitted provider": func(v string) string {
			return `{"account":"opaque:test-account","model":"gpt-6.1-terra","route":"included-allowance","template":"gpt-6-1-terra-worker","credential_sha256":"49941ee8b4d51dea1852da3d0dd96e932b123b555c89162927761b9516c875c1"}`
		},
		"omitted model": func(v string) string {
			return `{"provider":"openai-codex","account":"opaque:test-account","route":"included-allowance","template":"gpt-6-1-terra-worker","credential_sha256":"49941ee8b4d51dea1852da3d0dd96e932b123b555c89162927761b9516c875c1"}`
		},
		"omitted digest": func(v string) string {
			return `{"provider":"openai-codex","account":"opaque:test-account","model":"gpt-6.1-terra","route":"included-allowance","template":"gpt-6-1-terra-worker"}`
		},
		"uppercase digest": func(v string) string {
			return `{"provider":"openai-codex","account":"opaque:test-account","model":"gpt-6.1-terra","route":"included-allowance","template":"gpt-6-1-terra-worker","credential_sha256":"49941EE8B4D51DEA1852DA3D0DD96E932B123B555C89162927761B9516C875C1"}`
		},
		"short digest": func(v string) string {
			return `{"provider":"openai-codex","account":"opaque:test-account","model":"gpt-6.1-terra","route":"included-allowance","template":"gpt-6-1-terra-worker","credential_sha256":"49941ee8"}`
		},
		"foreign provider": func(v string) string {
			return `{"provider":"anthropic","account":"opaque:test-account","model":"gpt-6.1-terra","route":"included-allowance","template":"gpt-6-1-terra-worker","credential_sha256":"49941ee8b4d51dea1852da3d0dd96e932b123b555c89162927761b9516c875c1"}`
		},
		"malformed":    func(v string) string { return `{` },
		"empty object": func(v string) string { return `{}` },
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := engineExecutionIdentity(writeExecutionProfile(t, mutate(validExecutionJSON))); err == nil {
				t.Fatalf("%s execution identity was accepted", name)
			}
		})
	}
}

func TestExecutionIdentityOversizedInputIsRejectedBeforeAllocation(t *testing.T) {
	// A 4097+ byte file must be refused from a bounded descriptor read. The
	// padding is a trailing JSON whitespace tail after a valid document, so the
	// size check — not the parser — is what rejects it.
	padding := make([]byte, 4097)
	for index := range padding {
		padding[index] = ' '
	}
	oversized := validExecutionJSON + string(padding)
	if len(oversized) <= 4096 {
		t.Fatal("test input is not oversized")
	}
	if _, err := engineExecutionIdentity(writeExecutionProfile(t, oversized)); err == nil {
		t.Fatal("oversized execution identity was accepted")
	}
}

func TestExecutionIdentityRejectsSecretShapedAccounts(t *testing.T) {
	for _, account := range []string{
		"sk-proj-abc123",
		"sk-ant-abc123",
		"ghp_abcdefghijklmnop",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk",
		"account with spaces",
		"account\twith\ttabs",
		"account\nwith\nnewlines",
		"",
	} {
		if validExecutionAccount(account) {
			t.Fatalf("secret-shaped or malformed account accepted: %q", account)
		}
	}
	for _, account := range []string{"opaque:test-account", "user@example.com", "acct-alpha", "redacted:rotated:evidence"} {
		if !validExecutionAccount(account) {
			t.Fatalf("valid non-secret account evidence refused: %q", account)
		}
	}
	for _, account := range []string{"sk-live-test", "ghp_token", "a.b.c"} {
		body := `{"provider":"openai-codex","account":"` + account + `","model":"gpt-6.1-terra","route":"included-allowance","template":"gpt-6-1-terra-worker","credential_sha256":"49941ee8b4d51dea1852da3d0dd96e932b123b555c89162927761b9516c875c1"}`
		if _, err := engineExecutionIdentity(writeExecutionProfile(t, body)); err == nil {
			t.Fatalf("secret-shaped account %q was accepted in execution identity", account)
		}
	}
}

func TestExecutionIdentitySymlinkAndGroupReadableAreRefused(t *testing.T) {
	profile := writeExecutionProfile(t, validExecutionJSON)
	path := filepath.Join(profile, "execution.json")
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := engineExecutionIdentity(profile); err == nil {
		t.Fatal("group-readable execution identity was accepted")
	}
	linked := writeExecutionProfile(t, "")
	target := filepath.Join(t.TempDir(), "execution-target.json")
	if err := os.WriteFile(target, []byte(validExecutionJSON), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(linked, "execution.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := engineExecutionIdentity(linked); err == nil {
		t.Fatal("symlinked execution identity was accepted")
	}
}

type engineAuthLockLine struct {
	text string
	err  error
}

type engineAuthLockProcess struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	lines    chan engineAuthLockLine
	done     chan error
	stderr   *bytes.Buffer
	finished atomic.Bool
	waitMu   sync.Once
	waiter   error
}

func startEngineAuthLockProcess(t *testing.T, binary, profile string) *engineAuthLockProcess {
	t.Helper()
	cmd := exec.Command(binary, "engine", "auth-lock", "--profile", profile)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	process := &engineAuthLockProcess{
		cmd:    cmd,
		stdin:  stdin,
		lines:  make(chan engineAuthLockLine, 1),
		done:   make(chan error, 1),
		stderr: stderr,
	}
	go func() {
		line, readErr := bufio.NewReader(stdout).ReadString('\n')
		process.lines <- engineAuthLockLine{text: line, err: readErr}
	}()
	go func() {
		err := cmd.Wait()
		process.finished.Store(true)
		process.done <- err
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		deadline := time.Now().Add(100 * time.Millisecond)
		for !process.finished.Load() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if !process.finished.Load() {
			_ = cmd.Process.Kill()
		}
		waited := make(chan error, 1)
		go func() {
			waited <- process.wait()
		}()
		select {
		case <-waited:
		case <-time.After(2 * time.Second):
			t.Errorf("engine auth-lock process did not exit during cleanup")
		}
	})
	return process
}

func checkEngineAuthLockLine(line engineAuthLockLine) error {
	if line.err != nil {
		return line.err
	}
	if line.text != "LOCKED\n" {
		return fmt.Errorf("unexpected lock helper output %q", line.text)
	}
	return nil
}

func (p *engineAuthLockProcess) waitLocked(timeout time.Duration) error {
	select {
	case line := <-p.lines:
		return checkEngineAuthLockLine(line)
	case <-time.After(timeout):
		return fmt.Errorf("timed out waiting for LOCKED")
	}
}

func (p *engineAuthLockProcess) wait() error {
	p.waitMu.Do(func() {
		p.waiter = <-p.done
	})
	return p.waiter
}

func (p *engineAuthLockProcess) release() {
	_ = p.stdin.Close()
}

func requireNoEngineAuthLock(t *testing.T, process *engineAuthLockProcess, duration time.Duration) {
	t.Helper()
	select {
	case line := <-process.lines:
		t.Fatalf("contender unexpectedly produced a lock result while another holder was live: %+v", line)
	case <-time.After(duration):
	}
}

func TestEngineAuthLockKernelExclusionAndSIGKILLRecovery(t *testing.T) {
	binary := buildCLIForHelpTest(t)
	profile := t.TempDir()
	if err := os.Chmod(profile, 0700); err != nil {
		t.Fatal(err)
	}

	first := startEngineAuthLockProcess(t, binary, profile)
	if err := first.waitLocked(3 * time.Second); err != nil {
		t.Fatalf("first holder did not lock: %v stderr=%s", err, first.stderr)
	}
	lockPath := filepath.Join(profile, ".auth.json.lock")
	before, err := os.Stat(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if !before.Mode().IsRegular() || before.Mode().Perm()&0077 != 0 {
		t.Fatalf("kernel lock file is not a private regular file: %v", before.Mode())
	}

	second := startEngineAuthLockProcess(t, binary, profile)
	third := startEngineAuthLockProcess(t, binary, profile)
	requireNoEngineAuthLock(t, second, 100*time.Millisecond)
	requireNoEngineAuthLock(t, third, 100*time.Millisecond)

	if err = first.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err = first.wait(); err == nil {
		t.Fatal("SIGKILLed lock holder exited successfully")
	}

	var winner, loser *engineAuthLockProcess
	select {
	case line := <-second.lines:
		if err = checkEngineAuthLockLine(line); err != nil {
			t.Fatalf("second contender failed instead of locking after SIGKILL: %v stderr=%s", err, second.stderr)
		}
		winner = second
		loser = third
	case line := <-third.lines:
		if err = checkEngineAuthLockLine(line); err != nil {
			t.Fatalf("third contender failed instead of locking after SIGKILL: %v stderr=%s", err, third.stderr)
		}
		winner = third
		loser = second
	case <-time.After(3 * time.Second):
		t.Fatal("no contender acquired the kernel lock after the holder was SIGKILLed")
	}
	requireNoEngineAuthLock(t, loser, 100*time.Millisecond)
	middle, err := os.Stat(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, middle) {
		t.Fatal("kernel lock file inode was replaced while contenders were racing")
	}

	winner.release()
	if err = winner.wait(); err != nil {
		t.Fatalf("winner did not exit cleanly after stdin close: %v stderr=%s", err, winner.stderr)
	}
	if err = loser.waitLocked(3 * time.Second); err != nil {
		t.Fatalf("loser did not lock after winner released: %v stderr=%s", err, loser.stderr)
	}
	loser.release()
	if err = loser.wait(); err != nil {
		t.Fatalf("loser did not exit cleanly after stdin close: %v stderr=%s", err, loser.stderr)
	}
	after, err := os.Stat(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("kernel lock file inode was replaced by lock release")
	}
}

func TestEngineAuthLockRefusesSymlinkedLockFile(t *testing.T) {
	binary := buildCLIForHelpTest(t)
	profile := t.TempDir()
	if err := os.Chmod(profile, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "lock-target")
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(profile, ".auth.json.lock")); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "engine", "auth-lock", "--profile", profile)
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("symlinked kernel lock file was accepted: %s", output)
	}
}
