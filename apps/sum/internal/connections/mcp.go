package connections

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// mcpProtocolVersion is the MCP Streamable HTTP protocol revision this client
// negotiates during the initialize handshake.
const mcpProtocolVersion = "2025-06-18"

// mcpSession is one negotiated MCP Streamable HTTP session. The session
// identifier, when the server issues one, must be propagated on every
// subsequent request per the transport contract.
type mcpSession struct {
	sessionID string
	tools     map[string]bool
	ready     bool
}

// mcpTransport owns lazily negotiated MCP sessions keyed by exact connection
// identity so independent accounts and endpoints never share a session.
type mcpTransport struct {
	client   *http.Client
	mu       sync.Mutex
	sessions map[string]*mcpSession
}

func newMCPTransport(client *http.Client) *mcpTransport {
	return &mcpTransport{client: client, sessions: make(map[string]*mcpSession)}
}

func mcpSessionKey(connection store.Connection) string {
	return connection.ConnectionID + "\x00" + connection.AccountEpoch + "\x00" + connection.ServerURL
}

func (t *mcpTransport) sessionFor(connection store.Connection) *mcpSession {
	t.mu.Lock()
	defer t.mu.Unlock()
	key := mcpSessionKey(connection)
	session, ok := t.sessions[key]
	if !ok {
		session = &mcpSession{tools: make(map[string]bool)}
		t.sessions[key] = session
	}
	return session
}

func (t *mcpTransport) resetSession(connection store.Connection) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.sessions, mcpSessionKey(connection))
}

type mcpRPCError struct {
	Code    int64          `json:"code"`
	Message string         `json:"message"`
	Data    jsontext.Value `json:"data,omitempty"`
}

type mcpEnvelope struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      jsontext.Value `json:"id,omitempty"`
	Method  string         `json:"method,omitempty"`
	Result  jsontext.Value `json:"result,omitempty"`
	Error   *mcpRPCError   `json:"error,omitempty"`
}

type mcpToolResult struct {
	Content           []mcpContent   `json:"content"`
	StructuredContent jsontext.Value `json:"structuredContent,omitempty"`
	IsError           bool           `json:"isError,omitempty"`
}

type mcpContent struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

func encodeMCPRequest(id int64, method string, params any) (jsontext.Value, error) {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	return jsontext.Value(body), nil
}

func encodeMCPNotification(method string, params any) (jsontext.Value, error) {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	return jsontext.Value(body), nil
}

// parseMCPEnvelopeStream reads one MCP response body, which may be a single
// JSON document or an SSE stream of JSON-RPC envelopes, and returns the
// envelope carrying the exact request id. Notifications and unmatched
// responses are ignored, never mistaken for the answer.
func parseMCPEnvelopeStream(contentType string, body []byte, wantID int64) (mcpEnvelope, error) {
	var envelope mcpEnvelope
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0])), "text/event-stream") {
		return parseMCPEventStream(body, wantID)
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return envelope, errors.New("mcp response was not valid json-rpc")
	}
	return envelope, nil
}

