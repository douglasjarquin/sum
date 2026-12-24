package routines

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type memoryCustody struct {
	mu      sync.Mutex
	records map[string]auth.Record
}

func newMemoryCustody() *memoryCustody {
	return &memoryCustody{records: make(map[string]auth.Record)}
}

func (c *memoryCustody) Put(_ context.Context, key string, credential auth.Credential) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records[key] = auth.Record{Credential: credential, State: auth.StateReady}
	return nil
}

func (c *memoryCustody) PutState(_ context.Context, key string, credential auth.Credential, state string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records[key] = auth.Record{Credential: credential, State: state}
	return nil
}

func (c *memoryCustody) Get(_ context.Context, key string) (auth.Record, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	record, ok := c.records[key]
	if !ok {
		return auth.Record{}, errors.New("missing credential")
	}
	return record, nil
}

func (c *memoryCustody) Delete(_ context.Context, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.records, key)
	return nil
}

func (c *memoryCustody) State(_ context.Context, key string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if record, ok := c.records[key]; ok {
		return record.State
	}
	return auth.StateUnavailable
}

func (c *memoryCustody) MarkState(_ context.Context, key, state string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	record := c.records[key]
	record.State = state
	c.records[key] = record
	return nil
}

type fakeAdapter struct {
	provider string
	mu       sync.Mutex
	calls    map[string]int
	execute  func(connections.ExecuteRequest) (jsontext.Value, *connections.ActionError)

	settlements   map[string]string
	settlePosts   int
	settleHook    func(connections.SettleQuestionRequest) (connections.SettlementOutcome, *connections.ActionError)
	inspectHook   func() (connections.SettlementStatus, *connections.ActionError)
	settlementLog []string
}

func newFakeAdapter(provider string, execute func(connections.ExecuteRequest) (jsontext.Value, *connections.ActionError)) *fakeAdapter {
	return &fakeAdapter{provider: provider, calls: make(map[string]int), execute: execute, settlements: make(map[string]string)}
}

// SettleQuestion implements the remote settlement contract in memory: the
// exact identity is recorded once, duplicates are rejected, and the
// confirmation token is deterministic so restarts converge.
func (a *fakeAdapter) SettleQuestion(_ context.Context, request connections.SettleQuestionRequest) (connections.SettlementOutcome, *connections.ActionError) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.settleHook != nil {
		return a.settleHook(request)
	}
	a.settlePosts++
	key := request.ProviderRequestID + "@" + strconv.FormatInt(request.RequestVersion, 10)
	if _, exists := a.settlements[key]; exists {
		return connections.SettlementOutcome{}, &connections.ActionError{Kind: "duplicate_settlement", Message: "settlement already recorded"}
	}
	token := "fake-token-" + request.ProviderRequestID + "-" + request.Choice
	a.settlements[key] = request.Choice + ":" + token
	a.settlementLog = append(a.settlementLog, request.Choice)
	return connections.SettlementOutcome{Token: token, Choice: request.Choice, RequestID: request.ProviderRequestID, Version: request.RequestVersion}, nil
}

func (a *fakeAdapter) InspectSettlement(_ context.Context, _ store.Connection, providerRequestID string, requestVersion int64, _ auth.Credential, _ time.Time) (connections.SettlementStatus, *connections.ActionError) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.inspectHook != nil {
		return a.inspectHook()
	}
	key := providerRequestID + "@" + strconv.FormatInt(requestVersion, 10)
	record, exists := a.settlements[key]
	if !exists {
		return connections.SettlementStatus{Settled: false, RequestID: providerRequestID, Version: requestVersion}, nil
	}
	parts := strings.SplitN(record, ":", 2)
	return connections.SettlementStatus{Settled: true, Choice: parts[0], Token: parts[1], RequestID: providerRequestID, Version: requestVersion}, nil
}

func (a *fakeAdapter) Provider() string { return a.provider }
func (a *fakeAdapter) Mutating(actionID string) bool {
	return actionID == "notion.update_page" || actionID == "notion.append_brief"
}

func (a *fakeAdapter) ValidateInput(_ string, input jsontext.Value) (jsontext.Value, store.TargetScope, error) {
	var object map[string]any
	var target store.TargetScope
	if err := json.Unmarshal(input, &object); err != nil {
		return nil, target, err
	}
	for key, value := range object {
		text, _ := value.(string)
		switch key {
		case "workspace_id":
			target.WorkspaceID = text
		case "page_id":
			target.PageID = text
		case "document_id", "doc_id":
			target.DocumentID = text
		case "folder_id":
			target.FolderID = text
		}
	}
	return input.Clone(), target, nil
}

func (a *fakeAdapter) EnforceScope(_ string, grantScope, requestScope store.TargetScope) error {
	if !store.TargetScopeCovers(a.provider, grantScope, requestScope) {
		return errors.New("outside grant")
	}
	return nil
}

func (a *fakeAdapter) Execute(_ context.Context, request connections.ExecuteRequest) (jsontext.Value, *connections.ActionError) {
	a.mu.Lock()
	a.calls[request.ActionID+request.Payload.String()]++
	a.mu.Unlock()
	return a.execute(request)
}

func (a *fakeAdapter) callCount(actionID, contains string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	total := 0
	for key, count := range a.calls {
		if strings.HasPrefix(key, actionID) && strings.Contains(key, contains) {
			total += count
		}
	}
	return total
}

func (a *fakeAdapter) Reconcile(context.Context, store.Connection, store.ActionIntent, auth.Credential, ...string) (connections.ReconciliationResult, error) {
	return connections.ReconciliationResult{}, errors.New("not implemented")
}

type mutableClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *mutableClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *mutableClock) Set(now time.Time) {
	c.mu.Lock()
	c.now = now
	c.mu.Unlock()
}

type serviceFixture struct {
	store   *store.Store
	service *Service
	clock   *mutableClock
	custody *memoryCustody
	google  *fakeAdapter
	notion  *fakeAdapter
}

func registerRoutineConnection(t *testing.T, s *store.Store, provider, account string, actions []string) store.Connection {
	t.Helper()
	connection, err := s.RegisterConnection(context.Background(), store.ConnectionSpec{Provider: provider, AccountID: account, AccountLabel: account, WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: "http://127.0.0.1:9", SupportedActions: actions, EventCapabilities: []string{}}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return connection
}

func grantRoutineAction(t *testing.T, s *store.Store, connection store.Connection, action string, scope store.TargetScope) store.ConnectionGrant {
	t.Helper()
	grant, err := s.GrantConnection(context.Background(), store.GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: action, TargetScope: scope, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 1001)
	if err != nil {
		t.Fatal(err)
	}
	return grant
}

func newServiceFixture(t *testing.T) *serviceFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	})
	custody := newMemoryCustody()
	clock := &mutableClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	google := newFakeAdapter("google", func(connections.ExecuteRequest) (jsontext.Value, *connections.ActionError) {
		return jsontext.Value(`{"document_id":"doc-1","title":"Source","revision_id":"rev-1","text":"source content"}`), nil
	})
	notion := newFakeAdapter("notion", func(connections.ExecuteRequest) (jsontext.Value, *connections.ActionError) {
		return jsontext.Value(`{"applied":true}`), nil
	})
	gateway := connections.NewGateway(st, custody, map[string]connections.Adapter{"google": google, "notion": notion}, clock.Now)
	service := NewService(context.Background(), st, gateway, nil, clock.Now)
	fixture := &serviceFixture{store: st, service: service, clock: clock, custody: custody, google: google, notion: notion}
	t.Cleanup(service.Wait)
	return fixture
}

