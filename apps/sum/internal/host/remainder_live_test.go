package host

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
)

type recordedSelect struct {
	args    []string
	timeout time.Duration
}

// selectRecorder wraps a fake route and records each select invocation's
// arguments and budget without changing its decision.
type selectRecorder struct {
	delegate route.Invoker
	mu       sync.Mutex
	selects  []recordedSelect
}

func (r *selectRecorder) Invoke(ctx context.Context, checkout, target string, timeout time.Duration, args []string) (route.Envelope, error) {
	if len(args) > 0 && args[0] == "select" {
		r.mu.Lock()
		r.selects = append(r.selects, recordedSelect{args: append([]string(nil), args...), timeout: timeout})
		r.mu.Unlock()
	}
	return r.delegate.Invoke(ctx, checkout, target, timeout, args)
}

func (r *selectRecorder) recorded() []recordedSelect {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recordedSelect(nil), r.selects...)
}

func wantLiveRemainderSelect(t *testing.T, selects []recordedSelect, bin string) {
	t.Helper()
	if len(selects) == 0 {
		t.Fatal("no select invocation was recorded")
	}
	want := "--remainder-live codex --remainder-live grok --remainder-live devin --remainder-bin " + bin
	for _, call := range selects {
		if !strings.Contains(strings.Join(call.args, " "), want) {
			t.Fatalf("select did not request host-configured live usage evidence: %v", call.args)
		}
		timing := (&Host{}).selectTiming()
		if call.timeout <= selectTimeout || call.timeout > timing.deadline-timing.reserve {
			t.Fatalf("live select budget = %v, want more than the file-only %v and within the %v select deadline less its %v persistence reserve", call.timeout, selectTimeout, timing.deadline, timing.reserve)
		}
	}
}

func TestThreadDelegationRequestsHostConfiguredRemainderEvidence(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	bin := filepath.Join(t.TempDir(), "remainder")
	h.SetRemainder(bin)
	checkout := t.TempDir()
	coordination := t.TempDir()
	policy := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(policy, []byte(`{"templates":{"grok-4-7-high-worker":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	routes := &selectRecorder{delegate: &delegationRouteFake{}}
	h.SetRoutes(routes)
	launcher.template = "grok-4-7-high-worker"
	launcher.readback = []string{"grok"}
	rawInput, err := json.Marshal(map[string]any{"title": "Delegated usage task", "prompt": "Do the bounded work.", "role": "worker", "cwd": checkout, "policy_path": policy, "coordination": coordination})
	if err != nil {
		t.Fatal(err)
	}
	emitted := make(chan error, 1)
	backend := scriptedBackend{run: func(ctx context.Context, attempt engine.Attempt, emit func(engine.Event) (string, error)) (engine.Outcome, error) {
		first, err := emit(engine.Event{Kind: "tool_call", ToolName: "delegate_task", ToolCallID: "delegate-usage", ToolInput: rawInput})
		if err == nil {
			var outcome delegateTaskToolOutcome
			if err = json.Unmarshal([]byte(first), &outcome); err == nil && outcome.State != "delegated" {
				err = fmt.Errorf("unexpected delegation outcome: %s", first)
			}
		}
		emitted <- err
		return engine.Outcome{Status: "completed"}, err
	}}
	if err = h.ConfigureBackend(backend); err != nil {
		t.Fatal(err)
	}
	if sent := call(protocol.Request{Version: protocol.Version, Command: "send", Space: "work", RequestID: "delegate-usage-1", Text: "Delegate this"}); sent.Error != "" {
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
	wantLiveRemainderSelect(t, routes.recorded(), bin)
}

func TestRoutineSynthesisAdmissionRequestsHostConfiguredRemainderEvidence(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	ctx := context.Background()
	bin := filepath.Join(t.TempDir(), "remainder")
	h.SetRemainder(bin)
	routes := &selectRecorder{delegate: newSynthesisAdmissionRoutes()}
	h.SetRoutes(routes)
	backend := admittedSynthesisBackend(scriptedBackend{run: func(_ context.Context, _ engine.Attempt, emit func(engine.Event) (string, error)) (engine.Outcome, error) {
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
	task, err := h.store.CreateTask(ctx, "work", "usage-synthesis-task", "usage synthesis", "on-request", 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	text, err := hostRoutineSynthesizer{host: h}.Synthesize(ctx, directSynthesisRequest(task.ID, t.TempDir(), policy, coordination))
	if err != nil || text != "admitted synthesis" {
		t.Fatalf("synthesis: %q %v", text, err)
	}
	wantLiveRemainderSelect(t, routes.recorded(), bin)
}

func TestUnconfiguredRemainderKeepsTheShortFileOnlySelect(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	h.SetRemainder("")
	routes := &selectRecorder{delegate: &delegationRouteFake{}}
	h.SetRoutes(routes)
	task := startSelectionTask(t, call, "unconfigured-usage")
	selected := call(protocol.Request{Version: protocol.Version, Command: "select-worker", Space: "work", TaskID: task, Role: "worker", Cwd: t.TempDir()})
	if selected.Error != "" {
		t.Fatalf("select: %+v", selected)
	}
	recorded := routes.recorded()
	if len(recorded) != 1 || recorded[0].timeout != selectTimeout || strings.Contains(strings.Join(recorded[0].args, " "), "--remainder-") {
		t.Fatalf("unconfigured host changed selection: %+v", recorded)
	}
}

func TestRelativeRemainderExecutableRefusesSelectionWithoutPathLookup(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	h.SetRemainder("remainder")
	routes := &selectRecorder{delegate: &delegationRouteFake{}}
	h.SetRoutes(routes)
	task := startSelectionTask(t, call, "relative-usage")
	selected := call(protocol.Request{Version: protocol.Version, Command: "select-worker", Space: "work", TaskID: task, Role: "worker", Cwd: t.TempDir()})
	if !strings.Contains(selected.Error, "SUM_REMAINDER_BIN must be an absolute path") {
		t.Fatalf("relative Remainder executable was not refused: %+v", selected)
	}
	if len(routes.recorded()) != 0 {
		t.Fatalf("a misconfigured selection still invoked the helper: %+v", routes.recorded())
	}
}
