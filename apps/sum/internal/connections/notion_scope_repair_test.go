package connections

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/mcptest"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestNotionWorkspaceWriteRequiresProviderVerifiedMembership(t *testing.T) {
	hook := func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		if tool == mcpToolNotionReadPage {
			pageID, _ := arguments["page_id"].(string)
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": pageID, "workspace_id": "ws-other", "parent_id": "parent-1"}}
		}
		return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": "parent-1"}}
	}
	fixture, fake := newMCPNotionFixture(t, []string{"notion.append_brief"}, hook)
	// A workspace-only grant must not become authority over an arbitrary page
	// merely because the caller labels that page with the granted workspace id.
	grant(t, fixture, "notion.append_brief", store.TargetScope{WorkspaceID: "ws-1"}, "standing", 0, 0)
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.append_brief", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"spoofed"}`), IdempotencyKey: "workspace-spoof"})
	if err == nil || !strings.Contains(err.Error(), "could not verify") {
		t.Fatalf("spoofed workspace membership write: %+v %v", result, err)
	}
	if got := fake.ToolCalls(mcpToolNotionAppendBrief); got != 0 {
		t.Fatalf("unverified workspace page write dispatched %d times", got)
	}
	if result.Intent == nil || result.Intent.State != "failed" {
		t.Fatalf("pre-dispatch membership failure intent: %+v", result.Intent)
	}
}

func TestNotionPostDispatchMissingWorkspaceEvidenceIsUncertain(t *testing.T) {
	hook := func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		if tool == mcpToolNotionReadPage {
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": "parent-1"}}
		}
		// The write was dispatched, but its response omits the workspace evidence
		// needed to prove where it landed. That is ambiguous, not a clean failure.
		return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "parent_id": "parent-1"}}
	}
	fixture, fake := newMCPNotionFixture(t, []string{"notion.append_brief"}, hook)
	grant(t, fixture, "notion.append_brief", store.TargetScope{WorkspaceID: "ws-1"}, "standing", 0, 0)
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.append_brief", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"post-dispatch"}`), IdempotencyKey: "workspace-missing-evidence"})
	if err == nil {
		t.Fatal("post-dispatch missing workspace evidence was accepted")
	}
	if result.Intent == nil || result.Intent.State != "uncertain" {
		t.Fatalf("post-dispatch unverifiable write intent: %+v err=%v", result.Intent, err)
	}
	if got := fake.ToolCalls(mcpToolNotionAppendBrief); got != 1 {
		t.Fatalf("write dispatch count %d", got)
	}
}

func TestNotionSearchRequiresScopeOnEveryResult(t *testing.T) {
	cases := []struct {
		name    string
		results []any
		input   string
		want    string
	}{
		{
			name: "missing workspace on one result",
			results: []any{
				map[string]any{"page_id": "page-1", "workspace_id": "ws-1"},
				map[string]any{"page_id": "page-2"},
			},
			input: `{"workspace_id":"ws-1","query":"brief"}`,
			want:  "no workspace identity",
		},
		{
			name: "wrong parent on one result",
			results: []any{
				map[string]any{"page_id": "page-1", "parent_id": "parent-1"},
				map[string]any{"page_id": "page-2", "parent_id": "parent-2"},
			},
			input: `{"parent_id":"parent-1","query":"brief"}`,
			want:  "outside the requested parent",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture, _ := newMCPNotionFixture(t, []string{"notion.search"}, func(tool string, arguments map[string]any) mcptest.ToolOutcome {
				return mcptest.ToolOutcome{Structured: map[string]any{"workspace_id": "ws-1", "parent_id": "parent-1", "results": tc.results}}
			})
			scope := store.TargetScope{WorkspaceID: "ws-1"}
			if strings.Contains(tc.input, "parent_id") {
				scope = store.TargetScope{ParentID: "parent-1"}
			}
			grant(t, fixture, "notion.search", scope, "standing", 0, 0)
			_, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.search", Input: jsontext.Value(tc.input)})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("search scope evidence failure %q: %v", tc.want, err)
			}
		})
	}
}

