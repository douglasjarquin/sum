package host

import (
	"context"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestInvokeViewActionAnswersMemoryDecision(t *testing.T) {
	t.Parallel()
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
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "invoke-view-action", Space: "work", RequestID: "answer-memory-decision", Name: "decisions", Operation: "answer_decision", Kind: "memory", DecisionID: decision.ID, DecisionRevision: decision.Revision, TargetRevision: decision.TargetRevision, Text: "accept"}); err != nil {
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
	t.Parallel()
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
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "invoke-view-action", Space: "work", RequestID: "answer-task-decision", Name: "decisions", Operation: "answer_decision", Kind: "task", TaskID: created.Task.ID, DecisionID: decision.ID, DecisionRevision: decision.Revision, Text: "yes, continue"}); err != nil {
		t.Fatal(err)
	}
	inspected, err := protocol.Call(ctx, socket, protocol.Request{Command: "inspect-task", Space: "work", TaskID: created.Task.ID})
	if err != nil || inspected.Task == nil || len(inspected.Task.Decisions) != 1 || inspected.Task.Decisions[0].State != "settled" || inspected.Task.Decisions[0].Answer != "yes, continue" {
		t.Fatalf("task decision was not settled through the view action: %+v err=%v", inspected.Task, err)
	}
}

type answerDecisionCollisionFixture struct {
	socket         string
	taskID         int64
	memoryDecision store.Decision
	taskDecision   store.WorkDecision
}

func setupAnswerDecisionCollision(t *testing.T) answerDecisionCollisionFixture {
	t.Helper()
	h, socket := startDomainTestHost(t)
	ctx := context.Background()
	proposed, err := protocol.Call(ctx, socket, protocol.Request{Command: "propose-memory", Space: "work", RequestID: "collision-memory-proposal", Name: "preferences", Text: "Prefer concise summaries"})
	if err != nil || proposed.Decision == nil {
		t.Fatalf("propose memory: %+v err=%v", proposed, err)
	}
	created, err := protocol.Call(ctx, socket, protocol.Request{Command: "create-task", Space: "work", RequestID: "collision-decision-task", Text: "On call", Policy: "on-request"})
	if err != nil || created.Task == nil {
		t.Fatalf("create task: %+v err=%v", created, err)
	}
	updated, err := h.store.OpenDecision(ctx, "work", created.Task.ID, 1000, "continue?")
	if err != nil || len(updated.Decisions) != 1 {
		t.Fatalf("open decision: %+v decisions=%+v err=%v", updated, updated.Decisions, err)
	}
	fixture := answerDecisionCollisionFixture{socket: socket, taskID: created.Task.ID, memoryDecision: *proposed.Decision, taskDecision: updated.Decisions[0]}
	if fixture.memoryDecision.ID != fixture.taskDecision.ID || fixture.memoryDecision.ID == 0 || fixture.memoryDecision.Revision != fixture.taskDecision.Revision {
		t.Fatalf("fixture does not have colliding memory/task decision identities: memory=%+v task=%+v", fixture.memoryDecision, fixture.taskDecision)
	}
	spec := []byte(`{"name":"decisions","sections":[{"source":"decisions","columns":["id","type","state"],"limit":10}],"actions":["answer_decision"]}`)
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "save-custom-view", Space: "work", RequestID: "save-collision-decision-view", Name: "decisions", ViewSpec: spec}); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func requireAnswerDecisionCollisionState(t *testing.T, fixture answerDecisionCollisionFixture, memoryPending, memoryWritten bool, taskState, taskAnswer string) {
	t.Helper()
	ctx := context.Background()
	snapshot, err := protocol.Call(ctx, fixture.socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil || snapshot.Snapshot == nil {
		t.Fatalf("snapshot: %+v err=%v", snapshot, err)
	}
	if memoryPending {
		if len(snapshot.Snapshot.Decisions) != 1 || snapshot.Snapshot.Decisions[0].ID != fixture.memoryDecision.ID || snapshot.Snapshot.Decisions[0].State != "pending" {
			t.Fatalf("memory proposal is not still pending: %+v", snapshot.Snapshot.Decisions)
		}
	} else if len(snapshot.Snapshot.Decisions) != 0 {
		t.Fatalf("memory proposal is unexpectedly still pending: %+v", snapshot.Snapshot.Decisions)
	}
	if memoryWritten {
		if len(snapshot.Snapshot.Memory) != 1 || snapshot.Snapshot.Memory[0].Name != fixture.memoryDecision.Name || snapshot.Snapshot.Memory[0].Content != fixture.memoryDecision.Content {
			t.Fatalf("memory was not written exactly once: %+v", snapshot.Snapshot.Memory)
		}
	} else if len(snapshot.Snapshot.Memory) != 0 {
		t.Fatalf("memory was unexpectedly written: %+v", snapshot.Snapshot.Memory)
	}
	inspected, err := protocol.Call(ctx, fixture.socket, protocol.Request{Command: "inspect-task", Space: "work", TaskID: fixture.taskID})
	if err != nil || inspected.Task == nil || len(inspected.Task.Decisions) != 1 {
		t.Fatalf("inspect task decision: %+v err=%v", inspected.Task, err)
	}
	decision := inspected.Task.Decisions[0]
	if decision.ID != fixture.taskDecision.ID || decision.State != taskState || decision.Answer != taskAnswer {
		t.Fatalf("task decision state: %+v, want state=%q answer=%q", decision, taskState, taskAnswer)
	}
}

func TestInvokeViewActionAnswerDecisionFailsClosedWithoutExactKindAndIdentity(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                 string
		kind                 string
		useTask              bool
		omitDecisionID       bool
		omitDecisionRevision bool
		wantError            string
	}{
		{name: "missing kind without task", kind: "", useTask: false, wantError: "answer_decision requires explicit kind"},
		{name: "missing kind with task", kind: "", useTask: true, wantError: "answer_decision requires explicit kind"},
		{name: "unknown kind", kind: "decision", useTask: false, wantError: "answer_decision requires explicit kind"},
		{name: "task kind without task", kind: "task", useTask: false, wantError: "answer_decision kind task requires a positive task id"},
		{name: "memory kind with task", kind: "memory", useTask: true, wantError: "answer_decision kind memory refuses a nonzero task id"},
		{name: "task kind without decision id", kind: "task", useTask: true, omitDecisionID: true, wantError: "answer_decision requires positive decision id and revision"},
		{name: "memory kind without decision revision", kind: "memory", useTask: false, omitDecisionRevision: true, wantError: "answer_decision requires positive decision id and revision"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := setupAnswerDecisionCollision(t)
			taskID := int64(0)
			if test.useTask {
				taskID = fixture.taskID
			}
			decisionID := fixture.memoryDecision.ID
			if test.omitDecisionID {
				decisionID = 0
			}
			decisionRevision := fixture.memoryDecision.Revision
			if test.omitDecisionRevision {
				decisionRevision = 0
			}
			_, err := protocol.Call(context.Background(), fixture.socket, protocol.Request{Command: "invoke-view-action", Space: "work", RequestID: "answer-collision-decision", Name: "decisions", Operation: "answer_decision", Kind: test.kind, TaskID: taskID, DecisionID: decisionID, DecisionRevision: decisionRevision, TargetRevision: fixture.memoryDecision.TargetRevision, Text: "yes"})
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("answer_decision error: %v, want substring %q", err, test.wantError)
			}
			requireAnswerDecisionCollisionState(t, fixture, true, false, "ready", "")
		})
	}
}

