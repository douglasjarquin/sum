package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDomainMigrationFromVersionEightPreservesScopedSourcesAndViews(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "skills"), 0700); err != nil {
		t.Fatal(err)
	}
	content := []byte("# Review\nUse the checklist.\n")
	if err := os.WriteFile(filepath.Join(root, "skills", "review.md"), content, 0600); err != nil {
		t.Fatal(err)
	}
	db := writeSchemaFixture(t, path, initialSchema, workSchema, selectionSchema, connectionsSchema, routinesSchema, eventsSchema)
	if _, err := db.Exec(`INSERT INTO spaces(id,name) VALUES(1,'work'); INSERT INTO threads(id,space_id,revision) VALUES(1,1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO projects(id,space_id,name,root,revision) VALUES(1,1,'repo',?,1)`, root); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO memory(space_id,name,content,revision) VALUES(1,'notes','remember this',3)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO skill_sources(space_id,name,root,relative_path,revision) VALUES(1,'review',?,?,2)`, root, "skills/review.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO skill_requests(space_id,request_id,name,root,relative_path,revision) VALUES(1,'skill-req','review',?,?,2)`, root, "skills/review.md"); err != nil {
		t.Fatal(err)
	}
	legacySkillPayload, err := json.Marshal(struct {
		Name, Root, Relative string
		Revision             int64
	}{"review", root, "skills/review.md", 1})
	if err != nil {
		t.Fatal(err)
	}
	legacySkillFingerprint := sha256.Sum256(legacySkillPayload)
	if _, err = db.Exec(`INSERT INTO request_keys(space_id,request_id,kind,fingerprint) VALUES(1,'skill-req','save-skill-source',?)`, hex.EncodeToString(legacySkillFingerprint[:])); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO skill_requests(space_id,request_id,name,root,relative_path,revision) VALUES(1,'skill-changed-req','review',?,?,1)`, root, "skills/review.md"); err != nil {
		t.Fatal(err)
	}
	legacyChangedSkillPayload, err := json.Marshal(struct {
		Name, Root, Relative string
		Revision             int64
	}{"review", root, "skills/review.md", 0})
	if err != nil {
		t.Fatal(err)
	}
	legacyChangedSkillFingerprint := sha256.Sum256(legacyChangedSkillPayload)
	if _, err = db.Exec(`INSERT INTO request_keys(space_id,request_id,kind,fingerprint) VALUES(1,'skill-changed-req','save-skill-source',?)`, hex.EncodeToString(legacyChangedSkillFingerprint[:])); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO results(space_id,kind,content,origin,artifact_host,artifact_path,revision) VALUES(1,'markdown','# brief','thread:1','','',4)`); err != nil {
		t.Fatal(err)
	}
	legacyResultPayload, err := json.Marshal([]string{"markdown", "# brief", "thread:1", "", ""})
	if err != nil {
		t.Fatal(err)
	}
	legacyResultFingerprint := sha256.Sum256(legacyResultPayload)
	if _, err = db.Exec(`INSERT INTO request_keys(space_id,request_id,kind,fingerprint) VALUES(1,'result-req','add-result',?); INSERT INTO result_requests(space_id,request_id,result_id) VALUES(1,'result-req',1)`, hex.EncodeToString(legacyResultFingerprint[:])); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO views(space_id,name,kind_filter,revision) VALUES(1,'briefs','markdown',2); INSERT INTO view_requests(space_id,request_id,name,kind_filter,revision) VALUES(1,'view-req','briefs','markdown',2)`); err != nil {
		t.Fatal(err)
	}
	legacyViewPayload, err := json.Marshal(struct {
		Name     string
		Kind     string
		Revision int64
	}{"briefs", "markdown", 1})
	if err != nil {
		t.Fatal(err)
	}
	legacyViewFingerprint := sha256.Sum256(legacyViewPayload)
	if _, err = db.Exec(`INSERT INTO request_keys(space_id,request_id,kind,fingerprint) VALUES(1,'view-req','save-view',?)`, hex.EncodeToString(legacyViewFingerprint[:])); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO view_requests(space_id,request_id,name,kind_filter,revision) VALUES(1,'view-changed-req','briefs','markdown',1)`); err != nil {
		t.Fatal(err)
	}
	legacyChangedViewPayload, err := json.Marshal(struct {
		Name     string
		Kind     string
		Revision int64
	}{"briefs", "markdown", 0})
	if err != nil {
		t.Fatal(err)
	}
	legacyChangedViewFingerprint := sha256.Sum256(legacyChangedViewPayload)
	if _, err = db.Exec(`INSERT INTO request_keys(space_id,request_id,kind,fingerprint) VALUES(1,'view-changed-req','save-view',?)`, hex.EncodeToString(legacyChangedViewFingerprint[:])); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var version int
	if err = s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || int64(version) != SchemaVersion {
		t.Fatalf("version=%d err=%v", version, err)
	}
	var servedContentColumn int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('attempt_served_sources') WHERE name='content'`).Scan(&servedContentColumn); err != nil || servedContentColumn != 1 {
		t.Fatalf("migrated served-source table lacks immutable content column: count=%d err=%v", servedContentColumn, err)
	}
	memory, err := s.InspectMemory(context.Background(), "work", "notes", "space", "")
	if err != nil || memory.Revision != 3 || memory.Scope != "space" || memory.ContentHash == "" || memory.Origin != "legacy" || memory.UpdatedBy != "legacy" {
		t.Fatalf("legacy memory did not migrate with provenance: %+v %v", memory, err)
	}
	sources, err := s.SkillSources(context.Background(), "work")
	if err != nil || len(sources) != 1 || sources[0].Revision != 2 || sources[0].ContentHash == "" || sources[0].ContentHashStatus != "computed" || sources[0].Scope != "project" || sources[0].UpdatedBy != "legacy" {
		t.Fatalf("legacy skill did not migrate with provenance: %+v %v", sources, err)
	}
	skillRetry, err := s.SaveSkillSource(context.Background(), "work", "skill-req", "review", root, "skills/review.md", 1)
	if err != nil || skillRetry.Revision != 2 || skillRetry.ContentHash == "" || skillRetry.ContentHashStatus != "computed" {
		t.Fatalf("legacy skill request was not idempotent after migration: %+v %v", skillRetry, err)
	}
	result, err := s.InspectResultInSpace(context.Background(), "work", 1)
	if err != nil || result.EvidenceClass != "worker_report" || result.ProducedBy != "thread:1" || result.Checks == nil || result.SourceRefs == nil {
		t.Fatalf("legacy result did not default as worker report: %+v %v", result, err)
	}
	resultRetry, err := s.AddResult(context.Background(), "work", "result-req", "markdown", "# brief", "thread:1", "", "")
	if err != nil || resultRetry.ID != 1 || resultRetry.Revision != 4 {
		t.Fatalf("legacy result request was not idempotent after migration: %+v %v", resultRetry, err)
	}
	view, err := s.InspectView(context.Background(), "work", "briefs")
	if err != nil || view.Revision != 2 || len(view.Spec.Sections) != 1 || view.Spec.Sections[0].Filters.Kind != "markdown" || view.CreatedBy != "legacy" {
		t.Fatalf("legacy view did not become declarative: %+v %v", view, err)
	}
	retry, err := s.SaveView(context.Background(), "work", "view-req", "briefs", "markdown", 1)
	if err != nil || retry.Revision != 2 {
		t.Fatalf("legacy view request was not idempotent after migration: %+v %v", retry, err)
	}
	changedSkillRetry, err := s.SaveSkillSource(context.Background(), "work", "skill-changed-req", "review", root, "skills/review.md", 0)
	if err != nil || changedSkillRetry.Revision != 1 {
		t.Fatalf("superseded legacy skill request did not retain its original outcome: %+v %v", changedSkillRetry, err)
	}
	changedViewRetry, err := s.SaveView(context.Background(), "work", "view-changed-req", "briefs", "markdown", 0)
	if err != nil || changedViewRetry.Revision != 1 {
		t.Fatalf("superseded legacy view request did not retain its original outcome: %+v %v", changedViewRetry, err)
	}
}

func TestDomainMigrationFromVersionFourPreservesMemoryResultsAndViews(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("legacy skill"), 0600); err != nil {
		t.Fatal(err)
	}
	db := writeSchemaFixture(t, path, initialSchema, workSchema, selectionSchema)
	if _, err := db.Exec(`INSERT INTO spaces(id,name) VALUES(1,'work'); INSERT INTO threads(id,space_id,revision) VALUES(1,1,1); INSERT INTO projects(id,space_id,name,root,revision) VALUES(1,1,'repo',?,1)`, root); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO memory(space_id,name,content,revision) VALUES(1,'notes','v4 memory',2); INSERT INTO skill_sources(space_id,name,root,relative_path,revision) VALUES(1,'review',?,?,1); INSERT INTO results(space_id,kind,content,origin,artifact_host,artifact_path,revision) VALUES(1,'markdown','# v4','thread:1','','',1); INSERT INTO views(space_id,name,kind_filter,revision) VALUES(1,'briefs','markdown',1)`, root, "SKILL.md"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	memory, err := s.InspectMemory(ctx, "work", "notes", "space", "")
	if err != nil || memory.Content != "v4 memory" || memory.Revision != 2 || memory.Origin != "legacy" {
		t.Fatalf("v4 memory did not survive domain migration: %+v %v", memory, err)
	}
	sources, err := s.SkillSources(ctx, "work")
	if err != nil || len(sources) != 1 || sources[0].ContentHash == "" || sources[0].ContentHashStatus != "computed" {
		t.Fatalf("v4 skill did not survive domain migration: %+v %v", sources, err)
	}
	result, err := s.InspectResultInSpace(ctx, "work", 1)
	if err != nil || result.Content != "# v4" || result.EvidenceClass != "worker_report" {
		t.Fatalf("v4 result did not survive domain migration: %+v %v", result, err)
	}
	view, err := s.InspectView(ctx, "work", "briefs")
	if err != nil || view.KindFilter != "markdown" || len(view.Spec.Sections) != 1 {
		t.Fatalf("v4 view did not survive domain migration: %+v %v", view, err)
	}
}

