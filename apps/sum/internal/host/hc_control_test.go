package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func configureSocketCore(core *socketHCCore, id, address string) {
	core.mu.Lock()
	defer core.mu.Unlock()
	core.coreID = id
	core.address = address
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
			screen, err := launcher.Read(context.Background(), "t3")
			if err == nil && screen == "" {
				return errors.New("read returned no observation")
			}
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
	task, err = h.launchWorker(ctx, req, now)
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
	if _, screen, err := h.readWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID}, now); err != nil || screen == "" {
		t.Fatalf("verified read screen=%q error=%v", screen, err)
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
	task, err = h.launchWorker(ctx, req, now)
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
			task, err = h.launchWorker(ctx, req, now)
			if err != nil {
				t.Fatalf("launch for attach verification: %v", err)
			}
			intent := task.Intents[0]
			if tc.mutate != nil {
				tc.mutate(core1, task, intent)
			}
			if tc.foreign {
				t.Setenv("HC_SOCKET", core2.socket)
			}
			response := h.handleTask(protocol.Request{Version: protocol.Version, Command: "attach-worker", Space: "work", TaskID: task.ID})
			if tc.wantSocket {
				if response.Error != "" || response.Attach != "t3" || response.AttachSocket != core1.socket {
					t.Fatalf("attach response: %+v socket %q", response, core1.socket)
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
