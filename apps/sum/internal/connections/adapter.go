// Package connections implements the host-owned typed provider action gateway.
package connections

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/redact"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type ActionError struct {
	Kind         string
	Message      string
	Question     *store.ProviderQuestionInput
	Class        string
	StatusCode   int
	RetryAfterMS int64
	// Data is machine-readable RPC error evidence used only inside the adapter
	// boundary. It is never journaled or emitted as a receipt.
	Data jsontext.Value
	// PrivateBody is the bounded provider error response. Raw bytes may exist
	// only inside the adapter boundary for exact protocol disambiguation; they
	// are redacted or cleared before an action error crosses that boundary and
	// are never journaled verbatim.
	PrivateBody jsontext.Value
	// PreDispatch is true only when the failure is proven to have happened before
	// the requested mutating operation was transmitted, so that operation cannot
	// have caused a remote side effect.
	PreDispatch bool
}

func (e *ActionError) Error() string { return e.Message }

// ClassifiedError carries a typed provider failure class across the gateway so
// routine steps and event polling can enter bounded typed recovery instead of
// collapsing every provider failure into a terminal error.
type ClassifiedError struct {
	Class        string
	StatusCode   int
	RetryAfterMS int64
	Message      string
}

func (e *ClassifiedError) Error() string { return e.Message }

func classifiedFailure(actionErr *ActionError) error {
	if actionErr == nil {
		return nil
	}
	if actionErr.Class != "" || actionErr.StatusCode != 0 {
		return &ClassifiedError{Class: actionErr.Class, StatusCode: actionErr.StatusCode, RetryAfterMS: actionErr.RetryAfterMS, Message: actionErr.Message}
	}
	return errors.New(actionErr.Message)
}

// ClassifyFailure extracts the typed recovery class from a gateway error.
func ClassifyFailure(err error) (class string, statusCode int, retryAfterMS int64, ok bool) {
	var classified *ClassifiedError
	if errors.As(err, &classified) {
		return classified.Class, classified.StatusCode, classified.RetryAfterMS, true
	}
	return "", 0, 0, false
}

// SettlementProof is the verified remote settlement evidence the gateway
// attaches when a question-gated action resumes after an allowed decision.
// The provider uses it to permit progression exactly once instead of
// re-asking the question or rejecting the retry.
type SettlementProof struct {
	RequestID string `json:"request_id"`
	Version   int64  `json:"version"`
	Choice    string `json:"choice"`
	Token     string `json:"token"`
}

type ExecuteRequest struct {
	Connection store.Connection
	ActionID   string
	Payload    jsontext.Value
	Credential auth.Credential
	IntentID   string
	Now        time.Time
	Settlement *SettlementProof
}

// Reconciliation states are a three-way evidence result. Confirmed and failed
// both require authoritative provider evidence; unverifiable or missing
// evidence leaves the existing uncertain intent untouched instead of turning
// ignorance into either success or failure.
const (
	ReconcileConfirmed = "confirmed"
	ReconcileFailed    = "failed"
	ReconcileUncertain = "uncertain"
)

type ReconciliationResult struct {
	Receipt jsontext.Value
	State   string
	Reason  string
}

type Adapter interface {
	Provider() string
	Mutating(actionID string) bool
	ValidateInput(actionID string, input jsontext.Value) (canonical jsontext.Value, target store.TargetScope, err error)
	EnforceScope(actionID string, grantScope, requestScope store.TargetScope) error
	Execute(ctx context.Context, request ExecuteRequest) (jsontext.Value, *ActionError)
	Reconcile(ctx context.Context, connection store.Connection, intent store.ActionIntent, credential auth.Credential, extraSecrets ...string) (ReconciliationResult, error)
}

// SettleQuestionRequest carries the exact provider decision identity. The
// provider request id, version, and choice are transmitted verbatim; the
// idempotency key correlates retries of the same local submission without
// ever replaying a different decision.
type SettleQuestionRequest struct {
	Connection        store.Connection
	Credential        auth.Credential
	ProviderRequestID string
	RequestVersion    int64
	Operation         string
	Choice            string
	ContinuationRef   string
	IdempotencyKey    string
	Now               time.Time
	// ExpiresAt is the provider's logical question deadline in Unix
	// milliseconds. Clock is the gateway clock used to re-check that deadline
	// after slow credential or MCP negotiation work, immediately before the
	// mutating settlement call is placed on the wire.
	ExpiresAt int64
	Clock     func() time.Time
}