func TestApprovedScopedMemoryEditConflictsAndServedRevisions(t *testing.T) {
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db"))
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	first, err := s.EditMemory(ctx, "work", "mem-1", "notes", "one", "space", "", 0, "tester", "test", 1000)
	if err != nil || first.Revision != 1 || first.ContentHash == "" {
		t.Fatalf("first memory edit: %+v %v", first, err)
	}
	retry, err := s.EditMemory(ctx, "work", "mem-1", "notes", "one", "space", "", 0, "tester", "test", 1000)
	if err != nil || retry.Revision != 1 {
		t.Fatalf("memory edit retry: %+v %v", retry, err)
	}
	if _, err = s.EditMemory(ctx, "work", "mem-2", "notes", "overwrite", "space", "", 0, "tester", "test", 1001); !errors.Is(err, ErrStale) {
		t.Fatalf("stale memory edit: %v", err)
	}
	var conflict *RevisionConflictError
	if err = func() error {
		_, err = s.EditMemory(ctx, "work", "mem-2", "notes", "overwrite", "space", "", 0, "tester", "test", 1001)
		return err
	}(); !errors.As(err, &conflict) || conflict.Expected != 0 || conflict.Current != 1 {
		t.Fatalf("typed memory conflict: %v %#v", err, conflict)
	}
	sent, err := s.Send(ctx, "work", "send-1", "first")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, sent.AttemptID, "backend-1"); err != nil {
		t.Fatal(err)
	}
	served, err := s.ServedSources(ctx, "work", sent.AttemptID, 0, 0)
	if err != nil || len(served) != 1 || served[0].Revision != 1 || served[0].Content != "one" {
		t.Fatalf("first served memory revisions: %+v %v", served, err)
	}
	second, err := s.EditMemory(ctx, "work", "mem-3", "notes", "two", "space", "", 1, "tester", "test", 1002)
	if err != nil || second.Revision != 2 {
		t.Fatalf("second memory edit: %+v %v", second, err)
	}
	again, err := s.ServedSources(ctx, "work", sent.AttemptID, 0, 0)
	if err != nil || len(again) != 1 || again[0].Revision != 1 {
		t.Fatalf("running attempt served revision changed: %+v %v", again, err)
	}
	sent2, err := s.Send(ctx, "work", "send-2", "second")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, sent2.AttemptID, "backend-2"); err != nil {
		t.Fatal(err)
	}
	served2, err := s.ServedSources(ctx, "work", sent2.AttemptID, 0, 0)
	if err != nil || len(served2) != 1 || served2[0].Revision != 2 || served2[0].Content != "two" {
		t.Fatalf("subsequent attempt did not receive the new memory revision: %+v %v", served2, err)
	}
}

