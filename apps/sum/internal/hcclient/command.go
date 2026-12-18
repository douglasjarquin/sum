// Package hcclient builds qualified HC commands and reads their JSON.
package hcclient

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// Parentage is explicit so a short-lived launcher cannot own the worker.
func Command(spec store.LaunchSpec, name string, taskID, ordinal int64) ([]string, error) {
	if name == "" || spec.Cwd == "" {
		return nil, store.ErrLaunchRefused
	}
	args := []string{
		"run", "--bg", "--json",
		"--name", name,
		"--cwd", spec.Cwd,
		"--label", "sum_task=" + strconv.FormatInt(taskID, 10),
		"--label", "sum_attempt=" + strconv.FormatInt(ordinal, 10),
	}
	if spec.KnowledgeHandoff != "" {
		args = append(args, "--label", "sum_knowledge="+spec.KnowledgeHandoff)
	}
	switch spec.Parentage {
	case "no_parent":
		args = append(args, "--no-parent")
	case "qualified_parent":
		if spec.ParentAddress == "" {
			return nil, store.ErrLaunchRefused
		}
		args = append(args, "--parent", spec.ParentAddress)
	case "outlive_parent":
		if spec.ParentAddress == "" {
			return nil, store.ErrLaunchRefused
		}
		args = append(args, "--parent", spec.ParentAddress, "--outlive-parent")
	default:
		return nil, store.ErrLaunchRefused
	}
	args = append(args, "--")
	args = append(args, spec.Argv...)
	return args, nil
}

type RunResult struct {
	Kind         string
	Address      string
	Host         string
	Workspace    string
	Conversation string
	Model        string
	Account      string
	FirstSent    bool
	Raw          string
}

// ClassifyRun treats a missing address as ambiguous unless HC names a definitive spawn failure.
func ClassifyRun(exit int, stdout, stderr string) RunResult {
	raw := strings.TrimSpace(stdout)
	if raw == "" {
		raw = strings.TrimSpace(stderr)
	}
	address := addressOf(stdout)
	if address == "" {
		address = addressOf(stderr)
	}
	if address != "" {
		meta := mergeMeta(metadataOf(stdout), metadataOf(stderr))
		return RunResult{Kind: "started", Address: address, Host: meta.Host, Workspace: meta.Workspace, Conversation: meta.Conversation, Model: meta.Model, Account: meta.Account, FirstSent: meta.FirstSent, Raw: raw}
	}
	if exit != 0 && definitiveNonStart(stdout, stderr) {
		return RunResult{Kind: "nonstart", Raw: raw}
	}
	return RunResult{Kind: "ambiguous", Raw: raw}
}

func definitiveNonStart(stdout, stderr string) bool {
	for _, body := range []string{stdout, stderr} {
		var payload map[string]any
		if json.Unmarshal([]byte(body), &payload) != nil {
			continue
		}
		if kind(payload) == "spawn_failed" {
			return true
		}
	}
	return false
}

func kind(payload map[string]any) string {
	if value, ok := payload["kind"].(string); ok {
		return value
	}
	errorNode, ok := payload["error"].(map[string]any)
	if !ok {
		return ""
	}
	if value, ok := errorNode["kind"].(string); ok {
		return value
	}
	data, ok := errorNode["data"].(map[string]any)
	if !ok {
		return ""
	}
	value, _ := data["kind"].(string)
	return value
}

func mergeMeta(base, extra RunResult) RunResult {
	if base.Host == "" {
		base.Host = extra.Host
	}
	if base.Workspace == "" {
		base.Workspace = extra.Workspace
	}
	if base.Conversation == "" {
		base.Conversation = extra.Conversation
	}
	if base.Model == "" {
		base.Model = extra.Model
	}
	if base.Account == "" {
		base.Account = extra.Account
	}
	if extra.FirstSent {
		base.FirstSent = true
	}
	return base
}

