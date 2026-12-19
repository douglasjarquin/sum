package connections

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// settlementSubmitPath is the provider-question settlement endpoint of the
// sum provider-extension contract implemented by HTTP providers.
const settlementSubmitPath = "/sum-provider/v1/question-settlements"

func settlementStatusPath(requestID string) string {
	return settlementSubmitPath + "/" + url.PathEscape(requestID)
}

// settlementWireResponse uses presence-checked fields because omission is
// fundamentally different from an authoritative false. A bare JSON object is
// malformed evidence, never proof of non-delivery.
type settlementWireResponse struct {
	Settled      *bool          `json:"settled"`
	Choice       string         `json:"choice"`
	ReceiptToken string         `json:"receipt_token"`
	RequestID    string         `json:"request_id"`
	Version      jsontext.Value `json:"version"`
	VersionValue int64          `json:"-"`
}

func decodeSettlementWire(body jsontext.Value, requestID string, requestVersion int64) (settlementWireResponse, error) {
	var wire settlementWireResponse
	if err := json.Unmarshal(body, &wire); err != nil {
		return wire, errors.New("provider settlement evidence was not valid JSON")
	}
	if wire.Settled == nil {
		return wire, errors.New("provider settlement evidence omitted the settled boolean")
	}
	version, versionOK := exactJSONInt64(wire.Version)
	if wire.RequestID == "" || !versionOK {
		return wire, errors.New("provider settlement evidence omitted the exact request identity")
	}
	if wire.RequestID != requestID || version != requestVersion {
		return wire, errors.New("provider settlement evidence did not match the exact request identity and version")
	}
	wire.VersionValue = version
	if *wire.Settled {
		if wire.Choice == "" {
			return wire, errors.New("provider settlement confirmation omitted the exact choice")
		}
		if wire.ReceiptToken == "" {
			return wire, errors.New("provider settlement confirmation carried no receipt token")
		}
	} else if wire.Choice != "" || wire.ReceiptToken != "" {
		return wire, errors.New("negative settlement evidence carried a contradictory choice or receipt token")
	}
	return wire, nil
}

func validateSettlementEndpoint(serverURL string) *ActionError {
	if serverURL == "" {
		return &ActionError{Kind: "failed", Message: "connection has no provider server URL", PreDispatch: true}
	}
	if err := store.ValidateServerURL(serverURL); err != nil {
		return &ActionError{Kind: "failed", Message: err.Error(), PreDispatch: true}
	}
	return nil
}

type settlementConflictWire struct {
	Duplicate *bool          `json:"duplicate_settlement"`
	RequestID string         `json:"request_id"`
	Version   jsontext.Value `json:"version"`
}

// classifySettlementConflict distinguishes an exact duplicate-settlement
// conflict from a definitive application rejection and from malformed evidence.
// Only the first may trigger readback; malformed conflict evidence is uncertain.
func classifySettlementConflict(body jsontext.Value, requestID string, requestVersion int64) string {
	var wire settlementConflictWire
	if len(body) == 0 || json.Unmarshal(body, &wire) != nil || wire.Duplicate == nil {
		return "uncertain"
	}
	version, versionOK := exactJSONInt64(wire.Version)
	if *wire.Duplicate && wire.RequestID == requestID && versionOK && version == requestVersion {
		return "duplicate_settlement"
	}
	return "failed"
}

