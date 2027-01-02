package host

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
)

type remainderRealFixture struct {
	repo      string
	dir       string
	checkout  string
	templates string
	policy    string
	host      *Host
}

func newRemainderRealFixture(t *testing.T) remainderRealFixture {
	t.Helper()
	repo, binary := realResolverRepo(t)
	dir, err := os.MkdirTemp("/tmp", "sum-rem-real-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	checkout := filepath.Join(dir, "checkout")
	xdg := filepath.Join(dir, "xdg")
	templates := filepath.Join(xdg, "herdr-core", "templates")
	t.Setenv("XDG_CONFIG_HOME", xdg)
	for _, path := range []string{checkout, templates} {
		if err = os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	gitInit := exec.Command("git", "-C", checkout, "init")
	if initOut, initErr := gitInit.CombinedOutput(); initErr != nil {
		t.Fatalf("initialize checkout: %v %s", initErr, initOut)
	}
	worker := filepath.Join(dir, "grok")
	if err = exectest.WriteFile(worker, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	template := "---\ncommand: '" + worker + "' --permission-mode bypassPermissions\nsubmit: enter\n---\nSynthetic fixture.\n"
	if err = os.WriteFile(filepath.Join(templates, "pin.md"), []byte(template), 0o600); err != nil {
		t.Fatal(err)
	}
	inspectOut, err := exec.Command(binary, "inspect", "--templates-dir", templates, "--launch-cwd", checkout, "--", "pin").Output()
	if err != nil {
		t.Fatalf("inspect fixture template: %v", err)
	}
	var inspected struct {
		Executable          string `json:"executable"`
		Permission          string `json:"permission"`
		EffectivePermission string `json:"effective_permission"`
		PermissionPosture   string `json:"permission_posture"`
		LaunchDigest        string `json:"launch_digest"`
	}
	if json.Unmarshal(inspectOut, &inspected) != nil || inspected.Executable == "" || inspected.Permission == "" || inspected.LaunchDigest == "" {
		t.Fatalf("inspect fixture output: %s", inspectOut)
	}
	policy := filepath.Join(dir, "policy.json")
	policyBody := map[string]any{
		"version": 1,
		"templates": map[string]any{
			"pin": map[string]any{
				"capabilities": []string{},
				"quality":      3,
				"approved": map[string]any{
					"executable":           inspected.Executable,
					"permission":           inspected.Permission,
					"effective_permission": inspected.EffectivePermission,
					"permission_posture":   inspected.PermissionPosture,
					"launch_digest":        inspected.LaunchDigest,
				},
				"allowance": map[string]any{"provider": "grok", "context": "default", "windows": []string{"credits"}},
			},
		},
		"roles": map[string]any{"build": map[string]any{"preference": []string{"pin"}, "fallback": "none", "unknown_quota": "deny"}},
	}
	encoded, err := json.Marshal(policyBody)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(policy, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := Open(filepath.Join(dir, "rt"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	h.SetHelper(repo, "", "")
	return remainderRealFixture{repo: repo, dir: dir, checkout: checkout, templates: templates, policy: policy, host: h}
}

func remainderEnvelope(t *testing.T, mutate func(map[string]any, map[string]any)) []byte {
	t.Helper()
	observed := time.Now().UTC().Format(time.RFC3339)
	observation := map[string]any{
		"schema_version": "v1",
		"provider":       "grok",
		"profile":        "default",
		"account":        map[string]any{"binding": "verified", "last_observed": "fixture-account"},
		"source":         map[string]any{"kind": "fixture", "name": "fixture-source"},
		"observed_at":    observed,
		"freshness":      "fresh",
		"outcome":        "complete",
		"windows": []any{map[string]any{
			"id": "credits", "scope": "account", "unit": "percent",
			"limits": []any{map[string]any{"id": "remaining", "field": "remaining", "state": "defined", "amount": 75}},
		}},
	}
	envelope := map[string]any{
		"schema_version": "v2",
		"outcome":        "complete",
		"observations":   []any{observation},
		"observation_metadata": []any{map[string]any{
			"provider": "grok", "profile": "default", "observed_at": observed,
			"source_binding": map[string]any{"status": "established", "reference": "sbv1_" + strings.Repeat("a", 64)},
			"windows":        map[string]any{},
		}},
		"diagnostics": []any{},
	}
	if mutate != nil {
		mutate(envelope, observation)
	}
	encoded, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func selectWithRemainderEvidence(t *testing.T, fixture remainderRealFixture, title string, evidence []byte) (route.RemainderContext, []string) {
	t.Helper()
	path := filepath.Join(fixture.dir, title+".json")
	if err := os.WriteFile(path, evidence, 0o600); err != nil {
		t.Fatal(err)
	}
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
	task, err = fixture.host.selectWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Role: "build", Cwd: fixture.checkout, PolicyPath: fixture.policy, Remainder: []string{path}}, now)
	if err != nil {
		t.Fatalf("select with remainder evidence: %v", err)
	}
	t.Logf("selection template=%q state=%q helper=%q reasons=%v remainder=%s", task.Selection.Template, task.Selection.State, task.Selection.HelperState, task.Selection.Reasons, task.Selection.Remainder)
	if task.Selection == nil || len(task.Selection.Remainder) == 0 {
		t.Fatalf("selection did not retain remainder projection: %+v", task.Selection)
	}
	var views []route.RemainderContext
	if err = json.Unmarshal(task.Selection.Remainder, &views); err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 {
		t.Fatalf("remainder projection count: %+v", views)
	}
	var poolKeys []string
	if len(task.Selection.PoolKeys) > 0 {
		if err = json.Unmarshal(task.Selection.PoolKeys, &poolKeys); err != nil {
			t.Fatal(err)
		}
	}
	return views[0], poolKeys
}

func TestRealRemainderJSONV2ExactAccountContextProjectsThroughHostSelection(t *testing.T) {
	fixture := newRemainderRealFixture(t)
	view, poolKeys := selectWithRemainderEvidence(t, fixture, "success", remainderEnvelope(t, nil))
	if view.Outcome != "fresh" || view.Value != "defined" || view.Remaining != "75" || view.Unit != "percent" || view.Account != "verified" || view.Source != "sbv1_"+strings.Repeat("a", 64) || view.RemainingUnknown || view.CurrentZero {
		t.Fatalf("exact remainder projection: %+v", view)
	}
	if len(poolKeys) == 0 {
		t.Fatalf("exact remainder projection did not retain derived pool keys: %+v", view)
	}
}

func TestRealRemainderJSONV2AdverseContextStaysUnknownNeverZeroOrUnlimited(t *testing.T) {
	fixture := newRemainderRealFixture(t)
	cases := []struct {
		name   string
		mutate func(map[string]any, map[string]any)
	}{
		{name: "account-mismatch", mutate: func(_ map[string]any, observation map[string]any) {
			observation["account"] = map[string]any{"binding": "mismatch", "last_observed": "other-account"}
		}},
		{name: "missing-quota-field", mutate: func(_ map[string]any, observation map[string]any) {
			observation["windows"].([]any)[0].(map[string]any)["limits"] = []any{}
		}},
		{name: "wrong-quota-window", mutate: func(_ map[string]any, observation map[string]any) {
			observation["windows"].([]any)[0].(map[string]any)["id"] = "other"
		}},
		{name: "partial-missing-quota", mutate: func(_ map[string]any, observation map[string]any) {
			observation["outcome"] = "partial"
			observation["windows"].([]any)[0].(map[string]any)["limits"] = []any{}
		}},
		{name: "stale-missing-quota", mutate: func(_ map[string]any, observation map[string]any) {
			observation["freshness"] = "stale"
			observation["windows"].([]any)[0].(map[string]any)["limits"] = []any{}
		}},
		{name: "exhausted-wrong-window", mutate: func(_ map[string]any, observation map[string]any) {
			window := observation["windows"].([]any)[0].(map[string]any)
			window["id"] = "other"
			window["limits"] = []any{map[string]any{"id": "remaining", "field": "remaining", "state": "zero", "amount": 0}}
		}},
		{name: "incompatible-observation", mutate: func(_ map[string]any, observation map[string]any) {
			observation["schema_version"] = "v0"
		}},
		{name: "unavailable-envelope", mutate: func(envelope map[string]any, _ map[string]any) {
			envelope["outcome"] = "unavailable"
			envelope["observations"] = []any{}
			envelope["observation_metadata"] = []any{}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			view, _ := selectWithRemainderEvidence(t, fixture, strings.ReplaceAll(tc.name, "-", "_"), remainderEnvelope(t, tc.mutate))
			if view.Value != "unknown" || !view.RemainingUnknown || view.Remaining == "0" || view.Value == "zero" || view.Value == "unlimited" || view.CurrentZero {
				t.Fatalf("adverse remainder context was not unknown: %+v", view)
			}
		})
	}
}