func metadataOf(body string) RunResult {
	var result RunResult
	var payload any
	if json.Unmarshal([]byte(strings.TrimSpace(body)), &payload) == nil {
		absorbMeta(&result, payload)
		return result
	}
	for _, line := range strings.Split(body, "\n") {
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &payload) != nil {
			continue
		}
		absorbMeta(&result, payload)
	}
	return result
}

func absorbMeta(result *RunResult, node any) {
	switch typed := node.(type) {
	case map[string]any:
		if result.Host == "" {
			result.Host = stringField(typed, "host")
		}
		if result.Workspace == "" {
			result.Workspace = stringField(typed, "workspace")
		}
		if result.Conversation == "" {
			result.Conversation = stringField(typed, "conversation")
		}
		if result.Model == "" {
			result.Model = stringField(typed, "model")
		}
		if result.Account == "" {
			result.Account = stringField(typed, "account")
		}
		if message, ok := typed["first_message"].(map[string]any); ok {
			if sent, ok := message["sent"].(bool); ok && sent {
				result.FirstSent = true
			}
		}
		for _, value := range typed {
			absorbMeta(result, value)
		}
	case []any:
		for _, value := range typed {
			absorbMeta(result, value)
		}
	}
}

func addressOf(body string) string {
	body = strings.TrimSpace(body)
	if body == "" {
		return ""
	}
	var payload any
	if json.Unmarshal([]byte(body), &payload) != nil {
		return ""
	}
	return findAddress(payload)
}

func findAddress(node any) string {
	object, ok := node.(map[string]any)
	if !ok {
		return ""
	}
	if value, ok := object["address"].(string); ok && value != "" {
		return value
	}
	if terminal, ok := object["terminal"]; ok {
		if value := findAddress(terminal); value != "" {
			return value
		}
	}
	return ""
}

type Listed struct {
	Address  string
	Name     string
	Host     string
	Live     bool
	Terminal bool
	TaskID   int64
	Attempt  int64
}

func ParseList(body string) ([]Listed, error) {
	body = strings.TrimSpace(body)
	var payload any
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		return nil, err
	}
	var items []any
	switch typed := payload.(type) {
	case []any:
		items = typed
	case map[string]any:
		for _, key := range []string{"terminals", "items"} {
			if value, ok := typed[key].([]any); ok {
				items = value
				break
			}
		}
	}
	var listed []Listed
	for _, item := range items {
		object, ok := item.(map[string]any)
		if !ok {
			continue
		}
		entry := Listed{Address: stringField(object, "address"), Name: stringField(object, "name"), Host: stringField(object, "host"), TaskID: labelInt(object, "sum_task"), Attempt: labelInt(object, "sum_attempt")}
		state := stringField(object, "state")
		entry.Live, entry.Terminal = listPhase(state)
		if entry.Address != "" || entry.Name != "" {
			listed = append(listed, entry)
		}
	}
	return listed, nil
}

// ParseTerminalObservation reads status and identity from one HC get response.
func ParseTerminalObservation(body string) (Listed, error) {
	var object map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(body)), &object); err != nil || object == nil {
		return Listed{}, errors.New("hc terminal observation is not usable")
	}
	observation := Listed{Address: stringField(object, "address"), Name: stringField(object, "name"), Host: stringField(object, "host"), TaskID: labelInt(object, "sum_task"), Attempt: labelInt(object, "sum_attempt")}
	observation.Live, observation.Terminal = listPhase(stringField(object, "state"))
	return observation, nil
}

func listPhase(state string) (live bool, terminal bool) {
	switch state {
	case "live":
		return true, false
	case "finished", "exited", "dead":
		return false, true
	default:
		return false, false
	}
}

func SessionFields(body string) (workspace, host, account string) {
	var payload map[string]any
	if json.Unmarshal([]byte(strings.TrimSpace(body)), &payload) != nil {
		return "", "", ""
	}
	return stringField(payload, "workspace"), stringField(payload, "host"), stringField(payload, "account")
}

