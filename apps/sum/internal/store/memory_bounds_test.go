package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestApprovedMemoryProposalsStayWithinToolBounds(t *testing.T) {
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	content := strings.Repeat("Build passed.\n", 4681)
	if len(content) > 64*1024 {
		t.Fatal("fixture exceeds the Memory limit")
	}
	if _, err = s.ProposeMemory(context.Background(), "work", "memory-1", "build-notes", content, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ProposeMemory(context.Background(), "work", "memory-2", "build-notes", content+"extra text", 0); err == nil {
		t.Fatal("oversized Memory proposal accepted")
	}
	sent, err := s.Send(context.Background(), "work", "send-1", "Remember build notes")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(context.Background(), sent.AttemptID, "turn-1"); err != nil {
		t.Fatal(err)
	}
	receipt, err := s.ProposeMemoryTool(context.Background(), "work", sent.AttemptID, "call-1", "build-notes", content, 0)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(map[string]string{"type": "tool_result", "callId": "call-1", "text": receipt.Outcome})
	if err != nil || len(receipt.Outcome) <= 64*1024 || len(envelope) > 1024*1024 {
		t.Fatalf("receipt size %d, envelope size %d: %v", len(receipt.Outcome), len(envelope), err)
	}
}
