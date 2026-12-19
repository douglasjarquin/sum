// Package mcptest implements a deterministic local MCP Streamable HTTP
// JSON-RPC server for tests. It performs the real session handshake, issues
// and verifies session identifiers, serves the tools catalog, dispatches
// tools/call to a test hook, and frames responses as either JSON or SSE so
// wire-contract tests exercise both transports without any live provider.
package mcptest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
)

// Question is the provider-required-question envelope a tool call can carry.
type Question struct {
	RequestID    string         `json:"request_id"`
	Version      int64          `json:"version"`
	Action       string         `json:"action"`
	Target       map[string]any `json:"target"`
	Choices      []string       `json:"choices"`
	Continuation string         `json:"continuation,omitempty"`
	ExpiresInMS  int64          `json:"expires_in_ms,omitempty"`
}

// ToolOutcome is the hook-controlled result of one tools/call.
type ToolOutcome struct {
	Structured map[string]any
	Text       string
	IsError    bool
	Question   *Question
	RPCCode    int64
	RPCMessage string
	RPCData    map[string]any
}

// Call records one tools/call the server received.
type Call struct {
	Tool      string
	Arguments map[string]any
	SessionID string
}

// Server is a deterministic MCP Streamable HTTP fake.
type Server struct {
	server *httptest.Server

	mu         sync.Mutex
	calls      []Call
	methods    []string
	sessionSeq int64
	sessions   map[string]bool
	requestSeq int64

	// Tools is the catalog served by tools/list. Calls for absent tools fail.
	Tools []string
	// Schemas optionally overrides individual generated input schemas for
	// schema-compatibility probes. Nil entries fall back to toolInputSchema.
	Schemas map[string]map[string]any
	// SSE controls response framing for tools/call responses.
	SSE bool
	// SSEHandshake controls response framing for initialize/tools/list.
	SSEHandshake bool
	// RequireSession makes the server reject tools/call envelopes that omit or
	// invent the session identifier, proving propagation.
	RequireSession bool
	// Hook resolves one tools/call. Nil returns an empty structured result.
	Hook func(tool string, arguments map[string]any) ToolOutcome
	// Intercept observes every request before protocol handling; returning
	// true means the hook fully handled the response (used for hijacks,
	// truncated bodies, and status-code probes). The raw body is the exact
	// JSON-RPC envelope bytes.
	Intercept func(w http.ResponseWriter, r *http.Request, rawBody []byte) bool
	// DropResponse, when it returns true, discards a fully computed response
	// by closing the connection instead of writing it. Unlike Intercept this
	// runs after the tool hook, so provider side effects are applied exactly
	// as they would be when a real response is lost on the wire.
	DropResponse func(tool string) bool
}

// New starts a fake MCP server. The cleanup closes it.
func New() *Server {
	fake := &Server{Tools: []string{}, sessions: map[string]bool{}}
	fake.server = httptest.NewServer(http.HandlerFunc(fake.serve))
	return fake
}

// NewNotion starts a fake exposing the tool catalog the Notion MCP adapter
// requires, including the provider settlement extension tools.
func NewNotion() *Server {
	fake := New()
	fake.Tools = []string{"notion_search", "notion_read_page", "notion_update_page", "notion_append_brief", "provider_settle_question", "provider_question_status"}
	return fake
}

func (f *Server) URL() string { return f.server.URL }

func (f *Server) Close() { f.server.Close() }

// ExpireSessions erases every negotiated server-side session. The next
// tools/call carrying a stale session id is rejected, letting tests verify
// client-side invalidation and safe reinitialization.
func (f *Server) ExpireSessions() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions = map[string]bool{}
}

// HTTPClient returns the underlying test client so adapters share its exact
// transport behavior.
func (f *Server) HTTPClient() *http.Client { return f.server.Client() }

// Calls returns the recorded tools/call sequence in order.
func (f *Server) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call{}, f.calls...)
}

// Methods returns the JSON-RPC methods the server received, in order.
func (f *Server) Methods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.methods...)
}

// ToolCalls counts the calls for one tool.
func (f *Server) ToolCalls(tool string) int {
	count := 0
	for _, call := range f.Calls() {
		if call.Tool == tool {
			count++
		}
	}
	return count
}

type envelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func (f *Server) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	rawBody := make([]byte, 0, 4096)
	buffer := make([]byte, 4096)
	for {
		n, readErr := r.Body.Read(buffer)
		rawBody = append(rawBody, buffer[:n]...)
		if readErr != nil {
			break
		}
		if len(rawBody) > 1<<20 {
			http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
			return
		}
	}
	if f.Intercept != nil && f.Intercept(w, r, rawBody) {
		return
	}
	var message envelope
	if err := json.Unmarshal(rawBody, &message); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	if message.Method != "" {
		f.methods = append(f.methods, message.Method)
	}
	f.mu.Unlock()
	switch message.Method {
	case "initialize":
		f.sessionSeq++
		sessionID := fmt.Sprintf("mcp-session-%d", f.sessionSeq)
		f.mu.Lock()
		f.sessions[sessionID] = true
		f.mu.Unlock()
		w.Header().Set("Mcp-Session-Id", sessionID)
		f.writeResult(w, r, message.ID, f.SSEHandshake, map[string]any{
			"protocolVersion": "2025-06-18",
			"serverInfo":      map[string]any{"name": "mcptest", "version": "1"},
			"capabilities":    map[string]any{"tools": map[string]any{}},
		})
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	case "tools/list":
		tools := make([]map[string]any, 0, len(f.Tools))
		for _, name := range f.Tools {
			inputSchema := toolInputSchema(name)
			if f.Schemas != nil {
				if override, ok := f.Schemas[name]; ok {
					inputSchema = override
				}
			}
			tools = append(tools, map[string]any{"name": name, "inputSchema": inputSchema})
		}
		f.writeResult(w, r, message.ID, f.SSEHandshake, map[string]any{"tools": tools})
	case "tools/call":
		f.serveToolCall(w, r, message)
	default:
		f.writeError(w, r, message.ID, -32601, "method not found", nil)
	}
}

func toolInputSchema(name string) map[string]any {
	properties := func(fields ...string) map[string]any {
		items := make(map[string]any, len(fields))
		for _, field := range fields {
			fieldType := "string"
			if field == "version" {
				fieldType = "integer"
			}
			items[field] = map[string]any{"type": fieldType}
		}
		return items
	}
	schema := func(required []string, properties map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": properties, "required": required}
	}
	switch name {
	case "notion_read_page":
		return schema([]string{"page_id"}, properties("page_id", "workspace_id", "parent_id", "database_id"))
	case "notion_update_page", "notion_append_brief":
		return schema([]string{"page_id", "content"}, properties("page_id", "workspace_id", "parent_id", "database_id", "content"))
	case "provider_settle_question":
		return schema([]string{"request_id", "version", "choice"}, properties("request_id", "version", "choice", "operation", "continuation_ref", "idempotency_key"))
	case "provider_question_status":
		return schema([]string{"request_id", "version"}, properties("request_id", "version"))
	case "notion_search":
		return schema(nil, properties("query", "workspace_id", "parent_id", "database_id"))
	default:
		return schema(nil, map[string]any{})
	}
}

func (f *Server) serveToolCall(w http.ResponseWriter, r *http.Request, message envelope) {
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(message.Params, &params); err != nil {
		f.writeError(w, r, message.ID, -32602, "invalid tools/call params", nil)
		return
	}
	sessionID := r.Header.Get("Mcp-Session-Id")
	if f.RequireSession {
		f.mu.Lock()
		known := f.sessions[sessionID]
		f.mu.Unlock()
		if !known {
			f.writeError(w, r, message.ID, -32000, "unknown session", nil)
			return
		}
	}
	known := false
	for _, tool := range f.Tools {
		if tool == params.Name {
			known = true
			break
		}
	}
	if !known {
		f.writeError(w, r, message.ID, -32602, "unknown tool", nil)
		return
	}
	f.mu.Lock()
	f.calls = append(f.calls, Call{Tool: params.Name, Arguments: params.Arguments, SessionID: sessionID})
	f.mu.Unlock()
	outcome := ToolOutcome{}
	if f.Hook != nil {
		outcome = f.Hook(params.Name, params.Arguments)
	}
	if outcome.RPCCode != 0 || outcome.RPCMessage != "" {
		code := outcome.RPCCode
		if code == 0 {
			code = -32000
		}
		f.writeToolError(w, r, message.ID, params.Name, code, outcome.RPCMessage, outcome.RPCData)
		return
	}
	if outcome.Question != nil {
		envelopeData := map[string]any{"provider_required_question": outcome.Question}
		f.writeToolError(w, r, message.ID, params.Name, -32042, "provider requires an exact user decision", envelopeData)
		return
	}
	structured := outcome.Structured
	if structured == nil {
		structured = map[string]any{}
	}
	text := outcome.Text
	if text == "" {
		encoded, _ := json.Marshal(structured)
		text = string(encoded)
	}
	result := map[string]any{
		"content":           []map[string]any{{"type": "text", "text": text}},
		"structuredContent": structured,
		"isError":           outcome.IsError,
	}
	f.writeToolResult(w, r, message.ID, params.Name, result)
}

