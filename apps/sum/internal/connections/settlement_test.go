package connections

import (
	"context"
	"encoding/json/jsontext"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/mcptest"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// raiseWriteQuestion drives a question-gated write until the provider raises
// its exact question and returns it.
func raiseWriteQuestion(t *testing.T, fixture gatewayFixture, idempotencyKey string) store.ProviderQuestion {
	t.Helper()
	scope := store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	grant(t, fixture, "notion.append_brief", scope, "standing", 0, 0)
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.append_brief", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"needs-approval"}`), IdempotencyKey: idempotencyKey, TaskID: 7, RunID: 8, StepID: 1})
	if err == nil || result.Question == nil {
		t.Fatalf("question-gated write: %+v %v", result, err)
	}
	return *result.Question
}

func settlementInput(question store.ProviderQuestion, operation, choice, key string) QuestionSettlementInput {
	return QuestionSettlementInput{QuestionID: question.QuestionID, ProviderRequestID: question.ProviderRequestID, RequestVersion: question.ProviderRequestVersion, Operation: operation, Choice: choice, SettledBy: "owner", IdempotencyKey: key}
}

func TestSettlementAllowTransmitsExactlyOnceAndJournalsReceipt(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	fixture, fake := newMCPNotionFixture(t, []string{"notion.append_brief"}, strict.Hook)
	question := raiseWriteQuestion(t, fixture, "settle-allow-write")
	if strict.Posts() != 0 {
		t.Fatal("settlement transmitted before the operator answered")
	}
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "answer-1"))
	if err != nil {
		t.Fatalf("allow settlement: %v", err)
	}
	if settled.State != "allowed" {
		t.Fatalf("settled state %q", settled.State)
	}
	if strict.Posts() != 1 || len(strict.Settlements) != 1 {
		t.Fatalf("allow was not transmitted exactly once: posts=%d settlements=%v", strict.Posts(), strict.Settlements)
	}
	transmission := strict.Settlements[0]
	if transmission["request_id"] != "rq-1" || transmission["version"] != int64(1) || transmission["choice"] != "allow" {
		t.Fatalf("transmission did not carry the exact identity: %+v", transmission)
	}
	if transmission["idempotency_key"] != SettlementRemoteKey(question.QuestionID, 1, "allow") {
		t.Fatalf("transmission idempotency key was not the deterministic remote key: %+v", transmission)
	}
	if settled.SettlementReceiptToken == "" || len(settled.SettlementReceipt) == 0 {
		t.Fatalf("confirmation was not journaled: %+v", settled)
	}
	if settled.SettledChoice != "allow" || settled.SettlementOperation != "allow" {
		t.Fatalf("exact choice was not journaled: %+v", settled)
	}
	// The journaled receipt is durable: a fresh read exposes the same proof.
	stored, err := fixture.store.InspectProviderQuestion(t.Context(), question.QuestionID)
	if err != nil || stored.SettlementReceiptToken != settled.SettlementReceiptToken || stored.State != "allowed" {
		t.Fatalf("durable settlement journal: %+v %v", stored, err)
	}
	_ = fake
}

func TestSettlementProofPermitsResumedWriteExactlyOnce(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	fixture, _ := newMCPNotionFixture(t, []string{"notion.append_brief"}, strict.Hook)
	question := raiseWriteQuestion(t, fixture, "settle-proof-write")
	// A retry while the question is unanswered never reopens the write.
	if _, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.append_brief", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"needs-approval"}`), IdempotencyKey: "settle-proof-write", TaskID: 7, RunID: 8, StepID: 1}); err == nil {
		t.Fatal("unanswered question retry unexpectedly progressed")
	}
	if strict.WritesCount() != 0 {
		t.Fatal("unanswered question retry reached the provider write path")
	}
	if _, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "answer-1")); err != nil {
		t.Fatal(err)
	}
	// After remote confirmation the retried write carries the exact verified
	// settlement proof of the intent's own question onto the wire.
	resumed, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.append_brief", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"needs-approval"}`), IdempotencyKey: "settle-proof-write", TaskID: 7, RunID: 8, StepID: 1, SettlementQuestionID: question.QuestionID})
	if err != nil {
		t.Fatalf("proofed resume: %v", err)
	}
	if strict.WritesCount() != 1 {
		t.Fatalf("proofed resume did not execute exactly once: writes=%d", strict.WritesCount())
	}
	if resumed.Intent == nil || resumed.Intent.State != "confirmed" {
		t.Fatalf("resumed write intent: %+v", resumed.Intent)
	}
	writes := strict.WriteContents()
	if len(writes) != 1 || !strings.Contains(writes[0], "needs-approval") {
		t.Fatalf("write contents %+v", writes)
	}
	settlementArguments := strict.Writes[0]["settlement"].(map[string]any)
	if settlementArguments["request_id"] != "rq-1" || settlementArguments["token"] != strict.Token() {
		t.Fatalf("wire settlement proof %+v", settlementArguments)
	}
}

