package tui

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/mcptest"
	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func d2Board() *store.Board {
	return &store.Board{
		Waiting: []store.WorkTask{{ID: 1, Title: "Answer the review", Lifecycle: "active", Activity: "idle", StartPolicy: "when-ready", Group: store.GroupWaiting, ReadyDecision: true, Revision: 3}},
		Backlog: []store.WorkTask{{ID: 2, Title: "Plan the migration", Lifecycle: "open", Activity: "idle", StartPolicy: "when-ready", Group: store.GroupBacklog, Revision: 1}},
		Queued:  []store.WorkTask{{ID: 3, Title: "Prepare the release", Lifecycle: "open", Activity: "idle", StartPolicy: "when-ready", Group: store.GroupQueued, Revision: 2}},
		Working: []store.WorkTask{{ID: 4, Title: "Fix the flaky test", Lifecycle: "active", Activity: "running", StartPolicy: "when-ready", Group: store.GroupWorking, Revision: 5, Writer: &store.WorkWriter{IntentID: 8, Address: "hc:worker", Claimed: true}, Intents: []store.WorkIntent{{ID: 8, State: "started", Address: "hc:worker", Account: "work-account"}}}},
		Done:    []store.WorkTask{{ID: 5, Title: "Document the result", Lifecycle: "closed", Activity: "idle", StartPolicy: "when-ready", Group: store.GroupDone, Revision: 4}},
		History: []store.WorkTask{{ID: 6, Title: "Drop the experiment", Lifecycle: "dropped", Activity: "idle", StartPolicy: "on-request", Group: store.GroupHistory, Revision: 2}},
	}
}

func TestD2NarrowAndWideViewsStayInsideTerminalBounds(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {140, 40}} {
		width, height := size[0], size[1]
		input := newComposer()
		input.SetValue("Unicode draft café  🚀\nsecond line")
		board := d2Board()
		board.Waiting[0].Title = "\u56de\u7b54 review \u9805\u76ee 🚀"
		m := model{socket: filepath.Join("runtime", "host.sock"), space: "work", input: input, width: width, height: height, surface: "Tasks", taskGroup: store.GroupWaiting, board: board, selectedTaskID: 4, activeProject: "/repo", projects: []store.Project{{Name: "sum", Root: "/repo", Revision: 1}}, replyTarget: replyTarget{kind: replyTaskDecision, taskID: 1, decisionID: 9, revision: 2}}
		m = m.reconcileSelections()
		view := m.View()
		if !view.AltScreen || !view.ReportFocus || view.DisableBracketedPasteMode {
			t.Fatalf("declarative terminal modes not enabled: %+v", view)
		}
		lines := strings.Split(view.Content, "\n")
		if len(lines) != height {
			t.Fatalf("%dx%d rendered %d lines", width, height, len(lines))
		}
		for index, line := range lines {
			if lipgloss.Width(line) >= width {
				t.Fatalf("%dx%d line %d is %d cells: %q", width, height, index, lipgloss.Width(line), line)
			}
		}
		for _, want := range []string{"space work", "host.sock", "Project sum", "Reply to Task #1 decision #9 (rev 2)", "Unicode draft café  🚀"} {
			if !strings.Contains(view.Content, want) {
				t.Fatalf("%dx%d missing %q:\n%s", width, height, want, view.Content)
			}
		}
	}
}

func TestD2TaskStateLabelsKeepDoneDroppedBlockedInterruptedAndStartingSeparate(t *testing.T) {
	cases := []struct {
		task store.WorkTask
		want string
	}{
		{task: store.WorkTask{Group: store.GroupWorking, Lifecycle: "active", Activity: "running"}, want: "running"},
		{task: store.WorkTask{Group: store.GroupWorking, Lifecycle: "active", Activity: "idle"}, want: "idle"},
		{task: store.WorkTask{Group: store.GroupQueued, Lifecycle: "active", Activity: "starting"}, want: "starting"},
		{task: store.WorkTask{Group: store.GroupBacklog, Lifecycle: "active", Activity: "interrupted"}, want: "interrupted"},
		{task: store.WorkTask{Group: store.GroupBacklog, Lifecycle: "open", Activity: "idle", Blocked: true}, want: "blocked"},
		{task: store.WorkTask{Group: store.GroupWaiting, Lifecycle: "active", Activity: "idle", ReadyDecision: true}, want: "pending-decision"},
		{task: store.WorkTask{Group: store.GroupDone, Lifecycle: "done", Activity: "idle"}, want: "done"},
		{task: store.WorkTask{Group: store.GroupHistory, Lifecycle: "done", Activity: "idle"}, want: "done"},
		{task: store.WorkTask{Group: store.GroupHistory, Lifecycle: "dropped", Activity: "idle"}, want: "dropped"},
	}
	for _, tc := range cases {
		if got := taskStateLabel(tc.task); got != tc.want {
			t.Fatalf("state label for %+v = %q, want %q", tc.task, got, tc.want)
		}
	}
}

func TestD2WideTaskLayoutSeparatesWaitingFromWorkColumns(t *testing.T) {
	m := model{width: 140, height: 40, surface: "Tasks", board: d2Board(), selectedTaskID: 4}
	m = m.reconcileSelections()
	content := m.View().Content
	if !strings.Contains(content, "Waiting on you") || !strings.Contains(content, "Answer the review") {
		t.Fatalf("waiting panel missing:\n%s", content)
	}
	header := ""
	for _, line := range strings.Split(content, "\n") {
		if strings.Contains(line, "Backlog") && strings.Contains(line, "Queued") && strings.Contains(line, "Working") {
			header = line
			break
		}
	}
	if header == "" {
		t.Fatalf("wide task columns missing:\n%s", content)
	}
	for _, want := range []string{"Plan the migration", "Prepare the release", "Fix the flaky test", "Document the result", "Drop the experiment", "Task detail #4"} {
		if !strings.Contains(content, want) {
			t.Fatalf("wide layout missing %q:\n%s", want, content)
		}
	}
}

func TestD2NarrowTaskLayoutShowsOneSwitchableGroup(t *testing.T) {
	m := model{width: 80, height: 24, surface: "Tasks", taskGroup: store.GroupBacklog, board: d2Board(), selectedTaskID: 2, bodyFocus: true}
	m = m.reconcileSelections()
	content := m.View().Content
	if !strings.Contains(content, "focused group Backlog") || !strings.Contains(content, "Plan the migration") {
		t.Fatalf("backlog group missing:\n%s", content)
	}
	if strings.Contains(content, "Fix the flaky test ·") {
		t.Fatalf("narrow layout flattened another group into the focused list:\n%s", content)
	}
	next, _ := m.Update(tea.KeyPressMsg{Code: 'l', Text: "l"})
	m = next.(model)
	if m.taskGroup != store.GroupQueued || !strings.Contains(m.View().Content, "Prepare the release") {
		t.Fatalf("group switch did not reach queued: %s\n%s", m.taskGroup, m.View().Content)
	}
}

func TestD2DraftSelectionAndReplyTargetSurviveResizeAndHostUpdates(t *testing.T) {
	input := newComposer()
	input.SetValue("keep this exact draft\n café  🚀")
	board := d2Board()
	m := model{width: 80, height: 24, surface: "Tasks", taskGroup: store.GroupWorking, board: board, selectedTaskID: 4, bodyFocus: true, input: input, replyTarget: replyTarget{kind: replyProviderQuestion, questionID: "pq_keep", providerRequestID: "pr_1", providerRequestVersion: 2}}
	next, _ := m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	m = next.(model)
	updated := d2Board()
	updated.Working[0].Revision++
	snapshot := store.Snapshot{Sequence: 9, Board: updated, Results: []store.Result{}, Projects: []store.Project{}, SkillSources: []store.SkillSource{}, Views: []store.View{}, Decisions: []store.Decision{{ID: 99, Revision: 1, Name: "new", Content: "do not steal focus"}}, ProviderQuestions: []store.ProviderQuestion{{QuestionID: "pq_new", State: "pending"}}}
	next, cmd := answerRead(t, m, response{command: "snapshot", value: protocol.Response{Snapshot: &snapshot}})
	m = next.(model)
	if cmd != nil {
		t.Fatal("snapshot unexpectedly started a command")
	}
	if m.input.Value() != "keep this exact draft\n café  🚀" {
		t.Fatalf("draft changed: %q", m.input.Value())
	}
	if m.selectedTaskID != 4 || !m.bodyFocus {
		t.Fatalf("focus changed: task %d body %t", m.selectedTaskID, m.bodyFocus)
	}
	if m.replyTarget.questionID != "pq_keep" || m.replyTarget.providerRequestVersion != 2 {
		t.Fatalf("reply target redirected: %+v", m.replyTarget)
	}
}

