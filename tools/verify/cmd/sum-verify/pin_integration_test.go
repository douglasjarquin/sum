//go:build darwin || linux

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

var builtSumVerify string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "sum-verify-test-bin-")
	if err != nil {
		panic(err)
	}
	builtSumVerify = filepath.Join(dir, "sum-verify")
	build := exec.Command("go", "build", "-o", builtSumVerify, ".")
	if out, err := build.CombinedOutput(); err != nil {
		panic("build sum-verify: " + err.Error() + "\n" + string(out))
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func TestPinWithExistingChecksExitsZero(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the pin wrapper is a Bash script")
	}
	asset, err := os.ReadFile(builtSumVerify)
	if err != nil {
		t.Fatal(err)
	}
	repo, env := pinLab(t, true, asset, "", false)
	beforeProvenance := makeProvenanceStale(t, repo)
	code, stdout, stderr := runPin(t, env, repo, "9.9.9")
	if code != 0 {
		t.Fatalf("pin exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	assertPinnedProject(t, repo, "9.9.9", beforeProvenance)
	if !strings.Contains(stdout, "sum-verify: pinned 9.9.9") || !strings.Contains(stdout, "scaffold: update at ") {
		t.Fatalf("pin output missing the pin or update report:\n%s", stdout)
	}
	if strings.Contains(stdout, "problem: no existing check was found") {
		t.Fatalf("a project with a check reported the no-check problem:\n%s", stdout)
	}
	if stderr != "" {
		t.Fatalf("unexpected stderr:\n%s", stderr)
	}
}

func TestPinWithoutChecksExitsZeroAndDirectUpdateKeepsExitOne(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the pin wrapper is a Bash script")
	}
	asset, err := os.ReadFile(builtSumVerify)
	if err != nil {
		t.Fatal(err)
	}
	repo, env := pinLab(t, false, asset, "", false)
	beforeProvenance := makeProvenanceStale(t, repo)
	code, stdout, stderr := runPin(t, env, repo, "9.9.9")
	if code != 0 {
		t.Fatalf("pin exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	assertPinnedProject(t, repo, "9.9.9", beforeProvenance)
	if !strings.Contains(stdout, "sum-verify: pinned 9.9.9") || !strings.Contains(stdout, "problem: no existing check was found") {
		t.Fatalf("pin output did not preserve the new-adopter guidance:\n%s", stdout)
	}
	if stderr != "" {
		t.Fatalf("unexpected stderr:\n%s", stderr)
	}

	code, stdout, stderr = runCommand(t, env, repo, builtSumVerify, "scaffold", "--root", repo, "--update")
	if code != 1 || !strings.Contains(stdout, "problem: no existing check was found") {
		t.Fatalf("direct scaffold --update exit = %d, want 1 with the no-check problem\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
}

func TestPinFailuresExitOne(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the pin wrapper is a Bash script")
	}
	asset, err := os.ReadFile(builtSumVerify)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name             string
		version          string
		checksumOverride string
		omitAsset        bool
		wantStderr       string
		wantNoLock       bool
	}{
		{name: "invalid version", version: "not-a-version", wantStderr: "pin needs a released version", wantNoLock: true},
		{name: "checksum mismatch", version: "9.9.9", checksumOverride: strings.Repeat("0", 64), wantStderr: "has SHA-256"},
		{name: "missing artifact", version: "9.9.9", omitAsset: true, wantStderr: "could not download"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, env := pinLab(t, true, asset, tc.checksumOverride, tc.omitAsset)
			code, _, stderr := runPin(t, env, repo, tc.version)
			if code != 1 {
				t.Fatalf("pin exit = %d, want 1; stderr:\n%s", code, stderr)
			}
			if !strings.Contains(stderr, tc.wantStderr) {
				t.Fatalf("stderr = %q, want it to contain %q", stderr, tc.wantStderr)
			}
			if tc.wantNoLock {
				_, err := os.Stat(filepath.Join(repo, ".agents/skills/verify/sum-verify.lock"))
				if !os.IsNotExist(err) {
					t.Fatalf("invalid pin wrote a lock; stat error = %v", err)
				}
			}
		})
	}
}

func TestNonPinFailureExitsTwoWhilePinFailureExitsOne(t *testing.T) {
	asset, err := os.ReadFile(builtSumVerify)
	if err != nil {
		t.Fatal(err)
	}
	repo, env := pinLab(t, true, asset, "", false)
	wrapper := filepath.Join(repo, ".agents/skills/verify/scripts/sum-verify")

	code, stdout, stderr := runCommand(t, env, repo, wrapper, "run", "--check")
	if code != 2 {
		t.Fatalf("unpinned run --check exit = %d, want the blocked-run status 2\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if stdout != "" {
		t.Fatalf("unpinned run --check wrote stdout:\n%s", stdout)
	}
	if !strings.Contains(stderr, "no pinned version") {
		t.Fatalf("unpinned run --check stderr = %q, want the missing-pin diagnostic", stderr)
	}

	code, _, stderr = runPin(t, env, repo, "not-a-version")
	if code != 1 {
		t.Fatalf("invalid pin exit = %d, want 1\nstderr:\n%s", code, stderr)
	}
}

func TestPinUnwritableLockExitsOne(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the pin wrapper is a Bash script")
	}
	asset, err := os.ReadFile(builtSumVerify)
	if err != nil {
		t.Fatal(err)
	}
	repo, env := pinLab(t, true, asset, "", false)
	lock := filepath.Join(repo, ".agents/skills/verify/sum-verify.lock")
	if err := os.Mkdir(lock, 0o755); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runPin(t, env, repo, "9.9.9")
	if code != 1 {
		t.Fatalf("pin exit = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if strings.Contains(stdout, "sum-verify: pinned") {
		t.Fatalf("pin reported success after the lock write failed:\n%s", stdout)
	}
}

func TestPinOnlyToleratesTheSingleNoCheckScaffoldProblem(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the pin wrapper is a Bash script")
	}
	noCheck := "problem: no existing check was found (no test/lint/check task, package script, make target, or test directory); VERIFY.md names no runnable entrypoint until you declare one. A `verify` task that merely succeeds is refused.\n"
	for _, tc := range []struct {
		name       string
		stdout     string
		stderr     string
		status     int
		wantPin    int
		wantOutput string
	}{
		{name: "update succeeds", stdout: "scaffold: update at /tmp/project\n", status: 0, wantPin: 0},
		{name: "only no-check problem", stdout: noCheck, status: 1, wantPin: 0, wantOutput: noCheck},
		{name: "another problem", stdout: "problem: mise is not on PATH; task ownership could not be checked.\n", status: 1, wantPin: 1},
		{name: "no-check plus another problem", stdout: noCheck + "problem: mise is not on PATH; task ownership could not be checked.\n", status: 1, wantPin: 1},
		{name: "no-check plus conflict", stdout: noCheck + "conflict: .agents/skills/verify/SKILL.md differs from what would be generated; kept yours\n", status: 1, wantPin: 1},
		{name: "no-check plus bare problem", stdout: noCheck + "problem:\n", status: 1, wantPin: 1},
		{name: "no-check plus bare conflict", stdout: noCheck + "conflict:\n", status: 1, wantPin: 1},
		{name: "no-check plus stderr error", stdout: noCheck, stderr: "sum-verify scaffold: write failed\n", status: 1, wantPin: 1, wantOutput: noCheck},
		{name: "no-check plus stderr conflict", stdout: noCheck, stderr: "conflict: .agents/skills/verify/SKILL.md differs from what would be generated; kept yours\n", status: 1, wantPin: 1, wantOutput: noCheck},
		{name: "altered no-check prefix", stdout: "problem: no existing check was found because inspection failed\n", status: 1, wantPin: 1},
		{name: "scaffold io error", stderr: "sum-verify scaffold: write failed\n", status: 1, wantPin: 1},
		{name: "scaffold repository error", stderr: "not inside a Git work tree\n", status: 2, wantPin: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asset := fakeScaffoldBinary(tc.stdout, tc.stderr, tc.status)
			repo, env := pinLab(t, true, asset, "", false)
			code, stdout, stderr := runPin(t, env, repo, "9.9.9")
			if code != tc.wantPin {
				t.Fatalf("pin exit = %d, want %d\nstdout:\n%s\nstderr:\n%s", code, tc.wantPin, stdout, stderr)
			}
			if tc.wantOutput != "" && !strings.Contains(stdout, tc.wantOutput) {
				t.Fatalf("pin stdout did not preserve scaffold guidance:\n%s", stdout)
			}
			if tc.stderr != "" && !strings.Contains(stderr, tc.stderr) {
				t.Fatalf("pin stderr = %q, want it to contain %q", stderr, tc.stderr)
			}
		})
	}
}

func TestPinWithFailedMiseDiscoveryExitsOne(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the pin wrapper is a Bash script")
	}
	asset, err := os.ReadFile(builtSumVerify)
	if err != nil {
		t.Fatal(err)
	}
	repo, env := pinLab(t, true, asset, "", false)
	if err := os.WriteFile(filepath.Join(repo, "mise.toml"), []byte("[tasks\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := runCommand(t, env, repo, builtSumVerify, "scaffold", "--root", repo, "--update")
	if code != 1 || !strings.Contains(stdout, "problem: mise tasks ls --json failed:") {
		t.Fatalf("direct scaffold --update exit = %d, want 1 with a mise discovery problem\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if strings.Contains(stdout, "problem: no existing check was found") {
		t.Fatalf("failed mise discovery masqueraded as a clean no-check adopter:\n%s", stdout)
	}

	code, stdout, stderr = runPin(t, env, repo, "9.9.9")
	if code != 1 {
		t.Fatalf("pin exit = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "problem: mise tasks ls --json failed:") {
		t.Fatalf("pin stdout did not preserve the mise discovery problem:\n%s", stdout)
	}
	if strings.Contains(stdout, "problem: no existing check was found") {
		t.Fatalf("pin converted failed mise discovery into the no-check exception:\n%s", stdout)
	}
	if stderr != "" {
		t.Fatalf("unexpected stderr:\n%s", stderr)
	}
}

func TestPinWithInvalidMiseTaskJSONExitsOne(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the pin wrapper is a Bash script")
	}
	asset, err := os.ReadFile(builtSumVerify)
	if err != nil {
		t.Fatal(err)
	}
	repo, env := pinLab(t, true, asset, "", false)
	env = append(env, "FAKE_MISE_INVALID_JSON=1")

	code, stdout, stderr := runCommand(t, env, repo, builtSumVerify, "scaffold", "--root", repo, "--update")
	if code != 1 || !strings.Contains(stdout, "problem: mise tasks ls --json returned invalid JSON:") {
		t.Fatalf("direct scaffold --update exit = %d, want 1 with an invalid JSON problem\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}

	code, stdout, stderr = runPin(t, env, repo, "9.9.9")
	if code != 1 || !strings.Contains(stdout, "problem: mise tasks ls --json returned invalid JSON:") {
		t.Fatalf("pin exit = %d, want 1 with an invalid JSON problem\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if strings.Contains(stdout, "problem: no existing check was found") {
		t.Fatalf("pin converted invalid mise JSON into the no-check exception:\n%s", stdout)
	}
	if stderr != "" {
		t.Fatalf("unexpected stderr:\n%s", stderr)
	}
}

func TestPinWithInvalidMiseTaskListExitsOne(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the pin wrapper is a Bash script")
	}
	asset, err := os.ReadFile(builtSumVerify)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		payload string
	}{
		{name: "null", payload: "null"},
		{name: "object", payload: "{}"},
		{name: "string", payload: `"tasks"`},
		{name: "malformed entries", payload: "[null,1,{}]"},
		{name: "numeric name", payload: `[{"name":123}]`},
		{name: "empty name", payload: `[{"name":""}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, env := pinLab(t, true, asset, "", false)
			env = append(env, "FAKE_MISE_STDOUT="+tc.payload)

			code, stdout, stderr := runCommand(t, env, repo, builtSumVerify, "scaffold", "--root", repo, "--update")
			if code != 1 || !strings.Contains(stdout, "problem: mise tasks ls --json returned invalid task list:") {
				t.Fatalf("direct scaffold --update exit = %d, want 1 with an invalid task list problem\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
			}
			if strings.Contains(stdout, "problem: no existing check was found") {
				t.Fatalf("invalid mise task list masqueraded as a clean no-check adopter:\n%s", stdout)
			}

			code, stdout, stderr = runPin(t, env, repo, "9.9.9")
			if code != 1 || !strings.Contains(stdout, "problem: mise tasks ls --json returned invalid task list:") {
				t.Fatalf("pin exit = %d, want 1 with an invalid task list problem\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
			}
			if strings.Contains(stdout, "problem: no existing check was found") {
				t.Fatalf("pin converted an invalid mise task list into the no-check exception:\n%s", stdout)
			}
			if stderr != "" {
				t.Fatalf("unexpected stderr:\n%s", stderr)
			}
		})
	}
}

func TestPinSignalStopsScaffoldChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the pin wrapper is a Bash script")
	}
	asset, err := os.ReadFile(builtSumVerify)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		signal   syscall.Signal
		wantExit int
	}{
		{name: "sigterm", signal: syscall.SIGTERM, wantExit: 143},
		{name: "sigint", signal: syscall.SIGINT, wantExit: 130},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, env := pinLab(t, true, asset, "", false)
			beforeProvenance := makeProvenanceStale(t, repo)
			marker := filepath.Join(filepath.Dir(repo), "mise-started-"+tc.name)
			env = append(env, "FAKE_MISE_DELAY=1", "FAKE_MISE_MARKER="+marker)

			wrapper := filepath.Join(repo, ".agents/skills/verify/scripts/sum-verify")
			cmd := exec.Command(wrapper, "pin", "9.9.9")
			cmd.Dir = repo
			cmd.Env = env
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			waitResult := make(chan error, 1)
			go func() { waitResult <- cmd.Wait() }()

			deadline := time.Now().Add(3 * time.Second)
			for {
				if _, err := os.Stat(marker); err == nil {
					break
				}
				if time.Now().After(deadline) {
					_ = cmd.Process.Kill()
					select {
					case <-waitResult:
					case <-time.After(time.Second):
					}
					t.Fatalf("scaffold did not reach fake mise\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
				}
				time.Sleep(10 * time.Millisecond)
			}

			if err := cmd.Process.Signal(tc.signal); err != nil {
				t.Fatalf("send %s to pin: %v", tc.signal, err)
			}
			var waitErr error
			select {
			case waitErr = <-waitResult:
			case <-time.After(3 * time.Second):
				_ = cmd.Process.Kill()
				select {
				case <-waitResult:
				case <-time.After(time.Second):
				}
				t.Fatalf("pin did not exit promptly after %s\nstdout:\n%s\nstderr:\n%s", tc.signal, stdout.String(), stderr.String())
			}
			exit, ok := waitErr.(*exec.ExitError)
			if !ok {
				t.Fatalf("pin wait error = %v, want exit %d", waitErr, tc.wantExit)
			}
			if exit.ExitCode() != tc.wantExit {
				t.Fatalf("pin exit = %d, want %d\nstdout:\n%s\nstderr:\n%s", exit.ExitCode(), tc.wantExit, stdout.String(), stderr.String())
			}

			time.Sleep(1200 * time.Millisecond)
			if got := provenanceToolVersion(t, repo); got != beforeProvenance {
				t.Fatalf("provenance tool version changed to %q after pin exited; scaffold child survived %s", got, tc.signal)
			}
		})
	}
}

// Intent: cold-download pin cancellation stops the download process group promptly on signal
// without scanning the host process table on each poll (verify.pin-exit-status, issue #410).
func TestPinSignalStopsColdDownload(t *testing.T) {
	asset, err := os.ReadFile(builtSumVerify)
	if err != nil {
		t.Fatal(err)
	}
	realPS, err := exec.LookPath("ps")
	if err != nil {
		t.Fatalf("locate ps: %v", err)
	}
	for _, tc := range []struct {
		name         string
		signal       syscall.Signal
		wantExit     int
		processGroup bool
		ignoreTerm   bool
	}{
		{name: "sigterm", signal: syscall.SIGTERM, wantExit: 143},
		{name: "sigint", signal: syscall.SIGINT, wantExit: 130},
		{name: "sighup", signal: syscall.SIGHUP, wantExit: 129},
		{name: "pty-sigint", signal: syscall.SIGINT, wantExit: 130, processGroup: true},
		{name: "sigterm-ignoring-downloader", signal: syscall.SIGTERM, wantExit: 143, ignoreTerm: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, env := pinLab(t, true, asset, "", false)
			beforeProvenance := makeProvenanceStale(t, repo)
			base := filepath.Dir(repo)
			writeExecutable(t, filepath.Join(base, "bin", "ps"), fakePS)
			started := filepath.Join(base, "download-started-"+tc.name)
			completed := filepath.Join(base, "download-completed-"+tc.name)
			pgidFile := filepath.Join(base, "download-pgid-"+tc.name)
			psLog := filepath.Join(base, "ps-calls-"+tc.name)
			pinTemp := filepath.Join(base, "pin-tmp")
			if err := os.Mkdir(pinTemp, 0o755); err != nil {
				t.Fatal(err)
			}
			downloadDelaySec := 2
			waitTimeout := 4 * time.Second
			const ignoreTermExitCeiling = 4 * time.Second
			if tc.ignoreTerm {
				// Keep natural download completion past the cancellation ceiling so
				// host contention cannot conflate download expiry with SIGKILL escalation.
				downloadDelaySec = 5
				waitTimeout = 7 * time.Second
			}
			downloadDelay := time.Duration(downloadDelaySec) * time.Second
			env = append(env,
				"TMPDIR="+pinTemp,
				fmt.Sprintf("FAKE_CURL_DOWNLOAD_DELAY=%d", downloadDelaySec),
				"FAKE_CURL_DOWNLOAD_MARKER="+started,
				"FAKE_CURL_COMPLETED_MARKER="+completed,
				"FAKE_CURL_PGID_FILE="+pgidFile,
				"FAKE_REAL_PS="+realPS,
				"FAKE_PS_LOG="+psLog,
			)
			if tc.ignoreTerm {
				env = append(env, "FAKE_CURL_IGNORE_TERM=1")
			}

			wrapper := filepath.Join(repo, ".agents/skills/verify/scripts/sum-verify")
			cmd := exec.Command(wrapper, "pin", "9.9.9")
			cmd.Dir = repo
			cmd.Env = env
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			waitResult := make(chan error, 1)
			go func() { waitResult <- cmd.Wait() }()

			deadline := time.Now().Add(3 * time.Second)
			for {
				if _, err := os.Stat(started); err == nil {
					break
				}
				select {
				case err := <-waitResult:
					t.Fatalf("pin exited before the download started: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
				default:
				}
				if time.Now().After(deadline) {
					_ = cmd.Process.Kill()
					select {
					case <-waitResult:
					case <-time.After(time.Second):
					}
					t.Fatalf("pin did not reach the delayed download\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
				}
				time.Sleep(10 * time.Millisecond)
			}

			signaledAt := time.Now()
			var signalErr error
			if tc.processGroup {
				signalErr = syscall.Kill(-cmd.Process.Pid, tc.signal)
			} else {
				signalErr = cmd.Process.Signal(tc.signal)
			}
			if signalErr != nil {
				t.Fatalf("send %s to pin: %v", tc.signal, signalErr)
			}
			var waitErr error
			select {
			case waitErr = <-waitResult:
			case <-time.After(waitTimeout):
				_ = cmd.Process.Kill()
				select {
				case <-waitResult:
				case <-time.After(time.Second):
				}
				t.Fatalf("pin did not exit promptly after %s\nstdout:\n%s\nstderr:\n%s", tc.signal, stdout.String(), stderr.String())
			}
			elapsed := time.Since(signaledAt)
			if tc.ignoreTerm {
				t.Logf("pin exited in %s after %s with a downloader ignoring it", elapsed.Round(time.Millisecond), tc.signal)
			}
			if tc.ignoreTerm && elapsed >= ignoreTermExitCeiling {
				t.Fatalf("pin took %s to exit after %s with a downloader ignoring it (ceiling %s)", elapsed, tc.signal, ignoreTermExitCeiling)
			}
			exit, ok := waitErr.(*exec.ExitError)
			if !ok {
				t.Fatalf("pin wait error = %v, want exit %d", waitErr, tc.wantExit)
			}
			if exit.ExitCode() != tc.wantExit {
				t.Fatalf("pin exit = %d, want %d\nstdout:\n%s\nstderr:\n%s", exit.ExitCode(), tc.wantExit, stdout.String(), stderr.String())
			}

			if tc.ignoreTerm {
				captureDirs, err := filepath.Glob(filepath.Join(pinTemp, "sum-verify-pin.*"))
				if err != nil {
					t.Fatal(err)
				}
				if len(captureDirs) != 0 {
					t.Fatalf("pin capture directories remained after cancellation: %v", captureDirs)
				}
			}
			assertProcessGroupGone(t, pgidFile)
			assertSinglePIDProcessProbesOnly(t, psLog)
			if remaining := downloadDelay + 400*time.Millisecond - time.Since(signaledAt); remaining > 0 {
				time.Sleep(remaining)
			}
			if _, err := os.Stat(completed); !os.IsNotExist(err) {
				t.Fatalf("delayed download completed after %s; stat error = %v", tc.signal, err)
			}
			if got := provenanceToolVersion(t, repo); got != beforeProvenance {
				t.Fatalf("provenance tool version changed to %q after pin exited; download child survived %s", got, tc.signal)
			}
		})
	}
}

func TestPinUpgradeFromExecWrapper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the pin wrapper is a Bash script")
	}
	asset, err := os.ReadFile(builtSumVerify)
	if err != nil {
		t.Fatal(err)
	}
	repo, env := pinLab(t, false, asset, "", false)
	wrapperPath := filepath.Join(repo, ".agents/skills/verify/scripts/sum-verify")
	writeExecutable(t, wrapperPath, oldPinWrapper)
	recordProvenanceHash(t, repo, ".agents/skills/verify/scripts/sum-verify", oldPinWrapper)

	code, stdout, stderr := runPin(t, env, repo, "9.9.9")
	if code != 1 {
		t.Fatalf("first pin exit = %d, want the pre-fix wrapper's direct scaffold status 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "problem: no existing check was found") {
		t.Fatalf("first pin stdout did not preserve the no-check problem:\n%s", stdout)
	}
	if stderr != "" {
		t.Fatalf("unexpected first pin stderr:\n%s", stderr)
	}

	_, testFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate this test file")
	}
	currentWrapper, err := os.ReadFile(filepath.Join(filepath.Dir(testFile), "../../skills/verify/scripts/sum-verify"))
	if err != nil {
		t.Fatal(err)
	}
	installed, err := os.ReadFile(wrapperPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(installed, currentWrapper) {
		t.Fatal("first pin did not install the current wrapper")
	}

	code, stdout, stderr = runPin(t, env, repo, "9.9.9")
	if code != 0 {
		t.Fatalf("repeated pin exit = %d, want 0 after the wrapper upgrade\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "problem: no existing check was found") {
		t.Fatalf("repeated pin stdout did not preserve the no-check guidance:\n%s", stdout)
	}
	if stderr != "" {
		t.Fatalf("unexpected repeated pin stderr:\n%s", stderr)
	}
}

func recordProvenanceHash(t *testing.T, repo, rel, content string) {
	t.Helper()
	path := filepath.Join(repo, ".agents/skills/.verification-provenance.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	files, ok := record["files"].([]any)
	if !ok {
		t.Fatal("provenance files are not an array")
	}
	sum := sha256.Sum256([]byte(content))
	for _, entry := range files {
		row, ok := entry.(map[string]any)
		if ok && row["path"] == rel {
			row["sha256"] = hex.EncodeToString(sum[:])
			data, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("provenance does not record %s", rel)
}

const oldPinWrapper = `#!/usr/bin/env bash
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
lock="$here/../sum-verify.lock"
releases="https://github.com/douglasjarquin/sum/releases/download"

if [ "${1:-}" = "pin" ]; then
  version="${2:-}"
  sums="$(curl -fsSL --connect-timeout 15 --max-time 300 "$releases/sum-verify-v$version/checksums.txt")"
  printf 'version %s\n%s\n' "$version" "$sums" >"$lock"
  echo "sum-verify: pinned $version"
  exec "$0" scaffold --update
fi

version="$(sed -n 's/^version //p' "$lock")"
case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) exit 2 ;;
esac
case "$(uname -m)" in
  arm64 | aarch64) arch=arm64 ;;
  x86_64 | amd64) arch=amd64 ;;
  *) exit 2 ;;
esac
asset="sum-verify-$os-$arch"
cache="${XDG_CACHE_HOME:-$HOME/.cache}/sum-verify/$version"
bin="$cache/$asset"
if [ ! -x "$bin" ]; then
  mkdir -p "$cache"
  fetched="$(mktemp "$cache/$asset.XXXXXX")"
  curl -fsSL --connect-timeout 15 --max-time 300 -o "$fetched" "$releases/sum-verify-v$version/$asset" || exit 1
  chmod +x "$fetched"
  mv "$fetched" "$bin"
fi
exec "$bin" "$@"
`

func pinLab(t *testing.T, withCheck bool, asset []byte, checksumOverride string, omitAsset bool) (string, []string) {
	t.Helper()
	base := t.TempDir()
	binDir := filepath.Join(base, "bin")
	releaseDir := filepath.Join(base, "release")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(releaseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(binDir, "mise"), fakeMise)
	writeExecutable(t, filepath.Join(binDir, "curl"), fakeCurl)
	writeFakeRelease(t, releaseDir, asset, checksumOverride, omitAsset)

	repo := filepath.Join(base, "repo")
	initAdopter(t, repo, withCheck)
	env := pinEnv(binDir, filepath.Join(base, "cache"), releaseDir)
	wantScaffold := 1
	if withCheck {
		wantScaffold = 0
	}
	code, stdout, stderr := runCommand(t, env, repo, builtSumVerify, "scaffold", "--root", repo, "--write")
	if code != wantScaffold {
		t.Fatalf("initial scaffold exit = %d, want %d\nstdout:\n%s\nstderr:\n%s", code, wantScaffold, stdout, stderr)
	}
	return repo, env
}

func pinEnv(binDir, cacheDir, releaseDir string) []string {
	env := []string{}
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name == "PATH" || name == "XDG_CACHE_HOME" || name == "TMPDIR" || name == "FAKE_RELEASES" || name == "FAKE_REAL_PS" || strings.HasPrefix(name, "FAKE_PS_") || strings.HasPrefix(name, "FAKE_CURL_") || strings.HasPrefix(name, "FAKE_MISE_") || strings.HasPrefix(name, "SUM_VERIFY_") {
			continue
		}
		env = append(env, entry)
	}
	return append(env,
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"XDG_CACHE_HOME="+cacheDir,
		"FAKE_RELEASES="+releaseDir,
	)
}

func writeFakeRelease(t *testing.T, dir string, asset []byte, checksumOverride string, omitAsset bool) {
	t.Helper()
	assetName := fmt.Sprintf("sum-verify-%s-%s", runtime.GOOS, runtime.GOARCH)
	if !omitAsset {
		if err := os.WriteFile(filepath.Join(dir, assetName), asset, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sum := sha256.Sum256(asset)
	checksum := hex.EncodeToString(sum[:])
	if checksumOverride != "" {
		checksum = checksumOverride
	}
	if err := os.WriteFile(filepath.Join(dir, "checksums.txt"), []byte(checksum+"  "+assetName+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func initAdopter(t *testing.T, repo string, withCheck bool) {
	t.Helper()
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# adopter\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if withCheck {
		mise := "[tasks]\ntest = \"true\"\n"
		if err := os.WriteFile(filepath.Join(repo, "mise.toml"), []byte(mise), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func runPin(t *testing.T, env []string, repo, version string) (int, string, string) {
	t.Helper()
	wrapper := filepath.Join(repo, ".agents/skills/verify/scripts/sum-verify")
	return runCommand(t, env, repo, wrapper, "pin", version)
}

func runCommand(t *testing.T, env []string, cwd, name string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = cwd
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		exit, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("run %s %v: %v\nstdout:\n%s\nstderr:\n%s", name, args, err, stdout.String(), stderr.String())
		}
		return exit.ExitCode(), stdout.String(), stderr.String()
	}
	return 0, stdout.String(), stderr.String()
}

func assertPinnedProject(t *testing.T, repo, version, beforeProvenance string) {
	t.Helper()
	lock, err := os.ReadFile(filepath.Join(repo, ".agents/skills/verify/sum-verify.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(lock), "version "+version+"\n") {
		t.Fatalf("lock does not pin %s:\n%s", version, lock)
	}
	toolVersion := provenanceToolVersion(t, repo)
	if toolVersion == beforeProvenance {
		t.Fatalf("provenance tool version stayed %q across pin; update did not refresh it", beforeProvenance)
	}
	if toolVersion != "dev" {
		t.Fatalf("provenance tool version = %q, want the dev build that performed the update", toolVersion)
	}
}

func makeProvenanceStale(t *testing.T, repo string) string {
	t.Helper()
	path := filepath.Join(repo, ".agents/skills/.verification-provenance.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	record["tool_version"] = "0.0.1"
	data, err = json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	return "0.0.1"
}

func provenanceToolVersion(t *testing.T, repo string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repo, ".agents/skills/.verification-provenance.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		ToolVersion string `json:"tool_version"`
	}
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	return record.ToolVersion
}

func assertProcessGroupGone(t *testing.T, pgidFile string) {
	t.Helper()
	data, err := os.ReadFile(pgidFile)
	if err != nil {
		t.Fatal(err)
	}
	pgid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pgid <= 0 {
		t.Fatalf("download process group file contains %q: %v", strings.TrimSpace(string(data)), err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := syscall.Kill(-pgid, 0)
		if err == syscall.ESRCH {
			return
		}
		if err != nil && err != syscall.EPERM {
			t.Fatalf("probe download process group %d: %v", pgid, err)
		}
		live, table, err := processGroupLiveProcesses(pgid)
		if err != nil {
			t.Fatalf("inspect download process group %d: %v\nprocess table:\n%s", pgid, err, table)
		}
		if !live {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("download process group %d still has a live process after pin exited\nprocess table:\n%s", pgid, table)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func processGroupLiveProcesses(pgid int) (bool, string, error) {
	out, err := exec.Command("ps", "-eo", "pid=,pgid=,stat=,comm=").CombinedOutput()
	table := string(out)
	if err != nil {
		return false, table, err
	}
	var lines []string
	live := false
	for _, line := range strings.Split(table, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		observedPGID, err := strconv.Atoi(fields[1])
		if err != nil || observedPGID != pgid {
			continue
		}
		lines = append(lines, line)
		if !strings.HasPrefix(fields[2], "Z") {
			live = true
		}
	}
	return live, strings.Join(lines, "\n"), nil
}

func assertSinglePIDProcessProbesOnly(t *testing.T, psLog string) {
	t.Helper()
	data, err := os.ReadFile(psLog)
	if err != nil {
		t.Fatalf("read recorded ps calls: %v", err)
	}
	calls := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(calls) == 0 || calls[0] == "" {
		t.Fatal("expected at least fakeCurl's single-PID ps call to be recorded")
	}
	for _, call := range calls {
		fields := strings.Fields(call)
		hasPID := false
		for i := 0; i < len(fields); i++ {
			arg := fields[i]
			switch arg {
			case "-o", "-O":
				i++
			case "-p":
				if i+1 >= len(fields) {
					t.Fatalf("ps call missing PID after -p: %q\nall recorded ps calls:\n%s", call, data)
				}
				pid, err := strconv.Atoi(fields[i+1])
				if err != nil || pid <= 0 {
					t.Fatalf("ps call passed non-single-PID selector %q: %q\nall recorded ps calls:\n%s", fields[i+1], call, data)
				}
				hasPID = true
				i++
			default:
				if strings.HasPrefix(arg, "-") && strings.ContainsAny(arg[1:], "eAa") {
					t.Fatalf("pin cancellation scanned the host process table with ps %s\nall recorded ps calls:\n%s", call, data)
				}
			}
		}
		if !hasPID {
			t.Fatalf("ps call did not target an explicit PID (-p): ps %s\nall recorded ps calls:\n%s", call, data)
		}
	}
}

const fakePS = `#!/bin/sh
if [ -n "${FAKE_PS_LOG:-}" ]; then
  printf '%s\n' "$*" >>"$FAKE_PS_LOG"
fi
exec "${FAKE_REAL_PS:?}" "$@"
`

func writeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func fakeScaffoldBinary(stdout, stderr string, status int) []byte {
	if stdout != "" && !strings.HasSuffix(stdout, "\n") {
		stdout += "\n"
	}
	if stderr != "" && !strings.HasSuffix(stderr, "\n") {
		stderr += "\n"
	}
	return []byte("#!/bin/sh\n" +
		"cat <<'SUM_VERIFY_TEST_STDOUT'\n" + stdout + "SUM_VERIFY_TEST_STDOUT\n" +
		"cat >&2 <<'SUM_VERIFY_TEST_STDERR'\n" + stderr + "SUM_VERIFY_TEST_STDERR\n" +
		fmt.Sprintf("exit %d\n", status))
}

const fakeMise = `#!/bin/sh
if [ "$1" = "tasks" ] && [ "$2" = "ls" ] && [ "$3" = "--json" ]; then
  if [ "${FAKE_MISE_INVALID_JSON:-}" = "1" ]; then
    printf 'not-json\n'
    exit 0
  fi
  if [ -n "${FAKE_MISE_STDOUT:-}" ]; then
    printf '%s\n' "$FAKE_MISE_STDOUT"
    exit 0
  fi
  if [ -n "${FAKE_MISE_DELAY:-}" ]; then
    [ -z "${FAKE_MISE_MARKER:-}" ] || : >"$FAKE_MISE_MARKER"
    sleep "$FAKE_MISE_DELAY"
  fi
  if [ -f mise.toml ] && grep -q '^\[tasks$' mise.toml; then
    echo 'TOML parse error: malformed tasks table' >&2
    exit 1
  fi
  if [ -f mise.toml ] && grep -q '^test[[:space:]]*=' mise.toml; then
    printf '[{"name":"test","source":"%s/mise.toml","description":""}]\n' "$PWD"
  else
    printf '[]\n'
  fi
  exit 0
fi
echo "unsupported fake mise call: $*" >&2
exit 2
`

const fakeCurl = `#!/bin/sh
out=""
url=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o)
      out="$2"
      shift 2
      ;;
    --connect-timeout|--max-time)
      shift 2
      ;;
    -*)
      shift
      ;;
    *)
      url="$1"
      shift
      ;;
  esac
done
case "$url" in
  */checksums.txt)
    cat "$FAKE_RELEASES/checksums.txt"
    ;;
  */sum-verify-*)
    asset="${url##*/}"
    [ -f "$FAKE_RELEASES/$asset" ] || exit 22
    if [ -n "${FAKE_CURL_DOWNLOAD_DELAY:-}" ]; then
      if [ "${FAKE_CURL_IGNORE_TERM:-}" = "1" ]; then
        trap '' TERM
      fi
      if [ -n "${FAKE_CURL_PGID_FILE:-}" ]; then
        ps -o pgid= -p $$ | tr -d '[:space:]' >"$FAKE_CURL_PGID_FILE"
      fi
      [ -z "${FAKE_CURL_DOWNLOAD_MARKER:-}" ] || : >"$FAKE_CURL_DOWNLOAD_MARKER"
      sleep "$FAKE_CURL_DOWNLOAD_DELAY"
      [ -z "${FAKE_CURL_COMPLETED_MARKER:-}" ] || : >"$FAKE_CURL_COMPLETED_MARKER"
    fi
    cat "$FAKE_RELEASES/$asset" >"$out"
    ;;
  *)
    echo "unexpected fake curl URL: $url" >&2
    exit 22
    ;;
esac
`
