package connections

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type httpAdapter struct {
	provider string
	client   *http.Client
}

func (a *httpAdapter) Provider() string { return a.provider }
func (a *httpAdapter) Mutating(actionID string) bool {
	return actionID == "notion.update_page" || actionID == "notion.append_brief"
}

func (a *httpAdapter) ValidateInput(actionID string, input jsontext.Value) (jsontext.Value, store.TargetScope, jsontext.Value, error) {
	var fields map[string]fieldSpec
	var target store.TargetScope
	omit := []string{}
	switch actionID {
	case "notion.search":
		fields = map[string]fieldSpec{"query": {kind: "string"}, "workspace_id": {kind: "string"}}
	case "notion.read_page":
		fields = map[string]fieldSpec{"page_id": {kind: "string", required: true}, "workspace_id": {kind: "string"}}
	case "notion.update_page", "notion.append_brief":
		fields = map[string]fieldSpec{"page_id": {kind: "string", required: true}, "workspace_id": {kind: "string"}, "content": {kind: "string", required: true}}
	case "google.drive.search":
		fields = map[string]fieldSpec{"query": {kind: "string", required: true}, "folder_id": {kind: "string"}}
	case "google.docs.read":
		fields = map[string]fieldSpec{"document_id": {kind: "string"}, "doc_id": {kind: "string"}}
	case "github.repo.read", "github.ci.list_runs":
		fields = map[string]fieldSpec{"owner": {kind: "string", required: true}, "repo": {kind: "string", required: true}}
	case "github.pr.read":
		fields = map[string]fieldSpec{"owner": {kind: "string", required: true}, "repo": {kind: "string", required: true}, "number": {kind: "number", required: true}}
	default:
		return nil, target, nil, errors.New("unknown typed action")
	}
	object, canonical, err := decodeTypedInput(input, fields)
	if err != nil {
		return nil, target, nil, err
	}
	if value, ok := object["number"].(float64); ok && math.Trunc(value) != value {
		return nil, target, nil, errors.New("github pull request number must be an integer")
	}
	switch a.provider {
	case "notion":
		target.WorkspaceID = stringField(object, "workspace_id")
		target.PageID = stringField(object, "page_id")
		omit = append(omit, "workspace_id")
		if actionID != "notion.search" {
			omit = append(omit, "page_id")
		}
	case "google":
		target.DocumentID = stringField(object, "document_id")
		if docID := stringField(object, "doc_id"); docID != "" {
			if target.DocumentID != "" && target.DocumentID != docID {
				return nil, target, nil, errors.New("google document id aliases conflict")
			}
			target.DocumentID = docID
		}
		if actionID == "google.docs.read" && target.DocumentID == "" {
			return nil, target, nil, errors.New("google docs read requires doc_id")
		}
		target.FolderID = stringField(object, "folder_id")
		omit = append(omit, "folder_id", "document_id", "doc_id")
	case "github":
		target.Owner = stringField(object, "owner")
		target.Repo = stringField(object, "repo")
		omit = append(omit, "owner", "repo")
	}
	if err = storeTargetScopeValid(a.provider, target); err != nil {
		return nil, target, nil, err
	}
	return canonical, target, copyPayload(object, omit...), nil
}

func storeTargetScopeValid(provider string, scope store.TargetScope) error {
	return store.ValidateTargetScope(provider, scope)
}

func (a *httpAdapter) EnforceScope(actionID string, grantScope, requestScope store.TargetScope) error {
	if a.provider == "notion" && store.ScopeEmpty(grantScope) {
		return errors.New("notion destination restriction is unsupported for an unscoped action grant")
	}
	if !store.TargetScopeCovers(a.provider, grantScope, requestScope) {
		return errors.New("action target is outside the granted concrete destination scope")
	}
	switch a.provider {
	case "notion":
		if grantScope.WorkspaceID != "" && grantScope.PageID == "" && requestScope.WorkspaceID != grantScope.WorkspaceID {
			return errors.New("notion workspace destination cannot be verified")
		}
	case "google":
		if grantScope.FolderID != "" && requestScope.FolderID != grantScope.FolderID {
			return errors.New("google folder restriction cannot be verified for this request")
		}
	case "github":
		if !store.ScopeEmpty(grantScope) && (requestScope.Owner != grantScope.Owner || requestScope.Repo != grantScope.Repo) {
			return errors.New("github owner/repo restriction cannot be verified for this request")
		}
	}
	return nil
}

func (a *httpAdapter) Execute(ctx context.Context, request ExecuteRequest) (jsontext.Value, *ActionError) {
	return nil, &ActionError{Kind: "failed", Message: "typed adapter does not route this action"}
}

func (a *httpAdapter) Reconcile(ctx context.Context, connection store.Connection, intent store.ActionIntent, credential auth.Credential) (jsontext.Value, bool, error) {
	return nil, false, errors.New("reconciliation is not implemented for this action")
}

type routedHTTPAdapter struct {
	httpAdapter
}