func allowTestSynthesisAdmission(t *testing.T, spec *store.RoutineSpec) {
	t.Helper()
	spec.Cwd = t.TempDir()
	spec.SpendPolicy.AdmissionRole = "worker"
	spec.SpendPolicy.AdmissionPolicyPath = filepath.Join(t.TempDir(), "admission-policy.json")
	spec.SpendPolicy.AdmissionCoordination = filepath.Join(t.TempDir(), "admission")
}

func createGoogleNotionRoutine(t *testing.T, fixture *serviceFixture, custody *memoryCustody, steps []store.RoutineStepSpec, requestID string, mutations ...func(*store.RoutineSpec)) (store.Routine, store.RoutineRevision, store.Connection, store.Connection) {
	t.Helper()
	googleConnection := registerRoutineConnection(t, fixture.store, "google", "google-acct", []string{"google.docs.read", "google.drive.search"})
	notionConnection := registerRoutineConnection(t, fixture.store, "notion", "notion-acct", []string{"notion.append_brief", "notion.update_page"})
	if err := custody.Put(context.Background(), auth.CredentialKey(googleConnection.ConnectionID, googleConnection.AccountEpoch), auth.Credential{AccessToken: "google-token"}); err != nil {
		t.Fatal(err)
	}
	if err := custody.Put(context.Background(), auth.CredentialKey(notionConnection.ConnectionID, notionConnection.AccountEpoch), auth.Credential{AccessToken: "notion-token"}); err != nil {
		t.Fatal(err)
	}
	googleGrant := grantRoutineAction(t, fixture.store, googleConnection, "google.docs.read", store.TargetScope{DocumentID: "doc-1"})
	notionGrant := grantRoutineAction(t, fixture.store, notionConnection, "notion.append_brief", store.TargetScope{PageID: "page-1"})
	steps = attachStepConnections(steps, googleConnection, notionConnection)
	spec := store.RoutineSpec{
		Name:                 "operations-" + requestID,
		ScheduleKind:         store.RoutineScheduleInterval,
		Schedule:             store.RoutineScheduleSpec{Timezone: "UTC", Weekdays: []string{}, IntervalSeconds: 60, AnchorAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()},
		OriginatingAuthority: "thread:test",
		CreatedBy:            "owner",
		Prompt:               "Write the operations brief.",
		Steps:                steps,
		PermittedConnections: []store.RoutineConnectionBinding{
			{ConnectionID: googleConnection.ConnectionID, AccountEpoch: googleConnection.AccountEpoch, ActionID: "google.docs.read", TargetScope: store.TargetScope{DocumentID: "doc-1"}, GrantID: googleGrant.GrantID},
			{ConnectionID: notionConnection.ConnectionID, AccountEpoch: notionConnection.AccountEpoch, ActionID: "notion.append_brief", TargetScope: store.TargetScope{PageID: "page-1"}, GrantID: notionGrant.GrantID},
		},
		SpendPolicy: store.RoutineSpendPolicy{Route: "none", PaidFallback: "denied", MaxEngineSteps: 0, MaxOutputBytes: 4096},
	}
	for _, mutate := range mutations {
		mutate(&spec)
	}
	routine, revision, err := fixture.store.CreateRoutine(context.Background(), "work", requestID, spec, 1002)
	if err != nil {
		t.Fatal(err)
	}
	return routine, revision, googleConnection, notionConnection
}

func briefSteps() []store.RoutineStepSpec {
	return []store.RoutineStepSpec{
		{StepID: "read_source", Kind: store.RoutineStepGatewayCall, ActionID: "google.docs.read", Input: jsontext.Value(`{"doc_id":"doc-1"}`)},
		{StepID: "format_brief", Kind: store.RoutineStepFormat, Template: "# Operations brief\n\n{{steps.read_source.text}}"},
		{StepID: "append_brief", Kind: store.RoutineStepGatewayCall, ActionID: "notion.append_brief", Input: jsontext.Value(`{"page_id":"page-1","content":"{{steps.format_brief.text}}"}`)},
	}
}

func attachStepConnections(steps []store.RoutineStepSpec, googleConnection, notionConnection store.Connection) []store.RoutineStepSpec {
	for index := range steps {
		switch steps[index].ActionID {
		case "google.docs.read", "google.drive.search":
			steps[index].ConnectionID = googleConnection.ConnectionID
		case "notion.append_brief", "notion.update_page":
			steps[index].ConnectionID = notionConnection.ConnectionID
		}
	}
	return steps
}

func TestJournaledGoogleFormatNotionRoutineCompletes(t *testing.T) {
	fixture := newServiceFixture(t)
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, briefSteps(), "create-routine-complete")
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	planned, err := fixture.store.PlanManualOccurrence(context.Background(), "work", routine.RoutineID, "manual-complete", fixture.clock.Now().UnixMilli())
	if err != nil || !planned.Created {
		t.Fatalf("manual plan=%+v err=%v", planned, err)
	}
	if err = fixture.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	fixture.service.Wait()
	occurrence, err := fixture.store.InspectRoutineOccurrence(context.Background(), planned.Occurrence.OccurrenceID)
	if err != nil {
		t.Fatal(err)
	}
	if occurrence.State != store.RoutineOccurrenceCompleted || occurrence.DeliveryState != store.RoutineDeliveryDelivered || occurrence.TaskID == 0 || occurrence.RunID == 0 || occurrence.ResultID == 0 {
		t.Fatalf("occurrence=%+v", occurrence)
	}
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunCompleted || len(detail.Steps) != 3 {
		t.Fatalf("run=%+v steps=%+v", detail.Run, detail.Steps)
	}
	for _, step := range detail.Steps {
		if step.State != store.RoutineStepCompleted {
			t.Fatalf("step not completed: %+v", step)
		}
	}
	if got := fixture.notion.callCount("notion.append_brief", "source content"); got != 1 {
		t.Fatalf("notion append count=%d calls=%v", got, fixture.notion.calls)
	}
	if got := fixture.google.callCount("google.docs.read", "doc-1"); got != 1 {
		t.Fatalf("google read count=%d", got)
	}
	if fixture.service.RunError(detail.Run.RunID) != "" {
		t.Fatalf("runner error %s", fixture.service.RunError(detail.Run.RunID))
	}
	view, err := fixture.store.InspectRoutineView(context.Background(), "work", routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Occurrences) != 1 || len(view.Deliveries) != 1 || len(view.Runs) != 1 || view.Deliveries[0].State != store.RoutineDeliveryDelivered {
		t.Fatalf("routine view=%+v", view)
	}
}

func providerQuestionInput() *store.ProviderQuestionInput {
	return &store.ProviderQuestionInput{ProviderRequestID: "provider-rq-1", ProviderRequestVersion: 1, ProviderAction: "notion.confirm_write", Target: jsontext.Value(`{"page_id":"page-1"}`), Choices: []string{"allow", "decline"}}
}

func questionSteps() []store.RoutineStepSpec {
	return []store.RoutineStepSpec{
		{StepID: "write_confirmed", Kind: store.RoutineStepGatewayCall, ActionID: "notion.append_brief", Input: jsontext.Value(`{"page_id":"page-1","content":"confirmed-write"}`)},
		{StepID: "write_question", Kind: store.RoutineStepGatewayCall, ActionID: "notion.append_brief", Input: jsontext.Value(`{"page_id":"page-1","content":"needs-approval"}`)},
	}
}