func TestNotionReconciliationIgnoresEnvelopeMarkerSpoof(t *testing.T) {
	var writeContent atomic.Value
	var writeReturned atomic.Bool
	fixture, fake := newMCPNotionFixture(t, []string{"notion.update_page"}, func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		switch tool {
		case mcpToolNotionReadPage:
			if !writeReturned.Load() {
				return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": "parent-1"}}
			}
			content, _ := writeContent.Load().(string)
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": "parent-1", "content": "clean page body", "note": content}}
		case mcpToolNotionUpdatePage:
			content, _ := arguments["content"].(string)
			writeContent.Store(content)
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": "parent-1"}}
		}
		return mcptest.ToolOutcome{}
	})
	fake.DropResponse = func(tool string) bool {
		if tool != mcpToolNotionUpdatePage {
			return false
		}
		writeReturned.Store(true)
		return true
	}
	grant(t, fixture, "notion.update_page", store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}, "standing", 0, 0)
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.update_page", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"uncertain body"}`), IdempotencyKey: "envelope-marker-spoof"})
	if err == nil || result.Intent == nil || result.Intent.State != "uncertain" {
		t.Fatalf("lost write did not become uncertain: %+v %v", result, err)
	}
	reconciled, err := fixture.gateway.ReconcileAction(t.Context(), result.Intent.ActionCallID)
	if err != nil {
		t.Fatalf("reconcile envelope spoof: %v", err)
	}
	if reconciled.State != "failed" {
		t.Fatalf("envelope marker spoof was accepted as page-content evidence: %+v", reconciled)
	}
}

func TestNotionReconciliationRejectsSerializedEnvelopeAsPageContent(t *testing.T) {
	fake := mcptest.NewNotion()
	defer fake.Close()
	fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		return mcptest.ToolOutcome{
			Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"},
			Text:       `{"page_id":"page-1","workspace_id":"ws-1","note":"metadata sum-action:ac_envelope_text"}`,
		}
	}
	adapter := newNotionMCPAdapter(fake.HTTPClient())
	intent := store.ActionIntent{ActionCallID: "ac_envelope_text", ActionID: "notion.update_page", TargetScope: store.TargetScope{PageID: "page-1", WorkspaceID: "ws-1"}}
	reconciliation, err := adapter.Reconcile(t.Context(), mcpConnection(fake.URL()), intent, mcpCredential())
	if err != nil {
		t.Fatalf("serialized envelope readback should remain explicitly uncertain, not error: %v", err)
	}
	if reconciliation.State != ReconcileUncertain {
		t.Fatalf("serialized envelope metadata marker did not remain uncertain: %+v", reconciliation)
	}
}

func TestNotionParentAndDatabaseGrantScopeEnforcement(t *testing.T) {
	t.Run("conflicting aliases rejected", func(t *testing.T) {
		adapter := newNotionMCPAdapter(nil)
		_, _, err := adapter.ValidateInput("notion.update_page", jsontext.Value(`{"page_id":"page-1","parent_id":"parent-1","database_id":"parent-2","content":"x"}`))
		if err == nil || !strings.Contains(err.Error(), "aliases conflict") {
			t.Fatalf("conflicting parent/database aliases: %v", err)
		}
	})

	newParentFixture := func(t *testing.T, readParent string) (gatewayFixture, *mcptest.Server) {
		return newMCPNotionFixture(t, []string{"notion.update_page"}, func(tool string, arguments map[string]any) mcptest.ToolOutcome {
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": readParent}}
		})
	}

	t.Run("database alias in scope succeeds", func(t *testing.T) {
		fixture, fake := newParentFixture(t, "parent-1")
		grant(t, fixture, "notion.update_page", store.TargetScope{ParentID: "parent-1"}, "standing", 0, 0)
		result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.update_page", Input: jsontext.Value(`{"page_id":"page-1","database_id":"parent-1","content":"database scoped"}`), IdempotencyKey: "database-in-scope"})
		if err != nil {
			t.Fatalf("in-scope database write: %+v %v", result, err)
		}
		if got := fake.ToolCalls(mcpToolNotionUpdatePage); got != 1 {
			t.Fatalf("in-scope database write count %d", got)
		}
	})

	t.Run("different parent is outside scope before dispatch", func(t *testing.T) {
		fixture, fake := newParentFixture(t, "parent-1")
		grant(t, fixture, "notion.update_page", store.TargetScope{ParentID: "parent-1"}, "standing", 0, 0)
		_, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.update_page", Input: jsontext.Value(`{"page_id":"page-1","parent_id":"parent-2","content":"outside"}`), IdempotencyKey: "parent-out-of-scope"})
		if err == nil {
			t.Fatal("out-of-scope parent write was accepted")
		}
		if got := fake.ToolCalls(mcpToolNotionUpdatePage); got != 0 {
			t.Fatalf("out-of-scope parent write dispatched %d times", got)
		}
	})

	t.Run("unverified parent membership fails before dispatch", func(t *testing.T) {
		fixture, fake := newParentFixture(t, "parent-2")
		grant(t, fixture, "notion.update_page", store.TargetScope{ParentID: "parent-1"}, "standing", 0, 0)
		_, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.update_page", Input: jsontext.Value(`{"page_id":"page-1","parent_id":"parent-1","content":"spoofed parent"}`), IdempotencyKey: "parent-membership-spoof"})
		if err == nil || !strings.Contains(err.Error(), "could not verify") {
			t.Fatalf("spoofed parent membership write: %v", err)
		}
		if got := fake.ToolCalls(mcpToolNotionUpdatePage); got != 0 {
			t.Fatalf("unverified parent write dispatched %d times", got)
		}
	})
}

