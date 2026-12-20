package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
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

func TestEngineAuthLockRejectsExecutableLockFileWithoutReplacingIt(t *testing.T) {
	binary := buildCLIForHelpTest(t)
	for _, mode := range []uint32{0700, 04600} {
		t.Run(fmt.Sprintf("mode_%04o", mode), func(t *testing.T) {
			profile := t.TempDir()
			if err := os.Chmod(profile, 0700); err != nil {
				t.Fatal(err)
			}
			lockPath := filepath.Join(profile, ".auth.json.lock")
			if err := os.WriteFile(lockPath, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Chmod(lockPath, mode); err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(lockPath)
			if err != nil {
				t.Fatal(err)
			}
			beforeStat, ok := before.Sys().(*syscall.Stat_t)
			if !ok {
				t.Fatal("kernel lock file stat is not a syscall stat")
			}
			cmd := exec.Command(binary, "engine", "auth-lock", "--profile", profile)
			output, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("kernel lock file with mode %04o was accepted: %s", mode, output)
			}
			after, statErr := os.Lstat(lockPath)
			if statErr != nil {
				t.Fatalf("rejected kernel lock file was removed: %v", statErr)
			}
			afterStat, ok := after.Sys().(*syscall.Stat_t)
			if !ok {
				t.Fatal("kernel lock file stat is not a syscall stat")
			}
			if beforeStat.Dev != afterStat.Dev || beforeStat.Ino != afterStat.Ino {
				t.Fatal("rejected kernel lock file device or inode was replaced")
			}
			if got := uint32(afterStat.Mode & 07777); got != mode {
				t.Fatalf("rejected kernel lock file mode changed to %04o", got)
			}
		})
	}
}

type lockedTestBuffer struct {
	mu   sync.Mutex
	body bytes.Buffer
}

func (b *lockedTestBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.body.Write(p)
}

func (b *lockedTestBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.body.String()
}

func writeEngineLogoutTestCredential(t *testing.T, profile, account string) {
	t.Helper()
	encode := func(value any) string {
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(body)
	}
	access := encode(map[string]any{"alg": "none", "typ": "JWT"}) + "." + encode(map[string]any{
		"https://api.openai.com/auth": map[string]any{"chatgpt_account_id": account},
	}) + ".signature"
	document, err := json.Marshal(map[string]any{
		"openai-codex": map[string]any{
			"type":      "oauth",
			"access":    access,
			"refresh":   "initial-refresh",
			"expires":   time.Now().Add(time.Hour).UnixMilli(),
			"accountId": account,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(profile, "auth.json"), document, 0600); err != nil {
		t.Fatal(err)
	}
}

const credentialRefreshHarnessSource = `import { createInterface } from 'node:readline';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';

const profile = process.env.SUM_TEST_PROFILE;
const policyPath = process.env.SUM_TEST_POLICY_PATH;
if (!profile || !policyPath) throw new Error('missing credential refresh harness environment');
const { BoundOAuthCredentialStore, credentialBindingSHA256 } = await import(pathToFileURL(policyPath).href);
const encode = (value) => Buffer.from(JSON.stringify(value)).toString('base64url');
const rotatedAccess = encode({ alg: 'none', typ: 'JWT' }) + '.' + encode({ 'https://api.openai.com/auth': { chatgpt_account_id: 'acct-alpha' }, nonce: 'rotated' }) + '.signature';
const initial = JSON.parse(readFileSync(join(profile, 'auth.json'), 'utf8'))['openai-codex'];
const store = new BoundOAuthCredentialStore('openai-codex', initial, credentialBindingSHA256(initial.accountId), profile);
let resumePause = null;
let refreshActive = false;
async function refresh() {
  if (refreshActive) return;
  refreshActive = true;
  try {
    await store.modify('openai-codex', async (current) => {
      if (!current || current.type !== 'oauth') throw new Error('missing bound OAuth snapshot');
      const resumed = new Promise((resolve) => { resumePause = resolve; });
      console.log('PAUSED');
      await resumed;
      return { ...current, access: rotatedAccess, refresh: 'rotated-refresh', expires: Date.now() + 60 * 60 * 1000 };
    });
    console.log('REFRESH_DONE');
  } catch (error) {
    console.log('REFRESH_FAILED');
    console.error(error instanceof Error ? error.message : String(error));
  } finally {
    refreshActive = false;
  }
}
createInterface({ input: process.stdin }).on('line', (line) => {
  if (line === 'refresh') {
    void refresh();
    return;
  }
  if (line === 'release' && resumePause !== null) {
    const resume = resumePause;
    resumePause = null;
    resume();
  }
});
process.stdin.on('end', () => {
  if (resumePause !== null) {
    const resume = resumePause;
    resumePause = null;
    resume();
  }
});
console.log('READY');
`

type credentialRefreshHarness struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	lines    chan string
	done     chan error
	stderr   *lockedTestBuffer
	finished atomic.Bool
	waitMu   sync.Once
	waiter   error
}

func startCredentialRefreshHarness(t *testing.T, node, policyPath, profile, lockBinary, state string) *credentialRefreshHarness {
	t.Helper()
	cmd := exec.Command(node, "--input-type=module", "-e", credentialRefreshHarnessSource)
	cmd.Env = []string{
		"HOME=" + os.Getenv("HOME"),
		"PATH=" + os.Getenv("PATH"),
		"SUM_STATE_DIR=" + state,
		"SUM_TEST_PROFILE=" + profile,
		"SUM_TEST_POLICY_PATH=" + policyPath,
		"SUM_AUTH_LOCK_BIN=" + lockBinary,
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := &lockedTestBuffer{}
	cmd.Stderr = stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	harness := &credentialRefreshHarness{
		cmd:    cmd,
		stdin:  stdin,
		lines:  make(chan string, 16),
		done:   make(chan error, 1),
		stderr: stderr,
	}
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			harness.lines <- scanner.Text()
		}
		close(harness.lines)
	}()
	go func() {
		err := cmd.Wait()
		harness.finished.Store(true)
		harness.done <- err
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		deadline := time.Now().Add(250 * time.Millisecond)
		for !harness.finished.Load() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if !harness.finished.Load() {
			_ = cmd.Process.Kill()
		}
		waited := make(chan error, 1)
		go func() {
			waited <- harness.wait()
		}()
		select {
		case <-waited:
		case <-time.After(2 * time.Second):
			t.Errorf("credential refresh harness did not exit during cleanup")
		}
	})
	return harness
}