func parseMCPEventStream(body []byte, wantID int64) (mcpEnvelope, error) {
	var envelope mcpEnvelope
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 4096), 256*1024)
	want := strconv.FormatInt(wantID, 10)
	var dataLines []string
	seen := false
	flush := func() (mcpEnvelope, bool, error) {
		if len(dataLines) == 0 {
			return envelope, false, nil
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = nil
		var candidate mcpEnvelope
		if err := json.Unmarshal([]byte(payload), &candidate); err != nil {
			return envelope, false, nil
		}
		var id int64
		var numeric float64
		if err := json.Unmarshal(candidate.ID, &numeric); err == nil {
			id = int64(numeric)
		}
		if len(candidate.ID) != 0 && strconv.FormatInt(id, 10) == want {
			return candidate, true, nil
		}
		return envelope, false, nil
	}
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			matched, ok, err := flush()
			if err != nil {
				return envelope, err
			}
			if ok {
				seen = true
				envelope = matched
				dataLines = nil
				continue
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := scanner.Err(); err != nil {
		return envelope, errors.New("mcp event stream could not be read")
	}
	matched, ok, err := flush()
	if err != nil {
		return envelope, err
	}
	if ok {
		return matched, nil
	}
	if seen {
		return envelope, nil
	}
	return envelope, errors.New("mcp event stream carried no response for the request id")
}

func mcpEndpoint(serverURL string) (string, error) {
	if serverURL == "" {
		return "", errors.New("connection has no server URL")
	}
	if err := store.ValidateServerURL(serverURL); err != nil {
		return "", err
	}
	return strings.TrimSuffix(serverURL, "/"), nil
}

func mcpClassifyHTTP(response *http.Response, mutating bool, now time.Time) *ActionError {
	kind := "failed"
	message := fmt.Sprintf("mcp endpoint rejected the request with status %d", response.StatusCode)
	if mutating && response.StatusCode >= 500 {
		kind = "uncertain"
		message = "mcp write outcome is uncertain"
	}
	class, retryAfterMS := classifyProviderStatus(response, now)
	return &ActionError{Kind: kind, Message: message, Class: class, StatusCode: response.StatusCode, RetryAfterMS: retryAfterMS}
}

func questionFromValue(value jsontext.Value, credential auth.Credential, now time.Time) *store.ProviderQuestionInput {
	if len(value) == 0 {
		return nil
	}
	var envelope providerQuestionEnvelope
	if json.Unmarshal(value, &envelope) != nil || envelope.ProviderRequiredQuestion.RequestID == "" {
		return nil
	}
	question := envelope.ProviderRequiredQuestion
	if question.Choices == nil {
		question.Choices = []string{}
	}
	if len(question.Target) == 0 {
		question.Target = jsontext.Value(`{}`)
	}
	expiresAt := question.ExpiresAt
	if expiresAt == 0 && question.ExpiresInMS > 0 {
		if now.IsZero() {
			now = time.Now()
		}
		expiresAt = now.UnixMilli() + question.ExpiresInMS
	}
	choices := append([]string{}, question.Choices...)
	for index := range choices {
		choices[index] = redactString(choices[index], credential.AccessToken, credential.RefreshToken)
	}
	priorSteps := question.PriorSteps
	if len(priorSteps) == 0 {
		priorSteps = jsontext.Value(`[]`)
	} else {
		priorSteps = redactJSON(priorSteps, credential.AccessToken, credential.RefreshToken)
	}
	return &store.ProviderQuestionInput{ProviderRequestID: redactString(question.RequestID, credential.AccessToken, credential.RefreshToken), ProviderRequestVersion: question.Version, ProviderAction: redactString(question.Action, credential.AccessToken, credential.RefreshToken), Target: redactJSON(question.Target, credential.AccessToken, credential.RefreshToken), Choices: choices, ContinuationRef: redactString(question.Continuation, credential.AccessToken, credential.RefreshToken), ExpiresAt: expiresAt, PriorCompletedStepReceipts: priorSteps}
}

// findProviderQuestion inspects the locations an MCP tool response can carry
// the provider-required-question envelope: structured content, JSON-RPC error
// data, or a text content item carrying the serialized envelope.
func findProviderQuestion(result jsontext.Value, rpcError *mcpRPCError, credential auth.Credential, now time.Time) *store.ProviderQuestionInput {
	if rpcError != nil && len(rpcError.Data) != 0 {
		if question := questionFromValue(rpcError.Data, credential, now); question != nil {
			return question
		}
	}
	if len(result) == 0 {
		return nil
	}
	if question := questionFromValue(result, credential, now); question != nil {
		return question
	}
	var tool mcpToolResult
	if json.Unmarshal(result, &tool) != nil {
		return nil
	}
	if question := questionFromValue(tool.StructuredContent, credential, now); question != nil {
		return question
	}
	for _, item := range tool.Content {
		if item.Type != "text" || strings.TrimSpace(item.Text) == "" {
			continue
		}
		if question := questionFromValue(jsontext.Value(item.Text), credential, now); question != nil {
			return question
		}
	}
	return nil
}

// postMCP performs one bounded MCP POST. The transport never follows redirects
// and always negotiates both response framings per the Streamable HTTP
// contract.
func (t *mcpTransport) postMCP(ctx context.Context, endpoint string, session *mcpSession, payload jsontext.Value, credential auth.Credential, mutating bool, now time.Time) (*http.Response, []byte, *ActionError) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, nil, &ActionError{Kind: "failed", Message: "mcp endpoint is invalid"}
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
	if session != nil && session.sessionID != "" {
		request.Header.Set("Mcp-Session-Id", session.sessionID)
	}
	if credential.AccessToken != "" {
		tokenType := credential.TokenType
		if tokenType == "" {
			tokenType = "Bearer"
		}
		request.Header.Set("Authorization", tokenType+" "+credential.AccessToken)
	}
	response, err := t.client.Do(request)
	if err != nil {
		kind := "failed"
		message := "mcp request failed before a response was received"
		if mutating {
			kind = "uncertain"
			message = "mcp write response was lost after dispatch"
		}
		return nil, nil, &ActionError{Kind: kind, Message: message, Class: "transport"}
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 256*1024+1))
	if err != nil {
		kind := "failed"
		if mutating {
			kind = "uncertain"
		}
		return nil, nil, &ActionError{Kind: kind, Message: "mcp response could not be read completely", Class: "transport", StatusCode: response.StatusCode}
	}
	if len(body) > 256*1024 {
		kind := "failed"
		if mutating {
			kind = "uncertain"
		}
		return nil, nil, &ActionError{Kind: kind, Message: "mcp response exceeded the receipt size limit", StatusCode: response.StatusCode}
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return response, body, mcpClassifyHTTP(response, mutating, now)
	}
	return response, body, nil
}

