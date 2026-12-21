package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestApprovedLaunchPersistsCoreBindingAcrossReopen(t *testing.T) {
	ctx := context.Background()
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite"))
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(ctx, "work", "create", "Repair adapter", "on-request", 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(s, ctx, "work", task.ID, 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.BeginLaunch(ctx, "work", task.ID, LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: "/tmp/work", OriginalHost: "local", OriginalCoreID: "core-1", OriginalCoreGeneration: 1})
	if err != nil {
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
	task, err = s.InspectTask(ctx, "work", task.ID, 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	if len(task.Intents) != 1 || task.Intents[0].OriginalCoreID != "core-1" || task.Intents[0].OriginalCoreGeneration != 1 {
		t.Fatalf("original core binding not retained: %+v", task.Intents)
	}
}
