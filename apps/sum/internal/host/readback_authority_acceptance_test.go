package host

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/hcclient"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type staticLaunchAuthority struct {
	account string
	host    string
	core    hcclient.CoreIdentity
}

func (s staticLaunchAuthority) VerifyLaunch(context.Context, store.WorkTask, hcclient.CoreIdentity) (launchAuthority, error) {
	core := s.core
	if core.ID == "" {
		core = hcclient.CoreIdentity{ID: "mock-core", Generation: 1}
	}
	host := s.host
	if host == "" {
		host = "mock-host"
	}
	return launchAuthority{Core: core, Host: host, Account: s.account}, nil
}

type readbackAuthorityFixture struct {
	host    *Host
	core    *socketHCCore
	task    store.WorkTask
	intent  store.WorkIntent
	request protocol.Request
	policy  string
	cwd     string
}

func newReadbackAuthorityFixture(t *testing.T) readbackAuthorityFixture {
	t.Helper()
	return newReadbackAuthorityFixtureWithStart(t, true)
}

func newReadbackAuthorityFixtureWithoutStart(t *testing.T) readbackAuthorityFixture {
	t.Helper()
	return newReadbackAuthorityFixtureWithStart(t, false)
}

func newReadbackAuthorityFixtureWithStart(t *testing.T, recordStart bool) readbackAuthorityFixture {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sum-rba-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	core := startSocketHCCore(t, dir)
	core.coreID = "mock-core"
	t.Setenv("HC_SOCKET", core.socket)
	t.Setenv("SUM_ACCOUNT_EVIDENCE", "mock-account")
	h, err := Open(filepath.Join(dir, "rt"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	h.SetHelper(filepath.Join(dir, "missing-helper"), "", "")
	h.launchAuthority = staticLaunchAuthority{account: "mock-account"}
	cwd := filepath.Join(dir, "checkout")
	if err = os.Mkdir(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	cwd, err = canonicalPath(cwd)
	if err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(dir, "policy.json")
	writeAuthorityGrantPolicy(t, policy, "grant-1", "mock-account")
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Readback authority", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := json.Marshal(map[string]string{"checkout": cwd, "host": "mock-host", "account": "mock-account", "grant": "grant-1", "role": "worker", "source": "test"})
	if err != nil {
		t.Fatal(err)
	}
	launch, err := json.Marshal(map[string]any{"harness": "grok", "executable": "grok", "command_argv": []string{"grok"}, "host": "mock-host"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.store.SaveSelection(ctx, "work", task.ID, store.Selection{Role: "worker", State: "completed", Source: "test", Template: "pin", Harness: "grok", Launch: launch, AdmissionAttempt: string(attempt), HelperState: "completed", PolicyPath: policy, Grant: "grant-1", Text: "readback authority selection"}); err != nil {
		t.Fatal(err)
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := h.store.BeginLaunch(ctx, "work", task.ID, store.LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: cwd, OriginalHost: "mock-host", OriginalAccount: "mock-account", OriginalCoreID: "mock-core", OriginalCoreGeneration: 1, CommandIdentity: store.CommandDigest([]string{"grok"})})
	if err != nil {
		t.Fatal(err)
	}
	if recordStart {
		if err = h.store.RecordLaunch(ctx, intent.ID, store.LaunchRecord{Kind: "started", Address: "t1", Host: "mock-host", Workspace: cwd, Account: "mock-account", Pending: true}); err != nil {
			t.Fatal(err)
		}
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	intent = task.Intents[0]
	core.seedTerminal(map[string]any{"name": intent.Name, "cwd": cwd, "argv": []string{"grok"}, "labels": map[string]any{"sum_task": fmt.Sprint(task.ID), "sum_attempt": fmt.Sprint(intent.Ordinal)}})
	req := protocol.Request{Space: "work", TaskID: task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, AccountEvidence: []string{"mock-account"}, Parentage: "no_parent", Cwd: cwd}
	return readbackAuthorityFixture{host: h, core: core, task: task, intent: intent, request: req, policy: policy, cwd: cwd}
}

func writeAuthorityGrantPolicy(t *testing.T, path, grant, account string) {
	t.Helper()
	body := []byte(`{"version":1,"task_grants":{"` + grant + `":{"task_id":"task-1","role":"worker","operation":"launch","account_context":"` + account + `"}}}`)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func publishReadbackAuthority(t *testing.T, fixture readbackAuthorityFixture) (store.WorkTask, error) {
	t.Helper()
	err := fixture.host.publishPending(context.Background(), fixture.request, fixture.task, fixture.intent, 1700000000000)
	seen, inspectErr := fixture.host.store.InspectTask(context.Background(), "work", fixture.task.ID, 1700000000000)
	if inspectErr != nil {
		t.Fatal(inspectErr)
	}
	return seen, err
}

func TestReadbackAuthorityAdoptsWriterOnlyWhenArgvWorkspaceAccountAndGrantMatch(t *testing.T) {
	fixture := newReadbackAuthorityFixture(t)
	seen, err := publishReadbackAuthority(t, fixture)
	if err != nil {
		t.Fatalf("matching readback authority was refused: %v", err)
	}
	if seen.Writer == nil || !seen.Writer.Claimed || seen.Writer.Address != "t1" {
		t.Fatalf("matching readback authority did not adopt the writer: %+v", seen.Writer)
	}
}

func TestReadbackAuthorityRefusesMissingOrDifferentObservations(t *testing.T) {
	empty := ""
	wrong := "/definitely/not/the/approved/workspace"
	for _, tc := range []struct {
		name   string
		mutate func(*readbackAuthorityFixture)
	}{
		{name: "argv missing", mutate: func(f *readbackAuthorityFixture) { f.core.observedArgv = []string{} }},
		{name: "argv differs", mutate: func(f *readbackAuthorityFixture) { f.core.observedArgv = []string{"other-worker"} }},
		{name: "workspace missing", mutate: func(f *readbackAuthorityFixture) { f.core.workspaceOverride = &empty }},
		{name: "workspace differs", mutate: func(f *readbackAuthorityFixture) { f.core.workspaceOverride = &wrong }},
		{name: "account missing", mutate: func(f *readbackAuthorityFixture) { f.host.launchAuthority = staticLaunchAuthority{account: ""} }},
		{name: "account differs", mutate: func(f *readbackAuthorityFixture) {
			f.host.launchAuthority = staticLaunchAuthority{account: "other-account"}
		}},
		{name: "template missing", mutate: func(f *readbackAuthorityFixture) { f.core.templateOmit = true }},
		{name: "template null", mutate: func(f *readbackAuthorityFixture) { f.core.templateNull = true }},
		{name: "template empty", mutate: func(f *readbackAuthorityFixture) {
			emptyTemplate := ""
			f.core.templateOverride = &emptyTemplate
		}},
		{name: "template differs", mutate: func(f *readbackAuthorityFixture) {
			other := "other-template"
			f.core.templateOverride = &other
		}},
		{name: "grant missing", mutate: func(f *readbackAuthorityFixture) {
			if err := os.WriteFile(f.policy, []byte(`{"version":1,"task_grants":{}}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "grant account differs", mutate: func(f *readbackAuthorityFixture) { writeAuthorityGrantPolicy(t, f.policy, "grant-1", "other-account") }},
		{name: "grant scope missing", mutate: func(f *readbackAuthorityFixture) {
			fields := map[string]string{}
			if err := json.Unmarshal([]byte(f.task.Selection.AdmissionAttempt), &fields); err != nil {
				t.Fatal(err)
			}
			delete(fields, "grant")
			encoded, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			f.task.Selection.AdmissionAttempt = string(encoded)
		}},
		{name: "grant scope differs", mutate: func(f *readbackAuthorityFixture) { f.task.Selection.Grant = "other-grant" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newReadbackAuthorityFixture(t)
			tc.mutate(&fixture)
			seen, err := publishReadbackAuthority(t, fixture)
			if err == nil {
				t.Fatal("missing or different readback authority was adopted")
			}
			if seen.Writer != nil && seen.Writer.Claimed {
				t.Fatalf("%s published a writer: %+v", tc.name, seen.Writer)
			}
			if !strings.Contains(err.Error(), "launch refused") && !strings.Contains(err.Error(), "authority") {
				t.Fatalf("%s error did not fail closed accurately: %v", tc.name, err)
			}
		})
	}
}

func TestAuthorityChangeBeforeDispatchRefusesBeforeTerminalRun(t *testing.T) {
	digest := "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	for _, tc := range []struct {
		name       string
		spend      string
		role       string
		profile    string
		grant      bool
		rewrite    string
		permission string
		want       string
	}{
		{name: "spend becomes pending", spend: "pending", want: "current grant is not usable"},
		{name: "reviewer limit changes", role: "reviewer", profile: "grok-4-7-high-worker", want: "current grant does not match the role"},
		{name: "grant authority is revoked", grant: true, rewrite: `{"version":1,"task_grants":{"grant-1":{"task_id":"task-1","role":"worker","operation":"launch","account_context":"mock-account","revoked":true}}}`, want: "current grant is not usable"},
		{name: "permission posture changes", permission: "broader-permission", want: "argv does not match the verified launch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "sum-preauth-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			core := startSocketHCCore(t, dir)
			t.Setenv("HC_SOCKET", core.socket)
			t.Setenv("SUM_ACCOUNT_EVIDENCE", "mock-account")
			xdg := filepath.Join(dir, "xdg")
			if err = os.MkdirAll(filepath.Join(xdg, "herdr-core", "templates"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("XDG_CONFIG_HOME", xdg)
			h, err := Open(filepath.Join(dir, "rt"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Close() })
			ctx := context.Background()
			const now int64 = 1700000000000
			task, err := h.store.CreateTask(ctx, "work", "create", "Authority change", "on-request", now)
			if err != nil {
				t.Fatal(err)
			}
			task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
			if err != nil {
				t.Fatal(err)
			}
			policy := filepath.Join(dir, "policy.json")
			policyBody := `{"version":1,"task_grants":{"grant-1":{"task_id":"task-1","role":"worker","operation":"launch","account_context":"mock-account"}}}`
			if err = os.WriteFile(policy, []byte(policyBody), 0o600); err != nil {
				t.Fatal(err)
			}
			role := tc.role
			if role == "" {
				role = "worker"
			}
			grant := ""
			if tc.grant {
				grant = "grant-1"
			}
			launch, err := json.Marshal(map[string]any{"harness": "grok", "executable": "grok", "command_argv": []string{"grok"}, "launch_digest": digest, "template_revision": "template-rev", "effective_permission": "approved-permission", "permission_posture": "requested", "host": "mock-host"})
			if err != nil {
				t.Fatal(err)
			}
			attempt, err := json.Marshal(map[string]string{"host": "mock-host", "account": "mock-account", "grant": grant, "role": role, "template": "pin", "task": "task-1"})
			if err != nil {
				t.Fatal(err)
			}
			selection := store.Selection{Role: role, State: "completed", Template: "pin", Harness: "grok", Spend: tc.spend, Grant: grant, Launch: launch, AdmissionAttempt: string(attempt), HelperState: "completed", PolicyPath: policy, Text: "authority change selection"}
			if _, err = h.store.SaveSelection(ctx, "work", task.ID, selection); err != nil {
				t.Fatal(err)
			}
			if tc.rewrite != "" {
				if err = os.WriteFile(policy, []byte(tc.rewrite), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			permission := tc.permission
			if permission == "" {
				permission = "approved-permission"
			}
			inspected, err := json.Marshal(map[string]any{"launch_digest": digest, "template_revision": "template-rev", "harness": "grok", "executable": "grok", "command_argv": []string{"grok"}, "effective_permission": permission, "permission_posture": "requested"})
			if err != nil {
				t.Fatal(err)
			}
			h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{{Schema: route.InvocationSchema, State: "completed", Output: inspected}}})
			profile := tc.profile
			if profile == "" {
				profile = "pin"
			}
			checkout := filepath.Join(dir, "checkout")
			if err = os.Mkdir(checkout, 0o700); err != nil {
				t.Fatal(err)
			}
			_, err = h.launchWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Profile: profile, Harness: "grok", Argv: []string{"grok"}, AccountEvidence: []string{"mock-account"}, Parentage: "no_parent", Cwd: checkout}, now, "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("authority change error=%v want substring %q", err, tc.want)
			}
			seen, inspectErr := h.store.InspectTask(ctx, "work", task.ID, now)
			if inspectErr != nil {
				t.Fatal(inspectErr)
			}
			if len(seen.Intents) != 0 {
				t.Fatalf("authority change created a launch intent: %+v", seen.Intents)
			}
			if core.methodCount("terminal.run") != 0 {
				t.Fatalf("authority change reached terminal.run: %+v", core.methodParam("terminal.run"))
			}
		})
	}
}
