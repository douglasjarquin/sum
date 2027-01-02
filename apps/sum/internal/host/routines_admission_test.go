package host

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	routineexec "github.com/douglasjarquin/sum/apps/sum/internal/routines"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type synthesisAdmissionReceipt struct {
	ID               string   `json:"reservation_id"`
	TaskID           string   `json:"task_id"`
	Assignment       string   `json:"assignment_id"`
	Role             string   `json:"role"`
	Template         string   `json:"template"`
	Checkout         string   `json:"checkout"`
	State            string   `json:"state"`
	PolicyRevision   string   `json:"policy_revision"`
	TemplateRevision string   `json:"template_revision"`
	PoolKeys         []string `json:"pool_keys"`
	DispatchClaim    string   `json:"dispatch_claim"`
	PolicyGoverned   bool     `json:"policy_governed"`
	PolicySource     string   `json:"policy_source"`
}

type synthesisAdmissionRoutes struct {
	mu                   sync.Mutex
	next                 int
	receipts             map[string]*synthesisAdmissionReceipt
	quotaExhausted       bool
	uncertainReserveOnce bool
	reserveCalls         int
	releaseCalls         int
	operations           []string
}

func newSynthesisAdmissionRoutes() *synthesisAdmissionRoutes {
	return &synthesisAdmissionRoutes{receipts: map[string]*synthesisAdmissionReceipt{}}
}

func synthesisAdmissionArg(args []string, name string) string {
	for index := 0; index+1 < len(args); index++ {
		if args[index] == name {
			return args[index+1]
		}
	}
	return ""
}

func qualifiedAdmissionRefusal(diagnostic string) route.Envelope {
	code := 2
	return route.Envelope{Schema: route.InvocationSchema, State: "failed", ExitCode: &code, Diagnostics: []string{diagnostic}}
}

func synthesisExecutionIdentity() engine.ExecutionIdentity {
	return engine.ExecutionIdentity{Provider: "grok", Account: "opaque:test-account", Model: "grok-4.7", Route: "included-allowance", Template: "grok-4-7-high-worker"}
}

func synthesisDecisionEnvelope() route.Envelope {
	envelope := decisionEnvelope("policy", "grok-4-7-high-worker", "")
	var body map[string]any
	if err := json.Unmarshal(envelope.Output, &body); err != nil {
		panic(err)
	}
	body["launch"] = map[string]any{"harness": "grok", "executable": "grok", "command_argv": []string{"grok", "--model", "grok-4.7"}, "host": "local"}
	candidates, ok := body["candidates"].([]any)
	if !ok || len(candidates) == 0 {
		panic("decision candidates missing")
	}
	selected, ok := candidates[0].(map[string]any)
	if !ok {
		panic("selected decision candidate missing")
	}
	selected["allowance"] = map[string]any{"provider": "grok", "status": "fresh", "value": "available", "account_binding": "verified", "account_identity": "opaque:test-account", "source_context": "test-source", "applicability": "exact"}
	encoded, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	envelope.Output = encoded
	return envelope
}

type synthesisTestBackend struct {
	scriptedBackend
	identity engine.ExecutionIdentity
}

func (b synthesisTestBackend) BackendExecutionIdentity() engine.ExecutionIdentity {
	return b.identity
}

func admittedSynthesisBackend(backend scriptedBackend) synthesisTestBackend {
	return synthesisTestBackend{scriptedBackend: backend, identity: synthesisExecutionIdentity()}
}

func quotaExhaustedDecisionEnvelope() route.Envelope {
	body := map[string]any{
		"schema": "sum-route-decision-v1", "outcome": "no-eligible", "source": "policy",
		"reasons": []string{"no eligible candidate"},
		"candidates": []any{
			map[string]any{"template": "grok-4-7-high-worker", "eligible": false, "reasons": []string{"quota-exhausted"}, "spend": map[string]any{"route": "included-allowance", "paid_authorization": "standing", "saved_reset_authorization": "denied"}},
		},
	}
	encoded, _ := json.Marshal(body)
	return route.Envelope{Schema: route.InvocationSchema, State: "completed", Output: encoded}
}

func (r *synthesisAdmissionRoutes) hold(taskKey, assignment, checkout, state string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.next++
	id := fmt.Sprintf("rsv-external-%d", r.next)
	r.receipts[id] = &synthesisAdmissionReceipt{ID: id, TaskID: taskKey, Assignment: assignment, Role: "worker", Template: "grok-4-7-high-worker", Checkout: checkout, State: state, PolicyRevision: "policy-7c1e", TemplateRevision: "template-7c1e", PoolKeys: []string{}}
}

func (r *synthesisAdmissionRoutes) releaseExternal() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, receipt := range r.receipts {
		if strings.HasPrefix(receipt.ID, "rsv-external-") && (receipt.State == admission.Reserved || receipt.State == admission.Active || receipt.State == admission.Uncertain) {
			receipt.State = admission.Released
		}
	}
}

func (r *synthesisAdmissionRoutes) liveCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := 0
	for _, receipt := range r.receipts {
		if receipt.State == admission.Reserved || receipt.State == admission.Active || receipt.State == admission.Uncertain {
			count++
		}
	}
	return count
}

