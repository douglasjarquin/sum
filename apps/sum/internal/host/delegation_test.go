package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type delegationRouteFake struct {
	mu         sync.Mutex
	receipt    *admission.Receipt
	operations []string
}

func delegationArg(args []string, name string) string {
	for i, arg := range args {
		if arg == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func (f *delegationRouteFake) receiptJSON() json.RawMessage {
	if f.receipt == nil {
		return json.RawMessage(`[]`)
	}
	row := map[string]any{
		"reservation_id": f.receipt.ID, "task_id": f.receipt.TaskKey, "assignment_id": f.receipt.Assignment,
		"role": f.receipt.Role, "template": f.receipt.Template, "checkout": f.receipt.Checkout,
		"policy_revision": f.receipt.PolicyRevision, "template_revision": f.receipt.TemplateRevision,
		"state": f.receipt.State, "dispatch_claim": f.receipt.DispatchClaim,
	}
	encoded, _ := json.Marshal([]map[string]any{row})
	return encoded
}

func (f *delegationRouteFake) oneJSON() json.RawMessage {
	row := map[string]any{"reservation_id": f.receipt.ID, "state": f.receipt.State, "dispatch_claim": f.receipt.DispatchClaim}
	encoded, _ := json.Marshal(row)
	return encoded
}

func (f *delegationRouteFake) Invoke(_ context.Context, _, _ string, _ time.Duration, args []string) (route.Envelope, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(args) == 0 {
		return route.Envelope{Schema: route.InvocationSchema, State: "failed"}, nil
	}
	f.operations = append(f.operations, args[0]+" "+strings.Join(args[1:], " "))
	completed := func(output json.RawMessage) route.Envelope {
		return route.Envelope{Schema: route.InvocationSchema, State: "completed", Available: true, Output: output}
	}
	switch args[0] {
	case "reservations":
		return completed(f.receiptJSON()), nil
	case "select":
		return decisionEnvelope("policy", "grok-4-7-high-worker", ""), nil
	case "reserve":
		checkout := delegationArg(args, "--checkout")
		f.receipt = &admission.Receipt{
			Namespace: delegationArg(args, "--coordination-dir"), TaskKey: delegationArg(args, "--task-id"), Assignment: delegationArg(args, "--assignment-id"),
			Role: delegationArg(args, "--role"), Template: delegationArg(args, "--template"), Checkout: checkout,
			PolicyRevision: delegationArg(args, "--policy-revision"), TemplateRevision: delegationArg(args, "--template-revision"),
			ID: "rsv-delegation-1", State: admission.Reserved,
		}
		return completed(f.oneJSON()), nil
	case "reconcile":
		if f.receipt == nil || f.receipt.ID != delegationArg(args, "--reservation-id") {
			return completed(json.RawMessage(`{"reservation_id":"","state":""}`)), nil
		}
		switch delegationArg(args, "--evidence") {
		case "uncertain":
			f.receipt.State = admission.Uncertain
			f.receipt.DispatchClaim = delegationArg(args, "--expect-dispatch-id")
		case "settled":
			f.receipt.State = admission.Settled
		case "failed":
			f.receipt.State = admission.Failed
		}
		return completed(f.oneJSON()), nil
	case "commit":
		if f.receipt == nil || f.receipt.ID != delegationArg(args, "--reservation-id") || f.receipt.DispatchClaim != delegationArg(args, "--expect-dispatch-id") {
			return completed(json.RawMessage(`{"reservation_id":"","state":""}`)), nil
		}
		f.receipt.State = admission.Active
		return completed(f.oneJSON()), nil
	default:
		return route.Envelope{Schema: route.InvocationSchema, State: "failed", Diagnostics: []string{"unexpected operation " + args[0]}}, nil
	}
}

// delegationMultiLauncher extends the scripted launcher strictness to the exact
// task and ordinal named by each launch instead of assuming task 1, so tests
// can drive workers on multiple tasks in sequence.
type delegationMultiLauncher struct {
	*scriptedLauncher
}

func (m *delegationMultiLauncher) Launch(ctx context.Context, args []string) (store.LaunchRecord, error) {
	m.scriptedLauncher.args = append([]string(nil), args...)
	reader, err := store.Open(filepath.Join(m.dir, "state.sqlite"))
	if err != nil {
		m.t.Fatal(err)
	}
	defer reader.Close()
	_, taskID, ordinal := launchTestIdentity(args)
	task, err := reader.InspectTask(ctx, "work", taskID, 1)
	if err != nil {
		m.t.Fatal(err)
	}
	matched := false
	for _, intent := range task.Intents {
		if intent.Ordinal == ordinal && intent.State == "dispatching" {
			matched = true
		}
	}
	if !matched {
		m.t.Fatalf("HC was called before the intent commit for task %d ordinal %d: %+v", taskID, ordinal, task.Intents)
	}
	return store.LaunchRecord{Kind: "started", Address: "t7", Host: "local", Workspace: cwdFromArgs(args)}, nil
}

func TestThreadDelegationLaunchesWorkerAndAcceptsAttemptBoundReports(t *testing.T) {
	t.Parallel()
	h, dir, call, launcher := serveSelection(t)
	defer h.Close()
	// Knowledge provenance is only handed off when knowledge exists: seed a
	// space memory so the delegation launch carries its immutable reference.
	if _, err := h.store.EditMemory(context.Background(), "work", "memory-delegation", "notes", "delegated knowledge", "space", "", 0, "tester", "test", 1000); err != nil {
		t.Fatal(err)
	}
	checkout := t.TempDir()
	coordination := t.TempDir()
	policy := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(policy, []byte(`{"templates":{"grok-4-7-high-worker":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	routes := &delegationRouteFake{}
	h.SetRoutes(routes)
	launcher.template = "grok-4-7-high-worker"
	launcher.readback = []string{"grok"}
	prompt := "Implement the bounded assignment and report evidence."
	input := map[string]any{"title": "Delegated integration task", "prompt": prompt, "role": "worker", "cwd": checkout, "policy_path": policy, "coordination": coordination}
	rawInput, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	emitted := make(chan error, 1)
	results := make(chan []string, 1)
	backend := scriptedBackend{run: func(ctx context.Context, attempt engine.Attempt, emit func(engine.Event) (string, error)) (engine.Outcome, error) {
		first, err := emit(engine.Event{Kind: "tool_call", ToolName: "delegate_task", ToolCallID: "delegate-1", ToolInput: rawInput})
		if err == nil {
			var outcome delegateTaskToolOutcome
			if err = json.Unmarshal([]byte(first), &outcome); err == nil && (outcome.State != "delegated" || outcome.TaskID == 0 || outcome.WorkIntentID == 0 || outcome.WriterAddress == "" || outcome.ReservationID == "") {
				err = fmt.Errorf("unexpected delegation outcome: %s", first)
			}
		}
		var second string
		if err == nil {
			second, err = emit(engine.Event{Kind: "tool_call", ToolName: "delegate_task", ToolCallID: "delegate-1", ToolInput: rawInput})
		}
		if err == nil && second != first {
			err = errors.New("same tool call was not served from its durable receipt")
		}
		var retry string
		if err == nil {
			retry, err = emit(engine.Event{Kind: "tool_call", ToolName: "delegate_task", ToolCallID: "delegate-retry", ToolInput: rawInput})
		}
		if err == nil {
			var outcome delegateTaskToolOutcome
			if jsonErr := json.Unmarshal([]byte(retry), &outcome); jsonErr != nil || outcome.State != "already_delegated" {
				err = fmt.Errorf("retry did not bind the existing task: %s %v", retry, jsonErr)
			}
		}
		var changedRaw []byte
		if err == nil {
			providerRetryInput := map[string]any{}
			for key, value := range input {
				providerRetryInput[key] = value
			}
			providerRetryInput["policy_path"] = filepath.Join(t.TempDir(), "replacement-policy.json")
			providerRetryInput["preference"] = "use-before-reset"
			providerRetryInput["require"] = []string{"replacement-capability"}
			changedRaw, err = json.Marshal(providerRetryInput)
		}
		var providerRetry string
		if err == nil {
			providerRetry, err = emit(engine.Event{Kind: "tool_call", ToolName: "delegate_task", ToolCallID: "delegate-provider-retry", ToolInput: changedRaw})
		}
		if err == nil {
			var changed delegateTaskToolOutcome
			if jsonErr := json.Unmarshal([]byte(providerRetry), &changed); jsonErr != nil || changed.State != "already_delegated" {
				err = fmt.Errorf("provider retry did not bind the existing task: %s %v", providerRetry, jsonErr)
			}
		}
		if err == nil {
			_, err = emit(engine.Event{Kind: "delta", Text: "Delegation is running."})
		}
		results <- []string{first, retry, providerRetry}
		emitted <- err
		return engine.Outcome{Status: "completed"}, err
	}}
	if err = h.ConfigureBackend(backend); err != nil {
		t.Fatal(err)
	}
	sent := call(protocol.Request{Version: protocol.Version, Command: "send", Space: "work", RequestID: "delegate-thread-1", Text: "Delegate this task"})
	if sent.Error != "" {
		t.Fatalf("send: %+v", sent)
	}
	select {
	case err = <-emitted:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("delegation tool did not finish")
	}
	toolOutputs := <-results
	var outcome delegateTaskToolOutcome
	if err = json.Unmarshal([]byte(toolOutputs[0]), &outcome); err != nil {
		t.Fatal(err)
	}
	inspected := call(protocol.Request{Version: protocol.Version, Command: "inspect-task", Space: "work", TaskID: outcome.TaskID})
	if inspected.Error != "" || inspected.Task == nil || inspected.Task.Writer == nil || !inspected.Task.Writer.Claimed || len(inspected.Task.Intents) != 1 {
		t.Fatalf("delegated task: %+v", inspected)
	}
	intent := inspected.Task.Intents[0]
	if intent.ID != outcome.WorkIntentID || intent.State != "started" || intent.ReservationID == "" {
		t.Fatalf("intent was not launched: %+v", intent)
	}
	if !strings.Contains(strings.Join(launcher.args, "\x00"), prompt) {
		t.Fatalf("worker launch did not receive the delegated instructions: %v", launcher.args)
	}
	if inspected.Task.Selection == nil || inspected.Task.Selection.Coordination == "" || inspected.Task.Selection.ReservationState != admission.Active {
		t.Fatalf("selection did not reserve shared admission: %+v", inspected.Task.Selection)
	}
	turn := call(protocol.Request{Version: protocol.Version, Command: "record-turn", Space: "work", TaskID: outcome.TaskID, AttemptID: intent.ID, RequestID: "turn-delegation-1", Kind: "report", Text: "worker turn finished"})
	if turn.Error != "" {
		t.Fatalf("record-turn: %+v", turn)
	}
	again := call(protocol.Request{Version: protocol.Version, Command: "record-turn", Space: "work", TaskID: outcome.TaskID, AttemptID: intent.ID, RequestID: "turn-delegation-1", Kind: "report", Text: "worker turn finished"})
	if again.Error != "" {
		t.Fatalf("record-turn retry: %+v", again)
	}
	resultInput := store.ResultInput{Kind: "markdown", Content: "# Worker report\nImplemented and verified.", Origin: "worker:" + intent.Address, EvidenceClass: "checked_evidence", TaskID: outcome.TaskID, WorkIntentID: intent.ID, Checks: []store.ResultCheck{{Name: "focused", Status: "pass", Command: "go test ./internal/host", Summary: "delegation test passed"}}, SourceRefs: []store.SourceRef{{Path: "internal/host/delegation_test.go", Line: 1}}}
	added := call(protocol.Request{Version: protocol.Version, Command: "add-result", Space: "work", RequestID: "result-delegation-1", ResultInput: &resultInput})
	if added.Error != "" || added.Result == nil || added.Result.WorkIntentID != intent.ID || added.Result.TaskID != outcome.TaskID {
		t.Fatalf("add-result: %+v", added)
	}
	replayed := call(protocol.Request{Version: protocol.Version, Command: "add-result", Space: "work", RequestID: "result-delegation-1", ResultInput: &resultInput})
	if replayed.Error != "" || replayed.Result == nil || replayed.Result.ID != added.Result.ID {
		t.Fatalf("result retry did not return the immutable result: %+v", replayed)
	}
	wrong := call(protocol.Request{Version: protocol.Version, Command: "create-task", Space: "work", RequestID: "wrong-owner-task", Text: "Wrong owner", Policy: "on-request"})
	if wrong.Error != "" {
		t.Fatalf("wrong-owner create: %+v", wrong)
	}
	wrongInput := resultInput
	wrongInput.TaskID = wrong.Task.ID
	rejected := call(protocol.Request{Version: protocol.Version, Command: "add-result", Space: "work", RequestID: "result-wrong-owner", ResultInput: &wrongInput})
	if rejected.Error == "" || !strings.Contains(rejected.Error, "belongs to another task") {
		t.Fatalf("foreign attempt ownership was not fail-closed: %+v", rejected)
	}
	linked := call(protocol.Request{Version: protocol.Version, Command: "link-factory", Space: "work", TaskID: outcome.TaskID, Repo: "douglasjarquin/sum", Issue: 430})
	if linked.Error != "" || linked.Task == nil || linked.Task.FactoryRepo != "douglasjarquin/sum" || linked.Task.FactoryIssue != 430 {
		t.Fatalf("link-factory: %+v", linked)
	}
	launcher.finished = true
	observed := call(protocol.Request{Version: protocol.Version, Command: "observe-worker", Space: "work", TaskID: outcome.TaskID})
	if observed.Error != "" {
		t.Fatalf("worker exit observation: %+v", observed)
	}
	exited := call(protocol.Request{Version: protocol.Version, Command: "inspect-task", Space: "work", TaskID: outcome.TaskID})
	if exited.Error != "" || exited.Task == nil || len(exited.Task.Intents) != 1 || exited.Task.Intents[0].Outcome != "finished" || (exited.Task.Writer != nil && exited.Task.Writer.Claimed) {
		t.Fatalf("worker exit did not settle terminally: %+v", exited)
	}
	inspectedResult := call(protocol.Request{Version: protocol.Version, Command: "inspect-result", Space: "work", ResultID: added.Result.ID})
	if inspectedResult.Error != "" || inspectedResult.ResultInspection == nil || inspectedResult.ResultInspection.Result.WorkIntentID != intent.ID || inspectedResult.ResultInspection.Result.Content != resultInput.Content {
		t.Fatalf("post-exit result inspection: %+v", inspectedResult)
	}
	exported := call(protocol.Request{Version: protocol.Version, Command: "export-result", Space: "work", ResultID: added.Result.ID})
	if exported.Error != "" || exported.ResultExport == nil || exported.ResultExport.Result.ID != added.Result.ID || !strings.Contains(exported.ResultExport.Text, "Implemented and verified") {
		t.Fatalf("post-exit result export: %+v", exported)
	}
	board := call(protocol.Request{Version: protocol.Version, Command: "board", Space: "work"})
	delegated := 0
	if board.Board != nil {
		for _, task := range board.Board.Working {
			if task.Title == "Delegated integration task" {
				delegated++
			}
		}
	}
	if board.Error != "" || delegated != 1 {
		t.Fatalf("retry manufactured duplicate tasks: board=%+v count=%d", board, delegated)
	}
	operations := strings.Join(routes.operations, "\n")
	for _, want := range []string{"select ", "reserve ", "reconcile ", "commit "} {
		if !strings.Contains(operations, want) {
			t.Fatalf("shared admission operation %q missing:\n%s", want, operations)
		}
	}
	if !strings.Contains(strings.Join(launcher.args, " "), "sum_knowledge=") {
		t.Fatalf("worker launch did not carry immutable knowledge provenance: %v", launcher.args)
	}
	if len(dir) == 0 {
		t.Fatal("unreachable")
	}
}

func TestDelegationIdentityIgnoresRoutingOnlyRetryChanges(t *testing.T) {
	t.Parallel()
	base := delegateTaskToolInput{Title: "Delegate", Prompt: "do the work", Role: "worker", Cwd: "/tmp/checkout", PolicyPath: "/tmp/policy-a.json", Coordination: "/tmp/admission-a", Preference: "use-before-reset", Repo: "owner/repo", Operation: "implement", Require: []string{"capability-a"}}
	changed := base
	changed.PolicyPath = "/tmp/policy-b.json"
	changed.Coordination = "/tmp/admission-b"
	changed.Preference = "prefer-included"
	changed.Require = []string{"capability-b"}
	if delegationTaskRequestID(base) != delegationTaskRequestID(changed) {
		t.Fatal("routing-only retry changes manufactured a new delegation identity")
	}
	changed.Prompt = "different instructions"
	if delegationTaskRequestID(base) == delegationTaskRequestID(changed) {
		t.Fatal("different instructions reused the delegation identity")
	}
}

func TestDelegationIdentityScopesExplicitTargetsToTheirTask(t *testing.T) {
	t.Parallel()
	base := delegateTaskToolInput{TaskID: 7, Prompt: "do the work", Role: "worker", Cwd: "/tmp/checkout", PolicyPath: "/tmp/policy-a.json"}
	other := base
	other.TaskID = 8
	if delegationTaskRequestID(base) == delegationTaskRequestID(other) {
		t.Fatal("distinct explicit target tasks collided on one delegation identity")
	}
	routingChanged := base
	routingChanged.PolicyPath = "/tmp/policy-b.json"
	routingChanged.Coordination = "/tmp/admission-b"
	routingChanged.Preference = "prefer-included"
	routingChanged.Require = []string{"capability-b"}
	if delegationTaskRequestID(base) != delegationTaskRequestID(routingChanged) {
		t.Fatal("routing-only retry changes manufactured a new explicit-target delegation identity")
	}
	untargeted := base
	untargeted.TaskID = 0
	if delegationTaskRequestID(base) == delegationTaskRequestID(untargeted) {
		t.Fatal("an explicit target binding collided with the new-task delegation identity")
	}
}

func TestDelegationRecoveryIgnoresUnrelatedManualLaunch(t *testing.T) {
	t.Parallel()
	input := delegateTaskToolInput{TaskID: 5, Prompt: "implement the bounded assignment", Role: "worker", Cwd: "/tmp/checkout", PolicyPath: "/tmp/policy.json"}
	key := delegationTaskRequestID(input)
	h := &Host{}
	manualOnly := store.WorkTask{ID: 5, Intents: []store.WorkIntent{{ID: 11, Ordinal: 1, State: "started", DelegationID: ""}}, Writer: &store.WorkWriter{IntentID: 11, Claimed: true}}
	if outcome, found, err := h.delegationLaunchRecovery(manualOnly, key); err == nil || found || outcome != (delegateTaskToolOutcome{}) {
		t.Fatalf("unrelated manual launch was adopted by delegation recovery: %+v found=%t err=%v", outcome, found, err)
	}
	finishedDelegationThenManual := store.WorkTask{ID: 5, Intents: []store.WorkIntent{
		{ID: 11, Ordinal: 1, State: "started", Outcome: "finished", DelegationID: key},
		{ID: 12, Ordinal: 2, State: "started", DelegationID: ""},
	}, Writer: &store.WorkWriter{IntentID: 12, Claimed: true}}
	outcome, found, err := h.delegationLaunchRecovery(finishedDelegationThenManual, key)
	if err != nil || !found || outcome.State != "already_delegated" || outcome.WorkIntentID != 11 {
		t.Fatalf("recovery did not rebind the finished delegation-bound intent across the unrelated manual launch: %+v found=%t err=%v", outcome, found, err)
	}
	activeDelegation := store.WorkTask{ID: 5, Intents: []store.WorkIntent{
		{ID: 11, Ordinal: 1, State: "started", DelegationID: key},
		{ID: 12, Ordinal: 2, State: "started", DelegationID: ""},
	}, Writer: &store.WorkWriter{IntentID: 11, Claimed: true}}
	outcome, found, err = h.delegationLaunchRecovery(activeDelegation, key)
	if err != nil || !found || outcome.State != "already_delegated" || outcome.WorkIntentID != 11 {
		t.Fatalf("recovery did not rebind the exact delegation-bound intent: %+v found=%t err=%v", outcome, found, err)
	}
}

// TestDelegationRecoveryIgnoresUnrelatedWriterAfterNonstart reproduces the
// Round 2 probe exactly: the delegation intent is in nonstart while an
// unrelated started manual writer is claimed on the same task. Recovery must
// neither adopt the unrelated writer nor report already_delegated, so the
// failed delegation may be retried.
func TestDelegationRecoveryIgnoresUnrelatedWriterAfterNonstart(t *testing.T) {
	t.Parallel()
	input := delegateTaskToolInput{TaskID: 5, Prompt: "implement the bounded assignment", Role: "worker", Cwd: "/tmp/checkout", PolicyPath: "/tmp/policy.json"}
	key := delegationTaskRequestID(input)
	h := &Host{}
	mixed := store.WorkTask{ID: 5, Intents: []store.WorkIntent{
		{ID: 11, Ordinal: 1, State: "nonstart", Outcome: "nonstart", DelegationID: key},
		{ID: 12, Ordinal: 2, State: "started", DelegationID: ""},
	}, Writer: &store.WorkWriter{IntentID: 12, Claimed: true}}
	outcome, found, err := h.delegationLaunchRecovery(mixed, key)
	if err != nil || found || outcome != (delegateTaskToolOutcome{}) {
		t.Fatalf("nonstart delegation adopted the unrelated manual writer: %+v found=%t err=%v", outcome, found, err)
	}
	for _, state := range []string{"rejected", "reconciled_lost"} {
		failed := store.WorkTask{ID: 5, Intents: []store.WorkIntent{
			{ID: 11, Ordinal: 1, State: state, DelegationID: key},
			{ID: 12, Ordinal: 2, State: "started", DelegationID: ""},
		}, Writer: &store.WorkWriter{IntentID: 12, Claimed: true}}
		outcome, found, err = h.delegationLaunchRecovery(failed, key)
		if err != nil || found || outcome != (delegateTaskToolOutcome{}) {
			t.Fatalf("%s delegation adopted the unrelated manual writer: %+v found=%t err=%v", state, outcome, found, err)
		}
	}
	// A started writer claimed by the delegation intent itself still rebinds.
	claimed := store.WorkTask{ID: 5, Intents: []store.WorkIntent{
		{ID: 11, Ordinal: 1, State: "dispatching", DelegationID: key},
		{ID: 12, Ordinal: 2, State: "started", DelegationID: ""},
	}, Writer: &store.WorkWriter{IntentID: 11, Claimed: true}}
	outcome, found, err = h.delegationLaunchRecovery(claimed, key)
	if err != nil || !found || outcome.State != "already_delegated" || outcome.WorkIntentID != 11 {
		t.Fatalf("recovery did not rebind the writer claimed by the delegation intent: %+v found=%t err=%v", outcome, found, err)
	}
	// An unrelated claimed writer must not silence genuine uncertainty either.
	uncertain := store.WorkTask{ID: 5, Intents: []store.WorkIntent{
		{ID: 11, Ordinal: 1, State: "ambiguous", DelegationID: key},
		{ID: 12, Ordinal: 2, State: "started", DelegationID: ""},
	}, Writer: &store.WorkWriter{IntentID: 12, Claimed: true}}
	if outcome, found, err = h.delegationLaunchRecovery(uncertain, key); err == nil || found || outcome != (delegateTaskToolOutcome{}) {
		t.Fatalf("ambiguous delegation did not surface its uncertainty: %+v found=%t err=%v", outcome, found, err)
	}
}

func TestDelegationExplicitTargetsWithIdenticalInputsDoNotCollide(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	checkout := t.TempDir()
	coordination := t.TempDir()
	policy := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(policy, []byte(`{"templates":{"grok-4-7-high-worker":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	routes := &delegationRouteFake{}
	h.SetRoutes(routes)
	multi := &delegationMultiLauncher{scriptedLauncher: launcher}
	h.SetLauncher(multi)
	launcher.template = "grok-4-7-high-worker"
	launcher.readback = []string{"grok"}
	firstTask := startSelectionTask(t, call, "delegation-collision-first")
	secondTask := startSelectionTask(t, call, "delegation-collision-second")
	if firstTask == secondTask {
		t.Fatal("test tasks are not distinct")
	}
	prompt := "identical instructions for both targets"
	attempt := engine.Attempt{Space: "work"}
	inputFor := func(taskID int64) delegateTaskToolInput {
		return delegateTaskToolInput{TaskID: taskID, Prompt: prompt, Role: "worker", Cwd: checkout, PolicyPath: policy, Coordination: coordination}
	}
	firstInput := inputFor(firstTask)
	secondInput := inputFor(secondTask)
	if delegationTaskRequestID(firstInput) == delegationTaskRequestID(secondInput) {
		t.Fatal("distinct explicit targets still collide on one delegation identity")
	}
	firstOutcome, err := h.delegateTask(context.Background(), attempt, engine.Event{}, firstInput)
	if err != nil || firstOutcome.State != "delegated" || firstOutcome.TaskID != firstTask {
		t.Fatalf("first explicit delegation: %+v %v", firstOutcome, err)
	}
	launcher.finished = true
	observed := call(protocol.Request{Version: protocol.Version, Command: "observe-worker", Space: "work", TaskID: firstTask})
	if observed.Error != "" {
		t.Fatalf("first worker exit observation: %+v", observed)
	}
	launcher.finished = false
	secondOutcome, err := h.delegateTask(context.Background(), attempt, engine.Event{}, secondInput)
	if err != nil || secondOutcome.State != "delegated" || secondOutcome.TaskID != secondTask {
		t.Fatalf("second explicit delegation collided with the first: %+v %v", secondOutcome, err)
	}
	if firstOutcome.WorkIntentID == secondOutcome.WorkIntentID {
		t.Fatalf("delegations aliased one worker intent: %+v %+v", firstOutcome, secondOutcome)
	}
	inspectedFirst := call(protocol.Request{Version: protocol.Version, Command: "inspect-task", Space: "work", TaskID: firstTask})
	inspectedSecond := call(protocol.Request{Version: protocol.Version, Command: "inspect-task", Space: "work", TaskID: secondTask})
	if len(inspectedFirst.Task.Intents) != 1 || len(inspectedSecond.Task.Intents) != 1 {
		t.Fatalf("unexpected intent counts: first=%+v second=%+v", inspectedFirst.Task.Intents, inspectedSecond.Task.Intents)
	}
	if inspectedFirst.Task.Intents[0].DelegationID != delegationTaskRequestID(firstInput) || inspectedSecond.Task.Intents[0].DelegationID != delegationTaskRequestID(secondInput) {
		t.Fatalf("worker intents are not bound to their exact delegation identities: first=%q second=%q", inspectedFirst.Task.Intents[0].DelegationID, inspectedSecond.Task.Intents[0].DelegationID)
	}
	replayed, err := h.delegateTask(context.Background(), attempt, engine.Event{}, firstInput)
	if err != nil || replayed.State != "already_delegated" || replayed.WorkIntentID != firstOutcome.WorkIntentID {
		t.Fatalf("exact delegation replay did not rebind the first worker: %+v %v", replayed, err)
	}
}

// TestPublicSocketRejectsDelegationBinding proves a manual launch over the
// public socket cannot assign itself delegation provenance: any non-empty
// delegation_id is refused at ingress before command dispatch, so reusing a
// prior visible key can never hijack already_delegated replay recovery.
func TestPublicSocketRejectsDelegationBinding(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	reusedKey := delegationTaskRequestID(delegateTaskToolInput{TaskID: 5, Prompt: "implement the bounded assignment", Role: "worker", Cwd: "/tmp/checkout", PolicyPath: "/tmp/policy.json"})
	for _, command := range []string{"launch-worker", "create-task", "inspect-task"} {
		_, err := protocol.Call(ctx, socket, protocol.Request{Version: protocol.Version, Command: command, Space: "work", TaskID: 1, DelegationID: reusedKey})
		rejection, ok := err.(*protocol.Rejection)
		if !ok || !strings.Contains(rejection.Message, "delegation binding is internal") {
			t.Fatalf("%s with a reused delegation key was not refused at ingress: %v", command, err)
		}
	}
	// Positive control: the identical launch request without the binding is
	// dispatched normally and fails only because the task does not exist,
	// proving the rejection is specific to the delegation field.
	_, err := protocol.Call(ctx, socket, protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: 1})
	if err == nil || strings.Contains(err.Error(), "delegation") {
		t.Fatalf("manual launch without a delegation binding was not dispatched normally: %v", err)
	}
	// No intent carrying the reused key can exist after the refused probes.
	board, err := protocol.Call(ctx, socket, protocol.Request{Version: protocol.Version, Command: "board", Space: "work"})
	if err != nil || board.Error != "" {
		t.Fatalf("board: %+v %v", board, err)
	}
	if board.Board != nil {
		for _, task := range append(append([]store.WorkTask{}, board.Board.Working...), board.Board.Backlog...) {
			for _, intent := range task.Intents {
				if intent.DelegationID == reusedKey {
					t.Fatalf("refused probe manufactured a delegation-bound intent: %+v", intent)
				}
			}
		}
	}
}