func installQuestionAdapter(fixture *serviceFixture) {
	var asked atomic.Bool
	fixture.notion.execute = func(request connections.ExecuteRequest) (jsontext.Value, *connections.ActionError) {
		if strings.Contains(request.Payload.String(), "needs-approval") && asked.CompareAndSwap(false, true) {
			return nil, &connections.ActionError{Kind: "provider_question", Message: "provider requires approval", Question: providerQuestionInput()}
		}
		return jsontext.Value(`{"applied":true}`), nil
	}
}

func runManualAndWait(t *testing.T, fixture *serviceFixture, routine store.Routine, manualID string) store.RoutineOccurrence {
	t.Helper()
	planned, err := fixture.store.PlanManualOccurrence(context.Background(), "work", routine.RoutineID, manualID, fixture.clock.Now().UnixMilli())
	if err != nil || !planned.Created {
		t.Fatalf("manual plan=%+v err=%v", planned, err)
	}
	if err = fixture.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	fixture.service.Wait()
	occurrence, err := fixture.store.InspectRoutineOccurrence(context.Background(), planned.Occurrence.OccurrenceID)
	if err != nil {
		t.Fatal(err)
	}
	return occurrence
}

func TestProviderQuestionContinuationResumesWithoutReplayingConfirmedWrite(t *testing.T) {
	fixture := newServiceFixture(t)
	installQuestionAdapter(fixture)
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, questionSteps(), "create-routine-question")
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	occurrence := runManualAndWait(t, fixture, routine, "manual-question")
	if occurrence.State != store.RoutineOccurrenceWaitingQuestion || occurrence.RunID == 0 {
		t.Fatalf("waiting occurrence=%+v", occurrence)
	}
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunWaitingQuestion || detail.Run.PendingQuestionID == "" || detail.Steps[0].State != store.RoutineStepCompleted || detail.Steps[1].State != store.RoutineStepWaitingQuestion {
		t.Fatalf("waiting detail=%+v steps=%+v", detail.Run, detail.Steps)
	}
	question, err := fixture.store.InspectProviderQuestion(context.Background(), detail.Run.PendingQuestionID)
	if err != nil {
		t.Fatal(err)
	}
	if question.OriginatingRunID != detail.Run.RunID || question.OriginatingStepID != 1 || !strings.Contains(question.PriorCompletedStepReceipts.String(), "write_confirmed") || !strings.Contains(question.ContinuationRef, "routine:") {
		t.Fatalf("question continuation evidence=%+v", question)
	}
	if got := fixture.notion.callCount("notion.append_brief", "confirmed-write"); got != 1 {
		t.Fatalf("confirmed write count before resume=%d", got)
	}
	fixture.clock.Set(fixture.clock.Now().Add(time.Second))
	if _, err = fixture.service.gateway.SettleProviderQuestion(context.Background(), connections.QuestionSettlementInput{QuestionID: question.QuestionID, ProviderRequestID: question.ProviderRequestID, RequestVersion: question.ProviderRequestVersion, Operation: "allow", Choice: "allow", SettledBy: "owner", IdempotencyKey: "settle-allow-1"}); err != nil {
		t.Fatal(err)
	}
	resumeService := NewService(context.Background(), fixture.store, fixture.service.gateway, nil, fixture.clock.Now)
	if err = resumeService.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	resumeService.Wait()
	detail, err = fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunCompleted || detail.Steps[0].State != store.RoutineStepCompleted || detail.Steps[1].State != store.RoutineStepCompleted {
		t.Fatalf("resumed detail=%+v steps=%+v", detail.Run, detail.Steps)
	}
	if got := fixture.notion.callCount("notion.append_brief", "confirmed-write"); got != 1 {
		t.Fatalf("confirmed write replayed; count=%d", got)
	}
	if got := fixture.notion.callCount("notion.append_brief", "needs-approval"); got != 2 {
		t.Fatalf("waiting step count=%d", got)
	}
	if detail.Steps[1].ActionCallID == "" || detail.Steps[0].ActionCallID == detail.Steps[1].ActionCallID {
		t.Fatalf("action identity evidence invalid: %+v", detail.Steps)
	}
}

func TestProviderQuestionDeclineLeavesRunWaiting(t *testing.T) {
	fixture := newServiceFixture(t)
	installQuestionAdapter(fixture)
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, questionSteps(), "create-routine-decline")
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	occurrence := runManualAndWait(t, fixture, routine, "manual-decline")
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	question, err := fixture.store.InspectProviderQuestion(context.Background(), detail.Run.PendingQuestionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.service.gateway.SettleProviderQuestion(context.Background(), connections.QuestionSettlementInput{QuestionID: question.QuestionID, ProviderRequestID: question.ProviderRequestID, RequestVersion: question.ProviderRequestVersion, Operation: "decline", Choice: "decline", SettledBy: "owner", IdempotencyKey: "settle-decline-1"}); err != nil {
		t.Fatal(err)
	}
	if err = fixture.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	fixture.service.Wait()
	detail, err = fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunWaitingQuestion || detail.Steps[1].State != store.RoutineStepWaitingQuestion {
		t.Fatalf("decline bypassed or finished the run: %+v %+v", detail.Run, detail.Steps)
	}
	if got := fixture.notion.callCount("notion.append_brief", "needs-approval"); got != 1 {
		t.Fatalf("declined step retried count=%d", got)
	}
	queued, err := fixture.store.PlanManualOccurrence(context.Background(), "work", routine.RoutineID, "manual-after-decline", fixture.clock.Now().Add(time.Millisecond).UnixMilli())
	if err != nil || !queued.Created || queued.Occurrence.OccurrenceID == occurrence.OccurrenceID {
		t.Fatalf("queued after decline=%+v err=%v", queued, err)
	}
	if err = fixture.service.CancelRun(context.Background(), occurrence.RunID); err != nil {
		t.Fatal(err)
	}
	fixture.service.Wait()
	detail, err = fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil || detail.Run.State != store.RoutineRunCancelled || detail.Run.PendingQuestionID != "" {
		t.Fatalf("cancelled declined run=%+v %v", detail.Run, err)
	}
	cancelledOccurrence, err := fixture.store.InspectRoutineOccurrence(context.Background(), occurrence.OccurrenceID)
	if err != nil || cancelledOccurrence.State != store.RoutineOccurrenceCancelled {
		t.Fatalf("cancelled occurrence=%+v %v", cancelledOccurrence, err)
	}
	queuedOccurrence, err := fixture.store.InspectRoutineOccurrence(context.Background(), queued.Occurrence.OccurrenceID)
	if err != nil || queuedOccurrence.State != store.RoutineOccurrenceCompleted || queuedOccurrence.RunID == 0 || queuedOccurrence.RunID == occurrence.RunID {
		t.Fatalf("cancellation did not drain queued occurrence=%+v %v", queuedOccurrence, err)
	}
}

