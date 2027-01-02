package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
	"github.com/douglasjarquin/sum/apps/sum/internal/hcclient"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func configureSocketCore(core *socketHCCore, id, address string) {
	core.mu.Lock()
	defer core.mu.Unlock()
	core.coreID = id
	core.address = address
}

func independentCanonicalSocket(t *testing.T, socket string) string {
	t.Helper()
	absolute, err := filepath.Abs(socket)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestVerifiedAttachSelectorUsesGeneratedNameAndRefusesReplacementName(t *testing.T) {
	t.Parallel()
	intent := store.WorkIntent{Name: "sum-aaaaaaaaaaaaaaaaaaaaaaaaaa", Address: "t3"}
	selector, err := verifiedAttachSelector(intent, terminalReadback{Name: intent.Name, Address: "t3"})
	if err != nil || selector != intent.Name || selector == intent.Address {
		t.Fatalf("generated attach selector %q error %v", selector, err)
	}
	if _, err = verifiedAttachSelector(intent, terminalReadback{Name: "sum-bbbbbbbbbbbbbbbbbbbbbbbbbb", Address: "t3"}); err == nil {
		t.Fatal("replacement terminal reusing the short address with a different generated name was accepted")
	}
	if _, err = verifiedAttachSelector(store.WorkIntent{Address: "t3"}, terminalReadback{Address: "t3"}); err == nil {
		t.Fatal("empty generated terminal name was accepted as an attach selector")
	}
}

func controlTerminalParams(task store.WorkTask, intent store.WorkIntent) map[string]any {
	return map[string]any{
		"name": intent.Name,
		"cwd":  intent.Cwd,
		"labels": map[string]any{
			"sum_task":    strconv.FormatInt(task.ID, 10),
			"sum_attempt": strconv.FormatInt(intent.Ordinal, 10),
		},
	}
}

func verifiedControlFixture(t *testing.T) (*socketHCCore, *socketHCCore, *Host, store.WorkTask, store.WorkIntent) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sum-control-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	coreDir1 := filepath.Join(dir, "core-one")
	coreDir2 := filepath.Join(dir, "core-two")
	for _, path := range []string{coreDir1, coreDir2} {
		if err = os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	core1 := startSocketHCCore(t, coreDir1)
	core2 := startSocketHCCore(t, coreDir2)
	configureSocketCore(core1, "core-one", "t3")
	configureSocketCore(core2, "core-two", "t3")
	h := authorityTestHost(t, dir, core1.socket, "work-account")
	machine, err := localMachineIdentity()
	if err != nil {
		t.Fatal(err)
	}
	task := store.WorkTask{ID: 7}
	intent := store.WorkIntent{
		ID: 1, Ordinal: 3, Name: "sum-aaaaaaaaaaaaaaaaaaaaaaaaaa", Address: "t3", Cwd: "/work/repo",
		OriginalHost: machine, OriginalAccount: "work-account", OriginalCoreID: "core-one", OriginalCoreGeneration: 1,
	}
	core1.seedTerminal(controlTerminalParams(task, intent))
	core2.seedTerminal(controlTerminalParams(task, intent))
	return core1, core2, h, task, intent
}

type controlOperation struct {
	method string
	invoke func(WorkerLauncher) error
}

func controlOperations() []controlOperation {
	return []controlOperation{
		{method: "terminal.send", invoke: func(launcher WorkerLauncher) error {
			return launcher.Send(context.Background(), "t3", "payload", "idle")
		}},
		{method: "terminal.keys", invoke: func(launcher WorkerLauncher) error {
			return launcher.Keys(context.Background(), "t3", []string{"enter"})
		}},
		{method: "terminal.interrupt", invoke: func(launcher WorkerLauncher) error {
			confirmed, err := launcher.Interrupt(context.Background(), "t3")
			if err == nil && !confirmed {
				return errors.New("interrupt was not confirmed")
			}
			return err
		}},
		{method: "terminal.read", invoke: func(launcher WorkerLauncher) error {
			_, err := launcher.Read(context.Background(), "t3")
			return err
		}},
	}
}

func TestVerifiedControlCommandsEnforceVerifiedIdentityAndLiveMutationState(t *testing.T) {
	for _, operation := range controlOperations() {
		t.Run(strings.TrimPrefix(operation.method, "terminal."), func(t *testing.T) {
			scenarios := []struct {
				name       string
				useForeign bool
				mutate     func(*socketHCCore, store.WorkTask, store.WorkIntent)
				wantErr    bool
			}{
				{name: "matching original core"},
				{name: "foreign core reusing address", useForeign: true, wantErr: true},
				{name: "wrong task label", wantErr: true, mutate: func(core *socketHCCore, task store.WorkTask, intent store.WorkIntent) {
					params := controlTerminalParams(task, intent)
					params["labels"].(map[string]any)["sum_task"] = "999"
					core.seedTerminal(params)
				}},
				{name: "wrong attempt label", wantErr: true, mutate: func(core *socketHCCore, task store.WorkTask, intent store.WorkIntent) {
					params := controlTerminalParams(task, intent)
					params["labels"].(map[string]any)["sum_attempt"] = "999"
					core.seedTerminal(params)
				}},
				{name: "wrong terminal name", wantErr: true, mutate: func(core *socketHCCore, task store.WorkTask, intent store.WorkIntent) {
					params := controlTerminalParams(task, intent)
					params["name"] = "sum-bbbbbbbbbbbbbbbbbbbbbbbbbb"
					core.seedTerminal(params)
				}},
				{name: "finished terminal", wantErr: true, mutate: func(core *socketHCCore, _ store.WorkTask, _ store.WorkIntent) {
					core.setTerminalState("finished", "")
				}},
			}
			for _, scenario := range scenarios {
				t.Run(scenario.name, func(t *testing.T) {
					core1, core2, h, task, intent := verifiedControlFixture(t)
					if scenario.mutate != nil {
						scenario.mutate(core1, task, intent)
					}
					socket := core1.socket
					if scenario.useForeign {
						socket = core2.socket
					}
					t.Setenv("HC_SOCKET", socket)
					wantErr := scenario.wantErr
					if operation.method == "terminal.read" && scenario.name == "finished terminal" {
						wantErr = false
					}
					err := operation.invoke(h.controlLauncher(task, intent))
					if wantErr && err == nil {
						t.Fatal("control operation reached an unverified terminal")
					}
					if !wantErr && err != nil {
						t.Fatalf("control operation on the original core: %v", err)
					}
					if scenario.useForeign {
						if core2.methodCount("terminal.get") != 0 || core2.methodCount(operation.method) != 0 {
							t.Fatalf("foreign core received terminal traffic get=%d operation=%d", core2.methodCount("terminal.get"), core2.methodCount(operation.method))
						}
						return
					}
					if core1.methodCount("terminal.get") == 0 {
						t.Fatal("original core did not receive the binding readback")
					}
					if wantErr {
						if core1.methodCount(operation.method) != 0 {
							t.Fatalf("mismatched terminal received %s", operation.method)
						}
					} else if core1.methodCount(operation.method) != 1 {
						t.Fatalf("original core received %s %d times", operation.method, core1.methodCount(operation.method))
					}
				})
			}
		})
	}
}

func TestVerifiedControlPathsUseOriginalCoreForSendKeysReadAndInterrupt(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-control-path-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	coreDir1 := filepath.Join(dir, "core-one")
	coreDir2 := filepath.Join(dir, "core-two")
	for _, path := range []string{coreDir1, coreDir2} {
		if err = os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	core1 := startSocketHCCore(t, coreDir1)
	core2 := startSocketHCCore(t, coreDir2)
	configureSocketCore(core1, "core-one", "t3")
	configureSocketCore(core2, "core-two", "t3")
	h := authorityTestHost(t, dir, core1.socket, "work-account")
	h.SetScreenTiming(time.Millisecond, 300*time.Millisecond)
	req, task := prepareAuthorityLaunch(t, h, dir, nil)
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err = h.launchWorker(ctx, req, now, "")
	if err != nil {
		t.Fatalf("launch for verified control path: %v", err)
	}
	if task.Writer == nil || !task.Writer.Claimed || task.Writer.Address != "t3" || len(task.Intents) != 1 {
		t.Fatalf("writer launch for verified control path: %+v", task)
	}
	intent := task.Intents[0]
	if intent.OriginalCoreID != "core-one" || intent.OriginalCoreGeneration != 1 {
		t.Fatalf("launch core binding: %+v", intent)
	}
	core1.mu.Lock()
	core1.clearOnKeys = true
	core1.mu.Unlock()
	core1.setScreen("Workspace trust\n" + intent.Cwd + "\nYes, trust this directory y\n")
	if _, err = h.sendWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Text: "payload"}, now); err != nil {
		t.Fatalf("verified send with trust keys: %v", err)
	}
	if core1.methodCount("terminal.keys") != 1 || core1.methodCount("terminal.send") != 1 {
		t.Fatalf("original core control counts keys=%d send=%d", core1.methodCount("terminal.keys"), core1.methodCount("terminal.send"))
	}
	sendParams := core1.methodParam("terminal.send")
	if sendParams["if"] != "idle" || sendParams["terminal"] != "t3" || sendParams["text"] != "payload" {
		t.Fatalf("terminal.send params: %+v", sendParams)
	}
	for _, method := range []string{"terminal.get", "terminal.read", "terminal.send", "terminal.keys", "terminal.interrupt"} {
		if core2.methodCount(method) != 0 {
			t.Fatalf("foreign core received %s", method)
		}
	}
	if _, _, err = h.readWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now); err != nil {
		t.Fatalf("verified read: %v", err)
	}
	t.Setenv("HC_SOCKET", core2.socket)
	if _, _, err = h.readWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now); err == nil {
		t.Fatal("read reached a foreign core reusing the writer address")
	}
	if core2.methodCount("terminal.get") != 0 || core2.methodCount("terminal.read") != 0 {
		t.Fatalf("foreign core received terminal traffic get=%d read=%d", core2.methodCount("terminal.get"), core2.methodCount("terminal.read"))
	}
	t.Setenv("HC_SOCKET", core1.socket)
	if _, err = h.interruptWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now); err != nil {
		t.Fatalf("verified interrupt: %v", err)
	}
	if core1.methodCount("terminal.read") == 0 || core1.methodCount("terminal.interrupt") != 1 {
		t.Fatalf("original core read/interrupt counts read=%d interrupt=%d", core1.methodCount("terminal.read"), core1.methodCount("terminal.interrupt"))
	}
	if core2.methodCount("terminal.read") != 0 || core2.methodCount("terminal.interrupt") != 0 {
		t.Fatal("foreign core received read or interrupt traffic")
	}
}