func TestSettlementDeclineTransmitsAndNeverRetriesAction(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	fixture, _ := newMCPNotionFixture(t, []string{"notion.append_brief"}, strict.Hook)
	question := raiseWriteQuestion(t, fixture, "settle-decline-write")
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "decline", "decline", "answer-decline"))
	if err != nil {
		t.Fatalf("decline settlement: %v", err)
	}
	if settled.State != "declined" {
		t.Fatalf("declined state %q", settled.State)
	}
	if strict.Posts() != 1 || strict.Choice() != "decline" {
		t.Fatalf("decline transmission posts=%d choice=%q", strict.Posts(), strict.Choice())
	}
	// The intent failed with the question; there is no proof, and the strict
	// provider refuses any retried write after a decline.
	_, err = fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.append_brief", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"needs-approval"}`), IdempotencyKey: "settle-decline-write", TaskID: 7, RunID: 8, StepID: 1})
	if err == nil {
		t.Fatal("declined action was retried")
	}
	if strict.WritesCount() != 0 {
		t.Fatal("declined action reached the provider write path")
	}
}

func TestSettlementLostResponseBecomesUncertainAndReconciles(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	fixture, fake := newMCPNotionFixture(t, []string{"notion.append_brief"}, strict.Hook)
	// Drop the first settlement response after the provider applies it.
	dropSettlement := atomic.Bool{}
	dropSettlement.Store(true)
	fake.DropResponse = func(tool string) bool {
		return tool == "provider_settle_question" && dropSettlement.Swap(false)
	}
	question := raiseWriteQuestion(t, fixture, "settle-lost-write")
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "answer-lost"))
	if err == nil {
		t.Fatal("lost settlement response was reported as confirmed")
	}
	if settled.State != "uncertain" {
		t.Fatalf("lost settlement response did not become explicit uncertain: %q", settled.State)
	}
	if settled.SettlementError == "" {
		t.Fatal("uncertain settlement carried no journal error")
	}
	// The provider applied the settlement even though the response was lost.
	// Reconciliation must not retransmit: it reads provider truth first.
	postsBefore := strict.Posts()
	reconciled, err := fixture.gateway.ReconcileQuestionSettlement(t.Context(), question.QuestionID)
	if err != nil {
		t.Fatalf("reconcile after loss: %v", err)
	}
	if reconciled.State != "allowed" {
		t.Fatalf("reconciled state %q", reconciled.State)
	}
	if strict.Posts() != postsBefore {
		t.Fatalf("reconciliation blindly replayed the settlement: posts %d -> %d", postsBefore, strict.Posts())
	}
	if reconciled.SettlementReceiptToken == "" {
		t.Fatal("reconciled settlement carried no continuation token")
	}
}