func TestNotionReconciliationReceiptUsesOnlyVerifiedRequestedScope(t *testing.T) {
	cases := []struct {
		name           string
		scope          store.TargetScope
		providerLabels map[string]any
		forbidden      []string
	}{
		{
			name:           "workspace requested parent unrequested",
			scope:          store.TargetScope{PageID: "page-1", WorkspaceID: "ws-1"},
			providerLabels: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": "unverified-parent"},
			forbidden:      []string{"unverified-parent"},
		},
		{
			name:           "parent requested workspace unrequested",
			scope:          store.TargetScope{PageID: "page-1", ParentID: "parent-1"},
			providerLabels: map[string]any{"page_id": "page-1", "parent_id": "parent-1", "workspace_id": "unverified-workspace"},
			forbidden:      []string{"unverified-workspace"},
		},
		{
			name:           "neither parent nor workspace requested",
			scope:          store.TargetScope{PageID: "page-1"},
			providerLabels: map[string]any{"page_id": "page-1", "parent_id": "unverified-parent", "workspace_id": "unverified-workspace"},
			forbidden:      []string{"unverified-parent", "unverified-workspace"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const actionCallID = "ac_receipt_scope"
			fake := mcptest.NewNotion()
			defer fake.Close()
			fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
				if tool != mcpToolNotionReadPage {
					return mcptest.ToolOutcome{}
				}
				structured := map[string]any{"content": "body sum-action:" + actionCallID}
				for key, value := range tc.providerLabels {
					structured[key] = value
				}
				return mcptest.ToolOutcome{Structured: structured}
			}
			adapter := newNotionMCPAdapter(fake.HTTPClient())
			intent := store.ActionIntent{ActionCallID: actionCallID, ActionID: "notion.append_brief", TargetScope: tc.scope}
			reconciliation, err := adapter.Reconcile(t.Context(), mcpConnection(fake.URL()), intent, mcpCredential())
			if err != nil {
				t.Fatalf("requested-scope reconciliation: %v", err)
			}
			if reconciliation.State != ReconcileConfirmed {
				t.Fatalf("requested-scope reconciliation state %+v", reconciliation)
			}
			var receipt map[string]string
			if err = json.Unmarshal(reconciliation.Receipt, &receipt); err != nil {
				t.Fatalf("reconciliation receipt did not decode: %s %v", reconciliation.Receipt.String(), err)
			}
			if receipt["page_id"] != tc.scope.PageID {
				t.Fatalf("receipt page scope %+v", receipt)
			}
			if tc.scope.WorkspaceID == "" {
				if _, present := receipt["workspace_id"]; present {
					t.Fatalf("receipt copied an unrequested workspace label: %+v", receipt)
				}
			} else if receipt["workspace_id"] != tc.scope.WorkspaceID {
				t.Fatalf("receipt omitted the requested verified workspace label: %+v", receipt)
			}
			if tc.scope.ParentID == "" {
				if _, present := receipt["parent_id"]; present {
					t.Fatalf("receipt copied an unrequested parent label: %+v", receipt)
				}
			} else if receipt["parent_id"] != tc.scope.ParentID {
				t.Fatalf("receipt omitted the requested verified parent label: %+v", receipt)
			}
			for _, forbidden := range tc.forbidden {
				if strings.Contains(reconciliation.Receipt.String(), forbidden) {
					t.Fatalf("receipt copied unrequested provider label %q: %s", forbidden, reconciliation.Receipt.String())
				}
			}
		})
	}
}

