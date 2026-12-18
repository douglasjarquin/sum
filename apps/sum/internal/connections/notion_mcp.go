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
	parentID := stringField(input, "parent_id")
	if parentID == "" {
		parentID = stringField(input, "database_id")
	}
	if mutating && (stringField(input, "workspace_id") != "" || parentID != "") {
		if membershipErr := a.verifyDestinationMembership(ctx, request.Connection, request.Credential, stringField(input, "page_id"), stringField(input, "workspace_id"), parentID, request.Now); membershipErr != nil {
			return nil, membershipErr
		}
	}
	result, question, actionErr := a.transport.callTool(ctx, request.Connection, request.Credential, tool, arguments, mutating, request.Now)
	if actionErr != nil {
		return nil, actionErr
	}
	if question != nil {
		return nil, &ActionError{Kind: "provider_question", Message: "provider requires an exact user decision before this action", Question: question}
	}
	if enforceErr := enforceMCPDestination(request.ActionID, input, result, mutating); enforceErr != nil {
		return nil, enforceErr
	}
	redactionSecrets := []string{request.Credential.AccessToken, request.Credential.RefreshToken}
	if request.Settlement != nil {
		redactionSecrets = append(redactionSecrets, request.Settlement.Token)
	}
	return redactJSON([]byte(result.String()), redactionSecrets...), nil
}

// verifyDestinationMembership obtains the page's container membership from
// the provider itself before a workspace- or parent-scoped mutation is
// dispatched. The caller's scope labels are never trusted as evidence.
func (a *notionMCPAdapter) verifyDestinationMembership(ctx context.Context, connection store.Connection, credential auth.Credential, pageID, workspaceID, parentID string, now time.Time) *ActionError {
	if pageID == "" || (workspaceID == "" && parentID == "") {
		return &ActionError{Kind: "failed", Message: "scoped notion write requires exact page and container identity", PreDispatch: true}
	}
	arguments := map[string]any{"page_id": pageID}
	if workspaceID != "" {
		arguments["workspace_id"] = workspaceID
	}
	if parentID != "" {
		arguments["parent_id"] = parentID
	}
	result, question, actionErr := a.transport.callTool(ctx, connection, credential, mcpToolNotionReadPage, arguments, false, now)
	if actionErr != nil {
		return actionErr
	}
	if question != nil {
		return &ActionError{Kind: "failed", Message: "destination membership read unexpectedly required a provider decision", PreDispatch: true}
	}
	gotPage, gotWorkspace, gotParent := mcpResultScope(result)
	if gotPage != pageID || (workspaceID != "" && gotWorkspace != workspaceID) || (parentID != "" && gotParent != parentID) {
		return &ActionError{Kind: "failed", Message: "provider could not verify the page belongs to the requested destination scope", PreDispatch: true}
	}
	return nil
}

func destinationVerificationError(mutating bool, message string) *ActionError {
	kind := "failed"
	if mutating {
		// The mutation was already dispatched. Missing or contradictory
		// destination evidence therefore cannot prove non-application.
		kind = "uncertain"
	}
	return &ActionError{Kind: kind, Message: message, Class: "transport"}
}

// enforceMCPDestination validates returned scope before any result is
// accepted. Page reads and writes must echo the exact requested page and, when
// one was requested, workspace. Search verification applies to every individual
// result, not merely an envelope-level label. Post-dispatch write evidence
// failures are uncertain because they cannot prove the write did not apply.
func enforceMCPDestination(actionID string, input map[string]any, result jsontext.Value, mutating bool) *ActionError {
	wantPage := stringField(input, "page_id")
	wantWorkspace := stringField(input, "workspace_id")
	wantParent := stringField(input, "parent_id")
	if wantParent == "" {
		wantParent = stringField(input, "database_id")
	}
	if wantPage == "" && wantWorkspace == "" && wantParent == "" {
		return nil
	}
	if actionID == "notion.search" {
		if wantWorkspace == "" && wantParent == "" {
			return nil
		}
		structured := toolResultStructured(result)
		if structured == nil {
			return destinationVerificationError(mutating, "mcp search result carried no verifiable structured scope")
		}
		items, ok := structured["results"].([]any)
		if !ok {
			return destinationVerificationError(mutating, "mcp search result carried no verifiable result list")
		}
		for _, item := range items {
			object, ok := item.(map[string]any)
			if !ok {
				return destinationVerificationError(mutating, "mcp search result item was not a verifiable object")
			}
			workspaceID, _ := object["workspace_id"].(string)
			if wantWorkspace != "" {
				if workspaceID == "" {
					return destinationVerificationError(mutating, "mcp search result item carried no workspace identity")
				}
				if workspaceID != wantWorkspace {
					return destinationVerificationError(mutating, "mcp search result item is outside the requested workspace")
				}
			}
			if wantParent != "" {
				itemParent, _ := object["parent_id"].(string)
				if itemParent == "" {
					itemParent, _ = object["database_id"].(string)
				}
				if itemParent != wantParent {
					return destinationVerificationError(mutating, "mcp search result item is outside the requested parent")
				}
			}
		}
		return nil
	}
	pageID, workspaceID, resultParent := mcpResultScope(result)
	if wantPage != "" {
		if pageID == "" {
			return destinationVerificationError(mutating, "mcp tool result carried no verifiable page identity")
		}
		if pageID != wantPage {
			return destinationVerificationError(mutating, "mcp tool result page identity does not match the requested destination")
		}
	}
	if wantWorkspace != "" {
		if workspaceID == "" {
			return destinationVerificationError(mutating, "mcp tool result carried no verifiable workspace identity")
		}
		if workspaceID != wantWorkspace {
			return destinationVerificationError(mutating, "mcp tool result workspace identity does not match the requested workspace")
		}
	}
	if wantParent != "" {
		if resultParent == "" {
			return destinationVerificationError(mutating, "mcp tool result carried no verifiable parent identity")
		}
		if resultParent != wantParent {
			return destinationVerificationError(mutating, "mcp tool result parent identity does not match the requested parent")
		}
	}
	return nil
}

