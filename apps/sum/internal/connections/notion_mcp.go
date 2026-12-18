package connections

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// Notion hosted MCP tool names. The adapter verifies them against the live
// tools/list catalog before any call and fails closed when one is missing.
const (
	mcpToolNotionSearch      = "notion_search"
	mcpToolNotionReadPage    = "notion_read_page"
	mcpToolNotionUpdatePage  = "notion_update_page"
	mcpToolNotionAppendBrief = "notion_append_brief"
	mcpToolSettleQuestion    = "provider_settle_question"
	mcpToolQuestionStatus    = "provider_question_status"
)

func notionMCPTool(actionID string) string {
	switch actionID {
	case "notion.search":
		return mcpToolNotionSearch
	case "notion.read_page":
		return mcpToolNotionReadPage
	case "notion.update_page":
		return mcpToolNotionUpdatePage
	case "notion.append_brief":
		return mcpToolNotionAppendBrief
	default:
		return ""
	}
}

// notionMCPAdapter implements the typed Notion action catalog over Notion's
// hosted MCP Streamable HTTP transport. It never constructs REST page or
// block paths; every operation is a negotiated MCP tools/call.
type notionMCPAdapter struct {
	client    *http.Client
	transport *mcpTransport
}

func newNotionMCPAdapter(client *http.Client) *notionMCPAdapter {
	return &notionMCPAdapter{client: client, transport: newMCPTransport(client)}
}

func (a *notionMCPAdapter) Provider() string { return "notion" }

func (a *notionMCPAdapter) Mutating(actionID string) bool {
	return actionID == "notion.update_page" || actionID == "notion.append_brief"
}

func (a *notionMCPAdapter) ValidateInput(actionID string, input jsontext.Value) (jsontext.Value, store.TargetScope, error) {
	return validateTypedActionInput("notion", actionID, input)
}

func (a *notionMCPAdapter) EnforceScope(actionID string, grantScope, requestScope store.TargetScope) error {
	return enforceTypedScope("notion", grantScope, requestScope)
}

func (a *notionMCPAdapter) Execute(ctx context.Context, request ExecuteRequest) (jsontext.Value, *ActionError) {
	if err := validateConnectionEndpoint(request.Connection, "notion"); err != nil {
		return nil, &ActionError{Kind: "failed", Message: err.Error(), PreDispatch: true}
	}
	tool := notionMCPTool(request.ActionID)
	if tool == "" {
		return nil, &ActionError{Kind: "failed", Message: "unknown typed action", PreDispatch: true}
	}
	var input map[string]any
	if err := json.Unmarshal(request.Payload, &input); err != nil {
		return nil, &ActionError{Kind: "failed", Message: "typed action input is invalid", PreDispatch: true}
	}
	arguments := make(map[string]any, len(input)+1)
	for key, value := range input {
		arguments[key] = value
	}
	mutating := a.Mutating(request.ActionID)
	if mutating {
		content, _ := arguments["content"].(string)
		arguments["content"] = markerContent(content, request.IntentID)
	}
	if request.Settlement != nil {
		arguments["settlement"] = map[string]any{
			"request_id": request.Settlement.RequestID,
			"version":    request.Settlement.Version,
			"choice":     request.Settlement.Choice,
			"token":      request.Settlement.Token,
		}
	}
	result, question, actionErr := a.transport.callTool(ctx, request.Connection, request.Credential, tool, arguments, mutating, request.Now)
	if actionErr != nil {
		return nil, actionErr
	}
	if question != nil {
		return nil, &ActionError{Kind: "provider_question", Message: "provider requires an exact user decision before this action", Question: question}
	}
	if enforceErr := enforceMCPDestination(input, result); enforceErr != nil {
		return nil, enforceErr
	}
	return redactJSON([]byte(result.String()), request.Credential.AccessToken, request.Credential.RefreshToken), nil
}

// enforceMCPDestination validates the returned page and workspace identity
// before any readback or update receipt is accepted. A response that cannot
// be verified against the concrete requested destination fails closed.
func enforceMCPDestination(input map[string]any, result jsontext.Value) *ActionError {
	wantPage := stringField(input, "page_id")
	wantWorkspace := stringField(input, "workspace_id")
	if wantPage == "" && wantWorkspace == "" {
		return nil
	}
	pageID, workspaceID := mcpResultIdentity(result)
	if wantPage != "" {
		if pageID == "" {
			return &ActionError{Kind: "failed", Message: "mcp tool result carried no verifiable page identity", Class: "transport"}
		}
		if pageID != wantPage {
			return &ActionError{Kind: "failed", Message: "mcp tool result page identity does not match the requested destination"}
		}
	}
	if wantWorkspace != "" && workspaceID != "" && workspaceID != wantWorkspace {
		return &ActionError{Kind: "failed", Message: "mcp tool result workspace identity does not match the requested workspace"}
	}
	return nil
}