var streamSeq atomic.Int64

func (f *Server) writeResult(w http.ResponseWriter, r *http.Request, id json.RawMessage, sse bool, result any) {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "result": result})
	f.writeEnvelope(w, "", sse, body)
}

func (f *Server) writeError(w http.ResponseWriter, r *http.Request, id json.RawMessage, code int64, message string, data map[string]any) {
	errorObject := map[string]any{"code": code, "message": message}
	if data != nil {
		errorObject["data"] = data
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "error": errorObject})
	f.writeEnvelope(w, "", f.SSE, body)
}

func (f *Server) writeToolResult(w http.ResponseWriter, r *http.Request, id json.RawMessage, tool string, result any) {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "result": result})
	f.writeEnvelope(w, tool, f.SSE, body)
}

func (f *Server) writeToolError(w http.ResponseWriter, r *http.Request, id json.RawMessage, tool string, code int64, message string, data map[string]any) {
	errorObject := map[string]any{"code": code, "message": message}
	if data != nil {
		errorObject["data"] = data
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "error": errorObject})
	f.writeEnvelope(w, tool, f.SSE, body)
}

func (f *Server) writeEnvelope(w http.ResponseWriter, tool string, sse bool, body []byte) {
	if tool != "" && f.DropResponse != nil && f.DropResponse(tool) {
		if hijacker, ok := w.(http.Hijacker); ok {
			if conn, _, err := hijacker.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
	}
	if sse {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "event: message\nid: %d\ndata: %s\n\n", streamSeq.Add(1), string(body))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// StrictProvider is a scripted Notion provider hook implementing the strict
// settlement contract: actions gated by a question refuse progress until the
// exact settlement arrives, settlements reject duplicates and mismatched
// versions, and status readbacks report provider-side truth.
type StrictProvider struct {
	mu sync.Mutex

	// Writes records each accepted mutating tool call in order.
	Writes []map[string]any
	// Settlements records each accepted settlement in order.
	Settlements []map[string]any
	// SettlementPosts counts raw settlement tool invocations including rejects.
	SettlementPosts int
	// QuestionFor, when non-empty, makes gated tool calls return this question.
	QuestionRequestID string
	QuestionVersion   int64
	// GatedContent, when non-empty, gates only write calls whose content
	// carries the marker; other writes proceed without a question.
	GatedContent string
	// QuestionExpiresInMS is the expiry the raised question carries.
	QuestionExpiresInMS int64
	// PageID is the concrete destination identity results carry.
	PageID string
	// WorkspaceID is the concrete workspace identity results carry.
	WorkspaceID string
	// ParentID is the concrete parent/database identity results carry.
	ParentID string

	settledChoice string
	settledToken  string
}

// NewStrictProvider returns a strict provider with default question identity.
func NewStrictProvider() *StrictProvider {
	return &StrictProvider{QuestionRequestID: "rq-1", QuestionVersion: 1, PageID: "page-1", WorkspaceID: "ws-1", ParentID: "parent-1", QuestionExpiresInMS: 60000}
}

func (p *StrictProvider) question(arguments map[string]any) *Question {
	return &Question{RequestID: p.QuestionRequestID, Version: p.QuestionVersion, Action: "notion.confirm_write", Target: map[string]any{"page_id": p.PageID}, Choices: []string{"allow", "decline"}, Continuation: "continuation-ref", ExpiresInMS: p.QuestionExpiresInMS}
}

func (p *StrictProvider) hasValidSettlement(arguments map[string]any) bool {
	proof, ok := arguments["settlement"].(map[string]any)
	if !ok {
		return false
	}
	requestID, _ := proof["request_id"].(string)
	version, _ := proof["version"].(float64)
	choice, _ := proof["choice"].(string)
	token, _ := proof["token"].(string)
	return requestID == p.QuestionRequestID && int64(version) == p.QuestionVersion && choice == p.settledChoice && token != "" && token == p.settledToken
}

// Hook implements the mcptest tool hook contract.
func (p *StrictProvider) Hook(tool string, arguments map[string]any) ToolOutcome {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch tool {
	case "provider_settle_question":
		p.SettlementPosts++
		requestID, _ := arguments["request_id"].(string)
		version, _ := arguments["version"].(float64)
		choice, _ := arguments["choice"].(string)
		if requestID != p.QuestionRequestID || int64(version) != p.QuestionVersion {
			return ToolOutcome{RPCCode: -32011, RPCMessage: "settlement request identity mismatch", RPCData: map[string]any{"duplicate_settlement": false, "request_id": requestID, "version": int64(version)}}
		}
		if p.settledChoice != "" {
			return ToolOutcome{RPCCode: -32010, RPCMessage: "settlement already recorded for this request", RPCData: map[string]any{"duplicate_settlement": true, "request_id": requestID, "version": int64(version)}}
		}
		p.settledChoice = choice
		p.settledToken = fmt.Sprintf("settlement-token-%s-%s", requestID, choice)
		p.Settlements = append(p.Settlements, map[string]any{"request_id": requestID, "version": int64(version), "choice": choice, "idempotency_key": arguments["idempotency_key"]})
		return ToolOutcome{Structured: map[string]any{"settled": true, "choice": choice, "receipt_token": p.settledToken, "request_id": requestID, "version": int64(version)}}
	case "provider_question_status":
		requestID, _ := arguments["request_id"].(string)
		version, _ := arguments["version"].(float64)
		if requestID != p.QuestionRequestID || int64(version) != p.QuestionVersion {
			return ToolOutcome{Structured: map[string]any{"settled": false, "request_id": requestID, "version": int64(version)}}
		}
		if p.settledChoice == "" {
			return ToolOutcome{Structured: map[string]any{"settled": false, "request_id": requestID, "version": int64(version)}}
		}
		return ToolOutcome{Structured: map[string]any{"settled": true, "choice": p.settledChoice, "receipt_token": p.settledToken, "request_id": requestID, "version": int64(version)}}
	case "notion_read_page":
		return ToolOutcome{Structured: p.pageIdentity()}
	case "notion_search":
		return ToolOutcome{Structured: map[string]any{"results": []any{p.pageIdentity()}, "page_id": p.PageID, "workspace_id": p.WorkspaceID}}
	case "notion_update_page", "notion_append_brief":
		content, _ := arguments["content"].(string)
		gated := p.GatedContent == "" || strings.Contains(content, p.GatedContent)
		if p.settledChoice == "" && gated {
			return ToolOutcome{Question: p.question(arguments)}
		}
		if p.settledChoice == "decline" {
			return ToolOutcome{RPCCode: -32012, RPCMessage: "provider request was declined", RPCData: map[string]any{}}
		}
		if gated && !p.hasValidSettlement(arguments) {
			return ToolOutcome{RPCCode: -32013, RPCMessage: "action retried without exact prior settlement", RPCData: map[string]any{}}
		}
		p.Writes = append(p.Writes, arguments)
		return ToolOutcome{Structured: p.pageIdentity()}
	}
	return ToolOutcome{}
}

func (p *StrictProvider) pageIdentity() map[string]any {
	return map[string]any{"page_id": p.PageID, "workspace_id": p.WorkspaceID, "parent_id": p.ParentID, "id": p.PageID}
}

// Choice returns the provider-side settled choice for test assertions.
func (p *StrictProvider) Choice() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.settledChoice
}

// Token returns the provider-issued continuation token for test assertions.
func (p *StrictProvider) Token() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.settledToken
}