type mcpCallOutcome struct {
	result    jsontext.Value
	rpcError  *mcpRPCError
	sessionID string
}

func (t *mcpTransport) rpc(ctx context.Context, connection store.Connection, session *mcpSession, credential auth.Credential, id int64, method string, params any, mutating bool, now time.Time) (mcpCallOutcome, *ActionError) {
	var outcome mcpCallOutcome
	endpoint, err := mcpEndpoint(connection.ServerURL)
	if err != nil {
		return outcome, &ActionError{Kind: "failed", Message: err.Error()}
	}
	payload, err := encodeMCPRequest(id, method, params)
	if err != nil {
		return outcome, &ActionError{Kind: "failed", Message: "mcp request could not be encoded"}
	}
	response, body, actionErr := t.postMCP(ctx, endpoint, session, payload, credential, mutating, now)
	if actionErr != nil {
		return outcome, actionErr
	}
	if response != nil {
		outcome.sessionID = response.Header.Get("Mcp-Session-Id")
	}
	envelope, err := parseMCPEnvelopeStream(response.Header.Get("Content-Type"), body, id)
	if err != nil {
		kind := "failed"
		if mutating {
			kind = "uncertain"
		}
		return outcome, &ActionError{Kind: kind, Message: err.Error(), Class: "transport", StatusCode: response.StatusCode}
	}
	if envelope.Error != nil {
		outcome.rpcError = envelope.Error
		return outcome, nil
	}
	if len(envelope.Result) == 0 {
		return outcome, &ActionError{Kind: "failed", Message: "mcp response carried neither result nor error", Class: "transport", StatusCode: response.StatusCode}
	}
	outcome.result = envelope.Result
	return outcome, nil
}

