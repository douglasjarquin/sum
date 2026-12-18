package connections

import (
	"encoding/json/jsontext"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/mcptest"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func mcpConnection(serverURL string) store.Connection {
	return store.Connection{Provider: "notion", ConnectionID: "conn-test", AccountEpoch: "epoch-1", ServerURL: serverURL}
}

func mcpCredential() auth.Credential {
	return auth.Credential{AccessToken: "access-token", TokenType: "Bearer"}
}

func TestMCPHandshakeSessionPropagationAndToolCatalog(t *testing.T) {
	fake := mcptest.NewNotion()
	fake.RequireSession = true
	defer fake.Close()
	fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"}}
	}
	adapter := newNotionMCPAdapter(fake.HTTPClient())
	connection := mcpConnection(fake.URL())
	result, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: connection, ActionID: "notion.read_page", Payload: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
	if actionErr != nil {
		t.Fatalf("mcp read: %+v", actionErr)
	}
	if len(result) == 0 {
		t.Fatal("mcp read carried no result")
	}
	methods := fake.Methods()
	sequence := strings.Join(methods, ",")
	if !strings.HasPrefix(sequence, "initialize,notifications/initialized,tools/list") {
		t.Fatalf("handshake order %v", methods)
	}
	calls := fake.Calls()
	if len(calls) != 1 || calls[0].Tool != "notion_read_page" {
		t.Fatalf("tool calls %+v", calls)
	}
	if calls[0].SessionID == "" || !strings.HasPrefix(calls[0].SessionID, "mcp-session-") {
		t.Fatalf("session id was not propagated on tools/call: %+v", calls[0])
	}
	if calls[0].Arguments["page_id"] != "page-1" {
		t.Fatalf("destination arguments were not enforced on the wire: %+v", calls[0].Arguments)
	}
}

func TestMCPSSEFramedResponses(t *testing.T) {
	fake := mcptest.NewNotion()
	fake.SSE = true
	fake.SSEHandshake = true
	defer fake.Close()
	fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"}}
	}
	adapter := newNotionMCPAdapter(fake.HTTPClient())
	connection := mcpConnection(fake.URL())
	result, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: connection, ActionID: "notion.read_page", Payload: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
	if actionErr != nil {
		t.Fatalf("sse mcp read: %+v", actionErr)
	}
	if len(result) == 0 {
		t.Fatal("sse mcp read carried no result")
	}
}

func TestMCPMissingRequiredToolFailsClosed(t *testing.T) {
	fake := mcptest.New()
	fake.Tools = []string{"notion_search"}
	defer fake.Close()
	adapter := newNotionMCPAdapter(fake.HTTPClient())
	connection := mcpConnection(fake.URL())
	calls := atomic.Int64{}
	fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		calls.Add(1)
		return mcptest.ToolOutcome{}
	}
	_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: connection, ActionID: "notion.read_page", Payload: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
	if actionErr == nil || !strings.Contains(actionErr.Message, "notion_read_page") {
		t.Fatalf("missing tool did not fail closed: %+v", actionErr)
	}
	if calls.Load() != 0 {
		t.Fatal("a tool call was dispatched for a tool missing from the catalog")
	}
}

func TestMCPAuthenticationFailureClassification(t *testing.T) {
	fake := mcptest.NewNotion()
	defer fake.Close()
	fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		if strings.Contains(string(raw), "tools/call") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return true
		}
		return false
	}
	adapter := newNotionMCPAdapter(fake.HTTPClient())
	connection := mcpConnection(fake.URL())
	_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: connection, ActionID: "notion.read_page", Payload: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
	if actionErr == nil || actionErr.Class != "auth_failure" {
		t.Fatalf("401 was not classified as an auth failure: %+v", actionErr)
	}
}

func TestMCPRateLimitCarriesRetryAfter(t *testing.T) {
	fake := mcptest.NewNotion()
	defer fake.Close()
	fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		if strings.Contains(string(raw), "tools/call") {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"slow down"}`))
			return true
		}
		return false
	}
	adapter := newNotionMCPAdapter(fake.HTTPClient())
	connection := mcpConnection(fake.URL())
	_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: connection, ActionID: "notion.read_page", Payload: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
	if actionErr == nil || actionErr.Class != "rate_limit" || actionErr.RetryAfterMS != 7000 {
		t.Fatalf("429 was not classified as a bounded rate limit: %+v", actionErr)
	}
}

func TestMCPMutatingServerErrorIsUncertain(t *testing.T) {
	fake := mcptest.NewNotion()
	defer fake.Close()
	fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		if strings.Contains(string(raw), "tools/call") && strings.Contains(string(raw), "notion_update_page") {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"upstream"}`))
			return true
		}
		return false
	}
	fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		if tool == "notion_read_page" {
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": "parent-1"}}
		}
		return mcptest.ToolOutcome{}
	}
	adapter := newNotionMCPAdapter(fake.HTTPClient())
	connection := mcpConnection(fake.URL())
	_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: connection, ActionID: "notion.update_page", Payload: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"brief"}`), Credential: mcpCredential(), IntentID: "ac-1", Now: time.Now()})
	if actionErr == nil || actionErr.Kind != "uncertain" {
		t.Fatalf("mutating 5xx did not become uncertain: %+v", actionErr)
	}
}

func TestMCPReadServerErrorIsFailedNotUncertain(t *testing.T) {
	fake := mcptest.NewNotion()
	defer fake.Close()
	fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		if strings.Contains(string(raw), "tools/call") {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"upstream"}`))
			return true
		}
		return false
	}
	adapter := newNotionMCPAdapter(fake.HTTPClient())
	connection := mcpConnection(fake.URL())
	_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: connection, ActionID: "notion.read_page", Payload: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
	if actionErr == nil || actionErr.Kind == "uncertain" {
		t.Fatalf("read 5xx became uncertain: %+v", actionErr)
	}
}

