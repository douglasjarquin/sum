package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
)

// blockingRemainderBin writes a stand-in Remainder that records its call and
// then blocks reading a FIFO that nothing writes until cleanup, so a live
// meter is slow for exactly as long as the test needs. It never reads
// credentials or contacts a provider.
func blockingRemainderBin(t *testing.T) (string, string) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sum-slow-rem-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	fifo := filepath.Join(dir, "release")
	if err = syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Wake any reader the resolver did not already kill.
		if file, openErr := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); openErr == nil {
			_ = file.Close()
		}
	})
	log := filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\nprintf 'args=%s\\n' \"$*\" >> '" + log + "'\ncat '" + fifo + "' >/dev/null\n"
	bin := filepath.Join(dir, "remainder")
	if err = exectest.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

// A live meter slower than the host's select deadline must end, through the
// real socket and the real resolver, as a typed timed-out selection that the
// client receives before its own request deadline; the task records exactly
// that outcome and never a later decision.
func TestSlowLiveRemainderEndsAsTypedTimeoutInsideTheClientDeadline(t *testing.T) {
	bin, log := blockingRemainderBin(t)
	t.Setenv("SUM_REMAINDER_BIN", bin)
	fixture := newRemainderRealFixture(t)
	setUnknownQuota(t, fixture.policy, "allow")
	fixture.host.selectBounds = selectTiming{deadline: 5 * time.Second, reserve: time.Second}
	done := make(chan error, 1)
	go func() { done <- fixture.host.Serve() }()
	t.Cleanup(func() { _ = fixture.host.Close(); <-done })
	socket := filepath.Join(fixture.dir, "rt", "host.sock")
	call := func(req protocol.Request) (protocol.Response, error) {
		ctx, cancel := context.WithTimeout(context.Background(), protocol.LongRequestTimeout)
		defer cancel()
		return protocol.Call(ctx, socket, req)
	}
	created, err := call(protocol.Request{Command: "create-task", Space: "work", RequestID: "slow-meter", Text: "slow meter", Policy: "on-request"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = call(protocol.Request{Command: "start-task", Space: "work", TaskID: created.Task.ID, RequestID: "slow-meter-start", ExpectedRevision: created.Task.Revision}); err != nil {
		t.Fatal(err)
	}
	selected, err := call(protocol.Request{Command: "select-worker", Space: "work", TaskID: created.Task.ID, Role: "build", Cwd: fixture.checkout, PolicyPath: fixture.policy})
	if err != nil {
		t.Fatalf("the client did not receive the slow selection's outcome: %v", err)
	}
	if selected.Task == nil || selected.Task.Selection == nil || selected.Task.Selection.State != "timed-out" || selected.Task.Selection.Template != "" {
		t.Fatalf("a slow live meter did not end as a typed timeout: %+v", selected.Task)
	}
	for _, view := range remainderViews(t, selected.Task.Selection) {
		if view.Exhausted || view.CurrentZero || view.Value == "defined" {
			t.Fatalf("a timed-out selection fabricated usage: %+v", view)
		}
	}
	calls, err := os.ReadFile(log)
	if err != nil || !strings.Contains(string(calls), "--provider grok") {
		t.Fatalf("the slow path never reached the live meter: %q %v", calls, err)
	}
	inspected, err := call(protocol.Request{Command: "inspect-task", Space: "work", TaskID: created.Task.ID})
	if err != nil || inspected.Task.Selection == nil || inspected.Task.Selection.State != "timed-out" {
		t.Fatalf("the saved selection differs from the one the client received: %+v %v", inspected.Task, err)
	}
}

// lateDecisionRoutes answers a select with a completed decision only after
// the host's select context has ended, as a resolver that finished right at
// its deadline would.
type lateDecisionRoutes struct{ delegationRouteFake }

func (r *lateDecisionRoutes) Invoke(ctx context.Context, checkout, target string, timeout time.Duration, args []string) (route.Envelope, error) {
	if len(args) == 0 || args[0] != "select" {
		return r.delegationRouteFake.Invoke(ctx, checkout, target, timeout, args)
	}
	select {
	case <-ctx.Done():
	case <-time.After(3 * time.Second):
		// Only reached when the host imposes no deadline at all.
	}
	return allowanceEnvelope(), nil
}

// A decision that arrives after the select deadline is never saved: the
// client is told the selection timed out, so the task must not later show a
// completed selection.
func TestLateLiveDecisionIsNeverSavedAfterTheSelectDeadline(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	h.SetRemainder(filepath.Join(t.TempDir(), "remainder"))
	h.selectBounds = selectTiming{deadline: 300 * time.Millisecond, reserve: 100 * time.Millisecond}
	h.SetRoutes(&lateDecisionRoutes{})
	task := startSelectionTask(t, call, "late-decision")
	selected := call(protocol.Request{Version: protocol.Version, Command: "select-worker", Space: "work", TaskID: task, Role: "worker", Cwd: t.TempDir()})
	if selected.ErrorKind != "selection_timed_out" || !strings.Contains(selected.Error, "no decision was saved") {
		t.Fatalf("a late decision was not reported as a typed timeout: %+v", selected)
	}
	inspected := call(protocol.Request{Version: protocol.Version, Command: "inspect-task", Space: "work", TaskID: task})
	if inspected.Task == nil || inspected.Task.Selection != nil {
		t.Fatalf("a decision was saved after the client was told the selection timed out: %+v", inspected.Task)
	}
}

// The production select deadline, with its persistence reserve, fits inside
// the deadline every protocol client gives the request; it is derived from
// that client deadline rather than raising it.
func TestSelectDeadlineFitsInsideTheClientRequestDeadline(t *testing.T) {
	t.Parallel()
	h := &Host{}
	timing := h.selectTiming()
	if timing.deadline <= 0 || timing.deadline >= protocol.LongRequestTimeout || timing.reserve <= 0 || timing.reserve >= timing.deadline {
		t.Fatalf("select timing %+v does not fit inside the %v client deadline", timing, protocol.LongRequestTimeout)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timing.deadline)
	defer cancel()
	budget := resolverBudget(ctx, true, timing.reserve)
	if budget <= selectTimeout || budget > timing.deadline-timing.reserve {
		t.Fatalf("live resolver budget %v does not leave the %v reserve inside the %v deadline", budget, timing.reserve, timing.deadline)
	}
	if file := resolverBudget(ctx, false, timing.reserve); file != selectTimeout {
		t.Fatalf("file-only resolver budget = %v, want %v", file, selectTimeout)
	}
	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	if spent := resolverBudget(expired, true, timing.reserve); spent > 0 {
		t.Fatalf("an exhausted deadline still granted the resolver %v", spent)
	}
	if !errors.Is(selectDeadlineError(context.DeadlineExceeded), errSelectionTimedOut) {
		t.Fatal("select deadline errors are not typed")
	}
}

// promptDecisionRoutes answers a select at once with its envelope, so the
// select reaches persistence well inside its deadline.
type promptDecisionRoutes struct {
	delegationRouteFake
	envelope route.Envelope
}

func (r *promptDecisionRoutes) Invoke(ctx context.Context, checkout, target string, timeout time.Duration, args []string) (route.Envelope, error) {
	if len(args) == 0 || args[0] != "select" {
		return r.delegationRouteFake.Invoke(ctx, checkout, target, timeout, args)
	}
	return r.envelope, nil
}

// A select whose outcome was committed before its deadline passed must never
// be reported as unsaved: the client learns that the outcome was saved, and
// the task shows the same outcome. The hook stands in for slow storage or
// scheduling that exhausts the deadline between the save and its readback.
// It stays serial: the save itself must land inside a 500ms deadline, and
// parallel tests' contention under the race detector can push it past that.
func TestCommittedSelectionIsNeverReportedUnsavedWhenTheDeadlinePassesBeforeReadback(t *testing.T) {
	for _, tc := range []struct {
		name      string
		envelope  route.Envelope
		wantState string
		wantKind  string
		wantError string
	}{
		{name: "completed", envelope: allowanceEnvelope(), wantState: "completed", wantKind: "selection_readback_failed", wantError: "was saved"},
		{name: "resolver-failed", envelope: route.Envelope{Schema: route.InvocationSchema, State: "failed", Diagnostics: []string{"resolver failed"}}, wantState: "failed", wantKind: "selection_readback_failed", wantError: "was saved"},
		// The saved refusal is itself the outcome, so its own error is returned.
		{name: "refused", envelope: route.Envelope{Schema: route.InvocationSchema, State: "completed", Output: []byte(`{}`)}, wantState: "refused", wantError: "route decision is not usable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, call, _ := serveSelection(t)
			defer h.Close()
			h.selectBounds = selectTiming{deadline: 500 * time.Millisecond, reserve: 100 * time.Millisecond}
			h.SetRoutes(&promptDecisionRoutes{envelope: tc.envelope})
			h.afterSelectionSaveForTest = func(ctx context.Context) { <-ctx.Done() }
			task := startSelectionTask(t, call, "saved-"+tc.name)
			selected := call(protocol.Request{Version: protocol.Version, Command: "select-worker", Space: "work", TaskID: task, Role: "worker", Cwd: t.TempDir()})
			if selected.Error == "" || selected.ErrorKind == "selection_timed_out" || strings.Contains(selected.Error, "no decision was saved") {
				t.Fatalf("a committed selection was reported as unsaved: %+v", selected)
			}
			if selected.ErrorKind != tc.wantKind || !strings.Contains(selected.Error, tc.wantError) {
				t.Fatalf("error kind %q, error %q; want kind %q containing %q", selected.ErrorKind, selected.Error, tc.wantKind, tc.wantError)
			}
			inspected := call(protocol.Request{Version: protocol.Version, Command: "inspect-task", Space: "work", TaskID: task})
			if inspected.Task == nil || inspected.Task.Selection == nil || inspected.Task.Selection.State != tc.wantState {
				t.Fatalf("the task does not show the committed %s selection: %+v", tc.wantState, inspected.Task)
			}
		})
	}
}
