package tui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func taskUsage() string {
	return "Usage: /board · /task-add TITLE on-request|when-ready · /task-queue ID · /task-start ID · /task-park ID · /task-resume ID · /task-cancel ID · /task-interrupt ID · /task-inspect ID · /task-attach ID · /task-close ID AUTHORITY EVIDENCE · /task-select ID ROLE WORKTREE POLICY [coordination DIR] [pin PIN] [preference NAME] [remainder FILE] [project NAME] [operation NAME] [require CAP] [account REF] · /task-admit ID reserve|release|reconcile WORKTREE [COORDINATION] [EVIDENCE] · /task-launch ID auto HARNESS PARENTAGE [PARENT] CWD · /task-launch ID PROFILE HARNESS PARENTAGE CWD -- ARGV · /task-observe ID · /task-send ID TEXT · /task-read ID · /task-reconcile ID"
}

func taskRequest(space, text, requestID string) (protocol.Request, bool) {
	text = strings.TrimSpace(text)
	parts := strings.Fields(text)
	if len(parts) == 0 || (parts[0] != "/board" && !strings.HasPrefix(parts[0], "/task-")) {
		return protocol.Request{}, false
	}
	req := protocol.Request{Space: space, RequestID: requestID}
	switch parts[0] {
	case "/board":
		if len(parts) != 1 {
			return protocol.Request{}, false
		}
		req.Command = "board"
	case "/task-add":
		if len(parts) < 3 || (parts[len(parts)-1] != "on-request" && parts[len(parts)-1] != "when-ready") {
			return protocol.Request{}, false
		}
		req.Command = "create-task"
		req.Policy = parts[len(parts)-1]
		req.Text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, "/task-add"), req.Policy))
	case "/task-queue", "/task-start", "/task-park", "/task-resume", "/task-cancel", "/task-interrupt", "/task-inspect", "/task-attach", "/task-observe", "/task-read", "/task-reconcile":
		if len(parts) != 2 {
			return protocol.Request{}, false
		}
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return protocol.Request{}, false
		}
		req.TaskID = id
		req.Command = map[string]string{
			"/task-queue": "queue-task", "/task-start": "start-task", "/task-park": "park-task", "/task-resume": "resume-task",
			"/task-cancel": "cancel-task", "/task-interrupt": "interrupt-worker", "/task-inspect": "inspect-task", "/task-attach": "attach-worker",
			"/task-observe": "observe-worker", "/task-read": "read-worker", "/task-reconcile": "reconcile-worker",
		}[parts[0]]
	case "/task-send":
		if len(parts) < 3 {
			return protocol.Request{}, false
		}
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return protocol.Request{}, false
		}
		req.Command = "send-worker"
		req.TaskID = id
		rest := strings.TrimSpace(strings.TrimPrefix(text, "/task-send"))
		req.Text = strings.TrimSpace(strings.TrimPrefix(rest, parts[1]))
	case "/task-select":
		quoted, ok := splitQuoted(text)
		if !ok {
			return protocol.Request{}, false
		}
		parsed, ok := parseSelect(req, quoted)
		if !ok {
			return protocol.Request{}, false
		}
		req = parsed
	case "/task-admit":
		quoted, ok := splitQuoted(text)
		if !ok {
			return protocol.Request{}, false
		}
		parsed, ok := parseAdmit(req, quoted)
		if !ok {
			return protocol.Request{}, false
		}
		req = parsed
	case "/task-launch":
		quoted, ok := splitQuoted(text)
		if !ok {
			return protocol.Request{}, false
		}
		id, profile, harness, parentage, parent, cwd, argv, ok := parseLaunch(quoted)
		if !ok {
			return protocol.Request{}, false
		}
		req.Command = "launch-worker"
		req.TaskID = id
		req.Profile = profile
		req.Harness = harness
		req.Parentage = parentage
		req.ParentAddress = parent
		req.Cwd = cwd
		req.Argv = argv
	case "/task-close":
		if len(parts) < 4 {
			return protocol.Request{}, false
		}
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return protocol.Request{}, false
		}
		req.Command = "close-task"
		req.TaskID = id
		req.Authority = parts[2]
		req.Text = strings.Join(parts[3:], " ")
	default:
		return protocol.Request{}, false
	}
	return req, req.Command != ""
}

func parseLaunch(parts []string) (id int64, profile, harness, parentage, parent, cwd string, argv []string, ok bool) {
	dash := -1
	for i, part := range parts {
		if part == "--" {
			dash = i
			break
		}
	}
	if dash < 0 && len(parts) >= 6 && parts[2] == "auto" {
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return 0, "", "", "", "", "", nil, false
		}
		switch parts[4] {
		case "no_parent":
			if len(parts) != 6 {
				return 0, "", "", "", "", "", nil, false
			}
			return id, parts[2], parts[3], parts[4], "", parts[5], nil, true
		case "qualified_parent", "outlive_parent":
			if len(parts) != 7 {
				return 0, "", "", "", "", "", nil, false
			}
			return id, parts[2], parts[3], parts[4], parts[5], parts[6], nil, true
		default:
			return 0, "", "", "", "", "", nil, false
		}
	}
	if dash < 6 || dash == len(parts)-1 {
		return 0, "", "", "", "", "", nil, false
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return 0, "", "", "", "", "", nil, false
	}
	profile, harness, parentage = parts[2], parts[3], parts[4]
	rest := parts[5:dash]
	switch parentage {
	case "no_parent":
		if len(rest) != 1 {
			return 0, "", "", "", "", "", nil, false
		}
		cwd = rest[0]
	case "qualified_parent", "outlive_parent":
		if len(rest) != 2 {
			return 0, "", "", "", "", "", nil, false
		}
		parent, cwd = rest[0], rest[1]
	default:
		return 0, "", "", "", "", "", nil, false
	}
	return id, profile, harness, parentage, parent, cwd, parts[dash+1:], true
}

