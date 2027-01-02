package diagnostics

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	_ "modernc.org/sqlite"
)

func shortTemp(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sumdoc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func writeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := exectest.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
}

func fakeHost(t *testing.T, socket string, version int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(socket), 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				line, err := bufio.NewReader(conn).ReadBytes('\n')
				if err != nil {
					return
				}
				var request protocol.Request
				if json.Unmarshal(line, &request) != nil {
					return
				}
				response := map[string]any{"version": version, "host_pid": 4321, "host_started_at": time.Now().Add(-time.Minute).UnixMilli()}
				body, _ := json.Marshal(response)
				_, _ = conn.Write(append(body, '\n'))
			}(conn)
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		<-done
	})
}

func prepareFixture(t *testing.T) (Options, string, string, int64, int64) {
	t.Helper()
	root := shortTemp(t)
	base := filepath.Join(root, "state")
	runtimeDir := filepath.Join(base, "sum", "runtime")
	engineDir := filepath.Join(base, "sum", "engine")
	install := filepath.Join(root, "install")
	sidecar := filepath.Join(install, "sidecar")
	if err := os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(engineDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sidecar, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"main.ts", "policy.ts", "history.ts", "outcome.ts", "events.ts", "login.ts", "login-io.ts", "package.json", "package-lock.json"} {
		if err := os.WriteFile(filepath.Join(sidecar, name), []byte("{}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, module := range []string{"@earendil-works/pi-agent-core", "@earendil-works/pi-ai", "@earendil-works/pi-coding-agent", "typebox"} {
		if err := os.MkdirAll(filepath.Join(sidecar, "node_modules", filepath.FromSlash(module)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeExecutable(t, filepath.Join(install, "node"), "#!/bin/sh\ntouch '"+root+"/node-was-invoked'\nprintf 'v22.23.4\\n'\n")
	bin := filepath.Join(root, "bin")
	writeExecutable(t, filepath.Join(bin, "hc"), "#!/bin/sh\nprintf 'hc-test 1.0\\n'\n")
	writeExecutable(t, filepath.Join(bin, "remainder"), "#!/bin/sh\nprintf '%s\\n' '{\"schema_version\":\"v2\",\"outcome\":\"complete\",\"observations\":[]}'\n")
	writeExecutable(t, filepath.Join(bin, "fake-editor"), "#!/bin/sh\nexit 0\n")
	writeExecutable(t, filepath.Join(bin, "grok"), "#!/bin/sh\nexit 0\n")
	helper := filepath.Join(root, "helper")
	writeExecutable(t, filepath.Join(helper, "tools", "route", "target", "release", "sum-route"), "#!/bin/sh\nexit 0\n")
	writeExecutable(t, filepath.Join(helper, "tools", "judge", "target", "release", "sum-judge"), "#!/bin/sh\nexit 0\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	t.Setenv("EDITOR", "fake-editor")
	t.Setenv("HC_SOCKET", "")
	t.Setenv("TYPESAFE_API_KEY", "tsafe_fake_secret_123456")

	storePath := filepath.Join(runtimeDir, "state.sqlite")
	database, err := store.Open(storePath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	receipt, err := database.Send(ctx, "ops", "req-doctor", "diagnostic fixture")
	if err != nil {
		t.Fatal(err)
	}
	task, err := database.CreateTask(ctx, "ops", "task-doctor", "diagnostic task", "on-request", time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = database.SaveSelection(ctx, "ops", task.ID, store.Selection{Role: "worker", State: "completed", Harness: "grok", Launch: json.RawMessage(`{"harness":"grok","executable":"grok","command_argv":["grok"]}`), HelperState: "completed", Text: "diagnostic worker selection"}); err != nil {
		t.Fatal(err)
	}
	connection, err := database.RegisterConnection(ctx, store.ConnectionSpec{
		Provider:          "notion",
		AccountID:         "acct-doctor",
		AccountLabel:      "doctor fixture",
		WorkspaceID:       "workspace-doctor",
		ServerURL:         "http://127.0.0.1:9",
		SupportedActions:  []string{"notion.update_page"},
		EventCapabilities: []string{},
	}, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", storePath)
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{
		`UPDATE connections SET health_reason='Bearer bearer-secret-token-123456 access_token="ya29.fake-access-token-abcdef123456" client_secret=fake-client-secret-123456 TYPESAFE_API_KEY=tsafe_fake_secret_123456 authorization_code=auth-code-secret-123456' WHERE connection_id='` + connection.ConnectionID + `'`,
		fmt.Sprintf(`INSERT INTO action_intents(action_call_id,provider_question_id,idempotency_key,connection_id,account_epoch,action_id,grant_id,target_scope_json,request_digest,task_id,attempt_id,run_id,step_id,state,receipt_json,error_text,created_at,updated_at,confirmed_at) VALUES('ai_doctor','','idem-doctor','%s','%s','notion.update_page','','{}','digest',%d,%d,77,9,'uncertain','{}','',1,1,0)`, connection.ConnectionID, connection.AccountEpoch, task.ID, receipt.AttemptID),
		fmt.Sprintf(`INSERT INTO provider_questions(question_id,connection_id,account_epoch,provider,provider_request_id,provider_request_version,provider_action,target_json,choices_json,originating_task_id,originating_run_id,originating_step_id,state,settled_choice,settled_by,settled_at,settlement_idempotency_key,expires_at,prior_completed_step_receipts_json,continuation_ref,created_at,updated_at) VALUES('pq_doctor','%s','%s','notion','preq-doctor',1,'notion.update_page','{}','["allow","deny"]',%d,77,9,'pending','','',0,'',0,'[]','continue-doctor',1,1)`, connection.ConnectionID, connection.AccountEpoch, task.ID),
		fmt.Sprintf(`INSERT INTO routines(routine_id,space_id,name,state,current_revision,created_at,updated_at) VALUES('rt_doctor',1,'doctor routine','paused',1,1,1)`),
		fmt.Sprintf(`INSERT INTO routine_occurrences(occurrence_id,routine_id,revision,trigger_kind,planned_at,state,delivery_state,task_id,run_id,created_at,updated_at) VALUES('occ_doctor','rt_doctor',1,'manual',1,'admitted','delivered',%d,77,1,1)`, task.ID),
		fmt.Sprintf(`INSERT INTO routine_runs(run_id,occurrence_id,routine_id,revision,task_id,state,started_at,recovery_class,recovery_reason) VALUES(77,'occ_doctor','rt_doctor',1,%d,'waiting_recovery',1,'transport','Bearer bearer-secret-token-123456')`, task.ID),
	}
	for _, statement := range statements {
		if _, err = db.Exec(statement); err != nil {
			db.Close()
			t.Fatalf("fixture statement failed: %v\n%s", err, statement)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}

	custody, err := auth.OpenFileCustody(filepath.Join(runtimeDir, "custody"))
	if err != nil {
		t.Fatal(err)
	}
	if err = custody.Put(ctx, auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch), auth.Credential{AccessToken: "ya29.fake-access-token-abcdef123456", RefreshToken: "1//fake-refresh-token-abcdef", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}

	access := "ya29.fake-access-token-abcdef123456"
	if err = os.WriteFile(filepath.Join(engineDir, "auth.json"), []byte(`{"access_token":"`+access+`","refresh_token":"1//fake-refresh-token-abcdef","client_secret":"fake-client-secret-123456"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(engineDir, "model"), []byte("gpt-5.3-codex\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fakeHost(t, filepath.Join(runtimeDir, "host.sock"), protocol.Version)
	return Options{
		BaseDir:        base,
		RuntimeDir:     runtimeDir,
		EngineDir:      engineDir,
		NodePath:       filepath.Join(install, "node"),
		SidecarDir:     sidecar,
		HelperCheckout: helper,
	}, connection.ConnectionID, connection.AccountEpoch, task.ID, receipt.AttemptID
}

func checkByName(report Report, name string) Check {
	for _, check := range report.Checks {
		if check.Name == name {
			return check
		}
	}
	return Check{Name: name, Status: "missing"}
}

func TestApprovedDoctorCollectsCorrelatedStatusesWithoutSecrets(t *testing.T) {
	options, connectionID, accountEpoch, taskID, attemptID := prepareFixture(t)
	report, err := Run(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"host_supervisor", "protocol", "store", "hc", "executables", "route_interpreter", "structured_engine", "connections", "remainder"} {
		if checkByName(report, name).Status == "missing" {
			t.Fatalf("missing check %s in %+v", name, report.Checks)
		}
	}
	if got := checkByName(report, "protocol").Status; got != StatusOK {
		t.Fatalf("protocol status=%s report=%+v", got, report)
	}
	if got := checkByName(report, "host_supervisor").Status; got != StatusOK {
		t.Fatalf("host status=%s report=%+v", got, report)
	}
	if got := checkByName(report, "structured_engine").Status; got != StatusOK {
		t.Fatalf("engine status=%s report=%+v", got, report)
	}
	if got := checkByName(report, "remainder").Status; got != StatusOK {
		t.Fatalf("remainder status=%s report=%+v", got, report)
	}
	if got := checkByName(report, "hc").Status; got != StatusUnknown {
		t.Fatalf("hc without isolated socket status=%s, want unknown", got)
	}
	if got := checkByName(report, "executables").Status; got != StatusOK {
		t.Fatalf("configured executables status=%s report=%+v", got, report)
	}
	if _, err = os.Lstat(filepath.Join(filepath.Dir(options.BaseDir), "node-was-invoked")); !os.IsNotExist(err) {
		t.Fatalf("diagnostics invoked the structured engine node runtime: %v", err)
	}
	connections := checkByName(report, "connections")
	if connections.Status != StatusDegraded {
		t.Fatalf("connections status=%s, want degraded for recovery continuity", connections.Status)
	}
	encoded, err := JSON(report)
	if err != nil {
		t.Fatal(err)
	}
	text := string(encoded) + Text(report)
	for _, needle := range []string{connectionID, accountEpoch, "ops", fmt.Sprint(taskID), fmt.Sprint(attemptID), "ai_doctor", "idem-doctor", "pq_doctor", "preq-doctor", "rt_doctor", "77"} {
		if !strings.Contains(text, needle) {
			t.Fatalf("doctor output missing correlation %q:\n%s", needle, text)
		}
	}
	for _, secret := range []string{"ya29.fake-access-token-abcdef123456", "1//fake-refresh-token-abcdef", "fake-client-secret-123456", "tsafe_fake_secret_123456", "bearer-secret-token-123456", "auth-code-secret-123456"} {
		if strings.Contains(text, secret) {
			t.Fatalf("doctor output leaked %q:\n%s", secret, text)
		}
	}
	if !strings.Contains(text, "[redacted]") {
		t.Fatalf("doctor output did not apply deterministic token redaction:\n%s", text)
	}
	export := filepath.Join(t.TempDir(), "doctor.json")
	if err = WriteExport(report, export); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(export)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("export mode=%o, want 0600", info.Mode().Perm())
	}
	exported, err := os.ReadFile(export)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"ya29.fake-access-token-abcdef123456", "1//fake-refresh-token-abcdef", "fake-client-secret-123456", "tsafe_fake_secret_123456", "bearer-secret-token-123456", "auth-code-secret-123456"} {
		if strings.Contains(string(exported), secret) {
			t.Fatalf("export leaked %q", secret)
		}
	}
}

func TestApprovedDoctorExportRefusesSymlinkPath(t *testing.T) {
	root := shortTemp(t)
	target := filepath.Join(root, "target")
	if err := os.WriteFile(target, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "doctor.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := WriteExport(Report{Schema: "sum-doctor-v1"}, link); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink export error: %v", err)
	}
	body, err := os.ReadFile(target)
	if err != nil || string(body) != "keep" {
		t.Fatalf("symlink target changed: %q %v", body, err)
	}
}

func TestApprovedDoctorRedactsTopLevelPathsAndUsesStructuredCommandFailure(t *testing.T) {
	root := shortTemp(t)
	stateDir := filepath.Join(root, "state-token=secret-canary-123")
	if err := os.MkdirAll(filepath.Join(stateDir, "sum", "runtime"), 0700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	longNoise := strings.Repeat("A", 1000)
	script := "#!/bin/sh\nprintf 'failure token=secret-canary-123 UNLABELED-STDERR-SECRET-999 \\001" + longNoise + "\\n' >&2\nexit 2\n"
	writeExecutable(t, filepath.Join(bin, "remainder"), script)
	t.Setenv("PATH", bin)
	t.Setenv("SUM_STATE_DIR", stateDir)
	t.Setenv("HC_SOCKET", "")
	t.Setenv("EDITOR", "")
	report, err := Run(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	jsonBody, err := JSON(report)
	if err != nil {
		t.Fatal(err)
	}
	export := filepath.Join(t.TempDir(), "doctor.json")
	if err = WriteExport(report, export); err != nil {
		t.Fatal(err)
	}
	exported, err := os.ReadFile(export)
	if err != nil {
		t.Fatal(err)
	}
	combined := Text(report) + string(jsonBody) + string(exported)
	if strings.Contains(combined, "secret-canary-123") || strings.Contains(combined, "UNLABELED-STDERR-SECRET-999") {
		t.Fatalf("doctor output leaked a token or unlabeled stderr canary:\n%s", combined)
	}
	if strings.ContainsRune(combined, '\x01') {
		t.Fatalf("doctor output leaked raw control text:\n%s", combined)
	}
	if !strings.Contains(combined, "[redacted]") {
		t.Fatalf("doctor output did not redact credential-shaped evidence:\n%s", combined)
	}
	remainder := checkByName(report, "remainder")
	if _, present := remainder.Details["stderr"]; present {
		t.Fatalf("remainder probe emitted raw stderr evidence: %+v", remainder.Details)
	}
	if remainder.Details["probe_error_kind"] != "exit_nonzero" || remainder.Details["exit_code"] != 2 {
		t.Fatalf("remainder probe failure is not structured: %+v", remainder.Details)
	}
}

func TestApprovedDoctorExportRefusesNonregularTargets(t *testing.T) {
	root := shortTemp(t)
	report := Report{Schema: "sum-doctor-v1"}
	assertUnchanged := func(path string, mode os.FileMode) {
		t.Helper()
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&mode == 0 {
			t.Fatalf("export replaced or changed %s: mode %v want type %v", path, info.Mode(), mode)
		}
	}

	directory := filepath.Join(root, "directory-export")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := WriteExport(report, directory); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("directory export error: %v", err)
	}
	assertUnchanged(directory, os.ModeDir)

	fifo := filepath.Join(root, "fifo-export")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	if err := WriteExport(report, fifo); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("fifo export error: %v", err)
	}
	assertUnchanged(fifo, os.ModeNamedPipe)

	socketPath := filepath.Join(root, "socket-export")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err = WriteExport(report, socketPath); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("socket export error: %v", err)
	}
	assertUnchanged(socketPath, os.ModeSocket)
}

func TestApprovedDoctorReportsMissingLoginMissingDependencyAndProtocolMismatch(t *testing.T) {
	root := shortTemp(t)
	base := filepath.Join(root, "state")
	runtimeDir := filepath.Join(base, "sum", "runtime")
	if err := os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	fakeHost(t, filepath.Join(runtimeDir, "host.sock"), protocol.Version-1)
	bin := filepath.Join(root, "bin")
	writeExecutable(t, filepath.Join(bin, "hc"), "#!/bin/sh\nprintf 'hc-test\\n'\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	t.Setenv("HC_SOCKET", "")
	t.Setenv("EDITOR", "")
	report, err := Run(context.Background(), Options{BaseDir: base, RuntimeDir: runtimeDir, EngineDir: filepath.Join(base, "sum", "engine"), NodePath: filepath.Join(root, "missing-node"), SidecarDir: filepath.Join(root, "missing-sidecar")})
	if err != nil {
		t.Fatal(err)
	}
	if got := checkByName(report, "protocol").Status; got != StatusIncompatible {
		t.Fatalf("protocol mismatch status=%s report=%+v", got, report)
	}
	if got := checkByName(report, "structured_engine").Status; got != StatusUnavailable {
		t.Fatalf("missing engine bundle status=%s, want unavailable", got)
	}
	if got := checkByName(report, "remainder").Status; got != StatusUnavailable {
		t.Fatalf("missing remainder status=%s, want unavailable", got)
	}
	if got := checkByName(report, "store").Status; got != StatusUnavailable {
		t.Fatalf("missing store status=%s, want unavailable", got)
	}
}

func TestApprovedDoctorReportsUnsupportedDatabaseWithoutMutation(t *testing.T) {
	root := shortTemp(t)
	base := filepath.Join(root, "state")
	runtimeDir := filepath.Join(base, "sum", "runtime")
	if err := os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(runtimeDir, "state.sqlite")
	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`PRAGMA user_version=99`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err = os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("HC_SOCKET", "")
	t.Setenv("EDITOR", "")
	report, err := Run(context.Background(), Options{BaseDir: base, RuntimeDir: runtimeDir, EngineDir: filepath.Join(base, "sum", "engine"), NodePath: filepath.Join(root, "missing-node"), SidecarDir: filepath.Join(root, "missing-sidecar")})
	if err != nil {
		t.Fatal(err)
	}
	storeCheck := checkByName(report, "store")
	if storeCheck.Status != StatusIncompatible || !strings.Contains(storeCheck.Summary, "unsupported database version 99") || !strings.Contains(storeCheck.Summary, "upgrade sum") {
		t.Fatalf("unsupported store diagnostic: %+v", storeCheck)
	}
	after, err := os.ReadFile(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(before) != sha256.Sum256(after) {
		t.Fatal("doctor mutated an unsupported database")
	}
	if _, err = os.Lstat(databasePath + "-wal"); !os.IsNotExist(err) {
		t.Fatalf("doctor created a WAL sidecar for an unsupported database: %v", err)
	}
}

func TestApprovedRemainderOutcomesStayTruthful(t *testing.T) {
	root := shortTemp(t)
	bin := filepath.Join(root, "bin")
	writeExecutable(t, filepath.Join(bin, "remainder"), "#!/bin/sh\nexit 0\n")
	t.Setenv("PATH", bin)
	probeArgs := []string{}
	for _, tc := range []struct {
		outcome string
		want    Status
	}{
		{outcome: "complete", want: StatusOK},
		{outcome: "partial", want: StatusDegraded},
		{outcome: "unavailable", want: StatusUnavailable},
		{outcome: "ok", want: StatusUnknown},
	} {
		options := Options{RunCommand: func(_ context.Context, _ string, args ...string) CommandResult {
			probeArgs = append(probeArgs, strings.Join(args, " "))
			return CommandResult{Stdout: `{"schema_version":"v2","outcome":"` + tc.outcome + `","observations":[]}`}
		}}
		check := checkRemainder(context.Background(), options)
		if check.Status != tc.want {
			t.Fatalf("remainder outcome %s status=%s, want %s: %+v", tc.outcome, check.Status, tc.want, check)
		}
	}
	if len(probeArgs) == 0 || probeArgs[0] != "--format json-v2 --cache only --freshness any --all" {
		t.Fatalf("remainder probe arguments: %+v", probeArgs)
	}
}

func TestApprovedConnectionStatusMappingCoversExactStates(t *testing.T) {
	cases := []struct {
		input string
		want  Status
	}{
		{auth.StateReady, StatusOK},
		{store.ConnectionActive, StatusOK},
		{auth.StateLocked, StatusLocked},
		{store.ConnectionLocked, StatusLocked},
		{auth.StateExpired, StatusDegraded},
		{store.ConnectionExpired, StatusDegraded},
		{auth.StateUnverified, StatusDegraded},
		{auth.StateUnavailable, StatusUnavailable},
		{store.ConnectionUnavailable, StatusUnavailable},
		{auth.StateReauthRequired, StatusReauthRequired},
		{store.ConnectionReauthRequired, StatusReauthRequired},
		{store.ConnectionPaused, StatusDegraded},
		{"unexpected", StatusUnknown},
	}
	for _, tc := range cases {
		if got := connectionCheckStatus(tc.input); got != tc.want {
			t.Fatalf("connection status %q mapped to %s, want %s", tc.input, got, tc.want)
		}
	}
}

func TestApprovedDoctorReportsReauthenticationCustodyState(t *testing.T) {
	options, connectionID, accountEpoch, _, _ := prepareFixture(t)
	custody, err := auth.OpenFileCustody(filepath.Join(options.RuntimeDir, "custody"))
	if err != nil {
		t.Fatal(err)
	}
	if err = custody.MarkState(context.Background(), auth.CredentialKey(connectionID, accountEpoch), auth.StateReauthRequired); err != nil {
		t.Fatal(err)
	}
	report, err := Run(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	check := checkByName(report, "connections")
	if check.Status != StatusReauthRequired {
		t.Fatalf("reauth custody overall status=%s: %+v", check.Status, check)
	}
	encoded, err := json.Marshal(check.Details)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"custody_state":"reauth_required"`) || !strings.Contains(string(encoded), connectionID) || !strings.Contains(string(encoded), accountEpoch) {
		t.Fatalf("reauth custody details missing exact state/correlation: %s", encoded)
	}
}

// An active connection whose credential custody holds an unverified
// credential does not look healthy: doctor reports the custody state beside
// the active status, degrades the check, and names the retry.
func TestDoctorReportsAnActiveConnectionWithAnUnverifiedCredential(t *testing.T) {
	options, connectionID, accountEpoch, _, _ := prepareFixture(t)
	custody, err := auth.OpenFileCustody(filepath.Join(options.RuntimeDir, "custody"))
	if err != nil {
		t.Fatal(err)
	}
	if err = custody.MarkState(context.Background(), auth.CredentialKey(connectionID, accountEpoch), auth.StateUnverified); err != nil {
		t.Fatal(err)
	}
	report, err := Run(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	check := checkByName(report, "connections")
	if statusRank(check.Status) < statusRank(StatusDegraded) || !strings.Contains(check.Action, "sum connections oauth refresh") {
		t.Fatalf("unverified custody under an active connection: status %s, action %q", check.Status, check.Action)
	}
	encoded, err := json.Marshal(check.Details)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"connection_status":"active"`) || !strings.Contains(string(encoded), `"custody_state":"unverified"`) {
		t.Fatalf("doctor details do not show the active connection's unverified custody: %s", encoded)
	}
}

func TestApprovedRedactionUsesSensitiveStructuredKeys(t *testing.T) {
	input := map[string]any{
		"access_token":      "opaque-access-secret",
		"refreshToken":      "opaque-refresh-secret",
		"client_secret":     "opaque-client-secret",
		"authorizationCode": "opaque-authorization-secret",
		"TYPESAFE_API_KEY":  "opaque-typesafe-secret",
		"nested":            map[string]any{"oauth-code": "opaque-oauth-secret", "correlation_id": "keep-correlation"},
	}
	redacted, err := json.Marshal(redactValue(input))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"opaque-access-secret", "opaque-refresh-secret", "opaque-client-secret", "opaque-authorization-secret", "opaque-typesafe-secret", "opaque-oauth-secret"} {
		if strings.Contains(string(redacted), secret) {
			t.Fatalf("structured redaction leaked %q in %s", secret, redacted)
		}
	}
	if !strings.Contains(string(redacted), "keep-correlation") || strings.Count(string(redacted), "[redacted]") != 6 {
		t.Fatalf("structured redaction lost correlation or missed keys: %s", redacted)
	}
}

func TestApprovedDoctorRedactsBearerAndCredentialPatternsDeterministically(t *testing.T) {
	input := "Bearer bearer-secret-token-123456 access_token=\"ya29.fake-access-token-abcdef123456\" refresh_token=1//fake-refresh-token-abcdef client_secret: fake-client-secret-123456 TYPESAFE_API_KEY=tsafe_fake_secret_123456 raw=ya29.raw-google-token-123456 refresh=1//raw-refresh-token-123456 jwt=eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJVadQssw5c github=ghp_rawtoken123456 notion=ntn_rawtoken123456 oauth_code=oauth-code-secret-123456 legacy_notion=secret_rawtoken123456 apiKey=camel-api-key-secret-123456 token=opaque-token-secret-123456"
	once := RedactString(input)
	twice := RedactString(input)
	if once != twice {
		t.Fatalf("redaction is nondeterministic: %q != %q", once, twice)
	}
	for _, secret := range []string{"bearer-secret-token-123456", "ya29.fake-access-token-abcdef123456", "1//fake-refresh-token-abcdef", "fake-client-secret-123456", "tsafe_fake_secret_123456", "ya29.raw-google-token-123456", "1//raw-refresh-token-123456", "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJVadQssw5c", "ghp_rawtoken123456", "ntn_rawtoken123456", "oauth-code-secret-123456", "secret_rawtoken123456", "camel-api-key-secret-123456", "opaque-token-secret-123456"} {
		if strings.Contains(once, secret) {
			t.Fatalf("redaction leaked %q in %q", secret, once)
		}
	}
	if strings.Count(once, "[redacted]") < 5 {
		t.Fatalf("expected at least five redactions in %q", once)
	}
}

func fakePython(t *testing.T, executable, version string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "python3")
	if err := exectest.WriteFile(path, []byte("#!/bin/sh\necho "+executable+"\necho "+version+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRouteInterpreterReportsTheHostInterpreterAndVersion(t *testing.T) {
	ctx := context.Background()
	t.Setenv(route.PythonEnv, fakePython(t, "/opt/shell/python3.13", "3.13.5"))
	stock := fakePython(t, "/usr/bin/python3", "3.9.6")
	host := probeResponse{reachable: true, response: protocol.Response{RouteInterpreter: &protocol.RouteInterpreter{HelperCheckout: true, Path: stock}}}
	check := checkRouteInterpreter(ctx, "/helper", host)
	if check.Status != StatusIncompatible || check.Details["source"] != "running host" || check.Details["version"] != "3.9.6" || check.Details["executable"] != "/usr/bin/python3" {
		t.Fatalf("host interpreter was not authoritative: %+v", check)
	}
	if !strings.Contains(check.Summary, "/usr/bin/python3 is Python 3.9.6") || !strings.Contains(check.Action, "sum host setup with SUM_ROUTE_PYTHON") {
		t.Fatalf("old host interpreter is not actionable: %+v", check)
	}
	text := Text(Report{Checks: []Check{check}})
	if !strings.Contains(text, "[incompatible] route_interpreter: route resolver interpreter /usr/bin/python3 is Python 3.9.6") {
		t.Fatalf("text doctor output hides the interpreter: %s", text)
	}

	host.response.RouteInterpreter = &protocol.RouteInterpreter{HelperCheckout: true, Path: fakePython(t, "/opt/python/3.13.5/bin/python3.13", "3.13.5")}
	if check = checkRouteInterpreter(ctx, "", host); check.Status != StatusOK || check.Details["version"] != "3.13.5" || !strings.Contains(check.Summary, "/opt/python/3.13.5/bin/python3.13 is Python 3.13.5 (running host)") {
		t.Fatalf("qualified host interpreter: %+v", check)
	}
	host.response = protocol.Response{RouteInterpreter: &protocol.RouteInterpreter{HelperCheckout: true, Error: "python3 is not on PATH and SUM_ROUTE_PYTHON is not set"}}
	if check = checkRouteInterpreter(ctx, "/helper", host); check.Status != StatusUnavailable || !strings.Contains(check.Details["detail"].(string), "python3 is not on PATH") {
		t.Fatalf("host resolution failure: %+v", check)
	}
	host.response = protocol.Response{RouteInterpreter: &protocol.RouteInterpreter{HelperCheckout: false}}
	if check = checkRouteInterpreter(ctx, "/helper", host); check.Status != StatusUnknown || !strings.Contains(check.Summary, "has no SUM_HELPER_CHECKOUT") || check.Action != "" {
		t.Fatalf("host that reports no route selection: %+v", check)
	}

	offline := probeResponse{}
	if check = checkRouteInterpreter(ctx, "", offline); check.Status != StatusUnknown || check.Details["source"] != "this environment" {
		t.Fatalf("unconfigured helper: %+v", check)
	}
	if check = checkRouteInterpreter(ctx, "/helper", offline); check.Status != StatusOK || check.Details["executable"] != "/opt/shell/python3.13" {
		t.Fatalf("environment interpreter: %+v", check)
	}
	t.Setenv(route.PythonEnv, "")
	t.Setenv("PATH", t.TempDir())
	if check = checkRouteInterpreter(ctx, "/helper", offline); check.Status != StatusUnavailable || !strings.Contains(check.Action, "SUM_ROUTE_PYTHON") {
		t.Fatalf("missing environment interpreter: %+v", check)
	}
}

// A host that predates interpreter reporting speaks the same protocol version but sends no report.
// Doctor must say only that the host supplied nothing, never that it has no helper checkout.
func TestRouteInterpreterDoesNotInferAHelperFromAMissingReport(t *testing.T) {
	var older protocol.Response
	if err := json.Unmarshal([]byte(`{"ok":true,"spaces":[]}`), &older); err != nil {
		t.Fatal(err)
	}
	if older.RouteInterpreter != nil {
		t.Fatalf("a reply without the report decoded as a report: %+v", older.RouteInterpreter)
	}
	for _, helper := range []string{"/helper", ""} {
		check := checkRouteInterpreter(context.Background(), helper, probeResponse{reachable: true, response: older})
		if check.Status != StatusUnknown || check.Details["source"] != "running host" {
			t.Fatalf("older host: %+v", check)
		}
		if strings.Contains(check.Summary, "SUM_HELPER_CHECKOUT") || !strings.Contains(check.Summary, "did not report its route resolver interpreter") || !strings.Contains(check.Action, "restart the host") {
			t.Fatalf("doctor stated an inference about the older host as fact: %+v", check)
		}
	}
}
