// Package hcclient builds qualified HC commands and reads their JSON.
package hcclient

import (
	"encoding/json"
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
	switch spec.Parentage {
	case "no_parent":
		args = append(args, "--no-parent")
	case "outlive_parent", "qualified_parent":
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
	Kind    string
	Address string
	Host    string
	Raw     string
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
		return RunResult{Kind: "started", Address: address, Raw: raw}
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
	data, ok := errorNode["data"].(map[string]any)
	if !ok {
		return ""
	}
	value, _ := data["kind"].(string)
	return value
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
	Address string
	Name    string
	Live    bool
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
		entry := Listed{Address: stringField(object, "address"), Name: stringField(object, "name")}
		state := stringField(object, "state")
		entry.Live = state == "" || state == "live"
		if entry.Address != "" || entry.Name != "" {
			listed = append(listed, entry)
		}
	}
	return listed, nil
}

func ParseStatus(body string) (known bool, status string, finished bool) {
	var payload map[string]any
	if json.Unmarshal([]byte(strings.TrimSpace(body)), &payload) != nil {
		return false, "", false
	}
	state, _ := payload["state"].(string)
	finished = state == "finished"
	statusNode, ok := payload["status"].(map[string]any)
	if !ok || statusNode == nil {
		return false, "", finished
	}
	value, ok := statusNode["state"].(string)
	if !ok || value == "" {
		return false, "", finished
	}
	switch value {
	case "idle", "working", "done", "blocked", "error":
		return true, value, finished
	default:
		return false, "", finished
	}
}

func stringField(object map[string]any, key string) string {
	value, _ := object[key].(string)
	return value
}
