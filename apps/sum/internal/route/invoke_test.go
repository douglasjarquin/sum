package route

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
)

func TestMissingHelperIsAbsentAndCargoIsRefused(t *testing.T) {
	checkout := t.TempDir()
	script := filepath.Join(checkout, "tools", "route", "discover.py")
	if err := os.MkdirAll(filepath.Dir(script), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := (DiscoverInvoker{Root: checkout}).Invoke(context.Background(), checkout, checkout, time.Second, []string{"select", "--policy", filepath.Join(checkout, "policy.json")})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "absent" || got.Available {
		t.Fatalf("missing helper looked qualified: %+v", got)
	}
	if _, err = (DiscoverInvoker{}).Invoke(context.Background(), checkout, checkout, time.Second, []string{"cargo", "build"}); err == nil {
		t.Fatal("cargo was accepted as a route invocation")
	}
}

func TestQualifiedAdapterKeepsAPreMutationRefusal(t *testing.T) {
	python := qualifiedPython(t)
	t.Run("qualified interpreter", func(t *testing.T) { assertAdapterKeepsAPreMutationRefusal(t, python) })
	// A recorded interpreter may live under a directory with a space, such as a virtual environment in "Application Support".
	spaced := filepath.Join(t.TempDir(), "with space", "python3")
	if err := os.MkdirAll(filepath.Dir(spaced), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(python, spaced); err != nil {
		t.Fatal(err)
	}
	t.Run("interpreter path with a space", func(t *testing.T) { assertAdapterKeepsAPreMutationRefusal(t, spaced) })
}

func assertAdapterKeepsAPreMutationRefusal(t *testing.T, python string) {
	t.Helper()
	source := filepath.Clean(filepath.Join("..", "..", "..", "..", "tools", "route", "discover.py"))
	for _, item := range []struct {
		stderr string
		exit   string
		keep   bool
	}{
		{stderr: "sum-route: reservation-not-releasable\n", exit: "2", keep: true},
		{stderr: "sum-route: reservation-not-releasable\n", exit: "1", keep: false},
		{stderr: "sum-route: reservation-not-releasable: connection reset\n", exit: "2", keep: false},
	} {
		checkout := qualifiedRouteCheckout(t, source, python, item.stderr, item.exit)
		cmd := exec.Command(python, filepath.Join(checkout, "tools", "route", "discover.py"), "--target", checkout, "--sum-checkout", checkout, "--sum-skill", filepath.Join(checkout, "skills", "sum-work", "SKILL.md"), "--timeout-ms", "5000", "--invoke", "release")
		out, _ := cmd.Output()
		var native Envelope
		if err := json.Unmarshal(out, &native); err != nil {
			t.Fatalf("native resolver output: %s: %v", out, err)
		}
		nativeUncertain := strings.Contains(strings.Join(native.Diagnostics, " "), "reservation-effect-uncertain-reconcile-required")
		if nativeUncertain == item.keep {
			t.Fatalf("native refusal uncertainty disagreed: %+v", native)
		}
		got, err := (DiscoverInvoker{Root: checkout, Python: python}).Invoke(context.Background(), checkout, checkout, 5*time.Second, []string{"release"})
		if err != nil {
			t.Fatal(err)
		}
		kept := got.State == "failed" && len(got.Diagnostics) == 1 && got.Diagnostics[0] == "reservation-not-releasable"
		if kept != item.keep {
			t.Fatalf("prefixed refusal was not kept: %+v", got)
		}
		if !item.keep && !strings.Contains(strings.Join(got.Diagnostics, " "), "reservation-effect-uncertain-reconcile-required") {
			t.Fatalf("transport failure was treated as a refusal: %+v", got)
		}
	}
}

func TestAdapterDoesNotInventHelperExitStatus(t *testing.T) {
	for _, item := range []struct {
		name   string
		status string
		outer  string
	}{
		{"missing", "null", "0"},
		{"missing with outer failure", "null", "2"},
		{"successful", "0", "0"},
		{"wrong failure", "1", "0"},
	} {
		t.Run(item.name, func(t *testing.T) {
			checkout := t.TempDir()
			script := filepath.Join(checkout, "tools", "route", "discover.py")
			if err := os.MkdirAll(filepath.Dir(script), 0o700); err != nil {
				t.Fatal(err)
			}
			body := `import sys` + "\n" + `print('{"schema":"sum-route-invocation-v1","state":"failed","exit_code":` + item.status + `,"diagnostics":["reservation-not-releasable"]}')` + "\n" + `sys.exit(` + item.outer + `)` + "\n"
			if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := (DiscoverInvoker{Root: checkout}).Invoke(context.Background(), checkout, checkout, time.Second, []string{"release"})
			if err != nil {
				t.Fatal(err)
			}
			if QualifiedRefusal(got) != "" || !strings.Contains(strings.Join(got.Diagnostics, " "), "reservation-effect-uncertain-reconcile-required") {
				t.Fatalf("unqualified helper status cleared uncertainty: %+v", got)
			}
		})
	}
}

// qualifiedPython is the explicit interpreter for tests that run the real resolver.
// It follows the production contract and fails with the fix instead of letting an older ambient python3 fail opaquely.
func qualifiedPython(t *testing.T) string {
	t.Helper()
	python, err := ResolvePython()
	if err == nil {
		var found Interpreter
		if found, err = QualifyPython(context.Background(), python); err == nil {
			return found.Path
		}
	}
	t.Fatalf("real-resolver tests need Python 3.11 or newer: %v; set %s to an absolute Python 3.11+ interpreter, for example $(mise which python3)", err, PythonEnv)
	return ""
}

// shellQuote passes value to /bin/sh as exactly one argument.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func qualifiedRouteCheckout(t *testing.T, source, python, stderr, exit string) string {
	t.Helper()
	checkout := t.TempDir()
	route := filepath.Join(checkout, "tools", "route")
	if err := os.MkdirAll(filepath.Join(route, "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(route, "target", "release"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(checkout, "skills", "sum-work"), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(route, "discover.py"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Cargo.lock", "build.rs"} {
		if err = os.WriteFile(filepath.Join(route, name), []byte("\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.WriteFile(filepath.Join(route, "src", "lib.rs"), []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(route, "Cargo.toml"), []byte("[package]\nname = \"sum-route\"\nversion = \"0.0.0\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(checkout, "skills", "sum-work", "SKILL.md"), []byte("# skill\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(route, "refusal.txt"), []byte(stderr), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(route, "exit.txt"), []byte(exit), 0o600); err != nil {
		t.Fatal(err)
	}
	// The stub runs as a separate script behind a shell launcher, because a shebang line cannot carry an interpreter path with a space.
	stub := `import json, sys
from pathlib import Path
checkout = Path(__file__).resolve().parents[4]
sys.path.insert(0, str(checkout / "tools" / "route"))
import discover
if len(sys.argv) > 1 and sys.argv[1] == "contract":
    print(json.dumps({
        "schema": "sum-route-contract-v1",
        "package": "sum-route",
        "package_version": "0.0.0",
        "decision_schema": "sum-route-decision-v1",
        "reservation_schema": "sum-route-reservation-v1",
        "refusal_schema": "sum-route-refusal-v1",
        "source_digest_algorithm": "sha256-length-prefixed-source-v1",
        "source_digest": discover.source_digest(checkout),
        "cli_contract_version": 2,
        "output_schema_version": 1,
        "admission_features": ["expect-dispatch-id", "structured-pre-mutation-refusals", "fixed-command-identity", "governed-receipt-qualification"],
    }))
    raise SystemExit(0)
sys.stderr.write((checkout / "tools" / "route" / "refusal.txt").read_text())
raise SystemExit(int((checkout / "tools" / "route" / "exit.txt").read_text()))
`
	artifact := filepath.Join(route, "target", "release", "sum-route")
	script := artifact + ".py"
	if err = os.WriteFile(script, []byte(stub), 0o600); err != nil {
		t.Fatal(err)
	}
	launcher := "#!/bin/sh\nexec " + shellQuote(python) + " " + shellQuote(script) + " \"$@\"\n"
	if err = exectest.WriteFile(artifact, []byte(launcher), 0o700); err != nil {
		t.Fatal(err)
	}
	git := exec.Command("git", "init", "-q", checkout)
	git.Env = []string{"GIT_CONFIG_NOSYSTEM=1", "HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	return checkout
}

func TestInvocationTimeoutKillsHelperProcessGroup(t *testing.T) {
	checkout := t.TempDir()
	script := filepath.Join(checkout, "tools", "route", "discover.py")
	if err := os.MkdirAll(filepath.Dir(script), 0o700); err != nil {
		t.Fatal(err)
	}
	started := filepath.Join(checkout, "child-started")
	alive := filepath.Join(checkout, "child-alive")
	startedQuoted, _ := json.Marshal(started)
	aliveQuoted, _ := json.Marshal(alive)
	child := "import time; open(" + string(startedQuoted) + ", 'w').write('started'); time.sleep(0.7); open(" + string(aliveQuoted) + ", 'w').write('alive')"
	childQuoted, _ := json.Marshal(child)
	body := "import subprocess, sys, time\n" +
		"subprocess.Popen([sys.executable, '-c', " + string(childQuoted) + "])\n" +
		"time.sleep(30)\n"
	if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := (DiscoverInvoker{Root: checkout}).Invoke(context.Background(), checkout, checkout, 400*time.Millisecond, []string{"reserve"})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "timed-out" {
		t.Fatalf("helper invocation state: %+v", got)
	}
	if _, err = os.Stat(started); err != nil {
		t.Fatalf("helper child did not start: %v", err)
	}
	time.Sleep(600 * time.Millisecond)
	if _, err = os.Stat(alive); !os.IsNotExist(err) {
		t.Fatalf("helper child survived the invocation timeout")
	}
}
