package tui

import (
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func taskUsage() string {
	return "Usage: /board · /task-add TITLE on-request|when-ready · /task-queue ID · /task-start ID · /task-park ID · /task-resume ID · /task-cancel ID · /task-interrupt ID · /task-inspect ID · /task-attach ID · /task-close ID AUTHORITY EVIDENCE · /task-launch ID PROFILE HARNESS PARENTAGE CWD -- ARGV · /task-observe ID · /task-send ID TEXT · /task-read ID · /task-reconcile ID"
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
	case "/task-launch":
		id, profile, harness, parentage, parent, cwd, argv, ok := parseLaunch(parts)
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

func clearsBusy(command string) bool {
	switch command {
	case "board", "create-task", "queue-task", "start-task", "park-task", "resume-task", "close-task", "inspect-task", "cancel-task", "interrupt-worker", "attach-worker", "launch-worker", "observe-worker", "send-worker", "read-worker", "reconcile-worker":
		return true
	default:
		return false
	}
}

func attachCommand(address string) *exec.Cmd {
	if address == "" {
		return nil
	}
	bin := os.Getenv("SUM_HC")
	if bin == "" {
		bin = "hc"
	}
	return exec.Command(bin, "attach", address)
}