func (t *mcpTransport) notify(ctx context.Context, connection store.Connection, session *mcpSession, credential auth.Credential, method string, params any, now time.Time) *ActionError {
	endpoint, err := mcpEndpoint(connection.ServerURL)
	if err != nil {
		return &ActionError{Kind: "failed", Message: err.Error()}
	}
	payload, err := encodeMCPNotification(method, params)
	if err != nil {
		return &ActionError{Kind: "failed", Message: "mcp notification could not be encoded"}
	}
	_, _, actionErr := t.postMCP(ctx, endpoint, session, payload, credential, false, now)
	return actionErr
}

// ensureSession performs the MCP handshake exactly once per connection
// identity: initialize, session-id propagation, the initialized notification,
// and the tools/list catalog capture. Any failure leaves the session unready
// so a later call retries the handshake rather than trusting a partial one.
func (t *mcpTransport) ensureSession(ctx context.Context, connection store.Connection, credential auth.Credential, now time.Time) (*mcpSession, *ActionError) {
	session := t.sessionFor(connection)
	t.mu.Lock()
	ready := session.ready
	t.mu.Unlock()
	if ready {
		return session, nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if session.ready {
		return session, nil
	}
	initializeParams := map[string]any{
		"protocolVersion": mcpProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "sum", "version": "1"},
	}
	outcome, actionErr := t.rpc(ctx, connection, session, credential, 1, "initialize", initializeParams, false, now)
	if actionErr != nil {
		return session, actionErr
	}
	if outcome.rpcError != nil {
		return session, &ActionError{Kind: "failed", Message: "mcp initialize was rejected: " + redactString(outcome.rpcError.Message, credential.AccessToken, credential.RefreshToken), Class: "transport"}
	}
	var initialized struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(outcome.result, &initialized); err != nil || initialized.ProtocolVersion == "" {
		return session, &ActionError{Kind: "failed", Message: "mcp initialize result was not a valid handshake", Class: "transport"}
	}
	if outcome.sessionID != "" {
		session.sessionID = outcome.sessionID
	}
	if actionErr = t.notify(ctx, connection, session, credential, "notifications/initialized", map[string]any{}, now); actionErr != nil {
		return session, actionErr
	}
	tools, actionErr := t.rpc(ctx, connection, session, credential, 2, "tools/list", map[string]any{}, false, now)
	if actionErr != nil {
		return session, actionErr
	}
	if tools.rpcError != nil {
		return session, &ActionError{Kind: "failed", Message: "mcp tools/list was rejected: " + redactString(tools.rpcError.Message, credential.AccessToken, credential.RefreshToken), Class: "transport"}
	}
	var catalog struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(tools.result, &catalog); err != nil {
		return session, &ActionError{Kind: "failed", Message: "mcp tools/list result was not a valid catalog", Class: "transport"}
	}
	session.tools = make(map[string]bool, len(catalog.Tools))
	for _, tool := range catalog.Tools {
		session.tools[tool.Name] = true
	}
	session.ready = true
	return session, nil
}

func (t *mcpTransport) requireTool(session *mcpSession, tool string) *ActionError {
	if !session.ready {
		return &ActionError{Kind: "failed", Message: "mcp session is not initialized"}
	}
	if !session.tools[tool] {
		return &ActionError{Kind: "failed", Message: "mcp endpoint does not expose the required " + tool + " tool"}
	}
	return nil
}

var mcpCallCounter struct {
	mu sync.Mutex
	n  int64
}

func nextMCPCallID() int64 {
	mcpCallCounter.mu.Lock()
	defer mcpCallCounter.mu.Unlock()
	mcpCallCounter.n++
	return 1000 + mcpCallCounter.n
}

