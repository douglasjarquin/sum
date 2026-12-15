package tui

import (
	"encoding/json/jsontext"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestActionReconcileCommandParsing(t *testing.T) {
	req, ok := connectionRequest("/action-reconcile ac_test", "request-1")
	if !ok || req.Command != "reconcile-action" || req.ActionCallID != "ac_test" {
		t.Fatalf("action reconcile request=%+v ok=%v", req, ok)
	}
	if _, ok = connectionRequest("/action-reconcile", "request-2"); ok {
		t.Fatal("missing action call parsed")
	}
}

func TestConnectionCommandsParseExactProviderQuestionSettlement(t *testing.T) {
	connections, ok := connectionRequest("/connections", "req-1")
	if !ok || connections.Command != "list-connections" {
		t.Fatalf("connections parse: %+v %v", connections, ok)
	}
	pause, ok := connectionRequest("/connection-pause cn_test", "req-2")
	if !ok || pause.Command != "pause-connection" || pause.ConnectionID != "cn_test" {
		t.Fatalf("pause parse: %+v %v", pause, ok)
	}
	questions, ok := connectionRequest("/questions cn_test", "req-3")
	if !ok || questions.Command != "list-provider-questions" || questions.ConnectionID != "cn_test" {
		t.Fatalf("questions parse: %+v %v", questions, ok)
	}
	answer, ok := connectionRequest("/question-answer pq_test provider-request 7 allow exact-choice", "req-4")
	if !ok || answer.Command != "settle-provider-question" || answer.QuestionID != "pq_test" || answer.ProviderRequestID != "provider-request" || answer.ProviderRequestVersion != 7 || answer.QuestionOperation != "allow" || answer.Choice != "exact-choice" || answer.SettledBy != "tui" {
		t.Fatalf("answer parse: %+v %v", answer, ok)
	}
	quotedAnswer, ok := connectionRequest(`/question-answer pq_test provider-request 7 decline "decline for this document"`, "req-5")
	if !ok || quotedAnswer.Choice != "decline for this document" {
		t.Fatalf("quoted exact choice parse: %+v %v", quotedAnswer, ok)
	}
	for _, malformed := range []string{"/question-answer pq provider-request nope allow choice", "/question-answer pq provider-request 7 retry choice", "/connection-pause"} {
		if req, parsed := connectionRequest(malformed, "req-bad"); parsed || req.Command != "" {
			t.Fatalf("malformed command parsed: %q %+v", malformed, req)
		}
	}
}

func TestConnectionSnapshotAndQuestionRenderWithoutReceiptLoss(t *testing.T) {
	m := model{width: 100, height: 40}
	question := store.ProviderQuestion{QuestionID: "pq_1", ConnectionID: "cn_1", State: "pending", ProviderAction: "notion.confirm_write", Target: jsontext.Value(`{"page_id":"page-1"}`), Choices: []string{"allow", "decline"}, PriorCompletedStepReceipts: jsontext.Value(`[{"step":"write","state":"confirmed"}]`), ContinuationRef: "continuation-1", CreatedAt: time.Now().UnixMilli()}
	next, _ := m.Update(response{command: "snapshot", value: protocol.Response{Snapshot: &store.Snapshot{Sequence: 1, Connections: []store.Connection{{ConnectionID: "cn_1", Provider: "notion", Status: "active", AccountLabel: "Research"}}, ProviderQuestions: []store.ProviderQuestion{question}}}})
	m = next.(model)
	rendered := m.View().Content
	for _, want := range []string{"Connection cn_1 · notion · active · Research", "Provider question pq_1 · pending · notion.confirm_write", "choices allow,decline", `Target {"page_id":"page-1"}`, `Prior completed steps [{"step":"write","state":"confirmed"}]`, "Continuation continuation-1"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered connections missing %q:\n%s", want, rendered)
		}
	}
	settled := question
	settled.State = "allowed"
	settled.SettledChoice = "allow"
	next, _ = m.Update(response{command: "settle-provider-question", value: protocol.Response{ProviderQuestion: &settled}})
	m = next.(model)
	if len(m.questions) != 1 || m.questions[0].State != "allowed" || !strings.Contains(m.View().Content, "Provider question pq_1 · allowed") {
		t.Fatalf("settled projection: %+v\n%s", m.questions, m.View().Content)
	}
}