func (h *credentialRefreshHarness) wait() error {
	h.waitMu.Do(func() {
		h.waiter = <-h.done
	})
	return h.waiter
}

func (h *credentialRefreshHarness) send(command string) error {
	_, err := io.WriteString(h.stdin, command+"\n")
	return err
}

func (h *credentialRefreshHarness) waitEvent(want string, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		select {
		case line, ok := <-h.lines:
			if !ok {
				return fmt.Errorf("credential refresh harness exited while waiting for %s: stderr=%s", want, h.stderr.String())
			}
			if line == want {
				return nil
			}
			return fmt.Errorf("credential refresh harness wrote %q while waiting for %s: stderr=%s", line, want, h.stderr.String())
		case <-deadline.C:
			return fmt.Errorf("timed out waiting for credential refresh harness event %s: stderr=%s", want, h.stderr.String())
		}
	}
}

func TestEngineLogoutSerializesWithPausedCredentialRefresh(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not available")
	}
	node, err = filepath.Abs(node)
	if err != nil {
		t.Fatal(err)
	}
	policyPath, err := filepath.Abs(filepath.Join("..", "..", "sidecar", "policy.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(filepath.Dir(policyPath), "node_modules")); err != nil {
		t.Skip("sidecar dependencies are not installed")
	}
	binary := buildCLIForHelpTest(t)
	state := t.TempDir()
	profile := filepath.Join(state, "sum", "engine")
	if err = os.MkdirAll(profile, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(profile, 0700); err != nil {
		t.Fatal(err)
	}
	writeEngineLogoutTestCredential(t, profile, "acct-alpha")
	authPath := filepath.Join(profile, "auth.json")
	harness := startCredentialRefreshHarness(t, node, policyPath, profile, binary, state)
	if err = harness.waitEvent("READY", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if err = harness.send("refresh"); err != nil {
		t.Fatal(err)
	}
	if err = harness.waitEvent("PAUSED", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(profile, ".auth.json.lock")
	lockBefore, err := os.Stat(lockPath)
	if err != nil {
		t.Fatal(err)
	}

	logout := exec.Command(binary, "engine", "logout")
	logout.Env = []string{
		"HOME=" + os.Getenv("HOME"),
		"PATH=" + os.Getenv("PATH"),
		"SUM_STATE_DIR=" + state,
	}
	logoutStdout := &lockedTestBuffer{}
	logoutStderr := &lockedTestBuffer{}
	logout.Stdout = logoutStdout
	logout.Stderr = logoutStderr
	if err = logout.Start(); err != nil {
		t.Fatal(err)
	}
	logoutFinished := make(chan struct{})
	logoutDone := make(chan error, 1)
	go func() {
		logoutDone <- logout.Wait()
		close(logoutFinished)
	}()
	defer func() {
		_ = harness.send("release")
		select {
		case <-logoutFinished:
		case <-time.After(2 * time.Second):
			_ = logout.Process.Kill()
			select {
			case <-logoutFinished:
			case <-time.After(2 * time.Second):
				t.Errorf("logout process did not exit during cleanup")
			}
		}
	}()

	select {
	case <-logoutFinished:
		err = <-logoutDone
		t.Fatalf("logout completed while the paused refresh held the shared lock: err=%v stdout=%q stderr=%q", err, logoutStdout.String(), logoutStderr.String())
	case <-time.After(200 * time.Millisecond):
	}
	if _, err = os.Lstat(authPath); err != nil {
		t.Fatalf("logout removed auth.json while the paused refresh held the shared lock: %v", err)
	}

	if err = harness.send("release"); err != nil {
		t.Fatal(err)
	}
	if err = harness.waitEvent("REFRESH_DONE", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	select {
	case <-logoutFinished:
	case <-time.After(3 * time.Second):
		t.Fatal("logout did not finish after the paused refresh released the shared lock")
	}
	if err = <-logoutDone; err != nil {
		t.Fatalf("logout failed after the refresh released the shared lock: %v stderr=%q", err, logoutStderr.String())
	}
	if logoutStdout.String() != "isolated local credential removed\n" {
		t.Fatalf("unexpected logout output %q", logoutStdout.String())
	}
	if _, err = os.Lstat(authPath); !os.IsNotExist(err) {
		t.Fatalf("auth.json exists after logout completed: %v", err)
	}
	lockAfterLogout, err := os.Stat(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(lockBefore, lockAfterLogout) {
		t.Fatal("logout replaced or removed the shared lock inode")
	}
	if lockAfterLogout.Mode().Perm() != 0600 {
		t.Fatalf("shared lock mode after logout is %o, want 0600", lockAfterLogout.Mode().Perm())
	}

	if err = harness.send("refresh"); err != nil {
		t.Fatal(err)
	}
	if err = harness.waitEvent("REFRESH_FAILED", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for !strings.Contains(harness.stderr.String(), "engine credential file is not resolvable") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(harness.stderr.String(), "engine credential file is not resolvable") {
		t.Fatalf("post-logout refresh did not fail closed on the missing credential: stderr=%q", harness.stderr.String())
	}
	if _, err = os.Lstat(authPath); !os.IsNotExist(err) {
		t.Fatalf("post-logout refresh recreated auth.json: %v", err)
	}
	lockAfterFailure, err := os.Stat(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(lockBefore, lockAfterFailure) {
		t.Fatal("post-logout refresh replaced or removed the shared lock inode")
	}
}

func TestEngineLogoutMissingProfileSucceedsWithoutCreatingState(t *testing.T) {
	binary := buildCLIForHelpTest(t)
	state := t.TempDir()
	cmd := exec.Command(binary, "engine", "logout")
	cmd.Env = []string{
		"HOME=" + os.Getenv("HOME"),
		"PATH=" + os.Getenv("PATH"),
		"SUM_STATE_DIR=" + state,
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("logout with a missing profile failed: %v\n%s", err, output)
	}
	if string(output) != "isolated local credential removed\n" {
		t.Fatalf("unexpected logout output %q", output)
	}
	if _, err = os.Lstat(filepath.Join(state, "sum", "engine")); !os.IsNotExist(err) {
		t.Fatalf("missing-profile logout created the engine profile: %v", err)
	}
}
