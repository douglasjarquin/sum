package host

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
	"github.com/douglasjarquin/sum/apps/sum/internal/hcclient"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type isolatedHC struct {
	root     string
	session  string
	socket   string
	coreID   string
	terminal *string
}

func socketAccepts(path string) bool {
	conn, err := net.DialTimeout("unix", path, 200*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func startIsolatedHC(t *testing.T) isolatedHC {
	t.Helper()
	if os.Getenv("SUM_REAL_HC_SMOKE") != "1" {
		t.Skip("real HC smoke requires SUM_REAL_HC_SMOKE=1")
	}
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
	t.Setenv("HC_SOCKET", "")
	t.Setenv("HC_TERMINAL_ID", "")
	t.Setenv("HC_TERMINAL_SOCKET", "")
	t.Setenv("HC_SCOPE", "")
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
	terminal := ""
	fixture.terminal = &terminal
	fixture.socket = filepath.Join(root, "run", "herdr-core", session+".sock")
	t.Cleanup(func() {
		if terminal != "" {
			_, _, _ = runHC("kill", terminal)
			_, _, _ = runHC("rm", terminal)
		}
		stdout, stderr, stopErr := runHC("server", "stop", "--json")
		if stopErr != nil && socketAccepts(fixture.socket) {
			t.Errorf("isolated hc server stop: %v stdout %s stderr %s; leaving %s so the live core is not orphaned", stopErr, stdout, stderr, root)
			return
		}
		_ = os.RemoveAll(root)
	})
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
	if info, err := os.Lstat(fixture.socket); err != nil || info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("isolated hc socket missing at %s: %v", fixture.socket, err)
	}
	resolved, err := localHCSocket()
	if err != nil || resolved != fixture.socket {
		t.Fatalf("isolated hc session socket resolution: %q error %v socket %q", resolved, err, fixture.socket)
	}
	t.Setenv("HC_SOCKET", fixture.socket)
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
	task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(fixture.root, "checkout")
	if err = os.Mkdir(checkout, 0700); err != nil {
		t.Fatal(err)
	}
	worker := filepath.Join(fixture.root, "grok")
	if err = exectest.WriteFile(worker, []byte("#!/bin/sh\nprintf '\\033]7501;state=idle\\007'\nprintf 'sum-smoke-ready\\n'\ntrap 'exit 0' INT\nwhile IFS= read -r line; do\n\tprintf 'sum-smoke-input:%s\\n' \"$line\"\ndone\n"), 0700); err != nil {
		t.Fatal(err)
	}
	argv := []string{worker}
	task, err = h.launchWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Profile: "manual", Harness: "grok", Argv: argv, Parentage: "no_parent", Cwd: checkout}, now, "")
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

type revokeAfterDispatchAuthority struct {
	calls   int
	machine string
}

func (a *revokeAfterDispatchAuthority) VerifyLaunch(_ context.Context, _ store.WorkTask, core hcclient.CoreIdentity) (launchAuthority, error) {
	a.calls++
	account := "work-account"
	if a.calls >= 3 {
		account = "revoked-account"
	}
	return launchAuthority{Core: core, Host: a.machine, Account: account}, nil
}

