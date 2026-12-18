package store

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSnapshotIncludesReconnectDomainProjection(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("# Review\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveProject(ctx, "work", "project-1", "repo", root, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveScopedSkillSource(ctx, "work", "skill-1", "review", root, "SKILL.md", "space", 0); err != nil {
		t.Fatal(err)
	}
	first, err := s.CreateTask(ctx, "work", "task-1", "First", "on-request", 1000)
	if err != nil {
		t.Fatal(err)
	}
	blocked, err := s.CreateTask(ctx, "work", "task-2", "Blocked", "on-request", 1001)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddDependency(ctx, "work", blocked.ID, first.ID, 1002); err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddHold(ctx, "work", blocked.ID, 1003, "waiting for operator evidence"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddRichResult(ctx, "work", "result-1", ResultInput{Kind: "markdown", Content: "# brief", Origin: "test", EvidenceClass: "checked_evidence", TaskID: first.ID}); err != nil {
		t.Fatal(err)
	}
	spec := CustomViewSpec{Name: "on-call", Sections: []ViewSectionSpec{{Source: "tasks", Limit: 10}}, Actions: []string{"queue_task"}}
	encoded, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveCustomView(ctx, "work", "view-1", "on-call", encoded, 0, "tester", 1004); err != nil {
		t.Fatal(err)
	}

	snapshot, err := s.Snapshot(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Board == nil || len(snapshot.Board.Backlog) != 2 {
		t.Fatalf("snapshot board: %+v", snapshot.Board)
	}
	var projected *WorkTask
	for index := range snapshot.Board.Backlog {
		if snapshot.Board.Backlog[index].ID == blocked.ID {
			projected = &snapshot.Board.Backlog[index]
		}
	}
	if projected == nil || len(projected.WaitsOn) != 1 || projected.WaitsOn[0].TaskID != first.ID || len(projected.Holds) != 1 || projected.Holds[0].Reason != "waiting for operator evidence" {
		t.Fatalf("blocked facts missing from snapshot: %+v", projected)
	}
	if len(snapshot.Results) != 1 || snapshot.Results[0].EvidenceClass != "checked_evidence" {
		t.Fatalf("snapshot results: %+v", snapshot.Results)
	}
	if len(snapshot.Projects) != 1 || snapshot.Projects[0].Root != root {
		t.Fatalf("snapshot projects: %+v", snapshot.Projects)
	}
	if len(snapshot.SkillSources) != 1 || snapshot.SkillSources[0].Name != "review" || snapshot.SkillSources[0].ContentHash == "" {
		t.Fatalf("snapshot skills: %+v", snapshot.SkillSources)
	}
	if len(snapshot.Views) != 1 || snapshot.Views[0].Name != "on-call" || len(snapshot.Views[0].Spec.Actions) != 1 {
		t.Fatalf("snapshot views: %+v", snapshot.Views)
	}
}

func TestListResultsBoundRefusesOversizedProjection(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	for index := 0; index < 101; index++ {
		if _, err := s.AddResult(ctx, "work", string(rune('a'+index%26))+string(rune('a'+index/26))+"-result", "text", "small", "test", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ListResults(ctx, "work"); err == nil {
		t.Fatal("unbounded result projection was accepted")
	}
}

func TestSnapshotResultProjectionIsBoundedAndExplicitlyTruncated(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	for index := 0; index < 101; index++ {
		if _, err := s.AddResult(ctx, "work", string(rune('a'+index%26))+string(rune('a'+index/26))+"-snapshot-result", "text", "small", "test", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := s.Snapshot(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Results) != 100 || !snapshot.ResultsTruncated {
		t.Fatalf("snapshot results len=%d truncated=%t", len(snapshot.Results), snapshot.ResultsTruncated)
	}
}

func TestListResultsProjectionCapIncludesStructuredEvidence(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	refs := make([]SourceRef, 0, 128)
	for index := 0; index < 128; index++ {
		refs = append(refs, SourceRef{Path: string(rune('a'+index%26)) + "/" + strings.Repeat("x", 4096)})
	}
	if len(refs) == 0 {
		t.Fatal("no references")
	}
	for index := range refs {
		refs[index].Path = filepath.Join("artifact", string(rune('a'+index%26))+string(rune('a'+index/26))) + strings.Repeat("x", 3500)
	}
	for index := 0; index < 5; index++ {
		if _, err := s.AddRichResult(ctx, "work", "structured-cap-"+string(rune('a'+index)), ResultInput{Kind: "source_ref", Content: strings.Repeat("x", 300000), Origin: "test", EvidenceClass: "operator_report", SourceRefs: refs}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ListResults(ctx, "work"); err == nil {
		t.Fatal("structured result evidence escaped the projection byte cap")
	}
}
