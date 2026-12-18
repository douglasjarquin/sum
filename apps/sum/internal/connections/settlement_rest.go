package connections

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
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

type settlementWireResponse struct {
	Settled      bool   `json:"settled"`
	Choice       string `json:"choice"`
	ReceiptToken string `json:"receipt_token"`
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

// settleQuestionREST transmits the exact provider decision identity to the
// provider's settlement endpoint. The submission is a mutating call: a lost
// response is uncertain rather than a failure, because the provider may have
// applied the decision.
func settleQuestionREST(ctx context.Context, client *http.Client, request SettleQuestionRequest) (SettlementOutcome, *ActionError) {
	var outcome SettlementOutcome
	if endpointErr := validateSettlementEndpoint(request.Connection.ServerURL); endpointErr != nil {
		return outcome, endpointErr
	}
	if request.ProviderRequestID == "" || request.RequestVersion <= 0 || request.Choice == "" {
		return outcome, &ActionError{Kind: "failed", Message: "settlement requires exact provider request identity and choice", PreDispatch: true}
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
	receipt, actionErr := doProviderHTTP(ctx, client, http.MethodPost, endpoint, jsontext.Value(body), request.Credential, true, nil, request.Now)
	if actionErr != nil {
		if actionErr.StatusCode == http.StatusConflict {
			// A conflict on the settlement endpoint means the provider already
			// holds a settlement decision for this exact request identity. It
			// is evidence of prior delivery, never a signal to retransmit.
			actionErr.Kind = "duplicate_settlement"
		}
		return outcome, actionErr
	}
	var wire settlementWireResponse
	if err = json.Unmarshal(receipt, &wire); err != nil || !wire.Settled {
		return outcome, &ActionError{Kind: "uncertain", Message: "provider settlement response was not a valid confirmation", Class: "transport"}
	}
	if wire.ReceiptToken == "" {
		return outcome, &ActionError{Kind: "uncertain", Message: "provider settlement confirmation carried no receipt token", Class: "transport"}
	}
	outcome.Receipt = receipt.Clone()
	outcome.Token = wire.ReceiptToken
	outcome.Choice = wire.Choice
	return outcome, nil
}

// inspectSettlementREST reads back the provider-side settlement truth for one
// exact request identity without ever mutating it.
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
	receipt, actionErr := doProviderHTTP(ctx, client, http.MethodGet, endpoint, nil, credential, false, nil, now)
	if actionErr != nil {
		return status, actionErr
	}
	var wire settlementWireResponse
	if err = json.Unmarshal(receipt, &wire); err != nil {
		return status, &ActionError{Kind: "failed", Message: "provider settlement status was not valid", Class: "transport"}
	}
	status.Settled = wire.Settled
	status.Choice = wire.Choice
	status.Token = wire.ReceiptToken
	return status, nil
}