// callTool invokes one MCP tool over the negotiated session. The returned
// outcome distinguishes a usable result, a provider-required question, a
// tool-level error, and a transport-level failure so callers never confuse
// them.
func (t *mcpTransport) callTool(ctx context.Context, connection store.Connection, credential auth.Credential, tool string, arguments map[string]any, mutating bool, now time.Time) (jsontext.Value, *store.ProviderQuestionInput, *ActionError) {
	session, actionErr := t.ensureSession(ctx, connection, credential, now)
	if actionErr != nil {
		return nil, nil, actionErr
	}
	if actionErr = t.requireTool(session, tool); actionErr != nil {
		return nil, nil, actionErr
	}
	outcome, actionErr := t.rpc(ctx, connection, session, credential, nextMCPCallID(), "tools/call", map[string]any{"name": tool, "arguments": arguments}, mutating, now)
	if actionErr != nil {
		return nil, nil, actionErr
	}
	if outcome.rpcError != nil {
		question := findProviderQuestion(nil, outcome.rpcError, credential, now)
		if question != nil {
			return nil, question, nil
		}
		kind := "failed"
		if len(outcome.rpcError.Data) != 0 && strings.Contains(outcome.rpcError.Data.String(), `"duplicate_settlement":true`) {
			kind = "duplicate_settlement"
		}
		return nil, nil, &ActionError{Kind: kind, Message: "mcp tool call was rejected: " + redactString(outcome.rpcError.Message, credential.AccessToken, credential.RefreshToken), Class: rpcErrorClass(outcome.rpcError)}
	}
	question := findProviderQuestion(outcome.result, nil, credential, now)
	if question != nil {
		return nil, question, nil
	}
	var toolResult mcpToolResult
	if err := json.Unmarshal(outcome.result, &toolResult); err != nil {
		return nil, nil, &ActionError{Kind: "failed", Message: "mcp tool result was not valid", Class: "transport"}
	}
	if toolResult.IsError {
		text := ""
		for _, item := range toolResult.Content {
			if item.Type == "text" && item.Text != "" {
				text = item.Text
				break
			}
		}
		if text == "" {
			text = "mcp tool reported an error"
		}
		return nil, nil, &ActionError{Kind: "failed", Message: redactString(text, credential.AccessToken, credential.RefreshToken)}
	}
	return outcome.result, nil, nil
}

func rpcErrorClass(rpcError *mcpRPCError) string {
	if rpcError == nil {
		return ""
	}
	if rpcError.Code == -32001 || rpcError.Code == -32002 {
		return "auth_failure"
	}
	return ""
}

// toolResultText flattens the text content of an MCP tool result for marker
// scanning and bounded receipts.
func toolResultText(result jsontext.Value) string {
	var toolResult mcpToolResult
	if json.Unmarshal(result, &toolResult) != nil {
		return ""
	}
	var text strings.Builder
	for _, item := range toolResult.Content {
		if item.Type == "text" {
			text.WriteString(item.Text)
			text.WriteString("\n")
		}
	}
	return text.String()
}

// toolResultStructured decodes the structured content of an MCP tool result.
func toolResultStructured(result jsontext.Value) map[string]any {
	var toolResult mcpToolResult
	if json.Unmarshal(result, &toolResult) != nil || len(toolResult.StructuredContent) == 0 {
		return nil
	}
	var structured map[string]any
	if json.Unmarshal(toolResult.StructuredContent, &structured) != nil {
		return nil
	}
	return structured
}

func mcpResultIdentity(result jsontext.Value) (pageID, workspaceID string) {
	structured := toolResultStructured(result)
	if structured == nil {
		var document map[string]any
		for _, line := range strings.Split(toolResultText(result), "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "{") {
				continue
			}
			if json.Unmarshal([]byte(line), &document) == nil {
				break
			}
			document = nil
		}
		if document != nil {
			structured = document
		}
	}
	if structured == nil {
		return "", ""
	}
	pageID, _ = structured["page_id"].(string)
	if pageID == "" {
		pageID, _ = structured["id"].(string)
	}
	workspaceID, _ = structured["workspace_id"].(string)
	return pageID, workspaceID
}
