package connections

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/googletest"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/mcptest"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type gatewayFixture struct {
	store      *store.Store
	storePath  string
	custody    *auth.FileCustody
	custodyDir string
	gateway    *Gateway
	server     *httptest.Server
	connection store.Connection
}

func newGatewayFixture(t *testing.T, provider string, actions []string, handler http.HandlerFunc) gatewayFixture {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	storePath := filepath.Join(t.TempDir(), "state.sqlite")
	st, err := store.Open(storePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	custodyDir := filepath.Join(t.TempDir(), "custody")
	custody, err := auth.OpenFileCustody(custodyDir)
	if err != nil {
		t.Fatal(err)
	}
	events := []string{}
	if provider == "github" {
		events = []string{"github.ci.failure"}
	}
	connection, err := st.RegisterConnection(t.Context(), store.ConnectionSpec{Provider: provider, AccountID: "acct", AccountLabel: "Account", WorkspaceID: "ws-1", ServerURL: server.URL, SupportedActions: actions, EventCapabilities: events}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if err = custody.Put(t.Context(), auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch), auth.Credential{AccessToken: "secret-access-token", RefreshToken: "secret-refresh-token", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	gateway := NewGateway(st, custody, DefaultAdapters(server.Client()), nil)
	return gatewayFixture{store: st, storePath: storePath, custody: custody, custodyDir: custodyDir, gateway: gateway, server: server, connection: connection}
}

// newMCPNotionFixture builds a gateway fixture whose Notion provider is a
// real local MCP Streamable HTTP server. The hook scripts tool behavior.
func newMCPNotionFixture(t *testing.T, actions []string, hook func(tool string, arguments map[string]any) mcptest.ToolOutcome) (gatewayFixture, *mcptest.Server) {
	t.Helper()
	fake := mcptest.NewNotion()
	fake.RequireSession = true
	fake.Hook = hook
	t.Cleanup(fake.Close)
	storePath := filepath.Join(t.TempDir(), "state.sqlite")
	st, err := store.Open(storePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	custodyDir := filepath.Join(t.TempDir(), "custody")
	custody, err := auth.OpenFileCustody(custodyDir)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := st.RegisterConnection(t.Context(), store.ConnectionSpec{Provider: "notion", AccountID: "acct", AccountLabel: "Account", WorkspaceID: "ws-1", ServerURL: fake.URL(), SupportedActions: actions, EventCapabilities: []string{}}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if err = custody.Put(t.Context(), auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch), auth.Credential{AccessToken: "secret-access-token", RefreshToken: "secret-refresh-token", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	gateway := NewGateway(st, custody, DefaultAdapters(fake.HTTPClient()), nil)
	return gatewayFixture{store: st, storePath: storePath, custody: custody, custodyDir: custodyDir, gateway: gateway, connection: connection}, fake
}

func grant(t *testing.T, fixture gatewayFixture, action string, scope store.TargetScope, kind string, taskID, attemptID int64) store.ConnectionGrant {
	t.Helper()
	grant, err := fixture.store.GrantConnection(t.Context(), store.GrantSpec{ConnectionID: fixture.connection.ConnectionID, AccountEpoch: fixture.connection.AccountEpoch, ActionID: action, TargetScope: scope, GrantKind: kind, TaskID: taskID, AttemptID: attemptID, GrantedBy: "owner", OriginatingAuthority: "test"}, 1001)
	if err != nil {
		t.Fatal(err)
	}
	return grant
}

func TestTypedGatewayEnforcesConcreteProviderTargets(t *testing.T) {
	var mu sync.Mutex
	authorizations := make([]string, 0)
	fixture, fake := newMCPNotionFixture(t, []string{"notion.search", "notion.read_page", "notion.update_page", "notion.append_brief"}, func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"}}
	})
	fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		mu.Lock()
		authorizations = append(authorizations, r.Header.Get("Authorization"))
		mu.Unlock()
		return false
	}
	scope := store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	grant(t, fixture, "notion.read_page", scope, "standing", 0, 0)
	input := jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1"}`)
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.read_page", Input: input})
	if err != nil || len(result.Receipt) == 0 {
		t.Fatalf("in-scope read: %+v %v", result, err)
	}
	outside, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.read_page", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-2"}`)})
	if err == nil || len(outside.Receipt) != 0 {
		t.Fatalf("out-of-scope read unexpectedly succeeded: %+v %v", outside, err)
	}
	if _, err = fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.read_page", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"../admin"}`)}); err == nil {
		t.Fatal("path-bearing notion page identifier reached authorization")
	}
	calls := fake.Calls()
	if len(calls) != 1 || calls[0].Tool != "notion_read_page" || calls[0].Arguments["page_id"] != "page-1" || calls[0].Arguments["workspace_id"] != "ws-1" {
		t.Fatalf("provider saw unexpected tool calls %+v", calls)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(authorizations) == 0 {
		t.Fatal("provider saw no requests")
	}
	for _, header := range authorizations {
		if header != "Bearer secret-access-token" {
			t.Fatalf("provider saw unexpected authorization headers %v", authorizations)
		}
	}
}

func TestTypedGatewayRejectsUnscopedNotionDestinationRestriction(t *testing.T) {
	fixture, fake := newMCPNotionFixture(t, []string{"notion.read_page"}, func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"}}
	})
	grant(t, fixture, "notion.read_page", store.TargetScope{}, "standing", 0, 0)
	_, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.read_page", Input: jsontext.Value(`{"page_id":"page-1"}`)})
	if err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("unscoped notion grant: %v", err)
	}
	if len(fake.Calls()) != 0 {
		t.Fatalf("unverifiable notion request reached provider")
	}
}

