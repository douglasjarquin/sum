package host

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// fakeRemainderBin writes a stand-in Remainder executable that logs its
// arguments and HOME, prints envelope, and exits with code. It never reads
// credentials or contacts a provider.
func fakeRemainderBin(t *testing.T, envelope []byte, code int) (string, string) {
	t.Helper()
	dir := t.TempDir()
	output := filepath.Join(dir, "envelope.json")
	if err := os.WriteFile(output, envelope, 0o600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\nprintf 'args=%s home=%s\\n' \"$*\" \"$HOME\" >> '" + log + "'\ncat '" + output + "'\nexit " + string(rune('0'+code)) + "\n"
	bin := filepath.Join(dir, "remainder")
	if err := exectest.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

func setUnknownQuota(t *testing.T, policy, value string) {
	t.Helper()
	raw, err := os.ReadFile(policy)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err = json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	body["roles"].(map[string]any)["build"].(map[string]any)["unknown_quota"] = value
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(policy, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}

// selectLikeThread issues the exact select request shape that the Thread
// delegate_task tool and routine synthesis admission build: no operator
// Remainder files, only the routing inputs.
func selectLikeThread(t *testing.T, fixture remainderRealFixture, title, operation string) (store.WorkTask, error) {
	t.Helper()
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := fixture.host.store.CreateTask(ctx, "work", "create-"+title, title, "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(fixture.host.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fixture.host.selectWorker(ctx, protocol.Request{Command: "select-worker", Space: "work", TaskID: task.ID, Role: "build", Cwd: fixture.checkout, PolicyPath: fixture.policy, Operation: operation}, now)
	inspected, inspectErr := fixture.host.store.InspectTask(ctx, "work", task.ID, now)
	if inspectErr != nil {
		t.Fatal(inspectErr)
	}
	return inspected, err
}

func remainderViews(t *testing.T, selection *store.Selection) []route.RemainderContext {
	t.Helper()
	if selection == nil || len(selection.Remainder) == 0 {
		return nil
	}
	var views []route.RemainderContext
	if err := json.Unmarshal(selection.Remainder, &views); err != nil {
		t.Fatal(err)
	}
	return views
}

func TestHostConfiguredRemainderGivesThreadSelectionFreshUsageEvidence(t *testing.T) {
	bin, log := fakeRemainderBin(t, remainderEnvelope(t, nil), 0)
	t.Setenv("SUM_REMAINDER_BIN", bin)
	fixture := newRemainderRealFixture(t)
	task, err := selectLikeThread(t, fixture, "thread-delegation", "")
	if err != nil {
		t.Fatalf("Thread-shaped selection with host Remainder configured: %v (selection %+v)", err, task.Selection)
	}
	views := remainderViews(t, task.Selection)
	if task.Selection.State != "completed" || len(views) != 1 {
		t.Fatalf("Thread-shaped selection carried no usage evidence: %+v", task.Selection)
	}
	view := views[0]
	if view.Outcome != "fresh" || view.Value != "defined" || view.Remaining != "75" || view.Unit != "percent" || view.RemainingUnknown {
		t.Fatalf("live usage evidence projection: %+v", view)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("host selection never invoked the configured Remainder: %v", err)
	}
	if !strings.Contains(string(calls), "--provider grok --profile default --format json-v2") {
		t.Fatalf("Remainder was not collected for the approved grok context: %s", calls)
	}
	if home := os.Getenv("HOME"); home != "" && !strings.Contains(string(calls), "home="+home+"\n") {
		t.Fatalf("Remainder did not receive the host HOME for its default credential context: %s", calls)
	}
}

func TestHostConfiguredRemainderOutageStaysUnknownForRoutineSynthesisSelection(t *testing.T) {
	bin, _ := fakeRemainderBin(t, nil, 1)
	t.Setenv("SUM_REMAINDER_BIN", bin)
	fixture := newRemainderRealFixture(t)
	setUnknownQuota(t, fixture.policy, "allow")
	task, err := selectLikeThread(t, fixture, "routine-synthesis", "")
	if err != nil {
		t.Fatalf("a meter outage must be missing evidence, not a selection failure: %v", err)
	}
	views := remainderViews(t, task.Selection)
	if task.Selection.State != "completed" || len(views) != 1 {
		t.Fatalf("outage selection: %+v", task.Selection)
	}
	if view := views[0]; view.Value != "unknown" || !view.RemainingUnknown || view.Remaining != "" || view.CurrentZero || view.Exhausted {
		t.Fatalf("meter outage was not projected as unknown: %+v", view)
	}
}

func TestHostConfiguredRemainderOutageNeverSatisfiesUnknownQuotaDeny(t *testing.T) {
	bin, _ := fakeRemainderBin(t, nil, 1)
	t.Setenv("SUM_REMAINDER_BIN", bin)
	fixture := newRemainderRealFixture(t)
	task, err := selectLikeThread(t, fixture, "deny", "")
	if task.Selection == nil || task.Selection.State == "completed" {
		t.Fatalf("unknown evidence satisfied an unknown_quota deny policy: %v %+v", err, task.Selection)
	}
}

func TestHostWithoutRemainderKeepsThreadSelectionUsageUnknown(t *testing.T) {
	t.Setenv("SUM_REMAINDER_BIN", "")
	fixture := newRemainderRealFixture(t)
	setUnknownQuota(t, fixture.policy, "allow")
	task, err := selectLikeThread(t, fixture, "unconfigured", "")
	if err != nil {
		t.Fatalf("unconfigured selection: %v", err)
	}
	for _, view := range remainderViews(t, task.Selection) {
		if !view.RemainingUnknown || view.Value == "defined" {
			t.Fatalf("unconfigured host fabricated usage evidence: %+v", view)
		}
	}
}