func ParseStatus(body string) (known bool, status string, finished bool) {
	_, status, finished = TerminalStatus(body)
	switch status {
	case "idle", "working", "done", "blocked", "error":
		return true, status, finished
	default:
		return false, "", finished
	}
}

// TerminalStatus reports whether the terminal is live apart from its agent status.
// HC 0.1.17 puts that status in a top-level string; older JSON nests it under status.state.
func TerminalStatus(body string) (live bool, status string, finished bool) {
	var payload map[string]any
	if json.Unmarshal([]byte(strings.TrimSpace(body)), &payload) != nil {
		return false, "", false
	}
	state, _ := payload["state"].(string)
	finished = state == "finished"
	live = state == "live"
	return live, agentStatus(payload["status"]), finished
}

func agentStatus(raw any) string {
	switch typed := raw.(type) {
	case string:
		return recognizedStatus(typed)
	case map[string]any:
		value, _ := typed["state"].(string)
		return recognizedStatus(value)
	default:
		return ""
	}
}

func recognizedStatus(value string) string {
	switch value {
	case "idle", "working", "done", "blocked", "error":
		return value
	case "":
		return ""
	default:
		return "unknown"
	}
}

func ParseInterrupt(body string) (bool, error) {
	var payload struct {
		Outcome string `json:"outcome"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(body)), &payload) != nil {
		return false, errors.New("hc interrupt observation is not usable")
	}
	switch payload.Outcome {
	case "stopped", "exited":
		return true, nil
	case "still_working", "unknown":
		return false, nil
	default:
		return false, errors.New("hc interrupt observation is not usable")
	}
}

// Failure keeps HC's structured error when a command is refused.
func Failure(stdout, stderr, fallback string) error {
	if message := errorMessage(stdout); message != "" {
		return errors.New(message)
	}
	if message := errorMessage(stderr); message != "" {
		return errors.New(message)
	}
	if message := strings.TrimSpace(stderr); message != "" {
		return errors.New(message)
	}
	if message := strings.TrimSpace(stdout); message != "" {
		return errors.New(message)
	}
	if fallback == "" {
		fallback = "hc command failed"
	}
	return errors.New(fallback)
}

func errorMessage(body string) string {
	body = strings.TrimSpace(body)
	if body == "" {
		return ""
	}
	var payload map[string]any
	if json.Unmarshal([]byte(body), &payload) != nil {
		return ""
	}
	switch typed := payload["error"].(type) {
	case string:
		return strings.TrimSpace(typed)
	case map[string]any:
		if message, ok := typed["message"].(string); ok && strings.TrimSpace(message) != "" {
			return strings.TrimSpace(message)
		}
		if kind, ok := typed["kind"].(string); ok && kind != "" {
			return kind
		}
	}
	return ""
}

// ReadScreenText decodes the terminal text from an hc read JSON response.
func ReadScreenText(body string) (string, error) {
	var payload struct {
		Text     *string `json:"text"`
		Complete *bool   `json:"complete"`
		Why      string  `json:"why"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(body)), &payload) != nil || payload.Text == nil {
		return "", errors.New("hc read response has no terminal text")
	}
	if payload.Complete == nil {
		return "", errors.New("hc read response has no completeness evidence")
	}
	if !*payload.Complete {
		if payload.Why != "" {
			return "", errors.New("hc read response is incomplete: " + payload.Why)
		}
		return "", errors.New("hc read response is incomplete")
	}
	return *payload.Text, nil
}

func stringField(object map[string]any, key string) string {
	value, _ := object[key].(string)
	return value
}

func labelInt(object map[string]any, key string) int64 {
	labels, ok := object["labels"].(map[string]any)
	if !ok {
		return 0
	}
	switch value := labels[key].(type) {
	case string:
		n, _ := strconv.ParseInt(value, 10, 64)
		return n
	case float64:
		return int64(value)
	default:
		return 0
	}
}
