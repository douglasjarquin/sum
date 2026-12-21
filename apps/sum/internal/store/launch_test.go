package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedIntentIsDurableBeforeDispatchAndBlocksReplacement(t *testing.T) {
	ctx := context.Background()
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite"))
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Launch", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(s, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	spec := LaunchSpec{Profile: "codex-astra-62-med-fast", Harness: "codex", Argv: []string{"codex", "--no-daemon", "brief"}, Parentage: "qualified_parent", ParentAddress: "t1", Cwd: "/tmp/work"}
	intent, err := s.BeginLaunch(ctx, "work", task.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	seen, err := reader.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(seen.Intents) != 1 || seen.Intents[0].State != "dispatching" || seen.Intents[0].ID != intent.ID {
		t.Fatalf("intent was not committed before dispatch: %+v", seen.Intents)
	}
	if len(seen.Intents[0].Argv) != 0 {
		t.Fatalf("task history kept the private command: %#v", seen.Intents[0].Argv)
	}
	if _, err = s.BeginLaunch(ctx, "work", task.ID, spec); err != ErrUnresolvedLaunch {
		t.Fatalf("second launch while dispatching: %v", err)
	}
	if err = s.RecordLaunch(ctx, intent.ID, LaunchRecord{Kind: "ambiguous"}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.BeginLaunch(ctx, "work", task.ID, spec); err != ErrUnresolvedLaunch {
		t.Fatalf("replacement before reconcile: %v", err)
	}
	if err = s.ReconcileLaunch(ctx, intent.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = s.BeginLaunch(ctx, "work", task.ID, spec); err != ErrUnresolvedLaunch {
		t.Fatalf("replacement after a failed list: %v", err)
	}
	if err = s.ReconcileLaunch(ctx, intent.ID, true, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = s.BeginLaunch(ctx, "work", task.ID, spec); err != ErrUnresolvedLaunch {
		t.Fatalf("empty list freed an addressless dispatch: %v", err)
	}
	seenAfterEmpty, err := s.InspectTask(ctx, "work", task.ID, now)
	if err != nil || len(seenAfterEmpty.Intents) == 0 || seenAfterEmpty.Intents[0].State == "reconciled_nonstart" {
		t.Fatalf("empty list became nonstart: %+v %v", seenAfterEmpty.Intents, err)
	}
	replacementTask, err := s.CreateTask(ctx, "work", "replace", "Replacement", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	replacementTask, err = startStoreTaskForTest(s, ctx, "work", replacementTask.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := s.BeginLaunch(ctx, "work", replacementTask.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if replacement.Ordinal != 1 {
		t.Fatalf("replacement ordinal: %+v", replacement)
	}
	if err = s.RecordLaunch(ctx, replacement.ID, LaunchRecord{Kind: "nonstart"}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.BeginLaunch(ctx, "work", task.ID, LaunchSpec{Harness: "codex", Profile: "pin", Argv: []string{"codex"}, Parentage: "no_parent", Cwd: "/tmp/work"}); !errors.Is(err, ErrLaunchRefused) {
		t.Fatalf("codex without --no-daemon: %v", err)
	}
}

func TestApprovedFinishedWriterCanBeReplacedWithoutALiveDuplicate(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Replace", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(s, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	spec := LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: "/tmp/work", OriginalHost: "local", OriginalCoreID: "core-1", OriginalCoreGeneration: 1}
	first, err := s.BeginLaunch(ctx, "work", task.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordLaunch(ctx, first.ID, LaunchRecord{Kind: "started", Address: "t1"}); err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyStatus(ctx, first.ID, true, "idle", true); err != nil {
		t.Fatal(err)
	}
	second, err := s.BeginLaunch(ctx, "work", task.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordLaunch(ctx, second.ID, LaunchRecord{Kind: "started", Address: "t2", Host: "local"}); err != nil {
		t.Fatal(err)
	}
	seen, err := s.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Writer == nil || seen.Writer.Address != "t2" || !seen.Writer.Claimed || seen.Activity != "running" {
		t.Fatalf("replacement writer: %+v activity %s", seen.Writer, seen.Activity)
	}
	var claimed int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM work_writers WHERE claimed=1`).Scan(&claimed); err != nil || claimed != 1 {
		t.Fatalf("claimed writers: %d %v", claimed, err)
	}
	lead := ListedTerminal{Address: "t2", Terminal: true}
	observation := ListedTerminal{Address: "t2", Name: second.Name, Host: "local", CoreID: "core-1", CoreGeneration: 1, TaskID: task.ID, Attempt: second.Ordinal, Terminal: true}
	if err = s.ReconcileLaunch(ctx, second.ID, true, []ListedTerminal{lead}, observation); err != nil {
		t.Fatal(err)
	}
	dead, err := s.InspectTask(ctx, "work", task.ID, now)
	if err != nil || dead.Writer == nil || dead.Writer.Claimed {
		t.Fatalf("finished terminal stayed claimed: %+v %v", dead.Writer, err)
	}
	unaddressed, err := s.BeginLaunch(ctx, "work", task.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	unaddressedGet := ListedTerminal{Address: "gone", Name: unaddressed.Name, Host: "local", CoreID: "core-1", CoreGeneration: 1, Terminal: true, TaskID: task.ID, Attempt: unaddressed.Ordinal}
	if err = s.ReconcileLaunch(ctx, unaddressed.ID, true, []ListedTerminal{{Address: "gone", Name: unaddressed.Name, Terminal: true, TaskID: task.ID, Attempt: unaddressed.Ordinal}}, unaddressedGet); err != nil {
		t.Fatal(err)
	}
	finished, err := s.InspectTask(ctx, "work", task.ID, now)
	if err != nil || len(finished.Intents) == 0 {
		t.Fatal(err)
	}
	last := finished.Intents[len(finished.Intents)-1]
	if last.Address != "gone" || last.Outcome != "finished" || last.State != "reconciled_lost" {
		t.Fatalf("matched name, task, and attempt did not account for the addressless intent: %+v", last)
	}
	unmatched, err := s.BeginLaunch(ctx, "work", task.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ReconcileLaunch(ctx, unmatched.ID, true, []ListedTerminal{{Address: "other", Name: "different", Live: false, TaskID: task.ID, Attempt: unmatched.Ordinal}}); err != nil {
		t.Fatal(err)
	}
	after, err := s.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	kept := after.Intents[len(after.Intents)-1]
	if kept.Address != "" || kept.Outcome == "finished" || kept.State == "started" {
		t.Fatalf("unmatched label adopted an addressless launch: %+v", kept)
	}
}

func TestUnknownListStateDoesNotFinish(t *testing.T) {
	ctx := context.Background()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Unknown", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(s, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := s.BeginLaunch(ctx, "work", task.ID, LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: "/tmp/work", OriginalHost: "local", OriginalCoreID: "core-1", OriginalCoreGeneration: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ReconcileLaunch(ctx, intent.ID, true, []ListedTerminal{{Address: "t9", Name: intent.Name, Live: false, Terminal: false, TaskID: task.ID, Attempt: intent.Ordinal}}); err != nil {
		t.Fatal(err)
	}
	seen, err := s.InspectTask(ctx, "work", task.ID, now)
	if err != nil || len(seen.Intents) == 0 {
		t.Fatal(err)
	}
	last := seen.Intents[len(seen.Intents)-1]
	if last.State == "reconciled_lost" || last.Outcome == "finished" {
		t.Fatalf("an unknown list state finished the intent: %+v", last)
	}
	if last.Outcome != "unknown-list" {
		t.Fatalf("an unknown list state was not recorded: %+v", last)
	}
	finishedGet := ListedTerminal{Address: "t9", Name: intent.Name, Host: "local", CoreID: "core-1", CoreGeneration: 1, Terminal: true, TaskID: task.ID, Attempt: intent.Ordinal}
	if err = s.ReconcileLaunch(ctx, intent.ID, true, []ListedTerminal{{Address: "t9", Name: intent.Name, Terminal: true, TaskID: task.ID, Attempt: intent.Ordinal}}, finishedGet); err != nil {
		t.Fatal(err)
	}
	ambiguous, err := s.BeginLaunch(ctx, "work", task.ID, LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordLaunch(ctx, ambiguous.ID, LaunchRecord{Kind: "ambiguous", Address: "t8"}); err != nil {
		t.Fatal(err)
	}
	if err = s.ReconcileLaunch(ctx, ambiguous.ID, true, []ListedTerminal{{Address: "t8", Live: false, Terminal: false}}); err != nil {
		t.Fatal(err)
	}
	seen, err = s.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range seen.Intents {
		if item.ID == ambiguous.ID && (item.Outcome == "finished" || item.Outcome != "unknown-list") {
			t.Fatalf("an addressed unknown list state was not kept distinct: %+v", item)
		}
	}
}

func TestConflictingRowsAndRejectedReadbackStayUnclaimed(t *testing.T) {
	ctx := context.Background()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Conflict", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(s, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := s.BeginLaunch(ctx, "work", task.ID, LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: "/tmp/work", OriginalHost: "local", OriginalCoreID: "core-1", OriginalCoreGeneration: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordLaunch(ctx, intent.ID, LaunchRecord{Kind: "ambiguous", Address: "same"}); err != nil {
		t.Fatal(err)
	}
	if err = s.ReconcileLaunch(ctx, intent.ID, true, []ListedTerminal{{Address: "same", Live: false, Terminal: true}, {Address: "same", Live: false, Terminal: false}}); err != nil {
		t.Fatal(err)
	}
	seen, err := s.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	last := seen.Intents[len(seen.Intents)-1]
	if last.Outcome == "finished" || (seen.Writer != nil && seen.Writer.Claimed) {
		t.Fatalf("conflicting observations finished the intent: %+v", last)
	}
	sameGet := ListedTerminal{Address: "same", Name: intent.Name, Host: "local", CoreID: "core-1", CoreGeneration: 1, TaskID: task.ID, Attempt: intent.Ordinal, Terminal: true}
	if err = s.ReconcileLaunch(ctx, intent.ID, true, []ListedTerminal{{Address: "same", Terminal: true}}, sameGet); err != nil {
		t.Fatal(err)
	}
	rejected, err := s.BeginLaunch(ctx, "work", task.ID, LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: "/tmp/work", OriginalHost: "local", OriginalCoreID: "core-1", OriginalCoreGeneration: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordLaunch(ctx, rejected.ID, LaunchRecord{Kind: "rejected", Address: "live-again"}); err != nil {
		t.Fatal(err)
	}
	if err = s.ReconcileLaunch(ctx, rejected.ID, true, []ListedTerminal{{Address: "live-again", Live: true, Terminal: false, Host: "observed"}}); err != nil {
		t.Fatal(err)
	}
	seen, err = s.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range seen.Intents {
		if item.ID == rejected.ID && (item.Outcome == "matched-live" || item.Outcome == "finished" || item.State == "started" || item.State == "reconciled_lost" || (seen.Writer != nil && seen.Writer.Claimed)) {
			t.Fatalf("rejected readback was promoted: %+v", item)
		}
	}
	rejectedGet := ListedTerminal{Address: "live-again", Name: rejected.Name, Host: "local", CoreID: "core-1", CoreGeneration: 1, TaskID: task.ID, Attempt: rejected.Ordinal, Terminal: true}
	if err = s.ReconcileLaunch(ctx, rejected.ID, true, []ListedTerminal{{Address: "live-again", Terminal: true}}, rejectedGet); err != nil {
		t.Fatal(err)
	}
	seen, err = s.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range seen.Intents {
		if item.ID == rejected.ID && (item.Outcome != "rejected" || item.State == "reconciled_lost" || item.State == "started" || item.State == "finished") {
			t.Fatalf("confirmed termination promoted a rejected attempt: %+v", item)
		}
	}
	if err = s.FinishRejectedAttempt(ctx, rejected.ID); err != nil {
		t.Fatal(err)
	}
	seen, err = s.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range seen.Intents {
		if item.ID == rejected.ID && (item.Outcome != "rejected" || item.State != "rejected" || (seen.Writer != nil && seen.Writer.Claimed)) {
			t.Fatalf("accounted rejection did not become terminal: %+v", item)
		}
	}
}

func TestEveryListPhaseStaysDistinct(t *testing.T) {
	phases := []struct {
		name     string
		live     bool
		terminal bool
		finished bool
	}{
		{"live", true, false, false},
		{"terminal", false, true, true},
		{"unknown", false, false, false},
		{"both", true, true, false},
	}
	for _, phase := range phases {
		t.Run(phase.name, func(t *testing.T) {
			ctx := context.Background()
			s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite")))
			if err != nil {
				t.Fatal(err)
			}
			now := int64(1_700_000_000_000)
			task, err := s.CreateTask(ctx, "work", "create", "Phase", "on-request", now)
			if err != nil {
				t.Fatal(err)
			}
			task, err = startStoreTaskForTest(s, ctx, "work", task.ID, now)
			if err != nil {
				t.Fatal(err)
			}
			intent, err := s.BeginLaunch(ctx, "work", task.ID, LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: "/tmp/work", OriginalHost: "local", OriginalCoreID: "core-1", OriginalCoreGeneration: 1})
			if err != nil {
				t.Fatal(err)
			}
			observation := ListedTerminal{Address: "t9", Name: intent.Name, Host: "local", CoreID: "core-1", CoreGeneration: 1, Live: phase.live, Terminal: phase.terminal, TaskID: task.ID, Attempt: intent.Ordinal}
			if err = s.ReconcileLaunch(ctx, intent.ID, true, []ListedTerminal{{Address: "t9", Name: intent.Name, Live: phase.live, Terminal: phase.terminal, TaskID: task.ID, Attempt: intent.Ordinal}}, observation); err != nil {
				t.Fatal(err)
			}
			seen, err := s.InspectTask(ctx, "work", task.ID, now)
			if err != nil || len(seen.Intents) == 0 {
				t.Fatal(err)
			}
			last := seen.Intents[len(seen.Intents)-1]
			gotFinished := last.Outcome == "finished"
			if gotFinished != phase.finished || (seen.Writer != nil && seen.Writer.Claimed) {
				t.Fatalf("phase %s finished=%v claimed=%v intent=%+v", phase.name, gotFinished, seen.Writer != nil && seen.Writer.Claimed, last)
			}
		})
	}
}

func TestLiveMatchStaysUnclaimedUntilQualified(t *testing.T) {
	ctx := context.Background()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Live", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(s, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := s.BeginLaunch(ctx, "work", task.ID, LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ReconcileLaunch(ctx, intent.ID, true, []ListedTerminal{{Address: "t9", Name: intent.Name, Live: true, TaskID: task.ID, Attempt: intent.Ordinal}}); err != nil {
		t.Fatal(err)
	}
	seen, err := s.InspectTask(ctx, "work", task.ID, now)
	if err != nil || len(seen.Intents) == 0 {
		t.Fatal(err)
	}
	last := seen.Intents[len(seen.Intents)-1]
	if last.State == "started" || last.Outcome != "matched-live" || (seen.Writer != nil && seen.Writer.Claimed) {
		t.Fatalf("live match claimed a writer before qualification: %+v writer %+v", last, seen.Writer)
	}
}

func TestRejectedAddressIsNotPromoted(t *testing.T) {
	ctx := context.Background()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Rejected", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(s, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := s.BeginLaunch(ctx, "work", task.ID, LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordLaunch(ctx, intent.ID, LaunchRecord{Kind: "ambiguous", Address: "rejected"}); err != nil {
		t.Fatal(err)
	}
	if err = s.ReconcileLaunch(ctx, intent.ID, true, []ListedTerminal{{Address: "rejected", Name: intent.Name, Live: true, TaskID: task.ID, Attempt: intent.Ordinal}}); err != nil {
		t.Fatal(err)
	}
	seen, err := s.InspectTask(ctx, "work", task.ID, now)
	if err != nil || len(seen.Intents) == 0 {
		t.Fatal(err)
	}
	last := seen.Intents[len(seen.Intents)-1]
	if last.State == "started" || last.Outcome == "finished" || (seen.Writer != nil && seen.Writer.Claimed) {
		t.Fatalf("a rejected address became a writer: %+v writer %+v", last, seen.Writer)
	}
}

func TestTerminalIdentityRequiresEveryOriginalFact(t *testing.T) {
	for mask := 0; mask < 256; mask++ {
		intent := WorkIntent{Name: "sum-aaaaaaaaaaaaaaaaaaaaaaaaaa", OriginalHost: "local", OriginalCoreID: "core-1", OriginalCoreGeneration: 1, Address: "t9", Ordinal: 1}
		observed := ListedTerminal{Address: "t9", Name: intent.Name, Host: "local", CoreID: "core-1", CoreGeneration: 1, TaskID: 1, Attempt: 1, Terminal: true}
		if mask&32 != 0 {
			intent.Name = "w1-1"
			observed.Name = "w1-1"
		}
		if mask&64 != 0 {
			observed.CoreID = "other-core"
		}
		if mask&128 != 0 {
			observed.CoreGeneration = 2
		}
		if mask&1 != 0 {
			observed.Address = "t8"
		}
		if mask&2 != 0 {
			observed.Name = "sum-baaaaaaaaaaaaaaaaaaaaaaaaa"
		}
		if mask&4 != 0 {
			observed.Host = "remote"
		}
		if mask&8 != 0 {
			observed.TaskID = 2
		}
		if mask&16 != 0 {
			observed.Attempt = 2
		}
		if got := TerminalIdentityMatches(intent, 1, observed); got != (mask == 0) {
			t.Fatalf("case %d: got %t", mask, got)
		}
	}
}

func TestAddresslessTerminalIdentityRequiresAnObservedAddress(t *testing.T) {
	intent := WorkIntent{Name: "sum-aaaaaaaaaaaaaaaaaaaaaaaaaa", OriginalHost: "local", OriginalCoreID: "core-1", OriginalCoreGeneration: 1, Ordinal: 1}
	observation := ListedTerminal{Name: intent.Name, Host: "local", CoreID: "core-1", CoreGeneration: 1, TaskID: 1, Attempt: 1, Terminal: true}
	if TerminalIdentityMatches(intent, 1, observation) {
		t.Fatal("addressless observation qualified")
	}
	observation.Address = "t9"
	if !TerminalIdentityMatches(intent, 1, observation) {
		t.Fatal("complete addressless observation was refused")
	}
}

func TestLegacyWorkerNameCannotQualifyTerminal(t *testing.T) {
	intent := WorkIntent{Name: "w1-1", OriginalHost: "local", Address: "t9", Ordinal: 1}
	observation := ListedTerminal{Address: "t9", Name: "w1-1", Host: "local", TaskID: 1, Attempt: 1, Terminal: true}
	if TerminalIdentityMatches(intent, 1, observation) {
		t.Fatal("store-local legacy name qualified a terminal")
	}
}

func TestOriginalWorkerNameDistinguishesSeparateStoresAfterReopen(t *testing.T) {
	ctx := context.Background()
	intents := make([]WorkIntent, 2)
	paths := make([]string, 2)
	for i := range intents {
		paths[i] = seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite"))
		s, err := Open(paths[i])
		if err != nil {
			t.Fatal(err)
		}
		task, err := s.CreateTask(ctx, "work", "create", "Recovery", "on-request", 1)
		if err != nil {
			t.Fatal(err)
		}
		task, err = startStoreTaskForTest(s, ctx, "work", task.ID, 1)
		if err != nil {
			t.Fatal(err)
		}
		intents[i], err = s.BeginLaunch(ctx, "work", task.ID, LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: "/tmp/work", OriginalHost: "local"})
		if err != nil {
			t.Fatal(err)
		}
		if err = s.RecordLaunch(ctx, intents[i].ID, LaunchRecord{Kind: "started", Address: "t9", Host: "local"}); err != nil {
			t.Fatal(err)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if intents[0].Name == intents[1].Name {
		t.Fatal("separate stores generated the same launch identity")
	}
	s, err := Open(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	other := ListedTerminal{Address: "t9", Name: intents[1].Name, Host: "local", TaskID: 1, Attempt: 1, Terminal: true}
	if err = s.ReconcileLaunch(ctx, intents[0].ID, true, []ListedTerminal{{Address: "t9", Terminal: true}}, other); err != nil {
		t.Fatal(err)
	}
	seen, err := s.InspectTask(ctx, "work", 1, 1)
	if err != nil || seen.Writer == nil || !seen.Writer.Claimed {
		t.Fatalf("another store released the original writer: %+v %v", seen.Writer, err)
	}
}

func TestRestartTerminalSettlementNeedsQualifiedOriginalIdentity(t *testing.T) {
	for _, matching := range []bool{true, false} {
		t.Run(fmt.Sprintf("matching=%t", matching), func(t *testing.T) {
			ctx := context.Background()
			path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite"))
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			task, err := s.CreateTask(ctx, "work", "create", "Recovery", "on-request", 1)
			if err != nil {
				t.Fatal(err)
			}
			task, err = startStoreTaskForTest(s, ctx, "work", task.ID, 1)
			if err != nil {
				t.Fatal(err)
			}
			intent, err := s.BeginLaunch(ctx, "work", task.ID, LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: "/tmp/work", OriginalHost: "local", OriginalCoreID: "core-1", OriginalCoreGeneration: 1})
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
			observation := ListedTerminal{Address: "t9", Name: intent.Name, Host: "local", CoreID: "core-1", CoreGeneration: 1, TaskID: task.ID, Attempt: intent.Ordinal, Terminal: true}
			if !matching {
				observation.Attempt++
			}
			if err = s.ReconcileLaunch(ctx, intent.ID, true, []ListedTerminal{lead}, observation); err != nil {
				t.Fatal(err)
			}
			seen, err := s.InspectTask(ctx, "work", task.ID, 1)
			if err != nil {
				t.Fatal(err)
			}
			if seen.Writer == nil || seen.Writer.Claimed == matching {
				t.Fatalf("qualified matching=%t writer=%+v intent=%+v", matching, seen.Writer, seen.Intents)
			}
		})
	}
}

func TestApprovedRestartKeepsOneWriter(t *testing.T) {
	ctx := context.Background()
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite"))
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Restart", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(s, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	spec := LaunchSpec{Profile: "devin-swe2-high", Harness: "devin", Argv: []string{"devin", "--permission-mode", "dangerous"}, Parentage: "outlive_parent", ParentAddress: "t1", Cwd: "/tmp/work"}
	intent, err := s.BeginLaunch(ctx, "work", task.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordLaunch(ctx, intent.ID, LaunchRecord{Kind: "started", Address: "t9", Host: "local"}); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	seen, err := reopened.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Writer == nil || !seen.Writer.Claimed || seen.Writer.Address != "t9" || seen.Intents[0].ID != intent.ID {
		t.Fatalf("restart lost the writer: %+v %+v", seen.Writer, seen.Intents)
	}
	if _, err = reopened.BeginLaunch(ctx, "work", task.ID, spec); err != ErrWriterClaimed {
		t.Fatalf("second writer after restart: %v", err)
	}
	if err = reopened.ReconcileLaunch(ctx, intent.ID, true, []ListedTerminal{{Address: "t9", Name: intent.Name, Live: true}}); err != nil {
		t.Fatal(err)
	}
	again, err := reopened.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if again.Writer == nil || again.Writer.Address != "t9" || !again.Writer.Claimed {
		t.Fatalf("reconcile replaced the writer: %+v", again.Writer)
	}
	var claimed int
	if err = reopened.db.QueryRow(`SELECT COUNT(*) FROM work_writers WHERE claimed=1`).Scan(&claimed); err != nil || claimed != 1 {
		t.Fatalf("claimed writers: %d %v", claimed, err)
	}
}

// Issue #432 section 3 and docs/routing.md: a launch names the harness, a path or env wrapper for it, or its verified template, and Codex includes --no-daemon.
func TestApprovedLaunchArgvNamesTheHarnessOrVerifiedTemplate(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	templates := filepath.Join(dir, "herdr-core", "templates")
	if err := os.MkdirAll(templates, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, command string) {
		t.Helper()
		body := "---\nname: " + name + "\ncommand: " + command + "\n---\n"
		if err := os.WriteFile(filepath.Join(templates, name+".md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("codex-pin", "/opt/codex/bin/codex --no-daemon")
	write("codex-open", "/opt/codex/bin/codex")
	write("devin-pin", "/opt/devin/bin/devin --model swe")
	write("grok-pin", "/opt/homebrew/bin/grok --model grok-4.7")
	if err := os.WriteFile(filepath.Join(templates, "alias.md"), []byte("---\ncommand: other --model swe\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(templates, "devin-plain.md"), []byte("---\ncommand: \"/opt/devin/bin/devin --model swe\"\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	harnesses := []string{"codex", "devin", "grok"}
	for _, harness := range harnesses {
		for _, daemon := range []bool{true, false} {
			argvTail := []string(nil)
			if daemon {
				argvTail = []string{"--no-daemon"}
			}
			forms := [][]string{
				append([]string{harness}, argvTail...),
				append([]string{"/opt/" + harness + "/bin/" + harness}, argvTail...),
				append([]string{"/usr/bin/env", "-u", "FOO", "BAR=", "/opt/" + harness + "/bin/" + harness}, argvTail...),
			}
			wantAccept := harness != "codex" || daemon
			for _, argv := range forms {
				err := validateLaunch(LaunchSpec{Profile: "pin", Harness: harness, Argv: argv, Parentage: "no_parent", Cwd: "/tmp/work"})
				if wantAccept && err != nil {
					t.Fatalf("argv %v: %v", argv, err)
				}
				if !wantAccept && !errors.Is(err, ErrLaunchRefused) {
					t.Fatalf("argv %v accepted: %v", argv, err)
				}
			}
			err := validateLaunch(LaunchSpec{Profile: "pin", Harness: harness, Argv: append([]string{"/usr/bin/true"}, argvTail...), Parentage: "no_parent", Cwd: "/tmp/work"})
			if !errors.Is(err, ErrLaunchRefused) {
				t.Fatalf("other executable accepted for %s: %v", harness, err)
			}
		}
		profile := harness + "-pin"
		err := validateLaunch(LaunchSpec{Profile: profile, Harness: harness, Argv: []string{profile}, Parentage: "no_parent", Cwd: "/tmp/work"})
		if harness == "codex" {
			if err != nil {
				t.Fatal(err)
			}
			if err = validateLaunch(LaunchSpec{Profile: "codex-open", Harness: "codex", Argv: []string{"codex-open"}, Parentage: "no_parent", Cwd: "/tmp/work"}); !errors.Is(err, ErrLaunchRefused) {
				t.Fatalf("codex template without --no-daemon: %v", err)
			}
		} else if err != nil {
			t.Fatalf("template %s: %v", profile, err)
		}
		if err = validateLaunch(LaunchSpec{Profile: "missing-pin", Harness: harness, Argv: []string{"missing-pin"}, Parentage: "no_parent", Cwd: "/tmp/work"}); !errors.Is(err, ErrLaunchRefused) {
			t.Fatalf("missing template accepted for %s", harness)
		}
		if err = validateLaunch(LaunchSpec{Profile: "alias", Harness: harness, Argv: []string{"alias"}, Parentage: "no_parent", Cwd: "/tmp/work"}); !errors.Is(err, ErrLaunchRefused) {
			t.Fatalf("mismatched template name accepted for %s", harness)
		}
	}
	if err := validateLaunch(LaunchSpec{Profile: "devin-pin", Harness: "grok", Argv: []string{"devin-pin"}, Parentage: "no_parent", Cwd: "/tmp/work"}); !errors.Is(err, ErrLaunchRefused) {
		t.Fatalf("template harness mismatch: %v", err)
	}
	if err := validateLaunch(LaunchSpec{Profile: "devin-plain", Harness: "devin", Argv: []string{"devin-plain"}, Parentage: "no_parent", Cwd: "/tmp/work"}); err != nil {
		t.Fatalf("template without a name key: %v", err)
	}
	refused := []LaunchSpec{
		{Profile: "pin", Harness: "devin", Argv: []string{"FOO=bar", "devin"}, Parentage: "no_parent", Cwd: "/tmp/work"},
		{Profile: "pin", Harness: "devin", Argv: []string{"/usr/bin/env", "-i", "devin"}, Parentage: "no_parent", Cwd: "/tmp/work"},
		{Profile: "pin", Harness: "devin", Argv: []string{"/usr/bin/env", "HC_TERMINAL_ID=other", "devin"}, Parentage: "no_parent", Cwd: "/tmp/work"},
		{Profile: "pin", Harness: "devin", Argv: []string{"/usr/bin/env", "-u", "HC_SCOPE", "devin"}, Parentage: "no_parent", Cwd: "/tmp/work"},
		{Profile: "devin-pin", Harness: "devin", Argv: []string{"/usr/bin/env", "FOO=bar", "devin-pin"}, Parentage: "no_parent", Cwd: "/tmp/work"},
		{Profile: "pin", Harness: "codex", Argv: []string{"--no-daemon", "codex"}, Parentage: "no_parent", Cwd: "/tmp/work"},
	}
	for _, spec := range refused {
		if err := validateLaunch(spec); !errors.Is(err, ErrLaunchRefused) {
			t.Fatalf("argv %v accepted: %v", spec.Argv, err)
		}
	}
}

func TestValidateLaunchVerifiedHyphenLeadingTemplate(t *testing.T) {
	base := LaunchSpec{Profile: "-build", Harness: "grok", Argv: []string{"-build"}, Parentage: "no_parent", Cwd: "/tmp/work", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "/tmp/grok"}
	if err := validateLaunch(base); err != nil {
		t.Fatalf("verified hyphen-leading template was refused: %v", err)
	}
	withText := base
	withText.Argv = []string{"-build", "fix the build"}
	if err := validateLaunch(withText); err != nil {
		t.Fatalf("verified hyphen-leading template with text was refused: %v", err)
	}

	refused := []LaunchSpec{
		{Profile: "-build", Harness: "grok", Argv: []string{"-build"}, Parentage: "no_parent", Cwd: "/tmp/work", TemplateVerified: true, VerifiedHarness: "devin", VerifiedCommand: "/tmp/grok"},
		{Profile: "-build", Harness: "grok", Argv: []string{"-build"}, Parentage: "no_parent", Cwd: "/tmp/work", TemplateVerified: true, VerifiedHarness: "grok"},
		{Profile: "-build", Harness: "grok", Argv: []string{"other"}, Parentage: "no_parent", Cwd: "/tmp/work", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "/tmp/grok"},
		{Profile: "-build", Harness: "grok", Argv: []string{"-build", "one", "two"}, Parentage: "no_parent", Cwd: "/tmp/work", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "/tmp/grok"},
		{Profile: "manual", Harness: "grok", Argv: []string{"-build"}, Parentage: "no_parent", Cwd: "/tmp/work"},
	}
	for _, spec := range refused {
		if err := validateLaunch(spec); !errors.Is(err, ErrLaunchRefused) {
			t.Fatalf("invalid launch argv %v accepted: %v", spec.Argv, err)
		}
	}
}

func TestPendingStartedAttemptStaysUnclaimedUntilPublish(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Pending", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(s, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	spec := LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: "/tmp/work"}
	intent, err := s.BeginLaunch(ctx, "work", task.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordLaunch(ctx, intent.ID, LaunchRecord{Kind: "started", Address: "t1", Host: "local", Pending: true}); err != nil {
		t.Fatal(err)
	}
	seen, err := s.InspectTask(ctx, "work", task.ID, now)
	if err != nil || seen.Writer == nil || seen.Writer.Claimed || seen.Writer.Address != "t1" {
		t.Fatalf("pending start exposed a writer: %+v %v", seen.Writer, err)
	}
	if err = s.PublishWriter(ctx, intent.ID); err != nil {
		t.Fatal(err)
	}
	published, err := s.InspectTask(ctx, "work", task.ID, now)
	if err != nil || published.Writer == nil || !published.Writer.Claimed || published.Writer.IntentID != intent.ID {
		t.Fatalf("publish did not expose the exact attempt: %+v %v", published.Writer, err)
	}
}

func TestPendingLiveReadbackStaysPublishable(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Pending live", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(s, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	spec := LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: "/tmp/work"}
	intent, err := s.BeginLaunch(ctx, "work", task.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordLaunch(ctx, intent.ID, LaunchRecord{Kind: "started", Address: "t1", Host: "local", Pending: true}); err != nil {
		t.Fatal(err)
	}
	if err = s.ReconcileLaunch(ctx, intent.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	seen, err := s.InspectTask(ctx, "work", task.ID, now)
	if err != nil || len(seen.Intents) != 1 || seen.Intents[0].Outcome != "pending" || seen.Writer == nil || seen.Writer.Claimed {
		t.Fatalf("failed list demoted a pending start: %+v %v", seen, err)
	}
	if err = s.ReconcileLaunch(ctx, intent.ID, true, []ListedTerminal{{Address: "t1", Live: true}}); err != nil {
		t.Fatal(err)
	}
	seen, err = s.InspectTask(ctx, "work", task.ID, now)
	if err != nil || len(seen.Intents) != 1 || seen.Intents[0].Outcome != "pending-live" || seen.Writer == nil || seen.Writer.Claimed {
		t.Fatalf("live pending readback was not publishable: %+v %v", seen, err)
	}
	if err = s.PublishWriter(ctx, intent.ID); err != nil {
		t.Fatal(err)
	}
	published, err := s.InspectTask(ctx, "work", task.ID, now)
	if err != nil || published.Writer == nil || !published.Writer.Claimed {
		t.Fatalf("pending live publication did not expose the writer: %+v %v", published.Writer, err)
	}
	if err = s.UnresolvePublication(ctx, intent.ID); err != nil {
		t.Fatal(err)
	}
	published, err = s.InspectTask(ctx, "work", task.ID, now)
	if err != nil || published.Writer == nil || !published.Writer.Claimed || published.Intents[0].Outcome != "started" {
		t.Fatalf("a later rollback demoted the published writer: %+v %v", published, err)
	}
}

// A restart may settle only the explicit pre-dispatch claim, and only while that phase is still current. An empty outcome is an unknown launch, not a known nonstart.
func TestClaimedPhaseSettlesOnlyWhileStillClaimed(t *testing.T) {
	ctx := context.Background()
	s, task := openLaunchTask(t)
	defer s.Close()
	spec := LaunchSpec{Profile: "codex-astra-62-med-fast", Harness: "codex", Argv: []string{"codex", "--no-daemon", "brief"}, Parentage: "qualified_parent", ParentAddress: "t1", Cwd: "/tmp/work", CommandIdentity: CommandDigest([]string{"codex", "", "a\x00b"})}
	intent, err := s.BeginLaunch(ctx, "work", task.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	seen, err := s.InspectTask(ctx, "work", task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Intents[0].CommandDigest == "" || string(seen.Intents[0].Limits) != "{}" {
		t.Fatalf("command identity was not private: digest %q limits %s", seen.Intents[0].CommandDigest, seen.Intents[0].Limits)
	}
	if seen.Intents[0].Outcome != "opened" {
		t.Fatalf("a new pre-dispatch row was not distinguishable: %s", seen.Intents[0].Outcome)
	}
	if CommandDigest([]string{"a", "b"}) == CommandDigest([]string{"a\x00b"}) || CommandDigest([]string{"a", ""}) == CommandDigest([]string{"a"}) || !CommandDigestMatches(spec.CommandIdentity, []string{"codex", "", "a\x00b"}) {
		t.Fatal("length-framed digest collapsed an argument boundary")
	}
	if err = s.SettleUnstarted(ctx, intent.ID); err == nil {
		t.Fatal("an unmarked dispatching row was treated as unstarted")
	}
	if err = s.MarkLaunchBoundary(ctx, intent.ID, "claimed"); err != nil {
		t.Fatal(err)
	}
	if err = s.SettleUnstarted(ctx, intent.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.SettleUnstarted(ctx, intent.ID); err == nil {
		t.Fatal("a settled phase was cleared again")
	}
	held, err := s.BeginLaunch(ctx, "work", task.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.MarkLaunchBoundary(ctx, held.ID, "claimed"); err != nil || s.MarkLaunchBoundary(ctx, held.ID, "dispatched") != nil {
		t.Fatal(err)
	}
	if err = s.SettleUnstarted(ctx, held.ID); err == nil {
		t.Fatal("a dispatched row was cleared as unstarted")
	}
}

func TestHoldingPhaseIsNotAClaimedNonstart(t *testing.T) {
	ctx := context.Background()
	s, task := openLaunchTask(t)
	defer s.Close()
	spec := LaunchSpec{Profile: "codex-astra-62-med-fast", Harness: "codex", Argv: []string{"codex", "--no-daemon", "brief"}, Parentage: "qualified_parent", ParentAddress: "t1", Cwd: "/tmp/work"}
	preHold, err := s.BeginLaunch(ctx, "work", task.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.MarkLaunchBoundary(ctx, preHold.ID, "holding"); err != nil {
		t.Fatal(err)
	}
	if err = s.SettleUnstarted(ctx, preHold.ID); err == nil {
		t.Fatal("a pre-hold phase was treated as claimed")
	}
	if err = s.MarkLaunchBoundary(ctx, preHold.ID, "claimed"); err != nil {
		t.Fatal(err)
	}
}

func openLaunchTask(t *testing.T) (*Store, WorkTask) {
	t.Helper()
	ctx := context.Background()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(ctx, "work", "create", "Launch", "on-request", 1)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(s, ctx, "work", task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	return s, task
}

func TestLaunchSchemaOmitsTheCommandScalar(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var name string
	err = s.db.QueryRow(`SELECT name FROM pragma_table_info('work_intents') WHERE name='command_scalar'`).Scan(&name)
	if err == nil {
		t.Fatal("the command scalar was stored")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}