const settlementExpiredKind = "expired"

func settlementRequestClock(request SettleQuestionRequest) func() time.Time {
	if request.Clock != nil {
		return request.Clock
	}
	if request.Now.IsZero() {
		return time.Now
	}
	return func() time.Time { return request.Now }
}

func settlementDeadlinePassed(expiresAt int64, clock func() time.Time) bool {
	return expiresAt != 0 && clock != nil && expiresAt <= clock().UnixMilli()
}

func settlementExpiredError() *ActionError {
	return &ActionError{Kind: settlementExpiredKind, Message: "provider question expired before settlement dispatch", PreDispatch: true}
}

// SettlementOutcome is the confirmed remote settlement. Token is the
// provider-issued continuation or receipt token later passed into the resumed
// action. It is private custody material and is never a public receipt field.
type SettlementOutcome struct {
	Token     string
	Choice    string
	RequestID string
	Version   int64
}

// SettlementStatus is the provider-side truth about one request's
// settlement, used to resolve an uncertain local settlement without blind
// replay.
type SettlementStatus struct {
	Settled   bool
	Choice    string
	Token     string
	RequestID string
	Version   int64
}

// SettlementAdapter is implemented by providers with a remote
// provider-question settlement path. Adapters without it fail closed: a
// question can never be falsely reported as remotely settled.
type SettlementAdapter interface {
	Adapter
	SettleQuestion(ctx context.Context, request SettleQuestionRequest) (SettlementOutcome, *ActionError)
	InspectSettlement(ctx context.Context, connection store.Connection, providerRequestID string, requestVersion int64, credential auth.Credential, now time.Time) (SettlementStatus, *ActionError)
}

type fieldSpec struct {
	kind     string
	required bool
}

func decodeTypedInput(input jsontext.Value, fields map[string]fieldSpec) (map[string]any, jsontext.Value, error) {
	if len(input) == 0 || !input.IsValid() {
		return nil, nil, errors.New("action input must be a valid JSON object")
	}
	var object map[string]any
	if err := json.Unmarshal(input, &object); err != nil || object == nil {
		return nil, nil, errors.New("action input must be a valid JSON object")
	}
	for key, value := range object {
		spec, ok := fields[key]
		if !ok {
			return nil, nil, fmt.Errorf("action input field %q is not in the typed schema", key)
		}
		switch spec.kind {
		case "string":
			if _, ok = value.(string); !ok {
				return nil, nil, fmt.Errorf("action input field %q must be a string", key)
			}
		case "number":
			if _, ok = value.(float64); !ok {
				return nil, nil, fmt.Errorf("action input field %q must be a number", key)
			}
		case "boolean":
			if _, ok = value.(bool); !ok {
				return nil, nil, fmt.Errorf("action input field %q must be a boolean", key)
			}
		}
	}
	for key, spec := range fields {
		if spec.required {
			if value, ok := object[key]; !ok || value == nil || value == "" {
				return nil, nil, fmt.Errorf("action input field %q is required", key)
			}
		}
	}
	canonical, err := json.Marshal(object)
	if err != nil {
		return nil, nil, err
	}
	value := jsontext.Value(canonical)
	if err = value.Canonicalize(); err != nil {
		return nil, nil, err
	}
	return object, value, nil
}

func stringField(object map[string]any, name string) string {
	value, _ := object[name].(string)
	return value
}

func copyPayload(object map[string]any, omit ...string) jsontext.Value {
	copy := make(map[string]any, len(object))
	for key, value := range object {
		copy[key] = value
	}
	for _, key := range omit {
		delete(copy, key)
	}
	body, _ := json.Marshal(copy)
	return jsontext.Value(body)
}

func redactValue(value any, secrets []string) any {
	switch typed := value.(type) {
	case map[string]any:
		redacted := make(map[string]any, len(typed))
		for key, item := range typed {
			redactedKey := redactString(key, secrets...)
			lower := strings.ToLower(redactedKey)
			if strings.Contains(lower, "token") || strings.Contains(lower, "secret") || strings.Contains(lower, "authorization") || strings.Contains(lower, "code_verifier") || lower == "code" {
				redacted[redactedKey] = "[redacted]"
			} else {
				redacted[redactedKey] = redactValue(item, secrets)
			}
		}
		return redacted
	case []any:
		for index, item := range typed {
			typed[index] = redactValue(item, secrets)
		}
		return typed
	case string:
		for _, secret := range secrets {
			if secret != "" {
				typed = strings.ReplaceAll(typed, secret, "[redacted]")
			}
		}
		return redact.String(typed)
	default:
		return typed
	}
}

