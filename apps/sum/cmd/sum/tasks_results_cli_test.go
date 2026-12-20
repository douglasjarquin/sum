package main

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func startCLIHost(t *testing.T, runtimeDir string) (*host.Host, chan error) {
	t.Helper()
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	h, err := host.Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	if err = waitForHost(filepath.Join(runtimeDir, "host.sock"), 2*time.Second); err != nil {
		t.Fatal(err)
	}
	return h, done
}

func TestTasksAndResultsCLIProduceAttemptBoundReportsAndResults(t *testing.T) {
	state, err := os.MkdirTemp("/tmp", "sum-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(state) })
	t.Setenv("SUM_STATE_DIR", state)
	runtimeDir := filepath.Join(state, "sum", "runtime")
	h, done := startCLIHost(t, runtimeDir)
	defer func() { h.Close(); <-done }()
	ctx := context.Background()
	socket := filepath.Join(runtimeDir, "host.sock")
	created, err := protocol.Call(ctx, socket, protocol.Request{Command: "create-task", Space: "work", RequestID: "cli-task-create-test", Text: "CLI result producer", Policy: "on-request"})
	if err != nil || created.Task == nil {
		t.Fatalf("create: %+v %v", created, err)
	}
	started, err := protocol.Call(ctx, socket, protocol.Request{Command: "start-task", Space: "work", TaskID: created.Task.ID, RequestID: "cli-task-start-test", ExpectedRevision: created.Task.Revision})
	if err != nil || started.Task == nil {
		t.Fatalf("start: %+v %v", started, err)
	}
	cwd := t.TempDir()
	db, err := store.Open(filepath.Join(runtimeDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	intent, err := db.BeginLaunch(ctx, "work", created.Task.ID, store.LaunchSpec{Profile: "codex-cli", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.RecordLaunch(ctx, intent.ID, store.LaunchRecord{Kind: "started", Address: "cli-worker", Host: "local", Workspace: cwd, Pending: true}); err != nil {
		t.Fatal(err)
	}
	if err = db.PublishWriter(ctx, intent.ID); err != nil {
		t.Fatal(err)
	}
	harness := newCLIHarness(t)
	harness.run("tasks", "record-turn", "--request-id", "cli-turn-1", fmt.Sprint(created.Task.ID), fmt.Sprint(intent.ID), "report", "--text", "turn completed")
	if !strings.Contains(harness.out.String(), "task "+fmt.Sprint(created.Task.ID)) {
		t.Fatalf("record-turn output: %s", harness.out.String())
	}
	harness.out.Reset()
	harness.run("tasks", "link-factory", fmt.Sprint(created.Task.ID), "douglasjarquin/sum", "430")
	inspected, err := protocol.Call(ctx, socket, protocol.Request{Command: "inspect-task", Space: "work", TaskID: created.Task.ID})
	if err != nil || inspected.Task == nil || inspected.Task.FactoryRepo != "douglasjarquin/sum" || inspected.Task.FactoryIssue != 430 {
		t.Fatalf("factory link was not recorded: %+v %v", inspected, err)
	}
	input := store.ResultInput{Kind: "markdown", Content: "# CLI worker report\nverified", Origin: "worker:cli-worker", EvidenceClass: "checked_evidence", TaskID: created.Task.ID, WorkIntentID: intent.ID, Checks: []store.ResultCheck{{Name: "cli", Status: "pass", Command: "sum results add", Summary: "accepted"}}}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	harness.out.Reset()
	harness.in.Reset()
	harness.in.Write(raw)
	harness.run("results", "add", "--request-id", "cli-result-1", "--input-stdin", "--json")
	if !strings.Contains(harness.out.String(), `"work_intent_id": `+fmt.Sprint(intent.ID)) && !strings.Contains(harness.out.String(), `"work_intent_id":`+fmt.Sprint(intent.ID)) {
		t.Fatalf("result add JSON did not bind the worker intent: %s", harness.out.String())
	}
	listed, err := protocol.Call(ctx, socket, protocol.Request{Command: "list-results", Space: "work"})
	if err != nil || len(listed.Results) != 1 || listed.Results[0].WorkIntentID != intent.ID || listed.Results[0].TaskID != created.Task.ID {
		t.Fatalf("stored result: %+v %v", listed, err)
	}
	harness.out.Reset()
	harness.run("results", "inspect", fmt.Sprint(listed.Results[0].ID))
	if !strings.Contains(harness.out.String(), "CLI worker report") {
		t.Fatalf("result inspect output: %s", harness.out.String())
	}
	harness.out.Reset()
	harness.run("results", "export", fmt.Sprint(listed.Results[0].ID), "--json")
	if !strings.Contains(harness.out.String(), "CLI worker report") {
		t.Fatalf("result export JSON: %s", harness.out.String())
	}
	harness.out.Reset()
	harness.in.Reset()
	harness.in.Write(raw)
	harness.run("results", "add", "--request-id", "cli-result-1", "--input-stdin", "--json")
	if strings.Contains(harness.out.String(), "error") {
		t.Fatalf("exact result retry was not idempotent: %s", harness.out.String())
	}
	again, err := protocol.Call(ctx, socket, protocol.Request{Command: "list-results", Space: "work"})
	if err != nil || len(again.Results) != 1 {
		t.Fatalf("result retry duplicated rows: %+v %v", again, err)
	}
}

func TestTaskLifecycleCLIRequiresDisplayedRevisionBeforeContactingHost(t *testing.T) {
	state := t.TempDir()
	t.Setenv("SUM_STATE_DIR", state)
	for _, args := range [][]string{
		{"tasks", "start", "1"},
		{"tasks", "park", "1"},
		{"tasks", "close", "1", "operator", "evidence"},
	} {
		if err := run(args); err == nil || !strings.Contains(err.Error(), "requires the exact displayed --expected-revision") {
			t.Fatalf("sum %s without revision: %v", strings.Join(args, " "), err)
		}
	}
}
