package routines

import (
	"context"
	"encoding/json/jsontext"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	return &strictE2EFixture{dbPath: filepath.Join(t.TempDir(), "state.sqlite"), custodyDir: filepath.Join(t.TempDir(), "custody"), fake: fake, strict: strict}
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
	if settled.State != "allowed" || settled.SettlementReceiptToken == "" {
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
	if !ok || settlementProof["token"] != settled.SettlementReceiptToken || settlementProof["choice"] != "allow" {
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