func (a *routedHTTPAdapter) Execute(ctx context.Context, request ExecuteRequest) (jsontext.Value, *ActionError) {
	if err := validateConnectionEndpoint(request.Connection, a.provider); err != nil {
		return nil, &ActionError{Kind: "failed", Message: err.Error()}
	}
	var input map[string]any
	if err := json.Unmarshal(request.Payload, &input); err != nil {
		return nil, &ActionError{Kind: "failed", Message: "typed action input is invalid"}
	}
	path := ""
	method := http.MethodGet
	payload := jsontext.Value(nil)
	query := url.Values{}
	mutating := a.Mutating(request.ActionID)
	switch request.ActionID {
	case "notion.search":
		method = http.MethodPost
		path = "/v1/search"
		payload = copyPayload(input, "workspace_id")
	case "notion.read_page":
		path = "/v1/pages/" + url.PathEscape(stringField(input, "page_id"))
	case "notion.update_page":
		method = http.MethodPatch
		path = "/v1/pages/" + url.PathEscape(stringField(input, "page_id"))
		payload = mutationPayload(input, request.IntentID)
	case "notion.append_brief":
		method = http.MethodPost
		path = "/v1/blocks/" + url.PathEscape(stringField(input, "page_id")) + "/children"
		payload = mutationPayload(input, request.IntentID)
	case "google.drive.search":
		path = "/drive/v3/files"
		query.Set("q", stringField(input, "query"))
		if folder := stringField(input, "folder_id"); folder != "" {
			searchText := strings.ReplaceAll(stringField(input, "query"), `\`, `\\`)
			searchText = strings.ReplaceAll(searchText, `'`, `\'`)
			query.Set("q", fmt.Sprintf("'%s' in parents and fullText contains '%s'", folder, searchText))
		}
	case "google.docs.read":
		documentID := stringField(input, "document_id")
		if documentID == "" {
			documentID = stringField(input, "doc_id")
		}
		path = "/docs/v1/documents/" + url.PathEscape(documentID)
	case "github.repo.read":
		path = "/repos/" + url.PathEscape(stringField(input, "owner")) + "/" + url.PathEscape(stringField(input, "repo"))
	case "github.ci.list_runs":
		path = "/repos/" + url.PathEscape(stringField(input, "owner")) + "/" + url.PathEscape(stringField(input, "repo")) + "/actions/runs"
	case "github.pr.read":
		number := int64(0)
		if value, ok := input["number"].(float64); ok {
			number = int64(value)
		}
		if number <= 0 {
			return nil, &ActionError{Kind: "failed", Message: "github pull request number must be positive"}
		}
		path = "/repos/" + url.PathEscape(stringField(input, "owner")) + "/" + url.PathEscape(stringField(input, "repo")) + "/pulls/" + strconv.FormatInt(number, 10)
	default:
		return nil, &ActionError{Kind: "failed", Message: "unknown typed action"}
	}
	endpoint, err := endpointURL(request.Connection.ServerURL, path, query)
	if err != nil {
		return nil, &ActionError{Kind: "failed", Message: err.Error()}
	}
	return doProviderHTTP(ctx, a.client, method, endpoint, payload, request.Credential, mutating)
}

func mutationPayload(input map[string]any, intentID string) jsontext.Value {
	copy := make(map[string]any, len(input)+1)
	for key, value := range input {
		if key != "workspace_id" && key != "page_id" {
			copy[key] = value
		}
	}
	content, _ := copy["content"].(string)
	if !strings.Contains(content, "sum-action:"+intentID) {
		copy["content"] = content + "\n<!-- sum-action:" + intentID + " -->"
	}
	body, _ := json.Marshal(copy)
	return jsontext.Value(body)
}

func (a *routedHTTPAdapter) Reconcile(ctx context.Context, connection store.Connection, intent store.ActionIntent, credential auth.Credential) (jsontext.Value, bool, error) {
	if a.provider != "notion" || (intent.ActionID != "notion.update_page" && intent.ActionID != "notion.append_brief") {
		return nil, false, errors.New("reconciliation is not implemented for this action")
	}
	endpoint, err := endpointURL(connection.ServerURL, "/v1/pages/"+url.PathEscape(intent.TargetScope.PageID), nil)
	if err != nil {
		return nil, false, err
	}
	receipt, actionErr := doProviderHTTP(ctx, a.client, http.MethodGet, endpoint, nil, credential, false)
	if actionErr != nil {
		return nil, false, errors.New(actionErr.Message)
	}
	return receipt, strings.Contains(receipt.String(), "sum-action:"+intent.ActionCallID), nil
}

func DefaultAdapters(client *http.Client) map[string]Adapter {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	bounded := *client
	bounded.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	client = &bounded
	return map[string]Adapter{
		"notion": &routedHTTPAdapter{httpAdapter{provider: "notion", client: client}},
		"google": &routedHTTPAdapter{httpAdapter{provider: "google", client: client}},
		"github": &routedHTTPAdapter{httpAdapter{provider: "github", client: client}},
	}
}
