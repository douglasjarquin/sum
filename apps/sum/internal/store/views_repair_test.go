package store

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
)

func TestEvaluateViewRetainsActionIdentityWhenColumnsHideIt(t *testing.T) {
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db"))
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	task, err := s.CreateTask(ctx, "work", "task-1", "On call", "on-request", 1000)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := s.OpenDecision(ctx, "work", task.ID, 1001, "continue?")
	if err != nil || len(updated.Decisions) != 1 {
		t.Fatalf("open decision: %+v decisions=%+v err=%v", updated, updated.Decisions, err)
	}
	spec := CustomViewSpec{
		Name: "hidden-identity",
		Sections: []ViewSectionSpec{
			{Source: "tasks", Columns: []string{"title"}, Sort: "id", Limit: 10},
			{Source: "decisions", Columns: []string{"state"}, Sort: "id", Limit: 10},
		},
		Actions: []string{"queue_task", "answer_decision"},
	}
	encoded, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveCustomView(ctx, "work", "hidden-identity-view", "hidden-identity", encoded, 0, "tester", 1002); err != nil {
		t.Fatal(err)
	}
	evaluation, err := s.EvaluateView(ctx, "work", "hidden-identity", 1003)
	if err != nil || len(evaluation.Sections) != 2 {
		t.Fatalf("evaluation: %+v err=%v", evaluation, err)
	}
	if evaluation.Sections[0].Rows[0]["id"] != task.ID || evaluation.Sections[0].Rows[0]["revision"] != task.Revision {
		t.Fatalf("task action identity was hidden by display projection: %+v", evaluation.Sections[0].Rows[0])
	}
	wantDecisionID := fmt.Sprintf("task:%d", updated.Decisions[0].ID)
	if evaluation.Sections[1].Rows[0]["id"] != wantDecisionID || evaluation.Sections[1].Rows[0]["task_id"] != task.ID || evaluation.Sections[1].Rows[0]["revision"] != updated.Decisions[0].Revision {
		t.Fatalf("decision action identity was hidden by display projection: %+v want id %s", evaluation.Sections[1].Rows[0], wantDecisionID)
	}
}

func TestProjectViewRowsRetainsActionIdentityWithoutDisplayingEverySourceField(t *testing.T) {
	tests := []struct {
		source   string
		columns  []string
		row      map[string]any
		required map[string]any
		dropped  string
	}{
		{source: "tasks", columns: []string{"title"}, row: map[string]any{"id": int64(7), "revision": int64(2), "title": "task", "closure_evidence": "hidden"}, required: map[string]any{"id": int64(7), "revision": int64(2), "title": "task"}, dropped: "closure_evidence"},
		{source: "decisions", columns: []string{"state"}, row: map[string]any{"id": "memory:5", "decision_id": int64(5), "type": "memory", "task_id": int64(0), "revision": int64(4), "target_revision": int64(9), "state": "pending", "content": "hidden"}, required: map[string]any{"id": "memory:5", "decision_id": int64(5), "type": "memory", "task_id": int64(0), "revision": int64(4), "target_revision": int64(9), "state": "pending"}, dropped: "content"},
		{source: "provider_questions", columns: []string{"state"}, row: map[string]any{"question_id": "q", "provider_request_id": "pr", "provider_request_version": int64(3), "state": "pending", "settled_by": "hidden"}, required: map[string]any{"question_id": "q", "provider_request_id": "pr", "provider_request_version": int64(3), "state": "pending"}, dropped: "settled_by"},
		{source: "results", columns: []string{"kind"}, row: map[string]any{"id": int64(8), "revision": int64(2), "kind": "markdown", "content": "hidden"}, required: map[string]any{"id": int64(8), "revision": int64(2), "kind": "markdown"}, dropped: "content"},
		{source: "routines", columns: []string{"name"}, row: map[string]any{"routine_id": "rt", "current_revision": int64(6), "name": "routine", "space": "hidden"}, required: map[string]any{"routine_id": "rt", "current_revision": int64(6), "name": "routine"}, dropped: "space"},
	}
	for _, test := range tests {
		projected := projectViewRows([]map[string]any{test.row}, test.source, test.columns)
		if len(projected) != 1 {
			t.Fatalf("%s projection length %d", test.source, len(projected))
		}
		for key, want := range test.required {
			if projected[0][key] != want {
				t.Fatalf("%s projection missing %s: got %+v want %+v in %+v", test.source, key, projected[0][key], want, projected[0])
			}
		}
		if _, present := projected[0][test.dropped]; present {
			t.Fatalf("%s projection retained non-action field %s: %+v", test.source, test.dropped, projected[0])
		}
	}
}
