package host

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type hostGithubLoopback struct {
	server *httptest.Server
	mu     sync.Mutex
	runs   []map[string]any
}

func newHostGithubLoopback(t *testing.T) *hostGithubLoopback {
	t.Helper()
	fixture := &hostGithubLoopback{}
	fixture.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.mu.Lock()
		runs := append([]map[string]any{}, fixture.runs...)
		fixture.mu.Unlock()
		if !strings.Contains(r.URL.Path, "/actions/runs") && !strings.Contains(r.URL.Path, "/actions/workflows/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		branch := r.URL.Query().Get("branch")
		filtered := make([]map[string]any, 0, len(runs))
		for _, run := range runs {
			if branch != "" && run["head_branch"] != branch {
				continue
			}
			filtered = append(filtered, run)
		}
		for left := 0; left+1 < len(filtered); left++ {
			for right := left + 1; right < len(filtered); right++ {
				if filtered[right]["id"].(int64) > filtered[left]["id"].(int64) {
					filtered[left], filtered[right] = filtered[right], filtered[left]
				}
			}
		}
		w.Header().Set("content-type", "application/json")
		payload, _ := json.Marshal(map[string]any{"total_count": len(filtered), "workflow_runs": filtered})
		_, _ = w.Write(payload)
	}))
	t.Cleanup(fixture.server.Close)
	return fixture
}

func (f *hostGithubLoopback) addFailure(id, attempt int64, created time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = append(f.runs, map[string]any{"id": id, "run_attempt": attempt, "status": "completed", "conclusion": "failure", "name": "ci", "path": ".github/workflows/ci.yml", "head_branch": "main", "html_url": "http://example.invalid/run/" + strconv.FormatInt(id, 10), "created_at": created.UTC().Format(time.RFC3339)})
}

func registerHostGithubConnection(t *testing.T, socket, serverURL, account string) store.Connection {
	t.Helper()
	response, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "register-connection", ConnectionSpec: &store.ConnectionSpec{Provider: "github", AccountID: account, AccountLabel: account, WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: serverURL, SupportedActions: []string{"github.repo.read", "github.ci.list_runs", "github.pr.read"}, EventCapabilities: []string{"github.ci.failure"}}})
	if err != nil || response.Connection == nil {
		t.Fatalf("register github: %+v %v", response, err)
	}
	return *response.Connection
}

func hostEventRoutineSpec(name string, trigger *store.RoutineEventTrigger) *store.RoutineSpec {
	return &store.RoutineSpec{
		Name:                 name,
		ScheduleKind:         store.RoutineScheduleEvent,
		Schedule:             store.RoutineScheduleSpec{Weekdays: []string{}},
		EventTrigger:         trigger,
		OriginatingAuthority: "thread:routine-test",
		CreatedBy:            "owner",
		Prompt:               "Summarize the CI failure.",
		Steps:                []store.RoutineStepSpec{{StepID: "brief", Kind: store.RoutineStepFormat, Template: "CI failure detected"}},
		PermittedConnections: []store.RoutineConnectionBinding{},
		SpendPolicy:          store.RoutineSpendPolicy{Route: "none", PaidFallback: "denied", MaxOutputBytes: 4096},
	}
}