func TestApprovedProjectScopedMemoryAuthorizationAndFiltering(t *testing.T) {
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db"))
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	root := t.TempDir()
	other := t.TempDir()
	if _, err = s.SaveProject(ctx, "work", "project-1", "repo", root, 0); err != nil {
		t.Fatal(err)
	}
	memory, err := s.EditMemory(ctx, "work", "memory-project-1", "notes", "project only", "project", root, 0, "tester", "test", 1000)
	if err != nil || memory.Scope != "project" || memory.ProjectRoot != root || memory.Location != root || memory.Revision != 1 {
		t.Fatalf("project memory edit: %+v %v", memory, err)
	}
	projectSources, err := s.MemorySources(ctx, "work", root)
	if err != nil || len(projectSources) != 1 {
		t.Fatalf("project memory effective list: %+v %v", projectSources, err)
	}
	otherSources, err := s.MemorySources(ctx, "work", other)
	if err != nil || len(otherSources) != 0 {
		t.Fatalf("project memory crossed into another project: %+v %v", otherSources, err)
	}
	if _, err = s.InspectMemory(ctx, "work", "notes", "project", other); err == nil {
		t.Fatal("project memory was inspectable at the wrong root")
	}
	if _, err = s.EditMemory(ctx, "work", "memory-project-2", "notes", "broaden", "project", other, 1, "tester", "test", 1001); err == nil {
		t.Fatal("project memory edit escaped its configured project root")
	}
	spaceMemory, err := s.EditMemory(ctx, "work", "memory-space-1", "shared", "space value", "space", "", 0, "tester", "test", 1002)
	if err != nil || spaceMemory.Revision != 1 {
		t.Fatalf("space memory edit: %+v %v", spaceMemory, err)
	}
	projectSources, err = s.MemorySources(ctx, "work", root)
	if err != nil || len(projectSources) != 2 {
		t.Fatalf("project filter did not inherit space memory: %+v %v", projectSources, err)
	}
	if _, err = s.SaveProject(ctx, "work", "project-move", "repo", other, 1); err != nil {
		t.Fatal(err)
	}
	snapshot, err := s.Snapshot(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range snapshot.Memory {
		if item.Scope == "project" && item.ProjectRoot == root {
			t.Fatalf("snapshot served memory revoked by project root change: %+v", item)
		}
	}
}

func TestApprovedSkillServedRevisionsAdvanceOnlyForSubsequentAttempts(t *testing.T) {
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db"))
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	root := t.TempDir()
	if err = os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveProject(ctx, "work", "project-1", "repo", root, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveSkillSource(ctx, "work", "skill-1", "review", root, "SKILL.md", 0); err != nil {
		t.Fatal(err)
	}
	firstSend, err := s.Send(ctx, "work", "send-skill-1", "first")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, firstSend.AttemptID, "backend-skill-1"); err != nil {
		t.Fatal(err)
	}
	firstServed, err := s.ServedSources(ctx, "work", firstSend.AttemptID, 0, 0)
	if err != nil || len(firstServed) != 1 || firstServed[0].Revision != 1 || firstServed[0].ContentHash != memoryContentHash("one") {
		t.Fatalf("first served skill: %+v %v", firstServed, err)
	}
	edited, err := s.EditSkillSource(ctx, "work", "skill-edit-1", "review", root, "two", memoryContentHash("one"), 1, "tester", "test", 1000, func(current SkillSource) (SkillWriteResult, error) {
		if err = os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("two"), 0600); err != nil {
			return SkillWriteResult{}, err
		}
		return SkillWriteResult{ContentHash: memoryContentHash("two")}, nil
	})
	if err != nil || edited.Revision != 2 {
		t.Fatalf("skill edit: %+v %v", edited, err)
	}
	unchanged, err := s.ServedSources(ctx, "work", firstSend.AttemptID, 0, 0)
	if err != nil || len(unchanged) != 1 || unchanged[0].Revision != 1 || unchanged[0].ContentHash != memoryContentHash("one") {
		t.Fatalf("running attempt skill revision changed: %+v %v", unchanged, err)
	}
	secondSend, err := s.Send(ctx, "work", "send-skill-2", "second")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, secondSend.AttemptID, "backend-skill-2"); err != nil {
		t.Fatal(err)
	}
	secondServed, err := s.ServedSources(ctx, "work", secondSend.AttemptID, 0, 0)
	if err != nil || len(secondServed) != 1 || secondServed[0].Revision != 2 || secondServed[0].ContentHash != memoryContentHash("two") {
		t.Fatalf("subsequent attempt did not receive edited skill revision: %+v %v", secondServed, err)
	}
}

