package connections

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/mcptest"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type legacyMigrationFixture struct {
	store      *store.Store
	custody    *auth.FileCustody
	gateway    *Gateway
	connection store.Connection
	fake       *mcptest.Server
	ledger     *mcptest.Ledger
}

func execMigrationFixtureSQL(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("legacy fixture sql failed: %v\n%s", err, query)
	}
}

func newLegacySettlementMigrationFixture(t *testing.T) legacyMigrationFixture {
	t.Helper()
	fake := mcptest.NewNotion()
	t.Cleanup(fake.Close)
	ledger := mcptest.NewLedger()
	fake.Hook = ledger.Hook

	root := t.TempDir()
	path := filepath.Join(root, "state.sqlite")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := st.RegisterConnection(t.Context(), store.ConnectionSpec{Provider: "notion", AccountID: "acct-legacy", AccountLabel: "Legacy", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: fake.URL(), SupportedActions: []string{"notion.read_page", "notion.update_page"}, EventCapabilities: []string{}}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if err = st.Close(); err != nil {
		t.Fatal(err)
	}

	// Populate a complete v9-shaped waiting write and waiting read, then remove
	// the v10 settlement columns and v11 provenance additions, then reset
	// user_version. Reopening the store is therefore a real v9 -> v11 migration
	// rather than a fixture that starts life
	// with the new journal columns already present.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	execMigrationFixtureSQL(t, db, `INSERT INTO spaces(id,name) VALUES(1,'work')`)
	for _, row := range []struct {
		id    int64
		title string
	}{{1, "legacy waiting write"}, {2, "legacy waiting read"}} {
		execMigrationFixtureSQL(t, db, `INSERT INTO work_tasks(id,space_id,title,lifecycle,activity,start_policy,backlog_since,started_at,closed_at,closure_authority,closure_evidence,factory_repo,factory_issue,revision) VALUES(?,1,?,'active','running','on-request',NULL,1000,NULL,'','','',0,1)`, row.id, row.title)
	}
	for _, routine := range []struct{ id, name string }{{"rt_legacy_write", "legacy write"}, {"rt_legacy_read", "legacy read"}} {
		execMigrationFixtureSQL(t, db, `INSERT INTO routines(routine_id,space_id,name,state,current_revision,next_fire_at,last_planned_at,paused_at,deleted_at,created_at,updated_at) VALUES(?,1,?,'enabled',1,0,0,0,0,1000,1000)`, routine.id, routine.name)
		execMigrationFixtureSQL(t, db, `INSERT INTO routine_revisions(routine_id,revision,schedule_kind,schedule_spec_json,originating_authority,created_by,source_project,cwd,prompt,steps_json,permitted_connections_json,spend_policy_json,created_at) VALUES(?,1,'manual','{}','owner','owner','','','legacy','[]','[]','{}',1000)`, routine.id)
	}
	execMigrationFixtureSQL(t, db, `INSERT INTO routine_occurrences(occurrence_id,routine_id,revision,trigger_kind,planned_at,missed_count,coalesced_count,state,delivery_state,delivery_at,task_id,run_id,result_id,manual_request_id,created_at,updated_at) VALUES('ro_legacy_write','rt_legacy_write',1,'manual',1000,0,0,'waiting_question','delivered',1000,1,10,0,'',1000,1000)`)
	execMigrationFixtureSQL(t, db, `INSERT INTO routine_occurrences(occurrence_id,routine_id,revision,trigger_kind,planned_at,missed_count,coalesced_count,state,delivery_state,delivery_at,task_id,run_id,result_id,manual_request_id,created_at,updated_at) VALUES('ro_legacy_read','rt_legacy_read',1,'manual',1000,0,0,'waiting_question','delivered',1000,2,11,0,'',1000,1000)`)
	execMigrationFixtureSQL(t, db, `INSERT INTO routine_runs(run_id,occurrence_id,routine_id,revision,task_id,state,current_step_index,pending_question_id,result_id,error_text,started_at,finished_at) VALUES(10,'ro_legacy_write','rt_legacy_write',1,1,'waiting_question',0,'pq_legacy_write',0,'',1000,0)`)
	execMigrationFixtureSQL(t, db, `INSERT INTO routine_runs(run_id,occurrence_id,routine_id,revision,task_id,state,current_step_index,pending_question_id,result_id,error_text,started_at,finished_at) VALUES(11,'ro_legacy_read','rt_legacy_read',1,2,'waiting_question',0,'pq_legacy_read',0,'',1000,0)`)
	execMigrationFixtureSQL(t, db, `INSERT INTO routine_steps(run_id,step_index,step_id,kind,state,action_call_id,idempotency_key,output_json,receipt_json,error_text,dispatched_at,created_at,updated_at) VALUES(10,0,'write-step','write','waiting_question','ac_legacy_write','routine:10:step:write-step','{}','{}','',1000,1000,1000)`)
	execMigrationFixtureSQL(t, db, `INSERT INTO routine_steps(run_id,step_index,step_id,kind,state,action_call_id,idempotency_key,output_json,receipt_json,error_text,dispatched_at,created_at,updated_at) VALUES(11,0,'read-step','read','waiting_question','','routine:11:step:read-step','{}','{}','',1000,1000,1000)`)
	execMigrationFixtureSQL(t, db, `INSERT INTO action_intents(action_call_id,idempotency_key,connection_id,account_epoch,action_id,target_scope_json,request_digest,task_id,attempt_id,run_id,step_id,state,receipt_json,error_text,created_at,updated_at,confirmed_at,provider_question_id) VALUES('ac_legacy_write','routine:10:step:write-step',?,?,'notion.update_page','{}','digest',1,0,10,0,'uncertain','','',1000,1000,0,'pq_legacy_write')`, connection.ConnectionID, connection.AccountEpoch)
	questionSQL := `INSERT INTO provider_questions(question_id,connection_id,account_epoch,provider,provider_request_id,provider_request_version,provider_action,target_json,choices_json,originating_task_id,originating_run_id,originating_step_id,state,settled_choice,settled_by,settled_at,settlement_idempotency_key,expires_at,prior_completed_step_receipts_json,continuation_ref,created_at,updated_at) VALUES(?,?,?,'notion',?,1,'notion.confirm_write','{}','["allow","decline"]',?,?,0,?,?,?,?,?,0,'[]','continuation-legacy',1000,1000)`
	// The write was locally allowed before upgrade. It has no remote proof and
	// must not resume until an operator explicitly reconciles that decision.
	execMigrationFixtureSQL(t, db, questionSQL, "pq_legacy_write", connection.ConnectionID, connection.AccountEpoch, "rq_legacy_write", 1, 10, "allowed", "allow", "owner", 1001, "legacy-write-answer")
	// The read was still pending at upgrade. After migration its exact waiting
	// step link must let a post-upgrade answer resume the run.
	execMigrationFixtureSQL(t, db, questionSQL, "pq_legacy_read", connection.ConnectionID, connection.AccountEpoch, "rq_legacy_read", 2, 11, "pending", "", "", 0, "")
	for _, column := range []string{"settlement_operation", "settlement_remote_key", "settlement_receipt_json", "settlement_receipt_ref", "settlement_error"} {
		execMigrationFixtureSQL(t, db, fmt.Sprintf(`ALTER TABLE provider_questions DROP COLUMN %s`, column))
	}
	execMigrationFixtureSQL(t, db, `ALTER TABLE routine_steps DROP COLUMN settlement_question_id`)
	execMigrationFixtureSQL(t, db, `DROP TABLE work_mutation_requests`)
	for _, column := range []string{"delivery_state", "delivered_at", "handoff_ref"} {
		execMigrationFixtureSQL(t, db, fmt.Sprintf(`ALTER TABLE attempt_served_sources DROP COLUMN %s`, column))
	}
	execMigrationFixtureSQL(t, db, `ALTER TABLE work_intents DROP COLUMN delegation_id`)
	for _, table := range []string{"oauth_configs", "oauth_attempts"} {
		for _, column := range []string{"issuer", "resource", "issuer_parameter_required"} {
			execMigrationFixtureSQL(t, db, fmt.Sprintf(`ALTER TABLE %s DROP COLUMN %s`, table, column))
		}
	}
	execMigrationFixtureSQL(t, db, `PRAGMA user_version=9`)
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}

	st, err = store.Open(path)
	if err != nil {
		t.Fatalf("reopen migrated legacy database: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	custody, err := auth.OpenFileCustody(filepath.Join(root, "custody"))
	if err != nil {
		t.Fatal(err)
	}
	if err = custody.Put(t.Context(), auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch), auth.Credential{AccessToken: "legacy-access-token", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	gateway := NewGateway(st, custody, DefaultAdapters(fake.HTTPClient()), nil)
	return legacyMigrationFixture{store: st, custody: custody, gateway: gateway, connection: connection, fake: fake, ledger: ledger}
}

func TestLegacyWaitingSettlementMigrationAndExplicitRecovery(t *testing.T) {
	fixture := newLegacySettlementMigrationFixture(t)
	ctx := t.Context()

	writeDetail, err := fixture.store.InspectRoutineRun(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	readDetail, err := fixture.store.InspectRoutineRun(ctx, 11)
	if err != nil {
		t.Fatal(err)
	}
	if len(writeDetail.Steps) != 1 || writeDetail.Steps[0].SettlementQuestionID != "pq_legacy_write" {
		t.Fatalf("legacy write waiting-step link was not backfilled: %+v", writeDetail.Steps)
	}
	if len(readDetail.Steps) != 1 || readDetail.Steps[0].SettlementQuestionID != "pq_legacy_read" {
		t.Fatalf("legacy read waiting-step link was not backfilled: %+v", readDetail.Steps)
	}
	legacyWrite, err := fixture.store.InspectProviderQuestion(ctx, "pq_legacy_write")
	if err != nil {
		t.Fatal(err)
	}
	if legacyWrite.State != "allowed" || legacyWrite.SettlementReceiptRef != "" || !strings.Contains(legacyWrite.SettlementError, "pre-upgrade") {
		t.Fatalf("legacy write was not preserved as an unproven local decision: %+v", legacyWrite)
	}

	runs, err := fixture.store.ListRunnableRoutineRuns(ctx, 1100, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range runs {
		if run.RunID == 10 || run.RunID == 11 {
			t.Fatalf("unproven legacy waiting run became runnable: %+v", runs)
		}
	}
	if err = fixture.store.ResumeRoutineStepAfterQuestion(ctx, 10, 0, "pq_legacy_write", 1100); err == nil || !strings.Contains(err.Error(), "unproven pre-upgrade") {
		t.Fatalf("unproven legacy write resumed without explicit reconciliation: %v", err)
	}
	automatic, err := fixture.gateway.RecoverQuestionSettlements(ctx)
	if err != nil {
		t.Fatalf("automatic settlement recovery: %v", err)
	}
	if len(automatic) != 0 || len(fixture.ledger.Settlements) != 0 {
		t.Fatalf("pre-upgrade local decision entered automatic recovery: drives=%+v settlements=%+v", automatic, fixture.ledger.Settlements)
	}

	// Answering the still-pending legacy read after upgrade uses the normal
	// proof-bearing settlement flow and resumes through the backfilled link.
	readQuestion, err := fixture.store.InspectProviderQuestion(ctx, "pq_legacy_read")
	if err != nil {
		t.Fatal(err)
	}
	settledRead, err := fixture.gateway.SettleProviderQuestion(ctx, settlementInput(readQuestion, "allow", "allow", "legacy-read-answer"))
	if err != nil {
		t.Fatalf("post-upgrade legacy read settlement: %+v %v", settledRead, err)
	}
	if settledRead.State != "allowed" || settledRead.SettlementReceiptRef == "" {
		t.Fatalf("post-upgrade legacy read lacks remote proof: %+v", settledRead)
	}
	if err = fixture.store.ResumeRoutineStepAfterQuestion(ctx, 11, 0, "pq_legacy_read", 1200); err != nil {
		t.Fatalf("legacy read did not resume through the backfilled exact link: %v", err)
	}

	// The pre-upgrade write decision is not automatic recovery input. Explicit
	// reconciliation verifies/transmits its exact choice remotely, after which
	// the write step can resume without the write itself ever being replayed.
	recoveredWrite, err := fixture.gateway.ReconcileQuestionSettlement(ctx, "pq_legacy_write")
	if err != nil {
		t.Fatalf("explicit legacy write reconciliation: %+v %v", recoveredWrite, err)
	}
	if recoveredWrite.State != "allowed" || recoveredWrite.SettlementReceiptRef == "" {
		t.Fatalf("explicit legacy write recovery lacks remote proof: %+v", recoveredWrite)
	}
	if err = fixture.store.ResumeRoutineStepAfterQuestion(ctx, 10, 0, "pq_legacy_write", 1300); err != nil {
		t.Fatalf("recovered legacy write did not resume: %v", err)
	}
	if got := fixture.ledger.WriteCalls(); got != 0 {
		t.Fatalf("legacy settlement recovery replayed %d writes", got)
	}
	seen := map[string]int{}
	for _, transmission := range fixture.ledger.Settlements {
		requestID, _ := transmission["request_id"].(string)
		seen[requestID]++
	}
	if seen["rq_legacy_read"] != 1 || seen["rq_legacy_write"] != 1 || len(fixture.ledger.Settlements) != 2 {
		t.Fatalf("legacy recovery settlement transmissions %v", fixture.ledger.Settlements)
	}
	writeDetail, err = fixture.store.InspectRoutineRun(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	readDetail, err = fixture.store.InspectRoutineRun(ctx, 11)
	if err != nil {
		t.Fatal(err)
	}
	if writeDetail.Run.State != store.RoutineRunRunning || readDetail.Run.State != store.RoutineRunRunning {
		t.Fatalf("recovered legacy runs did not return to running: write=%+v read=%+v", writeDetail.Run, readDetail.Run)
	}
}