func TestProviderQuestionProjectionKeepsNewerSettlementAndEpochDistinctRows(t *testing.T) {
	m := model{width: 100, height: 40}
	pendingOldEpoch := store.ProviderQuestion{QuestionID: "pq_old", ConnectionID: "cn_1", AccountEpoch: "ae_old", State: "pending", ProviderRequestID: "provider-request", ProviderRequestVersion: 2, ProviderAction: "notion.confirm_write", Choices: []string{"allow", "decline"}, Target: jsontext.Value(`{}`), UpdatedAt: 10}
	pendingNewEpoch := pendingOldEpoch
	pendingNewEpoch.QuestionID = "pq_new"
	pendingNewEpoch.AccountEpoch = "ae_new"
	next, _ := m.Update(response{command: "snapshot", value: protocol.Response{Snapshot: &store.Snapshot{Sequence: 1, ProviderQuestions: []store.ProviderQuestion{pendingOldEpoch, pendingNewEpoch, pendingNewEpoch}}}})
	m = next.(model)
	if len(m.questions) != 2 {
		t.Fatalf("projection duplicated exact question identity: %+v", m.questions)
	}
	settledNew := pendingNewEpoch
	settledNew.State = "allowed"
	settledNew.SettledChoice = "allow"
	settledNew.UpdatedAt = 11
	next, _ = m.Update(response{command: "settle-provider-question", value: protocol.Response{ProviderQuestion: &settledNew}})
	m = next.(model)
	staleSnapshot := &store.Snapshot{Sequence: 2, ProviderQuestions: []store.ProviderQuestion{pendingOldEpoch, pendingNewEpoch}}
	next, _ = m.Update(response{command: "snapshot", value: protocol.Response{Snapshot: staleSnapshot}})
	m = next.(model)
	if len(m.questions) != 2 {
		t.Fatalf("projection lost epoch-distinct questions: %+v", m.questions)
	}
	states := map[string]string{}
	for _, question := range m.questions {
		states[question.QuestionID] = question.State
	}
	if states["pq_old"] != "pending" || states["pq_new"] != "allowed" {
		t.Fatalf("stale snapshot regressed or merged distinct epochs: %+v", states)
	}
}

func TestRenderedProviderQuestionContainsExactAnswerCommandIdentity(t *testing.T) {
	m := model{width: 140, height: 40}
	question := store.ProviderQuestion{QuestionID: "pq_render", ConnectionID: "cn_1", AccountEpoch: "ae_1", State: "pending", ProviderRequestID: "provider-request-render", ProviderRequestVersion: 9, ProviderAction: "notion.confirm_write", Choices: []string{"allow", "decline"}, Target: jsontext.Value(`{}`), ExpiresAt: 1735689600000}
	next, _ := m.Update(response{command: "snapshot", value: protocol.Response{Snapshot: &store.Snapshot{Sequence: 1, ProviderQuestions: []store.ProviderQuestion{question}}}})
	m = next.(model)
	content := m.View().Content
	if !strings.Contains(content, "Provider request provider-request-render · version 9 · expires 2025-01-01T00:00:00Z UTC (1735689600000)") {
		t.Fatalf("provider request identity and expiry not rendered exactly:\n%s", content)
	}
	var command string
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "Answer command ") {
			command = strings.TrimPrefix(line, "Answer command ")
		}
	}
	if command == "" {
		t.Fatalf("rendered output has no answer command:\n%s", content)
	}
	parsed, ok := connectionRequest(command, "rendered-command")
	if !ok || parsed.Command != "settle-provider-question" || parsed.QuestionID != question.QuestionID || parsed.ProviderRequestID != question.ProviderRequestID || parsed.ProviderRequestVersion != question.ProviderRequestVersion || parsed.QuestionOperation != "allow" || parsed.Choice != "allow" {
		t.Fatalf("answer command derived from render did not parse cleanly: %+v %v command=%q", parsed, ok, command)
	}
}
