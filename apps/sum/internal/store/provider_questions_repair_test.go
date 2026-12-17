package store

import (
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
	if _, err = s.SettleProviderQuestion(ctx, question.QuestionID, question.ProviderRequestID, question.ProviderRequestVersion, "decline", "allow", "owner", "decline-allow", time.Now().UnixMilli()); err == nil {
		t.Fatal("decline settlement reused the allow choice")
	}
	settled, err := s.SettleProviderQuestion(ctx, question.QuestionID, question.ProviderRequestID, question.ProviderRequestVersion, "decline", "decline", "owner", "decline-honest", time.Now().UnixMilli())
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
	if _, err = s.SettleProviderQuestion(ctx, question.QuestionID, question.ProviderRequestID, question.ProviderRequestVersion, "decline", "decline", "owner", "synthetic-custom", time.Now().UnixMilli()); err == nil || !strings.Contains(err.Error(), "exact choices") {
		t.Fatalf("synthetic decline replaced custom provider choices: %v", err)
	}
	settled, err := s.SettleProviderQuestion(ctx, question.QuestionID, question.ProviderRequestID, question.ProviderRequestVersion, "decline", "always", "owner", "decline-custom", time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if settled.State != "declined" || settled.SettledChoice != "always" {
		t.Fatalf("exact custom decline choice did not persist: %+v", settled)
	}
}
