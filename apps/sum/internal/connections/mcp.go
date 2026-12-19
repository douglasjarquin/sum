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

// mcpRequestTimeout bounds every individual MCP POST independently of caller
// context. A caller without a deadline therefore cannot leave a transport read
// open indefinitely.
const mcpRequestTimeout = 10 * time.Second

// mcpSession is one negotiated MCP Streamable HTTP session. The session
// identifier, when the server issues one, must be propagated on every
// subsequent request per the transport contract.
type mcpToolSchema struct {
	required   map[string]bool
	properties map[string]string
	closed     bool
}

type mcpSession struct {
	mu        sync.Mutex
	sessionID string
	tools     map[string]mcpToolSchema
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
		session = &mcpSession{tools: make(map[string]mcpToolSchema)}
		t.sessions[key] = session
	}
	return session
}

func (t *mcpTransport) resetSession(connection store.Connection, stale *mcpSession) {
	t.mu.Lock()
	defer t.mu.Unlock()
	key := mcpSessionKey(connection)
	if current, ok := t.sessions[key]; ok && current == stale {
		delete(t.sessions, key)
	}
}

type mcpRPCError struct {
	Code    int64          `json:"code"`
	Message string         `json:"message"`
	Data    jsontext.Value `json:"data,omitempty"`
}

