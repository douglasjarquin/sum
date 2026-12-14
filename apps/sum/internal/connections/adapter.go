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
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type ActionError struct {
	Kind     string
	Message  string
	Question *store.ProviderQuestionInput
}

func (e *ActionError) Error() string { return e.Message }

type ExecuteRequest struct {
	Connection store.Connection
	ActionID   string
	Payload    jsontext.Value
	Credential auth.Credential
	IntentID   string
}

type Adapter interface {
	Provider() string
	Mutating(actionID string) bool
	ValidateInput(actionID string, input jsontext.Value) (canonical jsontext.Value, target store.TargetScope, payload jsontext.Value, err error)
	EnforceScope(actionID string, grantScope, requestScope store.TargetScope) error
	Execute(ctx context.Context, request ExecuteRequest) (jsontext.Value, *ActionError)
	Reconcile(ctx context.Context, connection store.Connection, intent store.ActionIntent, credential auth.Credential) (jsontext.Value, bool, error)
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
		for key, item := range typed {
			lower := strings.ToLower(key)
			if strings.Contains(lower, "token") || strings.Contains(lower, "secret") || strings.Contains(lower, "authorization") || strings.Contains(lower, "code_verifier") || lower == "code" {
				typed[key] = "[redacted]"
			} else {
				typed[key] = redactValue(item, secrets)
			}
		}
		return typed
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
		return typed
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
	return value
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

func doProviderHTTP(ctx context.Context, client *http.Client, method, endpoint string, payload jsontext.Value, credential auth.Credential, mutating bool) (jsontext.Value, *ActionError) {
	var body io.Reader
	if len(payload) != 0 {
		body = bytes.NewReader(payload)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, &ActionError{Kind: "failed", Message: "provider endpoint is invalid"}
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
	response, err := client.Do(request)
	if err != nil {
		kind := "failed"
		message := "provider request failed before a response was received"
		if mutating {
			kind = "uncertain"
			message = "provider write response was lost after dispatch"
		}
		return nil, &ActionError{Kind: kind, Message: message}
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, 256*1024))
	if err != nil {
		kind := "failed"
		if mutating {
			kind = "uncertain"
		}
		return nil, &ActionError{Kind: kind, Message: "provider response could not be read completely"}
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
			expiresAt = time.Now().UnixMilli() + question.ExpiresInMS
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
		return nil, &ActionError{Kind: "provider_question", Message: "provider requires an exact user decision before this action", Question: &store.ProviderQuestionInput{ProviderRequestID: redactString(question.RequestID, credential.AccessToken, credential.RefreshToken), ProviderRequestVersion: question.Version, ProviderAction: redactString(question.Action, credential.AccessToken, credential.RefreshToken), Target: redactJSON(question.Target, credential.AccessToken, credential.RefreshToken), Choices: choices, ContinuationRef: redactString(question.Continuation, credential.AccessToken, credential.RefreshToken), ExpiresAt: expiresAt, PriorCompletedStepReceipts: priorSteps}}
	}
	if response.StatusCode >= 200 && response.StatusCode <= 299 {
		return redactJSON(responseBody, credential.AccessToken, credential.RefreshToken), nil
	}
	kind := "failed"
	message := fmt.Sprintf("provider rejected the action with status %d", response.StatusCode)
	if mutating && response.StatusCode >= 500 {
		kind = "uncertain"
		message = "provider write outcome is uncertain"
	}
	return nil, &ActionError{Kind: kind, Message: message}
}

func validateConnectionEndpoint(connection store.Connection, provider string) error {
	if connection.Provider != provider {
		return errors.New("connection provider does not match adapter")
	}
	if connection.ServerURL == "" {
		return errors.New("connection has no provider server URL")
	}
	parsed, err := url.Parse(connection.ServerURL)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return errors.New("connection server URL is not a valid HTTP endpoint")
	}
	host := parsed.Hostname()
	loopback := host == "localhost" || net.ParseIP(host).IsLoopback()
	if parsed.Scheme == "https" || (parsed.Scheme == "http" && loopback) {
		return nil
	}
	return errors.New("connection server URL must use HTTPS outside loopback")
}