func TestMCPIsErrorAndRPCErrorAreFailures(t *testing.T) {
	t.Run("isError", func(t *testing.T) {
		fake := mcptest.NewNotion()
		defer fake.Close()
		fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
			return mcptest.ToolOutcome{IsError: true, Text: "tool exploded"}
		}
		adapter := newNotionMCPAdapter(fake.HTTPClient())
		_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: mcpConnection(fake.URL()), ActionID: "notion.read_page", Payload: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
		if actionErr == nil || !strings.Contains(actionErr.Message, "tool exploded") {
			t.Fatalf("isError did not surface the tool error: %+v", actionErr)
		}
	})
	t.Run("rpc error", func(t *testing.T) {
		fake := mcptest.NewNotion()
		defer fake.Close()
		fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
			return mcptest.ToolOutcome{RPCCode: -32000, RPCMessage: "wire rejection"}
		}
		adapter := newNotionMCPAdapter(fake.HTTPClient())
		_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: mcpConnection(fake.URL()), ActionID: "notion.read_page", Payload: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
		if actionErr == nil || !strings.Contains(actionErr.Message, "wire rejection") {
			t.Fatalf("rpc error did not surface: %+v", actionErr)
		}
	})
}

func TestMCPDestinationEnforcementOnResultIdentity(t *testing.T) {
	t.Run("wrong page identity fails closed", func(t *testing.T) {
		fake := mcptest.NewNotion()
		defer fake.Close()
		fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
			if tool == "notion_read_page" {
				return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": "parent-1"}}
			}
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-2", "workspace_id": "ws-1", "parent_id": "parent-1"}}
		}
		adapter := newNotionMCPAdapter(fake.HTTPClient())
		_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: mcpConnection(fake.URL()), ActionID: "notion.update_page", Payload: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"x"}`), Credential: mcpCredential(), IntentID: "ac-1", Now: time.Now()})
		if actionErr == nil || !strings.Contains(actionErr.Message, "does not match") {
			t.Fatalf("mismatched page identity was accepted: %+v", actionErr)
		}
	})
	t.Run("unverifiable identity fails closed", func(t *testing.T) {
		fake := mcptest.NewNotion()
		defer fake.Close()
		fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
			return mcptest.ToolOutcome{Structured: map[string]any{"note": "no identity at all"}}
		}
		adapter := newNotionMCPAdapter(fake.HTTPClient())
		_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: mcpConnection(fake.URL()), ActionID: "notion.read_page", Payload: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
		if actionErr == nil || !strings.Contains(actionErr.Message, "verifiable") {
			t.Fatalf("unverifiable page identity was accepted: %+v", actionErr)
		}
	})
	t.Run("matching identity accepted", func(t *testing.T) {
		fake := mcptest.NewNotion()
		defer fake.Close()
		fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"}}
		}
		adapter := newNotionMCPAdapter(fake.HTTPClient())
		result, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: mcpConnection(fake.URL()), ActionID: "notion.read_page", Payload: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
		if actionErr != nil || len(result) == 0 {
			t.Fatalf("matching destination identity: %+v", actionErr)
		}
	})
}

func TestMCPReconciliationReadbackFindsMarker(t *testing.T) {
	fake := mcptest.NewNotion()
	defer fake.Close()
	fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		if tool != "notion_read_page" {
			return mcptest.ToolOutcome{}
		}
		return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "content": `page body sum-action:ac_reconcile end`}}
	}
	adapter := newNotionMCPAdapter(fake.HTTPClient())
	intent := store.ActionIntent{ActionCallID: "ac_reconcile", ActionID: "notion.append_brief", TargetScope: store.TargetScope{PageID: "page-1"}}
	reconciliation, err := adapter.Reconcile(t.Context(), mcpConnection(fake.URL()), intent, mcpCredential())
	if err != nil || reconciliation.State != ReconcileConfirmed {
		t.Fatalf("mcp readback reconciliation: %+v err=%v", reconciliation, err)
	}
	calls := fake.Calls()
	if len(calls) != 1 || calls[0].Tool != "notion_read_page" {
		t.Fatalf("reconciliation did not read back through tools/call: %+v", calls)
	}
}

func TestMCPReconciliationWithoutMarkerStaysUnapplied(t *testing.T) {
	fake := mcptest.NewNotion()
	defer fake.Close()
	fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "content": "no marker here"}}
	}
	adapter := newNotionMCPAdapter(fake.HTTPClient())
	intent := store.ActionIntent{ActionCallID: "ac_missing", ActionID: "notion.append_brief", TargetScope: store.TargetScope{PageID: "page-1"}}
	reconciliation, err := adapter.Reconcile(t.Context(), mcpConnection(fake.URL()), intent, mcpCredential())
	if err != nil || reconciliation.State != ReconcileFailed {
		t.Fatalf("unmarked authoritative readback was not a verified nonapplication: %+v err=%v", reconciliation, err)
	}
}
