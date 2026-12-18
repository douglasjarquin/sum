package store

import (
	"context"
	"strings"
	"testing"
)

func setupServedWorker(t *testing.T, s *Store, record LaunchRecord, recordBeforeSources bool) (int64, int64) {
	t.Helper()
	ctx := context.Background()
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create-served-"+record.Kind+strings.Repeat("x", len(record.Address)%3), "Served worker", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	started, err := s.StartTaskGuarded(ctx, "work", task.ID, now+1, TaskMutationGuard{RequestID: "served-start-" + record.Kind + record.Address, ExpectedRevision: task.Revision})
	if err != nil {
		t.Fatal(err)
	}
	intent, err := s.BeginLaunch(ctx, "work", started.ID, LaunchSpec{Profile: "manual", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	source := ServedSource{SourceType: "memory", Name: "notes", Scope: "space", Revision: 1, Content: "immutable knowledge", ServedAt: now + 2}
	if recordBeforeSources {
		if err = s.RecordLaunch(ctx, intent.ID, record); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.RecordServedSnapshots(ctx, "work", 0, started.ID, intent.ID, []ServedSource{source}, ServedSourceAvailable, "0123456789abcdef", now+2); err != nil {
		t.Fatal(err)
	}
	if !recordBeforeSources {
		if err = s.RecordLaunch(ctx, intent.ID, record); err != nil {
			t.Fatal(err)
		}
	}
	return started.ID, intent.ID
}

func TestRetrieveWorkerServedSourcesProofMatrix(t *testing.T) {
	ctx := context.Background()
	now := int64(1_700_000_000_000)

	t.Run("started with exact proof delivers", func(t *testing.T) {
		s := openWork(t)
		taskID, intentID := setupServedWorker(t, s, LaunchRecord{Kind: "started", Address: "t7"}, true)
		served, err := s.RetrieveWorkerServedSources(ctx, "work", taskID, intentID, "0123456789abcdef", now+3)
		if err != nil || len(served) != 1 {
			t.Fatalf("proof-bearing retrieval: %+v %v", served, err)
		}
		if served[0].DeliveryState != ServedSourceDelivered || served[0].DeliveredAt != now+3 {
			t.Fatalf("proof-bearing retrieval did not deliver: %+v", served[0])
		}
		passive, err := s.ServedSources(ctx, "work", 0, taskID, intentID)
		if err != nil || len(passive) != 1 || passive[0].DeliveryState != ServedSourceDelivered {
			t.Fatalf("delivery was not durable: %+v %v", passive, err)
		}
	})

	t.Run("started with missing or mismatched proof stays available", func(t *testing.T) {
		for _, proof := range []string{"", "0123456789abcdee", "0123456789abcdef\xff"} {
			s := openWork(t)
			taskID, intentID := setupServedWorker(t, s, LaunchRecord{Kind: "started", Address: "t7"}, true)
			if served, err := s.RetrieveWorkerServedSources(ctx, "work", taskID, intentID, proof, now+3); err == nil {
				t.Fatalf("proof %q was not refused: %+v", proof, served)
			}
			passive, err := s.ServedSources(ctx, "work", 0, taskID, intentID)
			if err != nil || len(passive) != 1 || passive[0].DeliveryState != ServedSourceAvailable || passive[0].DeliveredAt != 0 {
				t.Fatalf("proof %q manufactured delivered provenance: %+v %v", proof, passive, err)
			}
		}
	})

	t.Run("unstarted dispatching attempt stays available", func(t *testing.T) {
		s := openWork(t)
		now := int64(1_700_000_000_000)
		task, err := s.CreateTask(ctx, "work", "create-unstarted-retrieval", "Unstarted", "on-request", now)
		if err != nil {
			t.Fatal(err)
		}
		started, err := s.StartTaskGuarded(ctx, "work", task.ID, now+1, TaskMutationGuard{RequestID: "unstarted-retrieval-start", ExpectedRevision: task.Revision})
		if err != nil {
			t.Fatal(err)
		}
		intent, err := s.BeginLaunch(ctx, "work", started.ID, LaunchSpec{Profile: "manual", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: "/tmp/work"})
		if err != nil {
			t.Fatal(err)
		}
		source := ServedSource{SourceType: "memory", Name: "notes", Scope: "space", Revision: 1, Content: "immutable knowledge", ServedAt: now + 2}
		if err = s.RecordServedSnapshots(ctx, "work", 0, started.ID, intent.ID, []ServedSource{source}, ServedSourceAvailable, "0123456789abcdef", now+2); err != nil {
			t.Fatal(err)
		}
		if served, err := s.RetrieveWorkerServedSources(ctx, "work", started.ID, intent.ID, "0123456789abcdef", now+3); err == nil {
			t.Fatalf("unstarted retrieval was not refused: %+v", served)
		}
		passive, err := s.ServedSources(ctx, "work", 0, started.ID, intent.ID)
		if err != nil || len(passive) != 1 || passive[0].DeliveryState != ServedSourceAvailable {
			t.Fatalf("unstarted retrieval manufactured delivered provenance: %+v %v", passive, err)
		}
	})

	t.Run("nonstart attempt stays available", func(t *testing.T) {
		s := openWork(t)
		taskID, intentID := setupServedWorker(t, s, LaunchRecord{Kind: "nonstart"}, false)
		if served, err := s.RetrieveWorkerServedSources(ctx, "work", taskID, intentID, "0123456789abcdef", now+3); err == nil {
			t.Fatalf("nonstart retrieval was not refused: %+v", served)
		}
		passive, err := s.ServedSources(ctx, "work", 0, taskID, intentID)
		if err != nil || len(passive) != 1 || passive[0].DeliveryState != ServedSourceAvailable || passive[0].DeliveredAt != 0 {
			t.Fatalf("nonstart retrieval manufactured delivered provenance: %+v %v", passive, err)
		}
	})

	t.Run("rejected attempt stays available", func(t *testing.T) {
		s := openWork(t)
		taskID, intentID := setupServedWorker(t, s, LaunchRecord{Kind: "rejected", Address: "t7"}, false)
		if served, err := s.RetrieveWorkerServedSources(ctx, "work", taskID, intentID, "0123456789abcdef", now+3); err == nil {
			t.Fatalf("rejected retrieval was not refused: %+v", served)
		}
		passive, err := s.ServedSources(ctx, "work", 0, taskID, intentID)
		if err != nil || len(passive) != 1 || passive[0].DeliveryState != ServedSourceAvailable || passive[0].DeliveredAt != 0 {
			t.Fatalf("rejected retrieval manufactured delivered provenance: %+v %v", passive, err)
		}
	})
}