func TestApprovedSpaceScopedSkillAppliesAcrossProjectsWithoutEditBroadening(t *testing.T) {
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db"))
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	firstRoot := t.TempDir()
	secondRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(firstRoot, "SKILL.md"), []byte("# shared\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveProject(ctx, "work", "project-1", "first", firstRoot, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveProject(ctx, "work", "project-2", "second", secondRoot, 0); err != nil {
		t.Fatal(err)
	}
	source, err := s.SaveScopedSkillSource(ctx, "work", "skill-1", "shared", firstRoot, "SKILL.md", "space", 0)
	if err != nil || source.Scope != "space" || source.Location == "" {
		t.Fatalf("space-scoped skill source: %+v %v", source, err)
	}
	for _, root := range []string{firstRoot, secondRoot, ""} {
		sources, listErr := s.SkillSourcesForProject(ctx, "work", root)
		if listErr != nil || len(sources) != 1 || sources[0].Scope != "space" {
			t.Fatalf("space-scoped skill not effective for %q: %+v %v", root, sources, listErr)
		}
	}
	if _, err = s.SaveScopedSkillSource(ctx, "work", "skill-broaden", "shared", firstRoot, "SKILL.md", "project", 1); err == nil {
		t.Fatal("skill source scope broadening or narrowing was accepted")
	}
	edited, err := s.EditSkillSource(ctx, "work", "skill-edit-1", "shared", firstRoot, "# shared\n", "0000000000000000000000000000000000000000000000000000000000000000", 1, "tester", "test", 1000, func(current SkillSource) (SkillWriteResult, error) {
		if current.Scope != "space" {
			t.Fatalf("edit changed observed scope: %+v", current)
		}
		return SkillWriteResult{ContentHash: "1111111111111111111111111111111111111111111111111111111111111111"}, nil
	})
	if err != nil || edited.Scope != "space" || edited.Revision != 2 {
		t.Fatalf("space-scoped edit broadened or lost scope: %+v %v", edited, err)
	}
	sent, err := s.Send(ctx, "work", "send-space-skill", "inspect")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, sent.AttemptID, "backend-space-skill"); err != nil {
		t.Fatal(err)
	}
	served, err := s.ServedSources(ctx, "work", sent.AttemptID, 0, 0)
	if err != nil || len(served) != 1 || served[0].Scope != "space" || served[0].ProjectRoot != "" || served[0].Location == "" {
		t.Fatalf("space-scoped served skill exposed a project boundary: %+v %v", served, err)
	}
}

