package host

import (
	"context"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedDecisionResyncAndRepeatedAnswer(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "sum-host-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { h.Close(); <-done }()
	ctx := context.Background()
	socket := filepath.Join(dir, "host.sock")
	proposed, err := protocol.Call(ctx, socket, protocol.Request{Command: "propose-memory", Space: "work", RequestID: "proposal-1", Name: "preferences", Text: "Prefer concise summaries"})
	if err != nil {
		t.Fatal(err)
	}
	if proposed.Decision == nil {
		t.Fatal("missing decision")
	}
	d := proposed.Decision
	snap, err := protocol.Call(ctx, socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Snapshot == nil || len(snap.Snapshot.Decisions) != 1 || snap.Snapshot.Sequence != 1 {
		t.Fatalf("pending snapshot: %+v", snap)
	}
	answer := protocol.Request{Command: "accept-memory", Space: "work", DecisionID: d.ID, DecisionRevision: d.Revision, TargetRevision: d.TargetRevision}
	if _, err = protocol.Call(ctx, socket, answer); err != nil {
		t.Fatal(err)
	}
	if _, err = protocol.Call(ctx, socket, answer); err == nil {
		t.Fatal("repeated decision accepted")
	}
	snap, err = protocol.Call(ctx, socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Snapshot == nil || len(snap.Snapshot.Decisions) != 0 || len(snap.Snapshot.Memory) != 1 || snap.Snapshot.Memory[0].Content != "Prefer concise summaries" || snap.Snapshot.Sequence != 2 {
		t.Fatalf("accepted snapshot: %+v", snap)
	}
}