func TestVerifiedControlSendRetriesUnsettledOutputThroughSendWorker(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-control-retry-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	coreDir1 := filepath.Join(dir, "core-one")
	coreDir2 := filepath.Join(dir, "core-two")
	for _, path := range []string{coreDir1, coreDir2} {
		if err = os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	core1 := startSocketHCCore(t, coreDir1)
	core2 := startSocketHCCore(t, coreDir2)
	configureSocketCore(core1, "core-one", "t3")
	configureSocketCore(core2, "core-two", "t3")
	h := authorityTestHost(t, dir, core1.socket, "work-account")
	h.SetScreenTiming(time.Millisecond, 300*time.Millisecond)
	req, task := prepareAuthorityLaunch(t, h, dir, nil)
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err = h.launchWorker(ctx, req, now, "")
	if err != nil {
		t.Fatalf("launch for unsettled send retry: %v", err)
	}
	core1.failSends(1)
	if _, err = h.sendWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Text: "payload"}, now); err != nil {
		t.Fatalf("unsettled output did not retry through the verified control path: %v", err)
	}
	if core1.methodCount("terminal.send") != 2 {
		t.Fatalf("terminal.send attempts: %d", core1.methodCount("terminal.send"))
	}
	params := core1.methodParam("terminal.send")
	if params["if"] != "idle" || params["terminal"] != "t3" || params["text"] != "payload" {
		t.Fatalf("terminal.send retry params: %+v", params)
	}
	for _, method := range []string{"terminal.get", "terminal.read", "terminal.send", "terminal.keys", "terminal.interrupt"} {
		if core2.methodCount(method) != 0 {
			t.Fatalf("foreign core received %s", method)
		}
	}
}

