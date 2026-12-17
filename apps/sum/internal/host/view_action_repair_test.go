package host

import (
	"context"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func TestInvokeViewActionAnswersMemoryDecision(t *testing.T) {
	_, socket := startDomainTestHost(t)
	ctx := context.Background()
	proposed, err := protocol.Call(ctx, socket, protocol.Request{Command: "propose-memory", Space: "work", RequestID: "memory-proposal", Name: "preferences", Text: "Prefer concise summaries"})
	if err != nil || proposed.Decision == nil {
		t.Fatalf("propose memory: %+v err=%v", proposed, err)
	}
	spec := []byte(`{"name":"decisions","sections":[{"source":"decisions","columns":["id","type","state"],"limit":10}],"actions":["answer_decision"]}`)
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "save-custom-view", Space: "work", RequestID: "save-decision-view", Name: "decisions", ViewSpec: spec}); err != nil {
		t.Fatal(err)
	}
	decision := proposed.Decision
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "invoke-view-action", Space: "work", RequestID: "answer-memory-decision", Name: "decisions", Operation: "answer_decision", DecisionID: decision.ID, DecisionRevision: decision.Revision, TargetRevision: decision.TargetRevision, Text: "accept"}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := protocol.Call(ctx, socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Snapshot == nil || len(snapshot.Snapshot.Memory) != 1 || snapshot.Snapshot.Memory[0].Content != "Prefer concise summaries" || len(snapshot.Snapshot.Decisions) != 0 {
		t.Fatalf("memory decision was not settled through the view action: %+v", snapshot.Snapshot)
	}
}

func TestInvokeViewActionAnswersTaskDecision(t *testing.T) {
	h, socket := startDomainTestHost(t)
	ctx := context.Background()
	created, err := protocol.Call(ctx, socket, protocol.Request{Command: "create-task", Space: "work", RequestID: "decision-task", Text: "On call", Policy: "on-request"})
	if err != nil || created.Task == nil {
		t.Fatalf("create task: %+v err=%v", created, err)
	}
	updated, err := h.store.OpenDecision(ctx, "work", created.Task.ID, 1000, "continue?")
	if err != nil || len(updated.Decisions) != 1 {
		t.Fatalf("open decision: %+v decisions=%+v err=%v", updated, updated.Decisions, err)
	}
	spec := []byte(`{"name":"decisions","sections":[{"source":"decisions","columns":["id","type","state"],"limit":10}],"actions":["answer_decision"]}`)
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "save-custom-view", Space: "work", RequestID: "save-task-decision-view", Name: "decisions", ViewSpec: spec}); err != nil {
		t.Fatal(err)
	}
	decision := updated.Decisions[0]
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "invoke-view-action", Space: "work", RequestID: "answer-task-decision", Name: "decisions", Operation: "answer_decision", TaskID: created.Task.ID, DecisionID: decision.ID, DecisionRevision: decision.Revision, Text: "yes, continue"}); err != nil {
		t.Fatal(err)
	}
	inspected, err := protocol.Call(ctx, socket, protocol.Request{Command: "inspect-task", Space: "work", TaskID: created.Task.ID})
	if err != nil || inspected.Task == nil || len(inspected.Task.Decisions) != 1 || inspected.Task.Decisions[0].State != "settled" || inspected.Task.Decisions[0].Answer != "yes, continue" {
		t.Fatalf("task decision was not settled through the view action: %+v err=%v", inspected.Task, err)
	}
}
