package tui

import (
	"strconv"
	"strings"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func connectionUsage() string {
	return "/connections · /connection-pause CONNECTION · /connection-resume CONNECTION · /questions [CONNECTION] · /question-answer QUESTION PROVIDER_REQUEST VERSION allow|decline CHOICE"
}

func connectionRequest(text, requestID string) (protocol.Request, bool) {
	parts, quoted := splitQuoted(strings.TrimSpace(text))
	if !quoted || len(parts) == 0 {
		return protocol.Request{}, false
	}
	req := protocol.Request{RequestID: requestID}
	switch parts[0] {
	case "/connections":
		if len(parts) != 1 {
			return req, false
		}
		req.Command = "list-connections"
	case "/connection-pause", "/connection-resume":
		if len(parts) != 2 {
			return req, false
		}
		req.ConnectionID = parts[1]
		if parts[0] == "/connection-pause" {
			req.Command = "pause-connection"
		} else {
			req.Command = "resume-connection"
		}
	case "/questions":
		if len(parts) != 1 && len(parts) != 2 {
			return req, false
		}
		req.Command = "list-provider-questions"
		if len(parts) == 2 {
			req.ConnectionID = parts[1]
		}
	case "/question-answer":
		if len(parts) != 6 {
			return req, false
		}
		version, err := strconv.ParseInt(parts[3], 10, 64)
		if err != nil || (parts[4] != "allow" && parts[4] != "decline") {
			return req, false
		}
		req.Command = "settle-provider-question"
		req.QuestionID = parts[1]
		req.ProviderRequestID = parts[2]
		req.ProviderRequestVersion = version
		req.QuestionOperation = parts[4]
		req.Choice = parts[5]
		req.SettledBy = "tui"
	default:
		return req, false
	}
	return req, req.Command != ""
}