func TestHostEventRoutineEndToEndProtocolProjection(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	clock := &routineTestClock{now: time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)}
	h.SetClock(clock.Now)
	github := newHostGithubLoopback(t)
	connection := registerHostGithubConnection(t, socket, github.server.URL, "github-e2e")
	putRoutineCredential(t, h, connection, "github-token-e2e")
	grant := grantRoutineProviderAction(t, socket, connection, "github.ci.list_runs", store.TargetScope{Owner: "octo", Repo: "repo"})
	trigger := &store.RoutineEventTrigger{Source: store.RoutineEventSourceGitHubCIFailure, ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, GrantID: grant.GrantID, Owner: "octo", Repo: "repo", PollSeconds: 30, RequiredObligations: []string{}}
	routine, revision := createHostRoutine(t, socket, hostEventRoutineSpec("ci-watch-e2e", trigger), "routine-create-e2e")
	enabled := enableHostRoutine(t, socket, routine, revision.Revision)
	if enabled.Routine == nil || enabled.Routine.State != store.RoutineEnabled {
		t.Fatalf("enable: %+v", enabled)
	}

	// First tick establishes the first-look baseline with no flooding.
	if err := h.TickRoutines(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.routineService.Wait()
	history, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-history", Space: "work", RoutineID: routine.RoutineID})
	if err != nil || history.RoutineView == nil {
		t.Fatalf("history: %+v %v", history, err)
	}
	view := history.RoutineView
	if view.EventCursor == nil || !view.EventCursor.BaselineEstablished {
		t.Fatalf("baseline cursor missing from protocol projection: %+v", view)
	}
	if len(view.Occurrences) != 0 {
		t.Fatalf("first-look baseline flooded occurrences: %+v", view.Occurrences)
	}

	// A failure after the baseline admits and completes end to end.
	github.addFailure(500, 1, clock.Now().Add(time.Minute))
	clock.Set(clock.Now().Add(31 * time.Second))
	if err = h.TickRoutines(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.routineService.Wait()
	if err = h.TickRoutines(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.routineService.Wait()
	history, err = protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-history", Space: "work", RoutineID: routine.RoutineID})
	if err != nil || history.RoutineView == nil {
		t.Fatalf("history after failure: %+v %v", history, err)
	}
	view = history.RoutineView
	if len(view.Occurrences) != 1 {
		t.Fatalf("event occurrence missing: %+v", view.Occurrences)
	}
	occurrence := view.Occurrences[0]
	if occurrence.TriggerKind != store.RoutineTriggerEvent || occurrence.EventKey != "github.ci.failure:octo/repo:500:1" {
		t.Fatalf("event occurrence identity: %+v", occurrence)
	}
	if occurrence.RunID == 0 {
		t.Fatalf("event occurrence never admitted: %+v", occurrence)
	}
	if len(view.Runs) != 1 || view.Runs[0].State != store.RoutineRunCompleted {
		t.Fatalf("event run did not complete: %+v", view.Runs)
	}
	if len(view.Screenings) == 0 {
		t.Fatal("durable screening evidence missing from projection")
	}
	if view.Screenings[0].Disposition != store.RoutineScreeningPassNoCondition {
		t.Fatalf("screening disposition: %+v", view.Screenings[0])
	}
	if view.EventCursor.Cursor != "500" {
		t.Fatalf("cursor did not advance: %+v", view.EventCursor)
	}

	// The snapshot projection carries the same cursor for detached clients.
	snapshot, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil || snapshot.Snapshot == nil || len(snapshot.Snapshot.Routines) != 1 {
		t.Fatalf("snapshot: %+v %v", snapshot, err)
	}
	if snapshot.Snapshot.Routines[0].EventCursor == nil || snapshot.Snapshot.Routines[0].EventCursor.Cursor != "500" {
		t.Fatalf("snapshot cursor projection: %+v", snapshot.Snapshot.Routines[0].EventCursor)
	}

	// Overlapping re-polls never duplicate the occurrence.
	for range 2 {
		clock.Set(clock.Now().Add(31 * time.Second))
		if err = h.TickRoutines(context.Background()); err != nil {
			t.Fatal(err)
		}
		h.routineService.Wait()
	}
	history, err = protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-history", Space: "work", RoutineID: routine.RoutineID})
	if err != nil {
		t.Fatal(err)
	}
	if len(history.RoutineView.Occurrences) != 1 {
		t.Fatalf("re-polls duplicated occurrences: %+v", history.RoutineView.Occurrences)
	}
}

func TestHostEventRoutineRestartPreservesDedupAndRecovery(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	socket := filepath.Join(dir, "host.sock")
	clock := &routineTestClock{now: time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)}
	h.SetClock(clock.Now)
	github := newHostGithubLoopback(t)
	connection := registerHostGithubConnection(t, socket, github.server.URL, "github-restart")
	putRoutineCredential(t, h, connection, "github-token-restart")
	grant := grantRoutineProviderAction(t, socket, connection, "github.ci.list_runs", store.TargetScope{Owner: "octo", Repo: "repo"})
	trigger := &store.RoutineEventTrigger{Source: store.RoutineEventSourceGitHubCIFailure, ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, GrantID: grant.GrantID, Owner: "octo", Repo: "repo", PollSeconds: 30, RequiredObligations: []string{}}
	routine, revision := createHostRoutine(t, socket, hostEventRoutineSpec("ci-watch-restart", trigger), "routine-create-restart")
	enableHostRoutine(t, socket, routine, revision.Revision)
	if err := h.TickRoutines(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.routineService.Wait()
	github.addFailure(600, 1, clock.Now().Add(time.Minute))
	clock.Set(clock.Now().Add(31 * time.Second))
	if err := h.TickRoutines(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.routineService.Wait()
	if err := h.TickRoutines(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.routineService.Wait()
	stopTestHost(t, h, done)

	// Restart the host over the same SQLite state and re-poll the same window.
	h2, done2 := startTestHost(t, dir)
	defer func() { stopTestHost(t, h2, done2) }()
	h2.SetClock(clock.Now)
	putRoutineCredential(t, h2, connection, "github-token-restart")
	clock.Set(clock.Now().Add(31 * time.Second))
	if err := h2.TickRoutines(context.Background()); err != nil {
		t.Fatal(err)
	}
	h2.routineService.Wait()
	if err := h2.TickRoutines(context.Background()); err != nil {
		t.Fatal(err)
	}
	h2.routineService.Wait()
	history, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-history", Space: "work", RoutineID: routine.RoutineID})
	if err != nil || history.RoutineView == nil {
		t.Fatalf("history after restart: %+v %v", history, err)
	}
	if len(history.RoutineView.Occurrences) != 1 {
		t.Fatalf("restart duplicated occurrences across the same retained window: %+v", history.RoutineView.Occurrences)
	}
	if len(history.RoutineView.Screenings) != 1 {
		t.Fatalf("restart duplicated screening evidence: %+v", history.RoutineView.Screenings)
	}
}