func requireScopeMuReleased(t *testing.T, h *Host) {
	t.Helper()
	acquired := make(chan struct{})
	go func() {
		h.scopeMu.Lock()
		h.scopeMu.Unlock()
		close(acquired)
	}()
	select {
	case <-acquired:
	case <-time.After(2 * time.Second):
		t.Fatal("scopeMu remained locked after the bounded HC evidence failure")
	}
}

func installHCListOutput(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"ls\" ]; then\n" +
		"cat <<'EOF'\n" + body + "\n" +
		"EOF\n" +
		"exit 0\n" +
		"fi\n" +
		"echo unexpected hc invocation >&2\n" +
		"exit 1\n"
	path := filepath.Join(dir, "hc")
	if err := exectest.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestAdmissionEvidenceReadbackTimeoutReleasesScopeMu(t *testing.T) {
	h, req, _ := explicitActiveFixture(t, "commit", false)
	coreDir, err := os.MkdirTemp("/tmp", "sum-admit-core-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(coreDir)
	core := startSocketHCCore(t, coreDir)
	configureSocketCore(core, "scripted-core", "t7")
	t.Setenv("HC_SOCKET", core.socket)
	h.SetLauncher(realLauncher{})
	h.controlTimeout = 50 * time.Millisecond
	core.mu.Lock()
	core.hangGet = true
	core.mu.Unlock()
	done := make(chan error, 1)
	started := time.Now()
	go func() {
		_, err := h.admitWorker(context.Background(), req, 1)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("hung admission evidence readback succeeded")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("hung admission evidence readback did not time out promptly")
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("hung admission evidence readback took too long: %s", elapsed)
	}
	if core.methodCount("terminal.get") == 0 {
		t.Fatal("admission evidence did not reach terminal.get")
	}
	requireScopeMuReleased(t, h)
}

func TestReconcilePublishPendingReadbackTimeoutReleasesScopeMu(t *testing.T) {
	fixture := newReadbackAuthorityFixture(t)
	row, err := json.Marshal([]map[string]any{{
		"address": "t1", "name": fixture.intent.Name, "host": "mock-host", "state": "live",
		"labels": map[string]string{"sum_task": strconv.FormatInt(fixture.task.ID, 10), "sum_attempt": strconv.FormatInt(fixture.intent.Ordinal, 10)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	installHCListOutput(t, string(row))
	fixture.host.controlTimeout = 50 * time.Millisecond
	fixture.core.mu.Lock()
	fixture.core.hangGet = true
	fixture.core.mu.Unlock()
	started := time.Now()
	_, err = fixture.host.reconcileWorker(context.Background(), fixture.request, 1700000000000)
	if err == nil || !strings.Contains(err.Error(), "hc readback is not readable") {
		t.Fatalf("hung reconcile readback error: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("hung reconcile readback did not time out promptly: %s", elapsed)
	}
	if fixture.core.methodCount("terminal.get") == 0 {
		t.Fatal("reconcile publication did not reach terminal.get")
	}
	requireScopeMuReleased(t, fixture.host)
}

func TestPostDispatchReadbackTimeoutRecordsAmbiguousAndClearsInFlight(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-control-launch-timeout-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	coreDir := filepath.Join(dir, "core")
	if err = os.Mkdir(coreDir, 0700); err != nil {
		t.Fatal(err)
	}
	core := startSocketHCCore(t, coreDir)
	configureSocketCore(core, "core-one", "t3")
	h := authorityTestHost(t, dir, core.socket, "work-account")
	h.controlTimeout = 50 * time.Millisecond
	req, task := prepareAuthorityLaunch(t, h, dir, nil)
	core.mu.Lock()
	core.hangGet = true
	core.mu.Unlock()
	started := time.Now()
	_, err = h.launchWorker(context.Background(), req, 1700000000000, "")
	if err == nil || !strings.Contains(err.Error(), "hc readback is not readable") {
		t.Fatalf("hung post-dispatch readback error: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("hung post-dispatch readback did not time out promptly: %s", elapsed)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task.ID, 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	if len(seen.Intents) != 1 {
		t.Fatalf("post-dispatch intents: %+v", seen.Intents)
	}
	intent := seen.Intents[0]
	if intent.State != "ambiguous" || intent.Outcome != "ambiguous" || intent.Address != "t3" {
		t.Fatalf("hung post-dispatch readback did not record an ambiguous started launch: %+v", intent)
	}
	if h.launchInFlight(intent.ID) {
		t.Fatal("post-dispatch readback timeout left the launch in flight")
	}
	if core.methodCount("terminal.run") != 1 || core.methodCount("terminal.get") == 0 {
		t.Fatalf("post-dispatch timeout fixture counts run=%d get=%d", core.methodCount("terminal.run"), core.methodCount("terminal.get"))
	}
}

func TestVerifiedControlOperationsHaveServerSideDeadlines(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-control-deadline-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	coreDir := filepath.Join(dir, "core")
	if err = os.Mkdir(coreDir, 0700); err != nil {
		t.Fatal(err)
	}
	core := startSocketHCCore(t, coreDir)
	configureSocketCore(core, "core-one", "t3")
	h := authorityTestHost(t, dir, core.socket, "work-account")
	req, task := prepareAuthorityLaunch(t, h, dir, nil)
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err = h.launchWorker(ctx, req, now, "")
	if err != nil {
		t.Fatalf("launch for control deadline: %v", err)
	}
	h.controlTimeout = 50 * time.Millisecond
	core.mu.Lock()
	core.hangGet = true
	core.mu.Unlock()
	operations := []struct {
		name   string
		invoke func() error
	}{
		{"observe", func() error {
			_, err := h.observeWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now)
			return err
		}},
		{"read", func() error {
			_, _, err := h.readWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now)
			return err
		}},
		{"send", func() error {
			_, err := h.sendWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Text: "payload"}, now)
			return err
		}},
		{"interrupt", func() error {
			_, err := h.interruptWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now)
			return err
		}},
		{"attach", func() error {
			_, _, _, err := h.attachWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now)
			return err
		}},
	}
	for _, operation := range operations {
		t.Run(operation.name, func(t *testing.T) {
			started := time.Now()
			if err := operation.invoke(); err == nil {
				t.Fatal("hung verified control operation succeeded")
			}
			if elapsed := time.Since(started); elapsed > 2*time.Second {
				t.Fatalf("hung verified control operation did not time out promptly: %s", elapsed)
			}
		})
	}
}

func TestPublishPendingMismatchContainsStartedTerminal(t *testing.T) {
	fixture := newReadbackAuthorityFixture(t)
	fixture.core.observedArgv = []string{"unapproved-worker"}
	err := fixture.host.publishPending(context.Background(), fixture.request, fixture.task, fixture.intent, 1700000000000)
	if err == nil || !strings.Contains(err.Error(), "launch refused: HC readback does not match the verified launch") {
		t.Fatalf("publish mismatch error: %v", err)
	}
	if strings.Contains(err.Error(), "verified containment failed") || strings.Contains(err.Error(), "verified containment was unavailable") {
		t.Fatalf("publish containment was not clean: %v", err)
	}
	if got := fixture.core.methodCount("terminal.kill"); got != 1 {
		t.Fatalf("publish mismatch terminal.kill count = %d", got)
	}
	fixture.core.mu.Lock()
	state := fixture.core.state
	fixture.core.mu.Unlock()
	if state != "finished" {
		t.Fatalf("publish mismatch left the terminal %q", state)
	}
}

func TestReconcileMatchedLiveMismatchContainsStartedTerminal(t *testing.T) {
	fixture := newReadbackAuthorityFixtureWithoutStart(t)
	row, err := json.Marshal([]map[string]any{{
		"address": "t1", "name": fixture.intent.Name, "host": "mock-host", "state": "live",
		"labels": map[string]string{"sum_task": strconv.FormatInt(fixture.task.ID, 10), "sum_attempt": strconv.FormatInt(fixture.intent.Ordinal, 10)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	installHCListOutput(t, string(row))
	if err = fixture.host.store.RecordLaunch(context.Background(), fixture.intent.ID, store.LaunchRecord{Kind: "ambiguous", Address: "t1", Host: "mock-host", Workspace: fixture.cwd, Account: "mock-account"}); err != nil {
		t.Fatal(err)
	}
	fixture.core.observedArgv = []string{"unapproved-worker"}
	seen, err := fixture.host.reconcileWorker(context.Background(), fixture.request, 1700000000000)
	if err == nil || !strings.Contains(err.Error(), "launch refused: HC readback does not match the verified launch") {
		t.Fatalf("reconcile mismatch error: %v task: %+v", err, seen)
	}
	if strings.Contains(err.Error(), "verified containment failed") || strings.Contains(err.Error(), "verified containment was unavailable") {
		t.Fatalf("reconcile containment was not clean: %v", err)
	}
	if got := fixture.core.methodCount("terminal.kill"); got != 1 {
		t.Fatalf("reconcile mismatch terminal.kill count = %d", got)
	}
}

func TestPublishPendingGrantAndAccountRejectionContainsStartedTerminal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*testing.T, *readbackAuthorityFixture)
		want   string
	}{
		{name: "grant account revoked", mutate: func(t *testing.T, f *readbackAuthorityFixture) {
			writeAuthorityGrantPolicy(t, f.policy, "grant-1", "other-account")
		}, want: "launch refused: the current grant is not usable"},
		{name: "machine account differs", mutate: func(_ *testing.T, f *readbackAuthorityFixture) {
			f.host.launchAuthority = staticLaunchAuthority{account: "other-account"}
		}, want: "launch refused: current machine or account authority is unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newReadbackAuthorityFixture(t)
			tc.mutate(t, &fixture)
			err := fixture.host.publishPending(context.Background(), fixture.request, fixture.task, fixture.intent, 1700000000000)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("grant/account rejection error: %v", err)
			}
			if strings.Contains(err.Error(), "verified containment failed") || strings.Contains(err.Error(), "verified containment was unavailable") {
				t.Fatalf("grant/account containment was not clean: %v", err)
			}
			if got := fixture.core.methodCount("terminal.kill"); got != 1 {
				t.Fatalf("grant/account rejection terminal.kill count = %d", got)
			}
		})
	}
}

func TestPublishPendingCustodyRejectionContainsStartedTerminal(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-custody-containment-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	core := startSocketHCCore(t, dir)
	core.coreID = "mock-core"
	t.Setenv("HC_SOCKET", core.socket)
	t.Setenv("SUM_ACCOUNT_EVIDENCE", "mock-account")
	h, err := Open(filepath.Join(dir, "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.launchAuthority = staticLaunchAuthority{account: "mock-account"}
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Custody containment", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(dir, "checkout")
	if err = os.Mkdir(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	cwd, err = canonicalPath(cwd)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := h.store.BeginLaunch(ctx, "work", task.ID, store.LaunchSpec{Profile: "manual", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: cwd, OriginalHost: "mock-host", OriginalAccount: "mock-account", OriginalCoreID: "mock-core", OriginalCoreGeneration: 1, CommandIdentity: store.CommandDigest([]string{"grok"})})
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.RecordLaunch(ctx, intent.ID, store.LaunchRecord{Kind: "started", Address: "t1", Host: "mock-host", Workspace: cwd, Account: "mock-account", Pending: true}); err != nil {
		t.Fatal(err)
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	intent = task.Intents[0]
	core.seedTerminal(map[string]any{"name": intent.Name, "cwd": cwd, "argv": []string{"grok"}, "labels": map[string]any{"sum_task": strconv.FormatInt(task.ID, 10), "sum_attempt": strconv.FormatInt(intent.Ordinal, 10)}})
	req := protocol.Request{Space: "work", TaskID: task.ID, Profile: "manual", Harness: "grok", Argv: []string{"grok"}, AccountEvidence: []string{"mock-account"}, Parentage: "no_parent", Cwd: cwd}
	err = h.publishPending(ctx, req, task, intent, now)
	if err == nil || !strings.Contains(err.Error(), "launch refused: HC readback does not match the verified launch") {
		t.Fatalf("custody rejection error: %v", err)
	}
	if strings.Contains(err.Error(), "verified containment failed") || strings.Contains(err.Error(), "verified containment was unavailable") {
		t.Fatalf("custody containment was not clean: %v", err)
	}
	if got := core.methodCount("terminal.kill"); got != 1 {
		t.Fatalf("custody rejection terminal.kill count = %d", got)
	}
}

func TestPublishPendingReservationRejectionContainsStartedTerminal(t *testing.T) {
	h, req, _ := explicitActiveFixture(t, "commit", true)
	task, err := h.store.InspectTask(context.Background(), "work", req.TaskID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(task.Intents) != 1 || task.Selection == nil {
		t.Fatalf("reservation containment fixture: %+v", task)
	}
	intent := task.Intents[0]
	coreDir, err := os.MkdirTemp("/tmp", "sum-reservation-core-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(coreDir)
	core := startSocketHCCore(t, coreDir)
	configureSocketCore(core, "scripted-core", "t7")
	templateName := task.Selection.Template
	core.templateOverride = &templateName
	core.seedTerminal(map[string]any{"name": intent.Name, "cwd": intent.Cwd, "argv": []string{"grok"}, "labels": map[string]any{"sum_task": strconv.FormatInt(task.ID, 10), "sum_attempt": strconv.FormatInt(intent.Ordinal, 10)}})
	t.Setenv("HC_SOCKET", core.socket)
	h.SetLauncher(realLauncher{})
	h.launchAuthority = staticLaunchAuthority{core: hcclient.CoreIdentity{ID: "scripted-core", Generation: 1}, host: "local", account: "scripted-account"}
	err = h.publishPending(context.Background(), req, task, intent, 1)
	if err == nil || !strings.Contains(err.Error(), "launch refused") {
		t.Fatalf("reservation rejection error: %v", err)
	}
	if strings.Contains(err.Error(), "verified containment failed") || strings.Contains(err.Error(), "verified containment was unavailable") {
		t.Fatalf("reservation containment was not clean: %v", err)
	}
	if got := core.methodCount("terminal.kill"); got != 1 {
		t.Fatalf("reservation rejection terminal.kill count = %d", got)
	}
}

func TestRejectedStartedLaunchContainment(t *testing.T) {
	for _, tc := range []struct {
		name            string
		mutate          func(*socketHCCore)
		wantKill        int
		wantFailure     bool
		wantUnavailable bool
		wantStateLive   bool
		wantState       string
		mismatchCommand bool
	}{
		{name: "command mismatch is contained", wantKill: 1, mismatchCommand: true},
		{name: "kill failure is surfaced", mutate: func(core *socketHCCore) { core.failKills(1) }, wantKill: 1, wantFailure: true, wantStateLive: true, mismatchCommand: true},
		{name: "still live kill result is surfaced", mutate: func(core *socketHCCore) { core.killLeavesLive = true }, wantKill: 1, wantFailure: true, wantStateLive: true, mismatchCommand: true},
		{name: "unknown pre-kill state is a containment failure", mutate: func(core *socketHCCore) {
			core.setTerminalState("stopping", "")
		}, wantFailure: true, wantState: "stopping"},
		{name: "missing pre-kill state is a containment failure", mutate: func(core *socketHCCore) {
			core.stateOmit = true
		}, wantFailure: true, wantStateLive: true},
		{name: "empty pre-kill state is a containment failure", mutate: func(core *socketHCCore) {
			core.stateEmpty = true
		}, wantFailure: true, wantStateLive: true},
		{name: "finished matching terminal is a safe no-op", mutate: func(core *socketHCCore) {
			core.setTerminalState("finished", "")
		}, wantState: "finished"},
		{name: "wrong task label is not killed", mutate: func(core *socketHCCore) {
			core.labelsOverride = map[string]any{"sum_task": "999", "sum_attempt": "1"}
		}, wantUnavailable: true, wantStateLive: true},
		{name: "wrong generated name is not killed", mutate: func(core *socketHCCore) {
			wrong := "sum-bbbbbbbbbbbbbbbbbbbbbbbbbb"
			core.nameOverride = &wrong
		}, wantUnavailable: true, wantStateLive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "sum-containment-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			coreDir := filepath.Join(dir, "core")
			if err = os.Mkdir(coreDir, 0700); err != nil {
				t.Fatal(err)
			}
			core := startSocketHCCore(t, coreDir)
			configureSocketCore(core, "core-one", "t3")
			h := authorityTestHost(t, dir, core.socket, "work-account")
			req, task := prepareAuthorityLaunch(t, h, dir, nil)
			if tc.mismatchCommand {
				core.observedArgv = []string{"unapproved-worker"}
			}
			if tc.mutate != nil {
				tc.mutate(core)
			}
			_, err = h.launchWorker(context.Background(), req, 1700000000000, "")
			if err == nil || !strings.Contains(err.Error(), "launch refused: HC readback does not match the verified launch") {
				t.Fatalf("containment launch error: %v", err)
			}
			if tc.wantFailure && !strings.Contains(err.Error(), "verified containment failed") {
				t.Fatalf("containment failure was not surfaced separately: %v", err)
			}
			if !tc.wantFailure && strings.Contains(err.Error(), "verified containment failed") {
				t.Fatalf("successful or skipped containment reported a failure: %v", err)
			}
			if tc.wantUnavailable && !strings.Contains(err.Error(), "verified containment was unavailable") {
				t.Fatalf("identity mismatch was not surfaced as unavailable containment: %v", err)
			}
			if !tc.wantUnavailable && strings.Contains(err.Error(), "verified containment was unavailable") {
				t.Fatalf("available containment reported an identity mismatch: %v", err)
			}
			if got := core.methodCount("terminal.kill"); got != tc.wantKill {
				t.Fatalf("terminal.kill count = %d, want %d", got, tc.wantKill)
			}
			core.mu.Lock()
			state := core.state
			core.mu.Unlock()
			expectedState := tc.wantState
			if expectedState == "" {
				expectedState = "finished"
				if tc.wantStateLive {
					expectedState = "live"
				}
			}
			if state != expectedState {
				t.Fatalf("terminal state = %q, want %q", state, expectedState)
			}
			seen, inspectErr := h.store.InspectTask(context.Background(), "work", task.ID, 1700000000000)
			if inspectErr != nil {
				t.Fatal(inspectErr)
			}
			if len(seen.Intents) != 1 || seen.Intents[0].State != "ambiguous" || seen.Intents[0].Outcome != "rejected" || seen.Intents[0].Address != "t3" {
				t.Fatalf("rejected started launch state: %+v", seen.Intents)
			}
		})
	}
}

func TestReadWorkerReturnsPlainScreenTextForLiveAndFinishedTerminals(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-control-read-text-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	coreDir := filepath.Join(dir, "core")
	if err = os.Mkdir(coreDir, 0700); err != nil {
		t.Fatal(err)
	}
	core := startSocketHCCore(t, coreDir)
	configureSocketCore(core, "core-one", "t3")
	h := authorityTestHost(t, dir, core.socket, "work-account")
	req, task := prepareAuthorityLaunch(t, h, dir, nil)
	ctx := context.Background()
	const now int64 = 1700000000000
	if _, err = h.launchWorker(ctx, req, now, ""); err != nil {
		t.Fatalf("launch for plain read evidence: %v", err)
	}
	core.mu.Lock()
	core.screen = "live worker screen"
	core.mu.Unlock()
	_, screen, err := h.readWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now)
	if err != nil || screen != "live worker screen" {
		t.Fatalf("live readWorker screen=%q error=%v", screen, err)
	}
	core.mu.Lock()
	core.state = "finished"
	core.screen = "finished worker screen"
	core.mu.Unlock()
	_, screen, err = h.readWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now)
	if err != nil || screen != "finished worker screen" {
		t.Fatalf("finished readWorker screen=%q error=%v", screen, err)
	}
}

func TestAttachWorkerReturnsVerifiedSocketAndRefusesUnverifiedTargets(t *testing.T) {
	for _, tc := range []struct {
		name       string
		foreign    bool
		mutate     func(*socketHCCore, store.WorkTask, store.WorkIntent)
		wantSocket bool
	}{
		{name: "matching original core", wantSocket: true},
		{name: "foreign core reusing address", foreign: true},
		{name: "wrong task label", mutate: func(core *socketHCCore, task store.WorkTask, intent store.WorkIntent) {
			params := controlTerminalParams(task, intent)
			params["labels"].(map[string]any)["sum_task"] = "999"
			core.seedTerminal(params)
		}},
		{name: "wrong attempt label", mutate: func(core *socketHCCore, task store.WorkTask, intent store.WorkIntent) {
			params := controlTerminalParams(task, intent)
			params["labels"].(map[string]any)["sum_attempt"] = "999"
			core.seedTerminal(params)
		}},
		{name: "wrong terminal name", mutate: func(core *socketHCCore, task store.WorkTask, intent store.WorkIntent) {
			params := controlTerminalParams(task, intent)
			params["name"] = "sum-bbbbbbbbbbbbbbbbbbbbbbbbbb"
			core.seedTerminal(params)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "sum-control-attach-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			coreDir1 := filepath.Join(dir, "core-one")
			coreDir2 := filepath.Join(dir, "core-two")
			for _, path := range []string{coreDir1, coreDir2} {
				if err = os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			core1 := startSocketHCCore(t, coreDir1)
			core2 := startSocketHCCore(t, coreDir2)
			configureSocketCore(core1, "core-one", "t3")
			configureSocketCore(core2, "core-two", "t3")
			h := authorityTestHost(t, dir, core1.socket, "work-account")
			req, task := prepareAuthorityLaunch(t, h, dir, nil)
			ctx := context.Background()
			const now int64 = 1700000000000
			task, err = h.launchWorker(ctx, req, now, "")
			if err != nil {
				t.Fatalf("launch for attach verification: %v", err)
			}
			intent := task.Intents[0]
			if tc.mutate != nil {
				tc.mutate(core1, task, intent)
			}
			if tc.foreign {
				params := controlTerminalParams(task, intent)
				params["name"] = "sum-bbbbbbbbbbbbbbbbbbbbbbbbbb"
				core2.seedTerminal(params)
				t.Setenv("HC_SOCKET", core2.socket)
			}
			response := h.handleTask(protocol.Request{Version: protocol.Version, Command: "attach-worker", Space: "work", TaskID: task.ID})
			if tc.wantSocket {
				wantSocket := independentCanonicalSocket(t, core1.socket)
				if response.Error != "" || response.Attach != intent.Name || response.AttachSocket != wantSocket {
					t.Fatalf("attach response: %+v socket %q", response, wantSocket)
				}
				return
			}
			if response.Error == "" || response.Attach != "" || response.AttachSocket != "" {
				t.Fatalf("unverified attach response: %+v", response)
			}
			if tc.foreign && (core2.methodCount("terminal.get") != 0 || core2.methodCount("terminal.read") != 0) {
				t.Fatalf("foreign core received terminal traffic get=%d read=%d", core2.methodCount("terminal.get"), core2.methodCount("terminal.read"))
			}
		})
	}
}

func TestAttachWorkerReturnsCanonicalSocketForRelativeHCOverride(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-control-relative-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	coreDir := filepath.Join(dir, "core")
	if err = os.Mkdir(coreDir, 0700); err != nil {
		t.Fatal(err)
	}
	core := startSocketHCCore(t, coreDir)
	configureSocketCore(core, "core-one", "t3")
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(cwd, core.socket)
	if err != nil || filepath.IsAbs(relative) {
		t.Fatalf("relative socket fixture %q error %v", relative, err)
	}
	h := authorityTestHost(t, dir, relative, "work-account")
	req, task := prepareAuthorityLaunch(t, h, dir, nil)
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err = h.launchWorker(ctx, req, now, "")
	if err != nil {
		t.Fatalf("launch for relative attach socket: %v", err)
	}
	response := h.handleTask(protocol.Request{Version: protocol.Version, Command: "attach-worker", Space: "work", TaskID: task.ID})
	wantSocket := independentCanonicalSocket(t, core.socket)
	if response.Error != "" || response.Attach != task.Intents[0].Name || response.AttachSocket != wantSocket || !filepath.IsAbs(response.AttachSocket) {
		t.Fatalf("relative socket attach response: %+v want %q", response, wantSocket)
	}
}

func TestAttachWorkerKeepsTheVerifiedSocketWhenResolutionChanges(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-control-resolution-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	coreDir1 := filepath.Join(dir, "core-one")
	coreDir2 := filepath.Join(dir, "core-two")
	for _, path := range []string{coreDir1, coreDir2} {
		if err = os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	core1 := startSocketHCCore(t, coreDir1)
	core2 := startSocketHCCore(t, coreDir2)
	configureSocketCore(core1, "core-one", "t3")
	configureSocketCore(core2, "core-two", "t3")
	h := authorityTestHost(t, dir, core1.socket, "work-account")
	req, task := prepareAuthorityLaunch(t, h, dir, nil)
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err = h.launchWorker(ctx, req, now, "")
	if err != nil {
		t.Fatalf("launch for attach resolution change: %v", err)
	}
	core1.delayGet = make(chan struct{})
	baseline := core1.methodCount("terminal.get")
	type attachResult struct {
		response protocol.Response
	}
	resultCh := make(chan attachResult, 1)
	go func() {
		resultCh <- attachResult{response: h.handleTask(protocol.Request{Version: protocol.Version, Command: "attach-worker", Space: "work", TaskID: task.ID})}
	}()
	for deadline := time.Now().Add(time.Second); core1.methodCount("terminal.get") == baseline; {
		if !time.Now().Before(deadline) {
			t.Fatal("attach did not start its delayed terminal.get")
		}
		time.Sleep(time.Millisecond)
	}
	t.Setenv("HC_SOCKET", core2.socket)
	close(core1.delayGet)
	var result attachResult
	select {
	case result = <-resultCh:
	case <-time.After(time.Second):
		t.Fatal("attach did not return after delayed readback")
	}
	wantSocket := independentCanonicalSocket(t, core1.socket)
	if result.response.Error != "" || result.response.Attach != task.Intents[0].Name || result.response.AttachSocket != wantSocket {
		t.Fatalf("resolution-change attach response: %+v want socket %q", result.response, wantSocket)
	}
	if core2.methodCount("terminal.get") != 0 || core2.methodCount("terminal.read") != 0 {
		t.Fatalf("changed endpoint received terminal traffic get=%d read=%d", core2.methodCount("terminal.get"), core2.methodCount("terminal.read"))
	}
}

func TestAttachWorkerReadbackTimeoutAndCloseCancellation(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-control-hung-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	coreDir := filepath.Join(dir, "core")
	if err = os.Mkdir(coreDir, 0700); err != nil {
		t.Fatal(err)
	}
	core := startSocketHCCore(t, coreDir)
	configureSocketCore(core, "core-one", "t3")
	h := authorityTestHost(t, dir, core.socket, "work-account")
	h.attachReadbackTimeout = 50 * time.Millisecond
	req, task := prepareAuthorityLaunch(t, h, dir, nil)
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err = h.launchWorker(ctx, req, now, "")
	if err != nil {
		t.Fatalf("launch for hung attach readback: %v", err)
	}
	core.mu.Lock()
	core.hangGet = true
	core.mu.Unlock()
	getsBeforeDirectAttach := core.methodCount("terminal.get")
	started := time.Now()
	response := h.handleTask(protocol.Request{Version: protocol.Version, Command: "attach-worker", Space: "work", TaskID: task.ID})
	if response.Error == "" || response.Attach != "" || response.AttachSocket != "" {
		t.Fatalf("hung attach response: %+v", response)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("hung attach readback did not time out promptly: %s", elapsed)
	}
	for deadline := time.Now().Add(time.Second); core.methodCount("terminal.get") <= getsBeforeDirectAttach; {
		if !time.Now().Before(deadline) {
			t.Fatal("hung core did not receive the direct attach terminal.get")
		}
		time.Sleep(time.Millisecond)
	}
	h.attachReadbackTimeout = time.Minute
	serveDone := make(chan error, 1)
	go func() { serveDone <- h.Serve() }()
	type callResult struct {
		response protocol.Response
		err      error
	}
	resultCh := make(chan callResult, 1)
	getsBeforeServedAttach := core.methodCount("terminal.get")
	go func() {
		response, callErr := protocol.Call(context.Background(), filepath.Join(dir, "runtime", "host.sock"), protocol.Request{Version: protocol.Version, Command: "attach-worker", Space: "work", TaskID: task.ID})
		resultCh <- callResult{response: response, err: callErr}
	}()
	for deadline := time.Now().Add(time.Second); core.methodCount("terminal.get") <= getsBeforeServedAttach; {
		if !time.Now().Before(deadline) {
			t.Fatal("hung core did not receive the shutdown terminal.get")
		}
		time.Sleep(time.Millisecond)
	}
	closeStarted := time.Now()
	if err = h.Close(); err != nil {
		t.Fatalf("host close with hung attach readback: %v", err)
	}
	if elapsed := time.Since(closeStarted); elapsed > 2*time.Second {
		t.Fatalf("host close wedged on hung attach readback: %s", elapsed)
	}
	select {
	case serveErr := <-serveDone:
		if serveErr != nil {
			t.Fatalf("serve after close: %v", serveErr)
		}
	case <-time.After(time.Second):
		t.Fatal("host serve did not return after close")
	}
	select {
	case result := <-resultCh:
		if result.err == nil {
			t.Fatalf("shutdown-canceled attach unexpectedly succeeded: %+v", result.response)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown-canceled attach client did not return")
	}
}

func TestAttachWorkerRefusesMissingCoreBinding(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-control-attach-unbound-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	coreDir := filepath.Join(dir, "core")
	if err = os.Mkdir(coreDir, 0700); err != nil {
		t.Fatal(err)
	}
	core := startSocketHCCore(t, coreDir)
	configureSocketCore(core, "core-one", "t3")
	h := authorityTestHost(t, dir, core.socket, "work-account")
	req, task := prepareAuthorityLaunch(t, h, dir, nil)
	machine, err := localMachineIdentity()
	if err != nil {
		t.Fatal(err)
	}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task.ID, store.LaunchSpec{Profile: "manual", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: req.Cwd, OriginalHost: machine, OriginalAccount: "work-account"})
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t3", Host: machine, Workspace: req.Cwd, Account: "work-account"}); err != nil {
		t.Fatal(err)
	}
	response := h.handleTask(protocol.Request{Version: protocol.Version, Command: "attach-worker", Space: "work", TaskID: task.ID})
	if response.Error == "" || !strings.Contains(response.Error, "original core binding") || response.Attach != "" || response.AttachSocket != "" {
		t.Fatalf("unbound attach response: %+v", response)
	}
	if core.helloCount != 0 {
		t.Fatalf("unbound attach contacted a core %d times", core.helloCount)
	}
}