func TestD2MemoryDecisionCanBeTargetedAndAnsweredThroughComposer(t *testing.T) {
	m := model{width: 80, height: 24, surface: "Thread", bodyFocus: true, input: newComposer(), decisions: []store.Decision{{ID: 7, Revision: 3, TargetRevision: 4, Name: "preferences", Content: "be concise", State: "pending"}}}
	m = m.reconcileSelections()
	next, _ := m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	m = next.(model)
	if m.replyTarget.kind != replyMemoryDecision || m.replyTarget.decisionID != 7 || m.replyTarget.revision != 3 || m.bodyFocus {
		t.Fatalf("memory decision target not explicit: %+v focus=%t", m.replyTarget, m.bodyFocus)
	}
	if !strings.Contains(m.View().Content, "Reply to Decision #7 (rev 3)") {
		t.Fatalf("header does not show memory decision target:\n%s", m.View().Content)
	}
	m.input.SetValue("yes")
	requestID := "0123456789abcdef0123456789abcdef"
	req, ok, usage := m.requestForReplyTarget(m.input.Value(), requestID)
	if !ok || req.Command != "accept-memory" || req.DecisionID != 7 || req.DecisionRevision != 3 || req.TargetRevision != 4 {
		t.Fatalf("memory decision reply request %+v ok=%t usage=%q", req, ok, usage)
	}
}

func TestD2BracketedPasteAndMultilineKeysNeverSubmitPartialInput(t *testing.T) {
	m := model{input: newComposer(), width: 80, height: 24}
	paste := "first line\nsecond line café  🚀\nthird line"
	next, cmd := m.Update(tea.PasteMsg{Content: paste})
	m = next.(model)
	if cmd != nil || m.input.Value() != paste {
		t.Fatalf("paste changed composer incorrectly: cmd=%v value=%q", cmd, m.input.Value())
	}
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl})
	m = next.(model)
	if cmd != nil || !strings.HasSuffix(m.input.Value(), "\n") {
		t.Fatalf("ctrl+j did not insert a newline without submitting: cmd=%v value=%q", cmd, m.input.Value())
	}
	if m.pending != nil || m.busy {
		t.Fatalf("paste or newline submitted a host request: %+v busy=%t", m.pending, m.busy)
	}
}

func TestD2CommandPaletteFiltersAndExecutesOrdinaryKeys(t *testing.T) {
	m := model{input: newComposer(), width: 80, height: 24, surface: "Thread", board: d2Board()}
	next, _ := m.Update(tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
	m = next.(model)
	if !m.paletteOpen || !strings.Contains(m.View().Content, "Command palette") {
		t.Fatalf("palette did not open:\n%s", m.View().Content)
	}
	for _, r := range "tasks" {
		next, _ = m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = next.(model)
	}
	if !strings.Contains(m.View().Content, "Open Tasks") {
		t.Fatalf("filtered palette missing Open Tasks:\n%s", m.View().Content)
	}
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	if m.paletteOpen || m.surface != "Tasks" || cmd == nil || !m.bodyFocus {
		t.Fatalf("palette action did not open Tasks: surface=%s open=%t focus=%t cmd=%v", m.surface, m.paletteOpen, m.bodyFocus, cmd)
	}
}

func TestD2EditorSuccessFailureCancelAndMissingBinaryPreserveDrafts(t *testing.T) {
	original := "original multiline draft\nkeep me"
	for _, tc := range []struct {
		name     string
		content  string
		err      error
		expected string
	}{
		{name: "success", content: "edited\n café  🚀", expected: "edited\n café  🚀"},
		{name: "failure", content: "corrupt edit", err: errors.New("exit status 1"), expected: original},
		{name: "unchanged cancel", content: original, expected: original},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := newComposer()
			input.SetValue(original)
			m := model{input: input, width: 80, height: 24}
			path, err := writeEditorDraft(original)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(path, []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			next, cmd := m.Update(editorFinishedMsg{path: path, target: editorTarget{kind: editorTargetComposer, original: original}, err: tc.err})
			m = next.(model)
			if cmd != nil {
				t.Fatal("composer editor completion started a host command")
			}
			if m.input.Value() != tc.expected {
				t.Fatalf("draft after editor = %q, want %q", m.input.Value(), tc.expected)
			}
			if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
				t.Fatalf("temporary editor file was not removed: %v", statErr)
			}
		})
	}
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", filepath.Join(t.TempDir(), "missing-editor"))
	input := newComposer()
	input.SetValue(original)
	m := model{input: input, width: 80, height: 24}
	next, cmd := m.openComposerEditor()
	m = next
	if cmd != nil || m.input.Value() != original || !strings.Contains(m.notice, "draft preserved") {
		t.Fatalf("missing editor was not an honest non-fatal notice: cmd=%v notice=%q draft=%q", cmd, m.notice, m.input.Value())
	}
}

func TestD2EditorMemoryAndSkillRequestsKeepOptimisticIdentity(t *testing.T) {
	outbox := filepath.Join(t.TempDir(), "outbox")
	path, err := writeEditorDraft("before")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("after"), 0600); err != nil {
		t.Fatal(err)
	}
	m := model{space: "work", outbox: outbox, input: newComposer(), width: 80, height: 24}
	next, cmd := m.Update(editorFinishedMsg{path: path, target: editorTarget{kind: editorTargetMemory, name: "notes", scope: "project", projectRoot: "/repo", expectedRevision: 7, original: "before"}})
	m = next.(model)
	if cmd == nil || m.pending == nil || m.pending.Command != "edit-memory" || m.pending.ExpectedRevision != 7 || m.pending.Scope != "project" || m.pending.ProjectRoot != "/repo" || m.pending.Text != "after" {
		t.Fatalf("memory edit did not become a guarded durable request: cmd=%v pending=%+v", cmd, m.pending)
	}
	if m.input.Value() != "" {
		t.Fatal("memory edit unexpectedly modified the composer draft")
	}
}

func TestSplitEditorCommandSupportsFlagsAndQuotedPaths(t *testing.T) {
	parts, ok := splitEditorCommand(`"/Applications/My Editor/bin/editor" --wait -u NONE`)
	if !ok || len(parts) != 4 || parts[0] != "/Applications/My Editor/bin/editor" || parts[1] != "--wait" || parts[3] != "NONE" {
		t.Fatalf("quoted editor split: %#v %t", parts, ok)
	}
	if _, ok = splitEditorCommand(`vim -u "unterminated`); ok {
		t.Fatal("unterminated quote parsed")
	}
}

type d2Backend struct {
	run func(context.Context, engine.Attempt, func(engine.Event) (string, error)) (engine.Outcome, error)
}

func (b d2Backend) Dispatch(ctx context.Context, attempt engine.Attempt, emit func(engine.Event) (string, error)) (engine.Outcome, error) {
	return b.run(ctx, attempt, emit)
}
func (d2Backend) Cancel(context.Context, engine.Attempt) error { return engine.ErrUncertain }
func (d2Backend) Reconcile(context.Context, engine.Attempt) (engine.Outcome, error) {
	return engine.Outcome{}, engine.ErrUncertain
}

func pressD2Key(t *testing.T, m model, key tea.KeyPressMsg) model {
	t.Helper()
	next, _ := m.Update(key)
	return next.(model)
}