func TestCancelPendingQuestionRunInvalidatesExactQuestion(t *testing.T) {
	fixture := newServiceFixture(t)
	installQuestionAdapter(fixture)
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, questionSteps(), "create-routine-cancel-pending")
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	occurrence := runManualAndWait(t, fixture, routine, "manual-cancel-pending")
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	questionID := detail.Run.PendingQuestionID
	if err = fixture.service.CancelRun(context.Background(), occurrence.RunID); err != nil {
		t.Fatal(err)
	}
	question, err := fixture.store.InspectProviderQuestion(context.Background(), questionID)
	if err != nil || question.State != "invalidated" {
		t.Fatalf("pending question after cancellation=%+v %v", question, err)
	}
	if _, err = fixture.service.gateway.SettleProviderQuestion(context.Background(), connections.QuestionSettlementInput{QuestionID: question.QuestionID, ProviderRequestID: question.ProviderRequestID, RequestVersion: question.ProviderRequestVersion, Operation: "allow", Choice: "allow", SettledBy: "owner", IdempotencyKey: "settle-after-cancel"}); err == nil {
		t.Fatal("invalidated question accepted a late settlement")
	}
}

func TestUncertainWriteStopsInWaitingRecovery(t *testing.T) {
	fixture := newServiceFixture(t)
	fixture.notion.execute = func(connections.ExecuteRequest) (jsontext.Value, *connections.ActionError) {
		return nil, &connections.ActionError{Kind: "uncertain", Message: "provider write outcome is uncertain"}
	}
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, []store.RoutineStepSpec{{StepID: "write_uncertain", Kind: store.RoutineStepGatewayCall, ActionID: "notion.append_brief", Input: jsontext.Value(`{"page_id":"page-1","content":"uncertain-write"}`)}}, "create-routine-uncertain")
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	occurrence := runManualAndWait(t, fixture, routine, "manual-uncertain")
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunWaitingRecovery || detail.Steps[0].State != store.RoutineStepUncertain || detail.Steps[0].ActionCallID == "" {
		t.Fatalf("uncertain detail=%+v steps=%+v", detail.Run, detail.Steps)
	}
	intent, err := fixture.store.InspectActionIntent(context.Background(), detail.Steps[0].ActionCallID)
	if err != nil || intent.State != "uncertain" {
		t.Fatalf("intent=%+v err=%v", intent, err)
	}
	deleted, err := fixture.store.DeleteRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Second).UnixMilli())
	if err != nil || deleted.State != store.RoutineDeleted {
		t.Fatalf("delete=%+v err=%v", deleted, err)
	}
	detail, err = fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil || detail.Steps[0].State != store.RoutineStepUncertain || detail.Steps[0].ActionCallID != intent.ActionCallID {
		t.Fatalf("delete lost uncertain step evidence=%+v %v", detail.Steps, err)
	}
	intent, err = fixture.store.InspectActionIntent(context.Background(), detail.Steps[0].ActionCallID)
	if err != nil || intent.State != "uncertain" {
		t.Fatalf("delete lost uncertain write evidence=%+v err=%v", intent, err)
	}
}

func TestCancelWaitingRecoveryRunPreservesUncertainEvidence(t *testing.T) {
	fixture := newServiceFixture(t)
	fixture.notion.execute = func(connections.ExecuteRequest) (jsontext.Value, *connections.ActionError) {
		return nil, &connections.ActionError{Kind: "uncertain", Message: "provider write outcome is uncertain"}
	}
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, []store.RoutineStepSpec{{StepID: "write_uncertain", Kind: store.RoutineStepGatewayCall, ActionID: "notion.append_brief", Input: jsontext.Value(`{"page_id":"page-1","content":"uncertain-write"}`)}}, "create-routine-cancel-recovery")
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	occurrence := runManualAndWait(t, fixture, routine, "manual-cancel-recovery")
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil || detail.Run.State != store.RoutineRunWaitingRecovery {
		t.Fatalf("waiting recovery before cancel=%+v %v", detail.Run, err)
	}
	actionCallID := detail.Steps[0].ActionCallID
	if err = fixture.service.CancelRun(context.Background(), occurrence.RunID); err != nil {
		t.Fatal(err)
	}
	detail, err = fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil || detail.Run.State != store.RoutineRunCancelled || detail.Steps[0].State != store.RoutineStepUncertain || detail.Steps[0].ActionCallID != actionCallID {
		t.Fatalf("cancelled recovery detail=%+v steps=%+v %v", detail.Run, detail.Steps, err)
	}
	if err = fixture.store.FailRoutineRun(context.Background(), occurrence.RunID, 0, "late recovery failure", fixture.clock.Now().UnixMilli()); err == nil {
		t.Fatal("late failure overwrote a cancelled recovery boundary")
	}
	detail, err = fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil || detail.Run.State != store.RoutineRunCancelled || detail.Steps[0].State != store.RoutineStepUncertain {
		t.Fatalf("late failure changed cancellation evidence=%+v steps=%+v %v", detail.Run, detail.Steps, err)
	}
	intent, err := fixture.store.InspectActionIntent(context.Background(), actionCallID)
	if err != nil || intent.State != "uncertain" {
		t.Fatalf("cancellation overwrote uncertain write evidence=%+v %v", intent, err)
	}
	cancelledOccurrence, err := fixture.store.InspectRoutineOccurrence(context.Background(), occurrence.OccurrenceID)
	if err != nil || cancelledOccurrence.State != store.RoutineOccurrenceCancelled {
		t.Fatalf("cancelled recovery occurrence=%+v %v", cancelledOccurrence, err)
	}
}

func TestConfirmedUncertainWriteResumesWithoutReplaying(t *testing.T) {
	fixture := newServiceFixture(t)
	fixture.notion.execute = func(connections.ExecuteRequest) (jsontext.Value, *connections.ActionError) {
		return nil, &connections.ActionError{Kind: "uncertain", Message: "provider write outcome is uncertain"}
	}
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, []store.RoutineStepSpec{{StepID: "write_uncertain", Kind: store.RoutineStepGatewayCall, ActionID: "notion.append_brief", Input: jsontext.Value(`{"page_id":"page-1","content":"uncertain-write"}`)}}, "create-routine-recover")
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	occurrence := runManualAndWait(t, fixture, routine, "manual-recover")
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil || detail.Run.State != store.RoutineRunWaitingRecovery {
		t.Fatalf("waiting recovery detail=%+v %v", detail.Run, err)
	}
	if err = fixture.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	fixture.service.Wait()
	if got := fixture.notion.callCount("notion.append_brief", "uncertain-write"); got != 1 {
		t.Fatalf("unreconciled write replayed; count=%d", got)
	}
	intent, err := fixture.store.InspectActionIntent(context.Background(), detail.Steps[0].ActionCallID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.store.ReconcileActionIntent(context.Background(), intent.ActionCallID, intent.ConnectionID, intent.AccountEpoch, "confirmed", `{"applied":true}`, "", fixture.clock.Now().Add(time.Second).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err = fixture.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	fixture.service.Wait()
	detail, err = fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil || detail.Run.State != store.RoutineRunCompleted || detail.Steps[0].State != store.RoutineStepCompleted {
		t.Fatalf("recovered detail=%+v steps=%+v %v", detail.Run, detail.Steps, err)
	}
	if got := fixture.notion.callCount("notion.append_brief", "uncertain-write"); got != 1 {
		t.Fatalf("confirmed write replayed during recovery; count=%d", got)
	}
}

func TestDowntimeCatchUpRecordsMissedCountFiresOnceAndAdvances(t *testing.T) {
	fixture := newServiceFixture(t)
	anchor := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	steps := briefSteps()
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, steps, "create-routine-catchup")
	// The fixture schedule is one minute. Enable it four minutes after its first planned fire.
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, anchor+60_000, anchor+60_000)
	if err != nil {
		t.Fatal(err)
	}
	fixture.clock.Set(time.UnixMilli(anchor + 4*60_000 + 30_000))
	if err = fixture.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	fixture.service.Wait()
	occurrences, err := fixture.store.ListRoutineOccurrences(context.Background(), routine.RoutineID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(occurrences) != 1 {
		t.Fatalf("catch-up occurrence count=%d %+v", len(occurrences), occurrences)
	}
	occurrence := occurrences[0]
	if occurrence.PlannedAt != anchor+60_000 || occurrence.MissedCount != 3 || occurrence.State != store.RoutineOccurrenceCompleted {
		t.Fatalf("catch-up occurrence=%+v", occurrence)
	}
	inspected, _, err := fixture.store.InspectRoutine(context.Background(), "work", routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if inspected.NextFireAt != anchor+5*60_000 {
		t.Fatalf("next fire after catch-up=%d want %d", inspected.NextFireAt, anchor+5*60_000)
	}
	if got := fixture.notion.callCount("notion.append_brief", "source content"); got != 1 {
		t.Fatalf("catch-up fired %d times", got)
	}
	_ = revision
}

func waitForSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for routine provider step")
	}
}