func (r *synthesisAdmissionRoutes) counts() (reserve, release int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reserveCalls, r.releaseCalls
}

func (r *synthesisAdmissionRoutes) Invoke(_ context.Context, _, _ string, _ time.Duration, args []string) (route.Envelope, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(args) == 0 {
		return route.Envelope{Schema: route.InvocationSchema, State: "failed", Diagnostics: []string{"missing admission command"}}, nil
	}
	r.operations = append(r.operations, strings.Join(args, " "))
	switch args[0] {
	case "select":
		if r.quotaExhausted {
			return quotaExhaustedDecisionEnvelope(), nil
		}
		return synthesisDecisionEnvelope(), nil
	case "reservations":
		reservationID := synthesisAdmissionArg(args, "--reservation-id")
		assignment := synthesisAdmissionArg(args, "--assignment-id")
		rows := make([]synthesisAdmissionReceipt, 0, len(r.receipts))
		for _, receipt := range r.receipts {
			if reservationID != "" && receipt.ID != reservationID {
				continue
			}
			if assignment != "" && receipt.Assignment != assignment {
				continue
			}
			rows = append(rows, *receipt)
		}
		encoded, err := json.Marshal(rows)
		if err != nil {
			return route.Envelope{}, err
		}
		return completedEnvelope(string(encoded)), nil
	case "reserve":
		r.reserveCalls++
		live := 0
		for _, receipt := range r.receipts {
			if receipt.State == admission.Reserved || receipt.State == admission.Active || receipt.State == admission.Uncertain {
				live++
			}
		}
		limit := 0
		if raw := synthesisAdmissionArg(args, "--total-limit"); raw != "" {
			limit, _ = strconv.Atoi(raw)
		}
		if raw := synthesisAdmissionArg(args, "--template-limit"); limit == 0 && raw != "" {
			limit, _ = strconv.Atoi(raw)
		}
		if limit > 0 && live >= limit {
			return qualifiedAdmissionRefusal("total-limit-full"), nil
		}
		r.next++
		id := fmt.Sprintf("rsv-synthesis-%d", r.next)
		receipt := &synthesisAdmissionReceipt{ID: id, TaskID: synthesisAdmissionArg(args, "--task-id"), Assignment: synthesisAdmissionArg(args, "--assignment-id"), Role: synthesisAdmissionArg(args, "--role"), Template: synthesisAdmissionArg(args, "--template"), Checkout: synthesisAdmissionArg(args, "--checkout"), State: admission.Reserved, PolicyRevision: synthesisAdmissionArg(args, "--policy-revision"), TemplateRevision: synthesisAdmissionArg(args, "--template-revision"), PoolKeys: []string{}}
		r.receipts[id] = receipt
		if r.uncertainReserveOnce {
			r.uncertainReserveOnce = false
			return route.Envelope{Schema: route.InvocationSchema, State: "uncertain", Diagnostics: []string{"reservation-effect-uncertain-reconcile-required"}}, nil
		}
		encoded, err := json.Marshal(receipt)
		if err != nil {
			return route.Envelope{}, err
		}
		return completedEnvelope(string(encoded)), nil
	case "reconcile":
		id := synthesisAdmissionArg(args, "--reservation-id")
		receipt := r.receipts[id]
		if receipt == nil {
			return qualifiedAdmissionRefusal("reservation-identity-mismatch"), nil
		}
		for _, pair := range [][2]string{{"--expect-assignment-id", receipt.Assignment}, {"--expect-role", receipt.Role}, {"--expect-template", receipt.Template}, {"--expect-task-id", receipt.TaskID}} {
			if expected := synthesisAdmissionArg(args, pair[0]); expected != "" && expected != pair[1] {
				return qualifiedAdmissionRefusal("reservation-identity-mismatch"), nil
			}
		}
		evidence := synthesisAdmissionArg(args, "--evidence")
		claim := synthesisAdmissionArg(args, "--expect-dispatch-id")
		switch evidence {
		case "uncertain":
			if receipt.State == admission.Uncertain && receipt.DispatchClaim == claim && claim != "" {
				break
			}
			if receipt.State != admission.Reserved || claim == "" {
				return qualifiedAdmissionRefusal("reservation-not-releasable"), nil
			}
			receipt.DispatchClaim = claim
			receipt.State = admission.Uncertain
		case "live", "settled", "failed":
			if evidence == "settled" || evidence == "failed" {
				r.releaseCalls++
			}
			if receipt.DispatchClaim != claim || claim == "" {
				return qualifiedAdmissionRefusal("reservation-identity-mismatch"), nil
			}
			switch evidence {
			case "live":
				receipt.State = admission.Active
			case "settled":
				receipt.State = admission.Settled
			case "failed":
				receipt.State = admission.Failed
			}
		default:
			return qualifiedAdmissionRefusal("unknown reconciliation evidence"), nil
		}
		encoded, err := json.Marshal(receipt)
		if err != nil {
			return route.Envelope{}, err
		}
		return completedEnvelope(string(encoded)), nil
	case "commit":
		id := synthesisAdmissionArg(args, "--reservation-id")
		receipt := r.receipts[id]
		if receipt == nil || (receipt.State != admission.Reserved && receipt.State != admission.Uncertain) {
			return qualifiedAdmissionRefusal("reservation-not-committable"), nil
		}
		if claim := synthesisAdmissionArg(args, "--expect-dispatch-id"); claim != receipt.DispatchClaim {
			return qualifiedAdmissionRefusal("reservation-identity-mismatch"), nil
		}
		if revision := synthesisAdmissionArg(args, "--policy-revision"); revision != receipt.PolicyRevision {
			return qualifiedAdmissionRefusal("policy-revision-changed"), nil
		}
		if revision := synthesisAdmissionArg(args, "--template-revision"); revision != receipt.TemplateRevision {
			return qualifiedAdmissionRefusal("template-revision-changed"), nil
		}
		receipt.State = admission.Active
		encoded, err := json.Marshal(receipt)
		if err != nil {
			return route.Envelope{}, err
		}
		return completedEnvelope(string(encoded)), nil
	case "release":
		r.releaseCalls++
		id := synthesisAdmissionArg(args, "--reservation-id")
		receipt := r.receipts[id]
		if receipt == nil {
			return qualifiedAdmissionRefusal("reservation-not-releasable"), nil
		}
		receipt.State = admission.Released
		encoded, err := json.Marshal(receipt)
		if err != nil {
			return route.Envelope{}, err
		}
		return completedEnvelope(string(encoded)), nil
	default:
		return route.Envelope{Schema: route.InvocationSchema, State: "failed", Diagnostics: []string{"unsupported admission command " + args[0]}}, nil
	}
}

