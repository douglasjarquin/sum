package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestApprovedLegacyClaimDoesNotAdoptLaterCore(t *testing.T) {
	ctx := context.Background()
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite"))
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(ctx, "work", "create", "Legacy worker", "on-request", 1)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(s, ctx, "work", task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := s.BeginLaunch(ctx, "work", task.ID, LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: "/work", OriginalHost: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordLaunch(ctx, intent.ID, LaunchRecord{Kind: "started", Address: "t9", Host: "local"}); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	lead := ListedTerminal{Address: "t9", Terminal: true}
	observed := ListedTerminal{Address: "t9", Name: intent.Name, CoreID: "later-core", CoreGeneration: 1, TaskID: task.ID, Attempt: intent.Ordinal, Terminal: true}
	if err = s.ReconcileLaunch(ctx, intent.ID, true, []ListedTerminal{lead}, observed); err != nil {
		t.Fatal(err)
	}
	seen, err := s.InspectTask(ctx, "work", task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Writer == nil || !seen.Writer.Claimed || seen.Intents[0].OriginalCoreID != "" || seen.Intents[0].Outcome == "finished" {
		t.Fatalf("legacy claim was released or rebound: %+v", seen)
	}
}
