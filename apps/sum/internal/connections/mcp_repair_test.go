package connections

import (
	"bytes"
	"context"
	stdjson "encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/mcptest"
)

func mcpRequestID(t *testing.T, raw []byte) int64 {
	t.Helper()
	var envelope struct {
		ID int64 `json:"id"`
	}
	if err := stdjson.Unmarshal(raw, &envelope); err != nil || envelope.ID == 0 {
		t.Fatalf("intercepted request id missing: %s %v", raw, err)
	}
	return envelope.ID
}

func writeMCPWireEnvelope(t *testing.T, w http.ResponseWriter, sse bool, envelope map[string]any) {
	t.Helper()
	body, err := stdjson.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if sse {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", body)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func mcpReadToolResult() map[string]any {
	structured := map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": "parent-1"}
	return map[string]any{"content": []map[string]any{{"type": "text", "text": `{"page_id":"page-1"}`}}, "structuredContent": structured, "isError": false}
}

func TestMCPResponseEnvelopeIdentityValidationOnWire(t *testing.T) {
	for _, sse := range []bool{false, true} {
		framing := "json"
		if sse {
			framing = "sse"
		}
		t.Run(framing+" mismatched id is uncertain after mutation", func(t *testing.T) {
			fake := mcptest.NewNotion()
			defer fake.Close()
			fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
				if !strings.Contains(string(raw), "tools/call") || !strings.Contains(string(raw), "notion_update_page") {
					return false
				}
				writeMCPWireEnvelope(t, w, sse, map[string]any{"jsonrpc": "2.0", "id": 77, "result": mcpReadToolResult()})
				return true
			}
			adapter := newNotionMCPAdapter(fake.HTTPClient())
			_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: mcpConnection(fake.URL()), ActionID: "notion.update_page", Payload: jsontext.Value(`{"page_id":"page-1","content":"x"}`), Credential: mcpCredential(), IntentID: "ac-id-mismatch", Now: time.Now()})
			if actionErr == nil || actionErr.Kind != "uncertain" {
				t.Fatalf("mismatched mutation response id: %+v", actionErr)
			}
			if !sse && !strings.Contains(actionErr.Message, "id does not match") {
				t.Fatalf("json mismatched mutation response id error: %+v", actionErr)
			}
		})
		t.Run(framing+" wrong jsonrpc version fails", func(t *testing.T) {
			fake := mcptest.NewNotion()
			defer fake.Close()
			fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
				if !strings.Contains(string(raw), "tools/call") {
					return false
				}
				writeMCPWireEnvelope(t, w, sse, map[string]any{"jsonrpc": "2.1", "id": mcpRequestID(t, raw), "result": mcpReadToolResult()})
				return true
			}
			adapter := newNotionMCPAdapter(fake.HTTPClient())
			_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: mcpConnection(fake.URL()), ActionID: "notion.read_page", Payload: jsontext.Value(`{"page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
			if actionErr == nil || actionErr.Kind == "uncertain" || !strings.Contains(actionErr.Message, "jsonrpc") {
				t.Fatalf("wrong jsonrpc version was accepted: %+v", actionErr)
			}
		})
		t.Run(framing+" result and error together fail", func(t *testing.T) {
			fake := mcptest.NewNotion()
			defer fake.Close()
			fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
				if !strings.Contains(string(raw), "tools/call") {
					return false
				}
				writeMCPWireEnvelope(t, w, sse, map[string]any{"jsonrpc": "2.0", "id": mcpRequestID(t, raw), "result": mcpReadToolResult(), "error": map[string]any{"code": -32000, "message": "ambiguous"}})
				return true
			}
			adapter := newNotionMCPAdapter(fake.HTTPClient())
			_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: mcpConnection(fake.URL()), ActionID: "notion.read_page", Payload: jsontext.Value(`{"page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
			if actionErr == nil || !strings.Contains(actionErr.Message, "both result and error") {
				t.Fatalf("ambiguous result/error envelope was accepted: %+v", actionErr)
			}
		})
	}
}