func TestRealHCRejectedStartedLaunchIsContained(t *testing.T) {
	fixture := startIsolatedHC(t)
	t.Setenv("SUM_ACCOUNT_EVIDENCE", "work-account")
	runtimeDir := filepath.Join(fixture.root, "sum-runtime-containment")
	h, err := Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	machine, err := localMachineIdentity()
	if err != nil {
		t.Fatal(err)
	}
	h.launchAuthority = &revokeAfterDispatchAuthority{machine: machine}
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Real HC containment", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(fixture.root, "containment-checkout")
	if err = os.Mkdir(checkout, 0700); err != nil {
		t.Fatal(err)
	}
	worker := filepath.Join(fixture.root, "grok")
	if err = exectest.WriteFile(worker, []byte("#!/bin/sh\nprintf 'sum-containment-marker\n'\nwhile :; do sleep 1; done\n"), 0700); err != nil {
		t.Fatal(err)
	}
	_, err = h.launchWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Profile: "manual", Harness: "grok", Argv: []string{worker}, Parentage: "no_parent", Cwd: checkout}, now, "")
	if err == nil || !strings.Contains(err.Error(), "current machine or account authority is unavailable") {
		t.Fatalf("authority-mismatched real launch error: %v", err)
	}
	if strings.Contains(err.Error(), "verified containment") {
		t.Fatalf("real containment reported a cleanup failure: %v", err)
	}
	seen, err := h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(seen.Intents) != 1 || seen.Intents[0].Address == "" {
		t.Fatalf("contained real launch intents: %+v", seen.Intents)
	}
	intent := seen.Intents[0]
	*fixture.terminal = intent.Address
	deadline := time.Now().Add(3 * time.Second)
	for {
		observed, readErr := h.readbackForIntent(ctx, intent, intent.Address)
		if readErr == nil && observed.Finished && !observed.Live {
			break
		}
		if !time.Now().Before(deadline) {
			if readErr != nil {
				t.Fatalf("contained real terminal was not readable: %v", readErr)
			}
			t.Fatalf("rejected real terminal was not killed: %+v", observed)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestRealHCCoreRestartContinuityProbe(t *testing.T) {
	fixture := startIsolatedHC(t)
	t.Setenv("SUM_ACCOUNT_EVIDENCE", "work-account")
	runtimeDir := filepath.Join(fixture.root, "sum-runtime-restart")
	h, err := Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Real HC restart probe", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(fixture.root, "restart-checkout")
	if err = os.Mkdir(checkout, 0700); err != nil {
		t.Fatal(err)
	}
	worker := filepath.Join(fixture.root, "grok")
	if err = exectest.WriteFile(worker, []byte("#!/bin/sh\nprintf 'sum-restart-read-marker\\n'\ntrap 'exit 0' INT\nwhile :; do sleep 1; done\n"), 0700); err != nil {
		t.Fatal(err)
	}
	argv := []string{worker}
	task, err = h.launchWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Profile: "manual", Harness: "grok", Argv: argv, Parentage: "no_parent", Cwd: checkout}, now, "")
	if err != nil {
		t.Fatalf("real HC restart launch: %v", err)
	}
	if task.Writer == nil || !task.Writer.Claimed || len(task.Intents) != 1 {
		t.Fatalf("restart probe writer was not published: %+v", task)
	}
	intent := task.Intents[0]
	address := task.Writer.Address
	*fixture.terminal = address
	initial, err := h.readbackForIntent(ctx, intent, address)
	if err != nil {
		t.Fatal(err)
	}
	if !initial.Live || initial.Finished || initial.CoreID != fixture.coreID || initial.CoreGeneration != 1 {
		t.Fatalf("initial restart probe readback: %+v", initial)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, liveScreen, readErr := h.readWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now)
		if readErr != nil {
			t.Fatalf("real HC live read before restart: %v", readErr)
		}
		if strings.Contains(liveScreen, "sum-restart-read-marker") {
			if json.Valid([]byte(liveScreen)) {
				t.Fatalf("real HC live screen is still a JSON envelope: %q", liveScreen)
			}
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("real HC live screen did not contain the restart marker: %q", liveScreen)
		}
		time.Sleep(50 * time.Millisecond)
	}
	runHC := func(args ...string) (string, string, error) {
		cmdCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cmdCtx, "hc", args...)
		var stdout, stderr strings.Builder
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}
	stdout, stderr, err := runHC("server", "stop", "--json")
	if err != nil {
		t.Fatalf("restart probe stop: %v stdout %s stderr %s", err, stdout, stderr)
	}
	var stopped struct {
		Stopped bool `json:"stopped"`
	}
	if json.Unmarshal([]byte(stdout), &stopped) != nil || !stopped.Stopped {
		t.Fatalf("restart probe stop output: %s", stdout)
	}
	stdout, stderr, err = runHC("server", "start", "--json")
	if err != nil {
		t.Fatalf("restart probe start: %v stdout %s stderr %s", err, stdout, stderr)
	}
	var started struct {
		Core struct {
			ID string `json:"id"`
		} `json:"core"`
	}
	if json.Unmarshal([]byte(stdout), &started) != nil || started.Core.ID == "" {
		t.Fatalf("restart probe start output: %s", stdout)
	}
	if started.Core.ID != fixture.coreID {
		t.Fatalf("hc 0.1.23 core id changed across restart: before %s after %s", fixture.coreID, started.Core.ID)
	}
	identityCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	conn, err := hcclient.DialVerified(identityCtx, fixture.socket, hcclient.CoreIdentity{ID: fixture.coreID, Generation: 1})
	cancel()
	if err != nil {
		t.Fatalf("hc 0.1.23 generation-1 core binding after restart: %v", err)
	}
	_ = conn.Close()
	restarted, err := h.readbackForIntent(ctx, intent, address)
	if err != nil {
		t.Fatalf("core-bound readback after restart: %v", err)
	}
	canonicalCheckout, err := canonicalPath(checkout)
	if err != nil {
		t.Fatal(err)
	}
	if restarted.CoreID != fixture.coreID || restarted.CoreGeneration != 1 || restarted.Live || !restarted.Finished || restarted.Address != address || restarted.Name != intent.Name || restarted.TaskID != task.ID || restarted.Attempt != intent.Ordinal || restarted.Workspace != canonicalCheckout || len(restarted.Argv) != len(argv) {
		t.Fatalf("restart readback did not preserve the finished bound terminal: %+v", restarted)
	}
	for i := range argv {
		if restarted.Argv[i] != argv[i] {
			t.Fatalf("restart argv readback: %+v", restarted.Argv)
		}
	}
	_, finishedScreen, err := h.readWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now)
	if err != nil {
		t.Fatalf("real HC finished-terminal read after restart: %v", err)
	}
	if !strings.Contains(finishedScreen, "sum-restart-read-marker") || json.Valid([]byte(finishedScreen)) {
		t.Fatalf("real HC finished-terminal read was not plain screen text: %q", finishedScreen)
	}
	foreignDir := filepath.Join(fixture.root, "foreign-core")
	if err = os.Mkdir(foreignDir, 0700); err != nil {
		t.Fatal(err)
	}
	foreign := startSocketHCCore(t, foreignDir)
	configureSocketCore(foreign, "foreign-core", address)
	t.Setenv("HC_SOCKET", foreign.socket)
	if _, _, err = h.readWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now); err == nil {
		t.Fatal("finished-terminal read reached a foreign core")
	}
	if foreign.methodCount("terminal.get") != 0 || foreign.methodCount("terminal.read") != 0 {
		t.Fatalf("foreign core received terminal traffic get=%d read=%d", foreign.methodCount("terminal.get"), foreign.methodCount("terminal.read"))
	}
	t.Setenv("HC_SOCKET", fixture.socket)
	if _, err = h.sendWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Text: "must-not-send"}, now); err == nil {
		t.Fatal("mutation to the finished terminal after restart was accepted")
	}
	observedTask, err := h.observeWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now)
	if err != nil {
		t.Fatalf("reconcile after core restart: %v", err)
	}
	if len(observedTask.Intents) != 1 || observedTask.Intents[0].Outcome != "finished" || observedTask.Intents[0].Address != address {
		t.Fatalf("restart reconcile did not record the terminal as finished: %+v", observedTask.Intents)
	}
}
