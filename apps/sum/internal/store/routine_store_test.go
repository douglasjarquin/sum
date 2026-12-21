package store

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func openRoutineStore(t *testing.T) *Store {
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

func routineConnectionFixture(t *testing.T, s *Store) (Connection, ConnectionGrant) {
	t.Helper()
	connection, err := s.RegisterConnection(context.Background(), ConnectionSpec{Provider: "notion", AccountID: "acct-1", AccountLabel: "Operations", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: "http://127.0.0.1:9", SupportedActions: []string{"notion.append_brief", "notion.update_page", "notion.read_page"}, EventCapabilities: []string{}}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := s.GrantConnection(context.Background(), GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "notion.append_brief", TargetScope: TargetScope{PageID: "page-1"}, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 1001)
	if err != nil {
		t.Fatal(err)
	}
	return connection, grant
}

func routineSpecFixture(connection Connection, grant ConnectionGrant) RoutineSpec {
	return RoutineSpec{
		Name:                 "weekday-operations-brief",
		ScheduleKind:         RoutineScheduleDaily,
		Schedule:             RoutineScheduleSpec{Timezone: "UTC", Weekdays: []string{}, Hour: 9, Minute: 30},
		OriginatingAuthority: "thread:test",
		CreatedBy:            "owner",
		Prompt:               "Write the operations brief.",
		Steps: []RoutineStepSpec{{
			StepID:       "append_brief",
			Kind:         RoutineStepGatewayCall,
			ConnectionID: connection.ConnectionID,
			ActionID:     "notion.append_brief",
			Input:        jsontext.Value(`{"page_id":"page-1","content":"hello"}`),
		}},
		PermittedConnections: []RoutineConnectionBinding{{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "notion.append_brief", TargetScope: TargetScope{PageID: "page-1"}, GrantID: grant.GrantID}},
		SpendPolicy:          RoutineSpendPolicy{Route: "none", PaidFallback: "denied", MaxEngineSteps: 0, MaxOutputBytes: 1024},
	}
}

func createEnabledRoutineFixture(t *testing.T, s *Store, nextFireAt int64) (Routine, RoutineRevision, Connection, ConnectionGrant) {
	t.Helper()
	connection, grant := routineConnectionFixture(t, s)
	routine, revision, err := s.CreateRoutine(context.Background(), "work", "create-routine-1", routineSpecFixture(connection, grant), 1002)
	if err != nil {
		t.Fatal(err)
	}
	routine, err = s.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, nextFireAt, 1003)
	if err != nil {
		t.Fatal(err)
	}
	return routine, revision, connection, grant
}

func TestRoutineCreatePreviewEnableAndImmutableRevision(t *testing.T) {
	s := openRoutineStore(t)
	connection, grant := routineConnectionFixture(t, s)
	spec := routineSpecFixture(connection, grant)
	routine, revision, err := s.CreateRoutine(context.Background(), "work", "create-routine-1", spec, 1002)
	if err != nil {
		t.Fatal(err)
	}
	if routine.State != RoutineDraft || routine.NextFireAt != 0 || revision.Revision != 1 || len(revision.Steps) != 1 || revision.Steps == nil || revision.PermittedConnections == nil || revision.Schedule.Weekdays == nil {
		t.Fatalf("draft routine/revision invalid: %+v %+v", routine, revision)
	}
	again, againRevision, err := s.CreateRoutine(context.Background(), "work", "create-routine-1", spec, 1003)
	if err != nil || again.RoutineID != routine.RoutineID || againRevision.Revision != 1 {
		t.Fatalf("create idempotency failed: %+v %+v %v", again, againRevision, err)
	}
	conflictingCreate := spec
	conflictingCreate.Name = "conflicting-create"
	if _, _, err = s.CreateRoutine(context.Background(), "work", "create-routine-1", conflictingCreate, 1003); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting create request err=%v", err)
	}
	routine, err = s.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, 2000, 1004)
	if err != nil {
		t.Fatal(err)
	}
	if routine.State != RoutineEnabled || routine.NextFireAt != 2000 {
		t.Fatalf("enabled routine=%+v", routine)
	}

	revisedSpec := spec
	revisedSpec.Name = "renamed-operations-brief"
	revised, revisedRevision, err := s.ReviseRoutine(context.Background(), "work", "revise-routine-1", routine.RoutineID, 1, revisedSpec, 1005)
	if err != nil {
		t.Fatal(err)
	}
	repeatRevised, repeatRevision, err := s.ReviseRoutine(context.Background(), "work", "revise-routine-1", routine.RoutineID, 1, revisedSpec, 1006)
	if err != nil || repeatRevised.RoutineID != routine.RoutineID || repeatRevision.Revision != revisedRevision.Revision {
		t.Fatalf("revise idempotency failed: %+v %+v %v", repeatRevised, repeatRevision, err)
	}
	conflictingRevise := revisedSpec
	conflictingRevise.Name = "conflicting-revise"
	if _, _, err = s.ReviseRoutine(context.Background(), "work", "revise-routine-1", routine.RoutineID, 1, conflictingRevise, 1006); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting revise request err=%v", err)
	}
	if revised.State != RoutinePaused || revised.CurrentRevision != 2 || revised.NextFireAt != 0 || revisedRevision.Revision != 2 {
		t.Fatalf("revision did not pause safely: %+v %+v", revised, revisedRevision)
	}
	_, originalRevision, err := s.InspectRoutine(context.Background(), "work", routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if originalRevision.Revision != 2 {
		t.Fatalf("current revision inspection unexpected: %+v", originalRevision)
	}
	var revisionCount int
	if err = s.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM routine_revisions WHERE routine_id=? AND revision=1`, routine.RoutineID).Scan(&revisionCount); err != nil || revisionCount != 1 {
		t.Fatalf("immutable prior revision count=%d err=%v", revisionCount, err)
	}
}

func TestRoutinePlanningOverlapAndManualIdempotency(t *testing.T) {
	s := openRoutineStore(t)
	routine, _, _, _ := createEnabledRoutineFixture(t, s, 2000)
	planned, err := s.PlanScheduledOccurrence(context.Background(), ScheduledOccurrencePlan{RoutineID: routine.RoutineID, Revision: 1, DueAt: 2000, Now: 2000, MissedCount: 0, NextFireAt: 3000})
	if err != nil || !planned.Created || planned.Occurrence.State != RoutineOccurrencePending {
		t.Fatalf("planned=%+v err=%v", planned, err)
	}
	run, admitted, err := s.AdmitRoutineOccurrence(context.Background(), planned.Occurrence.OccurrenceID, 2001)
	if err != nil || !admitted || run.State != RoutineRunRunning {
		t.Fatalf("admit run=%+v admitted=%v err=%v", run, admitted, err)
	}

	second, err := s.PlanScheduledOccurrence(context.Background(), ScheduledOccurrencePlan{RoutineID: routine.RoutineID, Revision: 1, DueAt: 3000, Now: 3000, MissedCount: 0, NextFireAt: 4000})
	if err != nil || !second.Created || second.Occurrence.OccurrenceID == planned.Occurrence.OccurrenceID {
		t.Fatalf("second planned=%+v err=%v", second, err)
	}
	third, err := s.PlanScheduledOccurrence(context.Background(), ScheduledOccurrencePlan{RoutineID: routine.RoutineID, Revision: 1, DueAt: 4000, Now: 4000, MissedCount: 0, NextFireAt: 5000})
	if err != nil {
		t.Fatal(err)
	}
	if third.Created || !third.Coalesced || third.Occurrence.OccurrenceID != second.Occurrence.OccurrenceID || third.Occurrence.CoalescedCount != 1 {
		t.Fatalf("coalesced planned=%+v", third)
	}
	occurrences, err := s.ListRoutineOccurrences(context.Background(), routine.RoutineID, 10)
	if err != nil || len(occurrences) != 2 {
		t.Fatalf("overlap created %d occurrences: %+v %v", len(occurrences), occurrences, err)
	}

	manual, err := s.PlanManualOccurrence(context.Background(), "work", routine.RoutineID, "manual-1", 4100)
	if err != nil {
		t.Fatal(err)
	}
	if manual.Created || !manual.Coalesced || manual.Occurrence.OccurrenceID != second.Occurrence.OccurrenceID {
		t.Fatalf("manual coalescing under overlap cap=%+v", manual)
	}
	manualAgain, err := s.PlanManualOccurrence(context.Background(), "work", routine.RoutineID, "manual-1", 4200)
	if err != nil || manualAgain.Occurrence.OccurrenceID != manual.Occurrence.OccurrenceID {
		t.Fatalf("manual idempotency=%+v err=%v", manualAgain, err)
	}
	inspected, _, err := s.InspectRoutine(context.Background(), "work", routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if inspected.NextFireAt != 5000 {
		t.Fatalf("manual run changed scheduled next fire to %d", inspected.NextFireAt)
	}
}

func TestManualOccurrenceCreatesDeterministicOccurrenceAndDoesNotSkipSchedule(t *testing.T) {
	s := openRoutineStore(t)
	routine, _, _, _ := createEnabledRoutineFixture(t, s, 9000)
	manual, err := s.PlanManualOccurrence(context.Background(), "work", routine.RoutineID, "manual-clean", 5000)
	if err != nil || !manual.Created || manual.Occurrence.TriggerKind != RoutineTriggerManual || manual.Occurrence.ManualRequestID != "manual-clean" {
		t.Fatalf("manual planned=%+v err=%v", manual, err)
	}
	again, err := s.PlanManualOccurrence(context.Background(), "work", routine.RoutineID, "manual-clean", 5100)
	if err != nil || again.Created || again.Occurrence.OccurrenceID != manual.Occurrence.OccurrenceID {
		t.Fatalf("manual replay=%+v err=%v", again, err)
	}
	if _, err = s.PlanManualOccurrence(context.Background(), "ops", routine.RoutineID, "manual-wrong-space", 5100); err == nil {
		t.Fatal("manual run crossed into another space")
	}
	routine, _, err = s.InspectRoutine(context.Background(), "work", routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if routine.NextFireAt != 9000 {
		t.Fatalf("manual next fire=%d", routine.NextFireAt)
	}
}

func TestRevisionChangeSkipsPendingOccurrenceWithoutReplayingOldRevision(t *testing.T) {
	s := openRoutineStore(t)
	routine, revision, connection, grant := createEnabledRoutineFixture(t, s, 2000)
	planned, err := s.PlanManualOccurrence(context.Background(), "work", routine.RoutineID, "manual-before-revision", 1500)
	if err != nil || !planned.Created {
		t.Fatalf("manual before revision=%+v err=%v", planned, err)
	}
	revisedSpec := routineSpecFixture(connection, grant)
	revisedSpec.Prompt = "Write the revised operations brief."
	routine, nextRevision, err := s.ReviseRoutine(context.Background(), "work", "revise-routine-pending", routine.RoutineID, revision.Revision, revisedSpec, 1600)
	if err != nil || routine.State != RoutinePaused || nextRevision.Revision != 2 {
		t.Fatalf("revision pause=%+v %+v err=%v", routine, nextRevision, err)
	}
	occurrence, err := s.InspectRoutineOccurrence(context.Background(), planned.Occurrence.OccurrenceID)
	if err != nil || occurrence.State != RoutineOccurrenceSkipped || occurrence.DeliveryState != RoutineDeliveryFailed {
		t.Fatalf("superseded occurrence=%+v %v", occurrence, err)
	}
	deliveries, err := s.ListRoutineDeliveries(context.Background(), routine.RoutineID, 10)
	if err != nil || len(deliveries) != 1 || deliveries[0].State != RoutineDeliveryFailed {
		t.Fatalf("superseded deliveries=%+v %v", deliveries, err)
	}
	if _, err = s.EnableRoutine(context.Background(), "work", routine.RoutineID, nextRevision.Revision, 3000, 1700); err != nil {
		t.Fatal(err)
	}
	run, admitted, err := s.AdmitRoutineOccurrence(context.Background(), planned.Occurrence.OccurrenceID, 1800)
	if err != nil || admitted || run.RunID != 0 {
		t.Fatalf("superseded occurrence admitted run=%+v admitted=%v err=%v", run, admitted, err)
	}
}

func TestPauseResumeAndDeleteRetainEvidence(t *testing.T) {
	s := openRoutineStore(t)
	routine, _, _, _ := createEnabledRoutineFixture(t, s, 2000)
	planned, err := s.PlanScheduledOccurrence(context.Background(), ScheduledOccurrencePlan{RoutineID: routine.RoutineID, Revision: 1, DueAt: 2000, Now: 2000, NextFireAt: 3000})
	if err != nil {
		t.Fatal(err)
	}
	run, admitted, err := s.AdmitRoutineOccurrence(context.Background(), planned.Occurrence.OccurrenceID, 2001)
	if err != nil || !admitted {
		t.Fatalf("admit=%v %v", admitted, err)
	}
	paused, err := s.PauseRoutine(context.Background(), "work", routine.RoutineID, 1, 2100)
	if err != nil {
		t.Fatal(err)
	}
	if paused.State != RoutinePaused || paused.NextFireAt != 0 {
		t.Fatalf("paused=%+v", paused)
	}
	detail, err := s.InspectRoutineRun(context.Background(), run.RunID)
	if err != nil || detail.Run.State != RoutineRunRunning {
		t.Fatalf("pause did not retain active run: %+v %v", detail.Run, err)
	}
	if _, err = s.InspectRoutineRunInSpace(context.Background(), "ops", run.RunID); err == nil {
		t.Fatal("run inspection crossed into another space")
	}
	resumed, err := s.ResumeRoutine(context.Background(), "work", routine.RoutineID, 1, 10000, 2200)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.State != RoutineEnabled || resumed.NextFireAt != 10000 {
		t.Fatalf("resume did not skip paused interval: %+v", resumed)
	}
	if err = s.FinishRoutineRun(context.Background(), run.RunID, RoutineRunCompleted, "# brief", "", 2300); err != nil {
		t.Fatal(err)
	}
	deleted, err := s.DeleteRoutine(context.Background(), "work", routine.RoutineID, 1, 2400)
	if err != nil {
		t.Fatal(err)
	}
	if deleted.State != RoutineDeleted || deleted.NextFireAt != 0 {
		t.Fatalf("deleted=%+v", deleted)
	}
	detail, err = s.InspectRoutineRun(context.Background(), run.RunID)
	if err != nil || detail.Run.State != RoutineRunCompleted || detail.Run.ResultID == 0 || len(detail.Steps) != 1 {
		t.Fatalf("delete lost run evidence: %+v %v", detail, err)
	}
	deliveries, err := s.ListRoutineDeliveries(context.Background(), routine.RoutineID, 10)
	if err != nil || len(deliveries) != 1 || deliveries[0].State != RoutineDeliveryDelivered {
		t.Fatalf("delete lost delivery evidence: %+v %v", deliveries, err)
	}
}

func TestPauseAllRoutinesSupportsHostWideAndSingleSpaceScopes(t *testing.T) {
	s := openRoutineStore(t)
	connection, grant := routineConnectionFixture(t, s)
	createEnabled := func(space, name string) (Routine, RoutineRevision) {
		spec := routineSpecFixture(connection, grant)
		spec.Name = name
		routine, revision, err := s.CreateRoutine(context.Background(), space, "create-"+space+"-"+name, spec, 1002)
		if err != nil {
			t.Fatal(err)
		}
		routine, err = s.EnableRoutine(context.Background(), space, routine.RoutineID, revision.Revision, 2000, 1003)
		if err != nil {
			t.Fatal(err)
		}
		return routine, revision
	}
	workRoutine, workRevision := createEnabled("work", "work-routine")
	otherRoutine, otherRevision := createEnabled("ops", "ops-routine")
	paused, err := s.PauseAllRoutines(context.Background(), "", 1200)
	if err != nil || len(paused) != 2 {
		t.Fatalf("host-wide pause all=%+v err=%v", paused, err)
	}
	for _, routine := range paused {
		if routine.State != RoutinePaused || routine.NextFireAt != 0 {
			t.Fatalf("host-wide paused routine=%+v", routine)
		}
	}
	if _, err = s.ResumeRoutine(context.Background(), "work", workRoutine.RoutineID, workRevision.Revision, 2500, 1300); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ResumeRoutine(context.Background(), "ops", otherRoutine.RoutineID, otherRevision.Revision, 2500, 1300); err != nil {
		t.Fatal(err)
	}
	paused, err = s.PauseAllRoutines(context.Background(), "work", 1400)
	if err != nil || len(paused) != 1 || paused[0].RoutineID != workRoutine.RoutineID {
		t.Fatalf("space pause all=%+v err=%v", paused, err)
	}
	other, _, err := s.InspectRoutine(context.Background(), "ops", otherRoutine.RoutineID)
	if err != nil || other.State != RoutineEnabled {
		t.Fatalf("space pause affected other space=%+v %v", other, err)
	}
}

func TestRoutineRejectsTaskScopedGrantAtCreation(t *testing.T) {
	s := openRoutineStore(t)
	connection, err := s.RegisterConnection(context.Background(), ConnectionSpec{Provider: "notion", AccountID: "acct-1", AccountLabel: "Account", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: "http://127.0.0.1:9", SupportedActions: []string{"notion.append_brief"}, EventCapabilities: []string{}}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := s.GrantConnection(context.Background(), GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "notion.append_brief", TargetScope: TargetScope{PageID: "page-1"}, GrantKind: "task", TaskID: 7, AttemptID: 8, GrantedBy: "owner", OriginatingAuthority: "test"}, 1001)
	if err != nil {
		t.Fatal(err)
	}
	spec := routineSpecFixture(connection, grant)
	if _, _, err = s.CreateRoutine(context.Background(), "work", "routine-create-task-grant", spec, 1002); !errors.Is(err, ErrRoutineBindingInvalid) {
		t.Fatalf("task-scoped grant create err=%v", err)
	}
}

func TestAccountReplacementInvalidatesRoutineBindingFailClosed(t *testing.T) {
	s := openRoutineStore(t)
	routine, _, connection, _ := createEnabledRoutineFixture(t, s, 2000)
	planned, err := s.PlanScheduledOccurrence(context.Background(), ScheduledOccurrencePlan{RoutineID: routine.RoutineID, Revision: 1, DueAt: 2000, Now: 2000, NextFireAt: 3000})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.ReplaceConnectionAccount(context.Background(), connection.ConnectionID, ConnectionSpec{Provider: "notion", AccountID: "acct-2", AccountLabel: "Replacement", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: "http://127.0.0.1:9", SupportedActions: []string{"notion.append_brief"}, EventCapabilities: []string{}}, 2100)
	if err != nil {
		t.Fatal(err)
	}
	_, admitted, err := s.AdmitRoutineOccurrence(context.Background(), planned.Occurrence.OccurrenceID, 2200)
	if !errors.Is(err, ErrRoutineBindingInvalid) || admitted {
		t.Fatalf("admission after replacement admitted=%v err=%v", admitted, err)
	}
	occurrence, err := s.InspectRoutineOccurrence(context.Background(), planned.Occurrence.OccurrenceID)
	if err != nil {
		t.Fatal(err)
	}
	if occurrence.State != RoutineOccurrenceFailed || occurrence.DeliveryState != RoutineDeliveryFailed || occurrence.RunID != 0 {
		t.Fatalf("occurrence after replacement=%+v", occurrence)
	}
	routine, _, err = s.InspectRoutine(context.Background(), "work", routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if routine.State != RoutinePaused || routine.NextFireAt != 0 {
		t.Fatalf("routine did not pause fail-closed: %+v", routine)
	}
}

func TestBurstTicksBeforeAdmissionUseOneQueuedOccurrenceAndThenCoalesce(t *testing.T) {
	s := openRoutineStore(t)
	routine, _, _, _ := createEnabledRoutineFixture(t, s, 2000)
	first, err := s.PlanScheduledOccurrence(context.Background(), ScheduledOccurrencePlan{RoutineID: routine.RoutineID, Revision: 1, DueAt: 2000, Now: 2000, NextFireAt: 3000})
	if err != nil || !first.Created {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	second, err := s.PlanScheduledOccurrence(context.Background(), ScheduledOccurrencePlan{RoutineID: routine.RoutineID, Revision: 1, DueAt: 3000, Now: 3000, NextFireAt: 4000})
	if err != nil || !second.Created || second.Occurrence.OccurrenceID == first.Occurrence.OccurrenceID {
		t.Fatalf("second=%+v err=%v", second, err)
	}
	third, err := s.PlanScheduledOccurrence(context.Background(), ScheduledOccurrencePlan{RoutineID: routine.RoutineID, Revision: 1, DueAt: 4000, Now: 4000, MissedCount: 2, NextFireAt: 5000})
	if err != nil || third.Created || !third.Coalesced || third.Occurrence.OccurrenceID != second.Occurrence.OccurrenceID || third.Occurrence.CoalescedCount != 1 || third.Occurrence.PlannedAt != 4000 || third.Occurrence.MissedCount != 2 {
		t.Fatalf("third=%+v err=%v", third, err)
	}
	manual, err := s.PlanManualOccurrence(context.Background(), "work", routine.RoutineID, "manual-burst", 4100)
	if err != nil || manual.Created || !manual.Coalesced || manual.Occurrence.OccurrenceID != second.Occurrence.OccurrenceID || manual.Occurrence.CoalescedCount != 2 || manual.Occurrence.PlannedAt != 4100 {
		t.Fatalf("manual burst=%+v err=%v", manual, err)
	}
	occurrences, err := s.ListRoutineOccurrences(context.Background(), routine.RoutineID, 10)
	if err != nil || len(occurrences) != 2 {
		t.Fatalf("burst occurrence count=%d %+v %v", len(occurrences), occurrences, err)
	}
	inspected, _, err := s.InspectRoutine(context.Background(), "work", routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if inspected.NextFireAt != 5000 {
		t.Fatalf("burst did not advance next fire atomically: %+v", inspected)
	}
}

func TestRoutineSynthesisAdmissionSpecSurvivesImmutableRevisionStorage(t *testing.T) {
	s := openRoutineStore(t)
	connection, grant := routineConnectionFixture(t, s)
	spec := routineSpecFixture(connection, grant)
	spec.Steps = []RoutineStepSpec{{StepID: "synthesize", Kind: RoutineStepEngineSynthesize, Template: "Summarize the source"}}
	spec.PermittedConnections = []RoutineConnectionBinding{}
	spec.Cwd = t.TempDir()
	spec.SpendPolicy = RoutineSpendPolicy{Route: "included-allowance", PaidFallback: "denied", MaxEngineSteps: 1, MaxOutputBytes: 4096, AdmissionRole: "worker", AdmissionPolicyPath: filepath.Join(t.TempDir(), "policy.json"), AdmissionCoordination: filepath.Join(t.TempDir(), "admission"), AdmissionPreference: "balance-included-capacity", AdmissionRequire: []string{"code"}}
	routine, revision, err := s.CreateRoutine(context.Background(), "work", "create-synthesis-admission", spec, 1002)
	if err != nil {
		t.Fatal(err)
	}
	if revision.SpendPolicy.AdmissionRole != "worker" || revision.SpendPolicy.AdmissionPolicyPath != spec.SpendPolicy.AdmissionPolicyPath || revision.SpendPolicy.AdmissionCoordination != spec.SpendPolicy.AdmissionCoordination || len(revision.SpendPolicy.AdmissionRequire) != 1 || revision.SpendPolicy.AdmissionRequire[0] != "code" {
		t.Fatalf("admission policy did not survive immutable storage: %+v", revision.SpendPolicy)
	}
	if revision.Cwd != spec.Cwd {
		t.Fatalf("execution checkout did not survive immutable storage: %+v", revision)
	}
	_, inspected, err := s.InspectRoutine(context.Background(), "work", routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if inspected.SpendPolicy.AdmissionRole != "worker" || inspected.SpendPolicy.AdmissionPreference != "balance-included-capacity" {
		t.Fatalf("inspection lost admission policy: %+v", inspected.SpendPolicy)
	}
}

func TestRoutineSpecValidationRejectsUnsafeDrafts(t *testing.T) {
	s := openRoutineStore(t)
	connection, grant := routineConnectionFixture(t, s)
	base := routineSpecFixture(connection, grant)
	cases := map[string]func(*RoutineSpec){
		"event schedule is reserved": func(spec *RoutineSpec) {
			spec.ScheduleKind = RoutineScheduleEvent
		},
		"action outside slice catalog": func(spec *RoutineSpec) {
			spec.Steps[0].ActionID = "github.issue.read"
		},
		"duplicate connection action binding": func(spec *RoutineSpec) {
			spec.PermittedConnections = append(spec.PermittedConnections, spec.PermittedConnections[0])
		},
		"non object gateway input": func(spec *RoutineSpec) {
			spec.Steps[0].Input = jsontext.Value(`"page-1"`)
		},
		"paid fallback is not denied": func(spec *RoutineSpec) {
			spec.SpendPolicy.PaidFallback = "allowed"
		},
		"engine steps exceed spend boundary": func(spec *RoutineSpec) {
			spec.Steps = append(spec.Steps, RoutineStepSpec{StepID: "synthesize", Kind: RoutineStepEngineSynthesize, Template: "Summarize"})
			spec.Cwd = "/tmp"
			spec.SpendPolicy.Route = "included-allowance"
			spec.SpendPolicy.MaxEngineSteps = 0
			spec.SpendPolicy.AdmissionRole = "worker"
			spec.SpendPolicy.AdmissionPolicyPath = "/tmp/policy.json"
		},
		"engine synthesis requires included allowance": func(spec *RoutineSpec) {
			spec.Steps = append(spec.Steps, RoutineStepSpec{StepID: "synthesize", Kind: RoutineStepEngineSynthesize, Template: "Summarize"})
			spec.Cwd = "/tmp"
			spec.SpendPolicy.MaxEngineSteps = 1
			spec.SpendPolicy.AdmissionRole = "worker"
			spec.SpendPolicy.AdmissionPolicyPath = "/tmp/policy.json"
		},
		"engine synthesis requires admission authority": func(spec *RoutineSpec) {
			spec.Steps = append(spec.Steps, RoutineStepSpec{StepID: "synthesize", Kind: RoutineStepEngineSynthesize, Template: "Summarize"})
			spec.Cwd = "/tmp"
			spec.SpendPolicy.Route = "included-allowance"
			spec.SpendPolicy.MaxEngineSteps = 1
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			spec := base
			spec.Steps = append([]RoutineStepSpec{}, base.Steps...)
			spec.PermittedConnections = append([]RoutineConnectionBinding{}, base.PermittedConnections...)
			mutate(&spec)
			if _, _, err := s.CreateRoutine(context.Background(), "work", "invalid-"+name, spec, 1002); err == nil {
				t.Fatalf("invalid routine spec was accepted: %+v", spec)
			}
		})
	}
	nullSlices := base
	nullSlices.Steps = nil
	if _, _, err := s.CreateRoutine(context.Background(), "work", "invalid-null-slices", nullSlices, 1002); err == nil {
		t.Fatal("routine with a null steps slice was accepted")
	}
}

func TestRoutineNamesAreUniqueOnlyWhileLiveInOneSpace(t *testing.T) {
	s := openRoutineStore(t)
	connection, grant := routineConnectionFixture(t, s)
	spec := routineSpecFixture(connection, grant)
	first, firstRevision, err := s.CreateRoutine(context.Background(), "work", "name-first", spec, 1002)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.CreateRoutine(context.Background(), "operations", "name-other-space", spec, 1003); err != nil {
		t.Fatalf("same live name in another space was rejected: %v", err)
	}
	if _, _, err = s.CreateRoutine(context.Background(), "work", "name-duplicate", spec, 1004); err == nil {
		t.Fatal("duplicate live routine name in one space was accepted")
	}
	if _, err = s.DeleteRoutine(context.Background(), "work", first.RoutineID, firstRevision.Revision, 1005); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.CreateRoutine(context.Background(), "work", "name-after-delete", spec, 1006); err != nil {
		t.Fatalf("routine name was not reusable after delete: %v", err)
	}
}

func TestRoutineAdmissionFailureRollsBackOccurrenceRunAndDelivery(t *testing.T) {
	s := openRoutineStore(t)
	routine, _, _, _ := createEnabledRoutineFixture(t, s, 2000)
	planned, err := s.PlanScheduledOccurrence(context.Background(), ScheduledOccurrencePlan{RoutineID: routine.RoutineID, Revision: 1, DueAt: 2000, Now: 2000, MissedCount: 0, NextFireAt: 3000})
	if err != nil || !planned.Created {
		t.Fatalf("planned=%+v err=%v", planned, err)
	}
	if _, err = s.db.ExecContext(context.Background(), `CREATE TRIGGER fail_routine_delivery_update BEFORE UPDATE ON routine_deliveries BEGIN SELECT RAISE(ABORT,'injected delivery update failure'); END`); err != nil {
		t.Fatal(err)
	}
	_, admitted, admitErr := s.AdmitRoutineOccurrence(context.Background(), planned.Occurrence.OccurrenceID, 2001)
	if admitErr == nil || admitted {
		t.Fatalf("injected admission failure admitted=%v err=%v", admitted, admitErr)
	}
	occurrence, err := s.InspectRoutineOccurrence(context.Background(), planned.Occurrence.OccurrenceID)
	if err != nil {
		t.Fatal(err)
	}
	if occurrence.State != RoutineOccurrencePending || occurrence.DeliveryState != RoutineDeliveryPending || occurrence.TaskID != 0 || occurrence.RunID != 0 {
		t.Fatalf("admission failure was not rolled back: %+v", occurrence)
	}
	for _, query := range []string{
		`SELECT COUNT(*) FROM work_tasks`,
		`SELECT COUNT(*) FROM routine_runs`,
		`SELECT COUNT(*) FROM routine_steps`,
	} {
		var count int
		if err = s.db.QueryRowContext(context.Background(), query).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s count=%d err=%v", query, count, err)
		}
	}
	var deliveryState string
	var attempts int64
	if err = s.db.QueryRowContext(context.Background(), `SELECT state,attempts FROM routine_deliveries WHERE occurrence_id=?`, planned.Occurrence.OccurrenceID).Scan(&deliveryState, &attempts); err != nil {
		t.Fatal(err)
	}
	if deliveryState != RoutineDeliveryPending || attempts != 0 {
		t.Fatalf("delivery failure was not rolled back: state=%s attempts=%d", deliveryState, attempts)
	}
	if _, err = s.db.ExecContext(context.Background(), `DROP TRIGGER fail_routine_delivery_update`); err != nil {
		t.Fatal(err)
	}
	run, admitted, err := s.AdmitRoutineOccurrence(context.Background(), planned.Occurrence.OccurrenceID, 2002)
	if err != nil || !admitted || run.RunID == 0 {
		t.Fatalf("admission after removing injected failure: run=%+v admitted=%v err=%v", run, admitted, err)
	}
	occurrence, err = s.InspectRoutineOccurrence(context.Background(), planned.Occurrence.OccurrenceID)
	if err != nil {
		t.Fatal(err)
	}
	if occurrence.State != RoutineOccurrenceAdmitted || occurrence.DeliveryState != RoutineDeliveryDelivered || occurrence.TaskID == 0 || occurrence.RunID != run.RunID {
		t.Fatalf("admission after rollback did not link evidence exactly once: %+v", occurrence)
	}
}

func TestIntervalCreateAndReviseRequestsAreIdempotentAcrossRetryTime(t *testing.T) {
	s := openRoutineStore(t)
	connection, grant := routineConnectionFixture(t, s)
	spec := routineSpecFixture(connection, grant)
	spec.ScheduleKind = RoutineScheduleInterval
	spec.Schedule = RoutineScheduleSpec{Timezone: "UTC", Weekdays: []string{}, IntervalSeconds: 60}
	routine, revision, err := s.CreateRoutine(context.Background(), "work", "create-interval-idempotent", spec, 1002)
	if err != nil {
		t.Fatal(err)
	}
	if revision.Schedule.AnchorAt != 1002 {
		t.Fatalf("initial anchor=%d want 1002", revision.Schedule.AnchorAt)
	}
	again, againRevision, err := s.CreateRoutine(context.Background(), "work", "create-interval-idempotent", spec, 2000)
	if err != nil || again.RoutineID != routine.RoutineID || againRevision.Schedule.AnchorAt != 1002 {
		t.Fatalf("interval create retry: %+v %+v %v", again, againRevision, err)
	}
	revisedSpec := spec
	revisedSpec.Prompt = "Revise the interval routine."
	revised, revisedRevision, err := s.ReviseRoutine(context.Background(), "work", "revise-interval-idempotent", routine.RoutineID, 1, revisedSpec, 2001)
	if err != nil {
		t.Fatal(err)
	}
	if revisedRevision.Schedule.AnchorAt != 2001 {
		t.Fatalf("revised anchor=%d want 2001", revisedRevision.Schedule.AnchorAt)
	}
	againRevised, againRevision, err := s.ReviseRoutine(context.Background(), "work", "revise-interval-idempotent", routine.RoutineID, 1, revisedSpec, 3000)
	if err != nil || againRevised.RoutineID != revised.RoutineID || againRevision.Revision != revisedRevision.Revision || againRevision.Schedule.AnchorAt != 2001 {
		t.Fatalf("interval revise retry: %+v %+v %v", againRevised, againRevision, err)
	}
	if _, _, err = s.ReviseRoutine(context.Background(), "work", "revise-interval-idempotent", routine.RoutineID, 2, revisedSpec, 3001); !errors.Is(err, ErrConflict) {
		t.Fatalf("revise retry with a different expected revision err=%v", err)
	}
}

func TestScheduledOccurrencePlanningIsIdempotentAfterAdvance(t *testing.T) {
	s := openRoutineStore(t)
	routine, _, _, _ := createEnabledRoutineFixture(t, s, 2000)
	plan := ScheduledOccurrencePlan{RoutineID: routine.RoutineID, Revision: 1, DueAt: 2000, Now: 2000, MissedCount: 0, NextFireAt: 3000}
	first, err := s.PlanScheduledOccurrence(context.Background(), plan)
	if err != nil || !first.Created {
		t.Fatalf("first plan=%+v err=%v", first, err)
	}
	retry, err := s.PlanScheduledOccurrence(context.Background(), plan)
	if err != nil {
		t.Fatal(err)
	}
	if retry.Created || retry.Coalesced || retry.Occurrence.OccurrenceID != first.Occurrence.OccurrenceID {
		t.Fatalf("scheduled planning retry=%+v first=%+v", retry, first)
	}
	occurrences, err := s.ListRoutineOccurrences(context.Background(), routine.RoutineID, 10)
	if err != nil || len(occurrences) != 1 {
		t.Fatalf("scheduled retry occurrences=%+v err=%v", occurrences, err)
	}
}

func TestRoutineStepTransitionsRejectStaleStatesWithoutCorruptingRun(t *testing.T) {
	s := openRoutineStore(t)
	routine, _, _, _ := createEnabledRoutineFixture(t, s, 2000)
	planned, err := s.PlanManualOccurrence(context.Background(), "work", routine.RoutineID, "manual-stale-step", 1999)
	if err != nil || !planned.Created {
		t.Fatalf("manual plan=%+v err=%v", planned, err)
	}
	run, admitted, err := s.AdmitRoutineOccurrence(context.Background(), planned.Occurrence.OccurrenceID, 2000)
	if err != nil || !admitted {
		t.Fatalf("admit run=%+v admitted=%v err=%v", run, admitted, err)
	}
	if err = s.CompleteRoutineStep(context.Background(), run.RunID, 0, jsontext.Value(`{"applied":true}`), jsontext.Value(`{"receipt":true}`), "ac_completed", 2001); err != nil {
		t.Fatal(err)
	}
	if err = s.SetRoutineStepUncertain(context.Background(), run.RunID, 0, "ac_completed", "should not apply", 2002); !errors.Is(err, ErrStale) {
		t.Fatalf("completed step uncertainty err=%v", err)
	}
	if err = s.SetRoutineStepWaitingQuestion(context.Background(), run.RunID, 0, "pq_stale", "ac_completed", 2002); !errors.Is(err, ErrStale) {
		t.Fatalf("completed step question wait err=%v", err)
	}
	if err = s.MarkRoutineStepFailed(context.Background(), run.RunID, 0, "should not apply", 2002); !errors.Is(err, ErrStale) {
		t.Fatalf("completed step failure err=%v", err)
	}
	detail, err := s.InspectRoutineRun(context.Background(), run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != RoutineRunRunning || detail.Steps[0].State != RoutineStepCompleted || detail.Steps[0].ErrorText != "" {
		t.Fatalf("stale transitions corrupted run or completed step: %+v %+v", detail.Run, detail.Steps[0])
	}
}

func TestValidateRoutineSpecRejectsUnboundedOrUnsafeFields(t *testing.T) {
	s := openRoutineStore(t)
	connection, grant := routineConnectionFixture(t, s)
	base := routineSpecFixture(connection, grant)
	cases := map[string]func(*RoutineSpec){
		"oversized gateway input": func(spec *RoutineSpec) {
			spec.Steps[0].Input = jsontext.Value(`{"page_id":"` + strings.Repeat("x", 64*1024) + `"}`)
		},
		"duplicate weekday": func(spec *RoutineSpec) {
			spec.ScheduleKind = RoutineScheduleWeekdays
			spec.Schedule.Weekdays = []string{"mon", "mon"}
		},
		"unbounded engine step allowance": func(spec *RoutineSpec) {
			spec.SpendPolicy.MaxEngineSteps = 33
		},
		"unsafe binding target": func(spec *RoutineSpec) {
			spec.PermittedConnections[0].TargetScope.PageID = "page\n1"
		},
		"oversized timezone": func(spec *RoutineSpec) {
			spec.Schedule.Timezone = strings.Repeat("UTC", 64)
		},
		"authority control text": func(spec *RoutineSpec) {
			spec.OriginatingAuthority = "thread\ninjected"
		},
	}
	for name, mutate := range cases {
		spec := base
		spec.Steps = append([]RoutineStepSpec{}, base.Steps...)
		spec.PermittedConnections = append([]RoutineConnectionBinding{}, base.PermittedConnections...)
		mutate(&spec)
		if err := validateRoutineSpec(spec); err == nil {
			t.Fatalf("%s unexpectedly validated", name)
		}
	}
	if err := validateRoutineSpec(base); err != nil {
		t.Fatalf("base routine spec rejected: %v", err)
	}
}