func pressD2TextKeys(t *testing.T, m model, text string) model {
	t.Helper()
	for _, r := range text {
		m = pressD2Key(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	return m
}

func refreshD2ClientUntil(t *testing.T, m model, ready func(model) bool) model {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m = refreshD2Client(t, m)
		if ready(m) {
			return m
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for projection; last state decisions=%+v memory=%+v attempts=%+v", m.decisions, m.memory, m.attempts)
	return m
}

func openD2SurfaceWithPalette(t *testing.T, m model, filter string) model {
	t.Helper()
	m = pressD2Key(t, m, tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
	if !m.paletteOpen {
		t.Fatal("palette did not open")
	}
	m = pressD2TextKeys(t, m, filter)
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	if cmd == nil {
		t.Fatalf("palette action for %q produced no host command: %s", filter, m.notice)
	}
	return driveD2Response(t, m, cmd)
}

func startD2Host(t *testing.T) (string, *host.Host, chan error) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sum-tui-d2-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	h, err := host.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	return dir, h, done
}

func stopD2Host(t *testing.T, h *host.Host, done chan error) {
	t.Helper()
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func d2Client(socket, space, outbox string) model {
	input := newComposer()
	return model{socket: socket, space: space, outbox: outbox, input: input, width: 100, height: 30, surface: "Thread", replyTarget: threadReplyTarget(), taskGroup: store.GroupWaiting}
}

// driveD2Response delivers cmd's host response and returns the model as that
// response alone leaves it: it never runs a host request the model sends in
// reply, so a test checks the screen before anything that request would
// change (see dropFollowUps).
func driveD2Response(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	if cmd == nil {
		t.Fatal("expected host command")
	}
	msg := cmd()
	response, ok := msg.(response)
	if !ok {
		t.Fatalf("host command returned %T", msg)
	}
	next, _ := m.Update(response)
	return dropFollowUps(m, next.(model))
}

// dropFollowUps abandons the connection-state reads after sent or newly
// wanted in reply to the response that turned before into after, since the
// d2 tests never run the requests a model sends in reply. A read sent and
// never answered would otherwise hold the read slot, and the test's next
// read would wait behind it forever.
func dropFollowUps(before, after model) model {
	if after.reads.inFlight && after.reads.token != before.reads.token {
		after.reads.inFlight = false
	}
	for kind := range readKinds {
		if after.reads.wanted[kind] && !before.reads.wanted[kind] {
			after.reads.drop(kind)
		}
	}
	return after
}

func refreshD2Client(t *testing.T, m model) model {
	t.Helper()
	m, cmd := m.snapshot()
	return driveD2Response(t, m, cmd)
}

func submitD2Text(t *testing.T, m model, text string) model {
	t.Helper()
	m.bodyFocus = false
	m.input.SetValue(text)
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	if cmd == nil {
		t.Fatalf("no host command for %q: %s", text, m.notice)
	}
	for cmd != nil {
		msg := cmd()
		result, ok := msg.(response)
		if !ok {
			t.Fatalf("host command returned %T", msg)
		}
		if result.err != nil {
			t.Fatalf("host command for %q failed: %v", text, result.err)
		}
		next, follow := m.Update(result)
		m = next.(model)
		cmd = follow
	}
	return m
}

func TestD2TwoClientsReconnectSnapshotAndDetachedMutationRecovery(t *testing.T) {
	dir, h, done := startD2Host(t)
	defer func() { stopD2Host(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	a := d2Client(socket, "work", filepath.Join(dir, "outbox-a"))
	b := d2Client(socket, "work", filepath.Join(dir, "outbox-b"))
	a = refreshD2Client(t, a)
	b = refreshD2Client(t, b)
	if a.sequence != b.sequence {
		t.Fatalf("initial sequences differ: %d != %d", a.sequence, b.sequence)
	}

	a = submitD2Text(t, a, "client A authoritative mutation")
	a = refreshD2Client(t, a)
	if len(a.messages) != 1 || a.sequence == 0 {
		t.Fatalf("client A mutation missing: messages=%+v sequence=%d", a.messages, a.sequence)
	}

	next, _ := b.Update(pollResponse{err: errors.New("dial unix host.sock: connect: connection refused")})
	b = next.(model)
	if !b.disconnectSeen || !strings.Contains(b.View().Content, "OFFLINE") {
		t.Fatalf("client B did not show explicit offline state:\n%s", b.View().Content)
	}
	b.input.SetValue("client B detached mutation")
	next, cmd := b.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	b = next.(model)
	if cmd == nil || b.pending == nil {
		t.Fatal("detached mutation was not first recorded in the outbox")
	}
	requestID := b.pending.RequestID
	next, cmd = b.Update(response{err: errors.New("dial unix host.sock: connect: connection refused"), send: true, mutation: true, command: "send", interactive: true})
	b = next.(model)
	if cmd != nil || b.pending == nil || b.pending.RequestID != requestID || b.detachedMutation == "" || strings.Contains(b.View().Content, "client B detached mutation\n") {
		t.Fatalf("detached mutation was not kept unacknowledged: pending=%+v detached=%q", b.pending, b.detachedMutation)
	}

	b = refreshD2Client(t, b)
	if b.sequence != a.sequence || len(b.messages) != 1 || b.messages[0].Text != "client A authoritative mutation" {
		t.Fatalf("reconnect snapshot lost authoritative state: sequence=%d messages=%+v", b.sequence, b.messages)
	}
	if b.pending == nil || b.pending.RequestID != requestID {
		t.Fatal("snapshot discarded the detached mutation retry")
	}
	next, retry := b.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	b = next.(model)
	if retry == nil {
		t.Fatal("Ctrl+R did not retry the detached mutation")
	}
	result := retry().(response)
	if result.err != nil {
		t.Fatal(result.err)
	}
	next, afterSend := b.Update(result)
	b = next.(model)
	if afterSend == nil {
		t.Fatal("acknowledged retry did not refresh")
	}
	b = driveD2Response(t, b, afterSend)
	count := 0
	for _, message := range b.messages {
		if message.Text == "client B detached mutation" {
			count++
		}
	}
	if count != 1 || b.pending != nil {
		t.Fatalf("detached mutation was not applied exactly once: count=%d pending=%+v messages=%+v", count, b.pending, b.messages)
	}
}

func TestD2ReconnectPollReportsSequenceGapAndSnapshotRestoresProjection(t *testing.T) {
	dir, h, done := startD2Host(t)
	defer func() { stopD2Host(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	m := d2Client(socket, "work", filepath.Join(dir, "outbox"))
	m = refreshD2Client(t, m)
	m.sequence = 1 << 40
	msg := m.poll()().(pollResponse)
	if msg.err != nil || msg.updates == nil || !msg.updates.Resnapshot {
		t.Fatalf("sequence-ahead cursor did not request resnapshot: %+v %v", msg.updates, msg.err)
	}
	m, read := pollReads(t, m, msg)
	if read == nil || m.sequence != 0 {
		t.Fatalf("resnapshot did not reset cursor before restoring: sequence=%d read=%v", m.sequence, read != nil)
	}
	m = settleReads(t, m, read)
	if m.sequence == 1<<40 || m.disconnectSeen {
		t.Fatalf("snapshot recovery failed: sequence=%d disconnected=%t", m.sequence, m.disconnectSeen)
	}
}

func TestD2StaleProviderQuestionAnswerIsRefusedWithoutDoubleApply(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-tui-d2-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ctx := context.Background()
	ledger := mcptest.NewLedger()
	fake := mcptest.NewNotion()
	fake.Hook = ledger.Hook
	t.Cleanup(fake.Close)
	spec := store.ConnectionSpec{Provider: "notion", AccountID: "acct-1", AccountLabel: "Research", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: fake.URL(), SupportedActions: []string{"notion.update_page"}, EventCapabilities: []string{}}
	databasePath := filepath.Join(dir, "state.sqlite")
	databaseFile, err := os.OpenFile(databasePath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err = databaseFile.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := database.RegisterConnection(ctx, spec, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	question, created, err := database.RaiseProviderQuestion(ctx, store.ProviderQuestionInput{ConnectionID: connection.ConnectionID, ProviderRequestID: "provider-request-1", ProviderRequestVersion: 1, ProviderAction: "notion.confirm_write", Target: jsontext.Value(`{"page_id":"page-1"}`), Choices: []string{"allow", "decline"}, PriorCompletedStepReceipts: jsontext.Value(`[]`)}, time.Now().UnixMilli())
	if err != nil || !created {
		t.Fatalf("raise provider question: %+v created=%t err=%v", question, created, err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	h, err := host.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { stopD2Host(t, h, done) }()
	seedD2Credential(t, dir, connection)
	socket := filepath.Join(dir, "host.sock")
	inspectedConnection, err := protocol.Call(ctx, socket, protocol.Request{Command: "inspect-connection", Space: "work", ConnectionID: connection.ConnectionID})
	if err != nil || inspectedConnection.Connection == nil || inspectedConnection.CredentialState == "" {
		t.Fatalf("inspect-connection did not include custody state: %+v %v", inspectedConnection, err)
	}

	a := d2Client(socket, "work", filepath.Join(dir, "outbox-a"))
	b := d2Client(socket, "work", filepath.Join(dir, "outbox-b"))
	a = refreshD2Client(t, a)
	b = refreshD2Client(t, b)
	if len(a.questions) != 1 || len(b.questions) != 1 || b.questions[0].State != "pending" {
		t.Fatalf("clients did not project the pending question: A=%+v B=%+v", a.questions, b.questions)
	}
	nextModel, cmd := a.settleSelectedQuestion("allow")
	a = nextModel
	if cmd == nil {
		t.Fatal("client A did not create a settlement command")
	}
	settled := cmd().(response)
	if settled.err != nil {
		t.Fatal(settled.err)
	}
	next, afterSettle := a.Update(settled)
	a = next.(model)
	if afterSettle == nil {
		t.Fatal("client A settlement did not refresh")
	}
	a = driveD2Response(t, a, afterSettle)
	if len(a.questions) != 1 || a.questions[0].State != "allowed" {
		t.Fatalf("client A settlement missing: %+v", a.questions)
	}

	nextModel, cmd = b.settleSelectedQuestion("allow")
	b = nextModel
	if cmd == nil {
		t.Fatal("client B did not create a stale settlement command")
	}
	stale := cmd().(response)
	if stale.err == nil || !strings.Contains(stale.err.Error(), "already settled") {
		t.Fatalf("stale settlement was not refused: %+v", stale)
	}
	next, _ = b.Update(stale)
	b = next.(model)
	if !strings.Contains(b.notice, "already settled") || b.pending != nil {
		t.Fatalf("client B did not display the honest refusal and clear the answered outbox: notice=%q pending=%+v", b.notice, b.pending)
	}
	b = refreshD2Client(t, b)
	if len(b.questions) != 1 || b.questions[0].State != "allowed" || b.questions[0].SettledChoice != "allow" {
		t.Fatalf("client B did not reconcile the single authoritative settlement: %+v", b.questions)
	}
	if b.questions[0].SettlementIdempotencyKey == "" {
		t.Fatalf("settlement projection is not authoritative: %+v", b.questions[0])
	}
}

func TestD2SavedCustomViewKeyboardEditInvokeAndRestartReopen(t *testing.T) {
	dir, h, done := startD2Host(t)
	defer func() { stopD2Host(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	created, err := protocol.Call(ctx, socket, protocol.Request{Command: "create-task", Space: "work", RequestID: "view-task-00000000000000001", Text: "Triage the on-call page", Policy: "on-request"})
	if err != nil || created.Task == nil {
		t.Fatalf("create task: %+v %v", created, err)
	}
	taskID := created.Task.ID
	m := d2Client(socket, "work", filepath.Join(dir, "outbox-a"))
	m = refreshD2Client(t, m)
	spec := store.CustomViewSpec{
		Name: "on-call", Title: "On call",
		Sections: []store.ViewSectionSpec{{Source: "tasks", Title: "Backlog", Filters: store.ViewFilters{Group: store.GroupBacklog}, Columns: []string{"id", "title", "group", "revision"}, Sort: "id", Limit: 10}},
		Actions:  []string{"queue_task"},
	}
	encoded, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	m = submitD2Text(t, m, "/view-custom-save on-call 0 "+string(encoded))
	m = refreshD2Client(t, m)
	if len(m.views) != 1 || m.views[0].Name != "on-call" || m.views[0].Revision != 1 {
		t.Fatalf("saved view projection: %+v", m.views)
	}
	m.surface = "Views"
	m.bodyFocus = true
	m = m.reconcileSelections()
	next, cmd := m.evaluateSelectedView()
	m = next
	if cmd == nil {
		t.Fatal("evaluate did not call the host")
	}
	evaluated := cmd().(response)
	if evaluated.err != nil {
		t.Fatal(evaluated.err)
	}
	nextModel, _ := m.Update(evaluated)
	m = nextModel.(model)
	if m.viewEvaluation == nil || len(m.viewEvaluation.Sections) != 1 || len(m.viewEvaluation.Sections[0].Rows) != 1 {
		t.Fatalf("view evaluation: %+v", m.viewEvaluation)
	}
	if rowID, ok := strictNumberCell(m.viewEvaluation.Sections[0].Rows[0], "id"); !ok || rowID != taskID {
		t.Fatalf("view row: %+v", m.viewEvaluation.Sections[0].Rows[0])
	}

	next, cmd = m.invokeSelectedViewAction()
	m = next
	if cmd == nil || m.pending == nil {
		t.Fatalf("view action did not create a durable mutation: cmd=%v pending=%+v", cmd == nil, m.pending)
	}
	action := cmd().(response)
	if action.err != nil {
		t.Fatal(action.err)
	}
	updated, refresh := m.Update(action)
	m = updated.(model)
	if refresh == nil {
		t.Fatal("view action did not refresh")
	}
	m = driveD2Response(t, m, refresh)
	task := findTask(m.board, taskID)
	if task == nil || task.Group != store.GroupQueued {
		t.Fatalf("view action did not queue through built-in authority: %+v board=%+v", task, m.board)
	}

	spec.Title = "On call edited"
	encoded, err = json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	m = submitD2Text(t, m, "/view-custom-save on-call 1 "+string(encoded))
	m = refreshD2Client(t, m)
	if len(m.views) != 1 || m.views[0].Revision != 2 || m.views[0].Title != "On call edited" {
		t.Fatalf("edited view projection: %+v", m.views)
	}
	created, err = protocol.Call(ctx, socket, protocol.Request{Command: "create-task", Space: "work", RequestID: "view-task-00000000000000002", Text: "Still waiting in backlog", Policy: "on-request"})
	if err != nil || created.Task == nil {
		t.Fatalf("create restart-visible task: %+v %v", created, err)
	}

	stopD2Host(t, h, done)
	h, err = host.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done = make(chan error, 1)
	go func() { done <- h.Serve() }()
	second := d2Client(socket, "work", filepath.Join(dir, "outbox-b"))
	second = refreshD2Client(t, second)
	if len(second.views) != 1 || second.views[0].Revision != 2 || second.views[0].Spec.Actions[0] != "queue_task" {
		t.Fatalf("second client did not reopen the saved view after restart: %+v", second.views)
	}
	second.surface = "Views"
	second = second.reconcileSelections()
	next, cmd = second.evaluateSelectedView()
	second = next
	if cmd == nil {
		t.Fatal("second client evaluate did not call the host")
	}
	evaluated = cmd().(response)
	if evaluated.err != nil {
		t.Fatal(evaluated.err)
	}
	nextModel, _ = second.Update(evaluated)
	second = nextModel.(model)
	if second.viewEvaluation == nil || len(second.viewEvaluation.Sections[0].Rows) != 1 {
		t.Fatalf("second client evaluation after restart: %+v", second.viewEvaluation)
	}
}

func TestD2StaleMemoryDecisionAnswerIsRefusedWithoutDoubleApply(t *testing.T) {
	dir, h, done := startD2Host(t)
	defer func() { stopD2Host(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	a := d2Client(socket, "work", filepath.Join(dir, "outbox-a"))
	b := d2Client(socket, "work", filepath.Join(dir, "outbox-b"))
	a = refreshD2Client(t, a)
	b = refreshD2Client(t, b)
	a = submitD2Text(t, a, `/memory-propose {"name":"preferences","content":" concise answers ","revision":0}`)
	a = refreshD2Client(t, a)
	b = refreshD2Client(t, b)
	if len(a.decisions) != 1 || len(b.decisions) != 1 {
		t.Fatalf("clients did not project the pending decision: A=%+v B=%+v", a.decisions, b.decisions)
	}
	next, cmd := a.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
	a = next.(model)
	if cmd == nil {
		t.Fatal("client A did not answer the decision")
	}
	accepted := cmd().(response)
	if accepted.err != nil {
		t.Fatal(accepted.err)
	}
	updated, refresh := a.Update(accepted)
	a = updated.(model)
	if refresh == nil {
		t.Fatal("client A answer did not refresh")
	}
	a = driveD2Response(t, a, refresh)
	if len(a.memory) != 1 || a.memory[0].Revision != 1 {
		t.Fatalf("client A memory after accept: %+v", a.memory)
	}

	next, cmd = b.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
	b = next.(model)
	if cmd == nil {
		t.Fatal("client B did not attempt the stale answer")
	}
	stale := cmd().(response)
	if stale.err == nil || !strings.Contains(stale.err.Error(), "stale") {
		t.Fatalf("stale memory decision was not refused: %+v", stale)
	}
	updated, _ = b.Update(stale)
	b = updated.(model)
	if !strings.Contains(b.notice, "stale") {
		t.Fatalf("client B did not display the stale refusal: %q", b.notice)
	}
	b = refreshD2Client(t, b)
	if len(b.memory) != 1 || b.memory[0].Revision != 1 || b.memory[0].Content != " concise answers " {
		t.Fatalf("stale answer double-applied memory: %+v", b.memory)
	}
}

func TestD2LongHostProjectAndReplyTargetRemainVisibleInHeader(t *testing.T) {
	longRoot := "/" + strings.Repeat("project-root-", 20) + "repository"
	longTarget := replyTarget{kind: replyProviderQuestion, questionID: "provider-question-" + strings.Repeat("x", 80), providerRequestID: "provider-request", providerRequestVersion: 12}
	m := model{
		width: 80, height: 24, surface: "Results", socket: "/" + strings.Repeat("socket-dir-", 16) + "host.sock", space: "work",
		projects: []store.Project{{Name: "sum", Root: longRoot, Revision: 1}}, activeProject: longRoot, replyTarget: longTarget,
	}
	content := m.View().Content
	lines := strings.Split(content, "\n")
	if len(lines) != 24 {
		t.Fatalf("line count %d", len(lines))
	}
	for index, line := range lines {
		if lipgloss.Width(line) >= 80 {
			t.Fatalf("line %d exceeds narrow terminal: width=%d %q", index, lipgloss.Width(line), line)
		}
	}
	if !strings.Contains(lines[0], "host.sock") || !strings.Contains(lines[0], "connecting") {
		t.Fatalf("host or connection state was truncated out of header: %q", lines[0])
	}
	if !strings.Contains(lines[1], "Project sum") || !strings.Contains(lines[1], "Reply to Provider Question") || !strings.Contains(lines[1], "(v12)") {
		t.Fatalf("project or reply target was truncated out of header: %q", lines[1])
	}
	if !strings.Contains(lines[2], "[Results]") {
		t.Fatalf("current surface missing from narrow navigation: %q", lines[2])
	}
}

func TestD2KeyboardResultInspectionAndExportShowLinksEvidenceAndArtifactBoundary(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-tui-d2-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ctx := context.Background()
	root := t.TempDir()
	artifact := filepath.Join(root, "change.diff")
	if err = os.WriteFile(artifact, []byte("diff --git a/x.go b/x.go\n+fmt.Println()\n"), 0600); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(dir, "state.sqlite")
	databaseFile, err := os.OpenFile(databasePath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err = databaseFile.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = database.SaveProject(ctx, "work", "project-1", "repo", root, 0); err != nil {
		t.Fatal(err)
	}
	task, err := database.CreateTask(ctx, "work", "result-task-000000000000001", "Produce checked evidence", "on-request", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if task, err = database.StartTaskGuarded(ctx, "work", task.ID, 1001, store.TaskMutationGuard{RequestID: "d2-start-task-1", ExpectedRevision: task.Revision}); err != nil {
		t.Fatal(err)
	}
	intent, err := database.BeginLaunch(ctx, "work", task.ID, store.LaunchSpec{Profile: "pin", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: root})
	if err != nil {
		t.Fatal(err)
	}
	result, err := database.AddRichResult(ctx, "work", "result-rich-00000000000001", store.ResultInput{
		Kind: "diff", Content: "diff --git inline\n", Origin: "worker:1", EvidenceClass: "checked_evidence",
		TaskID: task.ID, WorkIntentID: intent.ID, ArtifactHost: "local", ArtifactPath: artifact,
		Checks:     []store.ResultCheck{{Name: "go test", Command: "go test ./...", Status: "pass", Summary: "ok"}},
		SourceRefs: []store.SourceRef{{Path: "x.go", Line: 2, Commit: "abc"}},
		ProducedBy: "worker", ProducedAt: 1002, CandidateSHA: "abc",
	})
	if err != nil {
		t.Fatal(err)
	}
	remote, err := database.AddRichResult(ctx, "work", "result-remote-000000000001", store.ResultInput{Kind: "file", Origin: "worker:1", TaskID: task.ID, WorkIntentID: intent.ID, ArtifactHost: "remote-example", ArtifactPath: "/remote/report.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	h, err := host.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { stopD2Host(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	listed, err := protocol.Call(ctx, socket, protocol.Request{Command: "list-results", Space: "work"})
	if err != nil || len(listed.Results) != 2 || listed.Results[0].ID != remote.ID || listed.Results[1].ID != result.ID {
		t.Fatalf("list-results projection order: %+v %v", listed.Results, err)
	}
	m := d2Client(socket, "work", filepath.Join(dir, "outbox"))
	m = refreshD2Client(t, m)
	m.surface = "Results"
	m.bodyFocus = true
	m.width = 80
	m.height = 24
	m = m.reconcileSelections()
	m.selectedResultID = result.ID
	next, cmd := m.inspectSelectedResult()
	m = next
	if cmd == nil {
		t.Fatal("Enter inspection did not call the host")
	}
	m = driveD2Response(t, m, cmd)
	if m.resultInspection == nil || m.resultInspection.Task == nil || m.resultInspection.WorkIntent == nil || m.resultInspection.ArtifactLocation != "host_local" {
		t.Fatalf("local result inspection incomplete: %+v", m.resultInspection)
	}
	rendered := strings.Join(m.renderResults(78), "\n")
	for _, want := range []string{"evidence checked_evidence", "Linked task", "Linked worker intent", "go test", "host_local", "Artifact preview"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("local result rendering missing %q:\n%s", want, rendered)
		}
	}
	next, cmd = m.exportSelectedResult()
	m = next
	if cmd == nil {
		t.Fatal("export did not call the host")
	}
	m = driveD2Response(t, m, cmd)
	if m.resultExport == nil || !strings.Contains(m.resultExport.Text, "worker_intent_state:") || !strings.Contains(m.resultExport.Text, "artifact_location: host_local") || !strings.Contains(m.resultExport.Text, "command: go test ./...") {
		t.Fatalf("export incomplete: %+v", m.resultExport)
	}

	m.selectedResultID = remote.ID
	next, cmd = m.inspectSelectedResult()
	m = next
	m = driveD2Response(t, m, cmd)
	if m.resultInspection == nil || m.resultInspection.ArtifactLocation != "remote_host" || !strings.Contains(m.resultInspection.ArtifactPreviewError, "not opened as a local path") {
		t.Fatalf("remote artifact boundary missing: %+v", m.resultInspection)
	}
	rendered = strings.Join(m.renderResults(78), "\n")
	if !strings.Contains(rendered, "Remote artifact boundary: not opened as a local path") {
		t.Fatalf("remote boundary not rendered:\n%s", rendered)
	}
}

func TestD2ProviderQuestionQuickKeysUseExactOperationChoiceOrRefuseToGuess(t *testing.T) {
	question := store.ProviderQuestion{QuestionID: "pq", ProviderRequestID: "pr", ProviderRequestVersion: 2, State: "pending", Choices: []string{"allow", "decline"}}
	m := model{questions: []store.ProviderQuestion{question}, selectedQuestionID: "pq", outbox: filepath.Join(t.TempDir(), "outbox")}
	_, cmd := m.settleSelectedQuestion("decline")
	if cmd == nil {
		t.Fatalf("decline did not produce a command: %s", m.notice)
	}
	choice, ok := providerQuestionChoice(question, "decline")
	if !ok || choice != "decline" {
		t.Fatalf("decline choice %q ok=%t", choice, ok)
	}
	ambiguous := question
	ambiguous.Choices = []string{"once", "always"}
	choice, ok = providerQuestionChoice(ambiguous, "decline")
	if ok || choice != "" {
		t.Fatalf("ambiguous decline guessed %q", choice)
	}
}

func TestD2ProviderQuestionBareDeclineReplyDoesNotReuseAllowChoice(t *testing.T) {
	m := model{replyTarget: replyTarget{kind: replyProviderQuestion, questionID: "pq", providerRequestID: "pr", providerRequestVersion: 2, choice: "allow"}}
	req, ok, usage := m.requestForReplyTarget("decline", "0123456789abcdef0123456789abcdef")
	if !ok || req.QuestionOperation != "decline" || req.Choice != "decline" {
		t.Fatalf("bare decline reply %+v ok=%t usage=%q", req, ok, usage)
	}
}

func TestD2UsageRemainderLabelsUnknownExhaustedAndActiveWithoutInventingCapacity(t *testing.T) {
	unknown := &store.Selection{}
	if got := remainderSummary(unknown); !strings.Contains(got, "unknown") || strings.Contains(got, "zero") || strings.Contains(got, "unlimited") {
		t.Fatalf("missing remainder was not honestly unknown: %q", got)
	}
	active := &store.Selection{Remainder: json.RawMessage(`[{"outcome":"selected","remaining":"12","unit":"requests","account_binding":"work","source_context":"test"}]`)}
	if got := remainderSummary(active); !strings.Contains(got, "active work 12 requests") {
		t.Fatalf("active remainder: %q", got)
	}
	exhausted := &store.Selection{Remainder: json.RawMessage(`[{"outcome":"selected","remaining":"0","unit":"requests","account_binding":"work","exhausted":true}]`)}
	if got := remainderSummary(exhausted); !strings.Contains(got, "exhausted work") {
		t.Fatalf("exhausted remainder: %q", got)
	}
	unknownRemainder := &store.Selection{Remainder: json.RawMessage(`[{"outcome":"selected","account_binding":"work","remaining_unknown":true}]`)}
	if got := remainderSummary(unknownRemainder); !strings.Contains(got, "unknown work") || strings.Contains(got, "unlimited") {
		t.Fatalf("unknown remainder invented capacity: %q", got)
	}
}

func TestD2PrepareCloseCreatesOneParseableCommandRatherThanAppendingToDraft(t *testing.T) {
	m := model{input: newComposer(), board: d2Board(), selectedTaskID: 1}
	m.input.SetValue("unfinished thread draft")
	next, _ := m.prepareCloseTask()
	if text := next.input.Value(); text != "unfinished thread draft" {
		t.Fatalf("close preparation appended to or replaced the draft: %q", text)
	}
	m.input.SetValue("")
	next, _ = m.prepareCloseTask()
	text := next.input.Value()
	if text != "/task-close 1 local-user " {
		t.Fatalf("close preparation is not a single parseable command: %q", text)
	}
	if req, ok := taskRequest("work", text+"evidence from inspection", "id"); !ok || req.Command != "close-task" || req.TaskID != 1 || req.Authority != "local-user" {
		t.Fatalf("prepared close command did not parse: %+v ok=%t", req, ok)
	}
}

func TestD2ActiveProjectFiltersEffectiveMemoryAndSkillSources(t *testing.T) {
	projectA := filepath.Join(t.TempDir(), "a")
	projectB := filepath.Join(t.TempDir(), "b")
	m := model{
		activeProject: projectA,
		memory: []store.Memory{
			{Name: "space", Scope: "space", Revision: 1},
			{Name: "a", Scope: "project", ProjectRoot: projectA, Revision: 2},
			{Name: "b", Scope: "project", ProjectRoot: projectB, Revision: 3},
		},
		skills: []store.SkillSource{
			{Name: "shared", Scope: "space", Root: projectA, Revision: 1},
			{Name: "a-skill", Scope: "project", Root: projectA, Revision: 2},
			{Name: "b-skill", Scope: "project", Root: projectB, Revision: 3},
		},
	}
	memoryNames := []string{}
	for _, memory := range m.effectiveMemorySources() {
		memoryNames = append(memoryNames, memory.Name)
	}
	if strings.Join(memoryNames, ",") != "space,a" {
		t.Fatalf("effective memory names %v", memoryNames)
	}
	skillNames := []string{}
	for _, skill := range m.effectiveSkillSources() {
		skillNames = append(skillNames, skill.Name)
	}
	if strings.Join(skillNames, ",") != "shared,a-skill" {
		t.Fatalf("effective skill names %v", skillNames)
	}
}

func TestD2KeyboardOnlySubmitInspectAnswerAndResultWorkflow(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-tui-d2-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	h, err := host.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	backend := d2Backend{run: func(ctx context.Context, attempt engine.Attempt, emit func(engine.Event) (string, error)) (engine.Outcome, error) {
		if _, emitErr := emit(engine.Event{Kind: "session", Text: "keyboard-session"}); emitErr != nil {
			return engine.Outcome{}, emitErr
		}
		if _, emitErr := emit(engine.Event{Kind: "tool_call", ToolName: "propose_memory", ToolCallID: "memory-call", ToolInput: json.RawMessage(`{"name":"preferences","content":"Use concise evidence","revision":0}`)}); emitErr != nil {
			return engine.Outcome{}, emitErr
		}
		if _, emitErr := emit(engine.Event{Kind: "delta", Text: "I proposed a memory decision."}); emitErr != nil {
			return engine.Outcome{}, emitErr
		}
		return engine.Outcome{Status: "completed"}, nil
	}}
	if err = h.ConfigureBackend(backend); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { stopD2Host(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	m := d2Client(socket, "work", filepath.Join(dir, "outbox"))
	m.width = 80
	m.height = 24
	m.sizeComposer()
	m = refreshD2Client(t, m)

	next, _ := m.Update(tea.PasteMsg{Content: "Remember that I prefer concise evidence"})
	m = next.(model)
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	if cmd == nil {
		t.Fatal("Enter did not submit the pasted thread draft")
	}
	m = driveD2Response(t, m, cmd)
	if m, cmd = m.snapshot(); cmd != nil {
		m = driveD2Response(t, m, cmd)
	}
	m = refreshD2ClientUntil(t, m, func(candidate model) bool {
		return len(candidate.decisions) == 1 && len(candidate.attempts) == 1 && candidate.attempts[0].State == "completed"
	})
	if !strings.Contains(m.View().Content, "Memory decision #1") || !strings.Contains(m.View().Content, "Use concise evidence") {
		t.Fatalf("pending decision was not inspectable in the 80x24 thread:\n%s", m.View().Content)
	}

	m.bodyFocus = true
	m = pressD2Key(t, m, tea.KeyPressMsg{Code: 'd', Text: "d"})
	if m.replyTarget.kind != replyMemoryDecision || !strings.Contains(m.View().Content, "Reply to Decision #1 (rev 1)") {
		t.Fatalf("memory decision target missing after d: %+v\n%s", m.replyTarget, m.View().Content)
	}
	m.input.SetValue("yes")
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	if cmd == nil {
		t.Fatal("Enter did not submit the targeted memory answer")
	}
	m = driveD2Response(t, m, cmd)
	m = refreshD2ClientUntil(t, m, func(candidate model) bool {
		return len(candidate.memory) == 1 && candidate.memory[0].Revision == 1 && len(candidate.decisions) == 0
	})

	m = openD2SurfaceWithPalette(t, m, "memory")
	if m.surface != "Memory" {
		t.Fatalf("palette did not open Memory surface: %s", m.surface)
	}
	m.bodyFocus = true
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	if cmd == nil {
		t.Fatal("Enter did not inspect the accepted memory")
	}
	m = driveD2Response(t, m, cmd)
	if m.memoryItem == nil || m.memoryItem.Revision != 1 || !strings.Contains(m.View().Content, "rev 1") {
		t.Fatalf("accepted memory revision was not inspectable: %+v\n%s", m.memoryItem, m.View().Content)
	}

	attemptID := m.attempts[0].ID
	_, err = protocol.Call(context.Background(), socket, protocol.Request{Command: "add-result", Space: "work", RequestID: "keyboard-result", ResultInput: &store.ResultInput{Kind: "checks", Content: "keyboard workflow checks passed", Origin: "test-backend", EvidenceClass: "checked_evidence", AttemptID: attemptID, Checks: []store.ResultCheck{{Name: "keyboard", Command: "go test ./internal/tui", Status: "pass", Summary: "submit inspect answer result"}}}})
	if err != nil {
		t.Fatal(err)
	}
	m = refreshD2Client(t, m)
	m.input.SetValue("draft survives surface movement")
	m = openD2SurfaceWithPalette(t, m, "results")
	if m.surface != "Results" || m.input.Value() != "draft survives surface movement" {
		t.Fatalf("surface movement lost result surface or draft: surface=%s draft=%q", m.surface, m.input.Value())
	}
	m.bodyFocus = true
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	if cmd == nil {
		t.Fatal("Enter did not inspect the keyboard workflow result")
	}
	m = driveD2Response(t, m, cmd)
	inspectedContent := m.View().Content
	for _, want := range []string{"checked_evidence", "Linked attempt", "keyboard workflow checks passed"} {
		if !strings.Contains(inspectedContent, want) {
			t.Fatalf("keyboard inspection missing %q:\n%s", want, inspectedContent)
		}
	}
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'e', Text: "e"})
	m = next.(model)
	if cmd == nil {
		t.Fatal("e did not export the keyboard workflow result")
	}
	m = driveD2Response(t, m, cmd)
	content := m.View().Content
	if m.resultExport == nil || !strings.Contains(m.resultExport.Text, "evidence_class: checked_evidence") || !strings.Contains(m.resultExport.Text, "attempt_id: 1") {
		t.Fatalf("export omitted evidence or attempt provenance: %+v", m.resultExport)
	}
	for _, want := range []string{"keyboard workflow checks passed", "draft survives surface movement"} {
		if !strings.Contains(content, want) {
			t.Fatalf("keyboard-only workflow missing %q:\n%s", want, content)
		}
	}
}

func TestD2UnrelatedProjectionReadCannotClearMutationAcknowledgementState(t *testing.T) {
	m := model{board: d2Board(), selectedTaskID: 2, outbox: filepath.Join(t.TempDir(), "outbox"), input: newComposer()}
	next, cmd := m.mutateSelectedTask("queue-task")
	m = next
	if cmd == nil || !m.busy || m.busyCommand != "queue-task" {
		t.Fatalf("queue mutation did not enter in-flight state: busy=%t command=%q notice=%q", m.busy, m.busyCommand, m.notice)
	}
	updated, _ := m.Update(response{command: "board", interactive: true})
	m = updated.(model)
	if !m.busy || m.busyCommand != "queue-task" {
		t.Fatalf("unrelated board read cleared mutation state: busy=%t command=%q", m.busy, m.busyCommand)
	}
	updated, _ = m.Update(response{command: "queue-task", mutation: true, interactive: true})
	m = updated.(model)
	if m.busy {
		t.Fatal("matching mutation response did not clear in-flight state")
	}
}

func TestD2EvaluatingViewDoesNotClearResultsProjection(t *testing.T) {
	result := store.Result{ID: 9, Kind: "text", Content: "authoritative", Origin: "test", EvidenceClass: "worker_report"}
	view := store.View{Name: "on-call", Revision: 1}
	m := model{results: []store.Result{result}, selectedResultID: result.ID}
	msg := response{command: "evaluate-view", interactive: true, value: protocol.Response{View: &view, ViewEvaluation: &store.ViewEvaluation{View: view}}}
	next, _ := m.Update(msg)
	m = next.(model)
	if len(m.results) != 1 || m.results[0].ID != result.ID {
		t.Fatalf("view evaluation replaced the result projection: %+v", m.results)
	}
	if m.viewEvaluation == nil {
		t.Fatal("view evaluation was not projected")
	}
}

func TestD2TaskSelectionWindowsKeepFocusedRecordVisibleInBothLayouts(t *testing.T) {
	board := d2Board()
	backlog := make([]store.WorkTask, 0, 24)
	for index := 1; index <= 24; index++ {
		backlog = append(backlog, store.WorkTask{ID: int64(100 + index), Title: "backlog task " + strconv.Itoa(index), Lifecycle: "open", Activity: "idle", StartPolicy: "when-ready", Group: store.GroupBacklog, Revision: 1})
	}
	board.Backlog = backlog
	selected := backlog[len(backlog)-1]
	for _, widthHeight := range [][2]int{{80, 24}, {140, 40}} {
		m := model{width: widthHeight[0], height: widthHeight[1], surface: "Tasks", board: board, taskGroup: store.GroupBacklog, selectedTaskID: selected.ID, input: newComposer()}
		m.sizeComposer()
		view := m.View().Content
		lines := strings.Split(view, "\n")
		if len(lines) != widthHeight[1] {
			t.Fatalf("%dx%d line count %d", widthHeight[0], widthHeight[1], len(lines))
		}
		for index, line := range lines {
			if lipgloss.Width(line) >= widthHeight[0] {
				t.Fatalf("%dx%d line %d too wide: %q", widthHeight[0], widthHeight[1], index, line)
			}
		}
		for _, want := range []string{"backlog task 24", "Task detail #124"} {
			if !strings.Contains(view, want) {
				t.Fatalf("%dx%d missing focused window evidence %q:\n%s", widthHeight[0], widthHeight[1], want, view)
			}
		}
		windowEvidence := "showing "
		if widthHeight[0] >= 120 {
			windowEvidence = "18-24/24"
		}
		if !strings.Contains(view, windowEvidence) {
			t.Fatalf("%dx%d missing bounded window evidence %q:\n%s", widthHeight[0], widthHeight[1], windowEvidence, view)
		}
	}
}

func TestD2ServedMemoryRevisionCanBeInspectedForSubsequentWorkerAttempts(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-tui-d2-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ctx := context.Background()
	databasePath := filepath.Join(dir, "state.sqlite")
	databaseFile, err := os.OpenFile(databasePath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err = databaseFile.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	memory, err := database.EditMemory(ctx, "work", "served-memory-create-00000001", "preferences", "first revision", "space", "", 0, "test", "test", 1000)
	if err != nil || memory.Revision != 1 {
		t.Fatalf("create memory: %+v %v", memory, err)
	}
	launch := store.LaunchSpec{Profile: "pin", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: root}
	firstTask, err := database.CreateTask(ctx, "work", "served-task-1-0000000000001", "First served attempt", "on-request", 1001)
	if err != nil {
		t.Fatal(err)
	}
	if firstTask, err = database.StartTaskGuarded(ctx, "work", firstTask.ID, 1002, store.TaskMutationGuard{RequestID: "d2-served-start-first", ExpectedRevision: firstTask.Revision}); err != nil {
		t.Fatal(err)
	}
	firstIntent, err := database.BeginLaunch(ctx, "work", firstTask.ID, launch)
	if err != nil {
		t.Fatal(err)
	}
	if err = database.RecordServedSnapshots(ctx, "work", 0, firstTask.ID, firstIntent.ID, []store.ServedSource{{SourceType: "memory", Name: memory.Name, Scope: memory.Scope, Location: memory.Location, Revision: memory.Revision, ContentHash: memory.ContentHash, Content: memory.Content, ServedAt: 1003}}, store.ServedSourceAvailable, "fixture-handoff-first", 1003); err != nil {
		t.Fatal(err)
	}
	memory, err = database.EditMemory(ctx, "work", "served-memory-update-00000001", "preferences", "second revision", "space", "", 1, "test", "test", 1004)
	if err != nil || memory.Revision != 2 {
		t.Fatalf("update memory: %+v %v", memory, err)
	}
	secondTask, err := database.CreateTask(ctx, "work", "served-task-2-0000000000001", "Second served attempt", "on-request", 1005)
	if err != nil {
		t.Fatal(err)
	}
	if secondTask, err = database.StartTaskGuarded(ctx, "work", secondTask.ID, 1006, store.TaskMutationGuard{RequestID: "d2-served-start-second", ExpectedRevision: secondTask.Revision}); err != nil {
		t.Fatal(err)
	}
	secondIntent, err := database.BeginLaunch(ctx, "work", secondTask.ID, launch)
	if err != nil {
		t.Fatal(err)
	}
	if err = database.RecordServedSnapshots(ctx, "work", 0, secondTask.ID, secondIntent.ID, []store.ServedSource{{SourceType: "memory", Name: memory.Name, Scope: memory.Scope, Location: memory.Location, Revision: memory.Revision, ContentHash: memory.ContentHash, Content: memory.Content, ServedAt: 1007}}, store.ServedSourceAvailable, "fixture-handoff-second", 1007); err != nil {
		t.Fatal(err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}

	h, err := host.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { stopD2Host(t, h, done) }()
	m := d2Client(filepath.Join(dir, "host.sock"), "work", filepath.Join(dir, "outbox"))
	m = refreshD2Client(t, m)
	m = submitD2Text(t, m, "/served-worker "+strconv.FormatInt(firstTask.ID, 10)+" "+strconv.FormatInt(firstIntent.ID, 10))
	if len(m.servedSources) != 1 || m.servedSources[0].Revision != 1 {
		t.Fatalf("first worker served memory revision: %+v", m.servedSources)
	}
	m = submitD2Text(t, m, "/served-worker "+strconv.FormatInt(secondTask.ID, 10)+" "+strconv.FormatInt(secondIntent.ID, 10))
	if len(m.servedSources) != 1 || m.servedSources[0].Revision != 2 {
		t.Fatalf("second worker served memory revision: %+v", m.servedSources)
	}
	m.surface = "Memory"
	m.memory = []store.Memory{memory}
	m = m.reconcileSelections()
	content := m.View().Content
	if !strings.Contains(content, "rev 2") || !strings.Contains(content, "Served source revisions") {
		t.Fatalf("memory surface did not show current and served revisions:\n%s", content)
	}
}

func TestD2UsageSelectionCanReachEveryBoardTask(t *testing.T) {
	m := model{surface: "Usage", width: 80, board: d2Board(), taskGroup: store.GroupWaiting, selectedTaskID: 1}
	all := allBoardTasks(m.board)
	seen := map[int64]bool{m.selectedTaskID: true}
	for range all {
		m = m.moveSelection(1)
		seen[m.selectedTaskID] = true
	}
	for _, task := range all {
		if !seen[task.ID] {
			t.Fatalf("usage selection could not reach task %d in order %v", task.ID, seen)
		}
	}
}

func TestD2ThreadTranscriptStaysVisibleAheadOfCompatibilityProjections(t *testing.T) {
	board := d2Board()
	for index := 1; index <= 20; index++ {
		board.Backlog = append(board.Backlog, store.WorkTask{ID: int64(200 + index), Title: "context task", Lifecycle: "open", Activity: "idle", StartPolicy: "when-ready", Group: store.GroupBacklog})
	}
	m := model{width: 80, height: 24, surface: "Thread", board: board, input: newComposer(), messages: []store.Message{{ID: 1, Text: "thread question"}}, attempts: []store.Attempt{{ID: 1, MessageID: 1, State: "completed", Outcome: "completed", Text: "latest assistant answer"}}}
	m.sizeComposer()
	content := m.View().Content
	if !strings.Contains(content, "latest assistant answer") {
		t.Fatalf("compatibility projections buried the transcript:\n%s", content)
	}
}

func TestD2PaletteSelectsProjectByKeyboard(t *testing.T) {
	m := model{surface: "Memory", input: newComposer(), projects: []store.Project{{Name: "sum", Root: "/repo/sum", Revision: 1}, {Name: "ops", Root: "/repo/ops", Revision: 2}}}
	m = pressD2Key(t, m, tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
	m = pressD2TextKeys(t, m, "project ops")
	if !strings.Contains(m.View().Content, "Select project ops") {
		t.Fatalf("filtered palette missing project action:\n%s", m.View().Content)
	}
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	if cmd == nil || m.activeProject != "/repo/ops" || m.paletteOpen {
		t.Fatalf("project palette selection failed: project=%q open=%t cmd=%v", m.activeProject, m.paletteOpen, cmd == nil)
	}
}

func TestD2ConnectionSurfaceShowsExactCredentialCustodyState(t *testing.T) {
	m := model{width: 100, height: 30, surface: "Connections", connections: []store.Connection{{ConnectionID: "cn_1", Provider: "notion", Status: "active", AccountLabel: "Research"}}, selectedConnectionID: "cn_1", credentialStates: map[string]string{"cn_1": "reauth_required"}}
	content := m.View().Content
	if !strings.Contains(content, "Credential custody state reauth_required") {
		t.Fatalf("credential custody state missing:\n%s", content)
	}
}

// An active connection whose credential is unverified shows that in its list
// line and its detail, not a healthy state.
func TestD2ConnectionSurfaceShowsAnActiveConnectionsUnverifiedCredential(t *testing.T) {
	reason := "oauth credential was renewed but its account could not be verified yet, so it is not used"
	m := model{width: 120, height: 30, surface: "Connections", connections: []store.Connection{{ConnectionID: "cn_1", Provider: "google", Status: "active", HealthState: "unverified", HealthReason: reason, AccountLabel: "Research"}}, selectedConnectionID: "cn_1", credentialStates: map[string]string{"cn_1": "unverified"}}
	content := m.View().Content
	for _, want := range []string{"status active · health unverified", "Credential custody state unverified", "Health reason " + reason} {
		if !strings.Contains(content, want) {
			t.Fatalf("connection surface missing %q:\n%s", want, content)
		}
	}
}

// The thread's connection summary shows health beside status too, so an
// active connection with a pending identity check does not read like a
// healthy one there either.
func TestD2ThreadConnectionSummaryShowsAnActiveConnectionsUnverifiedCredential(t *testing.T) {
	m := model{width: 120, height: 30, connections: []store.Connection{{ConnectionID: "cn_1", Provider: "google", Status: "active", HealthState: "unverified", AccountLabel: "Research"}, {ConnectionID: "cn_2", Provider: "google", Status: "active", HealthState: "ready", AccountLabel: "Ops"}}}
	content := m.View().Content
	for _, want := range []string{"Connection cn_1 · google · active · health unverified · Research", "Connection cn_2 · google · active · health ready · Ops"} {
		if !strings.Contains(content, want) {
			t.Fatalf("thread summary missing %q:\n%s", want, content)
		}
	}
}

func TestD2EveryOutboxEligibleMutationRoundTripsWithExactRequestID(t *testing.T) {
	for _, command := range outboxEligibleCommands {
		t.Run(command, func(t *testing.T) {
			if !validPendingCommand(command) {
				t.Fatalf("test command %q is not outbox eligible", command)
			}
			outbox := filepath.Join(t.TempDir(), "outbox")
			requestID := strings.Repeat("a", 32)
			request := protocol.Request{Command: command, Space: "work", RequestID: requestID, Text: "payload"}
			if err := savePending(outbox, request); err != nil {
				t.Fatal(err)
			}
			loaded, err := loadPending(outbox, "work")
			if err != nil || loaded == nil {
				t.Fatalf("load pending: %+v %v", loaded, err)
			}
			if loaded.Command != command || loaded.RequestID != requestID || loaded.Text != "payload" {
				t.Fatalf("pending round trip mismatch: %+v", loaded)
			}
		})
	}
}

// seedD2Credential writes a ready credential for the connection into the
// host's file custody so remote settlement transmission is credentialed.
func seedD2Credential(t *testing.T, dir string, connection store.Connection) {
	t.Helper()
	custody, err := auth.OpenFileCustody(filepath.Join(dir, "custody"))
	if err != nil {
		t.Fatal(err)
	}
	if err = custody.Put(context.Background(), auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch), auth.Credential{AccessToken: "d2-secret-token", RefreshToken: "d2-secret-refresh", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
}