func writeRoutineSynthesisPolicy(t *testing.T, maxConcurrent int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "routine-admission-policy.json")
	body := fmt.Sprintf(`{"templates":{"grok-4-7-high-worker":{"max_concurrent":%d}},"roles":{"worker":{"preference":["grok-4-7-high-worker"],"fallback":"none","unknown_quota":"allow","quota":"ignore"}}}`, maxConcurrent)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func synthesisOnlyRoutineSpec(checkout, policy, coordination string) *store.RoutineSpec {
	return &store.RoutineSpec{
		Name:                 "synthesis-admission-test",
		ScheduleKind:         store.RoutineScheduleOnce,
		Schedule:             store.RoutineScheduleSpec{Timezone: "UTC", Weekdays: []string{}, OnceAt: time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC).UnixMilli()},
		OriginatingAuthority: "thread:routine-admission-test",
		CreatedBy:            "owner",
		Cwd:                  checkout,
		SourceProject:        "owner/repo",
		Prompt:               "Synthesize the operations brief.",
		Steps:                []store.RoutineStepSpec{{StepID: "synthesize", Kind: store.RoutineStepEngineSynthesize, Template: "Return a concise deterministic brief"}},
		PermittedConnections: []store.RoutineConnectionBinding{},
		SpendPolicy:          store.RoutineSpendPolicy{Route: "included-allowance", PaidFallback: "denied", MaxEngineSteps: 1, MaxOutputBytes: 4096, AdmissionRole: "worker", AdmissionPolicyPath: policy, AdmissionCoordination: coordination},
	}
}

func runSynthesisRoutine(t *testing.T, socket string, spec *store.RoutineSpec, suffix string) store.RoutineOccurrence {
	t.Helper()
	routine, revision := createHostRoutine(t, socket, spec, "routine-create-"+suffix)
	enableHostRoutine(t, socket, routine, revision.Revision)
	run, err := protocol.Call(context.Background(), socket, protocol.Request{Version: protocol.Version, Command: "routine-run", Space: "work", RoutineID: routine.RoutineID, RequestID: "routine-manual-" + suffix})
	if err != nil || run.RoutineOccurrence == nil {
		t.Fatalf("routine run: %+v %v", run, err)
	}
	return *run.RoutineOccurrence
}

func countingSynthesisBackend(calls *atomic.Int32) synthesisTestBackend {
	return admittedSynthesisBackend(scriptedBackend{run: func(_ context.Context, _ engine.Attempt, emit func(engine.Event) (string, error)) (engine.Outcome, error) {
		calls.Add(1)
		if _, err := emit(engine.Event{Kind: "delta", Text: "admitted synthesis"}); err != nil {
			return engine.Outcome{}, err
		}
		return engine.Outcome{Status: "completed"}, nil
	}})
}