func parseSelect(req protocol.Request, parts []string) (protocol.Request, bool) {
	if len(parts) < 5 {
		return req, false
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return req, false
	}
	req.Command = "select-worker"
	req.TaskID = id
	req.Role = parts[2]
	req.Cwd = parts[3]
	req.PolicyPath = parts[4]
	index := 5
	if index < len(parts) && !selectKeyword(parts[index]) {
		req.Coordination = parts[index]
		index++
	}
	for index < len(parts) {
		if index+1 >= len(parts) || !selectKeyword(parts[index]) {
			return req, false
		}
		value := parts[index+1]
		switch parts[index] {
		case "pin":
			req.Pin = value
		case "preference":
			req.Preference = value
		case "coordination":
			req.Coordination = value
		case "remainder":
			req.Remainder = append(req.Remainder, value)
		case "project":
			req.Repo = value
		case "operation":
			req.Operation = value
		case "require":
			req.Require = append(req.Require, value)
		case "account":
			req.AccountEvidence = append(req.AccountEvidence, value)
		}
		index += 2
	}
	return req, true
}

func selectKeyword(value string) bool {
	switch value {
	case "pin", "preference", "coordination", "remainder", "project", "operation", "require", "account":
		return true
	default:
		return false
	}
}

func splitQuoted(text string) ([]string, bool) {
	var parts []string
	var buf strings.Builder
	quote := false
	for _, r := range text {
		switch {
		case r == '"':
			quote = !quote
		case (r == ' ' || r == '\t') && !quote:
			if buf.Len() > 0 {
				parts = append(parts, buf.String())
				buf.Reset()
			}
		default:
			buf.WriteRune(r)
		}
	}
	if quote {
		return nil, false
	}
	if buf.Len() > 0 {
		parts = append(parts, buf.String())
	}
	return parts, true
}

func parseAdmit(req protocol.Request, parts []string) (protocol.Request, bool) {
	if len(parts) < 4 || len(parts) > 6 {
		return req, false
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || (parts[2] != "reserve" && parts[2] != "release" && parts[2] != "reconcile") {
		return req, false
	}
	req.Command = "admit-worker"
	req.TaskID = id
	req.Admission = parts[2]
	req.Checkout = parts[3]
	req.Cwd = parts[3]
	switch len(parts) {
	case 4:
		return req, parts[2] != "reconcile"
	case 5:
		if parts[2] == "reconcile" && admitEvidence(parts[4]) {
			req.Evidence = parts[4]
			return req, true
		}
		req.Coordination = parts[4]
		return req, parts[2] != "reconcile"
	default:
		req.Coordination = parts[4]
		req.Evidence = parts[5]
		return req, parts[2] == "reconcile" && admitEvidence(parts[5])
	}
}

func admitEvidence(value string) bool {
	switch value {
	case "live", "settled", "failed", "uncertain":
		return true
	default:
		return false
	}
}

func clearsBusy(command string) bool {
	switch command {
	case "list-memory-sources", "inspect-memory", "edit-memory", "list-skill-sources", "edit-skill", "inspect-served-sources", "list-results", "inspect-result", "export-result", "list-views", "inspect-view", "save-custom-view", "evaluate-view", "query-view", "invoke-view-action", "board", "create-task", "queue-task", "start-task", "park-task", "resume-task", "close-task", "inspect-task", "cancel-task", "interrupt-worker", "attach-worker", "launch-worker", "observe-worker", "send-worker", "read-worker", "reconcile-worker", "select-worker", "admit-worker", "judge-advice", "list-connections", "inspect-connection", "connection-health", "pause-connection", "resume-connection", "list-connection-grants", "list-provider-questions", "inspect-provider-question", "settle-provider-question", "reconcile-action", "routine-create", "routine-revise", "routine-preview", "routine-enable", "routine-list", "routine-inspect", "routine-history", "routine-run-inspect", "routine-run", "routine-run-cancel", "routine-pause", "routine-resume", "routine-pause-all", "routine-delete":
		return true
	default:
		return false
	}
}

func attachCommand(address, socket string) *exec.Cmd {
	if address == "" || socket == "" || !filepath.IsAbs(socket) {
		return nil
	}
	bin := os.Getenv("SUM_HC")
	if bin == "" {
		bin = "hc"
	}
	cmd := exec.Command(bin, "attach", "--", address)
	env := make([]string, 0, len(os.Environ())+1)
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(item, "=")
		switch key {
		case "HC_SOCKET", "HC_SESSION", "HC_TERMINAL_ID", "HC_TERMINAL_SOCKET", "HC_SCOPE":
			continue
		}
		env = append(env, item)
	}
	if socket != "" {
		env = append(env, "HC_SOCKET="+socket)
	}
	cmd.Env = env
	return cmd
}
