package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func setupResultBindingTask(t *testing.T, s *Store, space, suffix string) (int64, int64) {
	t.Helper()
	ctx := context.Background()
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, space, "create-result-binding-"+suffix, "Result binding "+suffix, "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.StartTaskGuarded(ctx, space, task.ID, now+1, TaskMutationGuard{RequestID: "result-binding-start-" + suffix, ExpectedRevision: task.Revision}); err != nil {
		t.Fatal(err)
	}
	intent, err := s.BeginLaunch(ctx, space, task.ID, LaunchSpec{Profile: "manual", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	return task.ID, intent.ID
}

func TestWorkerReportResultsRequirePositiveAttemptBinding(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	taskID, intentID := setupResultBindingTask(t, s, "work", "primary")
	otherTaskID, otherIntentID := setupResultBindingTask(t, s, "work", "other")
	alphaTaskID, alphaIntentID := setupResultBindingTask(t, s, "alpha", "alpha")

	base := ResultInput{Kind: "markdown", Content: "worker evidence", Origin: "worker:test", EvidenceClass: "worker_report", TaskID: taskID, WorkIntentID: intentID}

	bound, err := s.AddRichResult(ctx, "work", "result-bound", base)
	if err != nil || bound.TaskID != taskID || bound.WorkIntentID != intentID || bound.EvidenceClass != "worker_report" {
		t.Fatalf("positively bound worker_report was not accepted: %+v %v", bound, err)
	}

	cases := map[string]ResultInput{
		"omitted task and intent": {Kind: "markdown", Content: "x", Origin: "worker:test", EvidenceClass: "worker_report"},
		"omitted task":            {Kind: "markdown", Content: "x", Origin: "worker:test", EvidenceClass: "worker_report", WorkIntentID: intentID},
		"omitted intent":          {Kind: "markdown", Content: "x", Origin: "worker:test", EvidenceClass: "worker_report", TaskID: taskID},
		"defaulted class":         {Kind: "markdown", Content: "x", Origin: "worker:test"},
		"wrong-space task":        {Kind: "markdown", Content: "x", Origin: "worker:test", EvidenceClass: "worker_report", TaskID: alphaTaskID, WorkIntentID: alphaIntentID},
		"mismatched pair":         {Kind: "markdown", Content: "x", Origin: "worker:test", EvidenceClass: "worker_report", TaskID: otherTaskID, WorkIntentID: intentID},
		"unknown task":            {Kind: "markdown", Content: "x", Origin: "worker:test", EvidenceClass: "worker_report", TaskID: 9999, WorkIntentID: intentID},
		"unknown intent":          {Kind: "markdown", Content: "x", Origin: "worker:test", EvidenceClass: "worker_report", TaskID: taskID, WorkIntentID: 9999},
	}
	for name, input := range cases {
		result, addErr := s.AddRichResult(ctx, "work", "result-negative-"+strings.ReplaceAll(name, " ", "-"), input)
		if addErr == nil {
			t.Errorf("%s: unbound or misbound worker_report was accepted: %+v", name, result)
		}
	}
	// A wrong-space intent with the primary task: the intent belongs to alpha,
	// so the pair is mismatched even though both exist.
	if result, addErr := s.AddRichResult(ctx, "work", "result-cross-space-intent", ResultInput{Kind: "markdown", Content: "x", Origin: "worker:test", EvidenceClass: "worker_report", TaskID: taskID, WorkIntentID: alphaIntentID}); addErr == nil {
		t.Errorf("cross-space intent was accepted: %+v", result)
	}
	_ = otherIntentID

	// Genuinely independent results are explicit about their non-worker class.
	for _, class := range []string{"operator_report", "checked_evidence", "published_change"} {
		independent, addErr := s.AddRichResult(ctx, "work", "result-independent-"+class, ResultInput{Kind: "markdown", Content: "independent", Origin: "thread:1", EvidenceClass: class})
		if addErr != nil || independent.EvidenceClass != class {
			t.Errorf("%s: explicit independent result was not accepted: %+v %v", class, independent, addErr)
		}
	}
	// Independent classes may still bind voluntarily when the evidence is real.
	voluntary, err := s.AddRichResult(ctx, "work", "result-voluntary-bind", ResultInput{Kind: "markdown", Content: "checked", Origin: "worker:test", EvidenceClass: "checked_evidence", TaskID: taskID, WorkIntentID: intentID})
	if err != nil || voluntary.TaskID != taskID || voluntary.WorkIntentID != intentID {
		t.Fatalf("voluntarily bound checked evidence was not accepted: %+v %v", voluntary, err)
	}
	// The operator convenience constructor is explicitly independent evidence.
	operator, err := s.AddResult(ctx, "work", "result-operator", "markdown", "operator note", "thread:1", "", "")
	if err != nil || operator.EvidenceClass != "operator_report" {
		t.Fatalf("operator convenience result was not honestly classified: %+v %v", operator, err)
	}
}

func TestLinkTaskFactoryIsTransactionalSetOnce(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create-factory-link", "Factory link", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	linked, err := s.LinkFactory(ctx, "work", task.ID, now+1, "a/b", 1)
	if err != nil {
		t.Fatal(err)
	}
	if linked.FactoryRepo != "a/b" || linked.FactoryIssue != 1 || linked.Revision != task.Revision+1 {
		t.Fatalf("initial factory link: %+v", linked)
	}
	replayed, err := s.LinkFactory(ctx, "work", task.ID, now+2, "a/b", 1)
	if err != nil {
		t.Fatalf("identical replay must be idempotent: %v", err)
	}
	if replayed.Revision != linked.Revision || replayed.FactoryRepo != "a/b" || replayed.FactoryIssue != 1 {
		t.Fatalf("identical replay mutated the task: %+v", replayed)
	}
	if _, err = s.LinkFactory(ctx, "work", task.ID, now+3, "a/b", 2); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting replacement was not refused: %v", err)
	}
	if _, err = s.LinkFactory(ctx, "work", task.ID, now+4, "c/d", 1); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting repo replacement was not refused: %v", err)
	}
	after, err := s.InspectTask(ctx, "work", task.ID, now+5)
	if err != nil {
		t.Fatal(err)
	}
	if after.FactoryRepo != "a/b" || after.FactoryIssue != 1 || after.Revision != linked.Revision {
		t.Fatalf("conflict mutated the authoritative link: %+v", after)
	}
}