func TestRoutineSynthesisWaitsBehindWorkerAdmissionAcrossRestartAndReleases(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	clock := &routineTestClock{now: time.Date(2026, 1, 5, 8, 59, 0, 0, time.UTC)}
	h, done := startTestHostWithClock(t, dir, clock.Now)
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	routes := newSynthesisAdmissionRoutes()
	h.SetRoutes(routes)
	var backendCalls atomic.Int32
	if err := h.ConfigureBackend(countingSynthesisBackend(&backendCalls)); err != nil {
		t.Fatal(err)
	}
	policy := writeRoutineSynthesisPolicy(t, 1)
	coordination := filepath.Join(t.TempDir(), "shared-admission")
	workerCheckout := t.TempDir()
	routineCheckout := t.TempDir()

	created, err := protocol.Call(ctx, socket, protocol.Request{Version: protocol.Version, Command: "create-task", Space: "work", RequestID: "admission-worker-create", Text: "hold shared capacity", Policy: "on-request"})
	if err != nil || created.Task == nil {
		t.Fatalf("create worker task: %+v %v", created, err)
	}
	started, err := protocol.Call(ctx, socket, protocol.Request{Version: protocol.Version, Command: "start-task", Space: "work", TaskID: created.Task.ID, RequestID: "admission-worker-start", ExpectedRevision: created.Task.Revision})
	if err != nil || started.Task == nil {
		t.Fatalf("start worker task: %+v %v", started, err)
	}
	selected, err := protocol.Call(ctx, socket, protocol.Request{Version: protocol.Version, Command: "select-worker", Space: "work", TaskID: created.Task.ID, Role: "worker", Cwd: workerCheckout, Checkout: workerCheckout, Repo: "owner/repo", PolicyPath: policy, Coordination: coordination, Operation: "implement"})
	if err != nil || selected.Task == nil || selected.Task.Selection == nil || selected.Task.Selection.Template == "" {
		t.Fatalf("select worker: %+v %v", selected, err)
	}
	admitted, err := protocol.Call(ctx, socket, protocol.Request{Version: protocol.Version, Command: "admit-worker", Space: "work", TaskID: created.Task.ID, Admission: "reserve", Cwd: workerCheckout, Checkout: workerCheckout, Repo: "owner/repo"})
	if err != nil || admitted.Task == nil || admitted.Task.Selection == nil || admitted.Task.Selection.ReservationState != admission.Reserved {
		t.Fatalf("reserve worker admission: %+v %v", admitted, err)
	}

	occurrence := runSynthesisRoutine(t, socket, synthesisOnlyRoutineSpec(routineCheckout, policy, coordination), "capacity")
	h.routineService.Wait()
	detail, err := h.store.InspectRoutineRun(ctx, occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunWaitingRecovery || detail.Run.RecoveryClass != store.RoutineRecoveryAdmissionWait || detail.Run.RetryAfterAt <= clock.Now().UnixMilli() || detail.Steps[0].State != store.RoutineStepPending {
		t.Fatalf("capacity wait was not durable and typed: %+v steps=%+v", detail.Run, detail.Steps)
	}
	if got := backendCalls.Load(); got != 0 {
		t.Fatalf("backend ran %d times while shared admission was full", got)
	}
	reserveCalls, releaseCalls := routes.counts()
	if reserveCalls != 1 || releaseCalls != 0 {
		t.Fatalf("worker reserve should be the only mutation while the shared template ceiling is full: reserve=%d release=%d", reserveCalls, releaseCalls)
	}
	retryAfter := detail.Run.RetryAfterAt
	stopTestHost(t, h, done)

	h2, done2 := startTestHostWithClock(t, dir, clock.Now)
	defer func() { stopTestHost(t, h2, done2) }()
	h2.SetRoutes(routes)
	if err = h2.ConfigureBackend(countingSynthesisBackend(&backendCalls)); err != nil {
		t.Fatal(err)
	}
	detail, err = h2.store.InspectRoutineRun(ctx, occurrence.RunID)
	if err != nil || detail.Run.State != store.RoutineRunWaitingRecovery || detail.Run.RecoveryClass != store.RoutineRecoveryAdmissionWait || detail.Run.RetryAfterAt != retryAfter {
		t.Fatalf("admission wait did not survive restart: %+v err=%v", detail.Run, err)
	}
	released, err := protocol.Call(ctx, socket, protocol.Request{Version: protocol.Version, Command: "admit-worker", Space: "work", TaskID: created.Task.ID, Admission: "release", Cwd: workerCheckout, Checkout: workerCheckout, Repo: "owner/repo"})
	if err != nil || released.Task == nil || released.Task.Selection == nil || released.Task.Selection.ReservationState != admission.Released {
		t.Fatalf("release worker admission: %+v %v", released, err)
	}
	clock.Set(time.UnixMilli(retryAfter).Add(time.Millisecond))
	if err = h2.TickRoutines(ctx); err != nil {
		t.Fatal(err)
	}
	h2.routineService.Wait()
	detail, err = h2.store.InspectRoutineRun(ctx, occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunCompleted || detail.Steps[0].State != store.RoutineStepCompleted {
		t.Fatalf("released capacity did not resume synthesis exactly once: %+v steps=%+v", detail.Run, detail.Steps)
	}
	if got := backendCalls.Load(); got != 1 {
		t.Fatalf("backend calls after capacity release=%d, want 1", got)
	}
	reserveCalls, releaseCalls = routes.counts()
	if reserveCalls != 2 || releaseCalls != 2 || routes.liveCount() != 0 {
		t.Fatalf("shared admission lifecycle mismatch: reserve=%d release=%d live=%d", reserveCalls, releaseCalls, routes.liveCount())
	}
}

func TestRoutineSynthesisQuotaWaitInvokesNoBackendUntilQuotaReturns(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	clock := &routineTestClock{now: time.Date(2026, 1, 5, 8, 59, 0, 0, time.UTC)}
	h, done := startTestHostWithClock(t, dir, clock.Now)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	routes := newSynthesisAdmissionRoutes()
	routes.quotaExhausted = true
	h.SetRoutes(routes)
	var backendCalls atomic.Int32
	if err := h.ConfigureBackend(countingSynthesisBackend(&backendCalls)); err != nil {
		t.Fatal(err)
	}
	policy := writeRoutineSynthesisPolicy(t, 1)
	coordination := filepath.Join(t.TempDir(), "shared-admission")
	occurrence := runSynthesisRoutine(t, socket, synthesisOnlyRoutineSpec(t.TempDir(), policy, coordination), "quota")
	h.routineService.Wait()
	detail, err := h.store.InspectRoutineRun(ctx, occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunWaitingRecovery || detail.Run.RecoveryClass != store.RoutineRecoveryQuotaWait || detail.Steps[0].State != store.RoutineStepPending {
		t.Fatalf("quota wait was not durable and typed: %+v steps=%+v", detail.Run, detail.Steps)
	}
	reserveCalls, releaseCalls := routes.counts()
	if reserveCalls != 0 || releaseCalls != 0 || backendCalls.Load() != 0 {
		t.Fatalf("exhausted quota reached reservation or backend: reserve=%d release=%d backend=%d", reserveCalls, releaseCalls, backendCalls.Load())
	}
	routes.mu.Lock()
	routes.quotaExhausted = false
	routes.mu.Unlock()
	clock.Set(time.UnixMilli(detail.Run.RetryAfterAt).Add(time.Millisecond))
	if err = h.TickRoutines(ctx); err != nil {
		t.Fatal(err)
	}
	h.routineService.Wait()
	detail, err = h.store.InspectRoutineRun(ctx, occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunCompleted || detail.Steps[0].State != store.RoutineStepCompleted {
		t.Fatalf("restored quota did not resume synthesis: %+v steps=%+v", detail.Run, detail.Steps)
	}
	reserveCalls, releaseCalls = routes.counts()
	if reserveCalls != 1 || releaseCalls != 1 || backendCalls.Load() != 1 || routes.liveCount() != 0 {
		t.Fatalf("quota recovery admission lifecycle mismatch: reserve=%d release=%d backend=%d live=%d", reserveCalls, releaseCalls, backendCalls.Load(), routes.liveCount())
	}
}

func TestRoutineSynthesisReserveUncertaintyRecoversWithoutDuplicateDispatchAcrossRestart(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	clock := &routineTestClock{now: time.Date(2026, 1, 5, 8, 59, 0, 0, time.UTC)}
	h, done := startTestHostWithClock(t, dir, clock.Now)
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	routes := newSynthesisAdmissionRoutes()
	routes.uncertainReserveOnce = true
	h.SetRoutes(routes)
	var backendCalls atomic.Int32
	if err := h.ConfigureBackend(countingSynthesisBackend(&backendCalls)); err != nil {
		t.Fatal(err)
	}
	policy := writeRoutineSynthesisPolicy(t, 1)
	coordination := filepath.Join(t.TempDir(), "shared-admission")
	occurrence := runSynthesisRoutine(t, socket, synthesisOnlyRoutineSpec(t.TempDir(), policy, coordination), "uncertain-reserve")
	h.routineService.Wait()
	detail, err := h.store.InspectRoutineRun(ctx, occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunWaitingRecovery || detail.Run.RecoveryClass != store.RoutineRecoveryAdmissionWait || detail.Steps[0].State != store.RoutineStepPending {
		t.Fatalf("uncertain reserve was not held as a typed pending step: %+v steps=%+v", detail.Run, detail.Steps)
	}
	if backendCalls.Load() != 0 {
		t.Fatalf("backend ran before reservation evidence was certain")
	}
	retryAfter := detail.Run.RetryAfterAt
	stopTestHost(t, h, done)

	h2, done2 := startTestHostWithClock(t, dir, clock.Now)
	defer func() { stopTestHost(t, h2, done2) }()
	h2.SetRoutes(routes)
	if err = h2.ConfigureBackend(countingSynthesisBackend(&backendCalls)); err != nil {
		t.Fatal(err)
	}
	clock.Set(time.UnixMilli(retryAfter).Add(time.Millisecond))
	if err = h2.TickRoutines(ctx); err != nil {
		t.Fatal(err)
	}
	h2.routineService.Wait()
	detail, err = h2.store.InspectRoutineRun(ctx, occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunCompleted || detail.Steps[0].State != store.RoutineStepCompleted {
		t.Fatalf("recovered reservation did not complete synthesis: %+v steps=%+v", detail.Run, detail.Steps)
	}
	reserveCalls, releaseCalls := routes.counts()
	if reserveCalls != 1 || releaseCalls != 1 || backendCalls.Load() != 1 || routes.liveCount() != 0 {
		t.Fatalf("uncertain reserve was duplicated or leaked: reserve=%d release=%d backend=%d live=%d", reserveCalls, releaseCalls, backendCalls.Load(), routes.liveCount())
	}
}

func TestRoutineSynthesisBackendErrorStillReleasesAdmission(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	clock := &routineTestClock{now: time.Date(2026, 1, 5, 8, 59, 0, 0, time.UTC)}
	h, done := startTestHostWithClock(t, dir, clock.Now)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	routes := newSynthesisAdmissionRoutes()
	h.SetRoutes(routes)
	var backendCalls atomic.Int32
	backend := scriptedBackend{run: func(_ context.Context, _ engine.Attempt, _ func(engine.Event) (string, error)) (engine.Outcome, error) {
		backendCalls.Add(1)
		return engine.Outcome{}, errors.New("synthesis backend failed")
	}}
	if err := h.ConfigureBackend(admittedSynthesisBackend(backend)); err != nil {
		t.Fatal(err)
	}
	policy := writeRoutineSynthesisPolicy(t, 1)
	coordination := filepath.Join(t.TempDir(), "shared-admission")
	occurrence := runSynthesisRoutine(t, socket, synthesisOnlyRoutineSpec(t.TempDir(), policy, coordination), "backend-error")
	h.routineService.Wait()
	detail, err := h.store.InspectRoutineRun(ctx, occurrence.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunFailed || !strings.Contains(detail.Steps[0].ErrorText, "synthesis backend failed") {
		t.Fatalf("backend failure did not fail the journaled step: %+v steps=%+v", detail.Run, detail.Steps)
	}
	reserveCalls, releaseCalls := routes.counts()
	if reserveCalls != 1 || releaseCalls != 1 || backendCalls.Load() != 1 || routes.liveCount() != 0 {
		t.Fatalf("backend error did not release admission: reserve=%d release=%d backend=%d live=%d", reserveCalls, releaseCalls, backendCalls.Load(), routes.liveCount())
	}
}

func TestRoutineSynthesisPanicStillAttemptsAdmissionRelease(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	ctx := context.Background()
	routes := newSynthesisAdmissionRoutes()
	h.SetRoutes(routes)
	if err := h.ConfigureBackend(admittedSynthesisBackend(scriptedBackend{run: func(context.Context, engine.Attempt, func(engine.Event) (string, error)) (engine.Outcome, error) {
		panic("synthesis backend panic")
	}})); err != nil {
		t.Fatal(err)
	}
	policy := writeRoutineSynthesisPolicy(t, 1)
	coordination := filepath.Join(t.TempDir(), "shared-admission")
	checkout := t.TempDir()
	task, err := h.store.CreateTask(ctx, "work", "panic-admission-task", "panic admission cleanup", "on-request", 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	request := routineexec.SynthesisRequest{RunID: 1, StepIndex: 0, RoutineID: "rt-panic", Space: "work", TaskID: task.ID, StepID: "synthesize", Prompt: "panic", MaxOutputBytes: 4096, Checkout: checkout, Project: "owner/repo", SpendPolicy: store.RoutineSpendPolicy{Route: "included-allowance", PaidFallback: "denied", MaxEngineSteps: 1, MaxOutputBytes: 4096, AdmissionRole: "worker", AdmissionPolicyPath: policy, AdmissionCoordination: coordination}}
	func() {
		defer func() {
			if recovered := recover(); recovered == nil {
				t.Errorf("synthesis backend panic did not propagate")
			}
		}()
		_, _ = hostRoutineSynthesizer{host: h}.Synthesize(ctx, request)
	}()
	reserveCalls, releaseCalls := routes.counts()
	if reserveCalls != 1 || releaseCalls != 1 || routes.liveCount() != 0 {
		t.Fatalf("panic did not attempt balanced admission cleanup: reserve=%d release=%d live=%d", reserveCalls, releaseCalls, routes.liveCount())
	}
}

func directSynthesisRequest(taskID int64, checkout, policy, coordination string) routineexec.SynthesisRequest {
	return routineexec.SynthesisRequest{RunID: 1, StepIndex: 0, RoutineID: "rt-direct", Space: "work", TaskID: taskID, StepID: "synthesize", Prompt: "synthesize", MaxOutputBytes: 4096, Checkout: checkout, Project: "owner/repo", SpendPolicy: store.RoutineSpendPolicy{Route: "included-allowance", PaidFallback: "denied", MaxEngineSteps: 1, MaxOutputBytes: 4096, AdmissionRole: "worker", AdmissionPolicyPath: policy, AdmissionCoordination: coordination}}
}

func TestRoutineSynthesisBackendIdentityMismatchFailsClosedAndReleases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(*engine.ExecutionIdentity)
	}{
		{name: "account", mutate: func(identity *engine.ExecutionIdentity) { identity.Account = "opaque:other-account" }},
		{name: "model", mutate: func(identity *engine.ExecutionIdentity) { identity.Model = "grok-other" }},
		{name: "route", mutate: func(identity *engine.ExecutionIdentity) { identity.Route = "paid" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := hostDir(t)
			h, done := startTestHost(t, dir)
			defer func() { stopTestHost(t, h, done) }()
			ctx := context.Background()
			routes := newSynthesisAdmissionRoutes()
			h.SetRoutes(routes)
			var backendCalls atomic.Int32
			backend := countingSynthesisBackend(&backendCalls)
			identity := backend.identity
			tc.mutate(&identity)
			backend.identity = identity
			if err := h.ConfigureBackend(backend); err != nil {
				t.Fatal(err)
			}
			policy := writeRoutineSynthesisPolicy(t, 1)
			coordination := filepath.Join(t.TempDir(), "shared-admission")
			task, err := h.store.CreateTask(ctx, "work", "identity-mismatch-task-"+tc.name, "identity mismatch", "on-request", 1700000000000)
			if err != nil {
				t.Fatal(err)
			}
			_, err = hostRoutineSynthesizer{host: h}.Synthesize(ctx, directSynthesisRequest(task.ID, t.TempDir(), policy, coordination))
			if err == nil || !strings.Contains(err.Error(), "execution identity") {
				t.Fatalf("mismatched backend was not fail-closed: %v", err)
			}
			reserveCalls, releaseCalls := routes.counts()
			if reserveCalls != 1 || releaseCalls != 1 || backendCalls.Load() != 0 || routes.liveCount() != 0 {
				t.Fatalf("identity mismatch lifecycle: reserve=%d release=%d backend=%d live=%d", reserveCalls, releaseCalls, backendCalls.Load(), routes.liveCount())
			}
		})
	}
}

func TestRoutineSynthesisPassesVerifiedExecutionIdentityToBackend(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	ctx := context.Background()
	routes := newSynthesisAdmissionRoutes()
	h.SetRoutes(routes)
	seen := make(chan engine.ExecutionIdentity, 1)
	backend := admittedSynthesisBackend(scriptedBackend{run: func(_ context.Context, attempt engine.Attempt, emit func(engine.Event) (string, error)) (engine.Outcome, error) {
		seen <- attempt.Execution
		if _, err := emit(engine.Event{Kind: "delta", Text: "admitted synthesis"}); err != nil {
			return engine.Outcome{}, err
		}
		return engine.Outcome{Status: "completed"}, nil
	}})
	if err := h.ConfigureBackend(backend); err != nil {
		t.Fatal(err)
	}
	policy := writeRoutineSynthesisPolicy(t, 1)
	coordination := filepath.Join(t.TempDir(), "shared-admission")
	task, err := h.store.CreateTask(ctx, "work", "identity-passing-task", "identity passing", "on-request", 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	text, err := hostRoutineSynthesizer{host: h}.Synthesize(ctx, directSynthesisRequest(task.ID, t.TempDir(), policy, coordination))
	if err != nil || text != "admitted synthesis" {
		t.Fatalf("synthesis: %q %v", text, err)
	}
	if got := <-seen; got != synthesisExecutionIdentity() {
		t.Fatalf("backend received execution %+v, want %+v", got, synthesisExecutionIdentity())
	}
	reserveCalls, releaseCalls := routes.counts()
	if reserveCalls != 1 || releaseCalls != 1 || routes.liveCount() != 0 {
		t.Fatalf("successful synthesis admission lifecycle: reserve=%d release=%d live=%d", reserveCalls, releaseCalls, routes.liveCount())
	}
}

func TestRoutineSynthesisStaleReceiptAfterRestartWaitsWithoutBackend(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	clock := &routineTestClock{now: time.Date(2026, 1, 5, 8, 59, 0, 0, time.UTC)}
	h, err := openWithClock(dir, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	routes := newSynthesisAdmissionRoutes()
	h.SetRoutes(routes)
	policy := writeRoutineSynthesisPolicy(t, 1)
	coordination := filepath.Join(t.TempDir(), "shared-admission")
	checkout := t.TempDir()
	spec := synthesisOnlyRoutineSpec(checkout, policy, coordination)
	routine, revision, err := h.store.CreateRoutine(ctx, "work", "routine-create-stale-receipt", *spec, clock.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if routine, err = h.store.EnableRoutine(ctx, "work", routine.RoutineID, revision.Revision, spec.Schedule.OnceAt, clock.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	planned, err := h.store.PlanManualOccurrence(ctx, "work", routine.RoutineID, "stale-manual", clock.Now().UnixMilli())
	if err != nil || !planned.Created {
		t.Fatalf("plan manual occurrence: %+v %v", planned, err)
	}
	run, admitted, err := h.store.AdmitRoutineOccurrence(ctx, planned.Occurrence.OccurrenceID, clock.Now().UnixMilli())
	if err != nil || !admitted || run.TaskID == 0 {
		t.Fatalf("admit manual occurrence: %+v admitted=%v %v", run, admitted, err)
	}
	request := directSynthesisRequest(run.TaskID, checkout, policy, coordination)
	request.RunID = run.RunID
	request.RoutineID = routine.RoutineID
	if _, err = (hostRoutineSynthesizer{host: h}).acquireRoutineSynthesisAdmission(ctx, request); err != nil {
		t.Fatalf("initial synthesis reservation: %v", err)
	}
	reserveCalls, releaseCalls := routes.counts()
	if reserveCalls != 1 || releaseCalls != 0 || routes.liveCount() != 1 {
		t.Fatalf("initial reservation lifecycle: reserve=%d release=%d live=%d", reserveCalls, releaseCalls, routes.liveCount())
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}

	routes.mu.Lock()
	routes.receipts = map[string]*synthesisAdmissionReceipt{}
	routes.quotaExhausted = true
	routes.mu.Unlock()
	h2, err := openWithClock(dir, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := h2.Close(); closeErr != nil {
			t.Errorf("close restarted host: %v", closeErr)
		}
	}()
	h2.SetRoutes(routes)
	var backendCalls atomic.Int32
	if err = h2.ConfigureBackend(countingSynthesisBackend(&backendCalls)); err != nil {
		t.Fatal(err)
	}
	if !h2.routineService.StartRun(run.RunID) {
		t.Fatal("recovered run did not start")
	}
	h2.routineService.Wait()
	detail, err := h2.store.InspectRoutineRun(ctx, run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.State != store.RoutineRunWaitingRecovery || detail.Run.RecoveryClass != store.RoutineRecoveryAdmissionWait || detail.Run.RetryAfterAt <= clock.Now().UnixMilli() || detail.Steps[0].State != store.RoutineStepPending {
		t.Fatalf("stale receipt was not held in durable admission recovery: %+v steps=%+v", detail.Run, detail.Steps)
	}
	reserveCalls, releaseCalls = routes.counts()
	if reserveCalls != 1 || releaseCalls != 0 || backendCalls.Load() != 0 {
		t.Fatalf("stale receipt reached backend or admission mutation: reserve=%d release=%d backend=%d", reserveCalls, releaseCalls, backendCalls.Load())
	}
}

// TestRoutineSynthesisCredentialReplacementFailsClosedBeforeInference configures
// a real Pi backend whose execution binding is tied to account A, replaces
// auth.json with account B's credential, and proves the admitted synthesis
// fails closed before the sidecar process is ever spawned, with the shared
// admission released exactly once.
func TestRoutineSynthesisCredentialReplacementFailsClosedBeforeInference(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	ctx := context.Background()
	routes := newSynthesisAdmissionRoutes()
	h.SetRoutes(routes)
	profile := t.TempDir()
	if err := os.Chmod(profile, 0700); err != nil {
		t.Fatal(err)
	}
	writeAuth := func(accountID string) {
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
		payloadBody, marshalErr := json.Marshal(map[string]any{"https://api.openai.com/auth": map[string]string{"chatgpt_account_id": accountID}})
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		access := header + "." + base64.RawURLEncoding.EncodeToString(payloadBody) + ".signature"
		body := `{"grok":{"type":"oauth","access":"` + access + `","refresh":"` + accountID + `-refresh","expires":1734500000000,"accountId":"` + accountID + `"}}`
		if err := os.WriteFile(filepath.Join(profile, "auth.json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeAuth("acct-bravo")
	marker := filepath.Join(t.TempDir(), "spawned")
	node := filepath.Join(t.TempDir(), "fake-node")
	if err := exectest.WriteFile(node, []byte("#!/bin/sh\ntouch \""+marker+"\"\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	identity := synthesisExecutionIdentity()
	backend := &engine.Pi{
		Node: node, Script: filepath.Join(profile, "sidecar.ts"), Profile: profile,
		Model: identity.Model, Provider: identity.Provider, Account: identity.Account, Route: identity.Route, Template: identity.Template,
		CredentialSHA256: engine.CredentialBindingSHA256("acct-alpha"),
	}
	if err := h.ConfigureBackend(backend); err != nil {
		t.Fatal(err)
	}
	policy := writeRoutineSynthesisPolicy(t, 1)
	coordination := filepath.Join(t.TempDir(), "shared-admission")
	task, err := h.store.CreateTask(ctx, "work", "credential-replacement-task", "credential replacement", "on-request", 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	_, err = hostRoutineSynthesizer{host: h}.Synthesize(ctx, directSynthesisRequest(task.ID, t.TempDir(), policy, coordination))
	if err == nil || !strings.Contains(err.Error(), "credential") {
		t.Fatalf("replaced credential was not fail-closed: %v", err)
	}
	if _, statErr := os.Lstat(marker); !os.IsNotExist(statErr) {
		t.Fatal("inference sidecar was spawned despite the replaced credential")
	}
	reserveCalls, releaseCalls := routes.counts()
	if reserveCalls != 1 || releaseCalls != 1 || routes.liveCount() != 0 {
		t.Fatalf("credential refusal did not release admission cleanly: reserve=%d release=%d live=%d", reserveCalls, releaseCalls, routes.liveCount())
	}
	// Positive control: restoring account A's credential satisfies the binding,
	// so dispatch proceeds to the spawned sidecar instead of refusing closed.
	writeAuth("acct-alpha")
	task2, err := h.store.CreateTask(ctx, "work", "credential-restored-task", "credential restored", "on-request", 1700000000001)
	if err != nil {
		t.Fatal(err)
	}
	restoredRequest := directSynthesisRequest(task2.ID, t.TempDir(), policy, coordination)
	restoredRequest.RunID = 2
	_, err = hostRoutineSynthesizer{host: h}.Synthesize(ctx, restoredRequest)
	if err != nil && strings.Contains(err.Error(), "credential") {
		t.Fatalf("matching credential was refused: %v", err)
	}
	if _, statErr := os.Lstat(marker); statErr != nil {
		t.Fatalf("matching credential did not reach the spawned sidecar: %v", statErr)
	}
}
