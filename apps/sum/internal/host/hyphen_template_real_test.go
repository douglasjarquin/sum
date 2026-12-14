package host

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func TestHyphenLeadingTemplateSelectionAndPrivateCommandVerification(t *testing.T) {
	repo, binary := realResolverRepo(t)
	dir, err := os.MkdirTemp("/tmp", "sum-hyphen-template-")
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
	if out, err := exec.Command("git", "init", "-q", checkout).CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", out, err)
	}
	worker := filepath.Join(dir, "grok")
	if err = os.WriteFile(worker, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	names := []string{"pin", "-build"}
	for _, name := range names {
		template := "---\ncommand: '" + worker + "' --permission-mode bypassPermissions\nsubmit: enter\n---\nSynthetic fixture.\n"
		if err = os.WriteFile(filepath.Join(templates, name+".md"), []byte(template), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	type inspection struct {
		Executable          string `json:"executable"`
		Permission          string `json:"permission"`
		EffectivePermission string `json:"effective_permission"`
		PermissionPosture   string `json:"permission_posture"`
		LaunchDigest        string `json:"launch_digest"`
	}
	policyTemplates := map[string]any{}
	for _, name := range names {
		inspectOut, err := exec.Command(binary, "inspect", "--templates-dir", templates, "--launch-cwd", checkout, "--", name).Output()
		if err != nil {
			t.Fatalf("inspect fixture template %q: %v", name, err)
		}
		var inspected inspection
		if json.Unmarshal(inspectOut, &inspected) != nil || inspected.Executable == "" || inspected.Permission == "" || inspected.LaunchDigest == "" {
			t.Fatalf("inspect fixture output for %q: %s", name, inspectOut)
		}
		policyTemplates[name] = map[string]any{
			"capabilities": []string{},
			"quality":      3,
			"approved": map[string]any{
				"executable":           inspected.Executable,
				"permission":           inspected.Permission,
				"effective_permission": inspected.EffectivePermission,
				"permission_posture":   inspected.PermissionPosture,
				"launch_digest":        inspected.LaunchDigest,
			},
		}
	}
	policyBody := map[string]any{
		"version":   1,
		"templates": policyTemplates,
		"roles":     map[string]any{"build": map[string]any{"preference": names, "fallback": "none"}},
	}
	encoded, err := json.Marshal(policyBody)
	if err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(dir, "policy.json")
	if err = os.WriteFile(policy, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := Open(filepath.Join(dir, "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	h.SetHelper(repo, "", "")

	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			const now int64 = 1700000000000
			task, err := h.store.CreateTask(ctx, "work", "create-"+name, "Template "+name, "on-request", now)
			if err != nil {
				t.Fatal(err)
			}
			task, err = h.store.StartTask(ctx, "work", task.ID, now)
			if err != nil {
				t.Fatal(err)
			}
			selected, err := h.selectWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Role: "build", Pin: name, Cwd: checkout, PolicyPath: policy}, now)
			if err != nil {
				t.Fatalf("select template %q through host: %v", name, err)
			}
			if selected.Selection == nil || selected.Selection.Template != name || selected.Selection.State != "completed" {
				t.Fatalf("host selection for %q: %+v", name, selected.Selection)
			}
			bindReq := protocol.Request{Space: "work", TaskID: task.ID, Role: "build", Cwd: checkout}
			if err = h.bindPrivateCommand(ctx, &bindReq, selected.Selection); err != nil {
				t.Fatalf("verify private command for template %q through host: %v", name, err)
			}
			if len(bindReq.InspectedArgv) == 0 || bindReq.InspectedArgv[0] == "" || bindReq.InspectedHarness != "grok" {
				t.Fatalf("verified private command for %q: argv=%v harness=%q", name, bindReq.InspectedArgv, bindReq.InspectedHarness)
			}
		})
	}
}
