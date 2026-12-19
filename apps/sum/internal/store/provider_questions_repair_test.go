package store

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"testing"
	"time"
)

func TestProviderQuestionDeclineNeverRecordsAllowChoice(t *testing.T) {
	ctx := t.Context()
	s := openConnectionStore(t)
	connection, err := s.RegisterConnection(ctx, notionSpec("http://127.0.0.1"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	question, created, err := s.RaiseProviderQuestion(ctx, ProviderQuestionInput{ConnectionID: connection.ConnectionID, ProviderRequestID: "sole-allow", ProviderRequestVersion: 1, ProviderAction: "notion.confirm_write", Target: jsontext.Value(`{"page_id":"page-1"}`), Choices: []string{"allow"}, PriorCompletedStepReceipts: jsontext.Value(`[]`)}, time.Now().UnixMilli())
	if err != nil || !created {
		t.Fatalf("raise provider question: %+v created=%t err=%v", question, created, err)
	}
	if _, _, err = s.BeginQuestionSettlement(ctx, question.QuestionID, question.ProviderRequestID, question.ProviderRequestVersion, "decline", "allow", "owner", "decline-allow", "remote-1", time.Now().UnixMilli()); err == nil {
		t.Fatal("decline settlement reused the allow choice")
	}
	settled, err := settleQuestionThroughConfirmation(t, s, question, "decline", "decline", "decline-honest")
	if err != nil {
		t.Fatal(err)
	}
	if settled.State != "declined" || settled.SettledChoice != "decline" {
		t.Fatalf("honest decline was not persisted: %+v", settled)
	}
}

func TestProviderQuestionSyntheticDeclineDoesNotReplaceCustomChoices(t *testing.T) {
	ctx := t.Context()
	s := openConnectionStore(t)
	connection, err := s.RegisterConnection(ctx, notionSpec("http://127.0.0.1"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	question, created, err := s.RaiseProviderQuestion(ctx, ProviderQuestionInput{ConnectionID: connection.ConnectionID, ProviderRequestID: "custom-choices", ProviderRequestVersion: 1, ProviderAction: "notion.confirm_write", Target: jsontext.Value(`{"page_id":"page-1"}`), Choices: []string{"once", "always"}, PriorCompletedStepReceipts: jsontext.Value(`[]`)}, time.Now().UnixMilli())
	if err != nil || !created {
		t.Fatalf("raise custom-choice question: %+v created=%t err=%v", question, created, err)
	}
	if _, _, err = s.BeginQuestionSettlement(ctx, question.QuestionID, question.ProviderRequestID, question.ProviderRequestVersion, "decline", "decline", "owner", "synthetic-custom", "remote-2", time.Now().UnixMilli()); err == nil || !strings.Contains(err.Error(), "exact choices") {
		t.Fatalf("synthetic decline replaced custom provider choices: %v", err)
	}
	settled, err := settleQuestionThroughConfirmation(t, s, question, "decline", "always", "decline-custom")
	if err != nil {
		t.Fatal(err)
	}
	if settled.State != "declined" || settled.SettledChoice != "always" {
		t.Fatalf("exact custom decline choice did not persist: %+v", settled)
	}
}

// settleQuestionThroughConfirmation drives the store-level settlement state
// machine the way the gateway does after a verified provider confirmation:
// the exact decision is journaled first, then the provider confirmation
// receipt and continuation token finish the remote settlement.
func settleQuestionThroughConfirmation(t *testing.T, s *Store, question ProviderQuestion, operation, choice, key string) (ProviderQuestion, error) {
	t.Helper()
	now := time.Now().UnixMilli()
	remoteKey := "remote-" + key
	begun, drive, err := s.BeginQuestionSettlement(ctx2(t), question.QuestionID, question.ProviderRequestID, question.ProviderRequestVersion, operation, choice, "owner", key, remoteKey, now)
	if err != nil {
		return begun, err
	}
	if drive != SettlementTransmit {
		return begun, nil
	}
	return s.ConfirmQuestionSettlement(ctx2(t), question.QuestionID, remoteKey, jsontext.Value(`{"settled":true}`), "token-"+key, now+1)
}

func ctx2(t *testing.T) context.Context {
	t.Helper()
	return t.Context()
}
