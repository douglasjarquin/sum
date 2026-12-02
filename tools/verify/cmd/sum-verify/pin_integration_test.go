package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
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
	code, stdout, stderr := runPin(t, env, repo, "9.9.9")
	if code != 0 {
		t.Fatalf("pin exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	assertPinnedProject(t, repo, "9.9.9")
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
	code, stdout, stderr := runPin(t, env, repo, "9.9.9")
	if code != 0 {
		t.Fatalf("pin exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	assertPinnedProject(t, repo, "9.9.9")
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
		if name == "PATH" || name == "XDG_CACHE_HOME" || name == "FAKE_RELEASES" || strings.HasPrefix(name, "SUM_VERIFY_") {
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

func assertPinnedProject(t *testing.T, repo, version string) {
	t.Helper()
	lock, err := os.ReadFile(filepath.Join(repo, ".agents/skills/verify/sum-verify.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(lock), "version "+version+"\n") {
		t.Fatalf("lock does not pin %s:\n%s", version, lock)
	}
	if _, err := os.Stat(filepath.Join(repo, ".agents/skills/.verification-provenance.json")); err != nil {
		t.Fatalf("provenance missing after pin update: %v", err)
	}
}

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
    cat "$FAKE_RELEASES/$asset" >"$out"
    ;;
  *)
    echo "unexpected fake curl URL: $url" >&2
    exit 22
    ;;
esac
`
