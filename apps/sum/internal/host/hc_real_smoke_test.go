package host

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

type isolatedHC struct {
	root     string
	session  string
	socket   string
	coreID   string
	terminal *string
}

func startIsolatedHC(t *testing.T) isolatedHC {
	t.Helper()
	binary, err := exec.LookPath("hc")
	if err != nil {
		t.Skip("real hc binary is not installed")
	}
	root, err := os.MkdirTemp("/tmp", "shc-")
	if err != nil {
		t.Fatal(err)
	}
	var suffix [4]byte
	if _, err = rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	session := "st" + hex.EncodeToString(suffix[:])
	fixture := isolatedHC{root: root, session: session}
	for _, dir := range []string{"home", "config", "state", "run"} {
		if err = os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "run"))
	t.Setenv("HC_SESSION", session)
	runHC := func(args ...string) (string, string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, args...)
		var stdout, stderr strings.Builder
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}
	stdout, stderr, err := runHC("server", "start", "--json")
	if err != nil {
		t.Fatalf("isolated hc server start: %v stdout %s stderr %s", err, stdout, stderr)
	}
	var status struct {
		Core struct {
			ID string `json:"id"`
		} `json:"core"`
	}
	if json.Unmarshal([]byte(stdout), &status) != nil || status.Core.ID == "" {
		t.Fatalf("isolated hc server identity: %s", stdout)
	}
	fixture.coreID = status.Core.ID
	fixture.socket = filepath.Join(root, "run", "herdr-core", session+".sock")
	if info, err := os.Lstat(fixture.socket); err != nil || info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("isolated hc socket missing at %s: %v", fixture.socket, err)
	}
	t.Setenv("HC_SOCKET", "")
	resolved, err := localHCSocket()
	if err != nil || resolved != fixture.socket {
		t.Fatalf("isolated hc session socket resolution: %q error %v socket %q", resolved, err, fixture.socket)
	}
	t.Setenv("HC_SOCKET", fixture.socket)
	terminal := ""
	fixture.terminal = &terminal
	t.Cleanup(func() {
		if terminal != "" {
			_, _, _ = runHC("kill", terminal)
			_, _, _ = runHC("rm", terminal)
		}
		stdout, stderr, err := runHC("server", "stop", "--json")
		if err != nil {
			t.Errorf("isolated hc server stop: %v stdout %s stderr %s", err, stdout, stderr)
		}
		_ = os.RemoveAll(root)
	})
	return fixture
}

func TestRealHCProductionLaunchReadbackAndObservationSmoke(t *testing.T) {
	fixture := startIsolatedHC(t)
	t.Setenv("SUM_ACCOUNT_EVIDENCE", "work-account")
	runtimeDir := filepath.Join(fixture.root, "sum-runtime")
	h, err := Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Real HC smoke", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = h.store.StartTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(fixture.root, "checkout")
	if err = os.Mkdir(checkout, 0700); err != nil {
		t.Fatal(err)
	}
	worker := filepath.Join(fixture.root, "grok")
	if err = os.WriteFile(worker, []byte("#!/bin/sh\nprintf '\\033]7501;state=idle\\007'\nprintf 'sum-smoke-ready\\n'\ntrap 'exit 0' INT\nwhile IFS= read -r line; do\n\tprintf 'sum-smoke-input:%s\\n' \"$line\"\ndone\n"), 0700); err != nil {
		t.Fatal(err)
	}
	argv := []string{worker}
	task, err = h.launchWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Profile: "manual", Harness: "grok", Argv: argv, Parentage: "no_parent", Cwd: checkout}, now)
	if err != nil {
		t.Fatalf("real HC production launch: %v", err)
	}
	if task.Writer == nil || !task.Writer.Claimed || task.Writer.Address == "" || len(task.Intents) != 1 {
		t.Fatalf("real HC writer was not published: %+v", task)
	}
	intent := task.Intents[0]
	machine, err := localMachineIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if intent.OriginalCoreID != fixture.coreID || intent.OriginalCoreGeneration != 1 || intent.OriginalHost != machine || intent.OriginalAccount != "work-account" {
		t.Fatalf("real HC original binding: %+v core %s machine %s", intent, fixture.coreID, machine)
	}
	*fixture.terminal = task.Writer.Address
	observed, err := h.readbackForIntent(ctx, intent, task.Writer.Address)
	if err != nil {
		t.Fatal(err)
	}
	canonicalCheckout, err := canonicalPath(checkout)
	if err != nil {
		t.Fatal(err)
	}
	if observed.CoreID != fixture.coreID || observed.CoreGeneration != 1 || observed.Address != task.Writer.Address || observed.Name != intent.Name || observed.TaskID != task.ID || observed.Attempt != intent.Ordinal || !observed.Live || observed.Finished || observed.Workspace != canonicalCheckout {
		t.Fatalf("real HC verified readback: %+v", observed)
	}
	if len(observed.Argv) != len(argv) {
		t.Fatalf("real HC argv readback: %+v", observed.Argv)
	}
	for i := range argv {
		if observed.Argv[i] != argv[i] {
			t.Fatalf("real HC argv readback: %+v", observed.Argv)
		}
	}
	if _, err = h.observeWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now); err != nil {
		t.Fatalf("real HC observation: %v", err)
	}
	var screen string
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, screen, err = h.readWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now)
		if err != nil {
			t.Fatalf("real HC read: %v", err)
		}
		if strings.Contains(screen, "sum-smoke-ready") {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("real HC screen did not contain the smoke marker: %q", screen)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err = h.sendWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Text: "sum-smoke-payload"}, now); err != nil {
		t.Fatalf("real HC send: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		_, screen, err = h.readWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now)
		if err != nil {
			t.Fatalf("real HC read after send: %v", err)
		}
		if strings.Contains(screen, "sum-smoke-input:sum-smoke-payload") {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("real HC screen did not contain sent input: %q", screen)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err = h.interruptWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now); err != nil {
		t.Fatalf("real HC interrupt: %v", err)
	}
}