func TestTypedGatewayEnforcesGoogleAndGitHubTargets(t *testing.T) {
	t.Run("google", func(t *testing.T) {
		calls := atomic.Int64{}
		var mu sync.Mutex
		queries := make([]string, 0)
		fixture := newGatewayFixture(t, "google", []string{"google.drive.search", "google.docs.read"}, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			mu.Lock()
			queries = append(queries, r.URL.Query().Get("q"))
			mu.Unlock()
			if googletest.ServeDocument(w, r) {
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		})
		grant(t, fixture, "google.drive.search", store.TargetScope{FolderID: "folder-1"}, "standing", 0, 0)
		grant(t, fixture, "google.docs.read", store.TargetScope{DocumentID: "doc-1"}, "standing", 0, 0)
		if _, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "google.drive.search", Input: jsontext.Value(`{"query":"design' or '1'='1","folder_id":"folder-1"}`)}); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "google.docs.read", Input: jsontext.Value(`{"doc_id":"doc-1"}`)}); err != nil {
			t.Fatal(err)
		}
		for _, input := range []struct {
			action string
			body   string
		}{
			{"google.drive.search", `{"query":"design","folder_id":"folder-2"}`},
			{"google.drive.search", `{"query":"design"}`},
			{"google.docs.read", `{"document_id":"doc-2"}`},
			{"google.docs.read", `{"document_id":"doc-1","doc_id":"doc-2"}`},
		} {
			if _, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: input.action, Input: jsontext.Value(input.body)}); err == nil {
				t.Fatalf("out-of-scope %s input %s succeeded", input.action, input.body)
			}
		}
		if calls.Load() != 2 {
			t.Fatalf("google provider calls %d", calls.Load())
		}
		mu.Lock()
		defer mu.Unlock()
		wantQuery := `'folder-1' in parents and fullText contains 'design\' or \'1\'=\'1'`
		if len(queries) != 2 || queries[0] != wantQuery {
			t.Fatalf("scoped drive query was not contained: %+v", queries)
		}
	})
	t.Run("github", func(t *testing.T) {
		calls := atomic.Int64{}
		fixture := newGatewayFixture(t, "github", []string{"github.repo.read", "github.ci.list_runs", "github.pr.read"}, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.URL.Path != "/repos/owner/repo" {
				t.Errorf("unexpected github path %s", r.URL.Path)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		})
		grant(t, fixture, "github.repo.read", store.TargetScope{Owner: "owner", Repo: "repo"}, "standing", 0, 0)
		if _, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "github.repo.read", Input: jsontext.Value(`{"owner":"owner","repo":"repo"}`)}); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "github.repo.read", Input: jsontext.Value(`{"owner":"owner","repo":"other"}`)}); err == nil {
			t.Fatal("out-of-scope github repo succeeded")
		}
		if calls.Load() != 1 {
			t.Fatalf("github provider calls %d", calls.Load())
		}
	})
}