func TestApprovedProviderQuestionViewCannotEscapeSavedSpace(t *testing.T) {
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db"))
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	workTask, err := s.CreateTask(ctx, "work", "task-work", "work task", "on-request", 1000)
	if err != nil {
		t.Fatal(err)
	}
	otherTask, err := s.CreateTask(ctx, "ops", "task-ops", "ops task", "on-request", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`INSERT INTO connections(connection_id,provider,status,account_id,account_label,workspace_id,workspace_label,server_url,account_epoch,health_state,health_reason,checked_at,supported_actions_json,event_capabilities_json,created_at,updated_at,removed_at) VALUES('cn-provider-view','notion','connected','acct','acct','','','','epoch','healthy','',0,'[]','[]',1000,1000,0)`); err != nil {
		t.Fatal(err)
	}
	insertQuestion := func(questionID string, taskID int64) {
		t.Helper()
		_, err = s.db.Exec(`INSERT INTO provider_questions(`+questionColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,'','','','','')`, questionID, "cn-provider-view", "epoch", "notion", questionID, 1, "notion.confirm_write", `{}`, `["allow"]`, taskID, 0, 0, "pending", "", "", 0, "", 0, `[]`, "", 1000, 1000)
		if err != nil {
			t.Fatal(err)
		}
	}
	insertQuestion("question-work", workTask.ID)
	insertQuestion("question-ops", otherTask.ID)
	if err = s.ProviderQuestionInSpace(ctx, "work", "question-work"); err != nil {
		t.Fatal(err)
	}
	if err = s.ProviderQuestionInSpace(ctx, "work", "question-ops"); err == nil {
		t.Fatal("provider question authority crossed spaces")
	}
	spec := []byte(`{"name":"questions","sections":[{"source":"provider_questions","columns":["question_id","originating_task_id","state"]}],"actions":[]}`)
	if _, err = s.SaveCustomView(ctx, "work", "questions-view", "questions", spec, 0, "tester", 1001); err != nil {
		t.Fatal(err)
	}
	workEvaluation, err := s.EvaluateView(ctx, "work", "questions", 1002)
	if err != nil || len(workEvaluation.Sections) != 1 || len(workEvaluation.Sections[0].Rows) != 1 || workEvaluation.Sections[0].Rows[0]["question_id"] != "question-work" {
		t.Fatalf("work provider question evaluation escaped its space: %+v %v", workEvaluation.Sections, err)
	}
	if _, err = s.SaveCustomView(ctx, "ops", "questions-view", "questions", spec, 0, "tester", 1001); err != nil {
		t.Fatal(err)
	}
	otherEvaluation, err := s.EvaluateView(ctx, "ops", "questions", 1002)
	if err != nil || len(otherEvaluation.Sections) != 1 || len(otherEvaluation.Sections[0].Rows) != 1 || otherEvaluation.Sections[0].Rows[0]["question_id"] != "question-ops" {
		t.Fatalf("ops provider question evaluation escaped its space: %+v %v", otherEvaluation.Sections, err)
	}
}

func TestApprovedDeclarativeViewValidationEvaluationAndIdempotency(t *testing.T) {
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
	if _, err = s.OpenDecision(ctx, "work", task.ID, 1001, "continue?"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddRichResult(ctx, "work", "result-1", ResultInput{Kind: "markdown", Content: "# latest brief", Origin: "test", EvidenceClass: "checked_evidence", TaskID: task.ID, Checks: []ResultCheck{{Name: "go test", Status: "pass"}}}); err != nil {
		t.Fatal(err)
	}
	spec := CustomViewSpec{
		Name: "on-call", Title: "On call",
		Sections: []ViewSectionSpec{
			{Source: "tasks", Filters: ViewFilters{Lifecycles: []string{"open", "active"}}, Columns: []string{"id", "title", "lifecycle"}, Sort: "id", Limit: 10},
			{Source: "decisions", Filters: ViewFilters{PendingOnly: true}, Columns: []string{"id", "type", "state", "task_id"}, Sort: "id", Limit: 10},
			{Source: "results", Filters: ViewFilters{LatestBrief: true}, Columns: []string{"id", "kind", "evidence_class"}, Sort: "id", Limit: 10},
		},
		Actions: []string{"queue_task", "inspect_result"},
	}
	encoded, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	view, err := s.SaveCustomView(ctx, "work", "custom-1", "on-call", encoded, 0, "tester", 1002)
	if err != nil || view.Revision != 1 || view.UpdatedBy != "tester" {
		t.Fatalf("save custom view: %+v %v", view, err)
	}
	retry, err := s.SaveCustomView(ctx, "work", "custom-1", "on-call", encoded, 0, "tester", 1002)
	if err != nil || retry.Revision != 1 {
		t.Fatalf("custom view retry: %+v %v", retry, err)
	}
	evaluation, err := s.EvaluateView(ctx, "work", "on-call", 1003)
	if err != nil || len(evaluation.Sections) != 3 {
		t.Fatalf("evaluation: %+v %v", evaluation, err)
	}
	if len(evaluation.Sections[0].Rows) != 1 || evaluation.Sections[0].Rows[0]["id"] != task.ID {
		t.Fatalf("task rows: %+v", evaluation.Sections[0].Rows)
	}
	if len(evaluation.Sections[1].Rows) != 1 || len(evaluation.Sections[2].Rows) != 1 {
		t.Fatalf("decision/result rows: %+v", evaluation.Sections)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := s.EvaluateView(ctx, "work", "on-call", 1004)
	if err != nil || len(reopened.Sections) != 3 || reopened.View.Revision != 1 {
		t.Fatalf("custom view did not reopen after restart: %+v %v", reopened, err)
	}
	bad := []byte(`{"name":"on-call","sections":[{"source":"tasks","columns":["id","password"]}],"actions":[],"x":true}`)
	if _, err = s.SaveCustomView(ctx, "work", "custom-2", "on-call", bad, 1, "tester", 1004); err == nil {
		t.Fatal("unknown executable/spec member was accepted")
	}
	bad = []byte(`{"name":"on-call","sections":[{"source":"tasks","columns":["id","password"]}],"actions":[]}`)
	if _, err = s.SaveCustomView(ctx, "work", "custom-2", "on-call", bad, 1, "tester", 1004); err == nil {
		t.Fatal("unknown column was accepted")
	}
	bad = []byte(`{"name":"on-call","sections":[{"source":"tasks","limit":500}],"actions":["shell"]}`)
	if _, err = s.SaveCustomView(ctx, "work", "custom-2", "on-call", bad, 1, "tester", 1004); err == nil {
		t.Fatal("unbounded limit or unknown action was accepted")
	}
	bad = []byte(`{"name":"on-call","sections":[{"source":"provider_questions","filters":{"state":"bogus"}}],"actions":[]}`)
	if _, err = s.SaveCustomView(ctx, "work", "custom-2", "on-call", bad, 1, "tester", 1004); err == nil {
		t.Fatal("unknown provider-question state filter was accepted")
	}
	bad = []byte(`{"name":"on-call","sections":[{"source":"results","filters":{"kind":"executable"}}],"actions":[]}`)
	if _, err = s.SaveCustomView(ctx, "work", "custom-2", "on-call", bad, 1, "tester", 1004); err == nil {
		t.Fatal("unknown result kind filter was accepted")
	}
	if _, err = s.SaveCustomView(ctx, "work", "custom-3", "on-call", encoded, 0, "tester", 1004); !errors.Is(err, ErrStale) {
		t.Fatalf("stale custom view edit: %v", err)
	}
}

func TestApprovedRichResultLinksAndValidation(t *testing.T) {
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db"))
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	task, err := s.CreateTask(ctx, "work", "task-1", "Evidence", "on-request", 1000)
	if err != nil {
		t.Fatal(err)
	}
	sent, err := s.Send(ctx, "work", "send-1", "hello")
	if err != nil {
		t.Fatal(err)
	}
	input := ResultInput{Kind: "diff", Content: "diff --git a/x b/x", Origin: "worker:1", EvidenceClass: "checked_evidence", TaskID: task.ID, AttemptID: sent.AttemptID, ArtifactHost: "remote", ArtifactPath: "/tmp/report.diff", Checks: []ResultCheck{{Name: "race", Command: "go test -race ./...", Status: "pass", Summary: "ok"}}, SourceRefs: []SourceRef{{Path: "apps/sum/x.go", Line: 3, Commit: "abc"}}, ProducedBy: "worker", ProducedAt: 1001, CandidateSHA: "abc"}
	result, err := s.AddRichResult(ctx, "work", "rich-1", input)
	if err != nil || result.Revision != 1 || result.TaskID != task.ID || result.AttemptID != sent.AttemptID || result.EvidenceClass != "checked_evidence" {
		t.Fatalf("rich result: %+v %v", result, err)
	}
	retry, err := s.AddRichResult(ctx, "work", "rich-1", input)
	if err != nil || retry.ID != result.ID {
		t.Fatalf("rich result retry: %+v %v", retry, err)
	}
	input.Content = "different"
	if _, err = s.AddRichResult(ctx, "work", "rich-1", input); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting result retry: %v", err)
	}
	input.Content = "diff"
	input.TaskID = 999
	if _, err = s.AddRichResult(ctx, "work", "rich-2", input); err == nil {
		t.Fatal("cross-space or missing task link was accepted")
	}
	input.TaskID = task.ID
	input.EvidenceClass = "published_change"
	input.Kind = "executable"
	if _, err = s.AddRichResult(ctx, "work", "rich-2", input); err == nil {
		t.Fatal("unknown kind was accepted")
	}
	var count int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM work_tasks WHERE id=? AND lifecycle='done'`, task.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("worker report mutated task completion: count=%d err=%v", count, err)
	}
}

