package tui

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func writeEditorScript(t *testing.T, body string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "editor dir")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "editor")
	if err := exectest.WriteFile(path, []byte("#!/bin/sh\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

type editorProgramModel struct {
	model
	editor tea.Cmd
	done   bool
}

func (m editorProgramModel) Init() tea.Cmd { return m.editor }

func (m editorProgramModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.model.Update(msg)
	updated := next.(model)
	m.model = updated
	if _, ok := msg.(editorFinishedMsg); ok {
		m.done = true
		return m, tea.Quit
	}
	return m, cmd
}

func runEditorProgram(t *testing.T, m model, editor tea.Cmd) model {
	t.Helper()
	var programInput bytes.Buffer
	program := tea.NewProgram(editorProgramModel{model: m, editor: editor}, tea.WithInput(&programInput), tea.WithOutput(io.Discard), tea.WithoutRenderer())
	type outcome struct {
		model tea.Model
		err   error
	}
	result := make(chan outcome, 1)
	go func() {
		final, err := program.Run()
		result <- outcome{model: final, err: err}
	}()
	returned := outcome{}
	select {
	case returned = <-result:
	case <-time.After(5 * time.Second):
		program.Kill()
		t.Fatal("editor program did not finish")
	}
	if returned.err != nil {
		t.Fatal(returned.err)
	}
	final, ok := returned.model.(editorProgramModel)
	if !ok || !final.done {
		t.Fatalf("editor program final model %T done=%v", returned.model, final.done)
	}
	return final.model
}

func configureTestEditor(t *testing.T, script string) {
	t.Helper()
	t.Setenv("VISUAL", `"`+script+`" -u NONE`)
	t.Setenv("EDITOR", "")
}

func TestD2ComposerEditorSuccessFailureCancelAndMissingBinary(t *testing.T) {
	t.Run("success loads multiline unicode and restores declarative modes", func(t *testing.T) {
		script := writeEditorScript(t, "for file do :; done\nprintf 'edited café 🚀\\nsecond line\\n' > \"$file\"\n")
		configureTestEditor(t, script)
		input := newComposer()
		input.SetValue("original draft")
		m := model{input: input, width: 80, height: 24, surface: "Thread", replyTarget: threadReplyTarget()}
		next, editor := m.openComposerEditor()
		m = next
		if editor == nil {
			t.Fatalf("editor did not open: %s", m.notice)
		}
		final := runEditorProgram(t, m, editor)
		if final.input.Value() != "edited café 🚀\nsecond line\n" {
			t.Fatalf("edited draft %q", final.input.Value())
		}
		view := final.View()
		if !view.AltScreen || view.DisableBracketedPasteMode || !strings.Contains(final.notice, "Edited draft loaded") {
			t.Fatalf("terminal modes or notice wrong after editor: %+v notice=%q", view, final.notice)
		}
	})
	t.Run("failure preserves the prior draft even when the file changed", func(t *testing.T) {
		script := writeEditorScript(t, "for file do :; done\nprintf 'partial edit' > \"$file\"\nexit 3\n")
		configureTestEditor(t, script)
		input := newComposer()
		input.SetValue("original draft\nkeep me")
		m := model{input: input, width: 80, height: 24, surface: "Thread", replyTarget: threadReplyTarget()}
		next, editor := m.openComposerEditor()
		m = next
		if editor == nil {
			t.Fatalf("editor did not open: %s", m.notice)
		}
		final := runEditorProgram(t, m, editor)
		if final.input.Value() != "original draft\nkeep me" || !strings.Contains(final.notice, "draft preserved") {
			t.Fatalf("failure draft=%q notice=%q", final.input.Value(), final.notice)
		}
	})
	t.Run("unchanged cancel preserves the prior draft", func(t *testing.T) {
		script := writeEditorScript(t, "exit 0\n")
		configureTestEditor(t, script)
		input := newComposer()
		input.SetValue("cancel me")
		m := model{input: input, width: 80, height: 24, surface: "Thread", replyTarget: threadReplyTarget()}
		next, editor := m.openComposerEditor()
		m = next
		if editor == nil {
			t.Fatalf("editor did not open: %s", m.notice)
		}
		final := runEditorProgram(t, m, editor)
		if final.input.Value() != "cancel me" || !strings.Contains(final.notice, "without changes") {
			t.Fatalf("cancel draft=%q notice=%q", final.input.Value(), final.notice)
		}
	})
	t.Run("missing binary is honest and nonfatal", func(t *testing.T) {
		t.Setenv("VISUAL", filepath.Join(t.TempDir(), "missing-editor")+" --flag")
		t.Setenv("EDITOR", "")
		input := newComposer()
		input.SetValue("still here")
		m := model{input: input, width: 80, height: 24, surface: "Thread", replyTarget: threadReplyTarget()}
		next, editor := m.openComposerEditor()
		m = next
		if editor != nil || m.input.Value() != "still here" || !strings.Contains(m.notice, "draft preserved") {
			t.Fatalf("missing editor cmd=%v draft=%q notice=%q", editor != nil, m.input.Value(), m.notice)
		}
	})
}

func TestD2EditorTempFileIsPrivateAndRemovedAfterCallback(t *testing.T) {
	path, err := writeEditorDraft("secret draft")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("editor temp mode %o", info.Mode().Perm())
	}
	m := model{}
	next, _ := m.Update(editorFinishedMsg{path: path, target: editorTarget{kind: editorTargetComposer, original: "secret draft"}})
	m = next.(model)
	if !strings.Contains(m.notice, "without changes") {
		t.Fatalf("notice %q", m.notice)
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("editor temp file remains: %v", err)
	}
}

func TestD2BracketedPasteInsertsMultilineDraftWithoutSubmitting(t *testing.T) {
	input := newComposer()
	m := model{input: input, width: 80, height: 24, surface: "Thread", replyTarget: threadReplyTarget()}
	pasted := "/task-add pasted title on-request\nsecond pasted line café 🚀\n"
	next, cmd := m.Update(tea.PasteMsg{Content: pasted})
	m = next.(model)
	if cmd != nil || m.busy || m.pending != nil || m.input.Value() != pasted {
		t.Fatalf("paste submitted or corrupted draft: cmd=%v busy=%t value=%q", cmd != nil, m.busy, m.input.Value())
	}
}

func TestD2HostContinuesProcessingWhileEditorIsOpen(t *testing.T) {
	dir, h, done := startD2Host(t)
	defer func() { stopD2Host(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	temp := t.TempDir()
	started := filepath.Join(temp, "editor-started")
	gate := filepath.Join(temp, "editor-release")
	script := writeEditorScript(t, fmt.Sprintf("for file do :; done\ntouch %q\nwhile [ ! -f %q ]; do sleep 0.02; done\nprintf 'edited while host ran' > \"$file\"\n", started, gate))
	configureTestEditor(t, script)
	t.Setenv("SUM_TEST_EDITOR_GATE", gate)
	composer := newComposer()
	composer.SetValue("draft before editor")
	m := model{socket: socket, space: "work", outbox: filepath.Join(dir, "outbox"), input: composer, width: 80, height: 24, surface: "Thread", replyTarget: threadReplyTarget()}
	next, editor := m.openComposerEditor()
	m = next
	if editor == nil {
		t.Fatalf("editor did not open: %s", m.notice)
	}
	var input bytes.Buffer
	program := tea.NewProgram(editorProgramModel{model: m, editor: editor}, tea.WithInput(&input), tea.WithOutput(io.Discard), tea.WithoutRenderer())
	type outcome struct {
		model tea.Model
		err   error
	}
	result := make(chan outcome, 1)
	go func() {
		final, err := program.Run()
		result <- outcome{model: final, err: err}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			program.Kill()
			t.Fatal("editor did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	hostResult, err := protocol.Call(ctx, socket, protocol.Request{Command: "send", Space: "work", RequestID: "0123456789abcdef0123456789abcdef", Text: "host kept running"})
	cancel()
	if err != nil || hostResult.Receipt == nil {
		program.Kill()
		t.Fatalf("host did not process a command while the editor was open: %+v %v", hostResult, err)
	}
	if err = os.WriteFile(gate, []byte("release"), 0600); err != nil {
		program.Kill()
		t.Fatal(err)
	}
	select {
	case finished := <-result:
		if finished.err != nil {
			t.Fatal(finished.err)
		}
		final := finished.model.(editorProgramModel).model
		if final.input.Value() != "edited while host ran" {
			t.Fatalf("final editor draft %q", final.input.Value())
		}
	case <-time.After(3 * time.Second):
		program.Kill()
		t.Fatal("editor program did not resume")
	}
}

func TestD2EditorMemoryMutationUsesExpectedRevisionAndConflictIsHonest(t *testing.T) {
	dir, h, done := startD2Host(t)
	defer func() { stopD2Host(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	created, err := protocol.Call(ctx, socket, protocol.Request{Command: "edit-memory", Space: "work", RequestID: "memory-create-0000000000000001", Name: "preferences", Text: "first", Scope: "space", ExpectedRevision: 0})
	if err != nil || created.Memory == nil {
		t.Fatalf("create memory: %+v %v", created, err)
	}
	m := d2Client(socket, "work", filepath.Join(dir, "outbox"))
	m = refreshD2Client(t, m)
	if len(m.memory) != 1 {
		t.Fatalf("memory projection %+v", m.memory)
	}
	editedPath, err := writeEditorDraft("second\nwith detail")
	if err != nil {
		t.Fatal(err)
	}
	target := editorTarget{kind: editorTargetMemory, name: "preferences", scope: "space", expectedRevision: 1, original: "first"}
	next, cmd := m.handleEditorFinished(editorFinishedMsg{path: editedPath, target: target})
	m = next
	if cmd == nil || m.pending == nil {
		t.Fatalf("memory edit did not create a durable mutation: cmd=%v pending=%+v", cmd == nil, m.pending)
	}
	mutation := cmd().(response)
	if mutation.err != nil {
		t.Fatal(mutation.err)
	}
	updated, refresh := m.Update(mutation)
	m = updated.(model)
	if refresh == nil {
		t.Fatal("memory edit did not refresh")
	}
	m = driveD2Response(t, m, refresh)
	if len(m.memory) != 1 || m.memory[0].Revision != 2 || m.memory[0].Content != "second\nwith detail" {
		t.Fatalf("edited memory %+v", m.memory)
	}

	conflictPath, err := writeEditorDraft("stale overwrite")
	if err != nil {
		t.Fatal(err)
	}
	next, cmd = m.handleEditorFinished(editorFinishedMsg{path: conflictPath, target: target})
	m = next
	if cmd == nil {
		t.Fatal("stale memory edit did not create a mutation")
	}
	stale := cmd().(response)
	if stale.err == nil || !strings.Contains(stale.err.Error(), "memory revision conflict") {
		t.Fatalf("stale memory edit was not a typed conflict: %+v", stale)
	}
	updated, _ = m.Update(stale)
	m = updated.(model)
	if !strings.Contains(m.notice, "memory revision conflict") {
		t.Fatalf("conflict notice %q", m.notice)
	}
	m = refreshD2Client(t, m)
	if len(m.memory) != 1 || m.memory[0].Content != "second\nwith detail" || m.memory[0].Revision != 2 {
		t.Fatalf("conflicting edit overwrote memory: %+v", m.memory)
	}
}

func TestD2EditorSkillMutationUsesRevisionAndContentVersion(t *testing.T) {
	dir, h, done := startD2Host(t)
	defer func() { stopD2Host(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	root := t.TempDir()
	skillPath := filepath.Join(root, "SKILL.md")
	if err := os.WriteFile(skillPath, []byte("# Review\nfirst\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if result, err := protocol.Call(ctx, socket, protocol.Request{Command: "save-project", Space: "work", RequestID: "project-create-00000000000001", Name: "app", Root: root, TargetRevision: 0}); err != nil || result.Error != "" {
		t.Fatalf("save project: %+v %v", result, err)
	}
	if result, err := protocol.Call(ctx, socket, protocol.Request{Command: "save-skill-source", Space: "work", RequestID: "skill-create-000000000000001", Name: "review", Root: root, RelativePath: "SKILL.md", Scope: "space", TargetRevision: 0}); err != nil || result.Error != "" {
		t.Fatalf("save skill: %+v %v", result, err)
	}
	m := d2Client(socket, "work", filepath.Join(dir, "outbox"))
	m = refreshD2Client(t, m)
	if len(m.skills) != 1 {
		t.Fatalf("skill projection %+v", m.skills)
	}
	read := m.request(protocol.Request{Command: "read-skill", Space: "work", Name: "review"}, false)().(response)
	if read.err != nil || read.value.Skill == nil {
		t.Fatalf("read skill: %+v", read)
	}
	readModel, _ := m.Update(read)
	m = readModel.(model)
	version := m.skill.Version
	revision := m.skill.Source.Revision
	editedPath, err := writeEditorDraft("# Review\nsecond\n")
	if err != nil {
		t.Fatal(err)
	}
	target := editorTarget{kind: editorTargetSkill, name: "review", root: root, expectedRevision: revision, expectedVersion: version, original: m.skill.Content}
	next, cmd := m.handleEditorFinished(editorFinishedMsg{path: editedPath, target: target})
	m = next
	if cmd == nil || m.pending == nil {
		t.Fatalf("skill edit did not create a durable mutation: cmd=%v pending=%+v", cmd == nil, m.pending)
	}
	mutation := cmd().(response)
	if mutation.err != nil {
		t.Fatal(mutation.err)
	}
	updated, refresh := m.Update(mutation)
	m = updated.(model)
	if refresh == nil {
		t.Fatal("skill edit did not refresh")
	}
	m = driveD2Response(t, m, refresh)
	content, err := os.ReadFile(skillPath)
	if err != nil || string(content) != "# Review\nsecond\n" {
		t.Fatalf("skill file %q %v", content, err)
	}
	if len(m.skills) != 1 || m.skills[0].Revision != revision+1 {
		t.Fatalf("skill sources %+v", m.skills)
	}

	conflictPath, err := writeEditorDraft("# Review\nstale\n")
	if err != nil {
		t.Fatal(err)
	}
	next, cmd = m.handleEditorFinished(editorFinishedMsg{path: conflictPath, target: target})
	m = next
	if cmd == nil {
		t.Fatal("stale skill edit did not create a mutation")
	}
	stale := cmd().(response)
	if stale.err == nil || !strings.Contains(stale.err.Error(), "revision conflict") && !strings.Contains(stale.err.Error(), "content conflict") {
		t.Fatalf("stale skill edit was not a typed conflict: %+v", stale)
	}
	updated, _ = m.Update(stale)
	m = updated.(model)
	if !strings.Contains(m.notice, "conflict") {
		t.Fatalf("skill conflict notice %q", m.notice)
	}
	content, err = os.ReadFile(skillPath)
	if err != nil || string(content) != "# Review\nsecond\n" {
		t.Fatalf("conflicting skill edit overwrote file %q %v", content, err)
	}
}