func TestInvokeViewActionAnswerDecisionMemoryKindDoesNotTouchCollidingTaskDecision(t *testing.T) {
	t.Parallel()
	fixture := setupAnswerDecisionCollision(t)
	if _, err := protocol.Call(context.Background(), fixture.socket, protocol.Request{Command: "invoke-view-action", Space: "work", RequestID: "answer-collision-memory", Name: "decisions", Operation: "answer_decision", Kind: "memory", DecisionID: fixture.memoryDecision.ID, DecisionRevision: fixture.memoryDecision.Revision, TargetRevision: fixture.memoryDecision.TargetRevision, Text: "accept"}); err != nil {
		t.Fatal(err)
	}
	requireAnswerDecisionCollisionState(t, fixture, false, true, "ready", "")
}

func TestInvokeViewActionAnswerDecisionTaskKindDoesNotTouchCollidingMemoryDecision(t *testing.T) {
	t.Parallel()
	fixture := setupAnswerDecisionCollision(t)
	if _, err := protocol.Call(context.Background(), fixture.socket, protocol.Request{Command: "invoke-view-action", Space: "work", RequestID: "answer-collision-task", Name: "decisions", Operation: "answer_decision", Kind: "task", TaskID: fixture.taskID, DecisionID: fixture.taskDecision.ID, DecisionRevision: fixture.taskDecision.Revision, Text: "yes"}); err != nil {
		t.Fatal(err)
	}
	requireAnswerDecisionCollisionState(t, fixture, true, false, "settled", "yes")
}