func TestOverlapCapCoalescedPendingDrainsAfterActiveRun(t *testing.T) {
	fixture := newServiceFixture(t)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var once sync.Once
	fixture.google.execute = func(connections.ExecuteRequest) (jsontext.Value, *connections.ActionError) {
		once.Do(func() { close(started) })
		<-release
		return jsontext.Value(`{"document_id":"doc-1","title":"Source","revision_id":"rev-1","text":"source content"}`), nil
	}
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, briefSteps(), "create-routine-overlap")
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	first, err := fixture.store.PlanManualOccurrence(context.Background(), "work", routine.RoutineID, "manual-overlap-active", fixture.clock.Now().UnixMilli())
	if err != nil || !first.Created {
		t.Fatalf("first manual=%+v err=%v", first, err)
	}
	if err = fixture.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitForSignal(t, started)
	queued, err := fixture.store.PlanManualOccurrence(context.Background(), "work", routine.RoutineID, "manual-overlap-queued", fixture.clock.Now().Add(time.Millisecond).UnixMilli())
	if err != nil || !queued.Created || queued.Occurrence.OccurrenceID == first.Occurrence.OccurrenceID {
		t.Fatalf("queued manual=%+v err=%v", queued, err)
	}
	coalesced, err := fixture.store.PlanManualOccurrence(context.Background(), "work", routine.RoutineID, "manual-overlap-coalesced", fixture.clock.Now().Add(2*time.Millisecond).UnixMilli())
	if err != nil || coalesced.Created || !coalesced.Coalesced || coalesced.Occurrence.OccurrenceID != queued.Occurrence.OccurrenceID {
		t.Fatalf("coalesced manual=%+v err=%v", coalesced, err)
	}
	if err = fixture.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	activeOccurrence, err := fixture.store.InspectRoutineOccurrence(context.Background(), first.Occurrence.OccurrenceID)
	if err != nil {
		t.Fatal(err)
	}
	if activeOccurrence.State != store.RoutineOccurrenceAdmitted || activeOccurrence.DeliveryState != store.RoutineDeliveryDelivered || activeOccurrence.RunID == 0 || activeOccurrence.ResultID != 0 {
		t.Fatalf("active occurrence does not separate delivered delivery from incomplete completion: %+v", activeOccurrence)
	}
	queuedOccurrence, err := fixture.store.InspectRoutineOccurrence(context.Background(), queued.Occurrence.OccurrenceID)
	if err != nil {
		t.Fatal(err)
	}
	if queuedOccurrence.State != store.RoutineOccurrencePending || queuedOccurrence.DeliveryState != store.RoutineDeliveryPending || queuedOccurrence.RunID != 0 {
		t.Fatalf("tick admitted a queued occurrence while one run was active: %+v", queuedOccurrence)
	}
	close(release)
	fixture.service.Wait()
	occurrences, err := fixture.store.ListRoutineOccurrences(context.Background(), routine.RoutineID, 10)
	if err != nil || len(occurrences) != 2 {
		t.Fatalf("overlap occurrence count=%d %+v %v", len(occurrences), occurrences, err)
	}
	runIDs := map[int64]bool{}
	for _, occurrence := range occurrences {
		if occurrence.State != store.RoutineOccurrenceCompleted || occurrence.RunID == 0 {
			t.Fatalf("overlap occurrence incomplete=%+v", occurrence)
		}
		runIDs[occurrence.RunID] = true
	}
	if len(runIDs) != 2 {
		t.Fatalf("overlap run ids=%v", runIDs)
	}
	queuedOccurrence, err = fixture.store.InspectRoutineOccurrence(context.Background(), queued.Occurrence.OccurrenceID)
	if err != nil {
		t.Fatal(err)
	}
	if queuedOccurrence.CoalescedCount != 1 {
		t.Fatalf("queued occurrence coalesced count=%+v", queuedOccurrence)
	}
	if got := fixture.google.callCount("google.docs.read", "doc-1"); got != 2 {
		t.Fatalf("overlap executions=%d", got)
	}
}

func TestBlockedQuestionRoutineDoesNotBlockUnrelatedRoutine(t *testing.T) {
	fixture := newServiceFixture(t)
	installQuestionAdapter(fixture)
	blockedRoutine, blockedRevision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, questionSteps(), "create-routine-blocked")
	blockedRoutine, err := fixture.store.EnableRoutine(context.Background(), "work", blockedRoutine.RoutineID, blockedRevision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	blockedOccurrence := runManualAndWait(t, fixture, blockedRoutine, "manual-blocked-question")
	blockedDetail, err := fixture.store.InspectRoutineRun(context.Background(), blockedOccurrence.RunID)
	if err != nil || blockedDetail.Run.State != store.RoutineRunWaitingQuestion {
		t.Fatalf("blocked run=%+v %v", blockedDetail.Run, err)
	}

	independentRoutine, independentRevision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, briefSteps(), "create-routine-independent")
	independentRoutine, err = fixture.store.EnableRoutine(context.Background(), "work", independentRoutine.RoutineID, independentRevision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	independentOccurrence := runManualAndWait(t, fixture, independentRoutine, "manual-independent")
	if independentOccurrence.State != store.RoutineOccurrenceCompleted || independentOccurrence.ResultID == 0 {
		t.Fatalf("independent occurrence=%+v", independentOccurrence)
	}
	blockedDetail, err = fixture.store.InspectRoutineRun(context.Background(), blockedOccurrence.RunID)
	if err != nil || blockedDetail.Run.State != store.RoutineRunWaitingQuestion {
		t.Fatalf("independent completion disturbed blocked run=%+v %v", blockedDetail.Run, err)
	}
}