func executeTestMCPRead(adapter *notionMCPAdapter, serverURL string) *ActionError {
	_, actionErr := adapter.Execute(context.Background(), ExecuteRequest{Connection: mcpConnection(serverURL), ActionID: "notion.read_page", Payload: jsontext.Value(`{"page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
	return actionErr
}

func countMethod(methods []string, want string) int {
	count := 0
	for _, method := range methods {
		if method == want {
			count++
		}
	}
	return count
}

func TestMCPSessionExpiryRecovery(t *testing.T) {
	t.Run("rpc unknown session safe call reinitializes", func(t *testing.T) {
		fake := mcptest.NewNotion()
		fake.RequireSession = true
		defer fake.Close()
		fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": "parent-1"}}
		}
		adapter := newNotionMCPAdapter(fake.HTTPClient())
		if actionErr := executeTestMCPRead(adapter, fake.URL()); actionErr != nil {
			t.Fatalf("initial session read: %+v", actionErr)
		}
		firstSession := fake.Calls()[0].SessionID
		fake.ExpireSessions()
		if actionErr := executeTestMCPRead(adapter, fake.URL()); actionErr != nil {
			t.Fatalf("safe read did not recover from an expired session: %+v", actionErr)
		}
		calls := fake.Calls()
		if len(calls) != 2 || calls[1].SessionID == "" || calls[1].SessionID == firstSession {
			t.Fatalf("safe recovery did not use a fresh session: %+v", calls)
		}
		if got := countMethod(fake.Methods(), "initialize"); got != 2 {
			t.Fatalf("expired session recovery initialize count %d", got)
		}
	})

	t.Run("renegotiation omits the stale session header", func(t *testing.T) {
		fake := mcptest.NewNotion()
		fake.RequireSession = true
		defer fake.Close()
		fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": "parent-1"}}
		}
		var mu sync.Mutex
		initializeSessionHeaders := []string{}
		fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
			if strings.Contains(string(raw), `"method":"initialize"`) {
				mu.Lock()
				initializeSessionHeaders = append(initializeSessionHeaders, r.Header.Get("Mcp-Session-Id"))
				mu.Unlock()
			}
			return false
		}
		adapter := newNotionMCPAdapter(fake.HTTPClient())
		if actionErr := executeTestMCPRead(adapter, fake.URL()); actionErr != nil {
			t.Fatalf("initial session read: %+v", actionErr)
		}
		fake.ExpireSessions()
		if actionErr := executeTestMCPRead(adapter, fake.URL()); actionErr != nil {
			t.Fatalf("safe read did not recover from an expired session: %+v", actionErr)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(initializeSessionHeaders) != 2 {
			t.Fatalf("initialize header capture count %d", len(initializeSessionHeaders))
		}
		for index, header := range initializeSessionHeaders {
			if header != "" {
				t.Fatalf("initialize %d carried stale session header %q", index, header)
			}
		}
	})

	t.Run("http 404 safe call reinitializes", func(t *testing.T) {
		fake := mcptest.NewNotion()
		defer fake.Close()
		fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": "parent-1"}}
		}
		adapter := newNotionMCPAdapter(fake.HTTPClient())
		if actionErr := executeTestMCPRead(adapter, fake.URL()); actionErr != nil {
			t.Fatalf("initial session read: %+v", actionErr)
		}
		var notFoundOnce atomic.Bool
		fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
			if strings.Contains(string(raw), "tools/call") && strings.Contains(string(raw), "notion_read_page") && !notFoundOnce.Swap(true) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"unknown session"}`))
				return true
			}
			return false
		}
		if actionErr := executeTestMCPRead(adapter, fake.URL()); actionErr != nil {
			t.Fatalf("safe read did not recover from HTTP session expiry: %+v", actionErr)
		}
		if got := countMethod(fake.Methods(), "initialize"); got != 2 {
			t.Fatalf("HTTP session recovery initialize count %d", got)
		}
	})

	t.Run("http 404 mutation is not replayed", func(t *testing.T) {
		fake := mcptest.NewNotion()
		defer fake.Close()
		fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": "parent-1"}}
		}
		adapter := newNotionMCPAdapter(fake.HTTPClient())
		if actionErr := executeTestMCPRead(adapter, fake.URL()); actionErr != nil {
			t.Fatalf("initial session read: %+v", actionErr)
		}
		var updateAttempts atomic.Int64
		fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
			if strings.Contains(string(raw), "tools/call") && strings.Contains(string(raw), "notion_update_page") {
				updateAttempts.Add(1)
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"unknown session"}`))
				return true
			}
			return false
		}
		_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: mcpConnection(fake.URL()), ActionID: "notion.update_page", Payload: jsontext.Value(`{"page_id":"page-1","content":"x"}`), Credential: mcpCredential(), IntentID: "ac-stale-session", Now: time.Now()})
		if actionErr == nil || actionErr.Kind == "uncertain" {
			t.Fatalf("stale-session mutation result: %+v", actionErr)
		}
		if updateAttempts.Load() != 1 {
			t.Fatalf("stale-session mutation was replayed %d times", updateAttempts.Load())
		}
		if got := countMethod(fake.Methods(), "initialize"); got != 1 {
			t.Fatalf("mutation replayed the handshake before a safe request: initialize=%d", got)
		}
		if actionErr = executeTestMCPRead(adapter, fake.URL()); actionErr != nil {
			t.Fatalf("next safe request did not reinitialize: %+v", actionErr)
		}
		if got := countMethod(fake.Methods(), "initialize"); got != 2 {
			t.Fatalf("next safe request initialize count %d", got)
		}
	})
}

func TestMCPHandshakeRejectsInvalidProtocolAndToolSchema(t *testing.T) {
	t.Run("wrong negotiated protocol version", func(t *testing.T) {
		fake := mcptest.NewNotion()
		defer fake.Close()
		fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
			if !strings.Contains(string(raw), "initialize") {
				return false
			}
			writeMCPWireEnvelope(t, w, false, map[string]any{"jsonrpc": "2.0", "id": mcpRequestID(t, raw), "result": map[string]any{"protocolVersion": "1999-01-01", "serverInfo": map[string]any{"name": "fake"}}})
			return true
		}
		adapter := newNotionMCPAdapter(fake.HTTPClient())
		actionErr := executeTestMCPRead(adapter, fake.URL())
		if actionErr == nil || !strings.Contains(actionErr.Message, "protocol version") {
			t.Fatalf("invalid negotiated protocol was accepted: %+v", actionErr)
		}
		if len(fake.Calls()) != 0 {
			t.Fatalf("tool call dispatched after invalid protocol: %+v", fake.Calls())
		}
	})

	t.Run("required tool schema incompatible", func(t *testing.T) {
		fake := mcptest.NewNotion()
		defer fake.Close()
		fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
			if !strings.Contains(string(raw), "tools/list") {
				return false
			}
			tool := func(name string, schema map[string]any) map[string]any {
				return map[string]any{"name": name, "inputSchema": schema}
			}
			objectSchema := func(required ...string) map[string]any {
				properties := map[string]any{}
				for _, field := range required {
					fieldType := "string"
					if field == "version" {
						fieldType = "integer"
					}
					properties[field] = map[string]any{"type": fieldType}
				}
				return map[string]any{"type": "object", "properties": properties, "required": required}
			}
			catalog := []map[string]any{
				tool("notion_search", objectSchema("query")),
				// notion_read_page deliberately omits the required page_id contract.
				tool("notion_read_page", objectSchema()),
				tool("notion_update_page", objectSchema("page_id", "content")),
				tool("notion_append_brief", objectSchema("page_id", "content")),
				tool("provider_settle_question", objectSchema("request_id", "version", "choice")),
				tool("provider_question_status", objectSchema("request_id", "version")),
			}
			writeMCPWireEnvelope(t, w, false, map[string]any{"jsonrpc": "2.0", "id": mcpRequestID(t, raw), "result": map[string]any{"tools": catalog}})
			return true
		}
		adapter := newNotionMCPAdapter(fake.HTTPClient())
		actionErr := executeTestMCPRead(adapter, fake.URL())
		if actionErr == nil || !strings.Contains(actionErr.Message, "input schema") && !strings.Contains(actionErr.Message, "does not require") {
			t.Fatalf("incompatible tool schema was accepted: %+v", actionErr)
		}
		if len(fake.Calls()) != 0 {
			t.Fatalf("tool call dispatched after schema rejection: %+v", fake.Calls())
		}
	})
}

func TestMCPEnvelopeRequiresExactlyOneObjectOutcome(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload string
		want    string
	}{
		{name: "neither outcome", payload: `{"jsonrpc":"2.0","id":7}`, want: "neither result nor error"},
		{name: "null result", payload: `{"jsonrpc":"2.0","id":7,"result":null}`, want: "not an object"},
		{name: "null error", payload: `{"jsonrpc":"2.0","id":7,"error":null}`, want: "not an object"},
		{name: "null result plus error", payload: `{"jsonrpc":"2.0","id":7,"result":null,"error":{"code":-32000,"message":"broken"}}`, want: "both result and error"},
		{name: "scalar result", payload: `{"jsonrpc":"2.0","id":7,"result":true}`, want: "not an object"},
		{name: "error missing message", payload: `{"jsonrpc":"2.0","id":7,"error":{"code":-32000}}`, want: "not valid json-rpc"},
		{name: "error missing code", payload: `{"jsonrpc":"2.0","id":7,"error":{"message":"broken"}}`, want: "not valid json-rpc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseMCPEnvelopeStream("application/json", []byte(tc.payload), 7); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("malformed outcome validation err=%v want %q", err, tc.want)
			}
		})
	}
	if _, err := parseMCPEnvelopeStream("application/json", []byte(`{"jsonrpc":"2.0","id":7,"result":{}}`), 7); err != nil {
		t.Fatalf("object result rejected: %v", err)
	}
	if _, err := parseMCPEnvelopeStream("application/json", []byte(`{"jsonrpc":"2.0","id":7,"error":{"code":-32000,"message":"broken"}}`), 7); err != nil {
		t.Fatalf("well-formed error outcome rejected: %v", err)
	}
}

func TestMCPSSEStopsAtMatchingEventWithoutEOF(t *testing.T) {
	fake := mcptest.NewNotion()
	defer fake.Close()
	release := make(chan struct{})
	fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		if !strings.Contains(string(raw), "tools/call") {
			return false
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		body, _ := stdjson.Marshal(map[string]any{"jsonrpc": "2.0", "id": mcpRequestID(t, raw), "result": mcpReadToolResult()})
		_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", body)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		<-release
		return true
	}
	adapter := newNotionMCPAdapter(fake.HTTPClient())
	ctx, cancel := context.WithTimeout(t.Context(), 700*time.Millisecond)
	defer cancel()
	result := make(chan *ActionError, 1)
	go func() {
		_, actionErr := adapter.Execute(ctx, ExecuteRequest{Connection: mcpConnection(fake.URL()), ActionID: "notion.read_page", Payload: jsontext.Value(`{"page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
		result <- actionErr
	}()
	select {
	case actionErr := <-result:
		if actionErr != nil {
			t.Fatalf("SSE matching event was not accepted before EOF: %+v", actionErr)
		}
	case <-ctx.Done():
		t.Fatal("SSE parser waited for EOF instead of stopping at the matching event")
	}
	close(release)
}

