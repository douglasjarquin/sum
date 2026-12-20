package tui

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func domainUsage() string {
	return "/memory [ROOT] · /memory-inspect NAME [project ROOT] · /memory-edit JSON · /skill-edit JSON · /result-inspect ID · /result-export ID · /views · /view-inspect NAME · /view-evaluate NAME · /view-custom-save NAME REVISION SPEC_JSON · /view-action NAME ACTION JSON · /served-attempt ID · /served-worker TASK INTENT"
}

func domainReadRequest(space, text string) (protocol.Request, bool) {
	parts := strings.Fields(text)
	if len(parts) == 0 {
		return protocol.Request{}, false
	}
	switch parts[0] {
	case "/memory", "/memory-list":
		if len(parts) > 2 {
			return protocol.Request{}, false
		}
		req := protocol.Request{Command: "list-memory-sources", Space: space}
		if len(parts) == 2 {
			req.ProjectRoot = parts[1]
		}
		return req, true
	case "/memory-inspect":
		if len(parts) != 2 && len(parts) != 4 {
			return protocol.Request{}, false
		}
		req := protocol.Request{Command: "inspect-memory", Space: space, Name: parts[1], Scope: "space"}
		if len(parts) == 4 {
			if parts[2] != "project" {
				return protocol.Request{}, false
			}
			req.Scope = "project"
			req.ProjectRoot = parts[3]
		}
		return req, true
	case "/results":
		if len(parts) != 1 {
			return protocol.Request{}, false
		}
		return protocol.Request{Command: "list-results", Space: space}, true
	case "/result-inspect", "/result-export":
		if len(parts) != 2 {
			return protocol.Request{}, false
		}
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || id <= 0 {
			return protocol.Request{}, false
		}
		command := "inspect-result"
		if parts[0] == "/result-export" {
			command = "export-result"
		}
		return protocol.Request{Command: command, Space: space, ResultID: id}, true
	case "/views":
		if len(parts) != 1 {
			return protocol.Request{}, false
		}
		return protocol.Request{Command: "list-views", Space: space}, true
	case "/view-inspect", "/view-evaluate", "/view-query":
		if len(parts) != 2 {
			return protocol.Request{}, false
		}
		command := "inspect-view"
		if parts[0] != "/view-inspect" {
			command = "evaluate-view"
		}
		return protocol.Request{Command: command, Space: space, Name: parts[1]}, true
	case "/served-attempt":
		if len(parts) != 2 {
			return protocol.Request{}, false
		}
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || id <= 0 {
			return protocol.Request{}, false
		}
		return protocol.Request{Command: "inspect-served-sources", Space: space, AttemptID: id}, true
	case "/served-worker":
		if len(parts) != 3 {
			return protocol.Request{}, false
		}
		taskID, taskErr := strconv.ParseInt(parts[1], 10, 64)
		intentID, intentErr := strconv.ParseInt(parts[2], 10, 64)
		if taskErr != nil || intentErr != nil || taskID <= 0 || intentID <= 0 {
			return protocol.Request{}, false
		}
		return protocol.Request{Command: "inspect-served-sources", Space: space, TaskID: taskID, WorkIntentID: intentID}, true
	default:
		return protocol.Request{}, false
	}
}

func domainMutationRequest(space, text, requestID string) (protocol.Request, bool) {
	if strings.HasPrefix(text, "/memory-edit ") {
		var config struct {
			Name        string `json:"name"`
			Content     string `json:"content"`
			Scope       string `json:"scope"`
			ProjectRoot string `json:"project_root"`
			Revision    int64  `json:"revision"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(text, "/memory-edit ")), &config); err != nil || config.Name == "" {
			return protocol.Request{}, false
		}
		if config.Scope == "" {
			config.Scope = "space"
		}
		return protocol.Request{Command: "edit-memory", Space: space, RequestID: requestID, Name: config.Name, Text: config.Content, Scope: config.Scope, ProjectRoot: config.ProjectRoot, ExpectedRevision: config.Revision}, true
	}
	if strings.HasPrefix(text, "/skill-edit ") {
		var config struct {
			Name     string `json:"name"`
			Root     string `json:"root"`
			Content  string `json:"content"`
			Revision int64  `json:"revision"`
			Version  string `json:"version"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(text, "/skill-edit ")), &config); err != nil || config.Name == "" || config.Version == "" {
			return protocol.Request{}, false
		}
		return protocol.Request{Command: "edit-skill", Space: space, RequestID: requestID, Name: config.Name, Root: config.Root, Text: config.Content, ExpectedRevision: config.Revision, ExpectedVersion: config.Version}, true
	}
	if strings.HasPrefix(text, "/view-custom-save ") {
		parts := strings.SplitN(text, " ", 4)
		if len(parts) != 4 {
			return protocol.Request{}, false
		}
		revision, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil || revision < 0 || !json.Valid([]byte(parts[3])) {
			return protocol.Request{}, false
		}
		return protocol.Request{Command: "save-custom-view", Space: space, RequestID: requestID, Name: parts[1], ExpectedRevision: revision, ViewSpec: json.RawMessage(parts[3])}, true
	}
	if strings.HasPrefix(text, "/view-action ") {
		parts := strings.SplitN(text, " ", 4)
		if len(parts) < 3 {
			return protocol.Request{}, false
		}
		raw := `{}`
		if len(parts) == 4 {
			raw = parts[3]
		}
		var config struct {
			Kind                   string `json:"kind"`
			TaskID                 int64  `json:"task_id"`
			ExpectedRevision       int64  `json:"expected_revision"`
			DecisionID             int64  `json:"decision_id"`
			DecisionRevision       int64  `json:"decision_revision"`
			Text                   string `json:"text"`
			ResultID               int64  `json:"result_id"`
			RoutineID              string `json:"routine_id"`
			TargetRevision         int64  `json:"target_revision"`
			QuestionID             string `json:"question_id"`
			ProviderRequestID      string `json:"provider_request_id"`
			ProviderRequestVersion int64  `json:"provider_request_version"`
			QuestionOperation      string `json:"question_operation"`
			Choice                 string `json:"choice"`
		}
		if err := json.Unmarshal([]byte(raw), &config); err != nil {
			return protocol.Request{}, false
		}
		return protocol.Request{Command: "invoke-view-action", Space: space, RequestID: requestID, Name: parts[1], Operation: parts[2], Kind: config.Kind, TaskID: config.TaskID, ExpectedRevision: config.ExpectedRevision, DecisionID: config.DecisionID, DecisionRevision: config.DecisionRevision, Text: config.Text, ResultID: config.ResultID, RoutineID: config.RoutineID, TargetRevision: config.TargetRevision, QuestionID: config.QuestionID, ProviderRequestID: config.ProviderRequestID, ProviderRequestVersion: config.ProviderRequestVersion, QuestionOperation: config.QuestionOperation, Choice: config.Choice}, true
	}
	return protocol.Request{}, false
}

func formatViewCell(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	default:
		return fmt.Sprint(typed)
	}
}
