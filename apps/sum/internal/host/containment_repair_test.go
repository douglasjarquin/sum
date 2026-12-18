package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/hcclient"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func containedSocketLaunchFixture(t *testing.T) (*socketHCCore, *Host, protocol.Request, store.WorkTask) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sum-start-containment-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	coreDir := filepath.Join(dir, "core")
	if err = os.Mkdir(coreDir, 0700); err != nil {
		t.Fatal(err)
	}
	core := startSocketHCCore(t, coreDir)
	configureSocketCore(core, "core-one", "t3")
	h := authorityTestHost(t, dir, core.socket, "work-account")
	machine, err := localMachineIdentity()
	if err != nil {
		t.Fatal(err)
	}
	h.launchAuthority = staticLaunchAuthority{core: hcclient.CoreIdentity{ID: "core-one", Generation: 1}, host: machine, account: "work-account"}
	req, task := prepareAuthorityLaunch(t, h, dir, nil)
	return core, h, req, task
}

func hostDBExec(t *testing.T, h *Host, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(h.runtimeDir, "state.sqlite")+"?_pragma=busy_timeout%3d1000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(query, args...); err != nil {
		t.Fatalf("host database mutation: %v", err)
	}
}

func installLiveTerminalList(t *testing.T, task store.WorkTask, intent store.WorkIntent, address, host string) {
	t.Helper()
	row, err := json.Marshal([]map[string]any{{
		"address": address, "name": intent.Name, "host": host, "state": "live",
		"labels": map[string]string{"sum_task": strconv.FormatInt(task.ID, 10), "sum_attempt": strconv.FormatInt(intent.Ordinal, 10)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	installHCListOutput(t, string(row))
}

func assertCleanContainmentKill(t *testing.T, core *socketHCCore, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("the abandoned started worker was not rejected")
	}
	if strings.Contains(err.Error(), "verified containment failed") || strings.Contains(err.Error(), "verified containment was unavailable") {
		t.Fatalf("successful containment was reported as uncertain: %v", err)
	}
	if got := core.methodCount("terminal.kill"); got != 1 {
		t.Fatalf("terminal.kill count = %d", got)
	}
	core.mu.Lock()
	state := core.state
	core.mu.Unlock()
	if state != "finished" {
		t.Fatalf("started worker was not contained: state %q", state)
	}
}

func holdHostDBWriteLock(h *Host, taskID int64) (func(), error) {
	db, err := sql.Open("sqlite", filepath.Join(h.runtimeDir, "state.sqlite"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	tx, err := db.Begin()
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err = tx.Exec(`UPDATE work_tasks SET revision=revision WHERE id=?`, taskID); err != nil {
		_ = tx.Rollback()
		_ = db.Close()
		return nil, err
	}
	return func() {
		_ = tx.Rollback()
		_ = db.Close()
	}, nil
}

func TestStartedLaunchRecordCommitFailureContainsStartedWorker(t *testing.T) {
	core, h, req, task := containedSocketLaunchFixture(t)
	lockReady := make(chan error, 1)
	var releaseLock func()
	var lockOnce sync.Once
	core.beforeGetResponse = func() {
		lockOnce.Do(func() {
			release, err := holdHostDBWriteLock(h, task.ID)
			releaseLock = release
			lockReady <- err
		})
	}
	_, err := h.launchWorker(context.Background(), req, 1700000000000, "")
	if lockErr := <-lockReady; lockErr != nil {
		t.Fatalf("record commit lock injection: %v", lockErr)
	}
	if releaseLock == nil {
		t.Fatal("record commit lock injection did not install a release")
	}
	defer releaseLock()
	assertCleanContainmentKill(t, core, err)
	if !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("record commit failure was not preserved: %v", err)
	}
}

func TestStartedLaunchPostRecordCancellationContainsStartedWorker(t *testing.T) {
	core, h, req, task := containedSocketLaunchFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	h.afterLaunchRecordForTest = cancel
	_, err := h.launchWorker(ctx, req, 1700000000000, "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("post-record cancellation error: %v", err)
	}
	assertCleanContainmentKill(t, core, err)
	seen, inspectErr := h.store.InspectTask(context.Background(), "work", task.ID, 1700000000000)
	if inspectErr != nil {
		t.Fatal(inspectErr)
	}
	if len(seen.Intents) != 1 || seen.Intents[0].State != "started" || seen.Intents[0].Outcome != "pending" {
		t.Fatalf("post-record cancellation did not commit the started record first: %+v", seen.Intents)
	}
}

func launchWorkerAsHostClient(h *Host, req protocol.Request, now int64) (store.WorkTask, error) {
	h.clients.Add(1)
	defer h.clients.Done()
	return h.launchWorker(h.requestContext(), req, now, "")
}

func TestHostCloseCancellationDoesNotPreventStartedWorkerContainment(t *testing.T) {
	core, h, req, _ := containedSocketLaunchFixture(t)
	shutdownCanceled := make(chan struct{})
	go func() {
		<-h.shutdownCtx.Done()
		close(shutdownCanceled)
	}()
	core.delayGet = shutdownCanceled
	closed := make(chan error, 1)
	core.afterRunClose = func() { go func() { closed <- h.Close() }() }
	_, err := launchWorkerAsHostClient(h, req, 1700000000000)
	assertCleanContainmentKill(t, core, err)
	select {
	case closeErr := <-closed:
		if closeErr != nil {
			t.Fatalf("host close during containment: %v", closeErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("host close was not triggered after terminal.run")
	}
}

func seedExplicitSocketTerminal(core *socketHCCore, task store.WorkTask, intent store.WorkIntent) {
	params := controlTerminalParams(task, intent)
	params["argv"] = []string{"grok"}
	core.seedTerminal(params)
}

func explicitSocketRecoveryFixture(t *testing.T, state, outcome string) (*Host, protocol.Request, store.WorkTask, store.WorkIntent, *socketHCCore) {
	t.Helper()
	h, req, _ := explicitActiveFixture(t, "commit", false)
	task, err := h.store.InspectTask(context.Background(), "work", req.TaskID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(task.Intents) != 1 || task.Selection == nil {
		t.Fatalf("recovery fixture: %+v", task)
	}
	intent := task.Intents[0]
	coreDir, err := os.MkdirTemp("/tmp", "sum-recovery-core-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(coreDir) })
	core := startSocketHCCore(t, coreDir)
	configureSocketCore(core, "scripted-core", "t7")
	seedExplicitSocketTerminal(core, task, intent)
	t.Setenv("HC_SOCKET", core.socket)
	h.SetLauncher(realLauncher{})
	h.launchAuthority = staticLaunchAuthority{core: hcclient.CoreIdentity{ID: "scripted-core", Generation: 1}, host: "local", account: "scripted-account"}
	if state != "" || outcome != "" {
		hostDBExec(t, h, `UPDATE work_intents SET state=?, outcome=? WHERE id=?`, state, outcome, intent.ID)
		intent.State = state
		intent.Outcome = outcome
	}
	installLiveTerminalList(t, task, intent, "t7", "local")
	return h, req, task, intent, core
}

func TestInspectionErrorsContainStartedLiveRecoveryAndPublication(t *testing.T) {
	mutations := []struct {
		name   string
		mutate func(*testing.T, *Host, store.WorkTask)
		want   string
	}{
		{name: "reservation receipt", mutate: func(t *testing.T, h *Host, task store.WorkTask) {
			t.Helper()
			hostDBExec(t, h, `UPDATE work_selections SET reservation_id='', reservation_state='' WHERE id=?`, task.Selection.ID)
		}, want: "reserved receipt is not still reserved"},
		{name: "inspection bind", mutate: func(t *testing.T, h *Host, task store.WorkTask) {
			t.Helper()
			hostDBExec(t, h, `UPDATE work_selections SET launch_json=? WHERE id=?`, `{"harness":"grok"}`, task.Selection.ID)
		}, want: "argv does not match the verified launch"},
	}
	paths := []struct {
		name    string
		state   string
		outcome string
		invoke  func(*Host, protocol.Request, store.WorkTask, store.WorkIntent) error
	}{
		{name: "publish pending", invoke: func(h *Host, req protocol.Request, task store.WorkTask, intent store.WorkIntent) error {
			return h.publishPending(context.Background(), req, task, intent, 1)
		}},
		{name: "matched live recovery", state: "ambiguous", outcome: "list-empty", invoke: func(h *Host, req protocol.Request, task store.WorkTask, intent store.WorkIntent) error {
			_, err := h.reconcileWorker(context.Background(), req, 1)
			return err
		}},
		{name: "started live recovery", state: "started", outcome: "started", invoke: func(h *Host, req protocol.Request, task store.WorkTask, intent store.WorkIntent) error {
			_, err := h.reconcileWorker(context.Background(), req, 1)
			return err
		}},
	}
	for _, path := range paths {
		for _, mutation := range mutations {
			t.Run(path.name+"/"+mutation.name, func(t *testing.T) {
				h, req, task, intent, core := explicitSocketRecoveryFixture(t, path.state, path.outcome)
				mutation.mutate(t, h, task)
				err := path.invoke(h, req, task, intent)
				assertCleanContainmentKill(t, core, err)
				if !strings.Contains(err.Error(), mutation.want) {
					t.Fatalf("inspection failure %q was not preserved: %v", mutation.want, err)
				}
			})
		}
	}
}

func TestMatchedLiveRecordCommitFailureContainsStartedWorker(t *testing.T) {
	core, h, req, task := containedSocketLaunchFixture(t)
	ctx := context.Background()
	const now int64 = 1700000000000
	machine, err := localMachineIdentity()
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(filepath.Dir(req.Cwd), "recovery-checkout")
	if err = os.Mkdir(checkout, 0700); err != nil {
		t.Fatal(err)
	}
	checkout, err = canonicalPath(checkout)
	if err != nil {
		t.Fatal(err)
	}
	h.SetHelper(filepath.Join(filepath.Dir(req.Cwd), "missing-helper"), "", "")
	intent, err := h.store.BeginLaunch(ctx, "work", task.ID, store.LaunchSpec{Profile: "manual", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: checkout, OriginalHost: machine, OriginalAccount: "work-account", OriginalCoreID: "core-one", OriginalCoreGeneration: 1, CommandIdentity: store.CommandDigest([]string{"grok"})})
	if err != nil {
		t.Fatal(err)
	}
	hostDBExec(t, h, `UPDATE work_intents SET state='ambiguous', outcome='list-empty' WHERE id=?`, intent.ID)
	hostDBExec(t, h, `INSERT INTO work_intents(task_id,ordinal,profile,harness,argv_json,parentage,cwd,state,outcome,name) VALUES(?,99,'manual','grok','[]','no_parent',?,'reconciled_lost','finished','sum-finisheddeaddeaddeaddead')`, task.ID, checkout)
	hostDBExec(t, h, `INSERT INTO work_writers(task_id,intent_id,address,claimed) SELECT ?, id, 't-dead', 1 FROM work_intents WHERE task_id=? AND ordinal=99`, task.ID, task.ID)
	core.seedTerminal(map[string]any{"name": intent.Name, "cwd": checkout, "argv": []string{"grok"}, "labels": map[string]any{"sum_task": strconv.FormatInt(task.ID, 10), "sum_attempt": strconv.FormatInt(intent.Ordinal, 10)}})
	installLiveTerminalList(t, task, intent, "t3", machine)
	recoveryReq := protocol.Request{Space: "work", TaskID: task.ID, Cwd: checkout}
	_, err = h.reconcileWorker(ctx, recoveryReq, now)
	assertCleanContainmentKill(t, core, err)
	if !strings.Contains(err.Error(), "settle the claimed writer first") {
		t.Fatalf("record commit failure was not preserved: %v", err)
	}
}
