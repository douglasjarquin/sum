package tui

import (
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func taskRequest(space, text, requestID string) (protocol.Request, bool) {
	parts := strings.Fields(text)
	if len(parts) == 0 {
		return protocol.Request{}, false
	}
	req := protocol.Request{Space: space, RequestID: requestID}
	switch parts[0] {
	case "/board":
		req.Command = "board"
	case "/task-add":
		if len(parts) < 3 {
			return protocol.Request{}, false
		}
		req.Command = "create-task"
		req.Policy = parts[len(parts)-1]
		req.Text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, "/task-add"), parts[len(parts)-1]))
	case "/task-queue", "/task-start", "/task-park", "/task-resume", "/task-cancel", "/task-interrupt", "/task-inspect", "/task-attach":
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
		}[parts[0]]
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

func clearsBusy(command string) bool {
	switch command {
	case "board", "create-task", "queue-task", "start-task", "park-task", "resume-task", "close-task", "inspect-task", "cancel-task", "interrupt-worker", "attach-worker":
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
