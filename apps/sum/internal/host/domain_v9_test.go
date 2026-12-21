package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	"golang.org/x/sys/unix"
)

func startDomainTestHost(t *testing.T) (*Host, string) {
	t.Helper()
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
	t.Cleanup(func() { h.Close(); <-done })
	return h, filepath.Join(dir, "host.sock")
}

func TestApprovedSkillEditIsAtomicIdempotentAndConflicted(t *testing.T) {
	t.Parallel()
	_, socket := startDomainTestHost(t)
	ctx := context.Background()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "skills"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "skills", "review.md")
	if err := os.WriteFile(path, []byte("first\n"), 0640); err != nil {
		t.Fatal(err)
	}
	call := func(req protocol.Request) protocol.Response {
		t.Helper()
		response, err := protocol.Call(ctx, socket, req)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	if response := call(protocol.Request{Command: "save-project", Space: "work", RequestID: "project-1", Name: "repo", Root: root}); response.Error != "" {
		t.Fatal(response.Error)
	}
	saved := call(protocol.Request{Command: "save-skill-source", Space: "work", RequestID: "skill-1", Name: "review", Root: root, RelativePath: "skills/review.md"})
	if saved.Error != "" {
		t.Fatal(saved.Error)
	}
	read := call(protocol.Request{Command: "read-skill", Space: "work", Name: "review"})
	if read.Error != "" || read.Skill == nil {
		t.Fatalf("read skill: %+v", read)
	}
	edit := protocol.Request{Command: "edit-skill", Space: "work", RequestID: "edit-1", Name: "review", Root: root, Text: "second\n", ExpectedVersion: read.Skill.Version, ExpectedRevision: 1}
	edited := call(edit)
	if edited.Error != "" || len(edited.SkillSources) != 1 || edited.SkillSources[0].Revision != 2 || edited.SkillSources[0].UpdatedBy != "local-user" {
		t.Fatalf("edit skill: %+v", edited)
	}
	retry := call(edit)
	if retry.Error != "" || len(retry.SkillSources) != 1 || retry.SkillSources[0].Revision != 2 {
		t.Fatalf("edit skill retry: %+v", retry)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "second\n" {
		t.Fatalf("skill file was not atomically replaced: %q %v", data, err)
	}
	if info, statErr := os.Stat(path); statErr != nil || info.Mode().Perm() != 0640 {
		t.Fatalf("skill edit did not preserve file mode: %v %v", info, statErr)
	}
	_, staleRevisionErr := protocol.Call(ctx, socket, protocol.Request{Command: "edit-skill", Space: "work", RequestID: "edit-2", Name: "review", Root: root, Text: "third\n", ContentVersion: edited.SkillSources[0].ContentHash, ExpectedRevision: 1})
	if staleRevisionErr == nil || !strings.Contains(staleRevisionErr.Error(), "expected 1, current 2") {
		t.Fatalf("stale store revision was not rejected: %v", staleRevisionErr)
	}
	if err = os.WriteFile(path, []byte("external\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, staleContentErr := protocol.Call(ctx, socket, protocol.Request{Command: "edit-skill", Space: "work", RequestID: "edit-3", Name: "review", Root: root, Text: "third\n", ContentVersion: edited.SkillSources[0].ContentHash, ExpectedRevision: 2})
	if staleContentErr == nil {
		t.Fatal("external on-disk edit was overwritten")
	}
	data, _ = os.ReadFile(path)
	if string(data) != "external\n" {
		t.Fatalf("external edit was overwritten despite conflict: %q", data)
	}
	_, directContentErr := writeSkillAtomically(store.SkillSource{Root: root, RelativePath: "skills/review.md"}, "third\n", edited.SkillSources[0].ContentHash)
	var contentConflict *store.ContentConflictError
	if !errors.As(directContentErr, &contentConflict) || contentConflict.ExpectedVersion != edited.SkillSources[0].ContentHash || contentConflict.CurrentVersion == edited.SkillSources[0].ContentHash {
		t.Fatalf("content conflict was not typed with expected/current versions: %v %#v", directContentErr, contentConflict)
	}
}

func TestApprovedNativeWorkerServedSourcesAreRecorded(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	scripted := &scriptedLauncher{t: t, dir: dir, listOK: true}
	h.SetLauncher(scripted)
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("native skill"), 0600); err != nil {
		t.Fatal(err)
	}
	call := func(req protocol.Request) protocol.Response {
		t.Helper()
		response, err := protocol.Call(ctx, socket, req)
		if err != nil {
			t.Fatal(err)
		}
		if response.Error != "" {
			t.Fatal(response.Error)
		}
		return response
	}
	call(protocol.Request{Command: "save-project", Space: "work", RequestID: "project-native", Name: "repo", Root: root})
	memory := call(protocol.Request{Command: "edit-memory", Space: "work", RequestID: "memory-native", Name: "notes", Text: "native memory", Scope: "space"})
	if memory.Memory == nil || memory.Memory.Revision != 1 {
		t.Fatalf("memory setup: %+v", memory)
	}
	call(protocol.Request{Command: "save-skill-source", Space: "work", RequestID: "skill-native", Name: "review", Root: root, RelativePath: "SKILL.md"})
	created := call(protocol.Request{Command: "create-task", Space: "work", RequestID: "task-native", Text: "Native worker", Policy: "on-request"})
	started := call(protocol.Request{Command: "start-task", Space: "work", TaskID: created.Task.ID, RequestID: "test-start-task", ExpectedRevision: created.Task.Revision})
	launched := call(protocol.Request{Command: "launch-worker", Space: "work", TaskID: started.Task.ID, Profile: "pin", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: root})
	if len(launched.Task.Intents) == 0 {
		t.Fatalf("launched task lacks worker intent: %+v", launched.Task)
	}
	served := call(protocol.Request{Command: "inspect-served-sources", Space: "work", TaskID: started.Task.ID, WorkIntentID: launched.Task.Intents[0].ID})
	if len(served.ServedSources) != 2 {
		t.Fatalf("native worker served sources: %+v", served.ServedSources)
	}
	byType := map[string]store.ServedSource{}
	for _, source := range served.ServedSources {
		byType[source.SourceType] = source
	}
	if byType["memory"].Revision != 1 || byType["memory"].ContentHash == "" || byType["skill"].Revision != 1 || byType["skill"].ContentHash == "" || byType["skill"].Location != filepath.Join(root, "SKILL.md") {
		t.Fatalf("native worker served revisions/provenance: %+v", served.ServedSources)
	}
	for _, source := range served.ServedSources {
		if source.DeliveryState != store.ServedSourceDelivered || source.DeliveredAt == 0 || source.HandoffRef == "" || source.Content == "" {
			t.Fatalf("successful worker launch did not deliver an immutable content snapshot: %+v", source)
		}
	}
	handoffRef := byType["memory"].HandoffRef
	if byType["skill"].HandoffRef != handoffRef || !strings.Contains(strings.Join(scripted.args, " "), "--label sum_knowledge="+handoffRef) {
		t.Fatalf("HC launch did not receive the immutable knowledge handoff reference: ref=%s args=%v", handoffRef, scripted.args)
	}
	artifactPath := knowledgeHandoffPath(dir, started.Task.ID, launched.Task.Intents[0].ID, handoffRef)
	artifactBody, err := os.ReadFile(artifactPath)
	if err != nil {
		t.Fatalf("immutable knowledge artifact missing: %v", err)
	}
	var artifact knowledgeHandoffPayload
	if err = json.Unmarshal(artifactBody, &artifact); err != nil {
		t.Fatalf("immutable knowledge artifact is not canonical JSON: %v", err)
	}
	if artifact.Schema != "sum-knowledge-handoff-v1" || artifact.TaskID != started.Task.ID || artifact.WorkIntentID != launched.Task.Intents[0].ID || len(artifact.Sources) != 2 {
		t.Fatalf("immutable knowledge artifact identity mismatch: %+v", artifact)
	}
	artifactEntries, err := os.ReadDir(filepath.Dir(artifactPath))
	if err != nil || len(artifactEntries) != 1 || artifactEntries[0].Name() != filepath.Base(artifactPath) {
		t.Fatalf("immutable knowledge artifact left temporary sibling files: entries=%v err=%v", artifactEntries, err)
	}
	if _, err = h.store.EditMemory(ctx, "work", "memory-native-edit", "notes", "edited after launch", "space", "", 1, "tester", "test", 2000); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("edited after launch"), 0600); err != nil {
		t.Fatal(err)
	}
	afterEdit := call(protocol.Request{Command: "inspect-served-sources", Space: "work", TaskID: started.Task.ID, WorkIntentID: launched.Task.Intents[0].ID})
	byTypeAfter := map[string]store.ServedSource{}
	for _, source := range afterEdit.ServedSources {
		byTypeAfter[source.SourceType] = source
	}
	if byTypeAfter["memory"].Content != "native memory" || byTypeAfter["skill"].Content != "native skill" || byTypeAfter["memory"].Revision != 1 || byTypeAfter["skill"].Revision != 1 {
		t.Fatalf("later memory/skill edits mutated historical served provenance: %+v", afterEdit.ServedSources)
	}

}

type nonstartKnowledgeLauncher struct{ scriptedLauncher }

func (n *nonstartKnowledgeLauncher) Launch(ctx context.Context, args []string) (store.LaunchRecord, error) {
	n.args = append([]string(nil), args...)
	return store.LaunchRecord{Kind: "nonstart"}, nil
}

func TestWorkerKnowledgeNonstartStaysAvailableAndRetrievalFailsClosed(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	launcher := &nonstartKnowledgeLauncher{scriptedLauncher: scriptedLauncher{t: t, dir: dir, listOK: true}}
	h.SetLauncher(launcher)
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	root := t.TempDir()
	call := func(req protocol.Request) protocol.Response {
		t.Helper()
		response, err := protocol.Call(ctx, socket, req)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	if response := call(protocol.Request{Command: "edit-memory", Space: "work", RequestID: "memory-nonstart", Name: "notes", Text: "available but not delivered", Scope: "space"}); response.Error != "" {
		t.Fatal(response.Error)
	}
	created := call(protocol.Request{Command: "create-task", Space: "work", RequestID: "task-nonstart", Text: "Knowledge nonstart", Policy: "on-request"})
	if created.Error != "" || created.Task == nil {
		t.Fatalf("create: %+v", created)
	}
	started := call(protocol.Request{Command: "start-task", Space: "work", TaskID: created.Task.ID, RequestID: "start-nonstart", ExpectedRevision: created.Task.Revision})
	if started.Error != "" || started.Task == nil {
		t.Fatalf("start: %+v", started)
	}
	_, launchErr := protocol.Call(ctx, socket, protocol.Request{Command: "launch-worker", Space: "work", TaskID: started.Task.ID, Profile: "pin", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: root})
	if launchErr == nil || !strings.Contains(launchErr.Error(), "nonstart") {
		t.Fatalf("nonstart launch: %v", launchErr)
	}
	task, err := h.store.InspectTask(ctx, "work", started.Task.ID, 1)
	if err != nil || len(task.Intents) != 1 {
		t.Fatalf("nonstart task intents: %+v %v", task, err)
	}
	served, err := h.store.ServedSources(ctx, "work", 0, started.Task.ID, task.Intents[0].ID)
	if err != nil || len(served) != 1 {
		t.Fatalf("nonstart served rows: %+v %v", served, err)
	}
	if served[0].DeliveryState != store.ServedSourceAvailable || served[0].DeliveredAt != 0 || served[0].HandoffRef == "" {
		t.Fatalf("nonstart claimed delivered knowledge provenance: %+v", served[0])
	}
	if !strings.Contains(strings.Join(launcher.args, " "), "--label sum_knowledge="+served[0].HandoffRef) {
		t.Fatalf("HC spawn attempt did not carry the artifact reference: %v", launcher.args)
	}
	// A worker that never started can never have retrieved its handoff. Even
	// exact knowledge of the handoff reference must not manufacture delivered
	// provenance for a nonstarted attempt.
	if retrieval, retrieveErr := protocol.Call(ctx, socket, protocol.Request{Command: "retrieve-served-sources", Space: "work", TaskID: started.Task.ID, WorkIntentID: task.Intents[0].ID, HandoffRef: served[0].HandoffRef}); retrieveErr == nil {
		t.Fatalf("nonstart retrieval with exact proof was not fail-closed: %+v", retrieval)
	}
	if retrieval, retrieveErr := protocol.Call(ctx, socket, protocol.Request{Command: "retrieve-served-sources", Space: "work", TaskID: started.Task.ID, WorkIntentID: task.Intents[0].ID}); retrieveErr == nil {
		t.Fatalf("nonstart retrieval without proof was not fail-closed: %+v", retrieval)
	}
	passive, err := h.store.ServedSources(ctx, "work", 0, started.Task.ID, task.Intents[0].ID)
	if err != nil || len(passive) != 1 || passive[0].DeliveryState != store.ServedSourceAvailable || passive[0].DeliveredAt != 0 {
		t.Fatalf("nonstart retrieval manufactured delivered provenance: %+v %v", passive, err)
	}
	// The ephemeral handoff artifact is evidence of a handoff that crossed HC.
	// A definitive nonstart never crossed, so the file must be gone while the
	// immutable SQLite snapshot remains honestly available.
	if _, statErr := os.Lstat(knowledgeHandoffPath(dir, started.Task.ID, task.Intents[0].ID, served[0].HandoffRef)); !os.IsNotExist(statErr) {
		t.Fatalf("nonstart left ephemeral handoff artifact behind: %v", statErr)
	}
}

func TestApprovedWorkerServedSourceRevisionsAreImmutablePerIntent(t *testing.T) {
	t.Parallel()
	h, _ := startDomainTestHost(t)
	ctx := context.Background()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SaveProject(ctx, "work", "project-1", "repo", root, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.EditMemory(ctx, "work", "memory-1", "notes", "one", "project", root, 0, "tester", "test", 1000); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SaveSkillSource(ctx, "work", "skill-1", "review", root, "SKILL.md", 0); err != nil {
		t.Fatal(err)
	}
	launch := func(requestID, title string) (int64, int64) {
		t.Helper()
		task, err := h.store.CreateTask(ctx, "work", requestID, title, "on-request", 1000)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, 1001); err != nil {
			t.Fatal(err)
		}
		intent, err := h.store.BeginLaunch(ctx, "work", task.ID, store.LaunchSpec{Profile: "pin", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: root})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = h.prepareWorkerServedSources(ctx, "work", root, task.ID, intent.ID); err != nil {
			t.Fatal(err)
		}
		return task.ID, intent.ID
	}
	firstTask, firstIntent := launch("task-first", "first")
	if _, err := h.store.EditMemory(ctx, "work", "memory-2", "notes", "two", "project", root, 1, "tester", "test", 1002); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.EditSkillSource(ctx, "work", "skill-edit", "review", root, "two", hashSkillContent([]byte("one")), 1, "tester", "test", 1002, func(source store.SkillSource) (store.SkillWriteResult, error) {
		return writeSkillAtomically(source, "two", hashSkillContent([]byte("one")))
	}); err != nil {
		t.Fatal(err)
	}
	secondTask, secondIntent := launch("task-second", "second")
	first, err := h.store.ServedSources(ctx, "work", 0, firstTask, firstIntent)
	if err != nil || len(first) != 2 {
		t.Fatalf("first worker served sources: %+v %v", first, err)
	}
	second, err := h.store.ServedSources(ctx, "work", 0, secondTask, secondIntent)
	if err != nil || len(second) != 2 {
		t.Fatalf("second worker served sources: %+v %v", second, err)
	}
	byType := func(sources []store.ServedSource) map[string]store.ServedSource {
		result := map[string]store.ServedSource{}
		for _, source := range sources {
			result[source.SourceType] = source
		}
		return result
	}
	firstByType, secondByType := byType(first), byType(second)
	if firstByType["memory"].Revision != 1 || firstByType["skill"].Revision != 1 || secondByType["memory"].Revision != 2 || secondByType["skill"].Revision != 2 {
		t.Fatalf("worker served revisions are not immutable per intent: first=%+v second=%+v", first, second)
	}
	if firstByType["memory"].ContentHash == secondByType["memory"].ContentHash || firstByType["skill"].ContentHash == secondByType["skill"].ContentHash {
		t.Fatalf("worker served hashes did not capture the edited content: first=%+v second=%+v", first, second)
	}
}

func TestApprovedRichResultInspectionAndDeterministicExport(t *testing.T) {
	t.Parallel()
	h, socket := startDomainTestHost(t)
	ctx := context.Background()
	root := t.TempDir()
	artifact := filepath.Join(root, "report.diff")
	if err := os.WriteFile(artifact, []byte("diff --git a/x b/x\n"), 0600); err != nil {
		t.Fatal(err)
	}
	call := func(req protocol.Request) protocol.Response {
		t.Helper()
		response, err := protocol.Call(ctx, socket, req)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	if response := call(protocol.Request{Command: "save-project", Space: "work", RequestID: "project-1", Name: "repo", Root: root}); response.Error != "" {
		t.Fatal(response.Error)
	}
	createdTask := call(protocol.Request{Command: "create-task", Space: "work", RequestID: "task-1", Text: "Evidence", Policy: "on-request"})
	if createdTask.Error != "" || createdTask.Task == nil {
		t.Fatalf("create task: %+v", createdTask)
	}
	if _, err := startStoreTaskForTest(h.store, ctx, "work", createdTask.Task.ID, 1000); err != nil {
		t.Fatal(err)
	}
	intent, err := h.store.BeginLaunch(ctx, "work", createdTask.Task.ID, store.LaunchSpec{Profile: "pin", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: root})
	if err != nil {
		t.Fatal(err)
	}
	input := &store.ResultInput{Kind: "diff", Content: "inline diff", Origin: "worker:1", EvidenceClass: "checked_evidence", TaskID: createdTask.Task.ID, WorkIntentID: intent.ID, ArtifactHost: "local", ArtifactPath: artifact, Checks: []store.ResultCheck{{Name: "go test", Command: "go test ./...", Status: "pass", Summary: "ok"}}, SourceRefs: []store.SourceRef{{Path: "x.go", Line: 2, Commit: "abc"}}, ProducedBy: "worker", ProducedAt: 1000, CandidateSHA: "abc"}
	added := call(protocol.Request{Command: "add-result", Space: "work", RequestID: "result-1", ResultInput: input})
	if added.Error != "" || added.Result == nil {
		t.Fatalf("add rich result: %+v", added)
	}
	inspected := call(protocol.Request{Command: "inspect-result", Space: "work", ResultID: added.Result.ID})
	if inspected.Error != "" || inspected.ResultInspection == nil || inspected.ResultInspection.Task == nil || inspected.ResultInspection.ArtifactLocation != "host_local" || inspected.ResultInspection.ArtifactSizeBytes == 0 || inspected.ResultInspection.WorkIntent == nil || inspected.ResultInspection.WorkIntent.ID != intent.ID || !strings.Contains(inspected.ResultInspection.ArtifactPreview, "diff --git") {
		t.Fatalf("inspect result: %+v", inspected)
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err = os.WriteFile(outside, []byte("outside secret"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "artifact-link.txt")
	if err = os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	linkInput := *input
	linkInput.ArtifactPath = link
	linked, err := h.store.AddRichResult(ctx, "work", "result-link", linkInput)
	if err != nil {
		t.Fatal(err)
	}
	linkInspection, err := h.inspectResult(ctx, "work", linked.ID)
	if err != nil || !strings.Contains(linkInspection.ArtifactPreviewError, "outside authorized") || strings.Contains(linkInspection.ArtifactPreview, "outside secret") {
		t.Fatalf("symlink artifact escape was previewed: %+v %v", linkInspection, err)
	}
	largePath := filepath.Join(root, "large.txt")
	if err = os.WriteFile(largePath, []byte(strings.Repeat("x", artifactPreviewLimit+1)), 0600); err != nil {
		t.Fatal(err)
	}
	largePreview, largeTruncated, largeSize, largeErr := previewLocalArtifact(largePath, []string{root})
	if largeErr != nil || !largeTruncated || len(largePreview) != artifactPreviewLimit || largeSize != int64(artifactPreviewLimit+1) {
		t.Fatalf("artifact preview was not bounded: len=%d truncated=%t size=%d err=%v", len(largePreview), largeTruncated, largeSize, largeErr)
	}
	fifoPath := filepath.Join(root, "artifact.fifo")
	if err = unix.Mkfifo(fifoPath, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, fifoErr := previewLocalArtifact(fifoPath, []string{root}); fifoErr == nil || !strings.Contains(fifoErr.Error(), "not a regular file") {
		t.Fatalf("fifo artifact preview did not fail closed: %v", fifoErr)
	}
	exported := call(protocol.Request{Command: "export-result", Space: "work", ResultID: added.Result.ID})
	if exported.Error != "" || exported.ResultExport == nil || !strings.Contains(exported.ResultExport.Text, "evidence_class: checked_evidence") || !strings.Contains(exported.ResultExport.Text, "artifact_location: host_local") || !strings.Contains(exported.ResultExport.Text, "command: go test ./...") || !strings.Contains(exported.ResultExport.Text, "worker_intent_state:") || !strings.Contains(exported.ResultExport.Text, "artifact_size_bytes:") {
		t.Fatalf("export result: %+v", exported)
	}
	again := call(protocol.Request{Command: "export-result", Space: "work", ResultID: added.Result.ID})
	if again.ResultExport == nil || exported.ResultExport.Text != again.ResultExport.Text {
		t.Fatalf("export is not deterministic: %+v %+v", exported.ResultExport, again.ResultExport)
	}
	remoteInput := &store.ResultInput{Kind: "file", Content: "", Origin: "worker:1", TaskID: createdTask.Task.ID, WorkIntentID: intent.ID, ArtifactHost: "remote-example", ArtifactPath: "/remote/report.txt"}
	remoteAdded := call(protocol.Request{Command: "add-result", Space: "work", RequestID: "result-2", ResultInput: remoteInput})
	if remoteAdded.Error != "" {
		t.Fatal(remoteAdded.Error)
	}
	remote := call(protocol.Request{Command: "inspect-result", Space: "work", ResultID: remoteAdded.Result.ID})
	if remote.ResultInspection == nil || remote.ResultInspection.ArtifactLocation != "remote_host" || !strings.Contains(remote.ResultInspection.ArtifactPreviewError, "not opened as a local path") {
		t.Fatalf("remote artifact boundary: %+v", remote.ResultInspection)
	}
	maxInput := &store.ResultInput{Kind: "text", Content: strings.Repeat("x", 1024*1024), Origin: "worker:1", TaskID: createdTask.Task.ID, WorkIntentID: intent.ID}
	maxAdded := call(protocol.Request{Command: "add-result", Space: "work", RequestID: "result-max", ResultInput: maxInput})
	if maxAdded.Error != "" || maxAdded.Result == nil || len(maxAdded.Result.Content) != 1024*1024 {
		t.Fatalf("protocol rejected a maximum-size bounded result: %+v", maxAdded)
	}
}

func TestApprovedArtifactPreviewTruncatesBeforeIncompleteUTF8Rune(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "artifact.txt")
	content := strings.Repeat("x", artifactPreviewLimit-1) + "😀"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	preview, truncated, size, err := previewLocalArtifact(path, []string{root})
	if err != nil || !truncated || size != int64(len(content)) || len(preview) != artifactPreviewLimit-1 || !strings.HasSuffix(preview, "xxx") {
		t.Fatalf("UTF-8 boundary preview len=%d truncated=%v size=%d err=%v", len(preview), truncated, size, err)
	}
}

func TestApprovedDomainProtocolResponsesUseNonNilSlices(t *testing.T) {
	t.Parallel()
	_, socket := startDomainTestHost(t)
	ctx := context.Background()
	listed, err := protocol.Call(ctx, socket, protocol.Request{Command: "list-views", Space: "work"})
	if err != nil {
		t.Fatal(err)
	}
	assertNonNilSlices := func(response protocol.Response) []byte {
		t.Helper()
		encoded, err := json.Marshal(response)
		if err != nil {
			t.Fatal(err)
		}
		for _, null := range []string{`"views":null`, `"memories":null`, `"served_sources":null`, `"results":null`, `"spaces":null`, `"skill_sources":null`, `"projects":null`, `"connections":null`, `"connection_grants":null`, `"provider_questions":null`, `"routine_preview":null`, `"routine_views":null`, `"paused_routines":null`} {
			if strings.Contains(string(encoded), null) {
				t.Fatalf("protocol response contains a null slice: %s in %s", null, encoded)
			}
		}
		return encoded
	}
	encoded := assertNonNilSlices(listed)
	if !strings.Contains(string(encoded), `"views":[]`) || !strings.Contains(string(encoded), `"memories":[]`) || !strings.Contains(string(encoded), `"routine_views":[]`) {
		t.Fatalf("protocol response omits empty slice arrays: %s", encoded)
	}
	errored, callErr := protocol.Call(ctx, socket, protocol.Request{Command: "unknown-command", Space: "work"})
	if callErr == nil {
		t.Fatal("unknown command unexpectedly succeeded")
	}
	assertNonNilSlices(errored)
}

func TestApprovedCustomViewProtocolEvaluationAndAction(t *testing.T) {
	t.Parallel()
	_, socket := startDomainTestHost(t)
	ctx := context.Background()
	call := func(req protocol.Request) protocol.Response {
		t.Helper()
		response, err := protocol.Call(ctx, socket, req)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	created := call(protocol.Request{Command: "create-task", Space: "work", RequestID: "task-1", Text: "On call", Policy: "on-request"})
	if created.Error != "" || created.Task == nil {
		t.Fatalf("create task: %+v", created)
	}
	spec := []byte(`{"name":"on-call","title":"On call","sections":[{"source":"tasks","filters":{"lifecycles":["open","active"]},"columns":["id","title","lifecycle"],"sort":"id","limit":10}],"actions":["queue_task"]}`)
	saved := call(protocol.Request{Command: "save-custom-view", Space: "work", RequestID: "view-1", Name: "on-call", ViewSpec: spec})
	if saved.Error != "" || saved.View == nil || saved.View.Revision != 1 || saved.View.CreatedBy != "local-user" {
		t.Fatalf("save custom view: %+v", saved)
	}
	listed := call(protocol.Request{Command: "list-views", Space: "work"})
	if listed.Error != "" || len(listed.Views) != 1 {
		t.Fatalf("list views: %+v", listed)
	}
	evaluated := call(protocol.Request{Command: "evaluate-view", Space: "work", Name: "on-call"})
	if evaluated.Error != "" || evaluated.ViewEvaluation == nil || len(evaluated.ViewEvaluation.Sections) != 1 || len(evaluated.ViewEvaluation.Sections[0].Rows) != 1 {
		t.Fatalf("evaluate view: %+v", evaluated)
	}
	_, undeclaredErr := protocol.Call(ctx, socket, protocol.Request{Command: "invoke-view-action", Space: "work", Name: "on-call", Operation: "cancel_task", TaskID: created.Task.ID})
	if undeclaredErr == nil || !strings.Contains(undeclaredErr.Error(), "does not declare") {
		t.Fatalf("undeclared action was not rejected: %v", undeclaredErr)
	}
	invoked := call(protocol.Request{Command: "invoke-view-action", Space: "work", Name: "on-call", Operation: "queue_task", TaskID: created.Task.ID, RequestID: "view-action-queue-1", ExpectedRevision: created.Task.Revision})
	if invoked.Error != "" || invoked.Task == nil || invoked.Task.ID != created.Task.ID {
		t.Fatalf("invoke declared action: %+v", invoked)
	}
}

func TestApprovedSkillWritePreRenameDriftConflictPreservesExternalEdit(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "skills"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "skills", "review.md")
	if err := os.WriteFile(path, []byte("first\n"), 0640); err != nil {
		t.Fatal(err)
	}
	expected := hashSkillContent([]byte("first\n"))
	skillWritePreRenameHook = func() {
		if err := os.WriteFile(path, []byte("external\n"), 0640); err != nil {
			t.Fatalf("inject external skill edit: %v", err)
		}
	}
	t.Cleanup(func() { skillWritePreRenameHook = nil })
	result, err := writeSkillAtomically(store.SkillSource{Root: root, RelativePath: "skills/review.md"}, "second\n", expected)
	var conflict *store.ContentConflictError
	if !errors.As(err, &conflict) || conflict.ExpectedVersion != expected || conflict.CurrentVersion == expected {
		t.Fatalf("pre-rename drift did not return a typed conflict: result=%+v err=%v conflict=%#v", result, err, conflict)
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil || string(data) != "external\n" {
		t.Fatalf("external edit was overwritten after drift conflict: %q %v", data, readErr)
	}
	entries, readErr := os.ReadDir(filepath.Join(root, "skills"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".review.md.sum-") {
			t.Fatalf("temporary skill file survived drift conflict: %s", entry.Name())
		}
	}
}

func TestApprovedResultInspectionAndExportRequireOwningSpace(t *testing.T) {
	t.Parallel()
	h, socket := startDomainTestHost(t)
	ctx := context.Background()
	result, err := h.store.AddRichResult(ctx, "alpha", "result-alpha", store.ResultInput{Kind: "markdown", Content: "secret brief", Origin: "test", EvidenceClass: "operator_report"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.store.AddRichResult(ctx, "beta", "result-beta", store.ResultInput{Kind: "markdown", Content: "beta brief", Origin: "test", EvidenceClass: "operator_report"}); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"inspect-result", "export-result"} {
		if _, err = protocol.Call(ctx, socket, protocol.Request{Command: command, ResultID: result.ID}); err == nil || !strings.Contains(err.Error(), "valid space") {
			t.Fatalf("%s with empty space was not rejected: %v", command, err)
		}
		if _, err = protocol.Call(ctx, socket, protocol.Request{Command: command, Space: "beta", ResultID: result.ID}); err == nil || !strings.Contains(err.Error(), "result not found") {
			t.Fatalf("%s with foreign space was not rejected: %v", command, err)
		}
	}
	inspected, err := protocol.Call(ctx, socket, protocol.Request{Command: "inspect-result", Space: "alpha", ResultID: result.ID})
	if err != nil || inspected.ResultInspection == nil || inspected.ResultInspection.Result.Content != "secret brief" {
		t.Fatalf("owning space inspect-result: %+v %v", inspected, err)
	}
	exported, err := protocol.Call(ctx, socket, protocol.Request{Command: "export-result", Space: "alpha", ResultID: result.ID})
	if err != nil || exported.ResultExport == nil || !strings.Contains(exported.ResultExport.Text, "secret brief") {
		t.Fatalf("owning space export-result: %+v %v", exported, err)
	}
}

func TestApprovedSkillEditRestoresHostWriteWhenStoreTransactionFails(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "SKILL.md")
	if err := os.WriteFile(path, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SaveProject(ctx, "work", "project-1", "repo", root, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SaveSkillSource(ctx, "work", "skill-1", "review", root, "SKILL.md", 0); err != nil {
		t.Fatal(err)
	}
	hostDBExec(t, h, `CREATE TABLE sum_test_fail_skill_edit(flag INTEGER NOT NULL)`)
	hostDBExec(t, h, `INSERT INTO sum_test_fail_skill_edit(flag) VALUES(0)`)
	hostDBExec(t, h, `CREATE TRIGGER sum_test_fail_skill_edit_insert BEFORE INSERT ON skill_edit_requests WHEN (SELECT flag FROM sum_test_fail_skill_edit)=1 BEGIN SELECT RAISE(ABORT,'injected skill edit store failure'); END`)
	hostDBExec(t, h, `UPDATE sum_test_fail_skill_edit SET flag=1`)
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	_, err = protocol.Call(ctx, socket, protocol.Request{Command: "edit-skill", Space: "work", RequestID: "skill-edit-store-failure", Name: "review", Text: "two", ExpectedVersion: hashSkillContent([]byte("one")), ExpectedRevision: 1})
	if err == nil || !strings.Contains(err.Error(), "injected skill edit store failure") {
		t.Fatalf("injected store failure was not returned: %v", err)
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil || string(data) != "one" {
		t.Fatalf("host skill bytes were not restored after store failure: %q %v", data, readErr)
	}
	sources, err := h.store.SkillSources(ctx, "work")
	if err != nil || len(sources) != 1 || sources[0].Revision != 1 || sources[0].ContentHash != hashSkillContent([]byte("one")) {
		t.Fatalf("host skill store state changed after store failure: %+v %v", sources, err)
	}
}

func TestWorkerKnowledgeRetrievalRequiresLaunchedProof(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	scripted := &scriptedLauncher{t: t, dir: dir, listOK: true}
	h.SetLauncher(scripted)
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	root := t.TempDir()
	call := func(req protocol.Request) protocol.Response {
		t.Helper()
		response, err := protocol.Call(ctx, socket, req)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	if response := call(protocol.Request{Command: "edit-memory", Space: "work", RequestID: "memory-proof", Name: "notes", Text: "launched knowledge", Scope: "space"}); response.Error != "" {
		t.Fatal(response.Error)
	}
	created := call(protocol.Request{Command: "create-task", Space: "work", RequestID: "task-proof", Text: "Knowledge proof", Policy: "on-request"})
	if created.Error != "" || created.Task == nil {
		t.Fatalf("create: %+v", created)
	}
	started := call(protocol.Request{Command: "start-task", Space: "work", TaskID: created.Task.ID, RequestID: "start-proof", ExpectedRevision: created.Task.Revision})
	if started.Error != "" || started.Task == nil {
		t.Fatalf("start: %+v", started)
	}
	launched := call(protocol.Request{Command: "launch-worker", Space: "work", TaskID: started.Task.ID, Profile: "pin", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: root})
	if launched.Error != "" || launched.Task == nil || len(launched.Task.Intents) != 1 {
		t.Fatalf("launch: %+v", launched)
	}
	intent := launched.Task.Intents[0]
	served, err := h.store.ServedSources(ctx, "work", 0, started.Task.ID, intent.ID)
	if err != nil || len(served) != 1 || served[0].HandoffRef == "" {
		t.Fatalf("launched served rows: %+v %v", served, err)
	}
	ref := served[0].HandoffRef
	if retrieval, retrieveErr := protocol.Call(ctx, socket, protocol.Request{Command: "retrieve-served-sources", Space: "work", TaskID: started.Task.ID, WorkIntentID: intent.ID}); retrieveErr == nil {
		t.Fatalf("retrieval without proof was not fail-closed: %+v", retrieval)
	}
	if retrieval, retrieveErr := protocol.Call(ctx, socket, protocol.Request{Command: "retrieve-served-sources", Space: "work", TaskID: started.Task.ID, WorkIntentID: intent.ID, HandoffRef: ref + "forged"}); retrieveErr == nil {
		t.Fatalf("retrieval with mismatched proof was not fail-closed: %+v", retrieval)
	}
	retrieved, err := protocol.Call(ctx, socket, protocol.Request{Command: "retrieve-served-sources", Space: "work", TaskID: started.Task.ID, WorkIntentID: intent.ID, HandoffRef: ref})
	if err != nil || len(retrieved.ServedSources) != 1 || retrieved.ServedSources[0].Content != "launched knowledge" {
		t.Fatalf("proof-bearing retrieval: %+v %v", retrieved, err)
	}
	if retrieved.ServedSources[0].DeliveryState != store.ServedSourceDelivered {
		t.Fatalf("proof-bearing retrieval did not confirm delivered provenance: %+v", retrieved.ServedSources[0])
	}
	passive, err := h.store.ServedSources(ctx, "work", 0, started.Task.ID, intent.ID)
	if err != nil || len(passive) != 1 {
		t.Fatalf("passive inspection: %+v %v", passive, err)
	}
}

func TestWorkerReportResultBindingFailsClosedAtHostBoundary(t *testing.T) {
	t.Parallel()
	h, socket := startDomainTestHost(t)
	ctx := context.Background()
	root := t.TempDir()
	created, err := h.store.CreateTask(ctx, "work", "create-host-binding", "Host binding", "on-request", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = startStoreTaskForTest(h.store, ctx, "work", created.ID, 1001); err != nil {
		t.Fatal(err)
	}
	intent, err := h.store.BeginLaunch(ctx, "work", created.ID, store.LaunchSpec{Profile: "pin", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: root})
	if err != nil {
		t.Fatal(err)
	}
	unbound := &store.ResultInput{Kind: "markdown", Content: "unbound claim", Origin: "worker:test", EvidenceClass: "worker_report"}
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "add-result", Space: "work", RequestID: "host-unbound", ResultInput: unbound}); err == nil {
		t.Fatal("unbound worker_report was not refused at the host boundary")
	}
	partial := &store.ResultInput{Kind: "markdown", Content: "partial claim", Origin: "worker:test", EvidenceClass: "worker_report", TaskID: created.ID}
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "add-result", Space: "work", RequestID: "host-partial", ResultInput: partial}); err == nil {
		t.Fatal("worker_report with task but no intent was not refused at the host boundary")
	}
	defaulted := &store.ResultInput{Kind: "markdown", Content: "defaulted claim", Origin: "worker:test"}
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "add-result", Space: "work", RequestID: "host-defaulted", ResultInput: defaulted}); err == nil {
		t.Fatal("class-defaulted unbound result was not refused at the host boundary")
	}
	bound := &store.ResultInput{Kind: "markdown", Content: "honest claim", Origin: "worker:test", EvidenceClass: "worker_report", TaskID: created.ID, WorkIntentID: intent.ID}
	response, err := protocol.Call(ctx, socket, protocol.Request{Command: "add-result", Space: "work", RequestID: "host-bound", ResultInput: bound})
	if err != nil || response.Result == nil || response.Result.WorkIntentID != intent.ID {
		t.Fatalf("positively bound worker_report was not accepted: %+v %v", response, err)
	}
	independent := &store.ResultInput{Kind: "markdown", Content: "independent note", Origin: "thread:1", EvidenceClass: "operator_report"}
	response, err = protocol.Call(ctx, socket, protocol.Request{Command: "add-result", Space: "work", RequestID: "host-independent", ResultInput: independent})
	if err != nil || response.Result == nil || response.Result.EvidenceClass != "operator_report" {
		t.Fatalf("explicitly independent result was not accepted: %+v %v", response, err)
	}
	// The legacy operator path is independent evidence and keeps working.
	response, err = protocol.Call(ctx, socket, protocol.Request{Command: "add-result", Space: "work", RequestID: "host-legacy", Kind: "markdown", Text: "operator note", Origin: "thread:1"})
	if err != nil || response.Result == nil || response.Result.EvidenceClass != "operator_report" {
		t.Fatalf("legacy operator result was not honestly classified: %+v %v", response, err)
	}
}

func TestWorkerLaunchWithoutKnowledgeWritesNoHandoffEvidence(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	scripted := &scriptedLauncher{t: t, dir: dir, listOK: true}
	h.SetLauncher(scripted)
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	root := t.TempDir()
	created, err := h.store.CreateTask(ctx, "work", "create-zero-knowledge", "Zero knowledge", "on-request", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = startStoreTaskForTest(h.store, ctx, "work", created.ID, 1001); err != nil {
		t.Fatal(err)
	}
	launched, err := protocol.Call(ctx, socket, protocol.Request{Command: "launch-worker", Space: "work", TaskID: created.ID, Profile: "pin", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: root})
	if err != nil || launched.Task == nil || len(launched.Task.Intents) != 1 {
		t.Fatalf("zero-knowledge launch: %+v %v", launched, err)
	}
	intent := launched.Task.Intents[0]
	for i, arg := range scripted.args {
		if strings.Contains(arg, "sum_knowledge") {
			t.Fatalf("zero-source launch carried a knowledge label at arg %d: %v", i, scripted.args)
		}
	}
	served, err := h.store.ServedSources(ctx, "work", 0, created.ID, intent.ID)
	if err != nil || len(served) != 0 {
		t.Fatalf("zero-source launch recorded served rows: %+v %v", served, err)
	}
	if count := countFilesUnder(t, filepath.Join(dir, "knowledge-handoffs")); count != 0 {
		t.Fatalf("zero-source launch wrote %d handoff files", count)
	}
}
