package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
	"github.com/douglasjarquin/sum/apps/sum/internal/hcclient"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestHyphenLeadingTemplateSelectionAndPrivateCommandVerification(t *testing.T) {
	repo, binary := realResolverRepo(t)
	dir, err := os.MkdirTemp("/tmp", "sum-hyphen-template-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	policyCheckout := filepath.Join(dir, "policy-checkout")
	xdg := filepath.Join(dir, "xdg")
	templates := filepath.Join(xdg, "herdr-core", "templates")
	t.Setenv("XDG_CONFIG_HOME", xdg)
	for _, path := range []string{policyCheckout, templates} {
		if err = os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("git", "init", "-q", policyCheckout).CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", out, err)
	}
	policyCheckout, err = canonicalPath(policyCheckout)
	if err != nil {
		t.Fatal(err)
	}
	worker := filepath.Join(dir, "grok")
	if err = exectest.WriteFile(worker, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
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
		inspectOut, err := exec.Command(binary, "inspect", "--templates-dir", templates, "--launch-cwd", policyCheckout, "--", name).Output()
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
			checkout := filepath.Join(dir, "checkout-"+name)
			if err := os.Mkdir(checkout, 0o700); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command("git", "init", "-q", checkout).CombinedOutput(); err != nil {
				t.Fatalf("git init template checkout %q: %s %v", name, out, err)
			}
			checkout, err := canonicalPath(checkout)
			if err != nil {
				t.Fatal(err)
			}
			const now int64 = 1700000000000
			task, err := h.store.CreateTask(ctx, "work", "create-"+name, "Template "+name, "on-request", now)
			if err != nil {
				t.Fatal(err)
			}
			task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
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
			coreDir, err := os.MkdirTemp(dir, "core-")
			if err != nil {
				t.Fatal(err)
			}
			core := startSocketHCCore(t, coreDir)
			configureSocketCore(core, "hyphen-core", "t1")
			t.Setenv("HC_SOCKET", core.socket)
			spec := store.LaunchSpec{Profile: name, Harness: selected.Selection.Harness, Argv: []string{name}, Parentage: "no_parent", Cwd: checkout, OriginalCoreID: "hyphen-core", OriginalCoreGeneration: 1, TemplateVerified: true, VerifiedHarness: bindReq.InspectedHarness, VerifiedCommand: bindReq.InspectedExecutable, CommandIdentity: store.CommandDigest(bindReq.InspectedArgv)}
			intent, err := h.store.BeginLaunch(ctx, "work", task.ID, spec)
			if err != nil {
				t.Fatalf("store launch validation for verified template %q: %v", name, err)
			}
			args, err := hcclient.Command(spec, intent.Name, task.ID, intent.Ordinal)
			if err != nil {
				t.Fatalf("HC launch argv for verified template %q: %v", name, err)
			}
			separator := -1
			for i, arg := range args {
				if arg == "--" {
					separator = i
					break
				}
			}
			if separator < 0 || separator+1 >= len(args) || args[separator+1] != name {
				t.Fatalf("HC launch argv did not separate positional template %q: %v", name, args)
			}
			record, err := (realLauncher{}).boundLaunch(ctx, spec, intent, task.ID)
			if err != nil {
				t.Fatalf("terminal.run launch for verified template %q: %v", name, err)
			}
			if record.Kind != "started" || record.Address != "t1" {
				t.Fatalf("terminal.run launch record for %q: %+v", name, record)
			}
			runParams := core.methodParam("terminal.run")
			runArgv, _ := runParams["argv"].([]any)
			if len(runArgv) != 1 || runArgv[0] != name {
				t.Fatalf("terminal.run argv for %q: %+v", name, runParams["argv"])
			}
		})
	}

	unverifiedTask, err := h.store.CreateTask(context.Background(), "work", "create-unverified-hyphen", "Unverified hyphen argv", "on-request", 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	unverifiedTask, err = startStoreTaskForTest(h.store, context.Background(), "work", unverifiedTask.ID, 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.store.BeginLaunch(context.Background(), "work", unverifiedTask.ID, store.LaunchSpec{Profile: "manual", Harness: "grok", Argv: []string{"-build"}, Parentage: "no_parent", Cwd: policyCheckout})
	if !errors.Is(err, store.ErrLaunchRefused) {
		t.Fatalf("unverified hyphen-leading fixed argv was accepted: %v", err)
	}
}