func TestMCPConcurrentCallsShareOneHandshake(t *testing.T) {
	fake := mcptest.NewNotion()
	fake.RequireSession = true
	defer fake.Close()
	fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": "parent-1"}}
	}
	adapter := newNotionMCPAdapter(fake.HTTPClient())
	const callers = 12
	var wg sync.WaitGroup
	errs := make([]*ActionError, callers)
	for index := 0; index < callers; index++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = executeTestMCPRead(adapter, fake.URL())
		}(index)
	}
	wg.Wait()
	for index, actionErr := range errs {
		if actionErr != nil {
			t.Fatalf("concurrent read %d: %+v", index, actionErr)
		}
	}
	if got := countMethod(fake.Methods(), "initialize"); got != 1 {
		t.Fatalf("concurrent calls performed %d handshakes", got)
	}
	if got := fake.ToolCalls(mcpToolNotionReadPage); got != callers {
		t.Fatalf("concurrent calls reached the tool %d times, want %d", got, callers)
	}
}

func TestMCPIndependentHandshakesDoNotConvoy(t *testing.T) {
	fake := mcptest.NewNotion()
	defer fake.Close()
	fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": "parent-1"}}
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var blockedFirst atomic.Bool
	fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		if strings.Contains(string(raw), `"initialize"`) && !blockedFirst.Swap(true) {
			close(entered)
			<-release
		}
		return false
	}
	adapter := newNotionMCPAdapter(fake.HTTPClient())
	firstConnection := mcpConnection(fake.URL())
	firstConnection.ConnectionID = "conn-first"
	secondConnection := mcpConnection(fake.URL())
	secondConnection.ConnectionID = "conn-second"
	firstDone := make(chan *ActionError, 1)
	go func() {
		_, actionErr := adapter.Execute(context.Background(), ExecuteRequest{Connection: firstConnection, ActionID: "notion.read_page", Payload: jsontext.Value(`{"page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
		firstDone <- actionErr
	}()
	<-entered
	secondCtx, cancel := context.WithTimeout(t.Context(), time.Second)
	secondDone := make(chan *ActionError, 1)
	go func() {
		_, actionErr := adapter.Execute(secondCtx, ExecuteRequest{Connection: secondConnection, ActionID: "notion.read_page", Payload: jsontext.Value(`{"page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
		secondDone <- actionErr
	}()
	select {
	case actionErr := <-secondDone:
		if actionErr != nil {
			t.Fatalf("independent handshake read: %+v", actionErr)
		}
	case <-secondCtx.Done():
		t.Fatal("independent MCP handshake convoyed behind a blocked connection")
	}
	cancel()
	close(release)
	if actionErr := <-firstDone; actionErr != nil {
		t.Fatalf("blocked first handshake did not complete after release: %+v", actionErr)
	}
}

func TestMCPToolSchemaContractValidation(t *testing.T) {
	valid := jsontext.Value(`{"type":"object","properties":{"page_id":{"type":"string"}},"required":["page_id"]}`)
	if err := validateMCPToolSchema(mcpToolNotionReadPage, valid); err != nil {
		t.Fatalf("valid read schema rejected: %v", err)
	}
	wrongType := jsontext.Value(`{"type":"object","properties":{"page_id":{"type":"integer"}},"required":["page_id"]}`)
	if err := validateMCPToolSchema(mcpToolNotionReadPage, wrongType); err == nil || !strings.Contains(err.Error(), "typed string") {
		t.Fatalf("wrongly typed schema was accepted: %v", err)
	}
	missingRequired := jsontext.Value(`{"type":"object","properties":{"page_id":{"type":"string"}}}`)
	if err := validateMCPToolSchema(mcpToolNotionReadPage, missingRequired); err == nil || !strings.Contains(err.Error(), "does not require") {
		t.Fatalf("schema without the required contract field was accepted: %v", err)
	}
}

func TestMCPReceiptRedactsNestedProofText(t *testing.T) {
	const token = "test-only-mcp-receipt-proof"
	fake := mcptest.NewNotion()
	defer fake.Close()
	fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		return mcptest.ToolOutcome{
			Structured: map[string]any{"page_id": "page-1", "receipt_token": token},
			Text:       `{"outer":{"receipt_token":"` + token + `"}}`,
		}
	}
	adapter := newNotionMCPAdapter(fake.HTTPClient())
	result, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: mcpConnection(fake.URL()), ActionID: "notion.read_page", Payload: jsontext.Value(`{"page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
	if actionErr != nil {
		t.Fatalf("mcp nested proof receipt read: %+v", actionErr)
	}
	if strings.Contains(result.String(), token) {
		t.Fatalf("mcp receipt leaked nested proof text: %s", result.String())
	}
}

func TestMCPExactIntegerDecodingRejectsPrecisionLoss(t *testing.T) {
	for _, raw := range []jsontext.Value{
		jsontext.Value(`3.00000000000000001`),
		jsontext.Value(`3.0`),
		jsontext.Value(`3e0`),
		jsontext.Value(`03`),
		jsontext.Value(`9223372036854775808`),
	} {
		if value, ok := exactJSONInt64(raw); ok {
			t.Fatalf("precision-losing or noncanonical integer %s decoded as %d", raw, value)
		}
	}
	if value, ok := exactJSONInt64(jsontext.Value(`3`)); !ok || value != 3 {
		t.Fatalf("canonical integer did not decode exactly: %d %v", value, ok)
	}

	evidence := jsontext.Value(`{"settled":true,"choice":"allow","receipt_token":"test-only-precision","request_id":"rq-precision","version":1.00000000000000001}`)
	if settled, _, _, err := decodeMCPSettlementEvidence(evidence, "rq-precision", 1); err == nil || settled {
		t.Fatalf("precision-losing settlement version was accepted: settled=%v err=%v", settled, err)
	}
	duplicate := jsontext.Value(`{"duplicate_settlement":true,"request_id":"rq-precision","version":1.00000000000000001}`)
	if exactMCPDuplicateSettlement(duplicate, "rq-precision", 1) {
		t.Fatal("precision-losing duplicate-settlement version was accepted as exact evidence")
	}

	for _, sse := range []bool{false, true} {
		framing := "json"
		if sse {
			framing = "sse"
		}
		t.Run(framing+" fractional JSON-RPC id fails closed", func(t *testing.T) {
			fake := mcptest.NewNotion()
			defer fake.Close()
			fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
				if !strings.Contains(string(raw), "tools/call") {
					return false
				}
				id := mcpRequestID(t, raw)
				structured, _ := stdjson.Marshal(mcpReadToolResult())
				body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d.00000000000000001,"result":%s}`, id, structured)
				if sse {
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", body)
				} else {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, body)
				}
				return true
			}
			adapter := newNotionMCPAdapter(fake.HTTPClient())
			_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: mcpConnection(fake.URL()), ActionID: "notion.read_page", Payload: jsontext.Value(`{"page_id":"page-1"}`), Credential: mcpCredential(), Now: time.Now()})
			if actionErr == nil {
				t.Fatalf("fractional JSON-RPC id was accepted over %s", framing)
			}
			if !strings.Contains(actionErr.Message, "exact integer request id") && !strings.Contains(actionErr.Message, "could not be read") {
				t.Fatalf("fractional JSON-RPC id over %s failed for an unrelated reason: %+v", framing, actionErr)
			}
		})
	}
}

