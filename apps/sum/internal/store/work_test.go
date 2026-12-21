package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestApprovedTaskOperationsKeepFactsSeparate(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	now := int64(1_700_000_000_000)
	queued, err := s.CreateTask(ctx, "work", "create-1", "Ship the board", "when-ready", now)
	if err != nil {
		t.Fatal(err)
	}
	if queued.Lifecycle != "open" || queued.Group != GroupQueued {
		t.Fatalf("queued task: %+v", queued)
	}
	backlog, err := s.CreateTask(ctx, "work", "create-2", "Wait for a word", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	if backlog.Group != GroupBacklog {
		t.Fatalf("backlog group: %s", backlog.Group)
	}
	if _, err = queueStoreTaskForTest(s, ctx, "work", queued.ID, now); err != ErrAlreadyQueued {
		t.Fatalf("queue of queued task: %v", err)
	}
	moved, err := queueStoreTaskForTest(s, ctx, "work", backlog.ID, now)
	if err != nil || moved.StartPolicy != "when-ready" || moved.Group != GroupQueued {
		t.Fatalf("queue: %+v %v", moved, err)
	}
	startedQueued, err := startStoreTaskForTest(s, ctx, "work", moved.ID, now)
	if err != nil || startedQueued.Lifecycle != "active" || startedQueued.Activity != "starting" {
		t.Fatalf("start of queued task: %+v %v", startedQueued, err)
	}
	held, err := s.CreateTask(ctx, "work", "create-3", "Held", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	held, err = s.AddHold(ctx, "work", held.ID, now, "needs a decision")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = startStoreTaskForTest(s, ctx, "work", held.ID, now); err != ErrHeld {
		t.Fatalf("held start: %v", err)
	}
	if held.Group != GroupBacklog || held.Lifecycle != "open" {
		t.Fatalf("hold changed lifecycle: %+v", held)
	}
	blocked, err := s.CreateTask(ctx, "work", "create-4", "Blocked", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddDependency(ctx, "work", blocked.ID, queued.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err = startStoreTaskForTest(s, ctx, "work", blocked.ID, now); err != ErrBlocked {
		t.Fatalf("blocked start: %v", err)
	}
	fresh, err := s.CreateTask(ctx, "work", "create-5", "Start me", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	started, err := startStoreTaskForTest(s, ctx, "work", fresh.ID, now+1)
	if err != nil {
		t.Fatal(err)
	}
	if started.Lifecycle != "active" || started.Activity != "starting" || started.Group != GroupQueued {
		t.Fatalf("starting task is not queued: %+v", started)
	}
	spec := LaunchSpec{Profile: "codex-astra-62-med-fast", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: "/tmp/work"}
	intent, err := s.BeginLaunch(ctx, "work", started.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordLaunch(ctx, intent.ID, LaunchRecord{Kind: "started", Address: "t7"}); err != nil {
		t.Fatal(err)
	}
	reported, err := s.RecordTurn(ctx, "work", started.ID, intent.ID, now+2, "turn-1", "report", "turn finished", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if reported.Lifecycle != "active" || reported.Activity != "idle" || reported.Group != GroupWorking {
		t.Fatalf("turn closed the task: %+v", reported)
	}
	if len(reported.Reports) != 1 || reported.Reports[0].Content != "turn finished" {
		t.Fatalf("report provenance: %+v", reported.Reports)
	}
	if _, err = closeStoreTaskForTest(s, ctx, "work", started.ID, now+3, "report accepted", "lead"); err != ErrWriterClaimed {
		t.Fatalf("close with a live writer: %v", err)
	}
	if err = s.ApplyStatus(ctx, intent.ID, true, "idle", true); err != nil {
		t.Fatal(err)
	}
	if _, err = closeStoreTaskForTest(s, ctx, "work", started.ID, now+3, "", "lead"); err != ErrCloseEvidence {
		t.Fatalf("empty close: %v", err)
	}
	closed, err := closeStoreTaskForTest(s, ctx, "work", started.ID, now+3, "report accepted", "lead")
	if err != nil {
		t.Fatal(err)
	}
	if closed.Lifecycle != "done" || closed.Group != GroupDone || closed.ClosureEvidence != "report accepted" {
		t.Fatalf("close: %+v", closed)
	}
	again, err := closeStoreTaskForTest(s, ctx, "work", started.ID, now+4, "report accepted", "lead")
	if err != nil || again.ClosedAt != closed.ClosedAt {
		t.Fatalf("repeat close: %+v %v", again, err)
	}
	if _, err = closeStoreTaskForTest(s, ctx, "work", started.ID, now+5, "other evidence", "lead"); err != ErrConflict {
		t.Fatalf("conflicting close: %v", err)
	}
	linked, err := s.LinkFactory(ctx, "work", queued.ID, now, "owner/name", 432)
	if err != nil || linked.FactoryIssue != 432 || linked.Lifecycle != "open" {
		t.Fatalf("factory link: %+v %v", linked, err)
	}
	var statusColumn int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('work_tasks') WHERE name='factory_status' OR name='group'`).Scan(&statusColumn); err != nil {
		t.Fatal(err)
	}
	if statusColumn != 0 {
		t.Fatal("display group or factory status is stored")
	}
}

func TestApprovedParkResumeAndDecision(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Park me", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(s, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	parked, err := parkStoreTaskForTest(s, ctx, "work", task.ID, now+1)
	if err != nil || !parked.Parked || parked.Group != GroupBacklog || parked.Lifecycle != "active" {
		t.Fatalf("park: %+v %v", parked, err)
	}
	resumed, err := resumeStoreTaskForTest(s, ctx, "work", task.ID, now+2)
	if err != nil || resumed.Parked || resumed.Activity != "starting" {
		t.Fatalf("resume: %+v %v", resumed, err)
	}
	asking, err := s.OpenDecision(ctx, "work", task.ID, now+3, "Continue?")
	if err != nil || asking.Group != GroupWaiting || asking.Lifecycle != "active" {
		t.Fatalf("decision group: %+v %v", asking, err)
	}
	settled, err := s.SettleDecision(ctx, "work", task.ID, asking.Decisions[0].ID, asking.Decisions[0].Revision, now+4, "yes")
	if err != nil || settled.Group == GroupWaiting || settled.Decisions[0].State != "settled" {
		t.Fatalf("settle: %+v %v", settled, err)
	}
}

func TestApprovedCancelDropsAnOpenTaskAndRejectsACycle(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	now := int64(1_700_000_000_000)
	first, err := s.CreateTask(ctx, "work", "a", "A", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.CreateTask(ctx, "work", "b", "B", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddDependency(ctx, "work", second.ID, first.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddDependency(ctx, "work", first.ID, second.ID, now); err == nil {
		t.Fatal("dependency cycle was accepted")
	}
	third, err := s.CreateTask(ctx, "work", "c", "C", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	active, err := startStoreTaskForTest(s, ctx, "work", third.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := s.BeginLaunch(ctx, "work", active.ID, LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = dropStoreTaskForTest(s, ctx, "work", active.ID, now); !errors.Is(err, ErrUnresolvedLaunch) {
		t.Fatalf("drop during dispatch: %v", err)
	}
	if err = s.RecordLaunch(ctx, intent.ID, LaunchRecord{Kind: "nonstart"}); err != nil {
		t.Fatal(err)
	}
	dropped, err := dropStoreTaskForTest(s, ctx, "work", first.ID, now)
	if err != nil || dropped.Lifecycle != "dropped" || dropped.Group != GroupHistory {
		t.Fatalf("drop: %+v %v", dropped, err)
	}
}

func TestApprovedCancelLeavesTheTaskOpen(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Cancel me", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(s, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := s.InterruptTask(ctx, "work", task.ID, now+1)
	if err != nil {
		t.Fatal(err)
	}
	if cancelled.Lifecycle != "active" || cancelled.Activity != "interrupted" || cancelled.Group != GroupWorking {
		t.Fatalf("cancel closed or regrouped the task: %+v", cancelled)
	}
}

func TestApprovedVersion1DatabaseGainsWorkTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(initialSchema); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var version int
	if err = s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if int64(version) != SchemaVersion {
		t.Fatalf("version %d", version)
	}
	var selections int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='work_selections'`).Scan(&selections); err != nil {
		t.Fatal(err)
	}
	if selections != 1 {
		t.Fatal("version 1 database did not gain selections")
	}
	if _, err = s.CreateTask(context.Background(), "work", "create", "Migrated", "on-request", 1); err != nil {
		t.Fatal(err)
	}
}

func openWork(t *testing.T) *Store {
	t.Helper()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