func TestTypedGatewayDoesNotFollowCredentialedRedirects(t *testing.T) {
	targetCalls := atomic.Int64{}
	targetAuthorization := atomic.Value{}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetCalls.Add(1)
		targetAuthorization.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"unexpected":true}`))
	}))
	defer target.Close()
	fixture, fake := newMCPNotionFixture(t, []string{"notion.read_page"}, nil)
	fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		return true
	}
	grant(t, fixture, "notion.read_page", store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}, "standing", 0, 0)
	_, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.read_page", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1"}`)})
	if err == nil {
		t.Fatal("redirected credentialed read unexpectedly succeeded")
	}
	if targetCalls.Load() != 0 {
		t.Fatalf("credentialed redirect was followed %d times with authorization %v", targetCalls.Load(), targetAuthorization.Load())
	}
}

func TestMutatingActionReceiptReuseDigestMismatchUncertaintyAndReconciliation(t *testing.T) {
	var mu sync.Mutex
	writeContents := map[string]string{}
	writes := atomic.Int64{}
	closeNext := atomic.Bool{}
	fixture, fake := newMCPNotionFixture(t, []string{"notion.update_page"}, nil)
	fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		if tool == "notion_update_page" {
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "access_token": "secret-access-token"}}
		}
		if tool == "notion_read_page" {
			mu.Lock()
			content := writeContents["page-1"]
			mu.Unlock()
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "content": content}}
		}
		return mcptest.ToolOutcome{}
	}
	fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		if !strings.Contains(string(raw), "tools/call") || !strings.Contains(string(raw), "notion_update_page") {
			return false
		}
		var envelope struct {
			Params struct {
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if err := json.Unmarshal(raw, &envelope); err == nil {
			if content, ok := envelope.Params.Arguments["content"].(string); ok {
				mu.Lock()
				writeContents["page-1"] = content
				mu.Unlock()
			}
		}
		if closeNext.Swap(false) {
			writes.Add(1)
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				t.Errorf("fixture does not support hijacking")
				return true
			}
			conn, _, err := hijacker.Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return true
		}
		writes.Add(1)
		return false
	}
	scope := store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	writeGrant := grant(t, fixture, "notion.update_page", scope, "standing", 0, 0)
	input := jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"first"}`)
	first, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.update_page", Input: input, IdempotencyKey: "write-1"})
	if err != nil || first.Intent == nil || first.Intent.State != "confirmed" {
		t.Fatalf("first write: %+v %v", first, err)
	}
	if strings.Contains(first.Receipt.String(), "secret-access-token") || strings.Contains(first.Intent.ReceiptJSON, "secret-access-token") {
		t.Fatalf("receipt leaked access token: %s", first.Receipt.String())
	}
	duplicate, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.update_page", Input: input, IdempotencyKey: "write-1"})
	if err != nil || duplicate.Intent == nil || duplicate.Intent.ActionCallID != first.Intent.ActionCallID {
		t.Fatalf("duplicate write: %+v %v", duplicate, err)
	}
	if writes.Load() != 1 {
		t.Fatalf("duplicate callback replayed write; writes=%d", writes.Load())
	}
	_, err = fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.update_page", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"different"}`), IdempotencyKey: "write-1"})
	if !errors.Is(err, store.ErrActionDigestMismatch) {
		t.Fatalf("digest mismatch: %v", err)
	}
	closeNext.Store(true)
	uncertainInput := jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"uncertain"}`)
	uncertain, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.update_page", Input: uncertainInput, IdempotencyKey: "write-2"})
	if err == nil || uncertain.Intent == nil || uncertain.Intent.State != "uncertain" {
		t.Fatalf("uncertain write: %+v %v", uncertain, err)
	}
	before := writes.Load()
	_, err = fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.update_page", Input: uncertainInput, IdempotencyKey: "write-2"})
	if !errors.Is(err, store.ErrActionUncertain) {
		t.Fatalf("uncertain duplicate: %v", err)
	}
	if writes.Load() != before {
		t.Fatalf("uncertain write blindly replayed")
	}
	if _, err = fixture.store.RevokeConnectionGrant(t.Context(), writeGrant.GrantID, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	reconciled, err := fixture.gateway.ReconcileAction(t.Context(), uncertain.Intent.ActionCallID)
	if err != nil || reconciled.State != "confirmed" || !strings.Contains(reconciled.ReceiptJSON, "sum-action:"+uncertain.Intent.ActionCallID) {
		t.Fatalf("reconciled write: %+v %v", reconciled, err)
	}
	if writes.Load() != before {
		t.Fatalf("reconciliation replayed write")
	}
}

func TestTaskScopedCapabilityContainsNoCredentialAndBindsInvocation(t *testing.T) {
	calls := atomic.Int64{}
	fixture := newGatewayFixture(t, "github", []string{"github.repo.read"}, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"refresh_token":"secret-refresh-token"}`))
	})
	scope := store.TargetScope{Owner: "owner", Repo: "repo"}
	taskGrant := grant(t, fixture, "github.repo.read", scope, "task", 7, 8)
	token, err := IssueCapability(t.Context(), fixture.store, fixture.custody, CapabilityInput{ConnectionID: fixture.connection.ConnectionID, GrantID: taskGrant.GrantID, ActionID: "github.repo.read", TargetScope: scope, TaskID: 7, AttemptID: 8, ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(token, "secret-access-token") || strings.Contains(token, "secret-refresh-token") {
		t.Fatal("capability token contains a credential")
	}
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "github.repo.read", Input: jsontext.Value(`{"owner":"owner","repo":"repo"}`), Capability: token})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(result.Receipt.String(), "secret-refresh-token") {
		t.Fatalf("receipt leaked refresh token: %s", result.Receipt.String())
	}
	if calls.Load() != 1 {
		t.Fatalf("provider calls %d", calls.Load())
	}
	if _, err = IssueCapability(t.Context(), fixture.store, fixture.custody, CapabilityInput{ConnectionID: fixture.connection.ConnectionID, GrantID: taskGrant.GrantID, ActionID: "github.repo.read", TargetScope: scope, TaskID: 7, AttemptID: 8, ExpiresAt: time.Now().Add(-time.Second).UnixMilli()}, time.Now()); err == nil {
		t.Fatal("expired capability was issued")
	}
	tamperChar := "x"
	if strings.HasSuffix(token, tamperChar) {
		tamperChar = "y"
	}
	tampered := token[:len(token)-1] + tamperChar
	if _, err = fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "github.repo.read", Input: jsontext.Value(`{"owner":"owner","repo":"repo"}`), Capability: tampered}); err == nil {
		t.Fatal("tampered capability was accepted")
	}
	if _, err = fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "github.repo.read", Input: jsontext.Value(`{"owner":"owner","repo":"other"}`), Capability: token}); err == nil {
		t.Fatal("capability escaped its concrete repo scope")
	}
	if _, err = fixture.store.RevokeConnectionGrant(t.Context(), taskGrant.GrantID, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "github.repo.read", Input: jsontext.Value(`{"owner":"owner","repo":"repo"}`), Capability: token}); err == nil {
		t.Fatal("capability remained valid after grant revocation")
	}
	if calls.Load() != 1 {
		t.Fatalf("invalid capability uses reached provider; calls %d", calls.Load())
	}
}

