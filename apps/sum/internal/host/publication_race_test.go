package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func waitForPublicationCondition(t *testing.T, timeout time.Duration, condition func() bool, message string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal(message)
}

func publicationLockRefs(h *Host, id int64) int {
	h.publicationMu.Lock()
	defer h.publicationMu.Unlock()
	lock := h.publications[id]
	if lock == nil {
		return 0
	}
	return lock.refs
}

func receivePublicationResult(t *testing.T, results <-chan error, label string) error {
	t.Helper()
	select {
	case err := <-results:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not finish", label)
		return nil
	}
}

type reservationRaceRoutes struct {
	mu          sync.Mutex
	state       string
	claim       string
	activeViews int
	task        store.WorkTask
	assignment  string
	checkout    string
	gate        <-chan struct{}
	blocked     chan struct{}
	blockOnce   sync.Once
}

func reservationRaceArg(args []string, name string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			return args[i+1]
		}
	}
	return ""
}

func (r *reservationRaceRoutes) receiptObject(state, claim string) json.RawMessage {
	encoded, err := json.Marshal(map[string]string{
		"reservation_id": "rsv-owned",
		"task_id":        taskKey(r.task),
		"assignment_id":  r.assignment,
		"role":           "worker",
		"template":       "",
		"checkout":       r.checkout,
		"state":          state,
		"dispatch_claim": claim,
	})
	if err != nil {
		panic(err)
	}
	return encoded
}

func (r *reservationRaceRoutes) receiptList(state, claim string) route.Envelope {
	var row map[string]string
	if err := json.Unmarshal(r.receiptObject(state, claim), &row); err != nil {
		panic(err)
	}
	encoded, err := json.Marshal([]map[string]string{row})
	if err != nil {
		panic(err)
	}
	return route.Envelope{Schema: route.InvocationSchema, State: "completed", Output: encoded}
}

func (r *reservationRaceRoutes) Invoke(ctx context.Context, _, _ string, _ time.Duration, args []string) (route.Envelope, error) {
	if len(args) == 0 {
		return route.Envelope{}, errors.New("missing route command")
	}
	switch args[0] {
	case "reservations":
		r.mu.Lock()
		state := r.state
		claim := r.claim
		if state == admission.Active {
			r.activeViews++
		}
		view := r.activeViews
		r.mu.Unlock()
		if state == admission.Active && view == 2 {
			r.blockOnce.Do(func() { close(r.blocked) })
			select {
			case <-r.gate:
			case <-ctx.Done():
				return route.Envelope{}, ctx.Err()
			}
		}
		return r.receiptList(state, claim), nil
	case "reconcile":
		claim := reservationRaceArg(args, "--expect-dispatch-id")
		r.mu.Lock()
		if r.state != admission.Reserved || claim == "" {
			state := r.state
			r.mu.Unlock()
			return route.Envelope{Schema: route.InvocationSchema, State: "failed", Diagnostics: []string{fmt.Sprintf("unexpected reconcile in %s", state)}}, nil
		}
		r.claim = claim
		r.state = admission.Uncertain
		r.mu.Unlock()
		return route.Envelope{Schema: route.InvocationSchema, State: "completed", Output: r.receiptObject(admission.Uncertain, claim)}, nil
	case "commit":
		r.mu.Lock()
		if r.state != admission.Uncertain || r.claim == "" {
			state := r.state
			r.mu.Unlock()
			return route.Envelope{Schema: route.InvocationSchema, State: "failed", Diagnostics: []string{fmt.Sprintf("unexpected commit in %s", state)}}, nil
		}
		r.state = admission.Active
		claim := r.claim
		r.mu.Unlock()
		return route.Envelope{Schema: route.InvocationSchema, State: "completed", Output: r.receiptObject(admission.Active, claim)}, nil
	default:
		return route.Envelope{Schema: route.InvocationSchema, State: "failed", Diagnostics: []string{"unexpected route command " + args[0]}}, nil
	}
}

type fixedVerificationRoutes struct {
	*reservationRaceRoutes
	digest      string
	selectCalls int
}

