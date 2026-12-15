package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func unusedLoopbackCallback(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err = listener.Close(); err != nil {
		t.Fatal(err)
	}
	return "http://127.0.0.1:" + strconv.Itoa(port) + "/callback"
}

func startTestHost(t *testing.T, dir string) (*Host, chan error) {
	t.Helper()
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	return h, done
}

func stopTestHost(t *testing.T, h *Host, done chan error) {
	t.Helper()
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func hostDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sum-c1-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func hostConnectionSpec(serverURL string) *store.ConnectionSpec {
	return &store.ConnectionSpec{Provider: "notion", AccountID: "acct-1", AccountLabel: "Research", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: serverURL, SupportedActions: []string{"notion.search", "notion.read_page", "notion.update_page", "notion.append_brief"}, EventCapabilities: []string{}}
}

func TestConnectionProtocolLifecycleAndSnapshotProjection(t *testing.T) {
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	registered, err := protocol.Call(ctx, socket, protocol.Request{Command: "register-connection", ConnectionSpec: hostConnectionSpec("http://127.0.0.1")})
	if err != nil || registered.Connection == nil {
		t.Fatalf("register: %+v %v", registered, err)
	}
	connection := *registered.Connection
	paused, err := protocol.Call(ctx, socket, protocol.Request{Command: "pause-connection", ConnectionID: connection.ConnectionID})
	if err != nil || paused.Connection == nil || paused.Connection.Status != store.ConnectionPaused {
		t.Fatalf("pause: %+v %v", paused, err)
	}
	resumed, err := protocol.Call(ctx, socket, protocol.Request{Command: "resume-connection", ConnectionID: connection.ConnectionID})
	if err != nil || resumed.Connection == nil || resumed.Connection.Status != store.ConnectionActive {
		t.Fatalf("resume: %+v %v", resumed, err)
	}
	listed, err := protocol.Call(ctx, socket, protocol.Request{Command: "list-connections"})
	if err != nil || len(listed.Connections) != 1 || listed.Connections[0].ConnectionID != connection.ConnectionID {
		t.Fatalf("list: %+v %v", listed, err)
	}
	snapshot, err := protocol.Call(ctx, socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil || snapshot.Snapshot == nil || len(snapshot.Snapshot.Connections) != 1 || snapshot.Snapshot.Connections[0].AccountEpoch != connection.AccountEpoch {
		t.Fatalf("snapshot projection: %+v %v", snapshot, err)
	}
	if snapshot.Snapshot.ProviderQuestions == nil {
		t.Fatal("snapshot provider questions are nil")
	}
}

func raiseHostQuestion(t *testing.T, h *Host, connection store.Connection, requestID string, expiresAt int64) store.ProviderQuestion {
	t.Helper()
	question, created, err := h.store.RaiseProviderQuestion(context.Background(), store.ProviderQuestionInput{ConnectionID: connection.ConnectionID, ProviderRequestID: requestID, ProviderRequestVersion: 1, ProviderAction: "notion.confirm_write", Target: jsontext.Value(`{"page_id":"page-1"}`), Choices: []string{"allow", "decline"}, ExpiresAt: expiresAt, PriorCompletedStepReceipts: jsontext.Value(`[{"step":"write","state":"confirmed"}]`), ContinuationRef: "continuation-1"}, time.Now().UnixMilli())
	if err != nil || !created {
		t.Fatalf("raise question: %+v %v %v", question, created, err)
	}
	return question
}

func TestProviderQuestionConcurrentClientsSingleSettlementAndReconnectProjection(t *testing.T) {
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	registered, err := protocol.Call(ctx, socket, protocol.Request{Command: "register-connection", ConnectionSpec: hostConnectionSpec("http://127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	question := raiseHostQuestion(t, h, *registered.Connection, "provider-race", 0)
	pending, err := protocol.Call(ctx, socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil || len(pending.Snapshot.ProviderQuestions) != 1 || pending.Snapshot.ProviderQuestions[0].State != "pending" {
		t.Fatalf("pending projection: %+v %v", pending, err)
	}
	settle := func(idem string) error {
		_, callErr := protocol.Call(ctx, socket, protocol.Request{Command: "settle-provider-question", RequestID: idem, QuestionID: question.QuestionID, ProviderRequestID: question.ProviderRequestID, ProviderRequestVersion: question.ProviderRequestVersion, QuestionOperation: "allow", Choice: "allow", SettledBy: "test"})
		return callErr
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, idem := range []string{"settle-a", "settle-b"} {
		idem := idem
		wg.Go(func() { results <- settle(idem) })
	}
	wg.Wait()
	close(results)
	successes := 0
	conflicts := 0
	for result := range results {
		if result == nil {
			successes++
		} else if strings.Contains(result.Error(), "already settled") {
			conflicts++
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("settlement race successes=%d conflicts=%d", successes, conflicts)
	}
	reconnected, err := protocol.Call(ctx, socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil || len(reconnected.Snapshot.ProviderQuestions) != 1 {
		t.Fatalf("reconnect projection: %+v %v", reconnected, err)
	}
	projected := reconnected.Snapshot.ProviderQuestions[0]
	if projected.State != "allowed" || projected.SettledChoice != "allow" || projected.SettledBy != "test" || projected.SettlementIdempotencyKey == "" {
		t.Fatalf("settled projection: %+v", projected)
	}
	declined := raiseHostQuestion(t, h, *registered.Connection, "provider-decline", 0)
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "settle-provider-question", RequestID: "decline-1", QuestionID: declined.QuestionID, ProviderRequestID: declined.ProviderRequestID, ProviderRequestVersion: declined.ProviderRequestVersion, QuestionOperation: "decline", Choice: "decline", SettledBy: "test"}); err != nil {
		t.Fatal(err)
	}
	reconnected, err = protocol.Call(ctx, socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	for _, item := range reconnected.Snapshot.ProviderQuestions {
		states[item.QuestionID] = item.State
	}
	if states[question.QuestionID] != "allowed" || states[declined.QuestionID] != "declined" {
		t.Fatalf("reconnect did not restore allowed and declined states: %+v", states)
	}
}

func TestHostRestartRevalidatesProviderQuestions(t *testing.T) {
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	registered, err := protocol.Call(ctx, socket, protocol.Request{Command: "register-connection", ConnectionSpec: hostConnectionSpec("http://127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	connection := *registered.Connection
	secondSpec := hostConnectionSpec("http://127.0.0.1")
	secondSpec.AccountLabel = "Stable"
	secondRegistered, err := protocol.Call(ctx, socket, protocol.Request{Command: "register-connection", ConnectionSpec: secondSpec})
	if err != nil {
		t.Fatal(err)
	}
	expired := raiseHostQuestion(t, h, *secondRegistered.Connection, "expired-question", time.Now().Add(-time.Second).UnixMilli())
	replacedQuestion := raiseHostQuestion(t, h, connection, "replaced-question", 0)
	replacement := hostConnectionSpec("http://127.0.0.2")
	replacement.AccountID = "acct-2"
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "replace-connection-account", ConnectionID: connection.ConnectionID, ConnectionSpec: replacement}); err != nil {
		t.Fatal(err)
	}
	stopTestHost(t, h, done)
	h, done = startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	expiredAfter, err := h.store.InspectProviderQuestion(ctx, expired.QuestionID)
	if err != nil || expiredAfter.State != "expired" {
		t.Fatalf("expired after restart: %+v %v", expiredAfter, err)
	}
	replacedAfter, err := h.store.InspectProviderQuestion(ctx, replacedQuestion.QuestionID)
	if err != nil || replacedAfter.State != "invalidated" {
		t.Fatalf("replaced after restart: %+v %v", replacedAfter, err)
	}
}

func TestHostRestartDoesNotReplaySettledQuestionOrConfirmedWrite(t *testing.T) {
	patches := atomic.Int64{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			patches.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	registered, err := protocol.Call(ctx, socket, protocol.Request{Command: "register-connection", ConnectionSpec: hostConnectionSpec(server.URL)})
	if err != nil {
		t.Fatal(err)
	}
	connection := *registered.Connection
	if err = h.custody.Put(ctx, auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch), auth.Credential{AccessToken: "host-secret-token", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	scope := store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	granted, err := protocol.Call(ctx, socket, protocol.Request{Command: "grant-connection", GrantSpec: &store.GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "notion.update_page", TargetScope: scope, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}})
	if err != nil || granted.ConnectionGrant == nil {
		t.Fatalf("grant: %+v %v", granted, err)
	}
	invoked, err := protocol.Call(ctx, socket, protocol.Request{Command: "invoke-action", ConnectionID: connection.ConnectionID, ActionID: "notion.update_page", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"confirmed"}`), IdempotencyKey: "write-1"})
	if err != nil || invoked.ActionIntent == nil || invoked.ActionIntent.State != "confirmed" {
		t.Fatalf("invoke: %+v %v", invoked, err)
	}
	if patches.Load() != 1 {
		t.Fatalf("patch count after write %d", patches.Load())
	}
	question := raiseHostQuestion(t, h, connection, "settled-before-restart", 0)
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "settle-provider-question", RequestID: "settle-1", QuestionID: question.QuestionID, ProviderRequestID: question.ProviderRequestID, ProviderRequestVersion: 1, QuestionOperation: "allow", Choice: "allow", SettledBy: "test"}); err != nil {
		t.Fatal(err)
	}
	callID := invoked.ActionIntent.ActionCallID
	stopTestHost(t, h, done)
	h, done = startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	if patches.Load() != 1 {
		t.Fatalf("host restart replayed confirmed write; patches=%d", patches.Load())
	}
	intent, err := h.store.InspectActionIntent(ctx, callID)
	if err != nil || intent.State != "confirmed" {
		t.Fatalf("confirmed intent after restart: %+v %v", intent, err)
	}
	projected, err := protocol.Call(ctx, socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil || len(projected.Snapshot.ProviderQuestions) != 1 || projected.Snapshot.ProviderQuestions[0].State != "allowed" {
		t.Fatalf("question projection after restart: %+v %v", projected, err)
	}
	encoded, err := json.Marshal(projected)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "host-secret-token") {
		t.Fatal("protocol snapshot leaked OAuth token")
	}
}

func TestHostRestartMarksInterruptedWriteUncertainAndRefusesBlindReplay(t *testing.T) {
	patches := atomic.Int64{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			patches.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	registered, err := protocol.Call(ctx, socket, protocol.Request{Command: "register-connection", ConnectionSpec: hostConnectionSpec(server.URL)})
	if err != nil {
		t.Fatal(err)
	}
	connection := *registered.Connection
	if err = h.custody.Put(ctx, auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch), auth.Credential{AccessToken: "interrupted-secret", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	scope := store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "grant-connection", GrantSpec: &store.GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "notion.update_page", TargetScope: scope, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}}); err != nil {
		t.Fatal(err)
	}
	canonical := jsontext.Value(`{"content":"interrupted","page_id":"page-1","workspace_id":"ws-1"}`)
	if err = canonical.Canonicalize(); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(append([]byte("notion.update_page\x00"), canonical...))
	intent, execute, err := h.store.BeginActionIntent(ctx, store.ActionIntentInput{ConnectionID: connection.ConnectionID, ActionID: "notion.update_page", TargetScope: scope, IdempotencyKey: "interrupted-write", RequestDigest: hex.EncodeToString(digest[:]), Now: time.Now().UnixMilli()})
	if err != nil || !execute || intent.State != "pending" {
		t.Fatalf("begin interrupted intent: %+v %v %v", intent, execute, err)
	}
	stopTestHost(t, h, done)
	h, done = startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	restarted, err := h.store.InspectActionIntent(ctx, intent.ActionCallID)
	if err != nil || restarted.State != "uncertain" {
		t.Fatalf("restart revalidation: %+v %v", restarted, err)
	}
	_, replayErr := protocol.Call(ctx, socket, protocol.Request{Command: "invoke-action", ConnectionID: connection.ConnectionID, ActionID: "notion.update_page", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"interrupted"}`), IdempotencyKey: "interrupted-write"})
	if replayErr == nil || !strings.Contains(replayErr.Error(), "uncertain") {
		t.Fatalf("blind replay outcome: %v", replayErr)
	}
	if patches.Load() != 0 {
		t.Fatalf("interrupted write was blindly replayed %d times", patches.Load())
	}
	reconciled, err := protocol.Call(ctx, socket, protocol.Request{Command: "reconcile-action", ActionCallID: intent.ActionCallID})
	if err != nil || reconciled.ActionIntent == nil || reconciled.ActionIntent.State != "failed" {
		t.Fatalf("explicit reconciliation: %+v %v", reconciled, err)
	}
	if patches.Load() != 0 {
		t.Fatalf("reconciliation replayed the write %d times", patches.Load())
	}
}

func TestOAuthProtocolFlowDoesNotReturnOrPersistSecrets(t *testing.T) {
	verifier := atomic.Value{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/users/me" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"acct-1","workspace_id":"ws-1"}`))
			return
		}
		if r.URL.Path != "/token" {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("form: %v", err)
		}
		verifier.Store(r.Form.Get("code_verifier"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"protocol-access-token","refresh_token":"protocol-refresh-token","expires_in":3600}`))
	}))
	defer server.Close()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	registered, err := protocol.Call(ctx, socket, protocol.Request{Command: "register-connection", ConnectionSpec: hostConnectionSpec(server.URL)})
	if err != nil {
		t.Fatal(err)
	}
	connection := *registered.Connection
	initialHealth, err := protocol.Call(ctx, socket, protocol.Request{Command: "connection-health", ConnectionID: connection.ConnectionID})
	if err != nil || initialHealth.CredentialState != auth.StateUnavailable {
		t.Fatalf("initial credential health: %+v %v", initialHealth, err)
	}
	config := &store.OAuthConfig{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, Provider: connection.Provider, ClientID: "client", AuthEndpoint: server.URL + "/authorize", TokenEndpoint: server.URL + "/token", RedirectURI: unusedLoopbackCallback(t), Scopes: []string{"scope"}, Mode: "loopback"}
	started, err := protocol.Call(ctx, socket, protocol.Request{Command: "start-connection-auth", OAuthConfig: config})
	if err != nil || started.AuthAttemptID == "" || started.AuthorizationURL == "" {
		t.Fatalf("start oauth: %+v %v", started, err)
	}
	parsed, err := url.Parse(started.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	completed, err := protocol.Call(ctx, socket, protocol.Request{Command: "complete-connection-auth", ConnectionID: connection.ConnectionID, OAuthAttemptID: started.AuthAttemptID, OAuthState: parsed.Query().Get("state"), OAuthCode: "protocol-authorization-code"})
	if err != nil || completed.CredentialState != auth.StateReady {
		t.Fatalf("complete oauth: %+v %v", completed, err)
	}
	completedHealth, err := protocol.Call(ctx, socket, protocol.Request{Command: "connection-health", ConnectionID: connection.ConnectionID})
	if err != nil || completedHealth.CredentialState != auth.StateReady || completedHealth.Connection == nil || completedHealth.Connection.HealthState != auth.StateReady {
		t.Fatalf("completed credential health: %+v %v", completedHealth, err)
	}
	encoded, err := json.Marshal(completed)
	if err != nil {
		t.Fatal(err)
	}
	secrets := []string{"protocol-authorization-code", "protocol-access-token", "protocol-refresh-token"}
	if value, ok := verifier.Load().(string); ok {
		secrets = append(secrets, value)
	}
	for _, secret := range secrets {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("protocol response leaked secret %q", secret)
		}
	}
	snapshot, err := protocol.Call(ctx, socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err = json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range secrets {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("snapshot leaked secret %q", secret)
		}
	}
}

func TestHostRestartReconcilesDispatchedWriteWithoutReplay(t *testing.T) {
	patches := atomic.Int64{}
	var mu sync.Mutex
	writes := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := strings.TrimPrefix(r.URL.Path, "/v1/pages/")
		if r.Method == http.MethodPatch {
			patches.Add(1)
			raw, readErr := io.ReadAll(r.Body)
			if readErr != nil {
				t.Errorf("patch body read: %v", readErr)
			}
			mu.Lock()
			writes[page] = string(raw)
			mu.Unlock()
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				t.Errorf("fixture does not support hijacking")
				return
			}
			conn, _, err := hijacker.Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		mu.Lock()
		content := writes[page]
		mu.Unlock()
		response, _ := json.Marshal(map[string]string{"content": content})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
	defer server.Close()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	registered, err := protocol.Call(ctx, socket, protocol.Request{Command: "register-connection", ConnectionSpec: hostConnectionSpec(server.URL)})
	if err != nil {
		t.Fatal(err)
	}
	connection := *registered.Connection
	if err = h.custody.Put(ctx, auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch), auth.Credential{AccessToken: "restart-reconcile-secret", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	scope := store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "grant-connection", GrantSpec: &store.GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "notion.update_page", TargetScope: scope, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}}); err != nil {
		t.Fatal(err)
	}
	invoked, err := protocol.Call(ctx, socket, protocol.Request{Command: "invoke-action", ConnectionID: connection.ConnectionID, ActionID: "notion.update_page", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"dispatched"}`), IdempotencyKey: "restart-dispatched-write"})
	if err == nil || invoked.ActionIntent == nil || invoked.ActionIntent.State != "uncertain" {
		t.Fatalf("dispatched write with lost response: %+v %v", invoked, err)
	}
	if patches.Load() != 1 {
		t.Fatalf("patch count after dispatch %d", patches.Load())
	}
	callID := invoked.ActionIntent.ActionCallID
	stopTestHost(t, h, done)
	h, done = startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	restarted, err := h.store.InspectActionIntent(ctx, callID)
	if err != nil || restarted.State != "uncertain" {
		t.Fatalf("dispatched intent after restart: %+v %v", restarted, err)
	}
	reconciled, err := protocol.Call(ctx, socket, protocol.Request{Command: "reconcile-action", ActionCallID: callID})
	if err != nil || reconciled.ActionIntent == nil || reconciled.ActionIntent.State != "confirmed" {
		t.Fatalf("restart-after-dispatch reconciliation: %+v %v", reconciled, err)
	}
	if patches.Load() != 1 {
		t.Fatalf("reconciliation replayed the write; patches=%d", patches.Load())
	}
}