func pageContentEvidence(result jsontext.Value) (string, bool) {
	structured := toolResultStructured(result)
	if structured != nil {
		if content, ok := structured["content"].(string); ok {
			return content, true
		}
	}
	text := toolResultText(result)
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", false
	}
	if strings.HasPrefix(trimmed, "{") {
		var object map[string]any
		if json.Unmarshal(jsontext.Value(trimmed), &object) == nil {
			return "", false
		}
	}
	return text, true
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
	if intent.TargetScope.ParentID != "" {
		arguments["parent_id"] = intent.TargetScope.ParentID
	}
	result, _, actionErr := a.transport.callTool(ctx, connection, credential, mcpToolNotionReadPage, arguments, false, time.Now())
	if actionErr != nil {
		return nil, false, errors.New(actionErr.Message)
	}
	if enforceErr := enforceMCPDestination("notion.read_page", arguments, result, false); enforceErr != nil {
		return nil, false, errors.New(enforceErr.Message)
	}
	receipt := redactJSON([]byte(result.String()), credential.AccessToken, credential.RefreshToken)
	content, present := pageContentEvidence(result)
	if !present {
		return nil, false, errors.New("provider readback carried no verifiable page content")
	}
	if strings.Contains(content, "sum-action:"+intent.ActionCallID) {
		return receipt, true, nil
	}
	return receipt, false, nil
}

// decodeMCPSettlementEvidence validates presence, exact request identity, and
// exact request version in structured settlement evidence. A missing settled
// boolean is malformed evidence, never authoritative non-delivery.
func decodeMCPSettlementEvidence(structured map[string]any, requestID string, requestVersion int64) (bool, string, string, error) {
	settled, ok := structured["settled"].(bool)
	if !ok {
		return false, "", "", errors.New("settlement evidence omitted the settled boolean")
	}
	gotRequestID, _ := structured["request_id"].(string)
	versionValue, versionOK := structured["version"].(float64)
	if gotRequestID == "" || !versionOK {
		return false, "", "", errors.New("settlement evidence omitted the exact request identity")
	}
	version := int64(versionValue)
	if float64(version) != versionValue || gotRequestID != requestID || version != requestVersion {
		return false, "", "", errors.New("settlement evidence did not match the exact request identity and version")
	}
	choice, _ := structured["choice"].(string)
	token, _ := structured["receipt_token"].(string)
	if settled {
		if choice == "" {
			return false, "", "", errors.New("settlement confirmation omitted the exact choice")
		}
		if token == "" {
			return false, "", "", errors.New("settlement confirmation carried no receipt token")
		}
	}
	return settled, choice, token, nil
}

func exactMCPDuplicateSettlement(data jsontext.Value, requestID string, requestVersion int64) bool {
	var structured map[string]any
	if len(data) == 0 || json.Unmarshal(data, &structured) != nil {
		return false
	}
	duplicate, _ := structured["duplicate_settlement"].(bool)
	if !duplicate {
		return false
	}
	gotRequestID, _ := structured["request_id"].(string)
	versionValue, ok := structured["version"].(float64)
	if !ok {
		return false
	}
	version := int64(versionValue)
	return float64(version) == versionValue && gotRequestID == requestID && version == requestVersion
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
		if actionErr.Kind == "duplicate_settlement" && !exactMCPDuplicateSettlement(actionErr.Data, request.ProviderRequestID, request.RequestVersion) {
			if len(actionErr.Data) == 0 {
				return outcome, &ActionError{Kind: "uncertain", Message: "mcp settlement conflict carried no duplicate evidence", Class: "transport"}
			}
			return outcome, &ActionError{Kind: "failed", Message: "mcp settlement conflict did not prove an exact duplicate", Data: actionErr.Data.Clone()}
		}
		return outcome, actionErr
	}
	structured := toolResultStructured(result)
	if structured == nil {
		return outcome, &ActionError{Kind: "uncertain", Message: "mcp settlement response carried no structured confirmation", Class: "transport"}
	}
	settled, choice, token, evidenceErr := decodeMCPSettlementEvidence(structured, request.ProviderRequestID, request.RequestVersion)
	if evidenceErr != nil {
		return outcome, &ActionError{Kind: "uncertain", Message: "mcp settlement response was not a valid confirmation", Class: "transport"}
	}
	if !settled {
		return outcome, &ActionError{Kind: "failed", Message: "provider explicitly reported the settlement was not applied", Class: "transport"}
	}
	if choice != request.Choice {
		return outcome, &ActionError{Kind: "uncertain", Message: "provider settlement confirmation choice does not match the exact journaled choice", Class: "transport"}
	}
	outcome.Token = token
	outcome.Choice = choice
	outcome.RequestID = request.ProviderRequestID
	outcome.Version = request.RequestVersion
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
		return status, &ActionError{Kind: "uncertain", Message: "mcp settlement status carried no structured content", Class: "transport"}
	}
	settled, choice, token, evidenceErr := decodeMCPSettlementEvidence(structured, providerRequestID, requestVersion)
	if evidenceErr != nil {
		return status, &ActionError{Kind: "uncertain", Message: "mcp settlement status was malformed: " + evidenceErr.Error(), Class: "transport"}
	}
	status.Settled = settled
	status.Choice = choice
	status.Token = token
	status.RequestID = providerRequestID
	status.Version = requestVersion
	return status, nil
}