// settleQuestionREST transmits the exact provider decision identity to the
// provider's settlement endpoint. The submission is a mutating call: a lost
// response is uncertain rather than a failure, because the provider may have
// applied the decision. The raw bounded response is decoded privately before
// any public receipt representation exists.
func settleQuestionREST(ctx context.Context, client *http.Client, request SettleQuestionRequest) (SettlementOutcome, *ActionError) {
	var outcome SettlementOutcome
	if endpointErr := validateSettlementEndpoint(request.Connection.ServerURL); endpointErr != nil {
		return outcome, endpointErr
	}
	if request.ProviderRequestID == "" || request.RequestVersion <= 0 || request.Choice == "" {
		return outcome, &ActionError{Kind: "failed", Message: "settlement requires exact provider request identity and choice", PreDispatch: true}
	}
	if settlementDeadlinePassed(request.ExpiresAt, settlementRequestClock(request)) {
		return outcome, settlementExpiredError()
	}
	body, err := json.Marshal(map[string]any{
		"request_id":       request.ProviderRequestID,
		"version":          request.RequestVersion,
		"choice":           request.Choice,
		"operation":        request.Operation,
		"continuation_ref": request.ContinuationRef,
		"idempotency_key":  request.IdempotencyKey,
	})
	if err != nil {
		return outcome, &ActionError{Kind: "failed", Message: "settlement submission could not be encoded", PreDispatch: true}
	}
	endpoint, err := endpointURL(request.Connection.ServerURL, settlementSubmitPath, url.Values{})
	if err != nil {
		return outcome, &ActionError{Kind: "failed", Message: err.Error(), PreDispatch: true}
	}
	raw, actionErr := doProviderHTTPRaw(ctx, client, http.MethodPost, endpoint, jsontext.Value(body), request.Credential, true, nil, request.Now)
	if actionErr != nil {
		privateBody := actionErr.PrivateBody.Clone()
		if actionErr.StatusCode == http.StatusConflict {
			actionErr.Kind = classifySettlementConflict(privateBody, request.ProviderRequestID, request.RequestVersion)
			if actionErr.Kind == "uncertain" {
				actionErr.Message = "provider settlement conflict evidence was malformed"
			}
		}
		actionErr.PrivateBody = nil
		return outcome, actionErr
	}
	wire, decodeErr := decodeSettlementWire(raw, request.ProviderRequestID, request.RequestVersion)
	if decodeErr != nil {
		return outcome, &ActionError{Kind: "uncertain", Message: "provider settlement response was not a valid confirmation", Class: "transport"}
	}
	if !*wire.Settled {
		return outcome, &ActionError{Kind: "failed", Message: "provider explicitly reported the settlement was not applied", Class: "transport"}
	}
	if wire.Choice != request.Choice {
		return outcome, &ActionError{Kind: "uncertain", Message: "provider settlement confirmation choice does not match the exact journaled choice", Class: "transport"}
	}
	outcome.Token = wire.ReceiptToken
	outcome.Choice = wire.Choice
	outcome.RequestID = wire.RequestID
	outcome.Version = wire.VersionValue
	return outcome, nil
}

// inspectSettlementREST reads back the provider-side settlement truth for one
// exact request identity without ever mutating it. Only an explicit settled=false
// carrying the same request identity and version is authoritative non-delivery.
func inspectSettlementREST(ctx context.Context, client *http.Client, connection store.Connection, providerRequestID string, requestVersion int64, credential auth.Credential, now time.Time) (SettlementStatus, *ActionError) {
	var status SettlementStatus
	if providerRequestID == "" || requestVersion <= 0 {
		return status, &ActionError{Kind: "failed", Message: "settlement readback requires exact provider request identity", PreDispatch: true}
	}
	if endpointErr := validateSettlementEndpoint(connection.ServerURL); endpointErr != nil {
		return status, endpointErr
	}
	query := url.Values{}
	query.Set("version", strconv.FormatInt(requestVersion, 10))
	endpoint, err := endpointURL(connection.ServerURL, settlementStatusPath(providerRequestID), query)
	if err != nil {
		return status, &ActionError{Kind: "failed", Message: err.Error(), PreDispatch: true}
	}
	raw, actionErr := doProviderHTTPRaw(ctx, client, http.MethodGet, endpoint, nil, credential, false, nil, now)
	if actionErr != nil {
		actionErr.PrivateBody = nil
		return status, actionErr
	}
	wire, decodeErr := decodeSettlementWire(raw, providerRequestID, requestVersion)
	if decodeErr != nil {
		return status, &ActionError{Kind: "uncertain", Message: "provider settlement status was malformed: " + decodeErr.Error(), Class: "transport"}
	}
	status.Settled = *wire.Settled
	status.Choice = wire.Choice
	status.Token = wire.ReceiptToken
	status.RequestID = wire.RequestID
	status.Version = wire.VersionValue
	return status, nil
}