func TestProviderRequiredQuestionIsDurableAndDistinct(t *testing.T) {
	fixture := newGatewayFixture(t, "google", []string{"google.docs.read"}, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPreconditionRequired)
		_, _ = w.Write([]byte(`{"provider_required_question":{"request_id":"req-1","version":2,"action":"google.confirm_document_access","target":{"document_id":"doc-1","echo":"secret-access-token"},"choices":["allow","decline"],"expires_in_ms":30000,"continuation_ref":"continuation-secret-access-token","prior_completed_step_receipts":[{"step":"read","state":"confirmed","echo":"secret-refresh-token"}]}}`))
	})
	fixedNow := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	fixture.gateway.now = func() time.Time { return fixedNow }
	grant(t, fixture, "google.docs.read", store.TargetScope{DocumentID: "doc-1"}, "standing", 0, 0)
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "google.docs.read", Input: jsontext.Value(`{"document_id":"doc-1"}`), TaskID: 7, RunID: 8, StepID: 9})
	if err == nil || result.Question == nil {
		t.Fatalf("provider question result: %+v %v", result, err)
	}
	question := *result.Question
	if question.State != "pending" || question.ProviderRequestID != "req-1" || question.ProviderRequestVersion != 2 || question.OriginatingTaskID != 7 || question.OriginatingRunID != 8 || question.OriginatingStepID != 9 || question.ContinuationRef != "continuation-[redacted]" || question.ExpiresAt != fixedNow.Add(30*time.Second).UnixMilli() {
		t.Fatalf("unexpected question %+v", question)
	}
	if question.Choices == nil || len(question.Choices) != 2 {
		t.Fatalf("choices are not an explicit slice: %+v", question.Choices)
	}
	stored, err := fixture.store.InspectProviderQuestion(context.Background(), question.QuestionID)
	if err != nil || stored.State != "pending" || !strings.Contains(stored.PriorCompletedStepReceipts.String(), `"step":"read"`) {
		t.Fatalf("stored question %+v %v", stored, err)
	}
	if strings.Contains(stored.Target.String(), "secret-access-token") || strings.Contains(stored.PriorCompletedStepReceipts.String(), "secret-refresh-token") || strings.Contains(stored.ContinuationRef, "secret-access-token") {
		t.Fatalf("provider question leaked credential material: %+v", stored)
	}
	if !strings.Contains(stored.Target.String(), "[redacted]") || !strings.Contains(stored.PriorCompletedStepReceipts.String(), "[redacted]") {
		t.Fatalf("provider question credential material was not redacted: %+v", stored)
	}
}