func TestProviderOutageRoutineDoesNotBlockUnrelatedRoutine(t *testing.T) {
	fixture := newServiceFixture(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseOutage := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseOutage)
	var blockNext atomic.Bool
	blockNext.Store(true)
	fixture.google.execute = func(request connections.ExecuteRequest) (jsontext.Value, *connections.ActionError) {
		if request.ActionID == "google.docs.read" && blockNext.CompareAndSwap(true, false) {
			close(started)
			<-release
			return nil, &connections.ActionError{Kind: "failed", Message: "provider outage"}
		}
		return jsontext.Value(`{"document_id":"doc-1","title":"Source","revision_id":"rev-1","text":"source content"}`), nil
	}
	independentWrite := make(chan struct{})
	var writeOnce sync.Once
	fixture.notion.execute = func(connections.ExecuteRequest) (jsontext.Value, *connections.ActionError) {
		writeOnce.Do(func() { close(independentWrite) })
		return jsontext.Value(`{"applied":true}`), nil
	}
	blockedRoutine, blockedRevision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, briefSteps(), "create-routine-provider-outage")
	blockedRoutine, err := fixture.store.EnableRoutine(context.Background(), "work", blockedRoutine.RoutineID, blockedRevision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	planned, err := fixture.store.PlanManualOccurrence(context.Background(), "work", blockedRoutine.RoutineID, "manual-provider-outage", fixture.clock.Now().UnixMilli())
	if err != nil || !planned.Created {
		t.Fatalf("blocked manual plan=%+v err=%v", planned, err)
	}
	run, admitted, err := fixture.service.AdmitOccurrence(context.Background(), planned.Occurrence.OccurrenceID)
	if err != nil || !admitted || run.RunID == 0 {
		t.Fatalf("blocked admission run=%+v admitted=%v err=%v", run, admitted, err)
	}
	waitForSignal(t, started)

	independentRoutine, independentRevision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, briefSteps(), "create-routine-outage-independent")
	independentRoutine, err = fixture.store.EnableRoutine(context.Background(), "work", independentRoutine.RoutineID, independentRevision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	independentPlan, err := fixture.store.PlanManualOccurrence(context.Background(), "work", independentRoutine.RoutineID, "manual-outage-independent", fixture.clock.Now().UnixMilli())
	if err != nil || !independentPlan.Created {
		t.Fatalf("independent manual plan=%+v err=%v", independentPlan, err)
	}
	if err = fixture.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitForSignal(t, independentWrite)
	blockedDetail, err := fixture.store.InspectRoutineRun(context.Background(), run.RunID)
	if err != nil || blockedDetail.Run.State != store.RoutineRunRunning || blockedDetail.Steps[0].State != store.RoutineStepPending {
		t.Fatalf("independent progress disturbed the outage run=%+v steps=%+v %v", blockedDetail.Run, blockedDetail.Steps, err)
	}
	releaseOutage()
	fixture.service.Wait()
	independentOccurrence, err := fixture.store.InspectRoutineOccurrence(context.Background(), independentPlan.Occurrence.OccurrenceID)
	if err != nil || independentOccurrence.State != store.RoutineOccurrenceCompleted || independentOccurrence.ResultID == 0 {
		t.Fatalf("provider outage blocked the independent occurrence=%+v %v", independentOccurrence, err)
	}
	blockedOccurrence, err := fixture.store.InspectRoutineOccurrence(context.Background(), planned.Occurrence.OccurrenceID)
	if err != nil || blockedOccurrence.State != store.RoutineOccurrenceFailed {
		t.Fatalf("outage occurrence after release=%+v %v", blockedOccurrence, err)
	}
}

func TestRevokedGrantFailsClosedBeforeNotionWrite(t *testing.T) {
	fixture := newServiceFixture(t)
	routine, revision, _, notionConnection := createGoogleNotionRoutine(t, fixture, fixture.custody, briefSteps(), "create-routine-revoked-grant")
	grants, err := fixture.store.ListConnectionGrants(context.Background(), notionConnection.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	notionGrantID := ""
	for _, grant := range grants {
		if grant.ActionID == "notion.append_brief" {
			notionGrantID = grant.GrantID
		}
	}
	if notionGrantID == "" {
		t.Fatal("notion grant missing")
	}
	revokeErr := make(chan error, 1)
	revoked := atomic.Bool{}
	fixture.google.execute = func(request connections.ExecuteRequest) (jsontext.Value, *connections.ActionError) {
		if request.ActionID == "google.docs.read" && revoked.CompareAndSwap(false, true) {
			_, err := fixture.store.RevokeConnectionGrant(context.Background(), notionGrantID, fixture.clock.Now().UnixMilli())
			revokeErr <- err
		}
		return jsontext.Value(`{"document_id":"doc-1","title":"Source","revision_id":"rev-1","text":"source content"}`), nil
	}
	routine, err = fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	occurrence := runManualAndWait(t, fixture, routine, "manual-revoked-grant")
	if err = <-revokeErr; err != nil {
		t.Fatal(err)
	}
	if occurrence.State != store.RoutineOccurrenceFailed {
		t.Fatalf("revoked-grant occurrence=%+v", occurrence)
	}
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunFailed || detail.Steps[0].State != store.RoutineStepCompleted || detail.Steps[2].State != store.RoutineStepFailed {
		t.Fatalf("revoked-grant journal=%+v", detail)
	}
	if got := fixture.google.callCount("google.docs.read", "doc-1"); got != 1 {
		t.Fatalf("google read count=%d", got)
	}
	if got := fixture.notion.callCount("notion.append_brief", "source content"); got != 0 {
		t.Fatalf("revoked notion grant was used %d times", got)
	}
}

func TestPauseRetainsAlreadyAdmittedActiveRun(t *testing.T) {
	fixture := newServiceFixture(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce, releaseOnce sync.Once
	fixture.notion.execute = func(connections.ExecuteRequest) (jsontext.Value, *connections.ActionError) {
		startOnce.Do(func() { close(started) })
		<-release
		return jsontext.Value(`{"applied":true}`), nil
	}
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, briefSteps(), "create-routine-pause-active")
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	planned, err := fixture.store.PlanManualOccurrence(context.Background(), "work", routine.RoutineID, "manual-pause-active", fixture.clock.Now().UnixMilli())
	if err != nil || !planned.Created {
		t.Fatalf("manual pause-active plan=%+v err=%v", planned, err)
	}
	if err = fixture.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("active notion write did not start")
	}
	if _, err = fixture.store.PauseRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err = fixture.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	releaseOnce.Do(func() { close(release) })
	fixture.service.Wait()
	occurrence, err := fixture.store.InspectRoutineOccurrence(context.Background(), planned.Occurrence.OccurrenceID)
	if err != nil || occurrence.State != store.RoutineOccurrenceCompleted {
		t.Fatalf("pause cancelled or failed active occurrence=%+v %v", occurrence, err)
	}
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil || detail.Run.State != store.RoutineRunCompleted {
		t.Fatalf("pause lost active run completion=%+v %v", detail.Run, err)
	}
	if got := fixture.notion.callCount("notion.append_brief", "source content"); got != 1 {
		t.Fatalf("paused active write count=%d", got)
	}
	paused, _, err := fixture.store.InspectRoutine(context.Background(), "work", routine.RoutineID)
	if err != nil || paused.State != store.RoutinePaused || paused.NextFireAt != 0 {
		t.Fatalf("routine after pause=%+v %v", paused, err)
	}
}

