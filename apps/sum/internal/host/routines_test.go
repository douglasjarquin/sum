package host

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/googletest"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/mcptest"
	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	routineexec "github.com/douglasjarquin/sum/apps/sum/internal/routines"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type routineTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *routineTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *routineTestClock) Set(now time.Time) {
	c.mu.Lock()
	c.now = now
	c.mu.Unlock()
}

// routineProviderServer is the composite provider fixture: Google keeps its
// REST shape, while Notion is a real hosted-MCP server whose write path
// strictly enforces the remote question settlement contract.
type routineProviderServer struct {
	google      *httptest.Server
	notion      *mcptest.Server
	strict      *mcptest.StrictProvider
	mu          sync.Mutex
	googleReads int
	writeWaits  []routineWriteWait
}

// routineWriteWait is closed once the provider accepts a write carrying marker.
type routineWriteWait struct {
	marker string
	seen   chan struct{}
}

func newRoutineProviderServer(t *testing.T) *routineProviderServer {
	t.Helper()
	provider := &routineProviderServer{}
	provider.google = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provider.mu.Lock()
		defer provider.mu.Unlock()
		if googletest.ServeDocument(w, r) {
			provider.googleReads++
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"not found"}`)
	}))
	t.Cleanup(provider.google.Close)
	provider.strict = mcptest.NewStrictProvider()
	provider.strict.GatedContent = "needs-approval"
	provider.notion = mcptest.NewNotion()
	provider.notion.RequireSession = true
	provider.notion.Hook = provider.notionHook
	t.Cleanup(provider.notion.Close)
	return provider
}

// notionHook serves the strict provider and then releases every wait whose
// marker an accepted write now carries. It runs inside the provider request,
// so the caller that made the write is still waiting for this reply.
func (p *routineProviderServer) notionHook(tool string, arguments map[string]any) mcptest.ToolOutcome {
	outcome := p.strict.Hook(tool, arguments)
	p.mu.Lock()
	defer p.mu.Unlock()
	pending := p.writeWaits[:0]
	for _, wait := range p.writeWaits {
		if p.acceptedWriteLocked(wait.marker) {
			close(wait.seen)
			continue
		}
		pending = append(pending, wait)
	}
	p.writeWaits = pending
	return outcome
}

// acceptedWrite returns a channel that closes once the provider has accepted
// a write whose content carries marker, including one it accepted earlier.
func (p *routineProviderServer) acceptedWrite(marker string) <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := make(chan struct{})
	if p.acceptedWriteLocked(marker) {
		close(seen)
		return seen
	}
	p.writeWaits = append(p.writeWaits, routineWriteWait{marker: marker, seen: seen})
	return seen
}

func (p *routineProviderServer) acceptedWriteLocked(marker string) bool {
	for _, content := range p.strict.WriteContents() {
		if strings.Contains(content, marker) {
			return true
		}
	}
	return false
}

func (p *routineProviderServer) googleURL() string { return p.google.URL }
func (p *routineProviderServer) notionURL() string { return p.notion.URL() }

// counts reports the Google read count plus accepted Notion writes: total,
// confirmed-content writes, and approval-gated content writes. Accepted
// writes are the truthful measure; a question-raising attempt never applied.
func (p *routineProviderServer) counts() (googleReads, notionWrites, confirmedWrites, approvalWrites int) {
	p.mu.Lock()
	googleReads = p.googleReads
	p.mu.Unlock()
	for _, content := range p.strict.WriteContents() {
		notionWrites++
		if strings.Contains(content, "confirmed-write") {
			confirmedWrites++
		}
		if strings.Contains(content, "needs-approval") {
			approvalWrites++
		}
	}
	return googleReads, notionWrites, confirmedWrites, approvalWrites
}

func startTestHostWithClock(t *testing.T, dir string, now func() time.Time) (*Host, chan error) {
	t.Helper()
	h, err := openWithClock(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	return h, done
}

func registerRoutineProviderConnection(t *testing.T, socket, provider, serverURL, account string) store.Connection {
	t.Helper()
	actions := []string{"notion.search", "notion.read_page", "notion.update_page", "notion.append_brief"}
	if provider == "google" {
		actions = []string{"google.drive.search", "google.docs.read"}
	}
	response, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "register-connection", ConnectionSpec: &store.ConnectionSpec{Provider: provider, AccountID: account, AccountLabel: account, WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: serverURL, SupportedActions: actions, EventCapabilities: []string{}}})
	if err != nil || response.Connection == nil {
		t.Fatalf("register %s: %+v %v", provider, response, err)
	}
	return *response.Connection
}

func grantRoutineProviderAction(t *testing.T, socket string, connection store.Connection, action string, scope store.TargetScope) store.ConnectionGrant {
	t.Helper()
	response, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "grant-connection", GrantSpec: &store.GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: action, TargetScope: scope, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "routine-test"}})
	if err != nil || response.ConnectionGrant == nil {
		t.Fatalf("grant %s: %+v %v", action, response, err)
	}
	return *response.ConnectionGrant
}

func putRoutineCredential(t *testing.T, h *Host, connection store.Connection, token string) {
	t.Helper()
	if err := h.custody.Put(context.Background(), auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch), auth.Credential{AccessToken: token, TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
}

func hostRoutineSteps(googleConnection, notionConnection store.Connection) []store.RoutineStepSpec {
	return []store.RoutineStepSpec{
		{StepID: "read_source", Kind: store.RoutineStepGatewayCall, ConnectionID: googleConnection.ConnectionID, ActionID: "google.docs.read", Input: jsontext.Value(`{"document_id":"doc-1"}`)},
		{StepID: "format_brief", Kind: store.RoutineStepFormat, Template: "# Operations brief\n\n{{steps.read_source.text}}"},
		{StepID: "append_brief", Kind: store.RoutineStepGatewayCall, ConnectionID: notionConnection.ConnectionID, ActionID: "notion.append_brief", Input: jsontext.Value(`{"page_id":"page-1","content":"{{steps.format_brief.text}}"}`)},
	}
}

func hostRoutineSpec(name string, scheduleKind string, schedule store.RoutineScheduleSpec, steps []store.RoutineStepSpec, googleGrant, notionGrant store.ConnectionGrant, googleConnection, notionConnection store.Connection) *store.RoutineSpec {
	return &store.RoutineSpec{
		Name:                 name,
		ScheduleKind:         scheduleKind,
		Schedule:             schedule,
		OriginatingAuthority: "thread:routine-test",
		CreatedBy:            "owner",
		Prompt:               "Write the operations brief.",
		Steps:                steps,
		PermittedConnections: []store.RoutineConnectionBinding{
			{ConnectionID: googleConnection.ConnectionID, AccountEpoch: googleConnection.AccountEpoch, ActionID: "google.docs.read", TargetScope: store.TargetScope{DocumentID: "doc-1"}, GrantID: googleGrant.GrantID},
			{ConnectionID: notionConnection.ConnectionID, AccountEpoch: notionConnection.AccountEpoch, ActionID: "notion.append_brief", TargetScope: store.TargetScope{PageID: "page-1"}, GrantID: notionGrant.GrantID},
		},
		SpendPolicy: store.RoutineSpendPolicy{Route: "none", PaidFallback: "denied", MaxEngineSteps: 0, MaxOutputBytes: 4096},
	}
}

func setupHostRoutineConnections(t *testing.T, h *Host, socket string, provider *routineProviderServer, suffix string) (store.Connection, store.Connection, store.ConnectionGrant, store.ConnectionGrant) {
	t.Helper()
	googleConnection := registerRoutineProviderConnection(t, socket, "google", provider.googleURL(), "google-"+suffix)
	notionConnection := registerRoutineProviderConnection(t, socket, "notion", provider.notionURL(), "notion-"+suffix)
	putRoutineCredential(t, h, googleConnection, "google-token-"+suffix)
	putRoutineCredential(t, h, notionConnection, "notion-token-"+suffix)
	googleGrant := grantRoutineProviderAction(t, socket, googleConnection, "google.docs.read", store.TargetScope{DocumentID: "doc-1"})
	notionGrant := grantRoutineProviderAction(t, socket, notionConnection, "notion.append_brief", store.TargetScope{PageID: "page-1"})
	return googleConnection, notionConnection, googleGrant, notionGrant
}

func createHostRoutine(t *testing.T, socket string, spec *store.RoutineSpec, requestID string) (store.Routine, store.RoutineRevision) {
	t.Helper()
	response, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-create", Space: "work", RequestID: requestID, RoutineSpec: spec})
	if err != nil || response.Routine == nil || response.RoutineRevision == nil {
		t.Fatalf("routine create: %+v %v", response, err)
	}
	return *response.Routine, *response.RoutineRevision
}

func enableHostRoutine(t *testing.T, socket string, routine store.Routine, revision int64) protocol.Response {
	t.Helper()
	response, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-enable", Space: "work", RoutineID: routine.RoutineID, TargetRevision: revision, Limit: 3})
	if err != nil {
		t.Fatalf("routine enable: %+v %v", response, err)
	}
	return response
}

func TestRoutineProtocolDetachReattachWeekdayGoogleNotionBrief(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	clock := &routineTestClock{now: time.Date(2026, 1, 5, 8, 59, 0, 0, time.UTC)}
	h.SetClock(clock.Now)
	provider := newRoutineProviderServer(t)
	googleConnection, notionConnection, googleGrant, notionGrant := setupHostRoutineConnections(t, h, socket, provider, "detach")
	schedule := store.RoutineScheduleSpec{Timezone: "UTC", Weekdays: []string{"mon"}, Hour: 9, Minute: 0}
	spec := hostRoutineSpec("weekday-operations", store.RoutineScheduleWeekdays, schedule, hostRoutineSteps(googleConnection, notionConnection), googleGrant, notionGrant, googleConnection, notionConnection)
	routine, revision := createHostRoutine(t, socket, spec, "routine-create-detach")
	preview, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-preview", Space: "work", RoutineID: routine.RoutineID, Limit: 3})
	if err != nil || len(preview.RoutinePreview) != 3 || preview.RoutinePreview[0].AtUTC != time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC).UnixMilli() {
		t.Fatalf("preview: %+v %v", preview, err)
	}
	enabled := enableHostRoutine(t, socket, routine, revision.Revision)
	if enabled.Routine == nil || enabled.Routine.State != store.RoutineEnabled || len(enabled.RoutinePreview) == 0 {
		t.Fatalf("enable: %+v", enabled)
	}
	clock.Set(time.Date(2026, 1, 5, 9, 0, 0, 1000000, time.UTC))
	if err = h.TickRoutines(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.routineService.Wait()
	history, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-history", Space: "work", RoutineID: routine.RoutineID})
	if err != nil || history.RoutineView == nil {
		t.Fatalf("history: %+v %v", history, err)
	}
	view := history.RoutineView
	if len(view.Occurrences) != 1 || len(view.Deliveries) != 1 || len(view.Runs) != 1 {
		t.Fatalf("history lengths: %+v", view)
	}
	occurrence := view.Occurrences[0]
	if occurrence.State != store.RoutineOccurrenceCompleted || occurrence.DeliveryState != store.RoutineDeliveryDelivered || occurrence.TriggerKind != store.RoutineTriggerSchedule || occurrence.TaskID == 0 || occurrence.RunID == 0 || occurrence.ResultID == 0 {
		t.Fatalf("occurrence evidence: %+v", occurrence)
	}
	if view.Deliveries[0].State != store.RoutineDeliveryDelivered || view.Runs[0].State != store.RoutineRunCompleted {
		t.Fatalf("delivery/run evidence: %+v %+v", view.Deliveries[0], view.Runs[0])
	}
	detailResponse, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-run-inspect", Space: "work", RunID: occurrence.RunID})
	if err != nil || detailResponse.RoutineRun == nil || len(detailResponse.RoutineRun.Steps) != 3 {
		t.Fatalf("run inspect: %+v %v", detailResponse, err)
	}
	for _, step := range detailResponse.RoutineRun.Steps {
		if step.State != store.RoutineStepCompleted {
			t.Fatalf("step evidence: %+v", step)
		}
	}
	googleReads, notionWrites, _, _ := provider.counts()
	if googleReads != 1 || notionWrites != 1 {
		t.Fatalf("provider counts google=%d notion=%d", googleReads, notionWrites)
	}
	status, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "status"})
	if err != nil {
		t.Fatal(err)
	}
	if status.RoutineViews == nil || status.RoutinePreview == nil || status.PausedRoutines == nil {
		t.Fatalf("status response contains null routine slices: %+v", status)
	}
	snapshot, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil || snapshot.Snapshot == nil || len(snapshot.Snapshot.Routines) != 1 || len(snapshot.Snapshot.Routines[0].Occurrences) != 1 {
		t.Fatalf("snapshot routine projection: %+v %v", snapshot, err)
	}
	result, err := h.store.InspectResultInSpace(context.Background(), "work", occurrence.ResultID)
	if err != nil || !strings.Contains(result.Content, "scheduled source") {
		t.Fatalf("result evidence: %+v %v", result, err)
	}
}

func hostQuestionSteps(notionConnection store.Connection) []store.RoutineStepSpec {
	return []store.RoutineStepSpec{
		{StepID: "write_confirmed", Kind: store.RoutineStepGatewayCall, ConnectionID: notionConnection.ConnectionID, ActionID: "notion.append_brief", Input: jsontext.Value(`{"page_id":"page-1","content":"confirmed-write"}`)},
		{StepID: "write_question", Kind: store.RoutineStepGatewayCall, ConnectionID: notionConnection.ConnectionID, ActionID: "notion.append_brief", Input: jsontext.Value(`{"page_id":"page-1","content":"needs-approval"}`)},
	}
}

func TestProviderQuestionContinuationAcrossHostRestart(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	provider := newRoutineProviderServer(t)
	clock := &routineTestClock{now: time.Date(2026, 1, 5, 8, 59, 0, 0, time.UTC)}
	h, done := startTestHostWithClock(t, dir, clock.Now)
	socket := filepath.Join(dir, "host.sock")
	googleConnection, notionConnection, googleGrant, notionGrant := setupHostRoutineConnections(t, h, socket, provider, "restart")
	steps := hostQuestionSteps(notionConnection)
	spec := hostRoutineSpec("restart-question", store.RoutineScheduleOnce, store.RoutineScheduleSpec{Timezone: "UTC", Weekdays: []string{}, OnceAt: clock.Now().Add(time.Hour).UnixMilli()}, steps, googleGrant, notionGrant, googleConnection, notionConnection)
	routine, revision := createHostRoutine(t, socket, spec, "routine-create-restart")
	enableHostRoutine(t, socket, routine, revision.Revision)
	runResponse, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-run", Space: "work", RoutineID: routine.RoutineID, RequestID: "manual-restart-question"})
	if err != nil || runResponse.RoutineOccurrence == nil {
		t.Fatalf("routine run: %+v %v", runResponse, err)
	}
	h.routineService.Wait()
	occurrenceID := runResponse.RoutineOccurrence.OccurrenceID
	occurrence, err := h.store.InspectRoutineOccurrence(context.Background(), occurrenceID)
	if err != nil || occurrence.State != store.RoutineOccurrenceWaitingQuestion {
		t.Fatalf("waiting occurrence before restart: %+v %v", occurrence, err)
	}
	detail, err := h.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil || detail.Run.PendingQuestionID == "" || detail.Steps[0].State != store.RoutineStepCompleted || detail.Steps[1].State != store.RoutineStepWaitingQuestion {
		t.Fatalf("waiting run before restart: %+v %+v %v", detail.Run, detail.Steps, err)
	}
	questionID := detail.Run.PendingQuestionID
	question, err := h.store.InspectProviderQuestion(context.Background(), questionID)
	if err != nil {
		t.Fatal(err)
	}
	if question.ExpiresAt != clock.Now().Add(time.Minute).UnixMilli() {
		t.Fatalf("provider question expiry did not use the injected host clock: %+v want %d", question, clock.Now().Add(time.Minute).UnixMilli())
	}
	stopTestHost(t, h, done)

	h2, done2 := startTestHostWithClock(t, dir, clock.Now)
	defer func() { stopTestHost(t, h2, done2) }()
	detail, err = h2.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil || detail.Run.State != store.RoutineRunWaitingQuestion || detail.Run.PendingQuestionID != questionID {
		t.Fatalf("run did not survive restart: %+v %v", detail.Run, err)
	}
	snapshot, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil || snapshot.Snapshot == nil {
		t.Fatalf("reattach snapshot: %+v %v", snapshot, err)
	}
	if len(snapshot.Snapshot.Routines) != 1 || len(snapshot.Snapshot.Routines[0].Occurrences) != 1 {
		t.Fatalf("reattach routine projection: %+v", snapshot.Snapshot.Routines)
	}
	reattachedOccurrence := snapshot.Snapshot.Routines[0].Occurrences[0]
	if reattachedOccurrence.OccurrenceID != occurrenceID || reattachedOccurrence.State != store.RoutineOccurrenceWaitingQuestion || reattachedOccurrence.DeliveryState != store.RoutineDeliveryDelivered || reattachedOccurrence.TaskID == 0 || reattachedOccurrence.RunID != occurrence.RunID || reattachedOccurrence.ResultID != 0 {
		t.Fatalf("reattach occurrence projection: %+v", reattachedOccurrence)
	}
	questionProjected := false
	for _, projected := range snapshot.Snapshot.ProviderQuestions {
		if projected.QuestionID == questionID && projected.State == "pending" && projected.OriginatingRunID == occurrence.RunID && projected.ContinuationRef != "" {
			questionProjected = true
		}
	}
	if !questionProjected {
		t.Fatalf("reattach snapshot missing the pending provider question: %+v", snapshot.Snapshot.ProviderQuestions)
	}
	settledAt := time.Now()
	settled, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "settle-provider-question", RequestID: "settle-restart-question", QuestionID: question.QuestionID, ProviderRequestID: question.ProviderRequestID, ProviderRequestVersion: question.ProviderRequestVersion, QuestionOperation: "allow", Choice: "allow", SettledBy: "owner"})
	if err != nil || settled.ProviderQuestion == nil || settled.ProviderQuestion.State != "allowed" {
		t.Fatalf("settle after restart: %+v %v", settled, err)
	}
	// Only the resumed run's worker can make the approval-gated write, and it
	// is still running when the provider accepts it, so the routine service's
	// Wait returns only after that worker has recorded the run's outcome.
	// The host promises the resume but not how soon, so nothing bounds this
	// wait: a run that never resumes holds the test until go test's deadline,
	// which names this test as the one still running.
	<-provider.acceptedWrite("needs-approval")
	h2.routineService.Wait()
	t.Logf("the restarted run resumed and finished %s after the settlement request", time.Since(settledAt))
	detail, err = h2.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil || detail.Run.State != store.RoutineRunCompleted || detail.Steps[0].State != store.RoutineStepCompleted || detail.Steps[1].State != store.RoutineStepCompleted {
		t.Fatalf("resumed run after restart: %+v %+v %v", detail.Run, detail.Steps, err)
	}
	_, _, confirmedWrites, approvalWrites := provider.counts()
	if confirmedWrites != 1 {
		t.Fatalf("confirmed write replayed across restart; count=%d", confirmedWrites)
	}
	if approvalWrites != 1 {
		t.Fatalf("approval-gated write accepted %d times, want exactly 1", approvalWrites)
	}
}

func TestRoutineRunCancelProtocolInvalidatesPendingQuestion(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	clock := &routineTestClock{now: time.Date(2026, 1, 5, 8, 59, 0, 0, time.UTC)}
	h.SetClock(clock.Now)
	provider := newRoutineProviderServer(t)
	googleConnection, notionConnection, googleGrant, notionGrant := setupHostRoutineConnections(t, h, socket, provider, "cancel")
	spec := hostRoutineSpec("cancel-question", store.RoutineScheduleOnce, store.RoutineScheduleSpec{Timezone: "UTC", Weekdays: []string{}, OnceAt: clock.Now().Add(time.Hour).UnixMilli()}, hostQuestionSteps(notionConnection), googleGrant, notionGrant, googleConnection, notionConnection)
	routine, revision := createHostRoutine(t, socket, spec, "routine-create-cancel")
	enableHostRoutine(t, socket, routine, revision.Revision)
	runResponse, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-run", Space: "work", RoutineID: routine.RoutineID, RequestID: "manual-cancel-question"})
	if err != nil || runResponse.RoutineOccurrence == nil {
		t.Fatalf("routine run: %+v %v", runResponse, err)
	}
	h.routineService.Wait()
	occurrence, err := h.store.InspectRoutineOccurrence(context.Background(), runResponse.RoutineOccurrence.OccurrenceID)
	if err != nil || occurrence.State != store.RoutineOccurrenceWaitingQuestion {
		t.Fatalf("waiting occurrence before cancel: %+v %v", occurrence, err)
	}
	detail, err := h.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	questionID := detail.Run.PendingQuestionID
	cancelled, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-run-cancel", Space: "work", RunID: occurrence.RunID})
	if err != nil || cancelled.RoutineRun == nil || cancelled.RoutineRun.Run.State != store.RoutineRunCancelled {
		t.Fatalf("routine cancel: %+v %v", cancelled, err)
	}
	occurrence, err = h.store.InspectRoutineOccurrence(context.Background(), occurrence.OccurrenceID)
	if err != nil || occurrence.State != store.RoutineOccurrenceCancelled {
		t.Fatalf("cancelled occurrence: %+v %v", occurrence, err)
	}
	question, err := h.store.InspectProviderQuestion(context.Background(), questionID)
	if err != nil || question.State != "invalidated" {
		t.Fatalf("cancelled provider question: %+v %v", question, err)
	}
}

func TestAccountReplacementPausesRoutineFailClosedWhileUnrelatedRoutineCompletes(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	clock := &routineTestClock{now: time.Date(2026, 1, 5, 8, 59, 0, 0, time.UTC)}
	h.SetClock(clock.Now)
	provider := newRoutineProviderServer(t)
	blockedGoogle, blockedNotion, blockedGoogleGrant, blockedNotionGrant := setupHostRoutineConnections(t, h, socket, provider, "replace-blocked")
	independentGoogle, independentNotion, independentGoogleGrant, independentNotionGrant := setupHostRoutineConnections(t, h, socket, provider, "replace-independent")
	schedule := store.RoutineScheduleSpec{Timezone: "UTC", Weekdays: []string{}, Hour: 9, Minute: 0}
	blockedSpec := hostRoutineSpec("replace-blocked", store.RoutineScheduleDaily, schedule, hostRoutineSteps(blockedGoogle, blockedNotion), blockedGoogleGrant, blockedNotionGrant, blockedGoogle, blockedNotion)
	blockedRoutine, blockedRevision := createHostRoutine(t, socket, blockedSpec, "routine-create-replace-blocked")
	enableHostRoutine(t, socket, blockedRoutine, blockedRevision.Revision)
	independentSpec := hostRoutineSpec("replace-independent", store.RoutineScheduleDaily, schedule, hostRoutineSteps(independentGoogle, independentNotion), independentGoogleGrant, independentNotionGrant, independentGoogle, independentNotion)
	independentRoutine, independentRevision := createHostRoutine(t, socket, independentSpec, "routine-create-replace-independent")
	enableHostRoutine(t, socket, independentRoutine, independentRevision.Revision)

	replacementSpec := &store.ConnectionSpec{Provider: "google", AccountID: "replacement-account", AccountLabel: "Replacement", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: provider.googleURL(), SupportedActions: []string{"google.drive.search", "google.docs.read"}, EventCapabilities: []string{}}
	replaced, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "replace-connection-account", ConnectionID: blockedGoogle.ConnectionID, ConnectionSpec: replacementSpec})
	if err != nil || replaced.Connection == nil || replaced.Connection.AccountEpoch == blockedGoogle.AccountEpoch {
		t.Fatalf("replace account: %+v %v", replaced, err)
	}
	clock.Set(time.Date(2026, 1, 5, 9, 0, 0, 1000000, time.UTC))
	tickErr := h.TickRoutines(context.Background())
	if tickErr != nil && !strings.Contains(tickErr.Error(), "account epoch changed") {
		t.Fatalf("replacement tick error=%v", tickErr)
	}
	h.routineService.Wait()
	blockedView, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-history", Space: "work", RoutineID: blockedRoutine.RoutineID})
	if err != nil || blockedView.RoutineView == nil {
		t.Fatalf("blocked view: %+v %v", blockedView, err)
	}
	if blockedView.RoutineView.Routine.State != store.RoutinePaused || len(blockedView.RoutineView.Occurrences) != 1 || blockedView.RoutineView.Occurrences[0].State != store.RoutineOccurrenceFailed || blockedView.RoutineView.Occurrences[0].RunID != 0 {
		t.Fatalf("blocked routine did not fail closed: %+v", blockedView.RoutineView)
	}
	independentView, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-history", Space: "work", RoutineID: independentRoutine.RoutineID})
	if err != nil || independentView.RoutineView == nil {
		t.Fatalf("independent view: %+v %v", independentView, err)
	}
	if len(independentView.RoutineView.Occurrences) != 1 || independentView.RoutineView.Occurrences[0].State != store.RoutineOccurrenceCompleted || independentView.RoutineView.Occurrences[0].ResultID == 0 {
		t.Fatalf("independent routine was blocked: %+v", independentView.RoutineView)
	}
	googleReads, _, _, _ := provider.counts()
	if googleReads != 1 {
		t.Fatalf("replaced account was followed or independent read missing; google reads=%d", googleReads)
	}
}

func TestRoutinePauseAllResumeAndDeleteControls(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	clock := &routineTestClock{now: time.Date(2026, 1, 5, 8, 59, 0, 0, time.UTC)}
	h.SetClock(clock.Now)
	provider := newRoutineProviderServer(t)
	googleConnection, notionConnection, googleGrant, notionGrant := setupHostRoutineConnections(t, h, socket, provider, "controls")
	schedule := store.RoutineScheduleSpec{Timezone: "UTC", Weekdays: []string{}, Hour: 9, Minute: 0}
	spec := hostRoutineSpec("controls", store.RoutineScheduleDaily, schedule, hostRoutineSteps(googleConnection, notionConnection), googleGrant, notionGrant, googleConnection, notionConnection)
	routine, revision := createHostRoutine(t, socket, spec, "routine-create-controls")
	enableHostRoutine(t, socket, routine, revision.Revision)
	paused, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-pause-all", Space: "work"})
	if err != nil || len(paused.PausedRoutines) != 1 || paused.PausedRoutines[0].State != store.RoutinePaused || paused.PausedRoutines[0].NextFireAt != 0 {
		t.Fatalf("pause all: %+v %v", paused, err)
	}
	clock.Set(time.Date(2026, 1, 6, 9, 0, 0, 1000000, time.UTC))
	if err = h.TickRoutines(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.routineService.Wait()
	history, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-history", Space: "work", RoutineID: routine.RoutineID})
	if err != nil || len(history.RoutineView.Occurrences) != 0 {
		t.Fatalf("paused routine fired: %+v %v", history, err)
	}
	resumed, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-resume", Space: "work", RoutineID: routine.RoutineID, TargetRevision: revision.Revision})
	if err != nil || resumed.Routine == nil || resumed.Routine.State != store.RoutineEnabled || resumed.Routine.NextFireAt <= clock.Now().UnixMilli() {
		t.Fatalf("resume: %+v %v", resumed, err)
	}
	deleted, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-delete", Space: "work", RoutineID: routine.RoutineID, TargetRevision: revision.Revision})
	if err != nil || deleted.Routine == nil || deleted.Routine.State != store.RoutineDeleted || deleted.Routine.NextFireAt != 0 {
		t.Fatalf("delete: %+v %v", deleted, err)
	}
	clock.Set(clock.Now().Add(48 * time.Hour))
	if err = h.TickRoutines(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.routineService.Wait()
	history, err = protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-history", Space: "work", RoutineID: routine.RoutineID})
	if err != nil || len(history.RoutineView.Occurrences) != 0 || history.RoutineView.Routine.State != store.RoutineDeleted {
		t.Fatalf("deleted routine fired or lost history: %+v %v", history, err)
	}
}

func TestHostRoutineSynthesizerEnforcesOutputBoundDuringStreaming(t *testing.T) {
	t.Parallel()
	h, err := Open(hostDir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	backend := scriptedBackend{run: func(_ context.Context, _ engine.Attempt, emit func(engine.Event) (string, error)) (engine.Outcome, error) {
		if _, err := emit(engine.Event{Kind: "delta", Text: "123456"}); err != nil {
			return engine.Outcome{}, err
		}
		return engine.Outcome{Status: "completed"}, nil
	}}
	if err = h.ConfigureBackend(admittedSynthesisBackend(backend)); err != nil {
		t.Fatal(err)
	}
	admissionRoutes := newSynthesisAdmissionRoutes()
	h.SetRoutes(admissionRoutes)
	task, err := h.store.CreateTask(context.Background(), "work", "create-synthesis-output-bound", "synthesis output bound", "on-request", 1000)
	if err != nil {
		t.Fatal(err)
	}
	checkout := t.TempDir()
	synthesizer := hostRoutineSynthesizer{host: h}
	_, err = synthesizer.Synthesize(context.Background(), routineexec.SynthesisRequest{RunID: 1, StepIndex: 0, RoutineID: "rt_bound", Space: "work", TaskID: task.ID, StepID: "synthesize", Prompt: "summarize", MaxOutputBytes: 5, Project: "owner/repo", Checkout: checkout, SpendPolicy: store.RoutineSpendPolicy{AdmissionRole: "worker", AdmissionPolicyPath: writeRoutineSynthesisPolicy(t, 1), AdmissionCoordination: filepath.Join(t.TempDir(), "admission")}})
	if err == nil || !strings.Contains(err.Error(), "output bound") {
		t.Fatalf("streaming output bound err=%v", err)
	}
	reserveCalls, releaseCalls := admissionRoutes.counts()
	if reserveCalls != 1 || releaseCalls != 1 || admissionRoutes.liveCount() != 0 {
		t.Fatalf("output-bound failure did not release admission: reserve=%d release=%d live=%d", reserveCalls, releaseCalls, admissionRoutes.liveCount())
	}
}

func TestRoutineEngineSynthesisUsesConfiguredBackendWithoutTools(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	clock := &routineTestClock{now: time.Date(2026, 1, 5, 8, 59, 0, 0, time.UTC)}
	h.SetClock(clock.Now)
	provider := newRoutineProviderServer(t)
	backendCalls := make(chan int64, 1)
	backend := scriptedBackend{run: func(ctx context.Context, attempt engine.Attempt, emit func(engine.Event) (string, error)) (engine.Outcome, error) {
		if attempt.ID < routineAttemptBase || !strings.Contains(attempt.Message, "scheduled source") || attempt.Space != "work" || attempt.History == nil {
			return engine.Outcome{}, errors.New("invalid routine synthesis attempt")
		}
		backendCalls <- attempt.ID
		if _, err := emit(engine.Event{Kind: "session", Text: "routine-session"}); err != nil {
			return engine.Outcome{}, err
		}
		if _, err := emit(engine.Event{Kind: "delta", Text: "synthesized operations brief"}); err != nil {
			return engine.Outcome{}, err
		}
		return engine.Outcome{Status: "completed"}, nil
	}}
	if err := h.ConfigureBackend(admittedSynthesisBackend(backend)); err != nil {
		t.Fatal(err)
	}
	googleConnection, notionConnection, googleGrant, notionGrant := setupHostRoutineConnections(t, h, socket, provider, "synthesis")
	steps := []store.RoutineStepSpec{
		{StepID: "read_source", Kind: store.RoutineStepGatewayCall, ConnectionID: googleConnection.ConnectionID, ActionID: "google.docs.read", Input: jsontext.Value(`{"document_id":"doc-1"}`)},
		{StepID: "synthesize_brief", Kind: store.RoutineStepEngineSynthesize, Template: "Summarize this source: {{steps.read_source.text}}"},
		{StepID: "append_brief", Kind: store.RoutineStepGatewayCall, ConnectionID: notionConnection.ConnectionID, ActionID: "notion.append_brief", Input: jsontext.Value(`{"page_id":"page-1","content":"{{steps.synthesize_brief.text}}"}`)},
	}
	spec := hostRoutineSpec("synthesis", store.RoutineScheduleOnce, store.RoutineScheduleSpec{Timezone: "UTC", Weekdays: []string{}, OnceAt: clock.Now().Add(time.Hour).UnixMilli()}, steps, googleGrant, notionGrant, googleConnection, notionConnection)
	admissionRoutes := newSynthesisAdmissionRoutes()
	h.SetRoutes(admissionRoutes)
	spec.Cwd = t.TempDir()
	spec.SourceProject = "owner/repo"
	spec.SpendPolicy = store.RoutineSpendPolicy{Route: "included-allowance", PaidFallback: "denied", MaxEngineSteps: 1, MaxOutputBytes: 4096, AdmissionRole: "worker", AdmissionPolicyPath: writeRoutineSynthesisPolicy(t, 1), AdmissionCoordination: filepath.Join(t.TempDir(), "admission")}
	routine, revision := createHostRoutine(t, socket, spec, "routine-create-synthesis")
	enableHostRoutine(t, socket, routine, revision.Revision)
	runResponse, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-run", Space: "work", RoutineID: routine.RoutineID, RequestID: "manual-synthesis"})
	if err != nil || runResponse.RoutineOccurrence == nil {
		t.Fatalf("run synthesis: %+v %v", runResponse, err)
	}
	h.routineService.Wait()
	select {
	case <-backendCalls:
	case <-time.After(2 * time.Second):
		t.Fatal("synthesis backend was not called")
	}
	occurrence, err := h.store.InspectRoutineOccurrence(context.Background(), runResponse.RoutineOccurrence.OccurrenceID)
	if err != nil || occurrence.State != store.RoutineOccurrenceCompleted {
		t.Fatalf("synthesis occurrence=%+v err=%v", occurrence, err)
	}
	result, err := h.store.InspectResultInSpace(context.Background(), "work", occurrence.ResultID)
	if err != nil || !strings.Contains(result.Content, "synthesized operations brief") {
		t.Fatalf("synthesis result=%+v err=%v", result, err)
	}
	_, notionWrites, _, _ := provider.counts()
	if notionWrites != 1 {
		t.Fatalf("synthesis writes=%d", notionWrites)
	}
	reserveCalls, releaseCalls := admissionRoutes.counts()
	if reserveCalls != 1 || releaseCalls != 1 || admissionRoutes.liveCount() != 0 {
		t.Fatalf("synthesis admission was not reserved and released exactly once: reserve=%d release=%d live=%d", reserveCalls, releaseCalls, admissionRoutes.liveCount())
	}
	task, err := h.store.InspectTask(context.Background(), "work", occurrence.TaskID, 0)
	if err != nil || task.Selection == nil || task.Selection.ReservationState != admission.Settled {
		t.Fatalf("synthesis task admission state=%+v err=%v", task.Selection, err)
	}
}

func TestRoutineProtocolRejectsInvalidScheduleWithError(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	spec := &store.RoutineSpec{Name: "bad", ScheduleKind: store.RoutineScheduleWeekdays, Schedule: store.RoutineScheduleSpec{Timezone: "UTC", Weekdays: []string{"monday"}}, OriginatingAuthority: "thread:test", CreatedBy: "owner", Steps: []store.RoutineStepSpec{{StepID: "format", Kind: store.RoutineStepFormat, Template: "text"}}, PermittedConnections: []store.RoutineConnectionBinding{}, SpendPolicy: store.RoutineSpendPolicy{Route: "none", PaidFallback: "denied", MaxOutputBytes: 1024}}
	response, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-create", Space: "work", RequestID: "bad-routine", RoutineSpec: spec})
	if err == nil || response.Error == "" || !strings.Contains(err.Error(), "weekdays") {
		t.Fatalf("invalid routine was accepted or error was lost: %+v %v", response, err)
	}
}

func TestRoutinePreviewIntervalDefaultsAnchorLikeCreate(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	clock := &routineTestClock{now: time.Date(2026, 1, 5, 8, 59, 0, 500000000, time.UTC)}
	h.SetClock(clock.Now)
	spec := &store.RoutineSpec{
		Name:                 "interval-preview",
		ScheduleKind:         store.RoutineScheduleInterval,
		Schedule:             store.RoutineScheduleSpec{Timezone: "UTC", Weekdays: []string{}, IntervalSeconds: 60},
		OriginatingAuthority: "thread:test",
		CreatedBy:            "owner",
		Prompt:               "Format a deterministic brief.",
		Steps:                []store.RoutineStepSpec{{StepID: "format", Kind: store.RoutineStepFormat, Template: "brief"}},
		PermittedConnections: []store.RoutineConnectionBinding{},
		SpendPolicy:          store.RoutineSpendPolicy{Route: "none", PaidFallback: "denied", MaxOutputBytes: 1024},
	}
	preview, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-preview", Space: "work", RoutineSpec: spec, Limit: 1})
	if err != nil || len(preview.RoutinePreview) != 1 {
		t.Fatalf("raw interval preview: %+v %v", preview, err)
	}
	want := clock.Now().Add(time.Minute).UnixMilli()
	if preview.RoutinePreview[0].AtUTC != want {
		t.Fatalf("raw interval preview anchor=%d want %d", preview.RoutinePreview[0].AtUTC, want)
	}
	routine, revision := createHostRoutine(t, socket, spec, "routine-create-interval-preview")
	if revision.Schedule.AnchorAt != clock.Now().UnixMilli() {
		t.Fatalf("created interval anchor=%d want %d", revision.Schedule.AnchorAt, clock.Now().UnixMilli())
	}
	storedPreview, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-preview", Space: "work", RoutineID: routine.RoutineID, Limit: 1})
	if err != nil || len(storedPreview.RoutinePreview) != 1 || storedPreview.RoutinePreview[0].AtUTC != preview.RoutinePreview[0].AtUTC {
		t.Fatalf("stored interval preview=%+v raw=%+v err=%v", storedPreview.RoutinePreview, preview.RoutinePreview, err)
	}
	defaultPreview, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-preview", Space: "work", RoutineID: routine.RoutineID})
	if err != nil || len(defaultPreview.RoutinePreview) != 5 {
		t.Fatalf("default interval preview count=%d err=%v", len(defaultPreview.RoutinePreview), err)
	}
}

func TestRoutineProtocolVersionAndNonNilSlices(t *testing.T) {
	t.Parallel()
	if protocol.Version != 5 {
		t.Fatalf("protocol version=%d want 5", protocol.Version)
	}
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	listed, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-list", Space: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if listed.RoutineViews == nil || listed.RoutinePreview == nil || listed.PausedRoutines == nil {
		t.Fatalf("routine list response contains null slices: %+v", listed)
	}
	snapshot, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil || snapshot.Snapshot == nil {
		t.Fatalf("snapshot: %+v %v", snapshot, err)
	}
	if snapshot.Snapshot.Routines == nil || snapshot.Snapshot.Messages == nil || snapshot.Snapshot.Connections == nil || snapshot.Snapshot.ProviderQuestions == nil {
		t.Fatalf("snapshot contains null slices: %+v", snapshot.Snapshot)
	}
}

func TestRoutineReviseProtocolPausesEnabledRoutineAndReenablesNewRevision(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	clock := &routineTestClock{now: time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)}
	h.SetClock(clock.Now)
	provider := newRoutineProviderServer(t)
	socket := filepath.Join(dir, "host.sock")
	googleConnection, notionConnection, googleGrant, notionGrant := setupHostRoutineConnections(t, h, socket, provider, "revise")
	steps := hostRoutineSteps(googleConnection, notionConnection)
	spec := hostRoutineSpec("revisioned", store.RoutineScheduleOnce, store.RoutineScheduleSpec{Timezone: "UTC", Weekdays: []string{}, OnceAt: clock.Now().Add(time.Hour).UnixMilli()}, steps, googleGrant, notionGrant, googleConnection, notionConnection)
	routine, revision := createHostRoutine(t, socket, spec, "routine-create-revise-e2e")
	enableHostRoutine(t, socket, routine, revision.Revision)
	revisedSpec := *spec
	revisedSpec.Name = "revisioned-v2"
	revisedSpec.Prompt = "Write the revised operations brief."
	reviseResponse, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-revise", Space: "work", RequestID: "routine-revise-e2e", RoutineID: routine.RoutineID, TargetRevision: revision.Revision, RoutineSpec: &revisedSpec})
	if err != nil || reviseResponse.Routine == nil || reviseResponse.RoutineRevision == nil {
		t.Fatalf("routine revise: %+v %v", reviseResponse, err)
	}
	if reviseResponse.Routine.State != store.RoutinePaused || reviseResponse.Routine.CurrentRevision != 2 || reviseResponse.Routine.NextFireAt != 0 || reviseResponse.RoutineRevision.Revision != 2 || reviseResponse.RoutineRevision.Prompt != revisedSpec.Prompt {
		t.Fatalf("revision did not pause and replace current revision: %+v %+v", reviseResponse.Routine, reviseResponse.RoutineRevision)
	}
	if err = h.TickRoutines(context.Background()); err != nil {
		t.Fatal(err)
	}
	occurrences, err := h.store.ListRoutineOccurrences(context.Background(), routine.RoutineID, 10)
	if err != nil || len(occurrences) != 0 {
		t.Fatalf("paused revised routine fired: %+v %v", occurrences, err)
	}
	enableHostRoutine(t, socket, *reviseResponse.Routine, reviseResponse.RoutineRevision.Revision)
	runResponse, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-run", Space: "work", RoutineID: routine.RoutineID, RequestID: "manual-revise-e2e"})
	if err != nil || runResponse.RoutineOccurrence == nil {
		t.Fatalf("manual revised run: %+v %v", runResponse, err)
	}
	h.routineService.Wait()
	occurrence, err := h.store.InspectRoutineOccurrence(context.Background(), runResponse.RoutineOccurrence.OccurrenceID)
	if err != nil || occurrence.State != store.RoutineOccurrenceCompleted || occurrence.Revision != 2 {
		t.Fatalf("revised occurrence=%+v err=%v", occurrence, err)
	}
	stopTestHost(t, h, done)
}