func TestMutatingCompletionNeverOverwritesIdentityUncertainty(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	fixture, fake := newMCPNotionFixture(t, []string{"notion.update_page"}, func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		if tool != "notion_update_page" {
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"}}
		}
		enterOnce.Do(func() { close(entered) })
		<-release
		return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"}}
	})
	_ = fake
	scope := store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	grant(t, fixture, "notion.update_page", scope, "standing", 0, 0)
	type outcome struct {
		result InvokeResult
		err    error
	}
	outcomes := make(chan outcome, 1)
	go func() {
		result, err := fixture.gateway.Invoke(context.Background(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.update_page", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"race"}`), IdempotencyKey: "identity-race"})
		outcomes <- outcome{result: result, err: err}
	}()
	<-entered
	replacement := store.ConnectionSpec{Provider: fixture.connection.Provider, AccountID: "replacement-account", AccountLabel: "Replacement", WorkspaceID: "ws-1", ServerURL: fake.URL(), SupportedActions: fixture.connection.SupportedActions, EventCapabilities: fixture.connection.EventCapabilities}
	if _, err := fixture.store.ReplaceConnectionAccount(context.Background(), fixture.connection.ConnectionID, replacement, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	close(release)
	completed := <-outcomes
	if completed.err == nil || completed.result.Intent == nil {
		t.Fatalf("identity-racing write unexpectedly completed cleanly: %+v %v", completed.result, completed.err)
	}
	intent, err := fixture.store.InspectActionIntent(context.Background(), completed.result.Intent.ActionCallID)
	if err != nil || intent.State != "uncertain" || !strings.Contains(intent.ErrorText, "identity changed") {
		t.Fatalf("identity replacement uncertainty was overwritten: %+v %v", intent, err)
	}
	if _, err = fixture.gateway.ReconcileAction(context.Background(), intent.ActionCallID); err == nil || !strings.Contains(err.Error(), "replaced connection epoch") {
		t.Fatalf("replaced epoch reconciliation: %v", err)
	}
}

func TestGatewaySerializationIsPerConnectionNotGlobal(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	fixture, fake := newMCPNotionFixture(t, []string{"notion.read_page"}, func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		if arguments["page_id"] == "page-1" {
			enterOnce.Do(func() { close(entered) })
			<-release
		}
		pageID, _ := arguments["page_id"].(string)
		return mcptest.ToolOutcome{Structured: map[string]any{"page_id": pageID, "workspace_id": "ws-1"}}
	})
	firstScope := store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	secondScope := store.TargetScope{WorkspaceID: "ws-1", PageID: "page-2"}
	grant(t, fixture, "notion.read_page", firstScope, "standing", 0, 0)
	second, err := fixture.store.RegisterConnection(t.Context(), store.ConnectionSpec{Provider: "notion", AccountID: "acct-2", AccountLabel: "Second", WorkspaceID: "ws-1", ServerURL: fake.URL(), SupportedActions: []string{"notion.read_page"}, EventCapabilities: []string{}}, 1002)
	if err != nil {
		t.Fatal(err)
	}
	if err = fixture.custody.Put(t.Context(), auth.CredentialKey(second.ConnectionID, second.AccountEpoch), auth.Credential{AccessToken: "second-token", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.store.GrantConnection(t.Context(), store.GrantSpec{ConnectionID: second.ConnectionID, AccountEpoch: second.AccountEpoch, ActionID: "notion.read_page", TargetScope: secondScope, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 1003); err != nil {
		t.Fatal(err)
	}
	firstDone := make(chan error, 1)
	go func() {
		_, err := fixture.gateway.Invoke(context.Background(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.read_page", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1"}`)})
		firstDone <- err
	}()
	<-entered
	secondCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	_, secondErr := fixture.gateway.Invoke(secondCtx, InvokeInput{ConnectionID: second.ConnectionID, ActionID: "notion.read_page", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-2"}`)})
	cancel()
	if secondErr != nil {
		t.Fatalf("independent connection convoyed behind the first request: %v", secondErr)
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
}

func TestNotionMutationsUseMCPWireShapes(t *testing.T) {
	var mu sync.Mutex
	protocolVersions := make([]string, 0)
	fixture, fake := newMCPNotionFixture(t, []string{"notion.update_page", "notion.append_brief"}, func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"}}
	})
	fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		mu.Lock()
		protocolVersions = append(protocolVersions, r.Header.Get("MCP-Protocol-Version"))
		mu.Unlock()
		return false
	}
	scope := store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	grant(t, fixture, "notion.update_page", scope, "standing", 0, 0)
	grant(t, fixture, "notion.append_brief", scope, "standing", 0, 0)
	input := jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"brief"}`)
	if _, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.update_page", Input: input, IdempotencyKey: "shape-update"}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.append_brief", Input: input, IdempotencyKey: "shape-append"}); err != nil {
		t.Fatal(err)
	}
	calls := fake.Calls()
	if len(calls) != 4 {
		t.Fatalf("captured membership-check plus mutation count %d", len(calls))
	}
	if calls[0].Tool != "notion_read_page" || calls[2].Tool != "notion_read_page" {
		t.Fatalf("workspace-scoped writes did not perform pre-dispatch membership reads: %+v", calls)
	}
	update := calls[1]
	if update.Tool != "notion_update_page" {
		t.Fatalf("update tool %q", update.Tool)
	}
	if update.Arguments["page_id"] != "page-1" || update.Arguments["workspace_id"] != "ws-1" {
		t.Fatalf("update call did not enforce the concrete destination on the wire: %+v", update.Arguments)
	}
	content, _ := update.Arguments["content"].(string)
	if !strings.Contains(content, "brief") || !strings.Contains(content, "sum-action:") {
		t.Fatalf("update content lost the brief or the reconciliation marker: %q", content)
	}
	appendCall := calls[3]
	if appendCall.Tool != "notion_append_brief" {
		t.Fatalf("append tool %q", appendCall.Tool)
	}
	appendContent, _ := appendCall.Arguments["content"].(string)
	if !strings.Contains(appendContent, "sum-action:") {
		t.Fatalf("append payload omitted the reconciliation marker: %q", appendContent)
	}
	if appendCall.SessionID == "" || appendCall.SessionID != update.SessionID {
		t.Fatalf("session identifier was not stable across calls: %q vs %q", update.SessionID, appendCall.SessionID)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, version := range protocolVersions {
		if version != "2025-06-18" {
			t.Fatalf("mcp protocol version header missing on the wire: %v", protocolVersions)
		}
	}
}

func TestNotionReconciliationRefusesTruncatedReadback(t *testing.T) {
	credential := auth.Credential{AccessToken: "reconcile-token", TokenType: "Bearer"}
	intent := store.ActionIntent{ActionCallID: "ac_reconcile", ActionID: "notion.append_brief", TargetScope: store.TargetScope{PageID: "page-1"}}
	fake := mcptest.NewNotion()
	defer fake.Close()
	fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"}, Text: "padding " + strings.Repeat("x", 256*1024)}
	}
	connection := store.Connection{Provider: "notion", ServerURL: fake.URL()}
	adapter := DefaultAdapters(fake.HTTPClient())["notion"]
	reconciliation, err := adapter.Reconcile(t.Context(), connection, intent, credential)
	if err == nil || reconciliation.State == ReconcileConfirmed {
		t.Fatalf("truncated reconciliation readback was settled: %+v err=%v", reconciliation, err)
	}
}

func TestProviderQuestionPersistenceFailureIsExplicit(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	fixture, _ := newMCPNotionFixture(t, []string{"notion.read_page"}, func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		enterOnce.Do(func() { close(entered) })
		<-release
		return mcptest.ToolOutcome{Question: &mcptest.Question{RequestID: "persistence-probe", Version: 1, Action: "notion.confirm_write", Target: map[string]any{}, Choices: []string{"allow", "decline"}}}
	})
	scope := store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	grant(t, fixture, "notion.read_page", scope, "standing", 0, 0)
	type outcome struct {
		result InvokeResult
		err    error
	}
	outcomes := make(chan outcome, 1)
	go func() {
		result, err := fixture.gateway.Invoke(context.Background(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.read_page", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1"}`)})
		outcomes <- outcome{result: result, err: err}
	}()
	<-entered
	if err := fixture.store.Close(); err != nil {
		t.Fatal(err)
	}
	close(release)
	completed := <-outcomes
	if completed.err == nil || !strings.Contains(completed.err.Error(), "provider question persistence failed") {
		t.Fatalf("question persistence failure was not explicit: %+v %v", completed.result, completed.err)
	}
}