func (e *mcpRPCError) UnmarshalJSON(data []byte) error {
	var wire struct {
		Code    *int64         `json:"code"`
		Message *string        `json:"message"`
		Data    jsontext.Value `json:"data,omitempty"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.Code == nil || wire.Message == nil || strings.TrimSpace(*wire.Message) == "" {
		return errors.New("json-rpc error requires code and message")
	}
	e.Code = *wire.Code
	e.Message = *wire.Message
	e.Data = wire.Data.Clone()
	return nil
}

type mcpEnvelope struct {
	JSONRPC  string         `json:"jsonrpc"`
	ID       jsontext.Value `json:"id,omitempty"`
	Method   string         `json:"method,omitempty"`
	Result   jsontext.Value `json:"result,omitempty"`
	Error    jsontext.Value `json:"error,omitempty"`
	RPCError *mcpRPCError   `json:"-"`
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

// exactJSONInt64 accepts only a canonical JSON integer token. It deliberately
// never passes through float64: fractional, exponent, leading-zero,
// precision-loss, and out-of-range representations are malformed rather than
// being rounded into a different integer.
func exactJSONInt64(raw jsontext.Value) (int64, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, false
	}
	start := 0
	if trimmed[0] == '-' {
		start = 1
		if len(trimmed) == 1 {
			return 0, false
		}
	}
	if trimmed[start] < '0' || trimmed[start] > '9' {
		return 0, false
	}
	if trimmed[start] == '0' && len(trimmed) != start+1 {
		return 0, false
	}
	for _, char := range trimmed[start:] {
		if char < '0' || char > '9' {
			return 0, false
		}
	}
	value, err := strconv.ParseInt(string(trimmed), 10, 64)
	return value, err == nil
}

// mcpEnvelopeRequestID extracts an exact integer JSON-RPC request id.
// Fractional or non-numeric identifiers are not matches.
func mcpEnvelopeRequestID(raw jsontext.Value) (int64, bool) {
	return exactJSONInt64(raw)
}

func validateMCPEnvelope(envelope *mcpEnvelope, wantID int64) error {
	if envelope.JSONRPC != "2.0" {
		return errors.New("mcp response did not carry jsonrpc version 2.0")
	}
	id, ok := mcpEnvelopeRequestID(envelope.ID)
	if !ok {
		return errors.New("mcp response carried no exact integer request id")
	}
	if id != wantID {
		return errors.New("mcp response id does not match the request id")
	}
	hasResult := len(envelope.Result) != 0
	hasError := len(envelope.Error) != 0
	if hasResult && hasError {
		return errors.New("mcp response ambiguously carried both result and error")
	}
	if !hasResult && !hasError {
		return errors.New("mcp response carried neither result nor error")
	}
	if hasResult {
		result := bytes.TrimSpace(envelope.Result)
		if len(result) == 0 || result[0] != '{' {
			return errors.New("mcp response result was not an object")
		}
		return nil
	}
	errorBody := bytes.TrimSpace(envelope.Error)
	if len(errorBody) == 0 || errorBody[0] != '{' {
		return errors.New("mcp response error was not an object")
	}
	var rpcError mcpRPCError
	if err := json.Unmarshal(errorBody, &rpcError); err != nil {
		return errors.New("mcp response error was not valid json-rpc")
	}
	envelope.RPCError = &rpcError
	return nil
}

// parseMCPEnvelopeStream reads one bounded MCP response body. Bytes already
// extracted from one SSE event parse as a JSON document; a complete SSE body
// remains supported for tests and defensive decoding. Every accepted envelope
// must carry jsonrpc 2.0, the exact request id, and exactly one outcome side.
func parseMCPEnvelopeStream(contentType string, body []byte, wantID int64) (mcpEnvelope, error) {
	var envelope mcpEnvelope
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) != 0 && trimmed[0] == '{' {
		if err := json.Unmarshal(trimmed, &envelope); err != nil {
			return envelope, errors.New("mcp response was not valid json-rpc")
		}
		if err := validateMCPEnvelope(&envelope, wantID); err != nil {
			return envelope, err
		}
		return envelope, nil
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0])), "text/event-stream") {
		return parseMCPEventStream(body, wantID)
	}
	if err := json.Unmarshal(trimmed, &envelope); err != nil {
		return envelope, errors.New("mcp response was not valid json-rpc")
	}
	if err := validateMCPEnvelope(&envelope, wantID); err != nil {
		return envelope, err
	}
	return envelope, nil
}

func parseMCPEventStream(body []byte, wantID int64) (mcpEnvelope, error) {
	var envelope mcpEnvelope
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 4096), 256*1024)
	want := strconv.FormatInt(wantID, 10)
	var dataLines []string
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
		id, ok := mcpEnvelopeRequestID(candidate.ID)
		if !ok {
			return envelope, false, nil
		}
		if strconv.FormatInt(id, 10) == want {
			if err := validateMCPEnvelope(&candidate, wantID); err != nil {
				return envelope, true, err
			}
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
				return matched, nil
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
	return envelope, errors.New("mcp event stream carried no response for the request id")
}

// readMCPEventPayload incrementally scans an SSE response and returns as soon
// as the event carrying the exact request id arrives. It never waits for the
// server to close a potentially long-lived event stream.
func readMCPEventPayload(reader io.Reader, wantID int64) ([]byte, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 256*1024)
	want := strconv.FormatInt(wantID, 10)
	var dataLines []string
	payloadSize := 0
	flush := func() ([]byte, bool, error) {
		if len(dataLines) == 0 {
			return nil, false, nil
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = nil
		var candidate struct {
			ID jsontext.Value `json:"id,omitempty"`
		}
		if err := json.Unmarshal([]byte(payload), &candidate); err != nil {
			return nil, false, errors.New("mcp event stream carried malformed json-rpc data")
		}
		if len(candidate.ID) != 0 {
			id, ok := mcpEnvelopeRequestID(candidate.ID)
			if !ok {
				return nil, false, errors.New("mcp response carried no exact integer request id")
			}
			if strconv.FormatInt(id, 10) == want {
				return []byte(payload), true, nil
			}
		}
		return nil, false, nil
	}
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			payload, matched, flushErr := flush()
			if flushErr != nil {
				return nil, flushErr
			}
			if matched {
				return payload, nil
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			part := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			payloadSize += len(part) + 1
			if payloadSize > 256*1024 {
				return nil, errors.New("mcp event stream response exceeded the receipt size limit")
			}
			dataLines = append(dataLines, part)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, errors.New("mcp event stream could not be read")
	}
	payload, matched, flushErr := flush()
	if flushErr != nil {
		return nil, flushErr
	}
	if matched {
		return payload, nil
	}
	return nil, errors.New("mcp event stream carried no response for the request id")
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

func questionFromValue(value jsontext.Value, credential auth.Credential, now time.Time, extraSecrets ...string) *store.ProviderQuestionInput {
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
	secrets := redactionSecrets(credential, extraSecrets)
	choices := append([]string{}, question.Choices...)
	for index := range choices {
		choices[index] = redactString(choices[index], secrets...)
	}
	priorSteps := question.PriorSteps
	if len(priorSteps) == 0 {
		priorSteps = jsontext.Value(`[]`)
	} else {
		priorSteps = redactJSON(priorSteps, secrets...)
	}
	return &store.ProviderQuestionInput{ProviderRequestID: redactString(question.RequestID, secrets...), ProviderRequestVersion: question.Version, ProviderAction: redactString(question.Action, secrets...), Target: redactJSON(question.Target, secrets...), Choices: choices, ContinuationRef: redactString(question.Continuation, secrets...), ExpiresAt: expiresAt, PriorCompletedStepReceipts: priorSteps}
}

// findProviderQuestion inspects the locations an MCP tool response can carry
// the provider-required-question envelope: structured content, JSON-RPC error
// data, or a text content item carrying the serialized envelope.
func findProviderQuestion(result jsontext.Value, rpcError *mcpRPCError, credential auth.Credential, now time.Time, extraSecrets ...string) *store.ProviderQuestionInput {
	if rpcError != nil && len(rpcError.Data) != 0 {
		if question := questionFromValue(rpcError.Data, credential, now, extraSecrets...); question != nil {
			return question
		}
	}
	if len(result) == 0 {
		return nil
	}
	if question := questionFromValue(result, credential, now, extraSecrets...); question != nil {
		return question
	}
	var tool mcpToolResult
	if json.Unmarshal(result, &tool) != nil {
		return nil
	}
	if question := questionFromValue(tool.StructuredContent, credential, now, extraSecrets...); question != nil {
		return question
	}
	for _, item := range tool.Content {
		if item.Type != "text" || strings.TrimSpace(item.Text) == "" {
			continue
		}
		if question := questionFromValue(jsontext.Value(item.Text), credential, now, extraSecrets...); question != nil {
			return question
		}
	}
	return nil
}

// postMCP performs one bounded MCP POST. The transport never follows redirects
// and always negotiates both response framings per the Streamable HTTP
// contract.
func (t *mcpTransport) postMCP(ctx context.Context, endpoint string, session *mcpSession, payload jsontext.Value, credential auth.Credential, wantID int64, mutating bool, now time.Time) (*http.Response, []byte, *ActionError) {
	requestCtx, cancel := context.WithTimeout(ctx, mcpRequestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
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
	mediaType := strings.ToLower(strings.TrimSpace(strings.Split(response.Header.Get("Content-Type"), ";")[0]))
	isEventStream := mediaType == "text/event-stream"
	var body []byte
	if wantID > 0 && response.StatusCode >= 200 && response.StatusCode <= 299 && isEventStream {
		body, err = readMCPEventPayload(response.Body, wantID)
	} else {
		body, err = io.ReadAll(io.LimitReader(response.Body, 256*1024+1))
	}
	if err != nil {
		kind := "failed"
		if mutating {
			kind = "uncertain"
		}
		return nil, nil, &ActionError{Kind: kind, Message: "mcp response could not be read completely: " + err.Error(), Class: "transport", StatusCode: response.StatusCode}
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
	response, body, actionErr := t.postMCP(ctx, endpoint, session, payload, credential, id, mutating, now)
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
	if envelope.RPCError != nil {
		outcome.rpcError = envelope.RPCError
		return outcome, nil
	}
	if len(envelope.Result) == 0 {
		kind := "failed"
		if mutating {
			kind = "uncertain"
		}
		return outcome, &ActionError{Kind: kind, Message: "mcp response carried neither result nor error", Class: "transport", StatusCode: response.StatusCode}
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
	_, _, actionErr := t.postMCP(ctx, endpoint, session, payload, credential, 0, false, now)
	return actionErr
}

var mcpRequiredToolInputs = map[string][]string{
	mcpToolNotionReadPage:    {"page_id"},
	mcpToolNotionUpdatePage:  {"page_id", "content"},
	mcpToolNotionAppendBrief: {"page_id", "content"},
	mcpToolSettleQuestion:    {"request_id", "version", "choice"},
	mcpToolQuestionStatus:    {"request_id", "version"},
}

var mcpToolInputTypes = map[string]map[string]string{
	mcpToolNotionSearch:      {"query": "string", "workspace_id": "string", "parent_id": "string", "database_id": "string"},
	mcpToolNotionReadPage:    {"page_id": "string", "workspace_id": "string", "parent_id": "string", "database_id": "string"},
	mcpToolNotionUpdatePage:  {"page_id": "string", "workspace_id": "string", "parent_id": "string", "database_id": "string", "content": "string", "settlement": "object"},
	mcpToolNotionAppendBrief: {"page_id": "string", "workspace_id": "string", "parent_id": "string", "database_id": "string", "content": "string", "settlement": "object"},
	mcpToolSettleQuestion:    {"request_id": "string", "version": "integer", "choice": "string", "operation": "string", "continuation_ref": "string", "idempotency_key": "string"},
	mcpToolQuestionStatus:    {"request_id": "string", "version": "integer"},
}

// validateMCPToolSchema performs the schema-compatibility check the adapter
// depends on. Besides the contract fields required by the typed action
// catalog, it rejects logically impossible closed schemas: a required property
// that is not declared cannot ever be satisfied when additionalProperties is
// false. The returned parsed schema is retained in the session so every later
// tools/call can be checked fail-closed before dispatch.
func validatedMCPToolSchema(name string, raw jsontext.Value) (mcpToolSchema, error) {
	var empty mcpToolSchema
	requiredContract, known := mcpRequiredToolInputs[name]
	if !known && name != mcpToolNotionSearch {
		return empty, nil
	}
	if len(raw) == 0 {
		return empty, errors.New("mcp catalog tool " + name + " carried no input schema")
	}
	var wire struct {
		Type                 string                         `json:"type"`
		Properties           map[string]mcpToolPropertyWire `json:"properties"`
		Required             []string                       `json:"required"`
		AdditionalProperties jsontext.Value                 `json:"additionalProperties"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil || wire.Type != "object" || wire.Properties == nil {
		return empty, errors.New("mcp catalog tool " + name + " has an incompatible input schema")
	}
	schema := mcpToolSchema{required: make(map[string]bool, len(wire.Required)), properties: make(map[string]string, len(wire.Properties))}
	if len(wire.AdditionalProperties) != 0 {
		var additional bool
		if err := json.Unmarshal(wire.AdditionalProperties, &additional); err == nil && !additional {
			schema.closed = true
		}
	}
	for field, property := range wire.Properties {
		schema.properties[field] = property.Type
	}
	for _, field := range wire.Required {
		schema.required[field] = true
		if _, ok := mcpToolInputTypes[name][field]; !ok {
			return empty, errors.New("mcp catalog tool " + name + " requires unsupported field " + field)
		}
		if _, declared := schema.properties[field]; !declared && schema.closed {
			return empty, errors.New("mcp catalog tool " + name + " requires undeclared field " + field + " in a closed schema")
		}
	}
	for _, field := range requiredContract {
		if !schema.required[field] {
			return empty, errors.New("mcp catalog tool " + name + " does not require contract field " + field)
		}
		if _, ok := schema.properties[field]; !ok {
			return empty, errors.New("mcp catalog tool " + name + " omits contract field " + field)
		}
	}
	for field, wantType := range mcpToolInputTypes[name] {
		gotType, present := schema.properties[field]
		if !present {
			continue
		}
		if gotType != wantType {
			return empty, errors.New("mcp catalog tool " + name + " field " + field + " is not typed " + wantType)
		}
	}
	return schema, nil
}

type mcpToolPropertyWire struct {
	Type string `json:"type"`
}

func validateMCPToolSchema(name string, raw jsontext.Value) error {
	_, err := validatedMCPToolSchema(name, raw)
	return err
}

func mcpArgumentType(value any) string {
	switch typed := value.(type) {
	case string:
		return "string"
	case bool:
		return "boolean"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return "integer"
	case float64:
		if typed == float64(int64(typed)) {
			return "integer"
		}
		return "number"
	case float32:
		if typed == float32(int64(typed)) {
			return "integer"
		}
		return "number"
	default:
		return "unknown"
	}
}

// validateMCPToolArguments applies the negotiated required and closed-object
// constraints to the exact outgoing arguments before any tools/call byte is
// transmitted. Provider schema types are checked when a property is declared;
// undeclared properties remain legal only in an open schema.
func validateMCPToolArguments(name string, schema mcpToolSchema, arguments map[string]any) error {
	for field := range schema.required {
		if _, ok := arguments[field]; !ok {
			return errors.New("mcp tool " + name + " arguments omit schema-required field " + field)
		}
	}
	for field, value := range arguments {
		wantType, declared := schema.properties[field]
		if !declared {
			if schema.closed {
				return errors.New("mcp tool " + name + " arguments carry undeclared field " + field + " for a closed schema")
			}
			continue
		}
		if wantType == "" {
			continue
		}
		gotType := mcpArgumentType(value)
		if gotType != wantType && !(wantType == "number" && gotType == "integer") {
			return errors.New("mcp tool " + name + " argument " + field + " is not typed " + wantType)
		}
	}
	return nil
}

// ensureSession performs the MCP handshake exactly once per connection
// identity: initialize, session-id propagation, the initialized notification,
// and the tools/list catalog capture. Any failure leaves the session unready
// so a later call retries the handshake rather than trusting a partial one.
func (t *mcpTransport) ensureSession(ctx context.Context, connection store.Connection, credential auth.Credential, now time.Time, extraSecrets []string) (*mcpSession, *ActionError) {
	session := t.sessionFor(connection)
	// The mutex is per negotiated session, not transport-wide, and is never
	// the map mutex. Network handshake calls below can therefore proceed for
	// independent connections without serializing the whole transport.
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.ready {
		return session, nil
	}
	session.sessionID = ""
	session.tools = make(map[string]mcpToolSchema)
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
		return session, &ActionError{Kind: "failed", Message: "mcp initialize was rejected: " + redactString(outcome.rpcError.Message, redactionSecrets(credential, extraSecrets)...), Class: "transport"}
	}
	var initialized struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(outcome.result, &initialized); err != nil || initialized.ProtocolVersion != mcpProtocolVersion {
		return session, &ActionError{Kind: "failed", Message: "mcp initialize result did not negotiate the supported protocol version", Class: "transport"}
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
		return session, &ActionError{Kind: "failed", Message: "mcp tools/list was rejected: " + redactString(tools.rpcError.Message, redactionSecrets(credential, extraSecrets)...), Class: "transport"}
	}
	var catalog struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema jsontext.Value `json:"inputSchema,omitempty"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(tools.result, &catalog); err != nil {
		return session, &ActionError{Kind: "failed", Message: "mcp tools/list result was not a valid catalog", Class: "transport"}
	}
	session.tools = make(map[string]mcpToolSchema, len(catalog.Tools))
	for _, tool := range catalog.Tools {
		schema, err := validatedMCPToolSchema(tool.Name, tool.InputSchema)
		if err != nil {
			return session, &ActionError{Kind: "failed", Message: err.Error(), Class: "transport"}
		}
		session.tools[tool.Name] = schema
	}
	session.ready = true
	return session, nil
}

func (t *mcpTransport) requireTool(session *mcpSession, tool string) *ActionError {
	if !session.ready {
		return &ActionError{Kind: "failed", Message: "mcp session is not initialized"}
	}
	if _, ok := session.tools[tool]; !ok {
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

func mcpSessionExpiredError(rpcError *mcpRPCError) bool {
	if rpcError == nil {
		return false
	}
	message := strings.ToLower(rpcError.Message)
	if !strings.Contains(message, "session") {
		return false
	}
	return strings.Contains(message, "unknown") || strings.Contains(message, "expired") || strings.Contains(message, "invalid") || strings.Contains(message, "not found")
}

// mcpDispatchBoundary is the logical provider deadline applied after all
// session preparation and immediately before a mutating tool is transmitted.
type mcpDispatchBoundary struct {
	expiresAt int64
	clock     func() time.Time
}

func (b *mcpDispatchBoundary) expired() bool {
	return b != nil && settlementDeadlinePassed(b.expiresAt, b.clock)
}

// callTool invokes one MCP tool over the negotiated session. The returned
// outcome distinguishes a usable result, a provider-required question, a
// tool-level error, and a transport-level failure so callers never confuse
// them.
func (t *mcpTransport) callTool(ctx context.Context, connection store.Connection, credential auth.Credential, tool string, arguments map[string]any, mutating bool, now time.Time, extraSecrets ...string) (jsontext.Value, *store.ProviderQuestionInput, *ActionError) {
	return t.callToolWithBoundary(ctx, connection, credential, tool, arguments, mutating, now, nil, extraSecrets...)
}

func (t *mcpTransport) callToolWithBoundary(ctx context.Context, connection store.Connection, credential auth.Credential, tool string, arguments map[string]any, mutating bool, now time.Time, boundary *mcpDispatchBoundary, extraSecrets ...string) (jsontext.Value, *store.ProviderQuestionInput, *ActionError) {
	return t.callToolAttempt(ctx, connection, credential, tool, arguments, mutating, now, true, boundary, extraSecrets)
}

func (t *mcpTransport) callToolAttempt(ctx context.Context, connection store.Connection, credential auth.Credential, tool string, arguments map[string]any, mutating bool, now time.Time, allowSessionRetry bool, boundary *mcpDispatchBoundary, extraSecrets []string) (jsontext.Value, *store.ProviderQuestionInput, *ActionError) {
	session, actionErr := t.ensureSession(ctx, connection, credential, now, extraSecrets)
	if actionErr != nil {
		actionErr.PreDispatch = true
		return nil, nil, actionErr
	}
	if actionErr = t.requireTool(session, tool); actionErr != nil {
		actionErr.PreDispatch = true
		return nil, nil, actionErr
	}
	if err := validateMCPToolArguments(tool, session.tools[tool], arguments); err != nil {
		return nil, nil, &ActionError{Kind: "failed", Message: err.Error(), PreDispatch: true}
	}
	// initialize/tools/list may have taken arbitrarily long. The settlement
	// deadline is therefore re-checked here, after all preparation and before
	// the exact mutating tools/call is serialized onto the wire. A stale-session
	// retry re-enters this function and re-checks it after the replacement
	// handshake as well.
	if boundary.expired() {
		return nil, nil, settlementExpiredError()
	}
	outcome, actionErr := t.rpc(ctx, connection, session, credential, nextMCPCallID(), "tools/call", map[string]any{"name": tool, "arguments": arguments}, mutating, now)
	if actionErr != nil {
		if session.sessionID != "" && (actionErr.StatusCode == http.StatusNotFound || actionErr.StatusCode == http.StatusGone) {
			// A negotiated session that the server no longer recognizes is stale.
			// Invalidate it for the next caller. Non-mutating calls may retry once;
			// mutating calls are never silently replayed, even though a 404 normally
			// proves the stale-session request itself was not applied.
			t.resetSession(connection, session)
			if !mutating && allowSessionRetry {
				return t.callToolAttempt(ctx, connection, credential, tool, arguments, mutating, now, false, boundary, extraSecrets)
			}
		}
		return nil, nil, actionErr
	}
	if outcome.rpcError != nil {
		if mcpSessionExpiredError(outcome.rpcError) {
			// Invalidate the exact stale session immediately. A non-mutating
			// call is safe to repeat once on a fresh session; a mutating call is
			// never replayed silently and merely benefits the next caller.
			t.resetSession(connection, session)
			if !mutating && allowSessionRetry {
				return t.callToolAttempt(ctx, connection, credential, tool, arguments, mutating, now, false, boundary, extraSecrets)
			}
		}
		question := findProviderQuestion(nil, outcome.rpcError, credential, now, extraSecrets...)
		if question != nil {
			return nil, question, nil
		}
		kind := "failed"
		if mcpDuplicateSettlementFlag(outcome.rpcError.Data) {
			kind = "duplicate_settlement"
		}
		secrets := redactionSecrets(credential, extraSecrets)
		var publicData jsontext.Value
		var privateBody jsontext.Value
		if tool == mcpToolSettleQuestion {
			privateBody = outcome.rpcError.Data.Clone()
		} else {
			publicData = redactOptionalJSON(outcome.rpcError.Data, secrets...)
		}
		return nil, nil, &ActionError{Kind: kind, Message: "mcp tool call was rejected: " + redactString(outcome.rpcError.Message, secrets...), Class: rpcErrorClass(outcome.rpcError), Data: publicData, PrivateBody: privateBody}
	}
	question := findProviderQuestion(outcome.result, nil, credential, now, extraSecrets...)
	if question != nil {
		return nil, question, nil
	}
	var toolResult mcpToolResult
	if err := json.Unmarshal(outcome.result, &toolResult); err != nil {
		kind := "failed"
		if mutating {
			kind = "uncertain"
		}
		return nil, nil, &ActionError{Kind: kind, Message: "mcp tool result was not valid", Class: "transport"}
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
		return nil, nil, &ActionError{Kind: "failed", Message: redactString(text, redactionSecrets(credential, extraSecrets)...)}
	}
	return outcome.result, nil, nil
}

func mcpDuplicateSettlementFlag(data jsontext.Value) bool {
	var structured map[string]any
	if len(data) == 0 || json.Unmarshal(data, &structured) != nil {
		return false
	}
	duplicate, _ := structured["duplicate_settlement"].(bool)
	return duplicate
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

// toolResultStructuredValue returns the raw structured content before any
// generic map conversion. Settlement evidence must decode integer fields from
// these bytes so precision-losing JSON numbers can never be rounded into a
// different exact version.
func toolResultStructuredValue(result jsontext.Value) jsontext.Value {
	var toolResult mcpToolResult
	if json.Unmarshal(result, &toolResult) != nil || len(toolResult.StructuredContent) == 0 {
		return nil
	}
	return toolResult.StructuredContent.Clone()
}

// toolResultStructured decodes the structured content of an MCP tool result.
func toolResultStructured(result jsontext.Value) map[string]any {
	raw := toolResultStructuredValue(result)
	if len(raw) == 0 {
		return nil
	}
	var structured map[string]any
	if json.Unmarshal(raw, &structured) != nil {
		return nil
	}
	return structured
}

// stringAlias resolves a pair of provider destination aliases fail-closed.
// Two different nonempty values are contradictory evidence rather than an
// invitation to prefer whichever alias happens to be convenient.
func stringAlias(object map[string]any, primary, alias string) (value string, conflict bool) {
	primaryValue, _ := object[primary].(string)
	aliasValue, _ := object[alias].(string)
	if primaryValue != "" && aliasValue != "" && primaryValue != aliasValue {
		return "", true
	}
	if primaryValue != "" {
		return primaryValue, false
	}
	return aliasValue, false
}

func scopeFromObject(structured map[string]any) (pageID, workspaceID, parentID string, conflict bool) {
	pageID, pageConflict := stringAlias(structured, "page_id", "id")
	parentID, parentConflict := stringAlias(structured, "parent_id", "database_id")
	workspaceID, _ = structured["workspace_id"].(string)
	return pageID, workspaceID, parentID, pageConflict || parentConflict
}

func mcpResultIdentity(result jsontext.Value) (pageID, workspaceID string) {
	pageID, workspaceID, _, _ = mcpResultScope(result)
	return pageID, workspaceID
}

func mcpResultScope(result jsontext.Value) (pageID, workspaceID, parentID string, conflict bool) {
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
		return "", "", "", false
	}
	return scopeFromObject(structured)
}