// Posts returns the raw settlement submission count.
func (p *StrictProvider) Posts() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.SettlementPosts
}

// WritesCount returns the accepted gated write count.
func (p *StrictProvider) WritesCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.Writes)
}

// WriteContents returns the content strings of accepted writes in order.
func (p *StrictProvider) WriteContents() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	contents := make([]string, 0, len(p.Writes))
	for _, write := range p.Writes {
		content, _ := write["content"].(string)
		contents = append(contents, content)
	}
	return contents
}

// Reset re-arms the question gate after a completed settlement for tests
// exercising repeat cycles.
func (p *StrictProvider) Reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.settledChoice = ""
	p.settledToken = ""
}

// Ledger is a stateful Notion MCP fake without question gating: writes are
// recorded per page, readbacks return everything written, and provider
// settlements are accepted and recorded verbatim. It serves the host-level
// restart and reconciliation tests that need a truthful provider memory.
type Ledger struct {
	mu           sync.Mutex
	contents     map[string][]string
	writeCalls   int
	Settlements  []map[string]any
	WorkspaceID  string
	ParentID     string
	SettleTokens map[string]string
}

// NewLedger returns an empty ledger fake for workspace ws-1.
func NewLedger() *Ledger {
	return &Ledger{contents: map[string][]string{}, WorkspaceID: "ws-1", ParentID: "parent-1", SettleTokens: map[string]string{}}
}