func TestDomainMigrationFromVersionEightMarksUnreadableSkillHash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	root := t.TempDir()
	db := writeSchemaFixture(t, path, initialSchema, workSchema, selectionSchema, connectionsSchema, routinesSchema, eventsSchema)
	if _, err := db.Exec(`INSERT INTO spaces(id,name) VALUES(1,'work'); INSERT INTO threads(id,space_id,revision) VALUES(1,1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO projects(id,space_id,name,root,revision) VALUES(1,1,'repo',?,1)`, root); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO skill_sources(space_id,name,root,relative_path,revision) VALUES(1,'missing',?,?,2)`, root, "skills/missing.md"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatalf("migration bricked a database with an unreadable skill file: %v", err)
	}
	var version int
	if err = s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || int64(version) != SchemaVersion {
		t.Fatalf("version=%d err=%v", version, err)
	}
	sources, err := s.SkillSources(context.Background(), "work")
	if err != nil || len(sources) != 1 {
		t.Fatalf("unreadable migrated skill was not inspectable: %+v %v", sources, err)
	}
	if sources[0].ContentHash != "" || sources[0].ContentHashStatus != "unreadable_at_migration" {
		t.Fatalf("unreadable migrated skill hash was not explicit: %+v", sources[0])
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("migrated database did not reopen: %v", err)
	}
	defer reopened.Close()
	reopenedSources, err := reopened.SkillSources(context.Background(), "work")
	if err != nil || len(reopenedSources) != 1 || reopenedSources[0].ContentHashStatus != "unreadable_at_migration" {
		t.Fatalf("unreadable migrated skill state did not survive reopen: %+v %v", reopenedSources, err)
	}
}
