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

func (a *httpAdapter) ValidateInput(actionID string, input jsontext.Value) (jsontext.Value, store.TargetScope, error) {
	var fields map[string]fieldSpec
	var target store.TargetScope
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
	case "github.repo.read":
		fields = map[string]fieldSpec{"owner": {kind: "string", required: true}, "repo": {kind: "string", required: true}}
	case "github.ci.list_runs":
		fields = map[string]fieldSpec{"owner": {kind: "string", required: true}, "repo": {kind: "string", required: true}, "workflow": {kind: "string"}, "branch": {kind: "string"}, "page": {kind: "number"}, "per_page": {kind: "number"}}
	case "github.pr.read":
		fields = map[string]fieldSpec{"owner": {kind: "string", required: true}, "repo": {kind: "string", required: true}, "number": {kind: "number", required: true}}
	default:
		return nil, target, errors.New("unknown typed action")
	}
	object, canonical, err := decodeTypedInput(input, fields)
	if err != nil {
		return nil, target, err
	}
	if value, ok := object["number"].(float64); ok && math.Trunc(value) != value {
		return nil, target, errors.New("github pull request number must be an integer")
	}
	if actionID == "github.ci.list_runs" {
		if value, ok := object["per_page"].(float64); ok {
			if math.Trunc(value) != value || value < 1 || value > 100 {
				return nil, target, errors.New("github run listing per_page must be an integer between 1 and 100")
			}
		}
		if value, ok := object["page"].(float64); ok {
			if math.Trunc(value) != value || value < 1 || value > 1000 {
				return nil, target, errors.New("github run listing page must be an integer between 1 and 1000")
			}
		}
		for _, name := range []string{"workflow", "branch"} {
			if value := stringField(object, name); len(value) > 256 || strings.ContainsAny(value, "\x00\r\n\t") {
				return nil, target, errors.New("github run listing filters must be bounded control-free text")
			}
		}
	}
	switch a.provider {
	case "notion":
		target.WorkspaceID = stringField(object, "workspace_id")
		target.PageID = stringField(object, "page_id")
	case "google":
		target.DocumentID = stringField(object, "document_id")
		if docID := stringField(object, "doc_id"); docID != "" {
			if target.DocumentID != "" && target.DocumentID != docID {
				return nil, target, errors.New("google document id aliases conflict")
			}
			target.DocumentID = docID
		}
		if actionID == "google.docs.read" && target.DocumentID == "" {
			return nil, target, errors.New("google docs read requires doc_id")
		}
		target.FolderID = stringField(object, "folder_id")
	case "github":
		target.Owner = stringField(object, "owner")
		target.Repo = stringField(object, "repo")
	}
	if err = store.ValidateTargetScope(a.provider, target); err != nil {
		return nil, target, err
	}
	return canonical, target, nil
}

func (a *httpAdapter) EnforceScope(actionID string, grantScope, requestScope store.TargetScope) error {
	if a.provider == "notion" && store.ScopeEmpty(grantScope) {
		return errors.New("notion destination restriction is unsupported for an unscoped action grant")
	}
	if !store.TargetScopeCovers(a.provider, grantScope, requestScope) {
		return errors.New("action target is outside the granted concrete destination scope")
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
		payload = mutationPayload(input, request.ActionID, request.IntentID)
	case "notion.append_brief":
		method = http.MethodPatch
		path = "/v1/blocks/" + url.PathEscape(stringField(input, "page_id")) + "/children"
		payload = mutationPayload(input, request.ActionID, request.IntentID)
	case "google.drive.search":
		path = "/drive/v3/files"
		query.Set("q", stringField(input, "query"))
		if folder := stringField(input, "folder_id"); folder != "" {
			if err := store.ValidateTargetScope("google", store.TargetScope{FolderID: folder}); err != nil {
				return nil, &ActionError{Kind: "failed", Message: "google drive folder id is unsafe"}
			}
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
		owner := url.PathEscape(stringField(input, "owner"))
		repo := url.PathEscape(stringField(input, "repo"))
		if workflow := stringField(input, "workflow"); workflow != "" {
			path = "/repos/" + owner + "/" + repo + "/actions/workflows/" + url.PathEscape(workflow) + "/runs"
		} else {
			path = "/repos/" + owner + "/" + repo + "/actions/runs"
		}
		if branch := stringField(input, "branch"); branch != "" {
			query.Set("branch", branch)
		}
		if value, ok := input["per_page"].(float64); ok && value > 0 {
			query.Set("per_page", strconv.FormatInt(int64(value), 10))
		}
		if value, ok := input["page"].(float64); ok && value > 0 {
			query.Set("page", strconv.FormatInt(int64(value), 10))
		}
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
	return doProviderHTTP(ctx, a.client, method, endpoint, payload, request.Credential, mutating, providerHeaders(a.provider), request.Now)
}

func providerHeaders(provider string) map[string]string {
	if provider == "notion" {
		return map[string]string{"Notion-Version": "2022-06-28"}
	}
	return nil
}

func notionText(content string) []any {
	return []any{map[string]any{"type": "text", "text": map[string]any{"content": content}}}
}

func mutationPayload(input map[string]any, actionID, intentID string) jsontext.Value {
	content, _ := input["content"].(string)
	marker := "sum-action:" + intentID
	if !strings.Contains(content, marker) {
		content += "\n<!-- " + marker + " -->"
	}
	var body map[string]any
	if actionID == "notion.append_brief" {
		body = map[string]any{"children": []any{map[string]any{"object": "block", "type": "paragraph", "paragraph": map[string]any{"rich_text": notionText(content)}}}}
	} else {
		body = map[string]any{"properties": map[string]any{"content": map[string]any{"rich_text": notionText(content)}}}
	}
	encoded, _ := json.Marshal(body)
	return jsontext.Value(encoded)
}

func (a *routedHTTPAdapter) Reconcile(ctx context.Context, connection store.Connection, intent store.ActionIntent, credential auth.Credential) (jsontext.Value, bool, error) {
	if a.provider != "notion" || (intent.ActionID != "notion.update_page" && intent.ActionID != "notion.append_brief") {
		return nil, false, errors.New("reconciliation is not implemented for this action")
	}
	path := "/v1/pages/" + url.PathEscape(intent.TargetScope.PageID)
	query := url.Values{}
	if intent.ActionID == "notion.append_brief" {
		path = "/v1/blocks/" + url.PathEscape(intent.TargetScope.PageID) + "/children"
		query.Set("page_size", "100")
	}
	var receipt jsontext.Value
	for page := 0; page < 20; page++ {
		endpoint, err := endpointURL(connection.ServerURL, path, query)
		if err != nil {
			return nil, false, err
		}
		var actionErr *ActionError
		receipt, actionErr = doProviderHTTP(ctx, a.client, http.MethodGet, endpoint, nil, credential, false, providerHeaders(a.provider), time.Now())
		if actionErr != nil {
			return nil, false, errors.New(actionErr.Message)
		}
		if strings.Contains(receipt.String(), "sum-action:"+intent.ActionCallID) {
			return receipt, true, nil
		}
		if intent.ActionID != "notion.append_brief" {
			return receipt, false, nil
		}
		var page struct {
			NextCursor string `json:"next_cursor"`
			HasMore    bool   `json:"has_more"`
		}
		if err := json.Unmarshal(receipt, &page); err != nil || !page.HasMore || page.NextCursor == "" {
			return receipt, false, nil
		}
		query.Set("start_cursor", page.NextCursor)
	}
	return receipt, false, errors.New("notion reconciliation pagination exceeded the bounded readback limit")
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