func TestTruncatedReconciliationReadbackLeavesIntentUncertain(t *testing.T) {
	readCount := atomic.Int64{}
	fixture, fake := newMCPNotionFixture(t, []string{"notion.update_page"}, func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		if tool == "notion_read_page" {
			if readCount.Add(1) == 1 {
				return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"}}
			}
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"}, Text: strings.Repeat("x", 256*1024)}
		}
		return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"}}
	})
	fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		if !strings.Contains(string(raw), "notion_update_page") {
			return false
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("fixture does not support hijacking")
			return true
		}
		conn, _, err := hijacker.Hijack()
		if err == nil {
			_ = conn.Close()
		}
		return true
	}
	scope := store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	grant(t, fixture, "notion.update_page", scope, "standing", 0, 0)
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.update_page", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"truncated-readback"}`), IdempotencyKey: "truncated-readback"})
	if err == nil || result.Intent == nil || result.Intent.State != "uncertain" {
		t.Fatalf("lost write response did not become uncertain: %+v %v", result, err)
	}
	if _, err = fixture.gateway.ReconcileAction(t.Context(), result.Intent.ActionCallID); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("truncated reconciliation error: %v", err)
	}
	intent, err := fixture.store.InspectActionIntent(t.Context(), result.Intent.ActionCallID)
	if err != nil || intent.State != "uncertain" {
		t.Fatalf("truncated readback changed uncertain intent: %+v %v", intent, err)
	}
}

