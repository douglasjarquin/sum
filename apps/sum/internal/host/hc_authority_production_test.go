package host

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/hcclient"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type authorityCoreFixture struct {
	socket  string
	coreID  string
	version string
	methods []string
	hello   chan struct{}
}

func startAuthorityCore(t *testing.T, dir, coreID, version string, generation int, methods []string) authorityCoreFixture {
	t.Helper()
	fixture := authorityCoreFixture{socket: filepath.Join(dir, "core.sock"), coreID: coreID, version: version, methods: methods, hello: make(chan struct{}, 32)}
	listener, err := net.Listen("unix", fixture.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				dec := json.NewDecoder(conn)
				enc := json.NewEncoder(conn)
				for {
					var req struct {
						ID     int             `json:"id"`
						Method string          `json:"method"`
						Params json.RawMessage `json:"params"`
					}
					if dec.Decode(&req) != nil {
						return
					}
					if req.Method != "hello" {
						_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"message": "unexpected method"}})
						continue
					}
					fixture.hello <- struct{}{}
					_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"generation": generation, "version": version, "core": map[string]any{"id": coreID}, "methods": methods, "framed": false, "features": []string{}}})
				}
			}()
		}
	}()
	return fixture
}

func authorityTestHost(t *testing.T, dir, socket, accounts string) *Host {
	t.Helper()
	t.Setenv("HC_SOCKET", socket)
	t.Setenv("SUM_ACCOUNT_EVIDENCE", accounts)
	h, err := Open(filepath.Join(dir, "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func authorityLaunchTask(selection *store.Selection) store.WorkTask {
	return store.WorkTask{ID: 1, Selection: selection}
}

func verifyAuthority(t *testing.T, h *Host, task store.WorkTask, core hcclient.CoreIdentity) (launchAuthority, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return h.launchAuthority.VerifyLaunch(ctx, task, core)
}

func TestProductionLaunchAuthorityWiredByOpenAndVerifiesLocalBinding(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-prod-auth-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	fixture := startAuthorityCore(t, dir, "core-1", "0.1.23", 1, []string{"terminal.run", "terminal.get"})
	h := authorityTestHost(t, dir, fixture.socket, "work-account")
	if h.launchAuthority == nil {
		t.Fatal("production host has no launch authority verifier")
	}
	if _, ok := h.launchAuthority.(productionLaunchAuthority); !ok {
		t.Fatalf("production verifier type: %T", h.launchAuthority)
	}
	machine, err := localMachineIdentity()
	if err != nil {
		t.Fatal(err)
	}
	attempt, _ := json.Marshal(map[string]string{"host": machine})
	task := authorityLaunchTask(&store.Selection{AdmissionAttempt: string(attempt)})
	core := hcclient.CoreIdentity{ID: "core-1", Generation: 1}
	authority, err := verifyAuthority(t, h, task, core)
	if err != nil {
		t.Fatal(err)
	}
	if authority.Core != core || authority.Host != machine || authority.Account != "work-account" {
		t.Fatalf("authority: %+v machine %q", authority, machine)
	}
}

func TestProductionLaunchAuthorityRejectsInvalidStaleForeignAndUnverifiedCores(t *testing.T) {
	for _, tc := range []struct {
		name       string
		serverID   string
		verifyID   string
		version    string
		generation int
	}{
		{"foreign", "other-core", "core-1", "0.1.23", 1},
		{"stale", "replacement-core", "core-1", "0.1.23", 1},
		{"empty identity", "", "core-1", "0.1.23", 1},
		{"wrong generation", "core-1", "core-1", "0.1.23", 2},
		{"unverified version", "core-1", "core-1", "0.1.13", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "sum-prod-auth-core-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			fixture := startAuthorityCore(t, dir, tc.serverID, tc.version, tc.generation, []string{"terminal.run", "terminal.get"})
			h := authorityTestHost(t, dir, fixture.socket, "work-account")
			if _, err = verifyAuthority(t, h, authorityLaunchTask(nil), hcclient.CoreIdentity{ID: tc.verifyID, Generation: 1}); err == nil {
				t.Fatal("invalid core was accepted")
			}
		})
	}
	t.Run("missing socket", func(t *testing.T) {
		dir, err := os.MkdirTemp("/tmp", "sum-prod-auth-missing-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		h := authorityTestHost(t, dir, filepath.Join(dir, "missing.sock"), "work-account")
		if _, err = verifyAuthority(t, h, authorityLaunchTask(nil), hcclient.CoreIdentity{ID: "core-1", Generation: 1}); err == nil {
			t.Fatal("missing core was accepted")
		}
	})
	t.Run("empty input identity", func(t *testing.T) {
		dir, err := os.MkdirTemp("/tmp", "sum-prod-auth-empty-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		fixture := startAuthorityCore(t, dir, "core-1", "0.1.23", 1, []string{"terminal.run", "terminal.get"})
		h := authorityTestHost(t, dir, fixture.socket, "work-account")
		if _, err = verifyAuthority(t, h, authorityLaunchTask(nil), hcclient.CoreIdentity{}); err == nil {
			t.Fatal("empty input core was accepted")
		}
	})
}

func TestProductionLaunchAuthorityRejectsMachineMismatchInconsistencyAndRemoteNames(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-prod-auth-machine-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	fixture := startAuthorityCore(t, dir, "core-1", "0.1.23", 1, []string{"terminal.run", "terminal.get"})
	h := authorityTestHost(t, dir, fixture.socket, "work-account")
	machine, err := localMachineIdentity()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		launch  string
		attempt map[string]string
	}{
		{"mismatch", "", map[string]string{"host": machine + "-other"}},
		{"machine key mismatch", "", map[string]string{"machine": machine + "-other"}},
		{"remote", "", map[string]string{"host": "remote/t7"}},
		{"empty remote", "", map[string]string{"host": "/"}},
		{"inconsistent", `{"host":"` + machine + `-other"}`, map[string]string{"host": machine}},
		{"empty machine", "", map[string]string{"machine": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempt, _ := json.Marshal(tc.attempt)
			selection := &store.Selection{AdmissionAttempt: string(attempt)}
			if tc.launch != "" {
				selection.Launch = json.RawMessage(tc.launch)
			}
			if _, err = verifyAuthority(t, h, authorityLaunchTask(selection), hcclient.CoreIdentity{ID: "core-1", Generation: 1}); err == nil {
				t.Fatal("invalid machine was accepted")
			}
		})
	}
}

func TestProductionLaunchAuthorityAccountEvidenceFailsClosed(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-prod-auth-account-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	fixture := startAuthorityCore(t, dir, "core-1", "0.1.23", 1, []string{"terminal.run", "terminal.get"})
	core := hcclient.CoreIdentity{ID: "core-1", Generation: 1}
	selectionWithAccount := func(account string) *store.Selection {
		attempt, _ := json.Marshal(map[string]string{"account": account})
		return &store.Selection{AdmissionAttempt: string(attempt)}
	}
	for _, tc := range []struct {
		name       string
		configured string
		selection  *store.Selection
		want       string
		wantErr    bool
	}{
		{"empty configured", "", nil, "", true},
		{"single configured", "work-account", nil, "work-account", false},
		{"multiple without selection", "work-account,other-account", nil, "", true},
		{"selected configured", "work-account,other-account", selectionWithAccount("other-account"), "other-account", false},
		{"selected unconfigured", "work-account", selectionWithAccount("other-account"), "", true},
		{"multiple selected", "work-account,other-account", selectionWithAccount("work-account,other-account"), "", true},
		{"empty selected", "work-account", selectionWithAccount(""), "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := authorityTestHost(t, dir, fixture.socket, tc.configured)
			authority, err := verifyAuthority(t, h, authorityLaunchTask(tc.selection), core)
			if tc.wantErr {
				if err == nil {
					t.Fatal("invalid account authority was accepted")
				}
				return
			}
			if err != nil || authority.Account != tc.want {
				t.Fatalf("authority %+v error %v", authority, err)
			}
		})
	}
}

func TestProductionLaunchAuthorityUsesSelectedGrantAccount(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-prod-auth-grant-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	fixture := startAuthorityCore(t, dir, "core-1", "0.1.23", 1, []string{"terminal.run", "terminal.get"})
	h := authorityTestHost(t, dir, fixture.socket, "work-account,other-account")
	policy := filepath.Join(dir, "policy.json")
	body := []byte(`{"version":1,"task_grants":{"grant-1":{"task_id":"task-1","role":"worker","template":"pin","operation":"launch","account_context":"other-account"}}}`)
	if err = os.WriteFile(policy, body, 0600); err != nil {
		t.Fatal(err)
	}
	selection := &store.Selection{Grant: "grant-1", PolicyPath: policy}
	authority, err := verifyAuthority(t, h, authorityLaunchTask(selection), hcclient.CoreIdentity{ID: "core-1", Generation: 1})
	if err != nil || authority.Account != "other-account" {
		t.Fatalf("grant authority %+v error %v", authority, err)
	}
	matchingAttempt, _ := json.Marshal(map[string]string{"account": "other-account"})
	selection.AdmissionAttempt = string(matchingAttempt)
	if _, err = verifyAuthority(t, h, authorityLaunchTask(selection), hcclient.CoreIdentity{ID: "core-1", Generation: 1}); err != nil {
		t.Fatalf("matching selected and grant accounts were refused: %v", err)
	}
	conflictingAttempt, _ := json.Marshal(map[string]string{"account": "work-account"})
	selection.AdmissionAttempt = string(conflictingAttempt)
	if _, err = verifyAuthority(t, h, authorityLaunchTask(selection), hcclient.CoreIdentity{ID: "core-1", Generation: 1}); err == nil {
		t.Fatal("conflicting selected and grant accounts were accepted")
	}
	selection.AdmissionAttempt = ""
	h.SetAccountEvidence("work-account")
	if _, err = verifyAuthority(t, h, authorityLaunchTask(selection), hcclient.CoreIdentity{ID: "core-1", Generation: 1}); err == nil {
		t.Fatal("unconfigured grant account was accepted")
	}
	h.SetAccountEvidence("work-account,other-account")
	mismatched := []byte(`{"version":1,"task_grants":{"grant-1":{"task_id":"task-2","role":"worker","template":"pin","operation":"launch","account_context":"other-account"}}}`)
	if err = os.WriteFile(policy, mismatched, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = verifyAuthority(t, h, authorityLaunchTask(selection), hcclient.CoreIdentity{ID: "core-1", Generation: 1}); err == nil {
		t.Fatal("mismatched grant account authority was accepted")
	}
	if err = os.WriteFile(policy, []byte(`not-json`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = verifyAuthority(t, h, authorityLaunchTask(selection), hcclient.CoreIdentity{ID: "core-1", Generation: 1}); err == nil {
		t.Fatal("unreadable grant account authority was accepted")
	}
}

func TestProductionLaunchAuthorityNilVerifierAndChangedAuthorityStayFailClosed(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-prod-auth-change-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	fixture := startAuthorityCore(t, dir, "core-1", "0.1.23", 1, []string{"terminal.run", "terminal.get"})
	h := authorityTestHost(t, dir, fixture.socket, "work-account")
	h.launchAuthority = nil
	intent := store.WorkIntent{OriginalHost: "host", OriginalAccount: "work-account", OriginalCoreID: "core-1", OriginalCoreGeneration: 1}
	if _, err = h.qualifyLiveAuthority(context.Background(), authorityLaunchTask(nil), intent, terminalReadback{CoreID: "core-1", CoreGeneration: 1}); err == nil {
		t.Fatal("nil authority verified a live worker")
	}
	h.launchAuthority = mockLaunchAuthority{}
	observed, err := h.qualifyLiveAuthority(context.Background(), authorityLaunchTask(nil), intent, terminalReadback{CoreID: "mock-core", CoreGeneration: 1})
	if err == nil || observed.Host != "" {
		t.Fatal("changed authority verified the original worker")
	}
}

func prepareAuthorityLaunch(t *testing.T, h *Host, dir string, selection *store.Selection) (protocol.Request, store.WorkTask) {
	t.Helper()
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Authority launch", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if selection != nil {
		if _, err = h.store.SaveSelection(ctx, "work", task.ID, *selection); err != nil {
			t.Fatal(err)
		}
	}
	checkout := filepath.Join(dir, "checkout")
	if err = os.Mkdir(checkout, 0700); err != nil {
		t.Fatal(err)
	}
	return protocol.Request{Space: "work", TaskID: task.ID, Profile: "manual", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: checkout}, task
}

func authoritySelection(t *testing.T, host, account string) *store.Selection {
	t.Helper()
	fields := map[string]string{}
	if host != "" {
		fields["host"] = host
	}
	if account != "" {
		fields["account"] = account
	}
	attempt, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return &store.Selection{Role: "worker", State: "completed", Harness: "grok", HelperState: "completed", AdmissionAttempt: string(attempt), Text: "authority selection"}
}

func TestProductionLaunchRefusesInvalidAccountMachineAndCoreBeforeRun(t *testing.T) {
	machine, err := localMachineIdentity()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		configured string
		selection  func() *store.Selection
		serverID   string
	}{
		{"missing account evidence", "", func() *store.Selection { return nil }, "socket-core"},
		{"mismatched task account", "work-account", func() *store.Selection { return authoritySelection(t, machine, "other-account") }, "socket-core"},
		{"ambiguous account evidence", "work-account,other-account", func() *store.Selection { return authoritySelection(t, machine, "") }, "socket-core"},
		{"mismatched machine", "work-account", func() *store.Selection { return authoritySelection(t, machine+"-other", "work-account") }, "socket-core"},
		{"foreign core", "work-account", func() *store.Selection { return nil }, "socket-core"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "sum-prod-launch-refuse-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			core := startSocketHCCore(t, dir)
			core.mu.Lock()
			core.coreID = tc.serverID
			if tc.name == "foreign core" {
				core.foreignAfterHello = 1
				core.foreignID = "foreign-core"
			}
			core.mu.Unlock()
			h := authorityTestHost(t, dir, core.socket, tc.configured)
			req, task := prepareAuthorityLaunch(t, h, dir, tc.selection())
			_, err = h.launchWorker(context.Background(), req, 1700000000000, "")
			if err == nil {
				t.Fatal("invalid authority launched")
			}
			seen, inspectErr := h.store.InspectTask(context.Background(), "work", task.ID, 1700000000000)
			if inspectErr != nil {
				t.Fatal(inspectErr)
			}
			if len(seen.Intents) != 0 {
				t.Fatalf("invalid authority created an intent: %+v", seen.Intents)
			}
			runs, _, _ := core.counts()
			if runs != 0 {
				t.Fatal("terminal.run was submitted without authority")
			}
		})
	}
}

func TestProductionLaunchAuthorityHonorsCanceledContext(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-prod-auth-cancel-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	fixture := startAuthorityCore(t, dir, "core-1", "0.1.23", 1, []string{"terminal.run", "terminal.get"})
	h := authorityTestHost(t, dir, fixture.socket, "work-account")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = h.launchAuthority.VerifyLaunch(ctx, authorityLaunchTask(nil), hcclient.CoreIdentity{ID: "core-1", Generation: 1}); err == nil {
		t.Fatal("canceled authority verification succeeded")
	}
}

type revokingLaunchAuthority struct {
	inner productionLaunchAuthority
	host  *Host
	calls int
}

func (r *revokingLaunchAuthority) VerifyLaunch(ctx context.Context, task store.WorkTask, core hcclient.CoreIdentity) (launchAuthority, error) {
	authority, err := r.inner.VerifyLaunch(ctx, task, core)
	r.calls++
	if err == nil && r.calls == 2 {
		r.host.SetAccountEvidence("other-account")
	}
	return authority, err
}

func TestProductionLaunchAuthorityAccountChangeRefusesPublicationAfterRun(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-prod-auth-midflight-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	core := startSocketHCCore(t, dir)
	h := authorityTestHost(t, dir, core.socket, "work-account")
	revoking := &revokingLaunchAuthority{inner: productionLaunchAuthority{host: h}, host: h}
	h.launchAuthority = revoking
	req, task := prepareAuthorityLaunch(t, h, dir, nil)
	if _, err = h.store.EditMemory(context.Background(), "work", "authority-memory", "notes", "knowledge prepared but not delivered", "space", "", 0, "tester", "test", 1700000000000); err != nil {
		t.Fatal(err)
	}
	_, err = h.launchWorker(context.Background(), req, 1700000000000, "")
	if err == nil || !strings.Contains(err.Error(), "authority") {
		t.Fatalf("mid-flight revocation error: %v", err)
	}
	if revoking.calls < 3 {
		t.Fatalf("authority was not rechecked after terminal.run: %d", revoking.calls)
	}
	seen, inspectErr := h.store.InspectTask(context.Background(), "work", task.ID, 1700000000000)
	if inspectErr != nil {
		t.Fatal(inspectErr)
	}
	if seen.Writer != nil && seen.Writer.Claimed {
		t.Fatalf("revoked authority published a writer: %+v", seen.Writer)
	}
	if len(seen.Intents) != 1 || seen.Intents[0].State != "ambiguous" || seen.Intents[0].Address != "t1" {
		t.Fatalf("revoked launch was not kept unresolved: %+v", seen.Intents)
	}
	served, servedErr := h.store.ServedSources(context.Background(), "work", 0, task.ID, seen.Intents[0].ID)
	if servedErr != nil || len(served) != 1 || served[0].DeliveryState != store.ServedSourceAvailable || served[0].DeliveredAt != 0 {
		t.Fatalf("revoked authority claimed delivered knowledge provenance: %+v %v", served, servedErr)
	}
	runs, _, _ := core.counts()
	if runs != 1 {
		t.Fatalf("terminal.run count: %d", runs)
	}
}
