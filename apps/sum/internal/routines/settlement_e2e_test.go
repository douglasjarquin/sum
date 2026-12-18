package routines

import (
	"context"
	"encoding/json/jsontext"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/backup"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/mcptest"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// strictE2EFixture is a restartable host-equivalent environment: a real
// SQLite store and file custody at stable paths, a strict MCP provider fake,
// and the production adapter stack. Restarting means closing every in-memory
// structure and rebuilding them from the durable state only.
type strictE2EFixture struct {
	runtimeDir string
	dbPath     string
	custodyDir string
	fake       *mcptest.Server
	strict     *mcptest.StrictProvider
}

type strictE2EHost struct {
	store   *store.Store
	custody *auth.FileCustody
	gateway *connections.Gateway
	service *Service
}

func newStrictE2EFixture(t *testing.T) *strictE2EFixture {
	t.Helper()
	strict := mcptest.NewStrictProvider()
	strict.GatedContent = "needs-approval"
	fake := mcptest.NewNotion()
	fake.RequireSession = true
	fake.Hook = strict.Hook
	t.Cleanup(fake.Close)
	runtimeDir := t.TempDir()
	return &strictE2EFixture{runtimeDir: runtimeDir, dbPath: filepath.Join(runtimeDir, "state.sqlite"), custodyDir: filepath.Join(runtimeDir, "custody"), fake: fake, strict: strict}
}

func (f *strictE2EFixture) start(t *testing.T) *strictE2EHost {
	t.Helper()
	st, err := store.Open(f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	custody, err := auth.OpenFileCustody(f.custodyDir)
	if err != nil {
		t.Fatal(err)
	}
	gateway := connections.NewGateway(st, custody, connections.DefaultAdapters(f.fake.HTTPClient()), nil)
	service := NewService(context.Background(), st, gateway, nil, time.Now)
	return &strictE2EHost{store: st, custody: custody, gateway: gateway, service: service}
}

func (h *strictE2EHost) stop(t *testing.T) {
	t.Helper()
	h.service.Wait()
	if err := h.store.Close(); err != nil {
		t.Fatal(err)
	}
}

// provision registers the Notion connection and its scoped grant exactly as
// onboarding would, before any routine exists.
func (f *strictE2EFixture) provision(t *testing.T, h *strictE2EHost) (store.Connection, store.ConnectionGrant) {
	t.Helper()
	connection, err := h.store.RegisterConnection(context.Background(), store.ConnectionSpec{Provider: "notion", AccountID: "notion-acct", AccountLabel: "Notion", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: f.fake.URL(), SupportedActions: []string{"notion.append_brief"}, EventCapabilities: []string{}}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.custody.Put(context.Background(), auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch), auth.Credential{AccessToken: "notion-token", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	grant := grantRoutineAction(t, h.store, connection, "notion.append_brief", store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"})
	return connection, grant
}

func (f *strictE2EFixture) createRoutine(t *testing.T, h *strictE2EHost, connection store.Connection, grant store.ConnectionGrant, requestID string) store.Routine {
	t.Helper()
	steps := []store.RoutineStepSpec{
		{StepID: "write_confirmed", Kind: store.RoutineStepGatewayCall, ActionID: "notion.append_brief", ConnectionID: connection.ConnectionID, Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"confirmed-write"}`)},
		{StepID: "write_question", Kind: store.RoutineStepGatewayCall, ActionID: "notion.append_brief", ConnectionID: connection.ConnectionID, Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"needs-approval"}`)},
	}
	spec := store.RoutineSpec{
		Name:                 "operations-" + requestID,
		ScheduleKind:         store.RoutineScheduleInterval,
		Schedule:             store.RoutineScheduleSpec{Timezone: "UTC", Weekdays: []string{}, IntervalSeconds: 60, AnchorAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()},
		OriginatingAuthority: "thread:test",
		CreatedBy:            "owner",
		Prompt:               "Write the operations brief.",
		Steps:                steps,
		PermittedConnections: []store.RoutineConnectionBinding{{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "notion.append_brief", TargetScope: store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}, GrantID: grant.GrantID}},
		SpendPolicy:          store.RoutineSpendPolicy{Route: "none", PaidFallback: "denied", MaxEngineSteps: 0, MaxOutputBytes: 4096},
	}
	routine, revision, err := h.store.CreateRoutine(context.Background(), "work", requestID, spec, 1002)
	if err != nil {
		t.Fatal(err)
	}
	routine, err = h.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, time.Now().Add(time.Hour).UnixMilli(), time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	return routine
}

func (f *strictE2EFixture) runUntilWaitingQuestion(t *testing.T, h *strictE2EHost, routine store.Routine, manualID string) store.RoutineRunDetail {
	t.Helper()
	planned, err := h.store.PlanManualOccurrence(context.Background(), "work", routine.RoutineID, manualID, time.Now().UnixMilli())
	if err != nil || !planned.Created {
		t.Fatalf("manual plan=%+v err=%v", planned, err)
	}
	if err = h.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.service.Wait()
	occurrence, err := h.store.InspectRoutineOccurrence(context.Background(), planned.Occurrence.OccurrenceID)
	if err != nil {
		t.Fatal(err)
	}
	if occurrence.RunID == 0 {
		t.Fatalf("occurrence never started a run: %+v", occurrence)
	}
	detail, err := h.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunWaitingQuestion {
		t.Fatalf("run did not reach waiting_question: %+v steps=%+v", detail.Run, detail.Steps)
	}
	return detail
}

func (f *strictE2EFixture) driveRun(t *testing.T, h *strictE2EHost) {
	t.Helper()
	if err := h.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.service.Wait()
}

func TestStrictSettlementAllowResumesAcrossRestartWithoutReplayingConfirmedWrite(t *testing.T) {
	fixture := newStrictE2EFixture(t)
	host := fixture.start(t)
	connection, grant := fixture.provision(t, host)
	routine := fixture.createRoutine(t, host, connection, grant, "strict-allow-routine")
	detail := fixture.runUntilWaitingQuestion(t, host, routine, "manual-strict-allow")

	// Step one completed exactly once before the question gate; nothing else
	// reached the provider.
	if fixture.strict.WritesCount() != 1 {
		t.Fatalf("writes before the question gate: %d", fixture.strict.WritesCount())
	}
	question, err := host.store.InspectProviderQuestion(context.Background(), detail.Run.PendingQuestionID)
	if err != nil {
		t.Fatal(err)
	}

	// The host stops without an answer. Everything in memory is gone.
	host.stop(t)
	host = fixture.start(t)
	defer host.stop(t)

	// The operator answers allow. The exact identity must reach the provider
	// once, and the confirmation must be durable before the run resumes.
	settled, err := host.gateway.SettleProviderQuestion(context.Background(), connections.QuestionSettlementInput{QuestionID: question.QuestionID, ProviderRequestID: question.ProviderRequestID, RequestVersion: question.ProviderRequestVersion, Operation: "allow", Choice: "allow", SettledBy: "owner", IdempotencyKey: "strict-answer-allow"})
	if err != nil {
		t.Fatalf("strict allow settlement: %v", err)
	}
	if settled.State != "allowed" || settled.SettlementReceiptRef == "" {
		t.Fatalf("allow was not remotely confirmed and journaled: %+v", settled)
	}
	if len(fixture.strict.Settlements) != 1 {
		t.Fatalf("provider received %d settlements", len(fixture.strict.Settlements))
	}
	transmission := fixture.strict.Settlements[0]
	if transmission["request_id"] != "rq-1" || transmission["version"] != int64(1) || transmission["choice"] != "allow" {
		t.Fatalf("settlement transmission %+v", transmission)
	}

	fixture.driveRun(t, host)
	final, err := host.store.InspectRoutineRun(context.Background(), detail.Run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Run.State != store.RoutineRunCompleted {
		t.Fatalf("resumed run did not complete: %+v steps=%+v", final.Run, final.Steps)
	}
	// The confirmed first write was never replayed, and the gated write
	// executed exactly once carrying the verified settlement proof.
	writes := fixture.strict.WriteContents()
	confirmedCount := 0
	gatedCount := 0
	for _, content := range writes {
		if strings.Contains(content, "confirmed-write") {
			confirmedCount++
		}
		if strings.Contains(content, "needs-approval") {
			gatedCount++
		}
	}
	if confirmedCount != 1 || gatedCount != 1 {
		t.Fatalf("write replay across restart: confirmed=%d gated=%d all=%v", confirmedCount, gatedCount, writes)
	}
	settlementProof, ok := fixture.strict.Writes[len(fixture.strict.Writes)-1]["settlement"].(map[string]any)
	if !ok || settlementProof["token"] != fixture.strict.Token() || settlementProof["choice"] != "allow" {
		t.Fatalf("resumed write did not carry the journaled settlement proof: %+v", fixture.strict.Writes[len(fixture.strict.Writes)-1])
	}
	if len(fixture.strict.Settlements) != 1 {
		t.Fatalf("settlement retransmitted during resume: %d", len(fixture.strict.Settlements))
	}
}

func TestStrictSettlementDeclineClosesRequestAndNeverRetries(t *testing.T) {
	fixture := newStrictE2EFixture(t)
	host := fixture.start(t)
	connection, grant := fixture.provision(t, host)
	routine := fixture.createRoutine(t, host, connection, grant, "strict-decline-routine")
	detail := fixture.runUntilWaitingQuestion(t, host, routine, "manual-strict-decline")
	question, err := host.store.InspectProviderQuestion(context.Background(), detail.Run.PendingQuestionID)
	if err != nil {
		t.Fatal(err)
	}

	host.stop(t)
	host = fixture.start(t)
	defer host.stop(t)

	settled, err := host.gateway.SettleProviderQuestion(context.Background(), connections.QuestionSettlementInput{QuestionID: question.QuestionID, ProviderRequestID: question.ProviderRequestID, RequestVersion: question.ProviderRequestVersion, Operation: "decline", Choice: "decline", SettledBy: "owner", IdempotencyKey: "strict-answer-decline"})
	if err != nil {
		t.Fatalf("strict decline settlement: %v", err)
	}
	if settled.State != "declined" {
		t.Fatalf("decline was not remotely confirmed: %+v", settled)
	}
	if len(fixture.strict.Settlements) != 1 || fixture.strict.Choice() != "decline" {
		t.Fatalf("provider decline record settlements=%v choice=%q", fixture.strict.Settlements, fixture.strict.Choice())
	}
	writesBefore := fixture.strict.WritesCount()
	fixture.driveRun(t, host)
	final, err := host.store.InspectRoutineRun(context.Background(), detail.Run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	// The run never retries the declined action: it stays stopped awaiting
	// cancellation or another source, and no write reaches the provider.
	if final.Run.State == store.RoutineRunCompleted {
		t.Fatalf("declined run completed: %+v", final.Run)
	}
	if fixture.strict.WritesCount() != writesBefore {
		t.Fatalf("declined action was retried: writes %d -> %d", writesBefore, fixture.strict.WritesCount())
	}
	for _, content := range fixture.strict.WriteContents() {
		if strings.Contains(content, "needs-approval") {
			t.Fatalf("declined write reached the provider: %v", fixture.strict.WriteContents())
		}
	}
}

func TestStrictSettlementLostResponseReconcilesAcrossRestart(t *testing.T) {
	fixture := newStrictE2EFixture(t)
	host := fixture.start(t)
	connection, grant := fixture.provision(t, host)
	routine := fixture.createRoutine(t, host, connection, grant, "strict-loss-routine")
	detail := fixture.runUntilWaitingQuestion(t, host, routine, "manual-strict-loss")
	question, err := host.store.InspectProviderQuestion(context.Background(), detail.Run.PendingQuestionID)
	if err != nil {
		t.Fatal(err)
	}

	// The provider applies the settlement but the response never arrives.
	dropped := false
	fixture.fake.DropResponse = func(tool string) bool {
		if tool == "provider_settle_question" && !dropped {
			dropped = true
			return true
		}
		return false
	}
	settled, err := host.gateway.SettleProviderQuestion(context.Background(), connections.QuestionSettlementInput{QuestionID: question.QuestionID, ProviderRequestID: question.ProviderRequestID, RequestVersion: question.ProviderRequestVersion, Operation: "allow", Choice: "allow", SettledBy: "owner", IdempotencyKey: "strict-answer-loss"})
	if err == nil {
		t.Fatal("lost settlement response was reported as confirmed")
	}
	if settled.State != "uncertain" {
		t.Fatalf("lost settlement did not become explicit uncertain: %q", settled.State)
	}
	postsAfterLoss := fixture.strict.Posts()

	// The host restarts with the uncertainty durable in the journal.
	host.stop(t)
	host = fixture.start(t)
	defer host.stop(t)
	reopened, err := host.store.InspectProviderQuestion(context.Background(), question.QuestionID)
	if err != nil || reopened.State != "uncertain" {
		t.Fatalf("uncertainty did not survive restart: %+v %v", reopened, err)
	}

	// Recovery reconciles: the provider already holds the settlement, so not
	// one further settlement byte may be transmitted.
	recovered, err := host.gateway.RecoverQuestionSettlements(context.Background())
	if err != nil {
		t.Fatalf("settlement recovery: %v", err)
	}
	if len(recovered) != 1 || recovered[0].State != "allowed" {
		t.Fatalf("recovery outcome %+v", recovered)
	}
	if fixture.strict.Posts() != postsAfterLoss {
		t.Fatalf("recovery blindly replayed the settlement: posts %d -> %d", postsAfterLoss, fixture.strict.Posts())
	}

	fixture.driveRun(t, host)
	final, err := host.store.InspectRoutineRun(context.Background(), detail.Run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Run.State != store.RoutineRunCompleted {
		t.Fatalf("recovered run did not complete: %+v steps=%+v", final.Run, final.Steps)
	}
	confirmedCount := 0
	for _, content := range fixture.strict.WriteContents() {
		if strings.Contains(content, "confirmed-write") {
			confirmedCount++
		}
	}
	if confirmedCount != 1 {
		t.Fatalf("confirmed write replayed after uncertain settlement recovery: %v", fixture.strict.WriteContents())
	}
}

func TestStrictSettlementProofRecoversAfterFreshRestoreWithoutReplay(t *testing.T) {
	fixture := newStrictE2EFixture(t)
	host := fixture.start(t)
	connection, grant := fixture.provision(t, host)
	routine := fixture.createRoutine(t, host, connection, grant, "strict-fresh-restore-routine")
	detail := fixture.runUntilWaitingQuestion(t, host, routine, "manual-strict-fresh-restore")
	question, err := host.store.InspectProviderQuestion(context.Background(), detail.Run.PendingQuestionID)
	if err != nil {
		t.Fatal(err)
	}
	settled, err := host.gateway.SettleProviderQuestion(context.Background(), connections.QuestionSettlementInput{QuestionID: question.QuestionID, ProviderRequestID: question.ProviderRequestID, RequestVersion: question.ProviderRequestVersion, Operation: "allow", Choice: "allow", SettledBy: "owner", IdempotencyKey: "strict-fresh-restore-answer"})
	if err != nil || settled.State != "allowed" || settled.SettlementReceiptRef == "" {
		t.Fatalf("settlement before backup: %+v %v", settled, err)
	}
	proofToken := fixture.strict.Token()
	proofReady, err := host.gateway.SettlementProofReady(context.Background(), question.QuestionID)
	if err != nil || !proofReady {
		t.Fatalf("proof was not ready before backup: ready=%v err=%v", proofReady, err)
	}
	settlementPostsBeforeBackup := fixture.strict.Posts()
	writesBeforeBackup := fixture.strict.WritesCount()
	host.stop(t)

	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err = backup.Backup(context.Background(), fixture.runtimeDir, backupDir); err != nil {
		t.Fatalf("backup confirmed waiting work: %v", err)
	}
	if err = filepath.WalkDir(filepath.Join(backupDir, "payload"), func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if strings.HasSuffix(entry.Name(), ".sec") || entry.Name() == "custody.key" {
			t.Fatalf("portable backup carried custody artifact %s", entry.Name())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	databaseBytes, err := os.ReadFile(filepath.Join(backupDir, "payload", "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(databaseBytes), proofToken) {
		t.Fatal("portable backup database contains the raw settlement proof")
	}

	freshRuntime := filepath.Join(t.TempDir(), "fresh-runtime")
	restoreReport, err := backup.Restore(context.Background(), backupDir, freshRuntime)
	if err != nil {
		t.Fatalf("fresh restore: %v", err)
	}
	if restoreReport.CustodyPreserved {
		t.Fatalf("fresh restore unexpectedly preserved custody: %+v", restoreReport)
	}
	if len(restoreReport.ReauthRequired) == 0 {
		t.Fatalf("fresh restore did not require reauthentication: %+v", restoreReport)
	}
	restoredFixture := &strictE2EFixture{runtimeDir: freshRuntime, dbPath: filepath.Join(freshRuntime, "state.sqlite"), custodyDir: filepath.Join(freshRuntime, "custody"), fake: fixture.fake, strict: fixture.strict}
	host = restoredFixture.start(t)
	defer host.stop(t)
	proofReady, err = host.gateway.SettlementProofReady(context.Background(), question.QuestionID)
	if err != nil {
		t.Fatalf("missing proof was not distinguished cleanly after fresh restore: %v", err)
	}
	if proofReady {
		t.Fatal("fresh restore unexpectedly had settlement-proof custody")
	}

	// Reauthenticate the exact connection epoch. The proof itself is still
	// absent, so the confirmed waiting write must be held rather than failed or
	// dispatched.
	if err = host.custody.Put(context.Background(), auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch), auth.Credential{AccessToken: "notion-token", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if err = host.store.ActivateConnectionForEpoch(context.Background(), connection.ConnectionID, connection.AccountEpoch, "test reauthentication after fresh restore", time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	// Host startup revalidates interrupted writes after a restore.
	if err = host.store.RevalidateActionIntents(context.Background(), time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	fixture.driveRun(t, host)
	held, err := host.store.InspectRoutineRun(context.Background(), detail.Run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if held.Run.State != store.RoutineRunWaitingRecovery || held.Run.RecoveryClass != store.RoutineRecoverySettlementProof {
		t.Fatalf("missing proof did not hold waiting work in settlement-proof recovery: %+v steps=%+v", held.Run, held.Steps)
	}
	if fixture.strict.WritesCount() != writesBeforeBackup || fixture.strict.Posts() != settlementPostsBeforeBackup {
		t.Fatalf("held work reached the provider before proof recovery: writes=%d posts=%d", fixture.strict.WritesCount(), fixture.strict.Posts())
	}
	intent, err := host.store.InspectActionIntent(context.Background(), held.Steps[1].ActionCallID)
	if err != nil {
		t.Fatal(err)
	}
	if intent.State != "pending" || !strings.Contains(intent.ErrorText, store.ActionIntentSettlementProofHoldPrefix) {
		t.Fatalf("missing-proof write was not left as a pending proof hold: %+v", intent)
	}
	// A later host restart must not reinterpret this journaled pre-dispatch
	// hold as a possibly applied uncertain write.
	if err = host.store.RevalidateActionIntents(context.Background(), time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	intent, err = host.store.InspectActionIntent(context.Background(), held.Steps[1].ActionCallID)
	if err != nil {
		t.Fatal(err)
	}
	if intent.State != "pending" || !strings.Contains(intent.ErrorText, store.ActionIntentSettlementProofHoldPrefix) {
		t.Fatalf("host revalidation did not preserve the proof hold: %+v", intent)
	}

	// Explicit reconciliation is readback-only. It restores custody from exact
	// provider evidence and performs zero settlement retransmission.
	reconciled, err := host.gateway.ReconcileQuestionSettlement(context.Background(), question.QuestionID)
	if err != nil {
		t.Fatalf("readback-only proof recovery: %+v %v", reconciled, err)
	}
	if reconciled.State != "allowed" {
		t.Fatalf("proof recovery changed terminal question state: %+v", reconciled)
	}
	if fixture.strict.Posts() != settlementPostsBeforeBackup {
		t.Fatalf("proof recovery retransmitted settlement: posts %d -> %d", settlementPostsBeforeBackup, fixture.strict.Posts())
	}
	proofReady, err = host.gateway.SettlementProofReady(context.Background(), question.QuestionID)
	if err != nil || !proofReady {
		t.Fatalf("proof was not restored by exact readback: ready=%v err=%v", proofReady, err)
	}

	fixture.driveRun(t, host)
	final, err := host.store.InspectRoutineRun(context.Background(), detail.Run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Run.State != store.RoutineRunCompleted {
		t.Fatalf("restored run did not resume cleanly after proof recovery: %+v steps=%+v", final.Run, final.Steps)
	}
	if fixture.strict.Posts() != settlementPostsBeforeBackup {
		t.Fatalf("resume replayed a settlement after fresh restore: posts %d -> %d", settlementPostsBeforeBackup, fixture.strict.Posts())
	}
	if fixture.strict.WritesCount() != writesBeforeBackup+1 {
		t.Fatalf("resumed write count %d, want %d", fixture.strict.WritesCount(), writesBeforeBackup+1)
	}
	last := fixture.strict.Writes[len(fixture.strict.Writes)-1]
	proof, ok := last["settlement"].(map[string]any)
	if !ok || proof["token"] != proofToken || proof["choice"] != "allow" {
		t.Fatalf("resumed write did not carry the recovered exact proof: %+v", last)
	}
}

func TestSettlementProofCleanupSurvivesSameHostRestore(t *testing.T) {
	fixture := newStrictE2EFixture(t)
	host := fixture.start(t)
	connection, grant := fixture.provision(t, host)
	routine := fixture.createRoutine(t, host, connection, grant, "strict-proof-cleanup-restore")
	detail := fixture.runUntilWaitingQuestion(t, host, routine, "manual-proof-cleanup-restore")
	question, err := host.store.InspectProviderQuestion(context.Background(), detail.Run.PendingQuestionID)
	if err != nil {
		t.Fatal(err)
	}
	settled, err := host.gateway.SettleProviderQuestion(context.Background(), connections.QuestionSettlementInput{QuestionID: question.QuestionID, ProviderRequestID: question.ProviderRequestID, RequestVersion: question.ProviderRequestVersion, Operation: "allow", Choice: "allow", SettledBy: "owner", IdempotencyKey: "proof-cleanup-restore-answer"})
	if err != nil || settled.State != "allowed" || settled.SettlementReceiptRef == "" {
		t.Fatalf("settlement before cleanup restore: %+v %v", settled, err)
	}
	if got := host.custody.State(context.Background(), settled.SettlementReceiptRef); got != auth.StateReady {
		t.Fatalf("settlement proof was not in private custody before removal: %s", got)
	}
	if _, err = host.store.RemoveConnection(context.Background(), connection.ConnectionID, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	manager := auth.NewManager(host.store, host.custody, nil, nil)
	if err = manager.DiscardConnection(context.Background(), connection.ConnectionID, connection.AccountEpoch); err != nil {
		t.Fatal(err)
	}
	if got := host.custody.State(context.Background(), settled.SettlementReceiptRef); got != auth.StateUnavailable {
		t.Fatalf("removed connection proof was not deleted before backup: %s", got)
	}
	host.stop(t)

	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err = backup.Backup(context.Background(), fixture.runtimeDir, backupDir); err != nil {
		t.Fatalf("backup after proof cleanup: %v", err)
	}
	if _, err = backup.Restore(context.Background(), backupDir, fixture.runtimeDir); err != nil {
		t.Fatalf("same-host restore after proof cleanup: %v", err)
	}
	restoredCustody, err := auth.OpenFileCustody(fixture.custodyDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := restoredCustody.State(context.Background(), settled.SettlementReceiptRef); got != auth.StateUnavailable {
		t.Fatalf("same-host restore carried dead settlement-proof custody: %s", got)
	}
}
