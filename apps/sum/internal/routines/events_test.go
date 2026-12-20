package routines

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type loopbackRun struct {
	ID         int64
	Attempt    int64
	Status     string
	Conclusion string
	Name       string
	Path       string
	Branch     string
	CreatedAt  time.Time
}

type loopbackFault struct {
	Status  int
	Headers map[string]string
}

type githubLoopback struct {
	server     *httptest.Server
	mu         sync.Mutex
	runs       []loopbackRun
	faults     []loopbackFault
	repoFaults []loopbackFault
	repoReads  int
	hook       func() *loopbackFault
	// requests counts run-listing requests; queries records their query strings.
	requests    int
	queries     []url.Values
	blockCh     chan struct{}
	blockedOnce sync.Once
	arrived     chan struct{}
}

func newGitHubLoopback(t *testing.T) *githubLoopback {
	t.Helper()
	fixture := &githubLoopback{}
	fixture.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.mu.Lock()
		if !strings.Contains(r.URL.Path, "/actions/runs") && !strings.Contains(r.URL.Path, "/actions/workflows/") {
			if strings.HasPrefix(r.URL.Path, "/repos/") && len(fixture.repoFaults) != 0 {
				fault := fixture.repoFaults[0]
				fixture.repoFaults = fixture.repoFaults[1:]
				fixture.repoReads++
				fixture.mu.Unlock()
				for name, value := range fault.Headers {
					w.Header().Set(name, value)
				}
				w.WriteHeader(fault.Status)
				_, _ = w.Write([]byte(`{"message":"injected fault"}`))
				return
			}
			fixture.mu.Unlock()
			if strings.HasPrefix(r.URL.Path, "/repos/") {
				fixture.mu.Lock()
				fixture.repoReads++
				fixture.mu.Unlock()
				w.Header().Set("content-type", "application/json")
				_, _ = w.Write([]byte(`{"full_name":"octo/repo","default_branch":"main","description":"loopback"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fixture.requests++
		fixture.queries = append(fixture.queries, r.URL.Query())
		var fault *loopbackFault
		if len(fixture.faults) != 0 {
			next := fixture.faults[0]
			fixture.faults = fixture.faults[1:]
			fault = &next
		} else if fixture.hook != nil {
			fault = fixture.hook()
		}
		block := fixture.blockCh
		arrived := fixture.arrived
		runs := append([]loopbackRun{}, fixture.runs...)
		fixture.mu.Unlock()
		if arrived != nil {
			select {
			case arrived <- struct{}{}:
			default:
			}
		}
		if block != nil {
			<-block
		}
		if fault != nil {
			for name, value := range fault.Headers {
				w.Header().Set(name, value)
			}
			w.WriteHeader(fault.Status)
			_, _ = w.Write([]byte(`{"message":"injected fault"}`))
			return
		}
		branch := r.URL.Query().Get("branch")
		filtered := make([]loopbackRun, 0, len(runs))
		for _, run := range runs {
			if branch != "" && run.Branch != branch {
				continue
			}
			filtered = append(filtered, run)
		}
		sort.Slice(filtered, func(i, j int) bool { return filtered[i].ID > filtered[j].ID })
		perPage := 30
		if value := r.URL.Query().Get("per_page"); value != "" {
			if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
				perPage = parsed
			}
		}
		page := 1
		if value := r.URL.Query().Get("page"); value != "" {
			if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
				page = parsed
			}
		}
		start := (page - 1) * perPage
		pageRuns := []loopbackRun{}
		if start < len(filtered) {
			end := start + perPage
			if end > len(filtered) {
				end = len(filtered)
			}
			pageRuns = filtered[start:end]
		}
		type wireRun struct {
			ID         int64  `json:"id"`
			RunAttempt int64  `json:"run_attempt"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			Name       string `json:"name"`
			Path       string `json:"path"`
			HeadBranch string `json:"head_branch"`
			HTMLURL    string `json:"html_url"`
			CreatedAt  string `json:"created_at"`
		}
		wire := make([]wireRun, 0, len(pageRuns))
		for _, run := range pageRuns {
			wire = append(wire, wireRun{ID: run.ID, RunAttempt: run.Attempt, Status: run.Status, Conclusion: run.Conclusion, Name: run.Name, Path: run.Path, HeadBranch: run.Branch, HTMLURL: "http://example.invalid/run/" + strconv.FormatInt(run.ID, 10), CreatedAt: run.CreatedAt.UTC().Format(time.RFC3339)})
		}
		w.Header().Set("content-type", "application/json")
		payload, _ := json.Marshal(map[string]any{"total_count": len(filtered), "workflow_runs": wire})
		_, _ = w.Write(payload)
	}))
	t.Cleanup(fixture.server.Close)
	return fixture
}

func (f *githubLoopback) addRun(run loopbackRun) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = append(f.runs, run)
}

func (f *githubLoopback) addRuns(runs ...loopbackRun) {
	for _, run := range runs {
		f.addRun(run)
	}
}

func (f *githubLoopback) updateRun(id int64, mutate func(*loopbackRun)) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for index := range f.runs {
		if f.runs[index].ID == id {
			mutate(&f.runs[index])
			return true
		}
	}
	return false
}

func (f *githubLoopback) injectFaults(faults ...loopbackFault) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.faults = append(f.faults, faults...)
}

func (f *githubLoopback) injectRepoFaults(faults ...loopbackFault) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repoFaults = append(f.repoFaults, faults...)
}

func (f *githubLoopback) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

func (f *githubLoopback) repoReadCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.repoReads
}

func failureRun(id, attempt int64, createdAt time.Time) loopbackRun {
	return loopbackRun{ID: id, Attempt: attempt, Status: "completed", Conclusion: "failure", Name: "ci", Path: ".github/workflows/ci.yml", Branch: "main", CreatedAt: createdAt}
}

func successRun(id int64, createdAt time.Time) loopbackRun {
	return loopbackRun{ID: id, Attempt: 1, Status: "completed", Conclusion: "success", Name: "ci", Path: ".github/workflows/ci.yml", Branch: "main", CreatedAt: createdAt}
}

type eventServiceFixture struct {
	store     *store.Store
	service   *Service
	clock     *mutableClock
	custody   *memoryCustody
	github    *githubLoopback
	conn      store.Connection
	grant     store.ConnectionGrant
	storePath string
}

