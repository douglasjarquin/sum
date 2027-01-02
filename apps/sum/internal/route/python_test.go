package route

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
)

func fakeInterpreter(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := exectest.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestResolvePythonPrefersTheRecordedInterpreter(t *testing.T) {
	bin := t.TempDir()
	onPath := fakeInterpreter(t, bin, "python3", "exit 0\n")
	t.Setenv("PATH", bin)
	t.Setenv(PythonEnv, "")
	got, err := ResolvePython()
	if err != nil || got != onPath {
		t.Fatalf("PATH interpreter: %q %v", got, err)
	}
	recorded := fakeInterpreter(t, t.TempDir(), "python3.13", "exit 0\n")
	t.Setenv(PythonEnv, recorded)
	if got, err = ResolvePython(); err != nil || got != recorded {
		t.Fatalf("recorded interpreter: %q %v", got, err)
	}
	for _, bad := range []string{"python3", "relative/python3", "/opt/python\n3"} {
		t.Setenv(PythonEnv, bad)
		if _, err = ResolvePython(); err == nil || !strings.Contains(err.Error(), PythonEnv) {
			t.Fatalf("unsafe %s %q accepted: %v", PythonEnv, bad, err)
		}
	}
	t.Setenv(PythonEnv, "")
	t.Setenv("PATH", t.TempDir())
	if _, err = ResolvePython(); err == nil || !strings.Contains(err.Error(), "python3 is not on PATH") {
		t.Fatalf("missing interpreter: %v", err)
	}
}

func TestQualifyPythonRequires311AndRecordsTheRealExecutable(t *testing.T) {
	dir := t.TempDir()
	shim := fakeInterpreter(t, dir, "python3", "echo /opt/python/3.13.5/bin/python3.13\necho 3.13.5\n")
	found, err := QualifyPython(context.Background(), shim)
	if err != nil || found.Path != "/opt/python/3.13.5/bin/python3.13" || found.Version != "3.13.5" {
		t.Fatalf("qualified interpreter: %+v %v", found, err)
	}
	old := fakeInterpreter(t, dir, "python3.9", "echo /usr/bin/python3\necho 3.9.6\n")
	found, err = QualifyPython(context.Background(), old)
	if err == nil || found.Version != "3.9.6" || !strings.Contains(err.Error(), "requires Python 3.11 or newer; /usr/bin/python3 is Python 3.9.6") {
		t.Fatalf("old interpreter accepted: %+v %v", found, err)
	}
	for name, body := range map[string]string{
		"python2":  "echo 'Unknown option: -I' >&2\nexit 2\n",
		"not-py":   "echo hello\n",
		"relative": "echo python3\necho 3.13.5\n",
		"garbled":  "echo /usr/bin/python3\necho 3.x\n",
	} {
		if _, err = QualifyPython(context.Background(), fakeInterpreter(t, dir, name, body)); err == nil {
			t.Fatalf("%s was qualified", name)
		}
	}
	// The probe prints exactly three decimal components, so anything else is not the probe's output.
	for _, version := range []string{"3.11.garbage", "3.11.", "3.11.0rc1", "3.+11.0", "3.11.-1", "3..11", "3.11.0.1", "3.11"} {
		found, err = QualifyPython(context.Background(), fakeInterpreter(t, dir, "malformed", "echo /usr/bin/python3\necho '"+version+"'\n"))
		if err == nil || found.Version != "" || !strings.Contains(err.Error(), "unreadable version") {
			t.Fatalf("version %q was qualified: %+v %v", version, found, err)
		}
	}
	if _, err = QualifyPython(context.Background(), fakeInterpreter(t, dir, "python2-reason", "echo 'Unknown option: -I' >&2\nexit 2\n")); err == nil || !strings.Contains(err.Error(), "Unknown option: -I") {
		t.Fatalf("interpreter stderr reason was lost: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err = QualifyPython(ctx, fakeInterpreter(t, dir, "hang", "exec sleep 30\n")); err == nil || !strings.Contains(err.Error(), "did not report its version within") {
		t.Fatalf("hung interpreter: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("qualification was not bounded: %s", elapsed)
	}
}

func TestResolverRefusalReasonReachesTheOperator(t *testing.T) {
	checkout := t.TempDir()
	script := filepath.Join(checkout, "tools", "route", "discover.py")
	if err := os.MkdirAll(filepath.Dir(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("# placeholder\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	refusal := "sum-route discovery requires Python 3.11 or newer for tomllib; use a Python 3.11+ interpreter"
	python := fakeInterpreter(t, t.TempDir(), "python3", "echo 'Traceback noise' >&2\necho '"+refusal+"' >&2\nexit 2\n")
	got, err := (DiscoverInvoker{Root: checkout, Python: python}).Invoke(context.Background(), checkout, checkout, time.Second, []string{"select"})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "failed" || len(got.Diagnostics) != 2 || got.Diagnostics[0] != "resolver output is missing" || got.Diagnostics[1] != "resolver stderr: "+refusal {
		t.Fatalf("refusal reason did not reach the operator: %+v", got)
	}
	reserve, err := (DiscoverInvoker{Root: checkout, Python: python}).Invoke(context.Background(), checkout, checkout, time.Second, []string{"reserve"})
	if err != nil {
		t.Fatal(err)
	}
	if QualifiedRefusal(reserve) != "" || reserve.Diagnostics[len(reserve.Diagnostics)-1] != "reservation-effect-uncertain-reconcile-required" {
		t.Fatalf("stderr reason changed admission uncertainty: %+v", reserve)
	}
	long := fakeInterpreter(t, t.TempDir(), "python3", "printf 'api_key=sk-abcdefghijklmnop %0300d\\n' 0 >&2\nexit 1\n")
	got, err = (DiscoverInvoker{Root: checkout, Python: long}).Invoke(context.Background(), checkout, checkout, time.Second, []string{"select"})
	if err != nil {
		t.Fatal(err)
	}
	reason := got.Diagnostics[len(got.Diagnostics)-1]
	if strings.Contains(reason, "sk-abcdefghijklmnop") || len(reason) > len("resolver stderr: ")+maxReasonBytes || !strings.HasSuffix(reason, "…") {
		t.Fatalf("stderr reason was not redacted and bounded: %q", reason)
	}
}

func TestStderrReasonStaysWithinItsByteBudget(t *testing.T) {
	exact := strings.Repeat("x", maxReasonBytes)
	if got := stderrReason(exact); got != exact {
		t.Fatalf("a reason at the budget was truncated: %d bytes", len(got))
	}
	for _, long := range []string{strings.Repeat("x", maxReasonBytes+1), strings.Repeat("é", maxReasonBytes), "x" + strings.Repeat("€", maxReasonBytes)} {
		got := stderrReason(long)
		if len(got) > maxReasonBytes || !strings.HasSuffix(got, "…") || !utf8.ValidString(got) {
			t.Fatalf("reason is %d bytes (budget %d), valid=%v: %q", len(got), maxReasonBytes, utf8.ValidString(got), got)
		}
	}
}

func TestMissingInterpreterIsAbsent(t *testing.T) {
	checkout := t.TempDir()
	script := filepath.Join(checkout, "tools", "route", "discover.py")
	if err := os.MkdirAll(filepath.Dir(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("# placeholder\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(PythonEnv, "")
	t.Setenv("PATH", t.TempDir())
	got, err := (DiscoverInvoker{Root: checkout}).Invoke(context.Background(), checkout, checkout, time.Second, []string{"select"})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "absent" || len(got.Diagnostics) != 1 || !strings.Contains(got.Diagnostics[0], "route interpreter: python3 is not on PATH") {
		t.Fatalf("missing interpreter: %+v", got)
	}
}