func redactString(value string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			value = strings.ReplaceAll(value, secret, "[redacted]")
		}
	}
	return redact.String(value)
}

func redactJSON(body []byte, secrets ...string) jsontext.Value {
	var value any
	if len(bytes.TrimSpace(body)) == 0 {
		return jsontext.Value(`{}`)
	}
	if err := json.Unmarshal(body, &value); err != nil {
		return jsontext.Value(`{"redacted_non_json_receipt":true}`)
	}
	redacted, err := json.Marshal(redactValue(value, secrets))
	if err != nil {
		return jsontext.Value(`{"redacted_receipt":true}`)
	}
	return jsontext.Value(redacted)
}

type providerQuestionEnvelope struct {
	ProviderRequiredQuestion struct {
		RequestID    string         `json:"request_id"`
		Version      int64          `json:"version"`
		Action       string         `json:"action"`
		Target       jsontext.Value `json:"target"`
		Choices      []string       `json:"choices"`
		ExpiresInMS  int64          `json:"expires_in_ms"`
		ExpiresAt    int64          `json:"expires_at"`
		Continuation string         `json:"continuation_ref"`
		PriorSteps   jsontext.Value `json:"prior_completed_step_receipts"`
	} `json:"provider_required_question"`
}

func endpointURL(base, path string, query url.Values) (string, error) {
	if base == "" {
		return "", errors.New("connection has no server URL")
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.Host == "" {
		return "", errors.New("connection server URL is not a valid HTTP endpoint")
	}
	parsed.Path = strings.TrimSuffix(parsed.Path, "/") + path
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

func redactionSecrets(credential auth.Credential, extra []string) []string {
	secrets := make([]string, 0, len(extra)+2)
	secrets = append(secrets, credential.AccessToken, credential.RefreshToken)
	secrets = append(secrets, extra...)
	return secrets
}

func settlementSecret(proof *SettlementProof) []string {
	if proof == nil || proof.Token == "" {
		return nil
	}
	return []string{proof.Token}
}

func redactOptionalJSON(body jsontext.Value, secrets ...string) jsontext.Value {
	if len(body) == 0 {
		return nil
	}
	return redactJSON(body, secrets...)
}

func doProviderHTTPRaw(ctx context.Context, client *http.Client, method, endpoint string, payload jsontext.Value, credential auth.Credential, mutating bool, headers map[string]string, now time.Time, extraSecrets ...string) (jsontext.Value, *ActionError) {
	secrets := redactionSecrets(credential, extraSecrets)
	var body io.Reader
	if len(payload) != 0 {
		body = bytes.NewReader(payload)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, &ActionError{Kind: "failed", Message: "provider endpoint is invalid", PreDispatch: true}
	}
	request.Header.Set("Accept", "application/json")
	if len(payload) != 0 {
		request.Header.Set("Content-Type", "application/json")
	}
	if credential.AccessToken != "" {
		tokenType := credential.TokenType
		if tokenType == "" {
			tokenType = "Bearer"
		}
		request.Header.Set("Authorization", tokenType+" "+credential.AccessToken)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := client.Do(request)
	if err != nil {
		kind := "failed"
		message := "provider request failed before a response was received"
		if mutating {
			kind = "uncertain"
			message = "provider write response was lost after dispatch"
		}
		return nil, &ActionError{Kind: kind, Message: message, Class: "transport"}
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, 256*1024+1))
	if err != nil {
		kind := "failed"
		if mutating {
			kind = "uncertain"
		}
		return nil, &ActionError{Kind: kind, Message: "provider response could not be read completely", Class: "transport", StatusCode: response.StatusCode}
	}
	if len(responseBody) > 256*1024 {
		kind := "failed"
		if mutating {
			kind = "uncertain"
		}
		return nil, &ActionError{Kind: kind, Message: "provider response exceeded the receipt size limit", StatusCode: response.StatusCode}
	}
	var envelope providerQuestionEnvelope
	if json.Unmarshal(responseBody, &envelope) == nil && envelope.ProviderRequiredQuestion.RequestID != "" {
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
			choices[index] = redactString(choices[index], secrets...)
		}
		priorSteps := question.PriorSteps
		if len(priorSteps) == 0 {
			priorSteps = jsontext.Value(`[]`)
		} else {
			priorSteps = redactJSON(priorSteps, secrets...)
		}
		return nil, &ActionError{Kind: "provider_question", Message: "provider requires an exact user decision before this action", Question: &store.ProviderQuestionInput{ProviderRequestID: redactString(question.RequestID, secrets...), ProviderRequestVersion: question.Version, ProviderAction: redactString(question.Action, secrets...), Target: redactJSON(question.Target, secrets...), Choices: choices, ContinuationRef: redactString(question.Continuation, secrets...), ExpiresAt: expiresAt, PriorCompletedStepReceipts: priorSteps}}
	}
	if response.StatusCode >= 200 && response.StatusCode <= 299 {
		return jsontext.Value(responseBody).Clone(), nil
	}
	kind := "failed"
	message := fmt.Sprintf("provider rejected the action with status %d", response.StatusCode)
	if mutating && response.StatusCode >= 500 {
		kind = "uncertain"
		message = "provider write outcome is uncertain"
	}
	class, retryAfterMS := classifyProviderStatus(response, now)
	return nil, &ActionError{Kind: kind, Message: message, Class: class, StatusCode: response.StatusCode, RetryAfterMS: retryAfterMS, PrivateBody: jsontext.Value(responseBody).Clone()}
}

func redactActionErrorPrivateBody(actionErr *ActionError, secrets ...string) {
	if actionErr != nil && len(actionErr.PrivateBody) != 0 {
		actionErr.PrivateBody = redactJSON(actionErr.PrivateBody, secrets...)
	}
}

func doProviderHTTP(ctx context.Context, client *http.Client, method, endpoint string, payload jsontext.Value, credential auth.Credential, mutating bool, headers map[string]string, now time.Time, extraSecrets ...string) (jsontext.Value, *ActionError) {
	raw, actionErr := doProviderHTTPRaw(ctx, client, method, endpoint, payload, credential, mutating, headers, now, extraSecrets...)
	if actionErr != nil {
		redactActionErrorPrivateBody(actionErr, redactionSecrets(credential, extraSecrets)...)
		return nil, actionErr
	}
	return redactJSON(raw, redactionSecrets(credential, extraSecrets)...), nil
}

// classifyProviderStatus maps definitive provider responses onto typed bounded
// recovery classes. Rate limiting honors Retry-After; primary quota exhaustion
// honors the provider reset deadline; expired or rejected credentials are auth
// failures; server errors and unreadable responses are transport failures.
func classifyProviderStatus(response *http.Response, now time.Time) (string, int64) {
	if now.IsZero() {
		now = time.Now()
	}
	retryAfterMS := int64(0)
	if header := response.Header.Get("Retry-After"); header != "" {
		if seconds, err := strconv.ParseInt(strings.TrimSpace(header), 10, 64); err == nil && seconds >= 0 {
			retryAfterMS = seconds * 1000
		} else if at, parseErr := http.ParseTime(header); parseErr == nil {
			retryAfterMS = at.UnixMilli() - now.UnixMilli()
			if retryAfterMS < 0 {
				retryAfterMS = 0
			}
		}
	}
	resetMS := int64(0)
	if reset := response.Header.Get("X-RateLimit-Reset"); reset != "" {
		if epoch, err := strconv.ParseInt(strings.TrimSpace(reset), 10, 64); err == nil && epoch > 0 {
			resetMS = epoch*1000 - now.UnixMilli()
			if resetMS < 0 {
				resetMS = 0
			}
		}
	}
	switch {
	case response.StatusCode == http.StatusTooManyRequests:
		if retryAfterMS == 0 {
			retryAfterMS = resetMS
		}
		return "rate_limit", retryAfterMS
	case response.StatusCode == http.StatusForbidden && strings.TrimSpace(response.Header.Get("X-RateLimit-Remaining")) == "0":
		if resetMS == 0 {
			resetMS = retryAfterMS
		}
		return "quota_wait", resetMS
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden:
		return "auth_failure", 0
	case response.StatusCode >= 500:
		return "transport", 0
	default:
		return "", 0
	}
}

func validateConnectionEndpoint(connection store.Connection, provider string) error {
	if connection.Provider != provider {
		return errors.New("connection provider does not match adapter")
	}
	if connection.ServerURL == "" {
		return errors.New("connection has no provider server URL")
	}
	return store.ValidateServerURL(connection.ServerURL)
}