func (a *notionMCPAdapter) Reconcile(ctx context.Context, connection store.Connection, intent store.ActionIntent, credential auth.Credential) (jsontext.Value, bool, error) {
	if intent.ActionID != "notion.update_page" && intent.ActionID != "notion.append_brief" {
		return nil, false, errors.New("reconciliation is not implemented for this action")
	}
	if intent.TargetScope.PageID == "" {
		return nil, false, errors.New("uncertain notion write has no concrete page identity")
	}
	arguments := map[string]any{"page_id": intent.TargetScope.PageID}
	if intent.TargetScope.WorkspaceID != "" {
		arguments["workspace_id"] = intent.TargetScope.WorkspaceID
	}
	result, _, actionErr := a.transport.callTool(ctx, connection, credential, mcpToolNotionReadPage, arguments, false, time.Now())
	if actionErr != nil {
		return nil, false, errors.New(actionErr.Message)
	}
	if enforceErr := enforceMCPDestination(arguments, result); enforceErr != nil {
		return nil, false, errors.New(enforceErr.Message)
	}
	receipt := redactJSON([]byte(result.String()), credential.AccessToken, credential.RefreshToken)
	if strings.Contains(toolResultText(result), "sum-action:"+intent.ActionCallID) || strings.Contains(result.String(), "sum-action:"+intent.ActionCallID) {
		return receipt, true, nil
	}
	return receipt, false, nil
}

func (a *notionMCPAdapter) SettleQuestion(ctx context.Context, request SettleQuestionRequest) (SettlementOutcome, *ActionError) {
	var outcome SettlementOutcome
	if endpointErr := validateSettlementEndpoint(request.Connection.ServerURL); endpointErr != nil {
		return outcome, endpointErr
	}
	if request.ProviderRequestID == "" || request.RequestVersion <= 0 || request.Choice == "" {
		return outcome, &ActionError{Kind: "failed", Message: "settlement requires exact provider request identity and choice", PreDispatch: true}
	}
	arguments := map[string]any{
		"request_id":       request.ProviderRequestID,
		"version":          request.RequestVersion,
		"choice":           request.Choice,
		"operation":        request.Operation,
		"continuation_ref": request.ContinuationRef,
		"idempotency_key":  request.IdempotencyKey,
	}
	result, _, actionErr := a.transport.callTool(ctx, request.Connection, request.Credential, mcpToolSettleQuestion, arguments, true, request.Now)
	if actionErr != nil {
		return outcome, actionErr
	}
	structured := toolResultStructured(result)
	if structured == nil {
		return outcome, &ActionError{Kind: "uncertain", Message: "mcp settlement response carried no structured confirmation", Class: "transport"}
	}
	settled, _ := structured["settled"].(bool)
	token, _ := structured["receipt_token"].(string)
	choice, _ := structured["choice"].(string)
	if !settled || token == "" {
		return outcome, &ActionError{Kind: "uncertain", Message: "mcp settlement response was not a valid confirmation", Class: "transport"}
	}
	outcome.Receipt = redactJSON([]byte(result.String()), request.Credential.AccessToken, request.Credential.RefreshToken)
	outcome.Token = token
	outcome.Choice = choice
	return outcome, nil
}

func (a *notionMCPAdapter) InspectSettlement(ctx context.Context, connection store.Connection, providerRequestID string, requestVersion int64, credential auth.Credential, now time.Time) (SettlementStatus, *ActionError) {
	var status SettlementStatus
	if providerRequestID == "" || requestVersion <= 0 {
		return status, &ActionError{Kind: "failed", Message: "settlement readback requires exact provider request identity", PreDispatch: true}
	}
	if endpointErr := validateSettlementEndpoint(connection.ServerURL); endpointErr != nil {
		return status, endpointErr
	}
	arguments := map[string]any{"request_id": providerRequestID, "version": requestVersion}
	result, _, actionErr := a.transport.callTool(ctx, connection, credential, mcpToolQuestionStatus, arguments, false, now)
	if actionErr != nil {
		return status, actionErr
	}
	structured := toolResultStructured(result)
	if structured == nil {
		return status, &ActionError{Kind: "failed", Message: "mcp settlement status carried no structured content", Class: "transport"}
	}
	settled, _ := structured["settled"].(bool)
	status.Settled = settled
	status.Choice, _ = structured["choice"].(string)
	status.Token, _ = structured["receipt_token"].(string)
	return status, nil
}
