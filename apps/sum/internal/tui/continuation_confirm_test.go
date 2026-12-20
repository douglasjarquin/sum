package tui

import (
	"os"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

const (
	continuationQuestion = "Continue attempt #7? y confirms"
	shownWarning         = "Continuing may repeat external effects"
)

// deliver feeds a key's command result back through Update, as the program does once the frame showing the key's effect has been handed to the renderer.
func deliver(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	if cmd == nil {
		return m
	}
	msg := cmd()
	if msg == nil {
		return m
	}
	next, follow := m.Update(msg)
	if follow != nil {
		t.Fatalf("showing the question started more work after %T", msg)
	}
	return next.(model)
}

// onlyShowsQuestion requires that the command a question-opening key returns reports the shown frame and requests nothing.
func onlyShowsQuestion(t *testing.T, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		t.Fatal("opening the question did not wait for the frame that shows it")
	}
	if _, ok := cmd().(continuationShown); !ok {
		t.Fatal("opening the question did more than show it")
	}
}

// askToContinue presses Ctrl+G and lets the program show the question.
func askToContinue(t *testing.T, m model) model {
	t.Helper()
	next, cmd := m.Update(ctrlKey('g'))
	m = next.(model)
	if m.pending != nil {
		t.Fatal("Ctrl+G continued without confirmation")
	}
	return deliver(t, m, cmd)
}

func requireQuestionShown(t *testing.T, m model, context string) {
	t.Helper()
	rendered := flatView(m)
	if !strings.Contains(rendered, continuationQuestion) || !strings.Contains(rendered, shownWarning) {
		t.Fatalf("%s: the question and warning are not on screen: %q", context, rendered)
	}
}

func requireNotContinued(t *testing.T, m model, cmd tea.Cmd, draft, context string) {
	t.Helper()
	if m.pending != nil {
		t.Fatalf("%s: continued attempt: %+v", context, m.pending)
	}
	if cmd != nil {
		if msg := cmd(); msg != nil {
			if _, isRequest := msg.(response); isRequest {
				t.Fatalf("%s: sent a host request", context)
			}
		}
	}
	if strings.Contains(flatView(m), continuationQuestion) {
		t.Fatalf("%s: the question stayed open: %q", context, flatView(m))
	}
	if m.input.Value() != draft {
		t.Fatalf("%s: draft changed to %q", context, m.input.Value())
	}
}

func requireContinued(t *testing.T, m model, cmd tea.Cmd, context string) {
	t.Helper()
	if cmd == nil || m.pending == nil || m.pending.Command != "continue-attempt" || m.pending.AttemptID != 7 {
		t.Fatalf("%s: confirmed continuation did not create its request: %+v notice=%q", context, m.pending, m.notice)
	}
}

func TestContinuationAnswerTypedBeforeTheQuestionIsShownCancels(t *testing.T) {
	m := uncertainDraftModel(t, "draft")
	next, shown := m.Update(ctrlKey('g'))
	m = next.(model)
	// The y was already queued behind Ctrl+G, so it reaches Update before the frame with the question.
	next, cmd := m.Update(runeKey('y'))
	m = next.(model)
	requireNotContinued(t, m, cmd, "draft", "queued y")
	if !strings.Contains(m.notice, "before the question was shown") {
		t.Fatalf("queued y notice=%q", m.notice)
	}
	// The stale presentation of the canceled question must not reopen it.
	m = deliver(t, m, shown)
	next, cmd = m.Update(runeKey('y'))
	m = next.(model)
	if m.pending != nil || m.input.Value() != "drafty" {
		t.Fatalf("a late presentation of a canceled question captured y: pending=%+v draft=%q", m.pending, m.input.Value())
	}

	m = uncertainDraftModel(t, "draft")
	m = askToContinue(t, m)
	requireQuestionShown(t, m, "after Ctrl+G")
	next, cmd = m.Update(runeKey('y'))
	requireContinued(t, next.(model), cmd, "fresh y after the question was shown")
}

func TestContinuationIgnoresAHeldKey(t *testing.T) {
	m := askToContinue(t, uncertainDraftModel(t, "draft"))
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Text: "y", IsRepeat: true})
	m = next.(model)
	requireNotContinued(t, m, cmd, "draft", "repeated y")
	if !strings.Contains(m.notice, "held") {
		t.Fatalf("repeated y notice=%q", m.notice)
	}
}

func TestPaletteContinuationNeedsAFreshAnswerAfterTheQuestionIsShown(t *testing.T) {
	open := func() (model, tea.Cmd) {
		m := uncertainDraftModel(t, "draft")
		next, _ := m.Update(ctrlKey('p'))
		m = next.(model)
		for _, r := range "continue" {
			next, _ = m.Update(runeKey(r))
			m = next.(model)
		}
		next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		m = next.(model)
		if m.pending != nil || m.paletteOpen {
			t.Fatalf("palette continuation acted without confirmation or stayed open: %+v", m.pending)
		}
		return m, cmd
	}
	m, _ := open()
	next, cmd := m.Update(runeKey('y'))
	requireNotContinued(t, next.(model), cmd, "draft", "palette, queued y")

	m, shown := open()
	m = deliver(t, m, shown)
	requireQuestionShown(t, m, "palette")
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y", IsRepeat: true})
	requireNotContinued(t, next.(model), cmd, "draft", "palette, repeated y")

	m, shown = open()
	m = deliver(t, m, shown)
	next, cmd = m.Update(runeKey('y'))
	requireContinued(t, next.(model), cmd, "palette, fresh y")
}

