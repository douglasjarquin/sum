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