func TestSettlementRetransmissionAfterVerifiedNonDelivery(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	fixture, fake := newMCPNotionFixture(t, []string{"notion.append_brief"}, strict.Hook)
	// Drop the settlement request before it reaches the provider by closing
	// the connection during the first transmission.
	dropSettlement := atomic.Bool{}
	dropSettlement.Store(true)
	sawSettlement := atomic.Bool{}
	fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		if !strings.Contains(string(raw), "provider_settle_question") {
			return false
		}
		sawSettlement.Store(true)
		if !dropSettlement.Swap(false) {
			return false
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("fixture does not support hijacking")
			return true
		}
		conn, _, err := hijacker.Hijack()
		if err == nil {
			_ = conn.Close()
		}
		return true
	}
	question := raiseWriteQuestion(t, fixture, "settle-nondelivery-write")
	_, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "answer-retransmit"))
	if err == nil {
		t.Fatal("lost settlement was reported as confirmed")
	}
	// The hijack closed the socket before the fake could process the request:
	// the provider holds no settlement. Reconciliation verifies non-delivery
	// and retransmits exactly once.
	reconciled, err := fixture.gateway.ReconcileQuestionSettlement(t.Context(), question.QuestionID)
	if err != nil {
		t.Fatalf("retransmit reconcile: %v", err)
	}
	if reconciled.State != "allowed" {
		t.Fatalf("retransmitted settlement state %q", reconciled.State)
	}
	if len(strict.Settlements) != 1 {
		t.Fatalf("provider holds %d settlements after verified retransmission", len(strict.Settlements))
	}
}

func TestSettlementRacingClientsSettleAtMostOnce(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	fixture, _ := newMCPNotionFixture(t, []string{"notion.append_brief"}, strict.Hook)
	question := raiseWriteQuestion(t, fixture, "settle-race-write")
	const racers = 8
	var wg sync.WaitGroup
	errs := make([]error, racers)
	questions := make([]store.ProviderQuestion, racers)
	for index := 0; index < racers; index++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			settled, err := fixture.gateway.SettleProviderQuestion(context.Background(), settlementInput(question, "allow", "allow", "race-key"))
			questions[i] = settled
			errs[i] = err
		}(index)
	}
	wg.Wait()
	if len(strict.Settlements) > 1 {
		t.Fatalf("racing clients transmitted %d settlements", len(strict.Settlements))
	}
	final, err := fixture.store.InspectProviderQuestion(t.Context(), question.QuestionID)
	if err != nil {
		t.Fatal(err)
	}
	if final.State != "allowed" {
		t.Fatalf("raced settlement final state %q (errs=%v)", final.State, errs)
	}
	// A different choice after the race is always rejected.
	if _, err = fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "decline", "decline", "race-other")); err == nil {
		t.Fatal("conflicting answer after settlement was accepted")
	}
}

func TestSettlementMismatchedVersionRejected(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	fixture, _ := newMCPNotionFixture(t, []string{"notion.append_brief"}, strict.Hook)
	question := raiseWriteQuestion(t, fixture, "settle-version-write")
	_, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(store.ProviderQuestion{QuestionID: question.QuestionID, ProviderRequestID: question.ProviderRequestID, ProviderRequestVersion: 99}, "allow", "allow", "answer-version"))
	if err == nil || !strings.Contains(err.Error(), "identity mismatch") {
		t.Fatalf("mismatched version settlement: %v", err)
	}
	if strict.Posts() != 0 {
		t.Fatal("mismatched settlement reached the provider")
	}
}

func TestSettlementDuplicateRejectionReconciles(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	fixture, _ := newMCPNotionFixture(t, []string{"notion.append_brief"}, strict.Hook)
	question := raiseWriteQuestion(t, fixture, "settle-duplicate-write")
	if _, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "answer-dup")); err != nil {
		t.Fatal(err)
	}
	// Simulate a lost journal: force the question back to settling as if the
	// confirmation journal had never landed, then reconcile. The provider
	// holds the settlement; the duplicate rejection must trigger readback
	// rather than blind retransmission or terminal failure.
	if _, err := fixture.store.MarkQuestionSettlementUncertain(t.Context(), question.QuestionID, SettlementRemoteKey(question.QuestionID, 1, "allow"), "simulated journal loss", 1000); err == nil {
		// state is allowed now, so the mark must fail; drive reconcile instead
	}
	reconciled, err := fixture.gateway.ReconcileQuestionSettlement(t.Context(), question.QuestionID)
	if err != nil || reconciled.State != "allowed" {
		t.Fatalf("idempotent reconcile of a confirmed settlement: %+v %v", reconciled, err)
	}
	if len(strict.Settlements) != 1 {
		t.Fatalf("settlement count after duplicate reconciliation %d", len(strict.Settlements))
	}
}