// Hook implements the mcptest hook contract.
func (l *Ledger) Hook(tool string, arguments map[string]any) ToolOutcome {
	l.mu.Lock()
	defer l.mu.Unlock()
	pageID, _ := arguments["page_id"].(string)
	if pageID == "" {
		pageID = "page-1"
	}
	switch tool {
	case "notion_update_page", "notion_append_brief":
		l.writeCalls++
		content, _ := arguments["content"].(string)
		l.contents[pageID] = append(l.contents[pageID], content)
		return ToolOutcome{Structured: map[string]any{"page_id": pageID, "workspace_id": l.WorkspaceID, "parent_id": l.ParentID, "id": pageID}}
	case "notion_read_page":
		body := strings.Join(l.contents[pageID], "\n")
		structured := map[string]any{"page_id": pageID, "workspace_id": l.WorkspaceID, "parent_id": l.ParentID, "id": pageID, "content": body}
		return ToolOutcome{Structured: structured, Text: body}
	case "notion_search":
		return ToolOutcome{Structured: map[string]any{"results": []any{}, "workspace_id": l.WorkspaceID}}
	case "provider_settle_question":
		requestID, _ := arguments["request_id"].(string)
		choice, _ := arguments["choice"].(string)
		version, _ := arguments["version"].(float64)
		key := fmt.Sprintf("%s@%d", requestID, int64(version))
		if _, exists := l.SettleTokens[key]; exists {
			return ToolOutcome{RPCCode: -32009, RPCMessage: "settlement already recorded", RPCData: map[string]any{"duplicate_settlement": true, "request_id": requestID, "version": int64(version)}}
		}
		token := "ledger-token-" + key + "-" + choice
		l.SettleTokens[key] = choice + ":" + token
		l.Settlements = append(l.Settlements, map[string]any{"request_id": requestID, "version": int64(version), "choice": choice, "idempotency_key": arguments["idempotency_key"]})
		return ToolOutcome{Structured: map[string]any{"settled": true, "choice": choice, "receipt_token": token, "request_id": requestID, "version": int64(version)}}
	case "provider_question_status":
		requestID, _ := arguments["request_id"].(string)
		version, _ := arguments["version"].(float64)
		key := fmt.Sprintf("%s@%d", requestID, int64(version))
		record, exists := l.SettleTokens[key]
		if !exists {
			return ToolOutcome{Structured: map[string]any{"settled": false, "request_id": requestID, "version": int64(version)}}
		}
		parts := strings.SplitN(record, ":", 2)
		return ToolOutcome{Structured: map[string]any{"settled": true, "choice": parts[0], "receipt_token": parts[1], "request_id": requestID, "version": int64(version)}}
	}
	return ToolOutcome{}
}

// WriteCalls returns the accepted write invocation count.
func (l *Ledger) WriteCalls() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.writeCalls
}

// PageContents returns every write content recorded for one page.
func (l *Ledger) PageContents(pageID string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{}, l.contents[pageID]...)
}

// SettlementCount returns the number of accepted settlement transmissions.
func (l *Ledger) SettlementCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.Settlements)
}