func (r *fixedVerificationRoutes) Invoke(ctx context.Context, checkout, target string, timeout time.Duration, args []string) (route.Envelope, error) {
	if len(args) > 0 && args[0] == "select" {
		r.mu.Lock()
		r.selectCalls++
		calls := r.selectCalls
		r.mu.Unlock()
		posture := "requested"
		if calls == 3 {
			posture = "changed-after-terminal-run"
		}
		output, err := json.Marshal(map[string]any{
			"state":       "selected",
			"argv_digest": r.digest,
			"launch": map[string]any{
				"launch_digest":        r.digest,
				"executable":           "grok",
				"effective_permission": "approved-permission",
				"permission_posture":   posture,
			},
		})
		if err != nil {
			panic(err)
		}
		return route.Envelope{Schema: route.InvocationSchema, State: "completed", Output: output}, nil
	}
	return r.reservationRaceRoutes.Invoke(ctx, checkout, target, timeout, args)
}

func (r *fixedVerificationRoutes) selects() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.selectCalls
}

func TestFixedCommandPostStartVerificationFailureContainsStartedWorker(t *testing.T) {
	core, h, req, task := containedSocketLaunchFixture(t)
	machine, err := localMachineIdentity()
	if err != nil {
		t.Fatal(err)
	}
	root, err := comparableCheckout(req.Cwd)
	if err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Dir(req.Cwd)
	namespace := filepath.Join(scratch, "coordination")
	if err = os.Mkdir(namespace, 0o700); err != nil {
		t.Fatal(err)
	}
	helpers := filepath.Join(scratch, "helpers.json")
	if err = os.WriteFile(helpers, []byte(`{"worker":{"argv":["grok"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	digest := argvDigest([]string{"grok"})
	launch, err := json.Marshal(map[string]any{
		"launch_digest":        digest,
		"executable":           "grok",
		"helpers_path":         helpers,
		"effective_permission": "approved-permission",
		"permission_posture":   "requested",
	})
	if err != nil {
		t.Fatal(err)
	}
	assignment := assignmentKey(task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","checkout":%q,"namespace":%q,"host":%q}`, assignment, root, namespace, machine)
	if _, err = h.store.SaveSelection(context.Background(), "work", task.ID, store.Selection{
		Role: "worker", State: "completed", Harness: "grok", HelperState: "completed", Launch: launch,
		ReservationID: "rsv-owned", ReservationState: admission.Reserved, Coordination: namespace,
		AdmissionAttempt: attempt, Text: "fixed command post-start verification selection",
	}); err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	close(gate)
	routes := &fixedVerificationRoutes{
		reservationRaceRoutes: &reservationRaceRoutes{
			state: admission.Reserved, task: task, assignment: assignment, checkout: root,
			gate: gate, blocked: make(chan struct{}),
		},
		digest: digest,
	}
	h.SetRoutes(routes)

	_, err = h.launchWorker(context.Background(), req, 1700000000000, "")
	if err == nil || !strings.Contains(err.Error(), "launch refused: argv does not match the verified launch") {
		t.Fatalf("post-start fixed-command verification error: %v", err)
	}
	if strings.Contains(err.Error(), "verified containment failed") || strings.Contains(err.Error(), "verified containment was unavailable") {
		t.Fatalf("successful fixed-command containment was reported as uncertain: %v", err)
	}
	if got := core.methodCount("terminal.run"); got != 1 {
		t.Fatalf("terminal.run count = %d", got)
	}
	if got := core.methodCount("terminal.kill"); got != 1 {
		t.Fatalf("fixed-command verification failure terminal.kill count = %d", got)
	}
	if got := routes.selects(); got != 3 {
		t.Fatalf("fixed-command verification select calls = %d", got)
	}
	seen, inspectErr := h.store.InspectTask(context.Background(), "work", task.ID, 1700000000000)
	if inspectErr != nil {
		t.Fatal(inspectErr)
	}
	if seen.Writer != nil && seen.Writer.Claimed {
		t.Fatalf("fixed-command verification failure published a writer: %+v", seen.Writer)
	}
	if len(seen.Intents) != 1 || seen.Intents[0].State != "ambiguous" || seen.Intents[0].Outcome != "ambiguous" || seen.Intents[0].Address != "t3" {
		t.Fatalf("fixed-command verification failure intent state: %+v", seen.Intents)
	}
}

func TestLaunchPublicationOwnershipReloadFailureIsUncertainAndDoesNotKill(t *testing.T) {
	core, h, req, _ := containedSocketLaunchFixture(t)
	core.beforeRunResponse = func() { _ = h.store.Close() }
	_, err := h.launchWorker(context.Background(), req, 1700000000000, "")
	if err == nil || !strings.Contains(err.Error(), "verified containment was unavailable: writer ownership is uncertain") {
		t.Fatalf("launch ownership reload failure error: %v", err)
	}
	if got := core.methodCount("terminal.run"); got != 1 {
		t.Fatalf("terminal.run count = %d", got)
	}
	if got := core.methodCount("terminal.kill"); got != 0 {
		t.Fatalf("uncertain launch ownership terminal.kill count = %d", got)
	}
}

func TestConcurrentReconcilePublicationDoesNotKillWinner(t *testing.T) {
	fixture := newReadbackAuthorityFixture(t)
	installLiveTerminalList(t, fixture.task, fixture.intent, "t1", "mock-host")

	const publishers = 8
	start := make(chan struct{})
	results := make(chan error, publishers)
	var wg sync.WaitGroup
	for i := 0; i < publishers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := fixture.host.reconcileWorker(context.Background(), fixture.request, 1700000000000)
			results <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else if strings.Contains(err.Error(), "verified containment") {
			t.Fatalf("non-destructive publication conflict was reported as containment uncertainty: %v", err)
		}
	}
	seen, err := fixture.host.store.InspectTask(context.Background(), "work", fixture.task.ID, 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Writer == nil || !seen.Writer.Claimed || seen.Writer.Address != "t1" || seen.Writer.IntentID != fixture.intent.ID {
		t.Fatalf("winning writer was not published exactly once: %+v", seen.Writer)
	}
	if len(seen.Intents) != 1 || seen.Intents[0].Outcome != "started" {
		t.Fatalf("winning intent did not reach started outcome: %+v", seen.Intents)
	}
	if got := fixture.core.methodCount("terminal.kill"); got != 0 {
		t.Fatalf("losing publisher killed the winning terminal: terminal.kill count=%d successes=%d", got, successes)
	}
	if successes == 0 {
		t.Fatal("no concurrent publisher succeeded")
	}
}

func TestConcurrentMatchedLiveRecoveryDoesNotKillWinner(t *testing.T) {
	fixture := newReadbackAuthorityFixtureWithoutStart(t)
	hostDBExec(t, fixture.host, `UPDATE work_intents SET outcome='list-empty' WHERE id=?`, fixture.intent.ID)
	installLiveTerminalList(t, fixture.task, fixture.intent, "t1", "mock-host")

	gate := make(chan struct{})
	fixture.core.mu.Lock()
	fixture.core.delayGet = gate
	fixture.core.mu.Unlock()

	firstResults := make(chan error, 1)
	go func() {
		_, err := fixture.host.reconcileWorker(context.Background(), fixture.request, 1700000000000)
		firstResults <- err
	}()
	waitForPublicationCondition(t, 2*time.Second, func() bool {
		return fixture.core.methodCount("terminal.get") == 1
	}, "first matched-live reconciler did not reach locked terminal readback")

	secondResults := make(chan error, 1)
	go func() {
		_, err := fixture.host.reconcileWorker(context.Background(), fixture.request, 1700000000000)
		secondResults <- err
	}()
	waitForPublicationCondition(t, 2*time.Second, func() bool {
		return publicationLockRefs(fixture.host, fixture.intent.ID) == 2
	}, "second matched-live reconciler did not contend for the publication lock")
	close(gate)

	firstErr := receivePublicationResult(t, firstResults, "first matched-live reconciler")
	secondErr := receivePublicationResult(t, secondResults, "second matched-live reconciler")
	if firstErr != nil || secondErr != nil {
		t.Fatalf("matched-live recovery errors: first=%v second=%v terminal.kill count=%d", firstErr, secondErr, fixture.core.methodCount("terminal.kill"))
	}
	seen, err := fixture.host.store.InspectTask(context.Background(), "work", fixture.task.ID, 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Writer == nil || !seen.Writer.Claimed || seen.Writer.Address != "t1" || seen.Writer.IntentID != fixture.intent.ID {
		t.Fatalf("matched-live recovery did not keep the winning writer published: %+v", seen.Writer)
	}
	if len(seen.Intents) != 1 || seen.Intents[0].State != "started" || seen.Intents[0].Outcome != "started" || seen.Intents[0].Address != "t1" {
		t.Fatalf("matched-live recovery intent state: %+v", seen.Intents)
	}
	if got := fixture.core.methodCount("terminal.kill"); got != 0 {
		t.Fatalf("matched-live loser killed the published winner: terminal.kill count=%d", got)
	}
}

func TestLaunchAndReconcilePublicationOverlapDoesNotKillWinner(t *testing.T) {
	core, h, req, task := containedSocketLaunchFixture(t)
	machine, err := localMachineIdentity()
	if err != nil {
		t.Fatal(err)
	}
	root, err := comparableCheckout(req.Cwd)
	if err != nil {
		t.Fatal(err)
	}
	namespace := filepath.Join(filepath.Dir(req.Cwd), "coordination")
	if err = os.Mkdir(namespace, 0700); err != nil {
		t.Fatal(err)
	}
	assignment := assignmentKey(task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","checkout":%q,"namespace":%q,"host":%q}`, assignment, root, namespace, machine)
	if _, err = h.store.SaveSelection(context.Background(), "work", task.ID, store.Selection{
		Role: "worker", State: "completed", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-owned", ReservationState: admission.Reserved, Coordination: namespace,
		AdmissionAttempt: attempt, Text: "publication overlap selection",
	}); err != nil {
		t.Fatal(err)
	}
	row, err := json.Marshal([]map[string]any{{
		"address": "t3", "name": "sum-launch-overlap", "host": machine, "state": "live",
		"labels": map[string]string{"sum_task": strconv.FormatInt(task.ID, 10), "sum_attempt": "1"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	installHCListOutput(t, string(row))

	release := make(chan struct{})
	var releaseOnce sync.Once
	releasePublication := func() { releaseOnce.Do(func() { close(release) }) }
	defer releasePublication()
	routes := &reservationRaceRoutes{
		state: admission.Reserved, task: task, assignment: assignment, checkout: root,
		gate: release, blocked: make(chan struct{}),
	}
	h.SetRoutes(routes)

	launchResults := make(chan error, 1)
	go func() {
		_, err := h.launchWorker(context.Background(), req, 1700000000000, "")
		launchResults <- err
	}()
	select {
	case <-routes.blocked:
	case <-time.After(2 * time.Second):
		t.Fatal("launch did not reach post-record publication")
	}

	locked, inspectErr := h.store.InspectTask(context.Background(), "work", task.ID, 1700000000000)
	if inspectErr != nil {
		t.Fatal(inspectErr)
	}
	if len(locked.Intents) != 1 {
		t.Fatalf("launch did not create exactly one intent before publication overlap: %+v", locked.Intents)
	}
	intentID := locked.Intents[0].ID

	reconcileResults := make(chan error, 1)
	go func() {
		_, err := h.reconcileWorker(context.Background(), req, 1700000000000)
		reconcileResults <- err
	}()
	waitForPublicationCondition(t, 2*time.Second, func() bool {
		return publicationLockRefs(h, intentID) == 2
	}, "reconciler did not contend for the launch publication lock")
	releasePublication()

	launchErr := receivePublicationResult(t, launchResults, "overlapping launch")
	reconcileErr := receivePublicationResult(t, reconcileResults, "overlapping reconcile")
	if launchErr != nil && reconcileErr != nil {
		t.Fatalf("both publication paths failed: launch=%v reconcile=%v", launchErr, reconcileErr)
	}
	for label, pathErr := range map[string]error{"launch": launchErr, "reconcile": reconcileErr} {
		if pathErr != nil && strings.Contains(pathErr.Error(), "verified containment") {
			t.Fatalf("%s publication conflict was reported as containment uncertainty: %v", label, pathErr)
		}
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task.ID, 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Writer == nil || !seen.Writer.Claimed || seen.Writer.Address != "t3" {
		t.Fatalf("overlapping publication did not publish the winning writer: %+v launch=%v reconcile=%v", seen.Writer, launchErr, reconcileErr)
	}
	if len(seen.Intents) != 1 || seen.Intents[0].Outcome != "started" {
		t.Fatalf("overlapping publication left intent state %+v launch=%v reconcile=%v", seen.Intents, launchErr, reconcileErr)
	}
	if got := core.methodCount("terminal.kill"); got != 0 {
		t.Fatalf("overlapping publication killed the winning terminal: terminal.kill count=%d launch=%v reconcile=%v", got, launchErr, reconcileErr)
	}
}

func TestPublishedWriterPostPublicationValidationFailureStillContainsTerminal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*testing.T, *readbackAuthorityFixture)
		want   string
	}{
		{name: "readback mismatch", mutate: func(_ *testing.T, fixture *readbackAuthorityFixture) {
			fixture.core.observedArgv = []string{"unapproved-worker"}
		}, want: "launch refused: HC readback does not match the verified launch"},
		{name: "grant revoked", mutate: func(t *testing.T, fixture *readbackAuthorityFixture) {
			writeAuthorityGrantPolicy(t, fixture.policy, "grant-1", "other-account")
		}, want: "launch refused: the current grant is not usable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newReadbackAuthorityFixture(t)
			installLiveTerminalList(t, fixture.task, fixture.intent, "t1", "mock-host")
			seen, err := publishReadbackAuthority(t, fixture)
			if err != nil {
				t.Fatalf("initial publication failed: %v", err)
			}
			if seen.Writer == nil || !seen.Writer.Claimed || seen.Writer.Address != "t1" || seen.Writer.IntentID != fixture.intent.ID {
				t.Fatalf("writer was not published before post-publication validation: %+v", seen.Writer)
			}
			tc.mutate(t, &fixture)
			_, err = fixture.host.reconcileWorker(context.Background(), fixture.request, 1700000000000)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("post-publication validation error=%v want substring %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "verified containment failed") || strings.Contains(err.Error(), "verified containment was unavailable") {
				t.Fatalf("successful post-publication containment was reported as uncertain: %v", err)
			}
			if got := fixture.core.methodCount("terminal.kill"); got != 1 {
				t.Fatalf("published but invalid writer terminal.kill count = %d", got)
			}
		})
	}
}

func TestPublicationConflictOwnershipBoundaries(t *testing.T) {
	t.Run("confirmed winner is non destructive", func(t *testing.T) {
		fixture := newReadbackAuthorityFixture(t)
		seen, err := publishReadbackAuthority(t, fixture)
		if err != nil {
			t.Fatalf("initial publication failed: %v", err)
		}
		if seen.Writer == nil || !seen.Writer.Claimed {
			t.Fatalf("writer was not published: %+v", seen.Writer)
		}
		cause := errors.New("publication conflict")
		err = fixture.host.withPublicationConflictContainment(context.Background(), fixture.task, fixture.intent, "t1", cause)
		if err == nil || !strings.Contains(err.Error(), cause.Error()) {
			t.Fatalf("publication conflict cause was not preserved: %v", err)
		}
		if strings.Contains(err.Error(), "verified containment") {
			t.Fatalf("confirmed publication winner gained containment uncertainty: %v", err)
		}
		if got := fixture.core.methodCount("terminal.kill"); got != 0 {
			t.Fatalf("confirmed publication winner was killed: terminal.kill count=%d", got)
		}
	})

	t.Run("inconsistent claimed ownership is uncertain", func(t *testing.T) {
		fixture := newReadbackAuthorityFixture(t)
		seen, err := publishReadbackAuthority(t, fixture)
		if err != nil {
			t.Fatalf("initial publication failed: %v", err)
		}
		if seen.Writer == nil || !seen.Writer.Claimed {
			t.Fatalf("writer was not published: %+v", seen.Writer)
		}
		hostDBExec(t, fixture.host, `UPDATE work_intents SET state='ambiguous' WHERE id=?`, fixture.intent.ID)
		cause := errors.New("publication conflict")
		err = fixture.host.withPublicationConflictContainment(context.Background(), fixture.task, fixture.intent, "t1", cause)
		if err == nil || !strings.Contains(err.Error(), cause.Error()) || !strings.Contains(err.Error(), "verified containment was unavailable") {
			t.Fatalf("inconsistent publication ownership error: %v", err)
		}
		if got := fixture.core.methodCount("terminal.kill"); got != 0 {
			t.Fatalf("uncertain publication ownership was killed: terminal.kill count=%d", got)
		}
	})

	t.Run("unclaimed started outcome is uncertain", func(t *testing.T) {
		fixture := newReadbackAuthorityFixture(t)
		seen, err := publishReadbackAuthority(t, fixture)
		if err != nil {
			t.Fatalf("initial publication failed: %v", err)
		}
		if seen.Writer == nil || !seen.Writer.Claimed {
			t.Fatalf("writer was not published: %+v", seen.Writer)
		}
		hostDBExec(t, fixture.host, `UPDATE work_writers SET claimed=0 WHERE task_id=?`, fixture.task.ID)
		cause := errors.New("publication conflict")
		err = fixture.host.withPublicationConflictContainment(context.Background(), fixture.task, fixture.intent, "t1", cause)
		if err == nil || !strings.Contains(err.Error(), cause.Error()) || !strings.Contains(err.Error(), "verified containment was unavailable") {
			t.Fatalf("unclaimed started ownership error: %v", err)
		}
		if got := fixture.core.methodCount("terminal.kill"); got != 0 {
			t.Fatalf("unclaimed started ownership was killed: terminal.kill count=%d", got)
		}
	})

	t.Run("divergent intent and writer addresses are uncertain", func(t *testing.T) {
		fixture := newReadbackAuthorityFixture(t)
		seen, err := publishReadbackAuthority(t, fixture)
		if err != nil {
			t.Fatalf("initial publication failed: %v", err)
		}
		if seen.Writer == nil || !seen.Writer.Claimed {
			t.Fatalf("writer was not published: %+v", seen.Writer)
		}
		hostDBExec(t, fixture.host, `UPDATE work_intents SET hc_address='t-divergent' WHERE id=?`, fixture.intent.ID)
		cause := errors.New("publication conflict")
		err = fixture.host.withPublicationConflictContainment(context.Background(), fixture.task, fixture.intent, "t1", cause)
		if err == nil || !strings.Contains(err.Error(), cause.Error()) || !strings.Contains(err.Error(), "verified containment was unavailable") {
			t.Fatalf("divergent intent/writer ownership was not explicit uncertainty: %v", err)
		}
		if got := fixture.core.methodCount("terminal.kill"); got != 0 {
			t.Fatalf("divergent ownership was killed: terminal.kill count=%d", got)
		}
	})

	t.Run("empty containment address is explicit uncertainty", func(t *testing.T) {
		fixture := newReadbackAuthorityFixture(t)
		cause := errors.New("started worker rejected")
		err := fixture.host.withStartedContainment(context.Background(), fixture.task, fixture.intent, "", cause)
		if err == nil || !strings.Contains(err.Error(), cause.Error()) || !strings.Contains(err.Error(), "verified containment was unavailable") {
			t.Fatalf("empty containment address error: %v", err)
		}
		if got := fixture.core.methodCount("terminal.kill"); got != 0 {
			t.Fatalf("empty containment address was killed: terminal.kill count=%d", got)
		}
	})

	t.Run("empty generated intent name is explicit uncertainty", func(t *testing.T) {
		fixture := newReadbackAuthorityFixture(t)
		intent := fixture.intent
		intent.Name = ""
		cause := errors.New("started worker rejected")
		err := fixture.host.withStartedContainment(context.Background(), fixture.task, intent, "t1", cause)
		if err == nil || !strings.Contains(err.Error(), cause.Error()) || !strings.Contains(err.Error(), "verified containment was unavailable") {
			t.Fatalf("empty generated intent name error: %v", err)
		}
		if got := fixture.core.methodCount("terminal.kill"); got != 0 {
			t.Fatalf("empty generated intent name was killed: terminal.kill count=%d", got)
		}
	})

	t.Run("ownership lookup failure is uncertain", func(t *testing.T) {
		fixture := newReadbackAuthorityFixture(t)
		if err := fixture.host.store.Close(); err != nil {
			t.Fatal(err)
		}
		cause := errors.New("publication conflict")
		err := fixture.host.withPublicationConflictContainment(context.Background(), fixture.task, fixture.intent, "t1", cause)
		if err == nil || !strings.Contains(err.Error(), cause.Error()) || !strings.Contains(err.Error(), "verified containment was unavailable") {
			t.Fatalf("ownership lookup failure error: %v", err)
		}
		if got := fixture.core.methodCount("terminal.kill"); got != 0 {
			t.Fatalf("ownership lookup failure was killed: terminal.kill count=%d", got)
		}
	})
}