func TestReconcileUsesRecordedGrantProvenanceAfterRevocation(t *testing.T) {
	var mu sync.Mutex
	writeContent := ""
	fixture, fake := newMCPNotionFixture(t, []string{"notion.update_page"}, func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		if tool == "notion_read_page" {
			mu.Lock()
			content := writeContent
			mu.Unlock()
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "content": content}}
		}
		return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"}}
	})
	fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		if !strings.Contains(string(raw), "notion_update_page") {
			return false
		}
		var envelope struct {
			Params struct {
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if err := json.Unmarshal(raw, &envelope); err == nil {
			if content, ok := envelope.Params.Arguments["content"].(string); ok {
				mu.Lock()
				writeContent = content
				mu.Unlock()
			}
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("fixture does not support hijacking")
			return true
		}
		conn, _, err := hijacker.Hijack()
		if err == nil {
			_ = conn.Close()
		}
		return true
	}
	scope := store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	writeGrant := grant(t, fixture, "notion.update_page", scope, "standing", 0, 0)
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.update_page", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"revoked-grant-reconcile"}`), IdempotencyKey: "revoked-grant-reconcile"})
	if err == nil || result.Intent == nil || result.Intent.State != "uncertain" || result.Intent.GrantID != writeGrant.GrantID {
		t.Fatalf("uncertain write provenance: %+v %v", result, err)
	}
	if _, err = fixture.store.RevokeConnectionGrant(t.Context(), writeGrant.GrantID, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	reconciled, err := fixture.gateway.ReconcileAction(t.Context(), result.Intent.ActionCallID)
	if err != nil || reconciled.State != "confirmed" {
		t.Fatalf("reconciliation after write grant revocation: %+v %v", reconciled, err)
	}
}