func TestResumeSkipsPausedIntervalAndNextFireHasNoCatchUp(t *testing.T) {
	fixture := newServiceFixture(t)
	anchor := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	fixture.clock.Set(anchor)
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, briefSteps(), "create-routine-resume")
	firstFire := anchor.Add(time.Minute).UnixMilli()
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, firstFire, anchor.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	pauseAt := anchor.Add(10 * time.Second).UnixMilli()
	routine, err = fixture.store.PauseRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, pauseAt)
	if err != nil || routine.State != store.RoutinePaused {
		t.Fatalf("pause=%+v err=%v", routine, err)
	}
	resumeNow := anchor.Add(4*time.Minute + 30*time.Second)
	fixture.clock.Set(resumeNow)
	next, hasNext, err := NextAfter(revision.ScheduleKind, revision.Schedule, resumeNow)
	if err != nil || !hasNext {
		t.Fatalf("next after resume=%s %v %v", next, hasNext, err)
	}
	routine, err = fixture.store.ResumeRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, next.UnixMilli(), resumeNow.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if err = fixture.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	fixture.service.Wait()
	occurrences, err := fixture.store.ListRoutineOccurrences(context.Background(), routine.RoutineID, 10)
	if err != nil || len(occurrences) != 0 {
		t.Fatalf("resume created catch-up occurrences=%+v err=%v", occurrences, err)
	}
	fixture.clock.Set(next.Add(time.Millisecond))
	if err = fixture.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	fixture.service.Wait()
	occurrences, err = fixture.store.ListRoutineOccurrences(context.Background(), routine.RoutineID, 10)
	if err != nil || len(occurrences) != 1 {
		t.Fatalf("post-resume occurrences=%+v err=%v", occurrences, err)
	}
	if occurrences[0].PlannedAt != next.UnixMilli() || occurrences[0].MissedCount != 0 || occurrences[0].State != store.RoutineOccurrenceCompleted {
		t.Fatalf("post-resume occurrence=%+v", occurrences[0])
	}
}

type scriptedSynthesizer struct {
	mu       sync.Mutex
	output   string
	requests []SynthesisRequest
}

func (s *scriptedSynthesizer) Synthesize(_ context.Context, request SynthesisRequest) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, request)
	return s.output, nil
}

func (s *scriptedSynthesizer) requestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func TestFormatOutputExceedsSpendBoundBeforeNotionWrite(t *testing.T) {
	fixture := newServiceFixture(t)
	steps := []store.RoutineStepSpec{
		{StepID: "format_brief", Kind: store.RoutineStepFormat, Template: "this format output is intentionally over the tiny test bound"},
		{StepID: "append_brief", Kind: store.RoutineStepGatewayCall, ActionID: "notion.append_brief", Input: jsontext.Value(`{"page_id":"page-1","content":"{{steps.format_brief.text}}"}`)},
	}
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, steps, "create-routine-format-bound", func(spec *store.RoutineSpec) {
		spec.SpendPolicy.MaxOutputBytes = 20
	})
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	occurrence := runManualAndWait(t, fixture, routine, "manual-format-bound")
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunFailed || detail.Steps[0].State != store.RoutineStepFailed || !strings.Contains(detail.Steps[0].ErrorText, "output bound") {
		t.Fatalf("format bound detail=%+v steps=%+v", detail.Run, detail.Steps)
	}
	if detail.Steps[1].State != store.RoutineStepPending || detail.Steps[1].ActionCallID != "" {
		t.Fatalf("notion step ran after format bound failure: %+v", detail.Steps[1])
	}
	if got := fixture.notion.callCount("notion.append_brief", ""); got != 0 {
		t.Fatalf("notion write count=%d", got)
	}
}

func TestGatewayOutputExceedsSpendBoundBeforeStepCompletion(t *testing.T) {
	fixture := newServiceFixture(t)
	fixture.google.execute = func(connections.ExecuteRequest) (jsontext.Value, *connections.ActionError) {
		return jsontext.Value(`{"document_id":"doc-1","title":"Source","revision_id":"rev-1","text":"` + strings.Repeat("x", 80) + `"}`), nil
	}
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, briefSteps(), "create-routine-gateway-bound", func(spec *store.RoutineSpec) {
		spec.SpendPolicy.MaxOutputBytes = 20
	})
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	occurrence := runManualAndWait(t, fixture, routine, "manual-gateway-bound")
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunFailed || detail.Steps[0].State != store.RoutineStepFailed || !strings.Contains(detail.Steps[0].ErrorText, "output bound") {
		t.Fatalf("gateway bound detail=%+v step=%+v", detail.Run, detail.Steps[0])
	}
	if detail.Steps[1].State != store.RoutineStepPending || detail.Steps[2].State != store.RoutineStepPending {
		t.Fatalf("later steps ran after gateway bound failure: %+v", detail.Steps)
	}
}

// A documents.get response with malformed tab structure, including an element
// carrying two members of one union in a child tab that is selected whole,
// must fail the read step through the real Google adapter, so the routine
// never formats or writes a brief from it to Notion. The valid case shows the
// same path completes when the structure is sound, including the masked empty
// elements Google returns for a section break and a person chip.
func TestMalformedGoogleDocsTabsFailBeforeNotionWrite(t *testing.T) {
	const validTab = `{"documentTab":{"body":{"content":[{},{"paragraph":{"elements":[{"textRun":{"content":"kept "}},{},{"textRun":{"content":"text\n"}}]}}]}}}`
	withChild := func(child string) string { return validTab[:len(validTab)-1] + `,"childTabs":[` + child + `]}` }
	for _, tc := range []struct {
		name, tabs string
		valid      bool
	}{
		{name: "valid masked tab", tabs: `[` + withChild(validTab) + `]`, valid: true},
		{name: "null root tab", tabs: `[null]`},
		{name: "empty root tab", tabs: `[{}]`},
		{name: "malformed child tab beside valid text", tabs: `[` + withChild(`{}`) + `]`},
		{name: "malformed root tab after valid text", tabs: `[` + validTab + `,{"documentTab":{}}]`},
		{name: "malformed element beside valid text", tabs: `[{"documentTab":{"body":{"content":[{"paragraph":{"elements":[{"textRun":{"content":"kept\n"}}]}},{"table":{"tableRows":[{"tableCells":[null]}]}}]}}}]`},
		{name: "section break and paragraph in one child element", tabs: `[` + withChild(`{"documentTab":{"body":{"content":[{"sectionBreak":{},"paragraph":{"elements":[{"textRun":{"content":"x"}}]}}]}}}`) + `]`},
		{name: "text run and person in one child paragraph element", tabs: `[` + withChild(`{"documentTab":{"body":{"content":[{"paragraph":{"elements":[{"textRun":{"content":"x"},"person":{"personProperties":{"email":"owner@example.com"}}}]}}]}}}`) + `]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"documentId":"doc-1","title":"Source","tabs":`+tc.tabs+`}`)
			}))
			t.Cleanup(server.Close)
			fixture := newServiceFixture(t)
			google := connections.DefaultAdapters(server.Client())["google"]
			fixture.google.execute = func(request connections.ExecuteRequest) (jsontext.Value, *connections.ActionError) {
				request.Connection.ServerURL = server.URL
				return google.Execute(context.Background(), request)
			}
			routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, briefSteps(), "create-routine-malformed-docs")
			routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
			if err != nil {
				t.Fatal(err)
			}
			occurrence := runManualAndWait(t, fixture, routine, "manual-malformed-docs")
			detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.valid {
				if detail.Run.State != store.RoutineRunCompleted || fixture.notion.callCount("notion.append_brief", "kept text") != 1 {
					t.Fatalf("valid docs read detail=%+v steps=%+v", detail.Run, detail.Steps)
				}
				return
			}
			if detail.Run.State != store.RoutineRunFailed || detail.Steps[0].State != store.RoutineStepFailed || !strings.Contains(detail.Steps[0].ErrorText, "malformed") {
				t.Fatalf("malformed docs read detail=%+v steps=%+v", detail.Run, detail.Steps)
			}
			if detail.Steps[1].State != store.RoutineStepPending || detail.Steps[2].State != store.RoutineStepPending || detail.Steps[2].ActionCallID != "" {
				t.Fatalf("later steps ran after a malformed docs read: %+v", detail.Steps)
			}
			if got := fixture.notion.callCount("notion.append_brief", ""); got != 0 {
				t.Fatalf("notion write count=%d after a malformed docs read", got)
			}
		})
	}
}

