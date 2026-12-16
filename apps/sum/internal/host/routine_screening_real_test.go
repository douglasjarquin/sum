package host

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// setupScreeningHost builds a host whose event screener invokes the real
// pinned sum-judge artifact against the given loopback TypeSafe endpoint.
func setupScreeningHost(t *testing.T, endpoint string) (*Host, chan error, string, *routineTestClock) {
	t.Helper()
	repo, _, pin := realJudgeArtifact(t)
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	socket := filepath.Join(dir, "host.sock")
	clock := &routineTestClock{now: time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)}
	h.SetClock(clock.Now)
	h.SetHelper(repo, pin, "")
	t.Setenv("TYPESAFE_API_KEY", "tsk-loopback-canary")
	t.Setenv("SUM_JEV_ENDPOINT", endpoint)
	t.Setenv("SUM_JEV_DISABLED", "")
	return h, done, socket, clock
}

func screeningEventSpec(trigger *store.RoutineEventTrigger, mutate func(*store.RoutineEventTrigger)) *store.RoutineSpec {
	copy := *trigger
	if mutate != nil {
		mutate(&copy)
	}
	return hostEventRoutineSpec("ci-watch-screening", &copy)
}

func driveScreeningPoll(t *testing.T, h *Host, clock *routineTestClock, github *hostGithubLoopback, socket, routineID string, runID int64) {
	t.Helper()
	if err := h.TickRoutines(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.routineService.Wait()
	github.addFailure(runID, 1, clock.Now().Add(time.Minute))
	clock.Set(clock.Now().Add(31 * time.Second))
	if err := h.TickRoutines(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.routineService.Wait()
	if err := h.TickRoutines(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.routineService.Wait()
}

func screeningView(t *testing.T, socket, routineID string) *store.RoutineView {
	t.Helper()
	history, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "routine-history", Space: "work", RoutineID: routineID})
	if err != nil || history.RoutineView == nil {
		t.Fatalf("history: %+v %v", history, err)
	}
	return history.RoutineView
}

func screeningHostSetup(t *testing.T, h *Host, socket string, mutate func(*store.RoutineEventTrigger)) (store.Routine, *hostGithubLoopback) {
	t.Helper()
	github := newHostGithubLoopback(t)
	connection := registerHostGithubConnection(t, socket, github.server.URL, "github-screen")
	putRoutineCredential(t, h, connection, "github-token-screen")
	grant := grantRoutineProviderAction(t, socket, connection, "github.ci.list_runs", store.TargetScope{Owner: "octo", Repo: "repo"})
	trigger := &store.RoutineEventTrigger{Source: store.RoutineEventSourceGitHubCIFailure, ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, GrantID: grant.GrantID, Owner: "octo", Repo: "repo", PollSeconds: 30, RelevanceCondition: "only care about release pipeline failures", RequiredObligations: []string{}}
	routine, revision := createHostRoutine(t, socket, screeningEventSpec(trigger, mutate), "routine-create-screen")
	enableHostRoutine(t, socket, routine, revision.Revision)
	return routine, github
}

func TestRealJudgeEventScreeningThroughHost(t *testing.T) {
	t.Run("positive suppress only for unrelated optional event", func(t *testing.T) {
		loopback := newRealJevLoopback(t, "unrelated", http.StatusOK)
		h, done, socket, clock := setupScreeningHost(t, loopback.url)
		defer func() { stopTestHost(t, h, done) }()
		routine, github := screeningHostSetup(t, h, socket, nil)
		driveScreeningPoll(t, h, clock, github, socket, routine.RoutineID, 700)
		view := screeningView(t, socket, routine.RoutineID)
		if loopback.postCount() != 1 {
			t.Fatalf("expected exactly one judge invocation, got %d", loopback.postCount())
		}
		if len(view.Occurrences) != 0 {
			t.Fatalf("suppressed event produced occurrences: %+v", view.Occurrences)
		}
		if len(view.Screenings) != 1 || view.Screenings[0].Disposition != store.RoutineScreeningSuppress {
			t.Fatalf("durable suppression evidence missing: %+v", view.Screenings)
		}
		if view.Screenings[0].Reason == "" {
			t.Fatalf("suppression reason not recorded: %+v", view.Screenings[0])
		}
		_, auth := loopback.firstRequest()
		if auth != "Bearer tsk-loopback-canary" {
			t.Fatalf("judge invocation key boundary broken: %q", auth)
		}
	})

	t.Run("positive pass admits the event", func(t *testing.T) {
		loopback := newRealJevLoopback(t, "related", http.StatusOK)
		h, done, socket, clock := setupScreeningHost(t, loopback.url)
		defer func() { stopTestHost(t, h, done) }()
		routine, github := screeningHostSetup(t, h, socket, nil)
		driveScreeningPoll(t, h, clock, github, socket, routine.RoutineID, 701)
		view := screeningView(t, socket, routine.RoutineID)
		if len(view.Occurrences) != 1 {
			t.Fatalf("passed event did not admit: %+v", view.Occurrences)
		}
		if len(view.Screenings) == 0 || view.Screenings[0].Disposition != store.RoutineScreeningPassEvent {
			t.Fatalf("pass evidence: %+v", view.Screenings)
		}
	})

	t.Run("abstention preserves the event", func(t *testing.T) {
		loopback := newRealJevLoopback(t, "uncertain", http.StatusOK)
		h, done, socket, clock := setupScreeningHost(t, loopback.url)
		defer func() { stopTestHost(t, h, done) }()
		routine, github := screeningHostSetup(t, h, socket, nil)
		driveScreeningPoll(t, h, clock, github, socket, routine.RoutineID, 702)
		view := screeningView(t, socket, routine.RoutineID)
		if len(view.Occurrences) != 1 {
			t.Fatalf("abstention suppressed the event: %+v", view.Occurrences)
		}
		if len(view.Screenings) == 0 || view.Screenings[0].Disposition != store.RoutineScreeningPassAbstained {
			t.Fatalf("abstention evidence: %+v", view.Screenings)
		}
	})

	t.Run("judge failure preserves the event", func(t *testing.T) {
		loopback := newRealJevLoopback(t, "unrelated", http.StatusUnauthorized)
		h, done, socket, clock := setupScreeningHost(t, loopback.url)
		defer func() { stopTestHost(t, h, done) }()
		routine, github := screeningHostSetup(t, h, socket, nil)
		driveScreeningPoll(t, h, clock, github, socket, routine.RoutineID, 703)
		view := screeningView(t, socket, routine.RoutineID)
		if len(view.Occurrences) != 1 {
			t.Fatalf("judge failure suppressed the event: %+v", view.Occurrences)
		}
		if len(view.Screenings) == 0 {
			t.Fatal("screening evidence missing")
		}
		disposition := view.Screenings[0].Disposition
		if disposition == store.RoutineScreeningSuppress || disposition == store.RoutineScreeningPassEvent {
			t.Fatalf("judge failure recorded a dishonest disposition %q", disposition)
		}
	})

	t.Run("required event bypasses screening with zero judge calls", func(t *testing.T) {
		loopback := newRealJevLoopback(t, "unrelated", http.StatusOK)
		h, done, socket, clock := setupScreeningHost(t, loopback.url)
		defer func() { stopTestHost(t, h, done) }()
		routine, github := screeningHostSetup(t, h, socket, func(trigger *store.RoutineEventTrigger) {
			trigger.Required = true
		})
		driveScreeningPoll(t, h, clock, github, socket, routine.RoutineID, 704)
		view := screeningView(t, socket, routine.RoutineID)
		if loopback.postCount() != 0 {
			t.Fatalf("required event consulted the judge %d times", loopback.postCount())
		}
		if len(view.Occurrences) != 1 {
			t.Fatalf("required event was suppressed: %+v", view.Occurrences)
		}
		if len(view.Screenings) == 0 || view.Screenings[0].Disposition != store.RoutineScreeningPassRequired {
			t.Fatalf("required bypass evidence: %+v", view.Screenings)
		}
	})

	t.Run("jev not opted in preserves the event with zero judge calls", func(t *testing.T) {
		loopback := newRealJevLoopback(t, "unrelated", http.StatusOK)
		h, done, socket, clock := setupScreeningHost(t, loopback.url)
		defer func() { stopTestHost(t, h, done) }()
		t.Setenv("TYPESAFE_API_KEY", "")
		routine, github := screeningHostSetup(t, h, socket, nil)
		driveScreeningPoll(t, h, clock, github, socket, routine.RoutineID, 705)
		view := screeningView(t, socket, routine.RoutineID)
		if loopback.postCount() != 0 {
			t.Fatalf("opted-out screening consulted the provider %d times", loopback.postCount())
		}
		if len(view.Occurrences) != 1 {
			t.Fatalf("unavailable jev suppressed the event: %+v", view.Occurrences)
		}
		if len(view.Screenings) == 0 || view.Screenings[0].Disposition != store.RoutineScreeningPassUnavailable {
			t.Fatalf("honest unavailable evidence: %+v", view.Screenings)
		}
	})
}