func TestNotionReconciliationVerifiesParentScopeBeforeMarkerEvidence(t *testing.T) {
	for _, tc := range []struct {
		name       string
		readParent string
		applied    bool
	}{
		{name: "outside parent", readParent: "parent-2", applied: false},
		{name: "inside parent", readParent: "parent-1", applied: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := mcptest.NewNotion()
			defer fake.Close()
			fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
				return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "parent_id": tc.readParent, "content": "body sum-action:ac_parent_reconcile"}}
			}
			adapter := newNotionMCPAdapter(fake.HTTPClient())
			intent := store.ActionIntent{ActionCallID: "ac_parent_reconcile", ActionID: "notion.append_brief", TargetScope: store.TargetScope{PageID: "page-1", ParentID: "parent-1"}}
			reconciliation, err := adapter.Reconcile(t.Context(), mcpConnection(fake.URL()), intent, mcpCredential())
			if tc.applied && err != nil {
				t.Fatalf("in-scope parent reconciliation: %v", err)
			}
			if !tc.applied && err == nil {
				t.Fatal("out-of-scope parent readback did not reject reconciliation")
			}
			confirmed := reconciliation.State == ReconcileConfirmed
			if confirmed != tc.applied {
				t.Fatalf("parent reconciliation confirmed=%v want %v (%+v)", confirmed, tc.applied, reconciliation)
			}
		})
	}
}

func TestNotionConflictingReturnedDestinationAliasesFailClosed(t *testing.T) {
	t.Run("preflight conflict refuses before mutation dispatch", func(t *testing.T) {
		fixture, fake := newMCPNotionFixture(t, []string{"notion.update_page"}, func(tool string, arguments map[string]any) mcptest.ToolOutcome {
			if tool == mcpToolNotionReadPage {
				return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "parent_id": "good-parent", "database_id": "bad-parent"}}
			}
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "parent_id": "good-parent"}}
		})
		grant(t, fixture, "notion.update_page", store.TargetScope{ParentID: "good-parent", PageID: "page-1"}, "standing", 0, 0)
		result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.update_page", Input: jsontext.Value(`{"page_id":"page-1","parent_id":"good-parent","content":"conflict preflight"}`), IdempotencyKey: "conflicting-preflight"})
		if err == nil || !strings.Contains(err.Error(), "conflicting destination aliases") {
			t.Fatalf("conflicting preflight aliases were accepted: %+v %v", result, err)
		}
		if got := fake.ToolCalls(mcpToolNotionUpdatePage); got != 0 {
			t.Fatalf("conflicting preflight aliases allowed %d mutation dispatches", got)
		}
	})

	t.Run("post-write conflict is uncertain", func(t *testing.T) {
		fixture, fake := newMCPNotionFixture(t, []string{"notion.update_page"}, func(tool string, arguments map[string]any) mcptest.ToolOutcome {
			if tool == mcpToolNotionReadPage {
				return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "parent_id": "good-parent"}}
			}
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "parent_id": "good-parent", "database_id": "bad-parent"}}
		})
		grant(t, fixture, "notion.update_page", store.TargetScope{ParentID: "good-parent", PageID: "page-1"}, "standing", 0, 0)
		result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.update_page", Input: jsontext.Value(`{"page_id":"page-1","parent_id":"good-parent","content":"conflict postwrite"}`), IdempotencyKey: "conflicting-postwrite"})
		if err == nil {
			t.Fatal("conflicting post-write aliases were accepted")
		}
		if result.Intent == nil || result.Intent.State != "uncertain" {
			t.Fatalf("conflicting post-write aliases did not remain uncertain: %+v", result.Intent)
		}
		if got := fake.ToolCalls(mcpToolNotionUpdatePage); got != 1 {
			t.Fatalf("post-write fixture dispatched %d times, want exactly one", got)
		}
	})

	t.Run("search result item conflict is rejected", func(t *testing.T) {
		fake := mcptest.NewNotion()
		defer fake.Close()
		fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
			return mcptest.ToolOutcome{Structured: map[string]any{"results": []any{map[string]any{"page_id": "page-1", "parent_id": "good-parent", "database_id": "bad-parent"}}}}
		}
		adapter := newNotionMCPAdapter(fake.HTTPClient())
		_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: mcpConnection(fake.URL()), ActionID: "notion.search", Payload: jsontext.Value(`{"parent_id":"good-parent","query":"x"}`), Credential: mcpCredential(), Now: time.Now()})
		if actionErr == nil || !strings.Contains(actionErr.Message, "conflicting destination aliases") {
			t.Fatalf("conflicting search item aliases were accepted: %+v", actionErr)
		}
	})
}