func TestContinuationQuestionCancelsWhenInterrupted(t *testing.T) {
	interruptions := map[string]tea.Msg{
		"blur":          tea.BlurMsg{},
		"focus":         tea.FocusMsg{},
		"paste":         tea.PasteMsg{Content: "y"},
		"editor return": editorFinishedMsg{path: os.DevNull, err: os.ErrClosed},
		"attach return": attachFinishedMsg{},
		"resize":        tea.WindowSizeMsg{Width: 100, Height: 30},
		"disconnect":    pollResponse{err: os.ErrClosed},
	}
	for name, interruption := range interruptions {
		m := askToContinue(t, uncertainDraftModel(t, "draft"))
		requireQuestionShown(t, m, name)
		next, _ := m.Update(interruption)
		m = next.(model)
		if strings.Contains(flatView(m), continuationQuestion) {
			t.Fatalf("%s: the question stayed open: %q", name, flatView(m))
		}
		draft := m.input.Value()
		next, _ = m.Update(runeKey('y'))
		got := next.(model)
		if got.pending != nil {
			t.Fatalf("%s: y after the interruption continued the attempt", name)
		}
		if got.input.Value() != draft+"y" {
			t.Fatalf("%s: y after the interruption did not go to the composer: %q", name, got.input.Value())
		}
	}
}

func TestContinuationQuestionStaysOnScreenWhileAnswerable(t *testing.T) {
	m := uncertainDraftModel(t, "draft")
	m.help = true
	m = askToContinue(t, m)
	requireQuestionShown(t, m, "with /help shown")

	m.scroll = 50
	requireQuestionShown(t, m, "scrolled")
	m.scroll = 0

	// Ordinary background traffic does not interrupt the question, and new thread content cannot push it off screen.
	next, cmd := m.Update(pollTick{})
	m = next.(model)
	if cmd == nil {
		t.Fatal("poll tick stopped polling")
	}
	next, _ = m.Update(pollResponse{updates: &store.Updates{}})
	m = next.(model)
	messages := []store.Message{}
	for id := int64(1); id <= 40; id++ {
		messages = append(messages, store.Message{ID: id, Text: "a long thread entry"})
	}
	next, _ = m.Update(response{command: "snapshot", value: protocol.Response{Snapshot: &store.Snapshot{
		ThreadID: 1, ThreadRevision: 2, Sequence: 3, Messages: messages,
		Attempts: []store.Attempt{{ID: 7, MessageID: 1, State: "uncertain"}},
	}}})
	m = next.(model)
	requireQuestionShown(t, m, "after a snapshot grew the thread")
	next, cmd = m.Update(runeKey('y'))
	requireContinued(t, next.(model), cmd, "fresh y after background traffic")

	// A snapshot that settles the attempt closes the question rather than leaving an answer armed.
	m = askToContinue(t, uncertainDraftModel(t, "draft"))
	next, _ = m.Update(response{command: "snapshot", value: protocol.Response{Snapshot: &store.Snapshot{
		ThreadID: 1, ThreadRevision: 2, Sequence: 3, Messages: []store.Message{{ID: 1, Text: "Inspect the build"}},
		Attempts: []store.Attempt{{ID: 7, MessageID: 1, State: "uncertain"}, {ID: 8, MessageID: 1, ParentAttemptID: 7, State: "completed"}},
	}}})
	m = next.(model)
	if strings.Contains(flatView(m), continuationQuestion) {
		t.Fatalf("the question stayed open for a settled attempt: %q", flatView(m))
	}
}

func TestContinuationQuestionFitsTheSmallestTerminalThatOffersIt(t *testing.T) {
	m := uncertainDraftModel(t, "draft")
	m.width, m.height = 70, 6
	m.disconnectSeen = true
	m = askToContinue(t, m)
	requireQuestionShown(t, m, "70x6 offline")
	next, cmd := m.Update(runeKey('y'))
	requireContinued(t, next.(model), cmd, "70x6 offline")
}

func TestCtrlEOutsideTheComposerNeitherEditsNorContinues(t *testing.T) {
	script := writeEditorScript(t, "for file do :; done\nprintf 'edited draft' > \"$file\"\n")
	configureTestEditor(t, script)

	m := uncertainDraftModel(t, "draft")
	next, _ := m.Update(ctrlKey('p'))
	m = next.(model)
	next, cmd := m.Update(ctrlKey('e'))
	m = next.(model)
	if cmd != nil || !m.paletteOpen || m.paletteQuery != "" || m.pending != nil || m.input.Value() != "draft" {
		t.Fatalf("Ctrl+E acted inside the palette: open=%v query=%q pending=%+v", m.paletteOpen, m.paletteQuery, m.pending)
	}

	m = askToContinue(t, uncertainDraftModel(t, "draft"))
	next, cmd = m.Update(ctrlKey('e'))
	m = next.(model)
	requireNotContinued(t, m, cmd, "draft", "Ctrl+E during the question")
	if cmd != nil || !strings.Contains(m.notice, "Continuation not requested") {
		t.Fatalf("Ctrl+E did not decline the open question: notice=%q", m.notice)
	}
}
