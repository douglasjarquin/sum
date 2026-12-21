package store

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func openEventStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	})
	return s
}

func registerEventConnection(t *testing.T, s *Store) Connection {
	t.Helper()
	connection, err := s.RegisterConnection(context.Background(), ConnectionSpec{Provider: "github", AccountID: "acct-1", AccountLabel: "Account", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: "http://127.0.0.1:9", SupportedActions: []string{"github.repo.read", "github.ci.list_runs", "github.pr.read"}, EventCapabilities: []string{"github.ci.failure"}}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return connection
}

func grantEventPolling(t *testing.T, s *Store, connection Connection) ConnectionGrant {
	t.Helper()
	grant, err := s.GrantConnection(context.Background(), GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "github.ci.list_runs", TargetScope: TargetScope{Owner: "octo", Repo: "repo"}, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 1001)
	if err != nil {
		t.Fatal(err)
	}
	return grant
}

func eventTriggerSpec(connection Connection, grant ConnectionGrant) *RoutineEventTrigger {
	return &RoutineEventTrigger{
		Source:              RoutineEventSourceGitHubCIFailure,
		ConnectionID:        connection.ConnectionID,
		AccountEpoch:        connection.AccountEpoch,
		GrantID:             grant.GrantID,
		Owner:               "octo",
		Repo:                "repo",
		PollSeconds:         60,
		RequiredObligations: []string{},
	}
}

func eventRoutineSpec(trigger *RoutineEventTrigger) RoutineSpec {
	return RoutineSpec{
		Name:                 "ci-watch",
		ScheduleKind:         RoutineScheduleEvent,
		Schedule:             RoutineScheduleSpec{Weekdays: []string{}},
		EventTrigger:         trigger,
		OriginatingAuthority: "test",
		CreatedBy:            "owner",
		Prompt:               "summarize the failure",
		Steps:                []RoutineStepSpec{{StepID: "brief", Kind: RoutineStepFormat, Template: "CI failure"}},
		PermittedConnections: []RoutineConnectionBinding{},
		SpendPolicy:          RoutineSpendPolicy{Route: "included-allowance", PaidFallback: "denied", MaxOutputBytes: 4096},
	}
}

func createEventRoutine2(t *testing.T, s *Store, connection Connection, grant ConnectionGrant) (Routine, RoutineRevision) {
	t.Helper()
	routine, revision, err := s.CreateRoutine(context.Background(), "work", "create-event-1", eventRoutineSpec(eventTriggerSpec(connection, grant)), 2000)
	if err != nil {
		t.Fatal(err)
	}
	return routine, revision
}

func TestEventTriggerValidationFailClosed(t *testing.T) {
	s := openEventStore(t)
	connection := registerEventConnection(t, s)
	grant := grantEventPolling(t, s, connection)
	base := eventTriggerSpec(connection, grant)
	now := int64(3000)

	cases := []struct {
		name   string
		mutate func(*RoutineEventTrigger)
		setup  func(*testing.T)
		want   string
	}{
		{"unsupported source", func(trigger *RoutineEventTrigger) { trigger.Source = "notion.page_changed" }, nil, "qualified github.ci.failure"},
		{"empty source", func(trigger *RoutineEventTrigger) { trigger.Source = "" }, nil, "qualified github.ci.failure"},
		{"missing owner", func(trigger *RoutineEventTrigger) { trigger.Owner = "" }, nil, "owner/repo"},
		{"unsafe owner", func(trigger *RoutineEventTrigger) { trigger.Owner = "octo evil" }, nil, "owner/repo"},
		{"missing repo", func(trigger *RoutineEventTrigger) { trigger.Repo = "" }, nil, "owner/repo"},
		{"unbounded poll zero", func(trigger *RoutineEventTrigger) { trigger.PollSeconds = 0 }, nil, "poll cadence"},
		{"unbounded poll small", func(trigger *RoutineEventTrigger) { trigger.PollSeconds = 29 }, nil, "poll cadence"},
		{"unbounded poll large", func(trigger *RoutineEventTrigger) { trigger.PollSeconds = 3601 }, nil, "poll cadence"},
		{"missing connection id", func(trigger *RoutineEventTrigger) { trigger.ConnectionID = "" }, nil, "connection"},
		{"missing epoch", func(trigger *RoutineEventTrigger) { trigger.AccountEpoch = "" }, nil, "epoch"},
		{"missing grant id", func(trigger *RoutineEventTrigger) { trigger.GrantID = "" }, nil, "grant"},
		{"missing trigger", nil, nil, "typed event trigger"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := eventRoutineSpec(base)
			if tc.name == "missing trigger" {
				spec.EventTrigger = nil
			} else if tc.mutate != nil {
				trigger := *base
				tc.mutate(&trigger)
				spec.EventTrigger = &trigger
			}
			_, _, err := s.CreateRoutine(context.Background(), "work", "create-"+strings.ReplaceAll(tc.name, " ", "-"), spec, now)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected failure containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestEventTriggerLiveBindingValidation(t *testing.T) {
	s := openEventStore(t)
	connection := registerEventConnection(t, s)
	grant := grantEventPolling(t, s, connection)
	ctx := context.Background()

	t.Run("missing connection", func(t *testing.T) {
		trigger := eventTriggerSpec(connection, grant)
		trigger.ConnectionID = "cn_missing"
		_, _, err := s.CreateRoutine(ctx, "work", "create-missing-connection", eventRoutineSpec(trigger), 3000)
		if err == nil || !errors.Is(err, ErrRoutineBindingInvalid) {
			t.Fatalf("expected binding invalid, got %v", err)
		}
	})
	t.Run("epoch mismatch", func(t *testing.T) {
		trigger := eventTriggerSpec(connection, grant)
		trigger.AccountEpoch = "ae_other"
		_, _, err := s.CreateRoutine(ctx, "work", "create-epoch-mismatch", eventRoutineSpec(trigger), 3000)
		if err == nil || !errors.Is(err, ErrRoutineBindingInvalid) {
			t.Fatalf("expected binding invalid, got %v", err)
		}
	})
	t.Run("paused connection", func(t *testing.T) {
		if _, err := s.PauseConnection(ctx, connection.ConnectionID, 3100); err != nil {
			t.Fatal(err)
		}
		_, _, err := s.CreateRoutine(ctx, "work", "create-paused", eventRoutineSpec(eventTriggerSpec(connection, grant)), 3101)
		if err == nil || !errors.Is(err, ErrRoutineBindingInvalid) {
			t.Fatalf("expected binding invalid for paused connection, got %v", err)
		}
		if _, err = s.ResumeConnection(ctx, connection.ConnectionID, 3102); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("wrong grant action", func(t *testing.T) {
		readGrant, err := s.GrantConnection(ctx, GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "github.repo.read", TargetScope: TargetScope{Owner: "octo", Repo: "repo"}, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 3103)
		if err != nil {
			t.Fatal(err)
		}
		trigger := eventTriggerSpec(connection, readGrant)
		_, _, err = s.CreateRoutine(ctx, "work", "create-wrong-action", eventRoutineSpec(trigger), 3104)
		if err == nil || !errors.Is(err, ErrRoutineBindingInvalid) {
			t.Fatalf("expected binding invalid for wrong grant action, got %v", err)
		}
	})
	t.Run("scope not covering repo", func(t *testing.T) {
		otherGrant, err := s.GrantConnection(ctx, GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "github.ci.list_runs", TargetScope: TargetScope{Owner: "octo", Repo: "other"}, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 3105)
		if err != nil {
			t.Fatal(err)
		}
		trigger := eventTriggerSpec(connection, otherGrant)
		_, _, err = s.CreateRoutine(ctx, "work", "create-scope", eventRoutineSpec(trigger), 3106)
		if err == nil || !errors.Is(err, ErrRoutineBindingInvalid) {
			t.Fatalf("expected binding invalid for uncovered scope, got %v", err)
		}
	})
	t.Run("revoked grant", func(t *testing.T) {
		revoked, err := s.GrantConnection(ctx, GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "github.ci.list_runs", TargetScope: TargetScope{Owner: "octo", Repo: "repo"}, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 3107)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.RevokeConnectionGrant(ctx, revoked.GrantID, 3108); err != nil {
			t.Fatal(err)
		}
		trigger := eventTriggerSpec(connection, revoked)
		_, _, err = s.CreateRoutine(ctx, "work", "create-revoked", eventRoutineSpec(trigger), 3109)
		if err == nil || !errors.Is(err, ErrRoutineBindingInvalid) {
			t.Fatalf("expected binding invalid for revoked grant, got %v", err)
		}
	})
	t.Run("valid trigger accepted", func(t *testing.T) {
		createEventRoutine2(t, s, connection, grant)
	})
}

func eventSnapshotFor(t *testing.T, s *Store, routineID, connectionID string) EventPollSnapshot {
	t.Helper()
	snapshot, err := s.CaptureEventPollSnapshot(context.Background(), routineID, connectionID)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func enableEventRoutine(t *testing.T, s *Store, routineID string, revision int64) {
	t.Helper()
	if _, err := s.EnableRoutine(context.Background(), "work", routineID, revision, 0, 4000); err != nil {
		t.Fatal(err)
	}
}

func commitTestPoll(t *testing.T, s *Store, commit EventPollCommit) EventPollCommitResult {
	t.Helper()
	result, err := s.CommitEventPoll(context.Background(), commit)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func baselineEventPoll(t *testing.T, s *Store, routine Routine, trigger *RoutineEventTrigger, highWater string, scanFloors ...int64) EventPollSnapshot {
	t.Helper()
	if _, err := s.EnsureEventCursor(context.Background(), routine.RoutineID, *trigger, 4001); err != nil {
		t.Fatal(err)
	}
	scanFloor := int64(0)
	if len(scanFloors) != 0 {
		scanFloor = scanFloors[0]
	}
	snapshot := eventSnapshotFor(t, s, routine.RoutineID, trigger.ConnectionID)
	result := commitTestPoll(t, s, EventPollCommit{RoutineID: routine.RoutineID, Snapshot: snapshot, Now: 4002, PollSeconds: trigger.PollSeconds, Baseline: true, BaselineCursor: highWater, ScanFloor: scanFloor, Events: []PolledEvent{}})
	if !result.Committed {
		t.Fatalf("baseline commit discarded: %s", result.DiscardReason)
	}
	return eventSnapshotFor(t, s, routine.RoutineID, trigger.ConnectionID)
}

func polledFailure(trigger *RoutineEventTrigger, runID, attempt int64, disposition string) PolledEvent {
	key := trigger.EventKey(runID, attempt)
	return PolledEvent{EventKey: key, RunID: runID, RunAttempt: attempt, Workflow: "ci", Branch: "main", Conclusion: "failure", Summary: "failure summary", EventJSON: `{"run_id":` + strconv.FormatInt(runID, 10) + `}`, ObservedAt: 4003, Disposition: disposition}
}

func TestEventPollBaselineCommitAndDedup(t *testing.T) {
	s := openEventStore(t)
	connection := registerEventConnection(t, s)
	grant := grantEventPolling(t, s, connection)
	routine, _ := createEventRoutine2(t, s, connection, grant)
	enableEventRoutine(t, s, routine.RoutineID, 1)
	trigger := eventTriggerSpec(connection, grant)
	snapshot := baselineEventPoll(t, s, routine, trigger, "100")

	// A poll committing one new failure creates exactly one occurrence with durable screening evidence.
	event := polledFailure(trigger, 101, 1, RoutineScreeningPassEvent)
	result := commitTestPoll(t, s, EventPollCommit{RoutineID: routine.RoutineID, Snapshot: snapshot, Now: 4010, PollSeconds: 60, Events: []PolledEvent{event}, NewCursor: "101"})
	if !result.Committed {
		t.Fatalf("commit discarded: %s", result.DiscardReason)
	}
	if len(result.Occurrences) != 1 {
		t.Fatalf("expected one occurrence, got %v", result.Occurrences)
	}
	screenings, err := s.ListEventScreenings(context.Background(), routine.RoutineID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(screenings) != 1 || screenings[0].EventKey != event.EventKey || screenings[0].Disposition != RoutineScreeningPassEvent {
		t.Fatalf("unexpected screenings %+v", screenings)
	}
	occurrence, err := s.InspectRoutineOccurrence(context.Background(), result.Occurrences[0])
	if err != nil {
		t.Fatal(err)
	}
	if occurrence.EventKey != event.EventKey || occurrence.TriggerKind != RoutineTriggerEvent {
		t.Fatalf("occurrence lost its event identity %+v", occurrence)
	}

	// A re-poll of the same event never duplicates the occurrence or screening.
	snapshot = eventSnapshotFor(t, s, routine.RoutineID, trigger.ConnectionID)
	result = commitTestPoll(t, s, EventPollCommit{RoutineID: routine.RoutineID, Snapshot: snapshot, Now: 4070, PollSeconds: 60, Events: []PolledEvent{event}, NewCursor: "101"})
	if !result.Committed {
		t.Fatalf("re-poll commit discarded: %s", result.DiscardReason)
	}
	if len(result.Occurrences) != 0 {
		t.Fatalf("re-poll duplicated occurrences %v", result.Occurrences)
	}
	screenings, err = s.ListEventScreenings(context.Background(), routine.RoutineID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(screenings) != 1 {
		t.Fatalf("re-poll duplicated screenings %+v", screenings)
	}

	// The same run at a new attempt is a distinct event.
	attemptTwo := polledFailure(trigger, 101, 2, RoutineScreeningPassEvent)
	snapshot = eventSnapshotFor(t, s, routine.RoutineID, trigger.ConnectionID)
	result = commitTestPoll(t, s, EventPollCommit{RoutineID: routine.RoutineID, Snapshot: snapshot, Now: 4080, PollSeconds: 60, Events: []PolledEvent{attemptTwo}, NewCursor: "101"})
	if !result.Committed || len(result.Occurrences) == 0 {
		t.Fatalf("distinct attempt was not admitted %+v", result)
	}

	cursor, err := s.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.Cursor != "101" || !cursor.BaselineEstablished {
		t.Fatalf("cursor did not advance %+v", cursor)
	}
}

func TestEventPollSuppressedEventCreatesNoOccurrence(t *testing.T) {
	s := openEventStore(t)
	connection := registerEventConnection(t, s)
	grant := grantEventPolling(t, s, connection)
	routine, _ := createEventRoutine2(t, s, connection, grant)
	enableEventRoutine(t, s, routine.RoutineID, 1)
	trigger := eventTriggerSpec(connection, grant)
	snapshot := baselineEventPoll(t, s, routine, trigger, "100")

	event := polledFailure(trigger, 101, 1, RoutineScreeningSuppress)
	result := commitTestPoll(t, s, EventPollCommit{RoutineID: routine.RoutineID, Snapshot: snapshot, Now: 4010, PollSeconds: 60, Events: []PolledEvent{event}, NewCursor: "101"})
	if !result.Committed {
		t.Fatalf("commit discarded: %s", result.DiscardReason)
	}
	if len(result.Occurrences) != 0 {
		t.Fatalf("suppressed event created occurrences %v", result.Occurrences)
	}
	screenings, err := s.ListEventScreenings(context.Background(), routine.RoutineID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(screenings) != 1 || screenings[0].Disposition != RoutineScreeningSuppress || screenings[0].OccurrenceID != "" {
		t.Fatalf("suppression evidence missing %+v", screenings)
	}
}

func TestEventPollLateSnapshotDiscarded(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name      string
		disruptor func(*testing.T, *Store, Routine, *RoutineEventTrigger)
	}{
		{"rule paused", func(t *testing.T, s *Store, routine Routine, trigger *RoutineEventTrigger) {
			if _, err := s.PauseRoutine(ctx, "work", routine.RoutineID, 1, 4005); err != nil {
				t.Fatal(err)
			}
		}},
		{"rule revised", func(t *testing.T, s *Store, routine Routine, trigger *RoutineEventTrigger) {
			spec := eventRoutineSpec(trigger)
			spec.Name = "ci-watch-revised"
			if _, _, err := s.ReviseRoutine(ctx, "work", "revise-late", routine.RoutineID, 1, spec, 4005); err != nil {
				t.Fatal(err)
			}
		}},
		{"connection paused", func(t *testing.T, s *Store, routine Routine, trigger *RoutineEventTrigger) {
			if _, err := s.PauseConnection(ctx, trigger.ConnectionID, 4005); err != nil {
				t.Fatal(err)
			}
		}},
		{"account replaced", func(t *testing.T, s *Store, routine Routine, trigger *RoutineEventTrigger) {
			connection, err := s.InspectConnection(ctx, trigger.ConnectionID)
			if err != nil {
				t.Fatal(err)
			}
			spec := ConnectionSpec{Provider: "github", AccountID: "acct-2", AccountLabel: "Other", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: connection.ServerURL, SupportedActions: connection.SupportedActions, EventCapabilities: connection.EventCapabilities}
			if _, err = s.ReplaceConnectionAccount(ctx, trigger.ConnectionID, spec, 4005); err != nil {
				t.Fatal(err)
			}
		}},
		{"cursor reset", func(t *testing.T, s *Store, routine Routine, trigger *RoutineEventTrigger) {
			if _, err := s.PauseRoutine(ctx, "work", routine.RoutineID, 1, 4005); err != nil {
				t.Fatal(err)
			}
			if _, err := s.ResumeRoutine(ctx, "work", routine.RoutineID, 1, 0, 4006); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openEventStore(t)
			connection := registerEventConnection(t, s)
			grant := grantEventPolling(t, s, connection)
			routine, _ := createEventRoutine2(t, s, connection, grant)
			enableEventRoutine(t, s, routine.RoutineID, 1)
			trigger := eventTriggerSpec(connection, grant)
			snapshot := baselineEventPoll(t, s, routine, trigger, "100")
			event := polledFailure(trigger, 101, 1, RoutineScreeningPassEvent)
			tc.disruptor(t, s, routine, trigger)
			result := commitTestPoll(t, s, EventPollCommit{RoutineID: routine.RoutineID, Snapshot: snapshot, Now: 4010, PollSeconds: 60, Events: []PolledEvent{event}, NewCursor: "101"})
			if result.Committed {
				t.Fatalf("late poll result was not discarded after %s", tc.name)
			}
			if result.DiscardReason == "" {
				t.Fatal("discard reason is not recorded")
			}
			screenings, err := s.ListEventScreenings(ctx, routine.RoutineID, 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(screenings) != 0 {
				t.Fatalf("late poll created screening evidence %+v", screenings)
			}
			cursor, err := s.InspectEventCursor(ctx, routine.RoutineID)
			if err != nil {
				t.Fatal(err)
			}
			if cursor.Cursor == "101" {
				t.Fatal("late poll advanced the cursor")
			}
		})
	}
}

func TestRuleResumeResetsEventBaseline(t *testing.T) {
	s := openEventStore(t)
	ctx := context.Background()
	connection := registerEventConnection(t, s)
	grant := grantEventPolling(t, s, connection)
	routine, _ := createEventRoutine2(t, s, connection, grant)
	enableEventRoutine(t, s, routine.RoutineID, 1)
	trigger := eventTriggerSpec(connection, grant)
	baselineEventPoll(t, s, routine, trigger, "100", 75)
	cursorBeforePause, err := s.InspectEventCursor(ctx, routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursorBeforePause.ScanFloor != 75 {
		t.Fatalf("test baseline did not retain its scan floor %+v", cursorBeforePause)
	}

	if _, err := s.PauseRoutine(ctx, "work", routine.RoutineID, 1, 5000); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResumeRoutine(ctx, "work", routine.RoutineID, 1, 0, 5001); err != nil {
		t.Fatal(err)
	}
	cursor, err := s.InspectEventCursor(ctx, routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.BaselineEstablished || cursor.Cursor != "" {
		t.Fatalf("rule resume did not reset the baseline %+v", cursor)
	}
	if cursor.ScanFloor != 0 {
		t.Fatalf("rule resume did not clear the scan floor %+v", cursor)
	}
	generation := cursor.CursorGeneration
	if generation < 2 {
		t.Fatalf("rule resume did not invalidate in-flight polls, generation %d", generation)
	}
	// The fresh baseline re-establishes without flooding intervening history.
	snapshot := eventSnapshotFor(t, s, routine.RoutineID, trigger.ConnectionID)
	result := commitTestPoll(t, s, EventPollCommit{RoutineID: routine.RoutineID, Snapshot: snapshot, Now: 5002, PollSeconds: 60, Baseline: true, BaselineCursor: "150", Events: []PolledEvent{}})
	if !result.Committed {
		t.Fatalf("post-resume baseline discarded: %s", result.DiscardReason)
	}
	cursor, err = s.InspectEventCursor(ctx, routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.Cursor != "150" || !cursor.BaselineEstablished {
		t.Fatalf("baseline not re-established %+v", cursor)
	}
}

func TestRevisionTargetChangeResetsCursor(t *testing.T) {
	s := openEventStore(t)
	ctx := context.Background()
	connection := registerEventConnection(t, s)
	grant := grantEventPolling(t, s, connection)
	routine, _ := createEventRoutine2(t, s, connection, grant)
	enableEventRoutine(t, s, routine.RoutineID, 1)
	trigger := eventTriggerSpec(connection, grant)
	baselineEventPoll(t, s, routine, trigger, "100")

	// Same target revision keeps the cursor position.
	sameSpec := eventRoutineSpec(trigger)
	sameSpec.Name = "ci-watch-renamed"
	if _, _, err := s.ReviseRoutine(ctx, "work", "revise-same", routine.RoutineID, 1, sameSpec, 5000); err != nil {
		t.Fatal(err)
	}
	cursor, err := s.InspectEventCursor(ctx, routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.Cursor != "100" || !cursor.BaselineEstablished {
		t.Fatalf("same-target revision destroyed the cursor %+v", cursor)
	}

	// A changed branch filter target resets the baseline honestly.
	changed := *trigger
	changed.Branch = "release"
	changedSpec := eventRoutineSpec(&changed)
	if _, _, err = s.ReviseRoutine(ctx, "work", "revise-target", routine.RoutineID, 2, changedSpec, 5001); err != nil {
		t.Fatal(err)
	}
	cursor, err = s.InspectEventCursor(ctx, routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.BaselineEstablished || cursor.Cursor != "" {
		t.Fatalf("target change did not reset the cursor %+v", cursor)
	}
}

func TestReplaceConnectionAccountPausesEventRoutine(t *testing.T) {
	s := openEventStore(t)
	ctx := context.Background()
	connection := registerEventConnection(t, s)
	grant := grantEventPolling(t, s, connection)
	routine, _ := createEventRoutine2(t, s, connection, grant)
	enableEventRoutine(t, s, routine.RoutineID, 1)
	trigger := eventTriggerSpec(connection, grant)
	baselineEventPoll(t, s, routine, trigger, "100")

	// An unrelated routine on a different connection must survive untouched.
	otherConnection, err := s.RegisterConnection(ctx, ConnectionSpec{Provider: "github", AccountID: "acct-other", AccountLabel: "Other", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: "http://127.0.0.1:9", SupportedActions: []string{"github.ci.list_runs"}, EventCapabilities: []string{"github.ci.failure"}}, 1002)
	if err != nil {
		t.Fatal(err)
	}
	otherGrant, err := s.GrantConnection(ctx, GrantSpec{ConnectionID: otherConnection.ConnectionID, AccountEpoch: otherConnection.AccountEpoch, ActionID: "github.ci.list_runs", TargetScope: TargetScope{Owner: "octo", Repo: "repo"}, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 1003)
	if err != nil {
		t.Fatal(err)
	}
	otherSpec := eventRoutineSpec(eventTriggerSpec(otherConnection, otherGrant))
	otherSpec.Name = "ci-watch-other"
	otherRoutine, _, err := s.CreateRoutine(ctx, "work", "create-other", otherSpec, 2001)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.EnableRoutine(ctx, "work", otherRoutine.RoutineID, 1, 0, 4000); err != nil {
		t.Fatal(err)
	}

	spec := ConnectionSpec{Provider: "github", AccountID: "acct-2", AccountLabel: "Replacement", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: "http://127.0.0.1:9", SupportedActions: connection.SupportedActions, EventCapabilities: connection.EventCapabilities}
	if _, err = s.ReplaceConnectionAccount(ctx, connection.ConnectionID, spec, 5000); err != nil {
		t.Fatal(err)
	}
	updated, _, err := s.InspectRoutine(ctx, "work", routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.State != RoutinePaused {
		t.Fatalf("account replacement did not pause the bound routine fail-closed: %s", updated.State)
	}
	cursor, err := s.InspectEventCursor(ctx, routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.BaselineEstablished || cursor.Cursor != "" {
		t.Fatalf("account replacement did not invalidate the cursor %+v", cursor)
	}
	other, _, err := s.InspectRoutine(ctx, "work", otherRoutine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if other.State != RoutineEnabled {
		t.Fatalf("unrelated routine was affected by account replacement: %s", other.State)
	}
}

func TestRemoveConnectionPausesEventRoutine(t *testing.T) {
	s := openEventStore(t)
	ctx := context.Background()
	connection := registerEventConnection(t, s)
	grant := grantEventPolling(t, s, connection)
	routine, _ := createEventRoutine2(t, s, connection, grant)
	enableEventRoutine(t, s, routine.RoutineID, 1)
	trigger := eventTriggerSpec(connection, grant)
	baselineEventPoll(t, s, routine, trigger, "100")

	if _, err := s.RemoveConnection(ctx, connection.ConnectionID, 5000); err != nil {
		t.Fatal(err)
	}
	updated, _, err := s.InspectRoutine(ctx, "work", routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.State != RoutinePaused {
		t.Fatalf("connection removal did not pause the bound routine: %s", updated.State)
	}
}

func TestConnectionStatusBumpInvalidatesInflightPoll(t *testing.T) {
	s := openEventStore(t)
	ctx := context.Background()
	connection := registerEventConnection(t, s)
	grant := grantEventPolling(t, s, connection)
	routine, _ := createEventRoutine2(t, s, connection, grant)
	enableEventRoutine(t, s, routine.RoutineID, 1)
	trigger := eventTriggerSpec(connection, grant)
	snapshot := baselineEventPoll(t, s, routine, trigger, "100")

	if _, err := s.SetConnectionStatus(ctx, connection.ConnectionID, ConnectionUnavailable, "probe failed", 5000); err != nil {
		t.Fatal(err)
	}
	event := polledFailure(trigger, 101, 1, RoutineScreeningPassEvent)
	result := commitTestPoll(t, s, EventPollCommit{RoutineID: routine.RoutineID, Snapshot: snapshot, Now: 5010, PollSeconds: 60, Events: []PolledEvent{event}, NewCursor: "101"})
	if result.Committed {
		t.Fatal("poll result committed across a connection status transition")
	}
}

func TestEventPollContinuityGapEvidence(t *testing.T) {
	s := openEventStore(t)
	connection := registerEventConnection(t, s)
	grant := grantEventPolling(t, s, connection)
	routine, _ := createEventRoutine2(t, s, connection, grant)
	enableEventRoutine(t, s, routine.RoutineID, 1)
	trigger := eventTriggerSpec(connection, grant)
	snapshot := baselineEventPoll(t, s, routine, trigger, "100")

	result := commitTestPoll(t, s, EventPollCommit{RoutineID: routine.RoutineID, Snapshot: snapshot, Now: 5000, PollSeconds: 60, Events: []PolledEvent{}, NewCursor: "120", ContinuityGap: true, GapReason: "retained source history no longer reaches the stored cursor; intervening events are unobservable", Resync: true, RetainedWindow: 3600000})
	if !result.Committed {
		t.Fatalf("gap commit discarded: %s", result.DiscardReason)
	}
	cursor, err := s.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if !cursor.ContinuityGap || cursor.ContinuityGapReason == "" || cursor.ContinuityGapAt != 5000 {
		t.Fatalf("continuity gap evidence missing %+v", cursor)
	}
	if cursor.ResyncCount != 1 {
		t.Fatalf("resync count not recorded %+v", cursor)
	}
	if cursor.RetainedWindow != 3600000 {
		t.Fatalf("retained window not recorded %+v", cursor)
	}
}

func TestRoutineRunTypedRecoveryRoundTrip(t *testing.T) {
	s := openEventStore(t)
	ctx := context.Background()
	connection := registerEventConnection(t, s)
	grant := grantEventPolling(t, s, connection)
	routine, _ := createEventRoutine2(t, s, connection, grant)
	enableEventRoutine(t, s, routine.RoutineID, 1)
	trigger := eventTriggerSpec(connection, grant)
	snapshot := baselineEventPoll(t, s, routine, trigger, "100")
	event := polledFailure(trigger, 101, 1, RoutineScreeningPassEvent)
	result := commitTestPoll(t, s, EventPollCommit{RoutineID: routine.RoutineID, Snapshot: snapshot, Now: 4010, PollSeconds: 60, Events: []PolledEvent{event}, NewCursor: "101"})
	if len(result.Occurrences) != 1 {
		t.Fatal("no occurrence committed")
	}
	run, admitted, err := s.AdmitRoutineOccurrence(ctx, result.Occurrences[0], 4011)
	if err != nil || !admitted {
		t.Fatalf("admission failed admitted=%v err=%v", admitted, err)
	}
	if err = s.SetRoutineRunRecovery(ctx, run.RunID, 0, RoutineRecoveryRateLimit, 4011+30000, 1, "rate limited by provider", 4011); err != nil {
		t.Fatal(err)
	}
	detail, err := s.InspectRoutineRun(ctx, run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != RoutineRunWaitingRecovery || detail.Run.RecoveryClass != RoutineRecoveryRateLimit || detail.Run.RetryAfterAt != 4011+30000 || detail.Run.RecoveryAttempts != 1 {
		t.Fatalf("typed recovery not persisted %+v", detail.Run)
	}
	if detail.Steps[0].State != RoutineStepPending {
		t.Fatalf("recovery did not keep the step pending %+v", detail.Steps[0])
	}
	if err = s.ResumeRoutineRunRecovery(ctx, run.RunID, 4011+30001); err != nil {
		t.Fatal(err)
	}
	detail, err = s.InspectRoutineRun(ctx, run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != RoutineRunRunning || detail.Run.RecoveryClass != "" {
		t.Fatalf("recovery resume did not restore the run %+v", detail.Run)
	}
	if detail.Run.RecoveryAttempts != 1 {
		t.Fatalf("recovery attempt count lost %+v", detail.Run)
	}
}

func TestEventMigrationFromVersionSevenPreservesData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	db := writeSchemaFixture(t, path, initialSchema, workSchema, selectionSchema, connectionsSchema, routinesSchema)
	// Insert a minimal routine at the v7 schema shape before migrating.
	if _, err := db.Exec(`INSERT INTO spaces(id,name) VALUES(1,'work')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO routines(routine_id,space_id,name,state,current_revision,next_fire_at,last_planned_at,paused_at,deleted_at,created_at,updated_at) VALUES('rt_legacy',1,'legacy','paused',1,0,0,0,0,1000,1000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO routine_revisions(routine_id,revision,schedule_kind,schedule_spec_json,originating_authority,created_by,source_project,cwd,prompt,steps_json,permitted_connections_json,spend_policy_json,created_at) VALUES('rt_legacy',1,'daily','{"timezone":"UTC","weekdays":[]}','test','owner','','','prompt','[{"step_id":"a","kind":"format","template":"x"}]','[]','{"route":"included-allowance","paid_fallback":"denied","max_engine_steps":0,"max_output_bytes":4096}',1000)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var version int
	if err = s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || int64(version) != SchemaVersion {
		t.Fatalf("version %d err %v", version, err)
	}
	routine, revision, err := s.InspectRoutine(context.Background(), "work", "rt_legacy")
	if err != nil {
		t.Fatal(err)
	}
	if routine.Name != "legacy" || revision.ScheduleKind != "daily" || len(revision.Steps) != 1 {
		t.Fatalf("v7 routine data did not survive migration %+v %+v", routine, revision)
	}
	if revision.EventTrigger != nil {
		t.Fatal("legacy revision gained an event trigger")
	}
	cursor, err := s.InspectEventCursor(context.Background(), "rt_legacy")
	if err == nil {
		t.Fatalf("legacy routine unexpectedly has an event cursor %+v", cursor)
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unexpected cursor error %v", err)
	}
	requireReopenClean(t, path)
}

func TestEventPollCommitRequiresBaselineFirst(t *testing.T) {
	s := openEventStore(t)
	connection := registerEventConnection(t, s)
	grant := grantEventPolling(t, s, connection)
	routine, _ := createEventRoutine2(t, s, connection, grant)
	enableEventRoutine(t, s, routine.RoutineID, 1)
	trigger := eventTriggerSpec(connection, grant)
	if _, err := s.EnsureEventCursor(context.Background(), routine.RoutineID, *trigger, 4001); err != nil {
		t.Fatal(err)
	}
	snapshot := eventSnapshotFor(t, s, routine.RoutineID, trigger.ConnectionID)
	event := polledFailure(trigger, 101, 1, RoutineScreeningPassEvent)
	_, err := s.CommitEventPoll(context.Background(), EventPollCommit{RoutineID: routine.RoutineID, Snapshot: snapshot, Now: 4010, PollSeconds: 60, Events: []PolledEvent{event}, NewCursor: "101"})
	if err == nil || !strings.Contains(err.Error(), "baseline") {
		t.Fatalf("catch-up commit without baseline did not fail closed: %v", err)
	}
}