func newEventServiceFixture(t *testing.T, screener EventScreener) *eventServiceFixture {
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
	github := newGitHubLoopback(t)
	custody := newMemoryCustody()
	clock := &mutableClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	adapters := connections.DefaultAdapters(nil)
	gateway := connections.NewGateway(st, custody, adapters, clock.Now)
	var service *Service
	if screener != nil {
		service = NewService(context.Background(), st, gateway, nil, clock.Now, screener)
	} else {
		service = NewService(context.Background(), st, gateway, nil, clock.Now)
	}
	fixture := &eventServiceFixture{store: st, service: service, clock: clock, custody: custody, github: github, storePath: path}
	conn, err := st.RegisterConnection(context.Background(), store.ConnectionSpec{Provider: "github", AccountID: "acct-1", AccountLabel: "Account", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: github.server.URL, SupportedActions: []string{"github.repo.read", "github.ci.list_runs", "github.pr.read"}, EventCapabilities: []string{"github.ci.failure"}}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	fixture.conn = conn
	if err = custody.Put(context.Background(), auth.CredentialKey(conn.ConnectionID, conn.AccountEpoch), auth.Credential{AccessToken: "test-token"}); err != nil {
		t.Fatal(err)
	}
	grant, err := st.GrantConnection(context.Background(), store.GrantSpec{ConnectionID: conn.ConnectionID, AccountEpoch: conn.AccountEpoch, ActionID: "github.ci.list_runs", TargetScope: store.TargetScope{Owner: "octo", Repo: "repo"}, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 1001)
	if err != nil {
		t.Fatal(err)
	}
	fixture.grant = grant
	return fixture
}

func (f *eventServiceFixture) trigger() *store.RoutineEventTrigger {
	return &store.RoutineEventTrigger{Source: store.RoutineEventSourceGitHubCIFailure, ConnectionID: f.conn.ConnectionID, AccountEpoch: f.conn.AccountEpoch, GrantID: f.grant.GrantID, Owner: "octo", Repo: "repo", PollSeconds: 30, RequiredObligations: []string{}}
}

func (f *eventServiceFixture) createEnabled(t *testing.T, mutate func(*store.RoutineSpec)) store.Routine {
	t.Helper()
	spec := store.RoutineSpec{
		Name:                 "ci-watch",
		ScheduleKind:         store.RoutineScheduleEvent,
		Schedule:             store.RoutineScheduleSpec{Weekdays: []string{}},
		EventTrigger:         f.trigger(),
		OriginatingAuthority: "test",
		CreatedBy:            "owner",
		Prompt:               "summarize the failure",
		Steps:                []store.RoutineStepSpec{{StepID: "brief", Kind: store.RoutineStepFormat, Template: "CI failure detected"}},
		PermittedConnections: []store.RoutineConnectionBinding{},
		SpendPolicy:          store.RoutineSpendPolicy{Route: "included-allowance", PaidFallback: "denied", MaxOutputBytes: 4096},
	}
	if mutate != nil {
		mutate(&spec)
	}
	routine, _, err := f.store.CreateRoutine(context.Background(), "work", "create-"+spec.Name, spec, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.EnableRoutine(context.Background(), "work", routine.RoutineID, 1, 0, 2001); err != nil {
		t.Fatal(err)
	}
	return routine
}

func (f *eventServiceFixture) tick(t *testing.T) {
	t.Helper()
	if err := f.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.service.Wait()
}

func (f *eventServiceFixture) advance(seconds int64) {
	f.clock.Set(f.clock.Now().Add(time.Duration(seconds) * time.Second))
}

func (f *eventServiceFixture) occurrences(t *testing.T, routineID string) []store.RoutineOccurrence {
	t.Helper()
	view, err := f.store.InspectRoutineView(context.Background(), "work", routineID)
	if err != nil {
		t.Fatal(err)
	}
	return view.Occurrences
}

func TestEventFirstLookBaselineSkipsHistory(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	base := fixture.clock.Now()
	// Failures predating enablement are visible in the retained window.
	fixture.github.addRuns(failureRun(100, 1, base.Add(-2*time.Hour)), failureRun(101, 1, base.Add(-time.Hour)))
	routine := fixture.createEnabled(t, nil)

	fixture.tick(t)
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 0 {
		t.Fatalf("first-look baseline flooded %d historical occurrences", got)
	}
	cursor, err := fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if !cursor.BaselineEstablished || cursor.Cursor != "101" {
		t.Fatalf("baseline not established at the honest high-water %+v", cursor)
	}
	if cursor.ScanFloor != 100 {
		t.Fatalf("baseline did not retain the lowest observed run as its scan floor %+v", cursor)
	}

	// A failure after the baseline produces exactly one occurrence that admits and completes.
	fixture.github.addRun(failureRun(102, 1, base.Add(time.Minute)))
	fixture.advance(31)
	fixture.tick(t)
	fixture.tick(t)
	occurrences := fixture.occurrences(t, routine.RoutineID)
	if len(occurrences) != 1 {
		t.Fatalf("expected exactly one occurrence, got %d", len(occurrences))
	}
	if occurrences[0].EventKey != "github.ci.failure:octo/repo:102:1" {
		t.Fatalf("wrong event identity %q", occurrences[0].EventKey)
	}
	if occurrences[0].State != store.RoutineOccurrenceAdmitted && occurrences[0].State != store.RoutineOccurrenceCompleted {
		t.Fatalf("occurrence not admitted: %s", occurrences[0].State)
	}
	if occurrences[0].RunID == 0 {
		t.Fatal("occurrence has no run")
	}
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrences[0].RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunCompleted {
		t.Fatalf("event run did not complete: %s (%s)", detail.Run.State, detail.Run.ErrorText)
	}
}

func TestEventDedupAcrossOverlappingPolls(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	base := fixture.clock.Now()
	routine := fixture.createEnabled(t, nil)
	fixture.tick(t) // baseline

	fixture.github.addRun(failureRun(110, 1, base.Add(time.Minute)))
	fixture.advance(31)
	fixture.tick(t)
	fixture.tick(t)
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 1 {
		t.Fatalf("expected one occurrence, got %d", got)
	}
	// Overlapping re-polls of the same window must never duplicate.
	for range 3 {
		fixture.advance(31)
		fixture.tick(t)
		fixture.tick(t)
	}
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 1 {
		t.Fatalf("overlapping polls duplicated occurrences: %d", got)
	}
	// Same run with a new attempt is a distinct event.
	fixture.github.addRun(failureRun(110, 2, base.Add(2*time.Minute)))
	fixture.advance(31)
	fixture.tick(t)
	fixture.tick(t)
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 2 {
		t.Fatalf("distinct run attempt did not produce a distinct occurrence: %d", got)
	}
}

func TestEventEmptyBaselineCatchUpScansBeyondFirstPage(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	base := fixture.clock.Now()
	routine := fixture.createEnabled(t, nil)
	fixture.tick(t) // empty baseline: cursor 0 and scan floor 0

	for id := int64(1); id <= eventPollPerPage+20; id++ {
		if id <= 2 {
			fixture.github.addRun(failureRun(id, 1, base.Add(time.Duration(id)*time.Minute)))
		} else {
			fixture.github.addRun(successRun(id, base.Add(time.Duration(id)*time.Minute)))
		}
	}
	fixture.advance(31)
	fixture.tick(t)

	occurrences := fixture.occurrences(t, routine.RoutineID)
	if len(occurrences) != 2 {
		t.Fatalf("two-page catch-up produced %d occurrences, want 2: %+v", len(occurrences), occurrences)
	}
	seen := map[string]bool{}
	for _, occurrence := range occurrences {
		seen[occurrence.EventKey] = true
	}
	if !seen["github.ci.failure:octo/repo:1:1"] || !seen["github.ci.failure:octo/repo:2:1"] {
		t.Fatalf("page-two failures from the first catch-up were not admitted: %+v", occurrences)
	}
	cursor, err := fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.ContinuityGap {
		t.Fatalf("complete two-page catch-up falsely recorded a gap %+v", cursor)
	}
}

func TestEventLateCompletionBeyondFirstPageIsDelivered(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	base := fixture.clock.Now()
	fixture.github.addRun(loopbackRun{ID: 1, Attempt: 1, Status: "in_progress", Conclusion: "", Name: "ci", Path: ".github/workflows/ci.yml", Branch: "main", CreatedAt: base.Add(-100 * time.Minute)})
	for id := int64(2); id <= eventPollPerPage; id++ {
		fixture.github.addRun(successRun(id, base.Add(time.Duration(id-100)*time.Minute)))
	}
	routine := fixture.createEnabled(t, nil)
	fixture.tick(t)

	for id := eventPollPerPage + 1; id <= 2*eventPollPerPage; id++ {
		fixture.github.addRun(successRun(id, base.Add(time.Duration(id-100)*time.Minute)))
	}
	fixture.advance(31)
	fixture.tick(t)
	cursor, err := fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.Cursor != "200" {
		t.Fatalf("catch-up cursor did not reach the newest run %+v", cursor)
	}
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 0 {
		t.Fatalf("successful runs produced %d occurrences", got)
	}

	if !fixture.github.updateRun(1, func(run *loopbackRun) {
		run.Status = "completed"
		run.Conclusion = "failure"
	}) {
		t.Fatal("baseline in-progress run missing from fixture")
	}
	fixture.advance(31)
	fixture.tick(t)
	fixture.tick(t)

	found := false
	for _, occurrence := range fixture.occurrences(t, routine.RoutineID) {
		if occurrence.EventKey == "github.ci.failure:octo/repo:1:1" {
			found = true
		}
	}
	if !found {
		t.Fatal("late completion of a run beyond the first page produced no occurrence")
	}
	cursor, err = fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.ContinuityGap {
		t.Fatalf("continuous multi-page scan falsely recorded a gap %+v", cursor)
	}
}

func TestEventCatchUpPageCapRecordsContinuityGap(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	base := fixture.clock.Now()
	baselineRuns := eventPollMaxPages*eventPollPerPage + eventPollPerPage
	for id := int64(1); id <= baselineRuns; id++ {
		fixture.github.addRun(successRun(id, base.Add(time.Duration(id)*time.Second)))
	}
	routine := fixture.createEnabled(t, nil)
	fixture.tick(t)

	cursor, err := fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	wantFloor := baselineRuns - eventPollMaxPages*eventPollPerPage + 1
	if cursor.ScanFloor != wantFloor {
		t.Fatalf("capped baseline scan floor = %d, want %d", cursor.ScanFloor, wantFloor)
	}

	for id := baselineRuns + 1; id <= baselineRuns+eventPollPerPage; id++ {
		fixture.github.addRun(successRun(id, base.Add(time.Duration(id)*time.Second)))
	}
	fixture.advance(31)
	fixture.tick(t)

	cursor, err = fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if !cursor.ContinuityGap || !strings.Contains(cursor.ContinuityGapReason, "page limit") {
		t.Fatalf("page-capped scan did not record an honest continuity gap %+v", cursor)
	}
}

type firstBlockingSynthesizer struct {
	mu      sync.Mutex
	calls   int
	started chan struct{}
	release chan struct{}
}

func (s *firstBlockingSynthesizer) Synthesize(ctx context.Context, _ SynthesisRequest) (string, error) {
	s.mu.Lock()
	s.calls++
	call := s.calls
	s.mu.Unlock()
	if call != 1 {
		return "synthesis complete", nil
	}
	close(s.started)
	select {
	case <-s.release:
		return "synthesis complete", nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func TestDistinctEventFailuresQueueAndDrainInOrder(t *testing.T) {
	synthesizer := &firstBlockingSynthesizer{started: make(chan struct{}), release: make(chan struct{})}
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(synthesizer.release) }) })
	fixture := newEventServiceFixture(t, nil)
	fixture.service.synthesizer = synthesizer
	base := fixture.clock.Now()
	routine := fixture.createEnabled(t, func(spec *store.RoutineSpec) {
		spec.Steps = []store.RoutineStepSpec{{StepID: "summarize", Kind: store.RoutineStepEngineSynthesize, Template: "summarize the CI failure"}}
		spec.SpendPolicy.MaxEngineSteps = 1
		allowTestSynthesisAdmission(t, spec)
	})
	ctx := context.Background()
	if err := fixture.service.executeEventPoll(ctx, routine.RoutineID); err != nil {
		t.Fatal(err)
	}

	fixture.github.addRun(failureRun(501, 1, base.Add(time.Minute)))
	fixture.advance(31)
	if err := fixture.service.executeEventPoll(ctx, routine.RoutineID); err != nil {
		t.Fatal(err)
	}
	occurrences := fixture.occurrences(t, routine.RoutineID)
	if len(occurrences) != 1 {
		t.Fatalf("first event produced %d occurrences", len(occurrences))
	}
	if _, admitted, err := fixture.service.AdmitOccurrence(ctx, occurrences[0].OccurrenceID); err != nil || !admitted {
		t.Fatalf("first occurrence did not admit admitted=%v err=%v", admitted, err)
	}
	select {
	case <-synthesizer.started:
	case <-time.After(5 * time.Second):
		t.Fatal("first event run never entered synthesis")
	}

	fixture.github.addRun(failureRun(502, 1, base.Add(2*time.Minute)))
	fixture.github.addRun(failureRun(503, 1, base.Add(3*time.Minute)))
	fixture.advance(31)
	if err := fixture.service.executeEventPoll(ctx, routine.RoutineID); err != nil {
		t.Fatal(err)
	}

	occurrences = fixture.occurrences(t, routine.RoutineID)
	if len(occurrences) != 3 {
		t.Fatalf("three distinct events produced %d durable occurrences while one run was active", len(occurrences))
	}
	byKey := map[string]store.RoutineOccurrence{}
	for _, occurrence := range occurrences {
		byKey[occurrence.EventKey] = occurrence
		if occurrence.CoalescedCount != 0 {
			t.Fatalf("distinct event occurrences were coalesced %+v", occurrence)
		}
	}
	for _, id := range []int64{501, 502, 503} {
		key := "github.ci.failure:octo/repo:" + strconv.FormatInt(id, 10) + ":1"
		occurrence, ok := byKey[key]
		if !ok {
			t.Fatalf("distinct event %s has no durable occurrence", key)
		}
		if !strings.Contains(occurrence.EventJSON, `"run_id":`+strconv.FormatInt(id, 10)) {
			t.Fatalf("occurrence %s lost its own event JSON %q", key, occurrence.EventJSON)
		}
	}
	screenings, err := fixture.store.ListEventScreenings(ctx, routine.RoutineID, 10)
	if err != nil {
		t.Fatal(err)
	}
	screeningByKey := map[string]store.RoutineEventScreening{}
	for _, screening := range screenings {
		screeningByKey[screening.EventKey] = screening
	}
	for key, occurrence := range byKey {
		if screeningByKey[key].OccurrenceID != occurrence.OccurrenceID {
			t.Fatalf("screening for %s points at %q instead of its own occurrence %q", key, screeningByKey[key].OccurrenceID, occurrence.OccurrenceID)
		}
	}

	release.Do(func() { close(synthesizer.release) })
	fixture.service.Wait()
	occurrences = fixture.occurrences(t, routine.RoutineID)
	byKey = map[string]store.RoutineOccurrence{}
	for _, occurrence := range occurrences {
		byKey[occurrence.EventKey] = occurrence
	}
	first := byKey["github.ci.failure:octo/repo:501:1"]
	second := byKey["github.ci.failure:octo/repo:502:1"]
	third := byKey["github.ci.failure:octo/repo:503:1"]
	if first.RunID == 0 || second.RunID == 0 || third.RunID == 0 {
		t.Fatalf("queued distinct events did not all admit: %+v", occurrences)
	}
	if !(first.RunID < second.RunID && second.RunID < third.RunID) {
		t.Fatalf("distinct events drained out of order: first=%d second=%d third=%d", first.RunID, second.RunID, third.RunID)
	}
	for _, occurrence := range []store.RoutineOccurrence{first, second, third} {
		detail, err := fixture.store.InspectRoutineRun(ctx, occurrence.RunID)
		if err != nil {
			t.Fatal(err)
		}
		if detail.Run.State != store.RoutineRunCompleted {
			t.Fatalf("event %s did not drain to completion: %s (%s)", occurrence.EventKey, detail.Run.State, detail.Run.ErrorText)
		}
	}
}

func TestEventRulePauseResumeSkipsIntervening(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	base := fixture.clock.Now()
	routine := fixture.createEnabled(t, nil)
	fixture.tick(t) // baseline at 0 (no runs)

	if _, err := fixture.store.PauseRoutine(context.Background(), "work", routine.RoutineID, 1, fixture.clock.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	// Failures occur while the rule is paused.
	fixture.github.addRuns(failureRun(120, 1, base.Add(time.Minute)), failureRun(121, 1, base.Add(2*time.Minute)))
	fixture.advance(120)
	fixture.tick(t)
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 0 {
		t.Fatalf("paused rule produced %d occurrences", got)
	}
	// Resume resets to a fresh baseline: intervening failures are skipped honestly.
	if _, err := fixture.store.ResumeRoutine(context.Background(), "work", routine.RoutineID, 1, 0, fixture.clock.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	fixture.tick(t)
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 0 {
		t.Fatalf("rule resume flooded %d intervening occurrences", got)
	}
	cursor, err := fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.Cursor != "121" {
		t.Fatalf("post-resume baseline did not move to the fresh high-water %+v", cursor)
	}
	// A new failure after resume is processed normally.
	fixture.github.addRun(failureRun(122, 1, base.Add(3*time.Minute)))
	fixture.advance(31)
	fixture.tick(t)
	fixture.tick(t)
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 1 {
		t.Fatalf("post-resume failure was not processed: %d occurrences", got)
	}
}

func TestEventConnectionPauseResumeCatchUp(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	base := fixture.clock.Now()
	routine := fixture.createEnabled(t, nil)
	fixture.tick(t) // baseline

	if _, err := fixture.store.PauseConnection(context.Background(), fixture.conn.ConnectionID, fixture.clock.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	// The failure happens while the connection is paused. Ticks at and past
	// the cadence must not reach the provider at all.
	before := fixture.github.requestCount()
	if before == 0 {
		t.Fatal("baseline never polled the provider")
	}
	fixture.github.addRun(failureRun(130, 1, base.Add(time.Minute)))
	fixture.advance(31)
	fixture.tick(t)
	fixture.advance(31)
	fixture.tick(t)
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 0 {
		t.Fatalf("paused connection produced %d occurrences", got)
	}
	if got := fixture.github.requestCount(); got != before {
		t.Fatalf("paused connection still polled the provider (%d -> %d)", before, got)
	}
	// Connection resume retains the cursor and catches up from retained history.
	if _, err := fixture.store.ResumeConnection(context.Background(), fixture.conn.ConnectionID, fixture.clock.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	fixture.advance(31)
	fixture.tick(t)
	fixture.tick(t)
	occurrences := fixture.occurrences(t, routine.RoutineID)
	if len(occurrences) != 1 {
		t.Fatalf("connection catch-up did not process the retained failure: %d", len(occurrences))
	}
	cursor, err := fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.ContinuityGap {
		t.Fatalf("continuous retained history falsely reported a gap %+v", cursor)
	}
}

func TestEventLatePollResultDiscardedAcrossRulePause(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	base := fixture.clock.Now()
	routine := fixture.createEnabled(t, nil)
	fixture.tick(t) // baseline
	fixture.advance(31)

	// The poll worker blocks inside the provider request; the rule pauses mid-flight.
	fixture.github.mu.Lock()
	fixture.github.blockCh = make(chan struct{})
	fixture.github.arrived = make(chan struct{}, 4)
	fixture.github.mu.Unlock()
	fixture.github.addRun(failureRun(140, 1, base.Add(time.Minute)))

	if !fixture.service.StartEventPoll(routine.RoutineID) {
		t.Fatal("poll did not start")
	}
	select {
	case <-fixture.github.arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("poll never reached the provider fixture")
	}
	if _, err := fixture.store.PauseRoutine(context.Background(), "work", routine.RoutineID, 1, fixture.clock.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	close(fixture.github.blockCh)
	fixture.service.Wait()

	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 0 {
		t.Fatalf("late poll created %d occurrences across a rule pause", got)
	}
	cursor, err := fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.Cursor == "140" {
		t.Fatal("late poll advanced the cursor across a rule pause")
	}
	screenings, err := fixture.store.ListEventScreenings(context.Background(), routine.RoutineID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(screenings) != 0 {
		t.Fatalf("late poll recorded %d screenings", len(screenings))
	}
}

func TestEventConnectionPauseDuringInFlightAuthFailureDoesNotRulePause(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	base := fixture.clock.Now()
	fixture.github.addRun(successRun(400, base.Add(-time.Minute)))
	routine := fixture.createEnabled(t, nil)
	fixture.tick(t)
	fixture.advance(31)

	fixture.github.mu.Lock()
	fixture.github.blockCh = make(chan struct{})
	fixture.github.arrived = make(chan struct{}, 4)
	block := fixture.github.blockCh
	fixture.github.mu.Unlock()
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(block) }) })
	fixture.github.injectFaults(loopbackFault{Status: 401, Headers: map[string]string{}})

	if !fixture.service.StartEventPoll(routine.RoutineID) {
		t.Fatal("poll did not start")
	}
	select {
	case <-fixture.github.arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("poll never reached the provider fixture")
	}
	if _, err := fixture.store.PauseConnection(context.Background(), fixture.conn.ConnectionID, fixture.clock.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	release.Do(func() { close(block) })
	fixture.service.Wait()

	updated, _, err := fixture.store.InspectRoutine(context.Background(), "work", routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.State != store.RoutineEnabled {
		t.Fatalf("connection pause during an in-flight auth failure changed the rule lifecycle to %s", updated.State)
	}
	cursor, err := fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if !cursor.BaselineEstablished || cursor.Cursor != "400" {
		t.Fatalf("late auth failure did not retain the pre-poll cursor %+v", cursor)
	}
	if cursor.RecoveryClass != "" || cursor.RecoveryAttempts != 0 {
		t.Fatalf("discarded auth failure persisted recovery evidence %+v", cursor)
	}
}

func TestEventRuleResumeDuringInFlightTransportExhaustionDoesNotRulePause(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	routine := fixture.createEnabled(t, nil)
	fixture.tick(t)

	fixture.github.mu.Lock()
	fixture.github.hook = func() *loopbackFault {
		return &loopbackFault{Status: 500, Headers: map[string]string{}}
	}
	fixture.github.mu.Unlock()
	for attempt := 0; attempt < int(eventMaxRecoveryTries); attempt++ {
		fixture.advance(400)
		fixture.tick(t)
	}
	cursor, err := fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.RecoveryClass != store.RoutineRecoveryTransport || cursor.RecoveryAttempts != eventMaxRecoveryTries {
		t.Fatalf("test setup did not reach the final bounded transport attempt %+v", cursor)
	}

	fixture.github.mu.Lock()
	fixture.github.blockCh = make(chan struct{})
	fixture.github.arrived = make(chan struct{}, 4)
	block := fixture.github.blockCh
	fixture.github.mu.Unlock()
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(block) }) })
	fixture.advance(400)
	if !fixture.service.StartEventPoll(routine.RoutineID) {
		t.Fatal("exhausting poll did not start")
	}
	select {
	case <-fixture.github.arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("exhausting poll never reached the provider fixture")
	}
	if _, err = fixture.store.PauseRoutine(context.Background(), "work", routine.RoutineID, 1, fixture.clock.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.store.ResumeRoutine(context.Background(), "work", routine.RoutineID, 1, 0, fixture.clock.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	release.Do(func() { close(block) })
	fixture.service.Wait()

	updated, _, err := fixture.store.InspectRoutine(context.Background(), "work", routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.State != store.RoutineEnabled {
		t.Fatalf("late transport exhaustion re-paused the resumed routine: %s", updated.State)
	}
	cursor, err = fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.BaselineEstablished || cursor.Cursor != "" || cursor.ScanFloor != 0 {
		t.Fatalf("late transport exhaustion disturbed the fresh resumed baseline %+v", cursor)
	}
	if cursor.RecoveryClass != "" || cursor.RecoveryAttempts != 0 {
		t.Fatalf("discarded transport exhaustion persisted recovery evidence %+v", cursor)
	}
}

func TestEventPollRateLimitHonorsRetryAfter(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	base := fixture.clock.Now()
	routine := fixture.createEnabled(t, nil)
	fixture.tick(t) // baseline

	fixture.github.addRun(failureRun(150, 1, base.Add(time.Minute)))
	fixture.github.injectFaults(loopbackFault{Status: 429, Headers: map[string]string{"Retry-After": "120"}})
	fixture.advance(31)
	fixture.tick(t)

	cursor, err := fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.RecoveryClass != store.RoutineRecoveryRateLimit {
		t.Fatalf("rate limit not classified %+v", cursor)
	}
	want := fixture.clock.Now().UnixMilli() + 120000
	if cursor.RetryAfterAt != want {
		t.Fatalf("retry-after not honored: got %d want %d", cursor.RetryAfterAt, want)
	}
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 0 {
		t.Fatalf("rate-limited poll produced %d occurrences", got)
	}
	// Before the deadline no busy retry storm happens.
	requestsBefore := fixture.github.requestCount()
	fixture.advance(30)
	fixture.tick(t)
	if got := fixture.github.requestCount(); got != requestsBefore {
		t.Fatalf("poll retried before the persisted deadline (%d -> %d)", requestsBefore, got)
	}
	// After the deadline polling resumes automatically and processes the event.
	fixture.advance(91)
	fixture.tick(t)
	fixture.tick(t)
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 1 {
		t.Fatalf("post-deadline poll did not process the failure: %d", got)
	}
	cursor, err = fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.RecoveryClass != "" {
		t.Fatalf("recovery state did not clear after a successful poll %+v", cursor)
	}
}

func TestEventPollQuotaExhaustionWaitsForReset(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	routine := fixture.createEnabled(t, nil)
	fixture.tick(t)

	reset := fixture.clock.Now().Add(30 * time.Minute).Unix()
	fixture.github.injectFaults(loopbackFault{Status: 403, Headers: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": strconv.FormatInt(reset, 10)}})
	fixture.advance(31)
	fixture.tick(t)

	cursor, err := fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.RecoveryClass != store.RoutineRecoveryQuotaWait {
		t.Fatalf("quota exhaustion not classified as quota_wait %+v", cursor)
	}
	want := reset*1000 - fixture.clock.Now().UnixMilli()
	if want < 0 {
		want = 0
	}
	if cursor.RetryAfterAt != fixture.clock.Now().UnixMilli()+want {
		t.Fatalf("quota reset deadline not persisted %+v", cursor)
	}
}

func TestEventPollAuthFailurePausesFailClosed(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	routine := fixture.createEnabled(t, nil)
	fixture.tick(t)

	fixture.github.injectFaults(loopbackFault{Status: 401, Headers: map[string]string{}})
	fixture.advance(31)
	fixture.tick(t)

	updated, _, err := fixture.store.InspectRoutine(context.Background(), "work", routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.State != store.RoutinePaused {
		t.Fatalf("auth failure did not pause the routine fail-closed: %s", updated.State)
	}
	cursor, err := fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.RecoveryClass != store.RoutineRecoveryAuthFailure || !strings.Contains(cursor.RecoveryReason, "operator attention") {
		t.Fatalf("auth failure evidence missing %+v", cursor)
	}
	// No blind retry storm: subsequent ticks must not hit the provider.
	before := fixture.github.requestCount()
	fixture.advance(300)
	fixture.tick(t)
	if got := fixture.github.requestCount(); got != before {
		t.Fatalf("paused routine kept polling (%d -> %d)", before, got)
	}
}

func TestEventPollGone410RecordsContinuityGap(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	base := fixture.clock.Now()
	routine := fixture.createEnabled(t, nil)
	fixture.tick(t)

	fixture.github.injectFaults(loopbackFault{Status: 410, Headers: map[string]string{}})
	fixture.advance(31)
	fixture.tick(t)
	cursor, err := fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if !cursor.ContinuityGap || !strings.Contains(cursor.ContinuityGapReason, "410") {
		t.Fatalf("410 did not record an honest continuity gap %+v", cursor)
	}
	// The next successful poll resumes ordinary operation; visible events are processed.
	fixture.github.addRun(failureRun(160, 1, base.Add(time.Minute)))
	fixture.advance(31)
	fixture.tick(t)
	fixture.tick(t)
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 1 {
		t.Fatalf("post-410 poll did not process visible failures: %d", got)
	}
}

func TestEventCursorLossResyncsWithGap(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	base := fixture.clock.Now()
	routine := fixture.createEnabled(t, nil)
	fixture.tick(t)

	// Corrupt the durable cursor through a second sqlite connection (simulating cursor loss).
	db, err := sql.Open("sqlite", fixture.storePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE routine_event_cursors SET cursor='corrupted' WHERE routine_id=?`, routine.RoutineID); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}

	fixture.github.addRun(failureRun(170, 1, base.Add(time.Minute)))
	fixture.advance(31)
	fixture.tick(t)
	cursor, err := fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if !cursor.ContinuityGap || !strings.Contains(cursor.ContinuityGapReason, "lost or invalid") {
		t.Fatalf("cursor loss did not record a continuity gap %+v", cursor)
	}
	if cursor.ResyncCount != 1 {
		t.Fatalf("resync not counted %+v", cursor)
	}
	if !cursor.BaselineEstablished || cursor.Cursor != "170" {
		t.Fatalf("resync did not re-establish the baseline from current retained history %+v", cursor)
	}
	// Resync never floods: the failure predating the new baseline is skipped.
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 0 {
		t.Fatalf("cursor resync flooded %d occurrences", got)
	}
}

func TestEventScreeningSuppressesOnlyPositiveUnrelated(t *testing.T) {
	screener := &fakeEventScreener{disposition: store.RoutineScreeningSuppress, reason: "unrelated to owner condition"}
	fixture := newEventServiceFixture(t, screener)
	base := fixture.clock.Now()
	routine := fixture.createEnabled(t, func(spec *store.RoutineSpec) {
		spec.EventTrigger.RelevanceCondition = "only care about release branch failures"
	})
	fixture.tick(t)

	fixture.github.addRun(failureRun(180, 1, base.Add(time.Minute)))
	fixture.advance(31)
	fixture.tick(t)
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 0 {
		t.Fatalf("suppressed event produced %d occurrences", got)
	}
	screenings, err := fixture.store.ListEventScreenings(context.Background(), routine.RoutineID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(screenings) != 1 || screenings[0].Disposition != store.RoutineScreeningSuppress {
		t.Fatalf("suppression evidence missing %+v", screenings)
	}
	if screener.calls != 1 {
		t.Fatalf("screener invoked %d times", screener.calls)
	}
}

func TestEventScreeningRequiredBypassesJudgeEntirely(t *testing.T) {
	screener := &fakeEventScreener{disposition: store.RoutineScreeningSuppress, reason: "should never be consulted"}
	fixture := newEventServiceFixture(t, screener)
	base := fixture.clock.Now()
	routine := fixture.createEnabled(t, func(spec *store.RoutineSpec) {
		spec.EventTrigger.Required = true
		spec.EventTrigger.RelevanceCondition = "irrelevant when required"
	})
	fixture.tick(t)

	fixture.github.addRun(failureRun(190, 1, base.Add(time.Minute)))
	fixture.advance(31)
	fixture.tick(t)
	fixture.tick(t)
	if screener.calls != 0 {
		t.Fatalf("required event consulted the judge %d times", screener.calls)
	}
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 1 {
		t.Fatalf("required event was suppressed: %d occurrences", got)
	}
	screenings, err := fixture.store.ListEventScreenings(context.Background(), routine.RoutineID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(screenings) != 1 || screenings[0].Disposition != store.RoutineScreeningPassRequired {
		t.Fatalf("required bypass evidence missing %+v", screenings)
	}
}

func TestEventScreeningObligationsBypassJudge(t *testing.T) {
	screener := &fakeEventScreener{disposition: store.RoutineScreeningSuppress, reason: "should never be consulted"}
	fixture := newEventServiceFixture(t, screener)
	base := fixture.clock.Now()
	routine := fixture.createEnabled(t, func(spec *store.RoutineSpec) {
		spec.EventTrigger.RequiredObligations = []string{"oncall"}
		spec.EventTrigger.RelevanceCondition = "irrelevant with obligations"
	})
	fixture.tick(t)
	fixture.github.addRun(failureRun(191, 1, base.Add(time.Minute)))
	fixture.advance(31)
	fixture.tick(t)
	fixture.tick(t)
	if screener.calls != 0 {
		t.Fatalf("obligation-bearing event consulted the judge %d times", screener.calls)
	}
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 1 {
		t.Fatalf("obligation-bearing event was suppressed: %d", got)
	}
}

func TestEventScreeningUnavailablePreservesEvent(t *testing.T) {
	screener := &fakeEventScreener{disposition: store.RoutineScreeningPassUnavailable, reason: "jev is not opted in"}
	fixture := newEventServiceFixture(t, screener)
	base := fixture.clock.Now()
	routine := fixture.createEnabled(t, func(spec *store.RoutineSpec) {
		spec.EventTrigger.RelevanceCondition = "release failures"
	})
	fixture.tick(t)
	fixture.github.addRun(failureRun(195, 1, base.Add(time.Minute)))
	fixture.advance(31)
	fixture.tick(t)
	fixture.tick(t)
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 1 {
		t.Fatalf("unavailable screener suppressed the event: %d", got)
	}
	screenings, err := fixture.store.ListEventScreenings(context.Background(), routine.RoutineID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(screenings) != 1 || screenings[0].Disposition != store.RoutineScreeningPassUnavailable {
		t.Fatalf("honest unavailable evidence missing %+v", screenings)
	}
}

type fakeEventScreener struct {
	mu          sync.Mutex
	calls       int
	disposition string
	reason      string
}

func (f *fakeEventScreener) ScreenRoutineEvent(_ context.Context, _ EventScreeningInput) (string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.disposition, f.reason
}

func TestEventStepRateLimitRecoveryAcrossRestart(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	base := fixture.clock.Now()
	// The routine's step reads the repo through the same github connection.
	readGrant, err := fixture.store.GrantConnection(context.Background(), store.GrantSpec{ConnectionID: fixture.conn.ConnectionID, AccountEpoch: fixture.conn.AccountEpoch, ActionID: "github.repo.read", TargetScope: store.TargetScope{Owner: "octo", Repo: "repo"}, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 1002)
	if err != nil {
		t.Fatal(err)
	}
	routine := fixture.createEnabled(t, func(spec *store.RoutineSpec) {
		spec.Steps = []store.RoutineStepSpec{{StepID: "read", Kind: store.RoutineStepGatewayCall, ConnectionID: fixture.conn.ConnectionID, ActionID: "github.repo.read", Input: []byte(`{"owner":"octo","repo":"repo"}`)}}
		spec.PermittedConnections = []store.RoutineConnectionBinding{{ConnectionID: fixture.conn.ConnectionID, AccountEpoch: fixture.conn.AccountEpoch, ActionID: "github.repo.read", GrantID: readGrant.GrantID, TargetScope: store.TargetScope{Owner: "octo", Repo: "repo"}}}
	})
	fixture.tick(t)
	fixture.github.addRun(failureRun(200, 1, base.Add(time.Minute)))
	fixture.advance(31)
	// The poll succeeds, but the step read is rate limited with Retry-After.
	fixture.github.injectRepoFaults(loopbackFault{Status: 429, Headers: map[string]string{"Retry-After": "60"}})
	fixture.tick(t)
	fixture.tick(t)

	occurrences := fixture.occurrences(t, routine.RoutineID)
	if len(occurrences) != 1 || occurrences[0].RunID == 0 {
		t.Fatalf("occurrence did not admit: %+v", occurrences)
	}
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrences[0].RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunWaitingRecovery || detail.Run.RecoveryClass != store.RoutineRecoveryRateLimit {
		t.Fatalf("step did not enter typed rate-limit recovery %+v", detail.Run)
	}
	if detail.Steps[0].State != store.RoutineStepPending {
		t.Fatalf("recovery did not keep the step pending %+v", detail.Steps[0])
	}

	// Simulate host restart: build a fresh service over the same store.
	restarted := NewService(context.Background(), fixture.store, connections.NewGateway(fixture.store, fixture.custody, connections.DefaultAdapters(nil), fixture.clock.Now), nil, fixture.clock.Now)
	fixture.advance(61)
	if err = restarted.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	restarted.Wait()
	if err = restarted.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	restarted.Wait()
	detail, err = fixture.store.InspectRoutineRun(context.Background(), occurrences[0].RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunCompleted {
		t.Fatalf("step did not recover across restart: %s (%s)", detail.Run.State, detail.Run.ErrorText)
	}
}

func TestEventIsolationAcrossUnrelatedRoutines(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	base := fixture.clock.Now()
	routine := fixture.createEnabled(t, nil)

	// A second connection whose provider endpoint always fails transport.
	connection2, err := fixture.store.RegisterConnection(context.Background(), store.ConnectionSpec{Provider: "github", AccountID: "acct-2", AccountLabel: "Two", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: "http://127.0.0.1:9", SupportedActions: []string{"github.ci.list_runs"}, EventCapabilities: []string{"github.ci.failure"}}, 1003)
	if err != nil {
		t.Fatal(err)
	}
	if err = fixture.custody.Put(context.Background(), auth.CredentialKey(connection2.ConnectionID, connection2.AccountEpoch), auth.Credential{AccessToken: "test-token"}); err != nil {
		t.Fatal(err)
	}
	grant2, err := fixture.store.GrantConnection(context.Background(), store.GrantSpec{ConnectionID: connection2.ConnectionID, AccountEpoch: connection2.AccountEpoch, ActionID: "github.ci.list_runs", TargetScope: store.TargetScope{Owner: "octo", Repo: "repo"}, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 1004)
	if err != nil {
		t.Fatal(err)
	}
	spec := store.RoutineSpec{
		Name:                 "ci-watch-two",
		ScheduleKind:         store.RoutineScheduleEvent,
		Schedule:             store.RoutineScheduleSpec{Weekdays: []string{}},
		EventTrigger:         &store.RoutineEventTrigger{Source: store.RoutineEventSourceGitHubCIFailure, ConnectionID: connection2.ConnectionID, AccountEpoch: connection2.AccountEpoch, GrantID: grant2.GrantID, Owner: "octo", Repo: "repo", PollSeconds: 30, RequiredObligations: []string{}},
		OriginatingAuthority: "test",
		CreatedBy:            "owner",
		Prompt:               "x",
		Steps:                []store.RoutineStepSpec{{StepID: "brief", Kind: store.RoutineStepFormat, Template: "x"}},
		PermittedConnections: []store.RoutineConnectionBinding{},
		SpendPolicy:          store.RoutineSpendPolicy{Route: "included-allowance", PaidFallback: "denied", MaxOutputBytes: 4096},
	}
	routine2, _, err := fixture.store.CreateRoutine(context.Background(), "work", "create-two", spec, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.store.EnableRoutine(context.Background(), "work", routine2.RoutineID, 1, 0, 2001); err != nil {
		t.Fatal(err)
	}

	fixture.tick(t)
	fixture.tick(t)
	// The broken connection enters transport recovery while the healthy one completes its baseline.
	cursor2, err := fixture.store.InspectEventCursor(context.Background(), routine2.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor2.RecoveryClass != store.RoutineRecoveryTransport {
		t.Fatalf("broken connection did not enter transport recovery %+v", cursor2)
	}
	cursor1, err := fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if !cursor1.BaselineEstablished {
		t.Fatalf("healthy routine starved by unrelated provider outage %+v", cursor1)
	}
	// The healthy routine keeps processing events while the other stays broken.
	fixture.github.addRun(failureRun(210, 1, base.Add(time.Minute)))
	fixture.advance(31)
	fixture.tick(t)
	fixture.tick(t)
	if got := len(fixture.occurrences(t, routine.RoutineID)); got != 1 {
		t.Fatalf("healthy routine blocked by unrelated outage: %d occurrences", got)
	}
}

func TestEventPollTransportExhaustionPausesFailClosed(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	routine := fixture.createEnabled(t, nil)
	fixture.tick(t)

	// Every poll 500s; bounded backoff spaces attempts until exhaustion pauses the rule.
	fixture.github.mu.Lock()
	fixture.github.hook = func() *loopbackFault {
		return &loopbackFault{Status: 500, Headers: map[string]string{}}
	}
	fixture.github.mu.Unlock()
	for attempt := 0; attempt < 9; attempt++ {
		fixture.advance(400)
		fixture.tick(t)
	}
	updated, _, err := fixture.store.InspectRoutine(context.Background(), "work", routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.State != store.RoutinePaused {
		t.Fatalf("transport exhaustion did not pause the routine fail-closed: %s", updated.State)
	}
	cursor, err := fixture.store.InspectEventCursor(context.Background(), routine.RoutineID)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.RecoveryClass != store.RoutineRecoveryTransport {
		t.Fatalf("transport exhaustion persisted wrong recovery class %+v", cursor)
	}
	if !strings.Contains(cursor.RecoveryReason, "exhausted") {
		t.Fatalf("exhaustion reason missing %+v", cursor)
	}
}

func TestEventWorkflowAndBranchFiltersReachProvider(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	base := fixture.clock.Now()
	routine := fixture.createEnabled(t, func(spec *store.RoutineSpec) {
		spec.EventTrigger.Workflow = "deploy.yml"
		spec.EventTrigger.Branch = "release"
	})
	fixture.tick(t)
	fixture.github.addRun(loopbackRun{ID: 220, Attempt: 1, Status: "completed", Conclusion: "failure", Name: "deploy", Path: ".github/workflows/deploy.yml", Branch: "release", CreatedAt: base.Add(time.Minute)})
	fixture.github.addRun(loopbackRun{ID: 221, Attempt: 1, Status: "completed", Conclusion: "failure", Name: "deploy", Path: ".github/workflows/deploy.yml", Branch: "main", CreatedAt: base.Add(2 * time.Minute)})
	fixture.advance(31)
	fixture.tick(t)
	fixture.tick(t)

	fixture.github.mu.Lock()
	queries := append([]url.Values{}, fixture.github.queries...)
	fixture.github.mu.Unlock()
	if len(queries) == 0 {
		t.Fatal("provider never polled")
	}
	if queries[0].Get("branch") != "release" {
		t.Fatalf("branch filter not passed to the provider: %v", queries[0])
	}
	// The main-branch failure must never produce an occurrence even if the
	// provider returns it, because the client filter is exact.
	for _, occurrence := range fixture.occurrences(t, routine.RoutineID) {
		if strings.Contains(occurrence.EventKey, ":221:") {
			t.Fatalf("off-branch failure produced an occurrence %s", occurrence.EventKey)
		}
	}
}

func TestEventStepAuthFailureBoundedBackoffRecovery(t *testing.T) {
	fixture := newEventServiceFixture(t, nil)
	base := fixture.clock.Now()
	readGrant, err := fixture.store.GrantConnection(context.Background(), store.GrantSpec{ConnectionID: fixture.conn.ConnectionID, AccountEpoch: fixture.conn.AccountEpoch, ActionID: "github.repo.read", TargetScope: store.TargetScope{Owner: "octo", Repo: "repo"}, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 1002)
	if err != nil {
		t.Fatal(err)
	}
	routine := fixture.createEnabled(t, func(spec *store.RoutineSpec) {
		spec.Steps = []store.RoutineStepSpec{{StepID: "read", Kind: store.RoutineStepGatewayCall, ConnectionID: fixture.conn.ConnectionID, ActionID: "github.repo.read", Input: []byte(`{"owner":"octo","repo":"repo"}`)}}
		spec.PermittedConnections = []store.RoutineConnectionBinding{{ConnectionID: fixture.conn.ConnectionID, AccountEpoch: fixture.conn.AccountEpoch, ActionID: "github.repo.read", GrantID: readGrant.GrantID, TargetScope: store.TargetScope{Owner: "octo", Repo: "repo"}}}
	})
	fixture.tick(t)
	fixture.github.addRun(failureRun(300, 1, base.Add(time.Minute)))
	fixture.advance(31)
	// The read step is refused with broken auth.
	fixture.github.injectRepoFaults(loopbackFault{Status: 401, Headers: map[string]string{}})
	fixture.tick(t)
	fixture.tick(t)

	occurrences := fixture.occurrences(t, routine.RoutineID)
	if len(occurrences) != 1 || occurrences[0].RunID == 0 {
		t.Fatalf("occurrence did not admit: %+v", occurrences)
	}
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrences[0].RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunWaitingRecovery || detail.Run.RecoveryClass != store.RoutineRecoveryAuthFailure {
		t.Fatalf("step did not enter typed auth recovery %+v", detail.Run)
	}
	if detail.Run.RetryAfterAt == 0 {
		t.Fatalf("auth recovery carries no bounded deadline %+v", detail.Run)
	}
	// No blind retry storm: ticks before the deadline never touch the provider read.
	authBefore := fixture.github.repoReadCount()
	fixture.advance(60)
	fixture.tick(t)
	fixture.advance(60)
	fixture.tick(t)
	if got := fixture.github.repoReadCount(); got != authBefore {
		t.Fatalf("auth-failed step retried before its deadline (%d -> %d)", authBefore, got)
	}
	// After re-auth (the fault queue drains) and the deadline, the step recovers.
	fixture.advance(5*60 + 1)
	fixture.tick(t)
	fixture.tick(t)
	detail, err = fixture.store.InspectRoutineRun(context.Background(), occurrences[0].RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunCompleted {
		t.Fatalf("auth recovery did not complete after re-auth: %s (%s)", detail.Run.State, detail.Run.ErrorText)
	}
}

func TestUncertainWriteReconciliationAcrossRestart(t *testing.T) {
	fixture := newServiceFixture(t)
	fixture.notion.execute = func(connections.ExecuteRequest) (jsontext.Value, *connections.ActionError) {
		return nil, &connections.ActionError{Kind: "uncertain", Message: "write response lost"}
	}
	routine, revision, _, _ := createGoogleNotionRoutine(t, fixture, fixture.custody, []store.RoutineStepSpec{{StepID: "write_uncertain", Kind: store.RoutineStepGatewayCall, ActionID: "notion.append_brief", Input: jsontext.Value(`{"page_id":"page-1","content":"uncertain-write"}`)}}, "create-routine-restart-reconcile")
	routine, err := fixture.store.EnableRoutine(context.Background(), "work", routine.RoutineID, revision.Revision, fixture.clock.Now().Add(time.Hour).UnixMilli(), fixture.clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	occurrence := runManualAndWait(t, fixture, routine, "manual-restart-reconcile")
	detail, err := fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunWaitingRecovery || detail.Steps[0].State != store.RoutineStepUncertain {
		t.Fatalf("uncertain detail=%+v steps=%+v", detail.Run, detail.Steps)
	}
	intent, err := fixture.store.InspectActionIntent(context.Background(), detail.Steps[0].ActionCallID)
	if err != nil {
		t.Fatal(err)
	}

	// Host restart: a fresh service over the same store must never blindly
	// replay the uncertain write, before or after the readback reconciliation.
	restarted := NewService(context.Background(), fixture.store, fixture.service.gateway, nil, fixture.clock.Now)
	if err = restarted.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	restarted.Wait()
	if got := fixture.notion.callCount("notion.append_brief", "uncertain-write"); got != 1 {
		t.Fatalf("restart blindly replayed the uncertain write; count=%d", got)
	}
	if _, err = fixture.store.ReconcileActionIntent(context.Background(), intent.ActionCallID, intent.ConnectionID, intent.AccountEpoch, "confirmed", `{"applied":true}`, "", fixture.clock.Now().Add(time.Second).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err = restarted.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	restarted.Wait()
	detail, err = fixture.store.InspectRoutineRun(context.Background(), occurrence.RunID)
	if err != nil || detail.Run.State != store.RoutineRunCompleted {
		t.Fatalf("restarted reconciliation did not complete: %+v", detail.Run)
	}
	if got := fixture.notion.callCount("notion.append_brief", "uncertain-write"); got != 1 {
		t.Fatalf("reconciled write replayed after restart; count=%d", got)
	}
}
