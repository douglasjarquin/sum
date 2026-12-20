package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	_ "modernc.org/sqlite"
)

func schemaConstant(t *testing.T, file, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "store", file))
	if err != nil {
		t.Fatal(err)
	}
	marker := "const " + name + " = `"
	start := strings.Index(string(body), marker)
	if start < 0 {
		t.Fatalf("schema constant %s not found in %s", name, file)
	}
	start += len(marker)
	end := strings.Index(string(body)[start:], "`")
	if end < 0 {
		t.Fatalf("schema constant %s is not terminated", name)
	}
	return string(body)[start : start+end]
}

func writeMigrationFixture(t *testing.T, path string, schemas ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, schema := range schemas {
		if _, err = db.Exec(schema); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	statements := []string{
		`INSERT INTO spaces(id,name) VALUES(1,'legacy')`,
		`INSERT INTO threads(id,space_id,revision) VALUES(1,1,1)`,
		`INSERT INTO messages(id,space_id,text) VALUES(1,1,'legacy message')`,
		`INSERT INTO attempts(id,message_id,state,backend_ref,outcome) VALUES(1,1,'finished','legacy-backend','done')`,
		`INSERT INTO memory(space_id,name,content,revision) VALUES(1,'legacy-memory','legacy memory content',1)`,
		`INSERT INTO skill_sources(space_id,name,root,relative_path,revision) VALUES(1,'legacy-skill','/tmp/legacy-project','SKILL.md',1)`,
		`INSERT INTO results(space_id,kind,content,origin,artifact_host,artifact_path,revision) VALUES(1,'markdown','legacy result','legacy-test','','',1)`,
		`INSERT INTO views(space_id,name,kind_filter,revision) VALUES(1,'legacy-view','markdown',1)`,
	}
	for _, statement := range statements {
		if _, err = db.Exec(statement); err != nil {
			db.Close()
			t.Fatalf("legacy fixture row: %v\n%s", err, statement)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
}

type representativeIDs struct {
	ConnectionID        string
	AccountEpoch        string
	SpaceID             int64
	ThreadID            int64
	MessageID           int64
	GrantID             string
	TaskID              int64
	AttemptID           int64
	IntentID            int64
	ActionID            string
	QuestionID          string
	RunID               int64
	RoutineID           string
	EventRoutine        string
	ArtifactPath        string
	ProjectArtifactPath string
	ProjectRoot         string
}

func populateRepresentativeRuntime(t *testing.T, runtimeDir string) representativeIDs {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UnixMilli()
	database, err := store.Open(filepath.Join(runtimeDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := database.Send(ctx, "ops", "representative-message", "representative durable message")
	if err != nil {
		t.Fatal(err)
	}
	task, err := database.CreateTask(ctx, "ops", "representative-task", "Representative task", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = database.StartTaskGuarded(ctx, "ops", task.ID, now+1, store.TaskMutationGuard{RequestID: "representative-start-task", ExpectedRevision: task.Revision}); err != nil {
		t.Fatal(err)
	}
	launch, err := database.BeginLaunch(ctx, "ops", task.ID, store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: runtimeDir})
	if err != nil {
		t.Fatal(err)
	}
	if err = database.RecordLaunch(ctx, launch.ID, store.LaunchRecord{Kind: "started", Address: "representative-worker", Host: "local"}); err != nil {
		t.Fatal(err)
	}
	connection, err := database.RegisterConnection(ctx, store.ConnectionSpec{
		Provider:          "notion",
		AccountID:         "acct-representative",
		AccountLabel:      "representative account",
		WorkspaceID:       "workspace-representative",
		ServerURL:         "http://127.0.0.1:9",
		SupportedActions:  []string{"notion.update_page"},
		EventCapabilities: []string{},
	}, now+2)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := database.GrantConnection(ctx, store.GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "notion.update_page", TargetScope: store.TargetScope{WorkspaceID: "workspace-representative"}, GrantKind: "standing", GrantedBy: "fixture", OriginatingAuthority: "fixture"}, now+3)
	if err != nil {
		t.Fatal(err)
	}
	action, _, err := database.BeginActionIntent(ctx, store.ActionIntentInput{ConnectionID: connection.ConnectionID, ActionID: "notion.update_page", TargetScope: store.TargetScope{WorkspaceID: "workspace-representative"}, TaskID: task.ID, AttemptID: receipt.AttemptID, IdempotencyKey: "representative-write", RequestDigest: strings.Repeat("a", 64), Now: now + 4})
	if err != nil {
		t.Fatal(err)
	}
	action, err = database.CompleteActionIntent(ctx, action.ActionCallID, connection.ConnectionID, connection.AccountEpoch, "uncertain", `{"transport":"timeout"}`, "provider outcome was not persisted", now+5)
	if err != nil {
		t.Fatal(err)
	}
	question, _, err := database.RaiseProviderQuestion(ctx, store.ProviderQuestionInput{ConnectionID: connection.ConnectionID, ProviderRequestID: "representative-provider-request", ProviderRequestVersion: 1, ProviderAction: "notion.update_page", Target: jsontext.Value(`{"workspace_id":"workspace-representative"}`), Choices: []string{"allow", "deny"}, OriginatingTaskID: task.ID, OriginatingRunID: 77, OriginatingStepID: 0, PriorCompletedStepReceipts: jsontext.Value(`[]`), ContinuationRef: "representative-continuation"}, now+6)
	if err != nil {
		t.Fatal(err)
	}
	memory, err := database.EditMemory(ctx, "ops", "memory-representative", "representative-memory", "representative memory", "space", "", 0, "fixture", "fixture", now+7)
	if err != nil {
		t.Fatal(err)
	}
	projectRoot := filepath.Join(runtimeDir, "artifacts", "project")
	if err = os.MkdirAll(projectRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = database.SaveProject(ctx, "ops", "project-representative", "representative-project", projectRoot, 0); err != nil {
		t.Fatal(err)
	}
	skill, err := database.SaveScopedSkillSource(ctx, "ops", "skill-representative", "representative-skill", projectRoot, "SKILL.md", "project", 0)
	if err != nil {
		t.Fatal(err)
	}
	memorySnapshot := store.ServedSource{SourceType: "memory", Name: memory.Name, Scope: memory.Scope, Location: memory.Location, Revision: memory.Revision, ContentHash: memory.ContentHash, Content: memory.Content, ServedAt: now + 8}
	skillSnapshot := store.ServedSource{SourceType: "skill", Name: skill.Name, Scope: skill.Scope, ProjectRoot: skill.Root, Location: skill.Location, Revision: skill.Revision, ContentHash: skill.ContentHash, ServedAt: now + 8}
	if err = database.RecordServedSnapshots(ctx, "ops", 0, task.ID, launch.ID, []store.ServedSource{memorySnapshot, skillSnapshot}, store.ServedSourceAvailable, "fixture-handoff", now+8); err != nil {
		t.Fatal(err)
	}
	artifactPath := filepath.Join(runtimeDir, "artifacts", "evidence", "representative.diff")
	if err = os.MkdirAll(filepath.Dir(artifactPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(artifactPath, []byte("diff --git a/x b/x\n+representative\n"), 0600); err != nil {
		t.Fatal(err)
	}
	sourceHostname, err := os.Hostname()
	if err != nil || sourceHostname == "" {
		t.Fatalf("source hostname unavailable: %q %v", sourceHostname, err)
	}
	result, err := database.AddRichResult(ctx, "ops", "result-representative", store.ResultInput{Kind: "diff", Content: "inline representative diff", Origin: "fixture", ArtifactHost: sourceHostname, ArtifactPath: artifactPath, EvidenceClass: "checked_evidence", TaskID: task.ID, AttemptID: receipt.AttemptID, WorkIntentID: launch.ID, Checks: []store.ResultCheck{{Name: "fixture", Command: "true", Status: "pass"}}, SourceRefs: []store.SourceRef{{Path: "x", Line: 1, Commit: "abc"}}, ProducedBy: "fixture", ProducedAt: now + 9, CandidateSHA: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	if result.ID == 0 {
		t.Fatal("representative result has no durable ID")
	}
	if _, err = database.AddRichResult(ctx, "ops", "result-remote-collision", store.ResultInput{Kind: "diff", Content: "remote namespace collision", Origin: "fixture", ArtifactHost: "remote-worker", ArtifactPath: artifactPath, EvidenceClass: "checked_evidence", TaskID: task.ID, AttemptID: receipt.AttemptID, WorkIntentID: launch.ID, ProducedBy: "fixture", ProducedAt: now + 10, CandidateSHA: "abc"}); err != nil {
		t.Fatal(err)
	}
	projectArtifactPath := filepath.Join(runtimeDir, "project-checkout", "report.diff")
	if err = os.MkdirAll(filepath.Dir(projectArtifactPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(projectArtifactPath, []byte("external project artifact\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = database.AddRichResult(ctx, "ops", "result-project-artifact", store.ResultInput{Kind: "diff", Content: "external project artifact", Origin: "fixture", ArtifactHost: "local", ArtifactPath: projectArtifactPath, EvidenceClass: "checked_evidence", TaskID: task.ID, AttemptID: receipt.AttemptID, WorkIntentID: launch.ID, ProducedBy: "fixture", ProducedAt: now + 11, CandidateSHA: "abc"}); err != nil {
		t.Fatal(err)
	}
	if _, err = database.RecordTurn(ctx, "ops", task.ID, launch.ID, now+12, "turn-artifact", "diff", "worker report artifact", sourceHostname, artifactPath); err != nil {
		t.Fatal(err)
	}
	viewSpec := []byte(`{"name":"recovery","sections":[{"source":"provider_questions","columns":["question_id","originating_task_id","state"]},{"source":"results","columns":["id","kind","evidence_class"]}],"actions":[]}`)
	if _, err = database.SaveCustomView(ctx, "ops", "view-representative", "recovery", json.RawMessage(viewSpec), 0, "fixture", now+10); err != nil {
		t.Fatal(err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", filepath.Join(runtimeDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	var spaceID int64
	if err = db.QueryRow(`SELECT id FROM spaces WHERE name='ops'`).Scan(&spaceID); err != nil {
		db.Close()
		t.Fatal(err)
	}
	var threadID int64
	if err = db.QueryRow(`SELECT id FROM threads WHERE space_id=?`, spaceID).Scan(&threadID); err != nil {
		db.Close()
		t.Fatal(err)
	}
	statements := []string{
		fmt.Sprintf(`UPDATE attempts SET state='dispatching' WHERE id=%d`, receipt.AttemptID),
		fmt.Sprintf(`INSERT INTO routines(routine_id,space_id,name,state,current_revision,next_fire_at,created_at,updated_at) VALUES('rt_representative',%d,'representative scheduled','paused',1,4102444800000,1,1)`, spaceID),
		`INSERT INTO routine_revisions(routine_id,revision,schedule_kind,schedule_spec_json,originating_authority,created_by,source_project,cwd,prompt,steps_json,permitted_connections_json,spend_policy_json,created_at,event_trigger_json) VALUES('rt_representative',1,'once','{"once_at":4102444800000}','fixture','fixture','','','representative','[]','[]','{}',1,'')`,
		fmt.Sprintf(`INSERT INTO routine_occurrences(occurrence_id,routine_id,revision,trigger_kind,planned_at,state,delivery_state,task_id,run_id,created_at,updated_at) VALUES('occ_representative','rt_representative',1,'schedule',1,'admitted','delivered',%d,77,1,1)`, task.ID),
		fmt.Sprintf(`INSERT INTO routine_runs(run_id,occurrence_id,routine_id,revision,task_id,state,started_at,recovery_class,recovery_reason) VALUES(77,'occ_representative','rt_representative',1,%d,'waiting_recovery',1,'transport','provider outcome unknown')`, task.ID),
		fmt.Sprintf(`INSERT INTO routine_steps(run_id,step_index,step_id,kind,state,action_call_id,idempotency_key,created_at,updated_at) VALUES(77,0,'write','provider_action','uncertain','%s','representative-write',1,1)`, action.ActionCallID),
		fmt.Sprintf(`UPDATE action_intents SET run_id=77,step_id=0 WHERE action_call_id='%s'`, action.ActionCallID),
		fmt.Sprintf(`INSERT INTO routines(routine_id,space_id,name,state,current_revision,created_at,updated_at) VALUES('rt_event',%d,'representative event','paused',1,1,1)`, spaceID),
		`INSERT INTO routine_revisions(routine_id,revision,schedule_kind,schedule_spec_json,originating_authority,created_by,source_project,cwd,prompt,steps_json,permitted_connections_json,spend_policy_json,created_at,event_trigger_json) VALUES('rt_event',1,'event','{}','fixture','fixture','','','representative event','[]','[]','{}',1,'{"source":"github","connection_id":"connection","account_epoch":"epoch","owner":"o","repo":"r","poll_seconds":60,"required":false,"required_obligations":[]}')`,
		fmt.Sprintf(`INSERT INTO routine_event_cursors(routine_id,source,connection_id,account_epoch,owner,repo,cursor,baseline_established,cursor_generation,cursor_updated_at,continuity_gap,continuity_gap_reason,created_at,updated_at) VALUES('rt_event','github','%s','%s','o','r','cursor-1',1,1,1,1,'event window moved','1','1')`, connection.ConnectionID, connection.AccountEpoch),
		`INSERT INTO routine_event_screenings(routine_id,event_key,disposition,reason,event_json,created_at) VALUES('rt_event','event-1','admit','representative','{}',1)`,
	}
	for _, statement := range statements {
		if _, err = db.Exec(statement); err != nil {
			db.Close()
			t.Fatalf("routine fixture row: %v\n%s", err, statement)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	return representativeIDs{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, SpaceID: spaceID, ThreadID: threadID, MessageID: receipt.MessageID, GrantID: grant.GrantID, TaskID: task.ID, AttemptID: receipt.AttemptID, IntentID: launch.ID, ActionID: action.ActionCallID, QuestionID: question.QuestionID, RunID: 77, RoutineID: "rt_representative", EventRoutine: "rt_event", ArtifactPath: artifactPath, ProjectArtifactPath: projectArtifactPath, ProjectRoot: projectRoot}
}

func queryRow(t *testing.T, db *sql.DB, query string, args ...any) map[string]string {
	t.Helper()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	if !rows.Next() {
		t.Fatalf("query returned no rows: %s", query)
	}
	values := make([]sql.NullString, len(columns))
	scan := make([]any, len(columns))
	for index := range values {
		scan[index] = &values[index]
	}
	if err = rows.Scan(scan...); err != nil {
		t.Fatal(err)
	}
	result := map[string]string{}
	for index, column := range columns {
		result[column] = values[index].String
	}
	return result
}

func openQueryDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout%3d2000")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func exerciseRestoredRepresentative(t *testing.T, backupDir, target string, ids representativeIDs, expectReauth bool) RestoreReport {
	t.Helper()
	report, err := Restore(context.Background(), backupDir, target)
	if err != nil {
		t.Fatal(err)
	}
	if expectReauth {
		if len(report.ReauthRequired) != 1 || report.ReauthRequired[0] != ids.ConnectionID {
			t.Fatalf("representative restore reauth report: %+v", report)
		}
	} else if len(report.ReauthRequired) != 0 {
		t.Fatalf("preserved custody unexpectedly required reauth: %+v", report)
	}
	if len(report.ReconciledConnections) != 1 || report.ReconciledConnections[0].AccountEpoch != ids.AccountEpoch {
		t.Fatalf("restore reconciliation lost connection correlation: %+v", report.ReconciledConnections)
	}
	if len(report.PostRestore.UncertainActionIDs) != 1 || report.PostRestore.UncertainActionIDs[0] != ids.ActionID {
		t.Fatalf("post-restore uncertain action correlation mismatch: %+v want %s", report.PostRestore.UncertainActionIDs, ids.ActionID)
	}
	if len(report.PostRestore.ActiveWorkerIntentRows) != 1 || report.PostRestore.ActiveWorkerIntentRows[0] != ids.IntentID {
		t.Fatalf("post-restore active worker intent correlation mismatch: %+v want %d", report.PostRestore.ActiveWorkerIntentRows, ids.IntentID)
	}
	if len(report.PostRestore.RecoveryRunIDs) != 1 || report.PostRestore.RecoveryRunIDs[0] != ids.RunID {
		t.Fatalf("post-restore recovery run correlation mismatch: %+v", report.PostRestore.RecoveryRunIDs)
	}
	if len(report.PostRestore.ContinuityGaps) != 1 || report.PostRestore.ContinuityGaps[0].RoutineID != ids.EventRoutine {
		t.Fatalf("post-restore continuity gap correlation mismatch: %+v", report.PostRestore.ContinuityGaps)
	}
	if report.DatabaseSHA256 == report.BackupDatabaseSHA256 {
		t.Fatalf("restored database hash did not reflect checkpointed artifact reconciliation: %+v", report)
	}
	if wal, statErr := os.Lstat(filepath.Join(target, "state.sqlite-wal")); statErr == nil && wal.Size() != 0 {
		t.Fatalf("restore left an uncheckpointed SQLite WAL of %d bytes", wal.Size())
	} else if statErr != nil && !os.IsNotExist(statErr) {
		t.Fatalf("inspect restored SQLite WAL: %v", statErr)
	}

	h, err := host.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- h.Serve() }()
	time.Sleep(150 * time.Millisecond)
	db := openQueryDB(t, filepath.Join(target, "state.sqlite"))
	space := queryRow(t, db, `SELECT id,name FROM spaces WHERE id=?`, ids.SpaceID)
	if space["name"] != "ops" {
		t.Fatalf("restored space ID/link changed: %+v want id %d", space, ids.SpaceID)
	}
	thread := queryRow(t, db, `SELECT id,space_id,revision FROM threads WHERE id=?`, ids.ThreadID)
	if thread["space_id"] != fmt.Sprint(ids.SpaceID) {
		t.Fatalf("restored thread ID/link changed: %+v want space %d", thread, ids.SpaceID)
	}
	message := queryRow(t, db, `SELECT id,space_id,text FROM messages WHERE id=?`, ids.MessageID)
	if message["space_id"] != fmt.Sprint(ids.SpaceID) || message["text"] != "representative durable message" {
		t.Fatalf("restored message ID/link changed: %+v want id %d", message, ids.MessageID)
	}
	request := queryRow(t, db, `SELECT request_id,message_id,attempt_id FROM requests WHERE request_id='representative-message'`)
	if request["message_id"] != fmt.Sprint(ids.MessageID) || request["attempt_id"] != fmt.Sprint(ids.AttemptID) {
		t.Fatalf("restored request idempotency linkage changed: %+v", request)
	}
	workTask := queryRow(t, db, `SELECT id,space_id,title,lifecycle FROM work_tasks WHERE id=?`, ids.TaskID)
	if workTask["space_id"] != fmt.Sprint(ids.SpaceID) || workTask["title"] != "Representative task" || workTask["lifecycle"] == "" {
		t.Fatalf("restored work task ID/link changed: %+v", workTask)
	}
	connectionRow := queryRow(t, db, `SELECT connection_id,account_epoch,provider,status FROM connections WHERE connection_id=?`, ids.ConnectionID)
	wantConnectionStatus := "reauth_required"
	if !expectReauth {
		wantConnectionStatus = "active"
	}
	if connectionRow["account_epoch"] != ids.AccountEpoch || connectionRow["provider"] != "notion" || connectionRow["status"] != wantConnectionStatus {
		t.Fatalf("restored connection identity/status changed: %+v want status %s", connectionRow, wantConnectionStatus)
	}
	grantRow := queryRow(t, db, `SELECT grant_id,connection_id,account_epoch,action_id,grant_kind,revoked_at FROM connection_grants WHERE grant_id=?`, ids.GrantID)
	if grantRow["connection_id"] != ids.ConnectionID || grantRow["account_epoch"] != ids.AccountEpoch || grantRow["action_id"] != "notion.update_page" || grantRow["grant_kind"] != "standing" || grantRow["revoked_at"] != "0" {
		t.Fatalf("restored grant ID/link changed: %+v", grantRow)
	}
	projectRow := queryRow(t, db, `SELECT name,root,revision FROM projects WHERE name='representative-project'`)
	if projectRow["root"] != ids.ProjectRoot || projectRow["revision"] != "1" {
		t.Fatalf("restored project root/revision changed: %+v want root %s", projectRow, ids.ProjectRoot)
	}

	intent := queryRow(t, db, `SELECT id,task_id,state,outcome,hc_address FROM work_intents WHERE id=?`, ids.IntentID)
	if intent["id"] != fmt.Sprint(ids.IntentID) || intent["task_id"] != fmt.Sprint(ids.TaskID) || intent["state"] != "started" || intent["outcome"] != "started" || intent["hc_address"] != "representative-worker" {
		t.Fatalf("active worker intent IDs/links changed or its durable start was misrepresented: %+v", intent)
	}
	writer := queryRow(t, db, `SELECT task_id,intent_id,address,claimed FROM work_writers WHERE task_id=?`, ids.TaskID)
	if writer["intent_id"] != fmt.Sprint(ids.IntentID) || writer["address"] != "representative-worker" || writer["claimed"] != "1" {
		t.Fatalf("restored active worker did not retain exactly one claimed writer: %+v", writer)
	}
	attempt := queryRow(t, db, `SELECT id,state,outcome FROM attempts WHERE id=?`, ids.AttemptID)
	if attempt["state"] != "uncertain" {
		t.Fatalf("in-flight thread attempt was not honestly uncertain after restore restart: %+v", attempt)
	}
	var intentCount, actionCount int
	if err = db.QueryRow(`SELECT COUNT(*) FROM work_intents WHERE task_id=?`, ids.TaskID).Scan(&intentCount); err != nil {
		t.Fatal(err)
	}
	if intentCount != 1 {
		t.Fatalf("restored host duplicated worker dispatch: count=%d", intentCount)
	}
	duplicateStore, err := store.Open(filepath.Join(target, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, duplicateErr := duplicateStore.BeginLaunch(context.Background(), "ops", ids.TaskID, store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: target})
	if closeErr := duplicateStore.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if !errors.Is(duplicateErr, store.ErrWriterClaimed) {
		t.Fatalf("restored host admitted a duplicate active worker launch: %v", duplicateErr)
	}
	if err = db.QueryRow(`SELECT COUNT(*) FROM work_intents WHERE task_id=?`, ids.TaskID).Scan(&intentCount); err != nil {
		t.Fatal(err)
	}
	if intentCount != 1 {
		t.Fatalf("duplicate launch attempt changed worker intents: count=%d", intentCount)
	}
	if err = db.QueryRow(`SELECT COUNT(*) FROM action_intents WHERE action_call_id=?`, ids.ActionID).Scan(&actionCount); err != nil {
		t.Fatal(err)
	}
	if actionCount != 1 {
		t.Fatalf("restored host duplicated external write intent: count=%d", actionCount)
	}
	action := queryRow(t, db, `SELECT state,receipt_json,confirmed_at,task_id,attempt_id,run_id FROM action_intents WHERE action_call_id=?`, ids.ActionID)
	if action["state"] != "uncertain" || action["receipt_json"] != `{"transport":"timeout"}` || action["confirmed_at"] != "0" || action["task_id"] != fmt.Sprint(ids.TaskID) || action["attempt_id"] != fmt.Sprint(ids.AttemptID) || action["run_id"] != fmt.Sprint(ids.RunID) {
		t.Fatalf("uncertain external action was blindly replayed or lost linkage: %+v", action)
	}
	question := queryRow(t, db, `SELECT question_id,state,originating_task_id,originating_run_id,continuation_ref FROM provider_questions WHERE question_id=?`, ids.QuestionID)
	wantQuestionState := "pending"
	if expectReauth {
		wantQuestionState = "invalidated"
	}
	if question["state"] != wantQuestionState || question["originating_task_id"] != fmt.Sprint(ids.TaskID) || question["originating_run_id"] != fmt.Sprint(ids.RunID) || question["continuation_ref"] != "representative-continuation" {
		t.Fatalf("provider question reconciliation/linkage mismatch: %+v want state %s", question, wantQuestionState)
	}
	run := queryRow(t, db, `SELECT run_id,routine_id,task_id,state,recovery_class FROM routine_runs WHERE run_id=?`, ids.RunID)
	if run["routine_id"] != ids.RoutineID || run["task_id"] != fmt.Sprint(ids.TaskID) || run["state"] != "waiting_recovery" || run["recovery_class"] != "transport" {
		t.Fatalf("routine recovery changed or replayed: %+v", run)
	}
	occurrence := queryRow(t, db, `SELECT occurrence_id,routine_id,task_id,run_id,state,delivery_state FROM routine_occurrences WHERE run_id=?`, ids.RunID)
	if occurrence["routine_id"] != ids.RoutineID || occurrence["task_id"] != fmt.Sprint(ids.TaskID) || occurrence["state"] != "admitted" || occurrence["delivery_state"] != "delivered" {
		t.Fatalf("routine occurrence linkage changed or replayed: %+v", occurrence)
	}
	routineStep := queryRow(t, db, `SELECT run_id,step_index,step_id,action_call_id,idempotency_key,state FROM routine_steps WHERE run_id=?`, ids.RunID)
	if routineStep["step_index"] != "0" || routineStep["step_id"] != "write" || routineStep["action_call_id"] != ids.ActionID || routineStep["idempotency_key"] != "representative-write" || routineStep["state"] != "uncertain" {
		t.Fatalf("routine step external-write linkage changed or replayed: %+v", routineStep)
	}
	var legacyMemoryCount int
	if err = db.QueryRow(`SELECT COUNT(*) FROM memory WHERE name='legacy-memory'`).Scan(&legacyMemoryCount); err != nil {
		t.Fatal(err)
	}
	if legacyMemoryCount != 0 {
		memory := queryRow(t, db, `SELECT content FROM memory WHERE name='legacy-memory'`)
		if memory["content"] != "legacy memory content" {
			t.Fatalf("legacy memory was not preserved: %+v", memory)
		}
	}
	representativeMemory := queryRow(t, db, `SELECT content,revision,scope FROM memory WHERE name='representative-memory'`)
	if representativeMemory["content"] != "representative memory" || representativeMemory["revision"] != "1" || representativeMemory["scope"] != "space" {
		t.Fatalf("representative memory was not preserved: %+v", representativeMemory)
	}
	representativeSkill := queryRow(t, db, `SELECT relative_path,revision,scope FROM skill_sources WHERE name='representative-skill'`)
	if representativeSkill["relative_path"] != "SKILL.md" || representativeSkill["revision"] != "1" || representativeSkill["scope"] != "project" {
		t.Fatalf("representative skill source was not preserved: %+v", representativeSkill)
	}
	var servedCount int
	if err = db.QueryRow(`SELECT COUNT(*) FROM attempt_served_sources WHERE task_id=? AND work_intent_id=?`, ids.TaskID, ids.IntentID).Scan(&servedCount); err != nil {
		t.Fatal(err)
	}
	if servedCount != 2 {
		t.Fatalf("restored immutable served-source count=%d, want memory plus skill", servedCount)
	}
	servedMemory := queryRow(t, db, `SELECT source_type,name,revision,content FROM attempt_served_sources WHERE task_id=? AND work_intent_id=? AND source_type='memory'`, ids.TaskID, ids.IntentID)
	if servedMemory["name"] != "representative-memory" || servedMemory["revision"] != "1" || servedMemory["content"] != "representative memory" {
		t.Fatalf("restored immutable memory serving was not preserved: %+v", servedMemory)
	}
	servedSkill := queryRow(t, db, `SELECT source_type,name,revision,location FROM attempt_served_sources WHERE task_id=? AND work_intent_id=? AND source_type='skill'`, ids.TaskID, ids.IntentID)
	if servedSkill["name"] != "representative-skill" || servedSkill["revision"] != "1" || servedSkill["location"] != filepath.Join(ids.ProjectRoot, "SKILL.md") {
		t.Fatalf("restored immutable skill serving was not preserved: %+v", servedSkill)
	}
	marker := string(filepath.Separator) + "artifacts" + string(filepath.Separator)
	artifactOffset := strings.Index(ids.ArtifactPath, marker)
	if artifactOffset < 0 {
		t.Fatalf("representative artifact is outside the runtime artifact root: %s", ids.ArtifactPath)
	}
	expectedArtifactPath := filepath.Join(target, "artifacts", filepath.FromSlash(ids.ArtifactPath[artifactOffset+len(marker):]))
	result := queryRow(t, db, `SELECT content,artifact_host,artifact_path,task_id,attempt_id,work_intent_id FROM results WHERE artifact_path=?`, expectedArtifactPath)
	if result["content"] != "inline representative diff" || result["artifact_host"] != "local" || result["artifact_path"] != expectedArtifactPath || result["task_id"] != fmt.Sprint(ids.TaskID) || result["attempt_id"] != fmt.Sprint(ids.AttemptID) || result["work_intent_id"] != fmt.Sprint(ids.IntentID) {
		t.Fatalf("result artifact link was not rebound to the restored runtime copy: %+v want path %s", result, expectedArtifactPath)
	}
	workReport := queryRow(t, db, `SELECT task_id,intent_id,artifact_host,artifact_path FROM work_reports WHERE request_id='turn-artifact'`)
	if workReport["task_id"] != fmt.Sprint(ids.TaskID) || workReport["intent_id"] != fmt.Sprint(ids.IntentID) || workReport["artifact_host"] != "local" || workReport["artifact_path"] != expectedArtifactPath {
		t.Fatalf("work report artifact link was not rebound to the restored runtime copy: %+v want path %s", workReport, expectedArtifactPath)
	}
	if report.ArtifactPathRebases != 2 {
		t.Fatalf("restore artifact path rebase count=%d, want result plus work report: %+v", report.ArtifactPathRebases, report)
	}
	if artifact, err := os.ReadFile(expectedArtifactPath); err != nil || !strings.Contains(string(artifact), "representative") {
		t.Fatalf("host-local artifact was not restored at its rebound path: %q %v", artifact, err)
	}
	remoteResult := queryRow(t, db, `SELECT artifact_host,artifact_path FROM results WHERE artifact_path=? AND artifact_host='remote-worker'`, ids.ArtifactPath)
	if remoteResult["artifact_path"] != ids.ArtifactPath {
		t.Fatalf("remote artifact reference was falsely rebound: %+v want original %s", remoteResult, ids.ArtifactPath)
	}
	projectResult := queryRow(t, db, `SELECT artifact_host,artifact_path FROM results WHERE content='external project artifact'`)
	if projectResult["artifact_path"] != ids.ProjectArtifactPath {
		t.Fatalf("external project artifact reference was falsely rebound: %+v want original %s", projectResult, ids.ProjectArtifactPath)
	}
	if _, err = os.Lstat(filepath.Join(target, "project-checkout", "report.diff")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("external project artifact was made portable by restore: %v", err)
	}
	for _, query := range []string{
		`SELECT name FROM views WHERE name='recovery'`,
		`SELECT routine_id FROM routines WHERE routine_id='rt_event'`,
		`SELECT routine_id FROM routine_event_cursors WHERE routine_id='rt_event' AND continuity_gap=1`,
		`SELECT routine_id FROM routine_event_screenings WHERE routine_id='rt_event' AND event_key='event-1'`,
	} {
		_ = queryRow(t, db, query)
	}
	if legacyMemoryCount != 0 {
		_ = queryRow(t, db, `SELECT name FROM views WHERE name='legacy-view'`)
	}
	_ = db.Close()
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	if err = <-serveDone; err != nil {
		t.Fatal(err)
	}
	return report
}

func TestApprovedMigrationBackupRestoreRestartReconciliationMatrix(t *testing.T) {
	initial := schemaConstant(t, "store.go", "initialSchema")
	work := schemaConstant(t, "work_schema.go", "workSchema")
	selection := schemaConstant(t, "selection_schema.go", "selectionSchema")
	connections := schemaConstant(t, "connection_schema.go", "connectionsSchema")
	routines := schemaConstant(t, "routine_schema.go", "routinesSchema")
	events := schemaConstant(t, "routine_schema.go", "eventsSchema")
	cases := []struct {
		name    string
		schemas []string
	}{
		{name: "v4_to_v9", schemas: []string{initial, work, selection}},
		{name: "v8_to_v9", schemas: []string{initial, work, selection, connections, routines, events}},
		{name: "v9", schemas: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runtimeDir := filepath.Join(t.TempDir(), "runtime")
			if err := os.MkdirAll(runtimeDir, 0700); err != nil {
				t.Fatal(err)
			}
			if tc.schemas != nil {
				writeMigrationFixture(t, filepath.Join(runtimeDir, "state.sqlite"), tc.schemas...)
			} else {
				writeMigrationFixture(t, filepath.Join(runtimeDir, "state.sqlite"), initial, work, selection, connections, routines, events)
			}
			ids := populateRepresentativeRuntime(t, runtimeDir)
			backupDir := filepath.Join(t.TempDir(), "backup")
			backupReport, err := Backup(context.Background(), runtimeDir, backupDir)
			if err != nil {
				t.Fatal(err)
			}
			if backupReport.Manifest.Snapshot.UserVersion != store.SchemaVersion {
				t.Fatalf("backup did not capture migrated schema v%d: %+v", store.SchemaVersion, backupReport.Manifest.Snapshot)
			}
			if len(backupReport.Manifest.Snapshot.UncertainActionIDs) != 1 || backupReport.Manifest.Snapshot.UncertainActionIDs[0] != ids.ActionID || len(backupReport.Manifest.Snapshot.PendingQuestionIDs) != 1 || backupReport.Manifest.Snapshot.PendingQuestionIDs[0] != ids.QuestionID {
				t.Fatalf("backup manifest continuity correlations mismatch: %+v", backupReport.Manifest.Snapshot)
			}
			if len(backupReport.Manifest.Snapshot.ContinuityGaps) != 1 || backupReport.Manifest.Snapshot.ContinuityGaps[0].RoutineID != ids.EventRoutine || backupReport.Manifest.Snapshot.ContinuityGaps[0].ConnectionID != ids.ConnectionID || backupReport.Manifest.Snapshot.ContinuityGaps[0].AccountEpoch != ids.AccountEpoch {
				t.Fatalf("backup manifest continuity gap correlations mismatch: %+v", backupReport.Manifest.Snapshot.ContinuityGaps)
			}
			targetRoot, err := os.MkdirTemp("", "sumrst")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(targetRoot)
			target := filepath.Join(targetRoot, "runtime")
			report := exerciseRestoredRepresentative(t, backupDir, target, ids, true)
			if report.PostRestore.UserVersion != store.SchemaVersion {
				t.Fatalf("restored schema version=%d, want %d", report.PostRestore.UserVersion, store.SchemaVersion)
			}
		})
	}
}

func TestApprovedRestoreMigratesOlderBackupDatabaseForward(t *testing.T) {
	initial := schemaConstant(t, "store.go", "initialSchema")
	work := schemaConstant(t, "work_schema.go", "workSchema")
	selection := schemaConstant(t, "selection_schema.go", "selectionSchema")
	connections := schemaConstant(t, "connection_schema.go", "connectionsSchema")
	routines := schemaConstant(t, "routine_schema.go", "routinesSchema")
	events := schemaConstant(t, "routine_schema.go", "eventsSchema")
	cases := []struct {
		name    string
		schemas []string
		version int64
	}{
		{name: "v4", schemas: []string{initial, work, selection}, version: 4},
		{name: "v8", schemas: []string{initial, work, selection, connections, routines, events}, version: 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runtimeDir := filepath.Join(t.TempDir(), "runtime")
			if err := os.MkdirAll(runtimeDir, 0700); err != nil {
				t.Fatal(err)
			}
			writeMigrationFixture(t, filepath.Join(runtimeDir, "state.sqlite"), tc.schemas...)
			backupDir := filepath.Join(t.TempDir(), "backup")
			backupReport, err := Backup(context.Background(), runtimeDir, backupDir)
			if err != nil {
				t.Fatal(err)
			}
			if backupReport.Manifest.Snapshot.UserVersion != tc.version {
				t.Fatalf("backup user_version=%d, want unmigrated fixture v%d", backupReport.Manifest.Snapshot.UserVersion, tc.version)
			}
			targetRoot, err := os.MkdirTemp("", "sumrst")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(targetRoot)
			report, err := Restore(context.Background(), backupDir, filepath.Join(targetRoot, "runtime"))
			if err != nil {
				t.Fatal(err)
			}
			if report.PostRestore.UserVersion != store.SchemaVersion || report.PostRestore.Integrity != "ok" {
				t.Fatalf("restore did not migrate v%d backup forward: %+v", tc.version, report.PostRestore)
			}
			db := openQueryDB(t, filepath.Join(targetRoot, "runtime", "state.sqlite"))
			memory := queryRow(t, db, `SELECT content,scope,origin FROM memory WHERE name='legacy-memory'`)
			if memory["content"] != "legacy memory content" || memory["scope"] != "space" || memory["origin"] != "legacy" {
				t.Fatalf("legacy memory did not survive restore migration: %+v", memory)
			}
			result := queryRow(t, db, `SELECT content,evidence_class,origin FROM results WHERE content='legacy result'`)
			if result["evidence_class"] != "worker_report" || result["origin"] != "legacy-test" {
				t.Fatalf("legacy result did not survive restore migration: %+v", result)
			}
			view := queryRow(t, db, `SELECT name,kind_filter,spec_json FROM views WHERE name='legacy-view'`)
			if view["kind_filter"] != "markdown" || !strings.Contains(view["spec_json"], `"kind"`) {
				t.Fatalf("legacy view did not survive restore migration: %+v", view)
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestApprovedRestoreRestartReconciliationWithPreservedCustody(t *testing.T) {
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	if err := os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	ids := populateRepresentativeRuntime(t, runtimeDir)
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := Backup(context.Background(), runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	targetRoot, err := os.MkdirTemp("", "sumrst")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(targetRoot)
	target := filepath.Join(targetRoot, "runtime")
	prepareExistingTargetState(t, target)
	custody, err := auth.OpenFileCustody(filepath.Join(target, "custody"))
	if err != nil {
		t.Fatal(err)
	}
	if err = custody.Put(context.Background(), auth.CredentialKey(ids.ConnectionID, ids.AccountEpoch), auth.Credential{AccessToken: "restored-fixture-token", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	report := exerciseRestoredRepresentative(t, backupDir, target, ids, false)
	if !report.CustodyPreserved {
		t.Fatalf("representative restore did not preserve target custody: %+v", report)
	}
	database, err := store.Open(filepath.Join(target, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	connection, err := database.InspectConnection(context.Background(), ids.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	if connection.Status != store.ConnectionActive {
		t.Fatalf("preserved custody connection status=%s, want active", connection.Status)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestApprovedRestoreAfterDeleteAndExternalCustodyComparison(t *testing.T) {
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	if err := os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	ids := populateRepresentativeRuntime(t, runtimeDir)
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := Backup(context.Background(), runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(runtimeDir); err != nil {
		t.Fatal(err)
	}
	targetRoot, err := os.MkdirTemp("", "sumrst")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(targetRoot)
	report := exerciseRestoredRepresentative(t, backupDir, filepath.Join(targetRoot, "runtime"), ids, true)
	if report.CustodyPreserved {
		t.Fatalf("restore-after-delete unexpectedly preserved custody: %+v", report)
	}
}

func TestApprovedRestoreFailsClosedForMissingCustodyEncryptionMaterial(t *testing.T) {
	runtimeDir, _ := prepareRuntime(t)
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := Backup(context.Background(), runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	prepareExistingTargetState(t, target)
	stateBefore := fileSHA(t, filepath.Join(target, "state.sqlite"))
	custodyDir := filepath.Join(target, "custody")
	if err := os.MkdirAll(custodyDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(custodyDir, strings.Repeat("a", 64)+".sec"), []byte("ciphertext"), 0600); err != nil {
		t.Fatal(err)
	}
	before := fileSHA(t, filepath.Join(custodyDir, strings.Repeat("a", 64)+".sec"))
	if _, err := Restore(context.Background(), backupDir, target); err == nil || !strings.Contains(err.Error(), "custody.key") || !strings.Contains(err.Error(), "fails closed") {
		t.Fatalf("missing custody encryption material error: %v", err)
	}
	if got := fileSHA(t, filepath.Join(custodyDir, strings.Repeat("a", 64)+".sec")); got != before {
		t.Fatal("incomplete custody file changed during failed restore")
	}
	if got := fileSHA(t, filepath.Join(target, "state.sqlite")); got != stateBefore {
		t.Fatal("restore replaced the target database despite missing custody key")
	}
}

func TestApprovedRestoreFailsClosedForUnexpectedCustodyFile(t *testing.T) {
	runtimeDir, _ := prepareRuntime(t)
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := Backup(context.Background(), runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	prepareExistingTargetState(t, target)
	custodyDir := filepath.Join(target, "custody")
	if err := os.MkdirAll(custodyDir, 0700); err != nil {
		t.Fatal(err)
	}
	unexpected := filepath.Join(custodyDir, "notes.txt")
	if err := os.WriteFile(unexpected, []byte("not custody"), 0600); err != nil {
		t.Fatal(err)
	}
	before := fileSHA(t, unexpected)
	if _, err := Restore(context.Background(), backupDir, target); err == nil || !strings.Contains(err.Error(), "unexpected non-credential file") {
		t.Fatalf("unexpected custody file error: %v", err)
	}
	if got := fileSHA(t, unexpected); got != before {
		t.Fatal("unexpected custody file changed during failed restore")
	}
}