// A well-formed document with no text runs is a successful read with empty
// text, not a malformed one, so the documented brief template still writes
// its heading. The README states this outcome rather than promising that no
// empty brief is ever written.
func TestGoogleDocsWithoutTextWritesHeadingOnlyBrief(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"documentId":"doc-1","title":"Blank","tabs":[{"documentTab":{"body":{"content":[{}]}}}]}`)
	}))
	t.Cleanup(server.Close)
	fixture := newServiceFixture(t)
	google := connections.DefaultAdapters(server.Client())["google"]
	fixture.google.execute = func(request connections.ExecuteRequest) (jsontext.Value, *connections.ActionError) {
		request.Connection.ServerURL = server.URL
		return google.Execute(context.Background(), request)
	}
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, briefSteps(), "create-routine-blank-docs")
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	occurrence := runManualAndWait(t, fixture, routine, "manual-blank-docs")
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunCompleted {
		t.Fatalf("blank docs read detail=%+v steps=%+v", detail.Run, detail.Steps)
	}
	if total, headingOnly := fixture.notion.callCount("notion.append_brief", ""), fixture.notion.callCount("notion.append_brief", `"content":"# Operations brief\n\n"`); total != 1 || headingOnly != 1 {
		t.Fatalf("notion writes=%d heading-only writes=%d", total, headingOnly)
	}
}

func TestEngineOutputExceedsSpendBoundBeforeNotionWrite(t *testing.T) {
	// The bound admits the normalized read (about 70 bytes) and refuses the
	// larger synthesized output, so the engine step is the one that fails.
	const maxOutputBytes = 128
	read := `{"document_id":"doc-1","title":"Source","revision_id":"rev-1","text":"x"}`
	if len(read) >= maxOutputBytes {
		t.Fatalf("normalized read is %d bytes, not under the %d-byte bound", len(read), maxOutputBytes)
	}
	fixture := newServiceFixture(t)
	fixture.google.execute = func(connections.ExecuteRequest) (jsontext.Value, *connections.ActionError) {
		return jsontext.Value(read), nil
	}
	synthesizer := &scriptedSynthesizer{output: strings.Repeat("x", 2*maxOutputBytes)}
	fixture.service.synthesizer = synthesizer
	steps := []store.RoutineStepSpec{
		{StepID: "read_source", Kind: store.RoutineStepGatewayCall, ActionID: "google.docs.read", Input: jsontext.Value(`{"doc_id":"doc-1"}`)},
		{StepID: "synthesize_brief", Kind: store.RoutineStepEngineSynthesize, Template: "Summarize {{steps.read_source.text}}"},
		{StepID: "append_brief", Kind: store.RoutineStepGatewayCall, ActionID: "notion.append_brief", Input: jsontext.Value(`{"page_id":"page-1","content":"{{steps.synthesize_brief.text}}"}`)},
	}
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, steps, "create-routine-engine-bound", func(spec *store.RoutineSpec) {
		spec.SpendPolicy.Route = "included-allowance"
		spec.SpendPolicy.MaxEngineSteps = 1
		spec.SpendPolicy.MaxOutputBytes = maxOutputBytes
		allowTestSynthesisAdmission(t, spec)
	})
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	occurrence := runManualAndWait(t, fixture, routine, "manual-engine-bound")
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunFailed || detail.Steps[0].State != store.RoutineStepCompleted || detail.Steps[1].State != store.RoutineStepFailed || !strings.Contains(detail.Steps[1].ErrorText, "output bound") {
		t.Fatalf("engine bound detail=%+v steps=%+v", detail.Run, detail.Steps)
	}
	if detail.Steps[2].State != store.RoutineStepPending || detail.Steps[2].ActionCallID != "" {
		t.Fatalf("notion step ran after engine bound failure: %+v", detail.Steps[2])
	}
	if synthesizer.requestCount() != 1 || synthesizer.requests[0].MaxOutputBytes != maxOutputBytes {
		t.Fatalf("synthesis requests=%+v", synthesizer.requests)
	}
	if got := fixture.notion.callCount("notion.append_brief", ""); got != 0 {
		t.Fatalf("notion write count=%d", got)
	}
}

func TestProviderQuestionOnFirstStepResumesAfterAllow(t *testing.T) {
	fixture := newServiceFixture(t)
	installQuestionAdapter(fixture)
	steps := []store.RoutineStepSpec{{StepID: "write_question", Kind: store.RoutineStepGatewayCall, ActionID: "notion.append_brief", Input: jsontext.Value(`{"page_id":"page-1","content":"needs-approval"}`)}}
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, steps, "create-routine-first-question")
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	occurrence := runManualAndWait(t, fixture, routine, "manual-first-question")
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil || detail.Run.State != store.RoutineRunWaitingQuestion || detail.Steps[0].StepIndex != 0 {
		t.Fatalf("first-step waiting detail=%+v %+v %v", detail.Run, detail.Steps, err)
	}
	question, err := fixture.store.InspectProviderQuestion(context.Background(), detail.Run.PendingQuestionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.service.gateway.SettleProviderQuestion(context.Background(), connections.QuestionSettlementInput{QuestionID: question.QuestionID, ProviderRequestID: question.ProviderRequestID, RequestVersion: question.ProviderRequestVersion, Operation: "allow", Choice: "allow", SettledBy: "owner", IdempotencyKey: "settle-first-question"}); err != nil {
		t.Fatal(err)
	}
	if err = fixture.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	fixture.service.Wait()
	detail, err = fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil || detail.Run.State != store.RoutineRunCompleted || detail.Steps[0].State != store.RoutineStepCompleted {
		t.Fatalf("first-step resumed detail=%+v %+v %v", detail.Run, detail.Steps, err)
	}
	if got := fixture.notion.callCount("notion.append_brief", "needs-approval"); got != 2 {
		t.Fatalf("first-step write attempts=%d", got)
	}
}

func TestGatewayStepOutsideExactBindingFailsBeforeProviderCall(t *testing.T) {
	fixture := newServiceFixture(t)
	steps := []store.RoutineStepSpec{{StepID: "append_brief", Kind: store.RoutineStepGatewayCall, ActionID: "notion.append_brief", Input: jsontext.Value(`{"page_id":"page-2","content":"outside-binding"}`)}}
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, steps, "create-routine-outside-binding")
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	occurrence := runManualAndWait(t, fixture, routine, "manual-outside-binding")
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunFailed || detail.Steps[0].State != store.RoutineStepFailed {
		t.Fatalf("outside binding detail=%+v steps=%+v", detail.Run, detail.Steps)
	}
	if got := fixture.notion.callCount("notion.append_brief", "outside-binding"); got != 0 {
		t.Fatalf("provider was called outside its exact routine binding %d times", got)
	}
}
