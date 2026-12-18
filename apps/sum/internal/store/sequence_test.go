package store

import (
	"context"
	"errors"
	"testing"
)

func TestApprovedShortEventSequencesKeepOneWriterAndAnOpenTurn(t *testing.T) {
	events := []string{"start", "launch", "turn", "finish", "replace", "close"}
	var sequences [][]string
	for _, first := range events {
		sequences = append(sequences, []string{first})
		for _, second := range events {
			sequences = append(sequences, []string{first, second})
			for _, third := range events {
				sequences = append(sequences, []string{first, second, third})
			}
		}
	}
	if len(sequences) != 6+36+216 {
		t.Fatalf("bound: %d sequences", len(sequences))
	}
	for _, sequence := range sequences {
		s := openWork(t)
		applySequence(t, s, sequence)
	}
}

func applySequence(t *testing.T, s *Store, events []string) {
	t.Helper()
	ctx := context.Background()
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Sequence", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	var intentID int64
	var claimed, unresolved bool
	spec := LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: "/tmp/work"}
	for i, event := range events {
		now++
		switch event {
		case "start":
			task, err = startStoreTaskForTest(s, ctx, "work", task.ID, now)
		case "launch", "replace":
			if task.Lifecycle != "active" {
				continue
			}
			intent, launchErr := s.BeginLaunch(ctx, "work", task.ID, spec)
			if claimed || unresolved {
				if !errors.Is(launchErr, ErrWriterClaimed) && !errors.Is(launchErr, ErrUnresolvedLaunch) {
					t.Fatalf("%v accepted another writer: %v", events, launchErr)
				}
				continue
			}
			if launchErr != nil {
				continue
			}
			if event == "launch" {
				intentID = intent.ID
				unresolved = true
				continue
			}
			if err = s.RecordLaunch(ctx, intent.ID, LaunchRecord{Kind: "started", Address: "t" + string(rune('a'+i))}); err != nil {
				t.Fatal(err)
			}
			intentID = intent.ID
			claimed = true
			unresolved = false
			task, err = s.InspectTask(ctx, "work", task.ID, now)
		case "turn":
			if intentID == 0 {
				continue
			}
			task, err = s.RecordTurn(ctx, "work", task.ID, intentID, now, "turn", "report", "done", "", "")
			if err == nil && task.Lifecycle != "active" {
				t.Fatalf("turn closed the task after %v", events)
			}
		case "finish":
			if intentID == 0 || !claimed {
				continue
			}
			if err = s.ApplyStatus(ctx, intentID, true, "idle", true); err != nil {
				t.Fatal(err)
			}
			claimed = false
			task, err = s.InspectTask(ctx, "work", task.ID, now)
		case "close":
			task, err = closeStoreTaskForTest(s, ctx, "work", task.ID, now, "accepted", "lead")
		}
		if err != nil && event != "close" && event != "start" && event != "turn" {
			t.Fatalf("%v: %v", events, err)
		}
		err = nil
		var writers, openIntents int
		if scanErr := s.db.QueryRow(`SELECT COUNT(*) FROM work_writers WHERE claimed=1`).Scan(&writers); scanErr != nil || writers > 1 {
			t.Fatalf("%v claimed %d: %v", events, writers, scanErr)
		}
		if scanErr := s.db.QueryRow(`SELECT COUNT(*) FROM work_intents WHERE state IN ('dispatching','ambiguous')`).Scan(&openIntents); scanErr != nil || openIntents > 1 {
			t.Fatalf("%v unresolved %d: %v", events, openIntents, scanErr)
		}
	}
}
