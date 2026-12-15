package tui

import (
	"strconv"
	"strings"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func providerQuestionIdentity(question store.ProviderQuestion) string {
	return question.ConnectionID + "\x00" + question.AccountEpoch + "\x00" + question.ProviderRequestID + "\x00" + strconv.FormatInt(question.ProviderRequestVersion, 10)
}

func providerQuestionPreferred(candidate, current store.ProviderQuestion) bool {
	if candidate.QuestionID == current.QuestionID && candidate.UpdatedAt == current.UpdatedAt && candidate.State == current.State {
		return false
	}
	if current.State == "pending" && candidate.State != "pending" {
		return true
	}
	if current.State != "pending" && candidate.State == "pending" {
		return false
	}
	if candidate.UpdatedAt != current.UpdatedAt {
		return candidate.UpdatedAt > current.UpdatedAt
	}
	return candidate.QuestionID > current.QuestionID
}

func sameProviderQuestion(left, right store.ProviderQuestion) bool {
	return left.QuestionID == right.QuestionID || providerQuestionIdentity(left) == providerQuestionIdentity(right)
}

func projectAuthoritativeQuestions(current, incoming []store.ProviderQuestion) []store.ProviderQuestion {
	projected := make([]store.ProviderQuestion, 0, len(incoming))
	for _, question := range incoming {
		duplicate := -1
		for index, existing := range projected {
			if sameProviderQuestion(existing, question) {
				duplicate = index
				break
			}
		}
		if duplicate >= 0 {
			if providerQuestionPreferred(question, projected[duplicate]) {
				projected[duplicate] = question
			}
			continue
		}
		for _, prior := range current {
			if sameProviderQuestion(prior, question) && providerQuestionPreferred(prior, question) {
				question = prior
				break
			}
		}
		projected = append(projected, question)
	}
	return projected
}

func upsertProviderQuestion(questions []store.ProviderQuestion, question store.ProviderQuestion) []store.ProviderQuestion {
	updated := make([]store.ProviderQuestion, 0, len(questions)+1)
	inserted := false
	for _, existing := range questions {
		if sameProviderQuestion(existing, question) {
			if !inserted {
				if providerQuestionPreferred(question, existing) {
					updated = append(updated, question)
				} else {
					updated = append(updated, existing)
				}
				inserted = true
			}
			continue
		}
		updated = append(updated, existing)
	}
	if !inserted {
		updated = append(updated, question)
	}
	return updated
}

func connectionUsage() string {
	return "/connections · /connection-pause CONNECTION · /connection-resume CONNECTION · /questions [CONNECTION] · /question-answer QUESTION PROVIDER_REQUEST VERSION allow|decline CHOICE · /action-reconcile ACTION_CALL"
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
	case "/action-reconcile":
		if len(parts) != 2 {
			return req, false
		}
		req.Command = "reconcile-action"
		req.ActionCallID = parts[1]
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