func TestNotionReconciliationMetadataArrayStaysUncertainWithoutPageContent(t *testing.T) {
	var mu sync.Mutex
	marker := ""
	fixture, fake := newMCPNotionFixture(t, []string{"notion.update_page"}, func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		if tool == mcpToolNotionUpdatePage {
			content, _ := arguments["content"].(string)
			if index := strings.Index(content, "sum-action:"); index >= 0 {
				text := content[index:]
				if end := strings.Index(text, " "); end >= 0 {
					text = text[:end]
				}
				text = strings.TrimSuffix(text, "-->")
				mu.Lock()
				marker = strings.TrimSpace(text)
				mu.Unlock()
			}
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"}}
		}
		if tool == mcpToolNotionReadPage {
			mu.Lock()
			text := marker
			mu.Unlock()
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"}, Text: `[{"metadata":"` + text + `"}]`}
		}
		return mcptest.ToolOutcome{}
	})
	fake.DropResponse = func(tool string) bool { return tool == mcpToolNotionUpdatePage }
	grant(t, fixture, "notion.update_page", store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}, "standing", 0, 0)
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.update_page", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"metadata probe"}`), IdempotencyKey: "metadata-array-reconcile"})
	if err == nil || result.Intent == nil || result.Intent.State != "uncertain" {
		t.Fatalf("lost write did not become uncertain: %+v %v", result, err)
	}
	reconciled, reconcileErr := fixture.gateway.ReconcileAction(t.Context(), result.Intent.ActionCallID)
	if reconcileErr != nil {
		t.Fatalf("metadata-only reconciliation should retain uncertainty, not error: %v", reconcileErr)
	}
	if reconciled.State != "uncertain" {
		t.Fatalf("metadata-only array changed reconciliation state to %q", reconciled.State)
	}
	if !strings.Contains(reconciled.ErrorText, "authoritative page content") {
		t.Fatalf("metadata-only uncertainty did not explain missing authoritative content: %q", reconciled.ErrorText)
	}
	raw := jsontext.Value(`{"structuredContent":{"page_id":"page-1"},"content":[{"type":"text","text":"[{\"metadata\":\"sum-action:abc\"}]"}]}`)
	if content, present := pageContentEvidence(raw); present || content != "" {
		t.Fatalf("metadata array was treated as authoritative page content: %q present=%v", content, present)
	}
}

func TestNotionQueryOnlySearchResultsRejectConflictingDestinationAliases(t *testing.T) {
	input := map[string]any{"query": "q"}
	for name, resultJSON := range map[string]string{
		"id aliases":     `{"structuredContent":{"results":[{"id":"a","page_id":"b"}]}}`,
		"parent aliases": `{"structuredContent":{"results":[{"database_id":"a","parent_id":"b"}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			err := enforceMCPDestination("notion.search", input, jsontext.Value(resultJSON), false)
			if err == nil || !strings.Contains(err.Message, "conflicting destination aliases") {
				t.Fatalf("query-only search conflict was not fail-closed: %+v", err)
			}
		})
	}
}

func TestNotionExactActionMarkerRequiresTokenBoundary(t *testing.T) {
	if !hasExactActionMarker("prefix\n<!-- sum-action:ac_exact -->", "ac_exact") {
		t.Fatal("exact action marker in a bounded HTML marker was not recognized")
	}
	for _, content := range []string{
		"xsum-action:ac_exact",
		"sum-action:ac_exact-suffix",
		"sum-action:ac_exactx",
	} {
		if hasExactActionMarker(content, "ac_exact") {
			t.Fatalf("non-exact action marker matched in %q", content)
		}
	}
}