func TestMCPClosedToolSchemasFailClosed(t *testing.T) {
	undeclaredRequired := jsontext.Value(`{"type":"object","properties":{"page_id":{"type":"string"},"content":{"type":"string"}},"required":["page_id","content","workspace_id"],"additionalProperties":false}`)
	if err := validateMCPToolSchema(mcpToolNotionUpdatePage, undeclaredRequired); err == nil || !strings.Contains(err.Error(), "undeclared field workspace_id") {
		t.Fatalf("closed schema requiring undeclared workspace_id was accepted: %v", err)
	}

	validClosed, err := validatedMCPToolSchema(mcpToolNotionUpdatePage, jsontext.Value(`{"type":"object","properties":{"page_id":{"type":"string"},"content":{"type":"string"}},"required":["page_id","content"],"additionalProperties":false}`))
	if err != nil {
		t.Fatalf("valid closed schema rejected: %v", err)
	}
	if err = validateMCPToolArguments(mcpToolNotionUpdatePage, validClosed, map[string]any{"page_id": "page-1", "content": "x", "workspace_id": "ws-1"}); err == nil || !strings.Contains(err.Error(), "undeclared field workspace_id") {
		t.Fatalf("closed-schema outgoing argument was accepted: %v", err)
	}
	if err = validateMCPToolArguments(mcpToolNotionUpdatePage, validClosed, map[string]any{"page_id": "page-1"}); err == nil || !strings.Contains(err.Error(), "omit schema-required field content") {
		t.Fatalf("outgoing arguments missing a schema-required field were accepted: %v", err)
	}

	t.Run("tools/list rejects impossible closed schema before dispatch", func(t *testing.T) {
		fake := mcptest.NewNotion()
		defer fake.Close()
		var schema map[string]any
		if err := stdjson.Unmarshal([]byte(undeclaredRequired), &schema); err != nil {
			t.Fatal(err)
		}
		fake.Schemas = map[string]map[string]any{mcpToolNotionUpdatePage: schema}
		adapter := newNotionMCPAdapter(fake.HTTPClient())
		_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: mcpConnection(fake.URL()), ActionID: "notion.update_page", Payload: jsontext.Value(`{"page_id":"page-1","content":"x"}`), Credential: mcpCredential(), Now: time.Now()})
		if actionErr == nil || !strings.Contains(actionErr.Message, "undeclared field workspace_id") {
			t.Fatalf("impossible closed catalog schema was accepted: %+v", actionErr)
		}
		if got := fake.ToolCalls(mcpToolNotionUpdatePage); got != 0 {
			t.Fatalf("impossible closed schema still dispatched %d writes", got)
		}
	})

	t.Run("closed settlement schema rejects undeclared outgoing fields before dispatch", func(t *testing.T) {
		fake := mcptest.NewNotion()
		defer fake.Close()
		closed := map[string]any{"type": "object", "properties": map[string]any{"request_id": map[string]any{"type": "string"}, "version": map[string]any{"type": "integer"}, "choice": map[string]any{"type": "string"}}, "required": []any{"request_id", "version", "choice"}, "additionalProperties": false}
		fake.Schemas = map[string]map[string]any{mcpToolSettleQuestion: closed}
		adapter := newNotionMCPAdapter(fake.HTTPClient())
		_, actionErr := adapter.SettleQuestion(t.Context(), SettleQuestionRequest{Connection: mcpConnection(fake.URL()), Credential: mcpCredential(), ProviderRequestID: "rq-schema", RequestVersion: 1, Operation: "allow", Choice: "allow", ContinuationRef: "continuation", IdempotencyKey: "key", Now: time.Now()})
		if actionErr == nil || !strings.Contains(actionErr.Message, "undeclared field") {
			t.Fatalf("closed settlement schema accepted undeclared outgoing fields: %+v", actionErr)
		}
		if got := fake.ToolCalls(mcpToolSettleQuestion); got != 0 {
			t.Fatalf("closed settlement schema dispatched %d times", got)
		}
	})

	t.Run("outgoing workspace argument rejected before dispatch", func(t *testing.T) {
		fake := mcptest.NewNotion()
		defer fake.Close()
		closed := map[string]any{"type": "object", "properties": map[string]any{"page_id": map[string]any{"type": "string"}, "content": map[string]any{"type": "string"}}, "required": []any{"page_id", "content"}, "additionalProperties": false}
		fake.Schemas = map[string]map[string]any{mcpToolNotionUpdatePage: closed}
		fake.Hook = func(tool string, arguments map[string]any) mcptest.ToolOutcome {
			if tool == mcpToolNotionReadPage {
				return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"}}
			}
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1"}}
		}
		adapter := newNotionMCPAdapter(fake.HTTPClient())
		_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: mcpConnection(fake.URL()), ActionID: "notion.update_page", Payload: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"x"}`), Credential: mcpCredential(), Now: time.Now()})
		if actionErr == nil || !strings.Contains(actionErr.Message, "undeclared field") {
			t.Fatalf("closed-schema outgoing workspace argument reached dispatch: %+v", actionErr)
		}
		if got := fake.ToolCalls(mcpToolNotionUpdatePage); got != 0 {
			t.Fatalf("closed-schema invalid arguments dispatched %d writes", got)
		}
	})
}

func TestSettlementMCPPrecisionLosingDuplicateConflictDoesNotReadBack(t *testing.T) {
	fixture, fake := newMCPNotionFixture(t, []string{"notion.append_brief"}, nil)
	var intercepted atomic.Int64
	fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		if !bytes.Contains(raw, []byte(`"provider_settle_question"`)) {
			return false
		}
		intercepted.Add(1)
		id := mcpRequestID(t, raw)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"error":{"code":-32010,"message":"settlement already recorded","data":{"duplicate_settlement":true,"request_id":"rq-mcp-precision","version":1.00000000000000001}}}`, id)
		return true
	}
	question := raiseDirectSettlementQuestion(t, fixture, "rq-mcp-precision", 1, 0)
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "mcp-precision-answer"))
	if err == nil {
		t.Fatalf("precision-losing MCP conflict unexpectedly succeeded: %+v", settled)
	}
	if settled.State != "settling" {
		t.Fatalf("precision-losing MCP conflict state %q, want settling", settled.State)
	}
	if got := intercepted.Load(); got != 1 {
		t.Fatalf("intercepted MCP settlement count %d, want exactly 1", got)
	}
	if got := fake.ToolCalls(mcpToolQuestionStatus); got != 0 {
		t.Fatalf("precision-losing MCP conflict triggered %d unwarranted readbacks", got)
	}
}
