package redact_test

import (
	"encoding/json"
	"encoding/json/jsontext"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/redact"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestValueRecursivelyRedactsProviderQuestionPointer(t *testing.T) {
	question := store.ProviderQuestion{QuestionID: "pq_redact", SettlementReceipt: jsontext.Value(`{"receipt_token":"test-only-proof","nested":{"continuation_token":"test-only-continuation"}}`)}
	body, err := json.Marshal(redact.Value(&question))
	if err != nil {
		t.Fatal(err)
	}
	output := string(body)
	if strings.Contains(output, "test-only-proof") || strings.Contains(output, "test-only-continuation") {
		t.Fatalf("provider question pointer redaction leaked proof material: %s", output)
	}
	if !strings.Contains(output, "[redacted]") {
		t.Fatalf("provider question pointer was skipped instead of recursively redacted: %s", output)
	}
}

func TestValueRecursivelyRedactsNestedStructPointers(t *testing.T) {
	type inner struct {
		Token string `json:"receipt_token"`
	}
	type outer struct {
		Inner *inner `json:"inner"`
	}
	value := &outer{Inner: &inner{Token: "test-only-nested-proof"}}
	body, err := json.Marshal(redact.Value(value))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "test-only-nested-proof") || !strings.Contains(string(body), "[redacted]") {
		t.Fatalf("nested struct pointer redaction: %s", body)
	}
}

func TestValueRedactsLegacySettlementReceiptTokenKeys(t *testing.T) {
	type legacyQuestionShape struct {
		SettlementReceiptToken string `json:"settlement_receipt_token"`
	}
	value := &legacyQuestionShape{SettlementReceiptToken: "test-only-legacy-proof"}
	body, err := json.Marshal(redact.Value(value))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "test-only-legacy-proof") || !strings.Contains(string(body), "settlement_receipt_token") || !strings.Contains(string(body), "[redacted]") {
		t.Fatalf("legacy settlement receipt key redaction: %s", body)
	}
	if got := redact.String(`{"settlement_receipt_token":"test-only-legacy-proof"}`); strings.Contains(got, "test-only-legacy-proof") {
		t.Fatalf("serialized legacy settlement receipt key was not redacted: %s", got)
	}
}

func TestValueRedactsScalarPointersAndPrefixedCredentialKeys(t *testing.T) {
	secret := "receipt_token=test-only-scalar-proof"
	body, err := json.Marshal(redact.Value(&secret))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "test-only-scalar-proof") {
		t.Fatalf("scalar pointer redaction leaked proof material: %s", body)
	}
	structured := redact.Value(map[string]any{"oauth_access_token": "test-only-prefixed-proof"}).(map[string]any)
	if structured["oauth_access_token"] != "[redacted]" {
		t.Fatalf("prefixed credential key was not redacted: %+v", structured)
	}
	if got := redact.String(`{"oauth_access_token":"test-only-prefixed-proof"}`); strings.Contains(got, "test-only-prefixed-proof") {
		t.Fatalf("serialized prefixed credential key was not redacted: %s", got)
	}
	if got := redact.String(`unicode=pi`); got != `unicode=pi` {
		t.Fatalf("non-credential suffix text was over-redacted: %s", got)
	}
}
