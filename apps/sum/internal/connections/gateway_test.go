package connections

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type gatewayFixture struct {
	store      *store.Store
	custody    *auth.FileCustody
	gateway    *Gateway
	server     *httptest.Server
	connection store.Connection
}

func newGatewayFixture(t *testing.T, provider string, actions []string, handler http.HandlerFunc) gatewayFixture {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	st, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	custody, err := auth.OpenFileCustody(filepath.Join(t.TempDir(), "custody"))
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
	return gatewayFixture{store: st, custody: custody, gateway: gateway, server: server, connection: connection}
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
	paths := make([]string, 0)
	authorizations := make([]string, 0)
	fixture := newGatewayFixture(t, "notion", []string{"notion.search", "notion.read_page", "notion.update_page", "notion.append_brief"}, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		authorizations = append(authorizations, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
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
	mu.Lock()
	if len(paths) != 1 || paths[0] != "/v1/pages/page-1" || len(authorizations) != 1 || authorizations[0] != "Bearer secret-access-token" {
		mu.Unlock()
		t.Fatalf("provider saw unexpected requests paths=%v authorizations=%v", paths, authorizations)
	}
	mu.Unlock()
}

func TestTypedGatewayRejectsUnscopedNotionDestinationRestriction(t *testing.T) {
	calls := atomic.Int64{}
	fixture := newGatewayFixture(t, "notion", []string{"notion.read_page"}, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	grant(t, fixture, "notion.read_page", store.TargetScope{}, "standing", 0, 0)
	_, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.read_page", Input: jsontext.Value(`{"page_id":"page-1"}`)})
	if err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("unscoped notion grant: %v", err)
	}
	if calls.Load() != 0 {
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
	fixture := newGatewayFixture(t, "notion", []string{"notion.read_page"}, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/pages/page-1" {
			http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
			return
		}
		http.NotFound(w, r)
	})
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
	writes := map[string]string{}
	patches := atomic.Int64{}
	closeNext := atomic.Bool{}
	fixture := newGatewayFixture(t, "notion", []string{"notion.update_page"}, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			patches.Add(1)
			var body map[string]any
			requestBody, readErr := io.ReadAll(r.Body)
			if readErr != nil {
				t.Errorf("mutation body read: %v", readErr)
			}
			if err := json.Unmarshal(requestBody, &body); err != nil {
				t.Errorf("mutation body: %v", err)
			}
			page := strings.TrimPrefix(r.URL.Path, "/v1/pages/")
			mu.Lock()
			writes[page], _ = body["content"].(string)
			mu.Unlock()
			if closeNext.Swap(false) {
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
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"access_token":"secret-access-token"}`))
			return
		}
		page := strings.TrimPrefix(r.URL.Path, "/v1/pages/")
		mu.Lock()
		content := writes[page]
		mu.Unlock()
		response, _ := json.Marshal(map[string]string{"content": content})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	})
	scope := store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	grant(t, fixture, "notion.update_page", scope, "standing", 0, 0)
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
	if patches.Load() != 1 {
		t.Fatalf("duplicate callback replayed write; patches=%d", patches.Load())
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
	before := patches.Load()
	_, err = fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.update_page", Input: uncertainInput, IdempotencyKey: "write-2"})
	if !errors.Is(err, store.ErrActionUncertain) {
		t.Fatalf("uncertain duplicate: %v", err)
	}
	if patches.Load() != before {
		t.Fatalf("uncertain write blindly replayed")
	}
	reconciled, err := fixture.gateway.ReconcileAction(t.Context(), uncertain.Intent.ActionCallID)
	if err != nil || reconciled.State != "confirmed" || !strings.Contains(reconciled.ReceiptJSON, "sum-action:"+uncertain.Intent.ActionCallID) {
		t.Fatalf("reconciled write: %+v %v", reconciled, err)
	}
	if patches.Load() != before {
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
		_, _ = w.Write([]byte(`{"provider_required_question":{"request_id":"req-1","version":2,"action":"google.confirm_document_access","target":{"document_id":"doc-1","echo":"secret-access-token"},"choices":["allow","decline"],"continuation_ref":"continuation-secret-access-token","prior_completed_step_receipts":[{"step":"read","state":"confirmed","echo":"secret-refresh-token"}]}}`))
	})
	grant(t, fixture, "google.docs.read", store.TargetScope{DocumentID: "doc-1"}, "standing", 0, 0)
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "google.docs.read", Input: jsontext.Value(`{"document_id":"doc-1"}`), TaskID: 7, RunID: 8, StepID: 9})
	if err == nil || result.Question == nil {
		t.Fatalf("provider question result: %+v %v", result, err)
	}
	question := *result.Question
	if question.State != "pending" || question.ProviderRequestID != "req-1" || question.ProviderRequestVersion != 2 || question.OriginatingTaskID != 7 || question.OriginatingRunID != 8 || question.OriginatingStepID != 9 || question.ContinuationRef != "continuation-[redacted]" {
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
