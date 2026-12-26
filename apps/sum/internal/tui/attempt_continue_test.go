package tui

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// typeText types text into the model one key at a time, as a user would.
func typeText(t *testing.T, m model, text string) model {
	t.Helper()
	for _, r := range text {
		next, _ := m.Update(runeKey(r))
		m = next.(model)
	}
	return m
}

func TestAttemptContinueRefusalsKeepTheTypedCommand(t *testing.T) {
	sent := &protocol.Request{Command: "send", Space: "work", RequestID: "0123456789abcdef0123456789abcdef", Text: "earlier"}
	cases := []struct {
		name, typed, notice string
		setup               func(*model)
	}{
		{name: "no attempt number", typed: "/attempt-continue", notice: "Usage: /attempt-continue ATTEMPT_ID"},
		{name: "not a number", typed: "/attempt-continue seven", notice: "Usage: /attempt-continue ATTEMPT_ID"},
		{name: "zero", typed: "/attempt-continue 0", notice: "Usage: /attempt-continue ATTEMPT_ID"},
		{name: "two numbers", typed: "/attempt-continue 7 8", notice: "Usage: /attempt-continue ATTEMPT_ID"},
		{name: "another attempt", typed: "/attempt-continue 8", notice: "Attempt #8 is not awaiting continuation; attempt #7 is"},
		{name: "no uncertain attempt", typed: "/attempt-continue 7", notice: "No uncertain attempt is awaiting continuation; attempt #7 was not continued",
			setup: func(m *model) { m.attempts = []store.Attempt{{ID: 7, MessageID: 1, State: "completed"}} }},
		{name: "already continued", typed: "/attempt-continue 7", notice: "No uncertain attempt is awaiting continuation; attempt #7 was not continued",
			setup: func(m *model) {
				m.attempts = append(m.attempts, store.Attempt{ID: 8, MessageID: 1, ParentAttemptID: 7, State: "pending"})
			}},
		{name: "unacknowledged request", typed: "/attempt-continue 7", notice: "A host request is still unacknowledged",
			setup: func(m *model) { m.pending = sent }},
		{name: "busy", typed: "/attempt-continue 7", notice: "A host request is still unacknowledged",
			setup: func(m *model) { m.busy = true }},
		{name: "memory decision", typed: "/attempt-continue 7", notice: "Answer the waiting Memory decision",
			setup: func(m *model) { m.decisions = []store.Decision{{ID: 1, Revision: 1, Name: "n"}} }},
		{name: "compact terminal", typed: "/attempt-continue 7", notice: "Resize the terminal to continue explicitly",
			setup: func(m *model) { m.width = 60 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := uncertainDraftModel(t, "")
			if tc.setup != nil {
				tc.setup(&m)
			}
			before := m.pending
			m = typeText(t, m, tc.typed)
			next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			m = next.(model)
			if cmd != nil || m.pending != before {
				t.Fatalf("refused command still acted: pending=%+v", m.pending)
			}
			if m.input.Value() != tc.typed {
				t.Fatalf("refusal lost the typed command: draft=%q want %q", m.input.Value(), tc.typed)
			}
			if !strings.Contains(m.notice, tc.notice) {
				t.Fatalf("notice=%q want %q", m.notice, tc.notice)
			}
			if row := m.fitNoticeRow(); row != m.notice {
				t.Fatalf("the 80-column notice row clipped the refusal: %q", row)
			}
		})
	}
}

func TestAttemptContinueNamesTheAttemptCurrentAtSubmit(t *testing.T) {
	// The command was typed while #7 was uncertain; a snapshot settles #7 and leaves #9 uncertain before Enter.
	m := typeText(t, uncertainDraftModel(t, ""), "/attempt-continue 7")
	next, _ := answerRead(t, m, response{command: "snapshot", value: protocol.Response{Snapshot: &store.Snapshot{
		ThreadID: 1, ThreadRevision: 2, Sequence: 3, Messages: []store.Message{{ID: 1, Text: "Inspect the build"}},
		Attempts: []store.Attempt{{ID: 7, MessageID: 1, State: "uncertain"}, {ID: 8, MessageID: 1, ParentAttemptID: 7, State: "completed"}, {ID: 9, MessageID: 1, State: "uncertain"}},
	}}})
	m = next.(model)
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	if cmd != nil || m.pending != nil || m.input.Value() != "/attempt-continue 7" || !strings.Contains(m.notice, "attempt #9 is") {
		t.Fatalf("stale command acted or lost its text: pending=%+v draft=%q notice=%q", m.pending, m.input.Value(), m.notice)
	}

	m.input.SetValue("")
	m = typeText(t, m, "/attempt-continue 9")
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	if cmd == nil || m.pending == nil || m.pending.Command != "continue-attempt" || m.pending.AttemptID != 9 || m.input.Value() != "" {
		t.Fatalf("naming the current attempt did not continue it: pending=%+v draft=%q notice=%q", m.pending, m.input.Value(), m.notice)
	}
}

func TestFailedResponsesLeaveNothingThatAKeyCanConfirm(t *testing.T) {
	// Round 2 reproduced a failed snapshot leaving a continuation armed; with no armed state, the next key is just typing.
	m := uncertainDraftModel(t, "draft")
	for _, msg := range []tea.Msg{
		ctrlKey('g'),
		response{command: "snapshot", err: os.ErrClosed},
		pollResponse{err: os.ErrClosed},
		runeKey('y'),
	} {
		var next tea.Model
		if failed, ok := msg.(response); ok {
			next, _ = answerRead(t, m, failed)
		} else {
			next, _ = m.Update(msg)
		}
		m = next.(model)
	}
	if m.pending != nil || m.busy || m.input.Value() != "drafty" {
		t.Fatalf("a key after failed responses continued or lost input: pending=%+v draft=%q", m.pending, m.input.Value())
	}
}

func TestThreadHintAndHelpNameTheExactContinuationCommand(t *testing.T) {
	m := uncertainDraftModel(t, "draft")
	rendered := flatView(m)
	for _, want := range []string{"Attempt #7 outcome uncertain", "Continuing may repeat external effects.", "Send /attempt-continue 7 to continue it; uncertainty is not canceled away"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("Thread is missing %q: %q", want, rendered)
		}
	}
	for _, stale := range []string{"Ctrl+G", "Ctrl+E continues", "y confirms"} {
		if strings.Contains(rendered, stale) {
			t.Fatalf("Thread still offers %q: %q", stale, rendered)
		}
	}

	m.help = true
	rendered = flatView(m)
	if !strings.Contains(rendered, "Ctrl+E editor") || !strings.Contains(rendered, "Attempts: send /attempt-continue 7 to continue uncertain attempt #7 (may repeat external effects)") || strings.Contains(rendered, "Ctrl+G") {
		t.Fatalf("help at 80 columns: %q", rendered)
	}
	m.attempts = nil
	if rendered = flatView(m); !strings.Contains(rendered, "Attempts: send /attempt-continue N to continue uncertain attempt N") {
		t.Fatalf("help without an uncertain attempt: %q", rendered)
	}

	m = uncertainDraftModel(t, "draft")
	m.width = 60
	if rendered = flatView(m); !strings.Contains(rendered, "Resize the terminal to continue explicitly.") || strings.Contains(rendered, "/attempt-continue") {
		t.Fatalf("compact Thread offered a command it would refuse: %q", rendered)
	}
}

func TestPaletteNeverContinuesOrPreparesContinuation(t *testing.T) {
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "")
	base := uncertainDraftModel(t, "")
	for _, action := range base.paletteActions() {
		if strings.Contains(strings.ToLower(action.title+" "+action.detail), "continu") {
			t.Fatalf("palette offers %q", action.title)
		}
		next, _ := action.run(uncertainDraftModel(t, ""))
		if next.pending != nil && next.pending.Command == "continue-attempt" {
			t.Fatalf("palette action %q continued an attempt", action.id)
		}
		if strings.Contains(next.input.Value(), "/attempt-continue") {
			t.Fatalf("palette action %q prepared continuation: %q", action.id, next.input.Value())
		}
	}
}

// byteAtATime hands the program one input byte per read, so every key arrives as its own event as typed-ahead input does.
type byteAtATime struct{ data []byte }

func (r *byteAtATime) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	p[0] = r.data[0]
	r.data = r.data[1:]
	return 1, nil
}

type recordedRequest struct {
	command   string
	attemptID int64
}

// requestRecorder runs the real model inside a real tea.Program and records each submission that makes the model busy instead of sending it.
// Commands that do not make the model busy, such as incidental reads, pass through to the program unrecorded.
type requestRecorder struct {
	model
	requests []recordedRequest
}

func (r requestRecorder) Init() tea.Cmd { return nil }

func (r requestRecorder) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	wasBusy := r.model.busy
	next, cmd := r.model.Update(msg)
	r.model = next.(model)
	if r.model.busy && !wasBusy {
		request := recordedRequest{command: r.model.busyCommand}
		if r.model.pending != nil {
			request.attemptID = r.model.pending.AttemptID
		}
		r.requests = append(r.requests, request)
		return r, nil
	}
	return r, cmd
}

// runInput drives m through tea.NewProgram with input already waiting, as if typed ahead, and returns the final model and its requests.
// Input must end with Ctrl+C (0x03) so the model detaches.
func runInput(t *testing.T, m model, input string) requestRecorder {
	t.Helper()
	program := tea.NewProgram(requestRecorder{model: m}, tea.WithInput(&byteAtATime{data: []byte(input)}), tea.WithOutput(io.Discard), tea.WithWindowSize(m.width, m.height))
	type outcome struct {
		model tea.Model
		err   error
	}
	result := make(chan outcome, 1)
	go func() {
		final, err := program.Run()
		result <- outcome{model: final, err: err}
	}()
	var returned outcome
	select {
	case returned = <-result:
	case <-time.After(5 * time.Second):
		program.Kill()
		t.Fatalf("program did not detach on input %q", input)
	}
	if returned.err != nil {
		t.Fatal(returned.err)
	}
	final, ok := returned.model.(requestRecorder)
	if !ok {
		t.Fatalf("final model %T", returned.model)
	}
	if final.width != m.width || final.height != m.height {
		t.Fatalf("program resized the model to %dx%d; a compact refusal could mask a continuation", final.width, final.height)
	}
	return final
}

func TestNoKeyOrPaletteActionContinuesThroughTheProgram(t *testing.T) {
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "")
	const ctrlG, ctrlC = "\x07", "\x03"
	warningDraft := func() model {
		m := uncertainDraftModel(t, continuationWarning)
		m.width, m.height = 70, 6
		m.attempts = []store.Attempt{{ID: 123456789, MessageID: 1, State: "uncertain"}}
		return m
	}
	bodyFocus := func() model { m := uncertainDraftModel(t, "draft"); m.bodyFocus = true; m.input.Blur(); return m }
	cases := []struct {
		name  string
		model func() model
		input string
		draft string
	}{
		{name: "former Ctrl+G binding then y", model: func() model { return uncertainDraftModel(t, "draft") }, input: ctrlG + "y" + ctrlC, draft: "drafty"},
		{name: "held Ctrl+G and y", model: func() model { return uncertainDraftModel(t, "draft") }, input: ctrlG + ctrlG + ctrlG + "yyy" + ctrlC, draft: "draftyyy"},
		{name: "body focus Ctrl+G then y", model: bodyFocus, input: ctrlG + "y" + ctrlC, draft: "draft"},
		{name: "warning text in the draft at 70x6", model: warningDraft, input: ctrlG + "y" + ctrlC, draft: continuationWarning + "y"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			final := runInput(t, tc.model(), tc.input)
			if len(final.requests) != 0 {
				t.Fatalf("input %q sent %+v", tc.input, final.requests)
			}
			if final.input.Value() != tc.draft {
				t.Fatalf("input %q left draft %q, want %q", tc.input, final.input.Value(), tc.draft)
			}
		})
	}
}

func TestTypedAheadCommandContinuesOnlyTheAttemptItNames(t *testing.T) {
	const ctrlC = "\x03"
	// A whole command typed blind still names the attempt; held Enter after it cannot send a second request.
	final := runInput(t, uncertainDraftModel(t, ""), "/attempt-continue 7\r\r\r"+ctrlC)
	if len(final.requests) != 1 || final.requests[0] != (recordedRequest{command: "continue-attempt", attemptID: 7}) || final.input.Value() != "" {
		t.Fatalf("typed-ahead command: requests=%+v draft=%q notice=%q", final.requests, final.input.Value(), final.notice)
	}
	final = runInput(t, uncertainDraftModel(t, ""), "/attempt-continue 8\r\r"+ctrlC)
	if len(final.requests) != 0 || final.input.Value() != "/attempt-continue 8" || !strings.Contains(final.notice, "attempt #7 is") {
		t.Fatalf("typed-ahead wrong attempt: requests=%+v draft=%q notice=%q", final.requests, final.input.Value(), final.notice)
	}
	// A pasted command with a trailing newline is inserted, never submitted.
	m := uncertainDraftModel(t, "")
	next, cmd := m.Update(tea.PasteMsg{Content: "/attempt-continue 7\n"})
	m = next.(model)
	if cmd != nil || m.pending != nil || m.input.Value() != "/attempt-continue 7\n" {
		t.Fatalf("pasted command acted: pending=%+v draft=%q", m.pending, m.input.Value())
	}
}

// paletteProgramModel is an uncertain Thread model with focused records on every surface, so palette actions find their targets.
func paletteProgramModel(t *testing.T, surface, draft string) model {
	m := uncertainDraftModel(t, draft)
	m.surface = surface
	m.board = d2Board()
	m.selectedTaskID = 1
	m.taskGroup = store.GroupWaiting
	m.projects = []store.Project{{Name: "sum", Root: "/repo", Revision: 1}}
	return m.reconcileSelections()
}

// TestHeldPaletteEnterNeverSubmitsTheComposer selects every palette action on every surface through the real program,
// with the Enter that selects it held down, and requires that the composer is never submitted and nothing is continued:
// the only busy submission is the one the action makes by itself, and the draft is what the action alone leaves.
// Incidental reads the action or a later key triggers are allowed and not recorded.
func TestHeldPaletteEnterNeverSubmitsTheComposer(t *testing.T) {
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "")
	const ctrlP, ctrlC = "\x10", "\x03"
	for _, surface := range surfaceOrder() {
		for _, action := range paletteProgramModel(t, surface, "").paletteActions() {
			for _, draft := range []string{"/attempt-continue 7", "half-written reply", ""} {
				t.Run(surface+"/"+action.id+"/"+draft, func(t *testing.T) {
					m := paletteProgramModel(t, surface, draft)
					// What selecting the action does by itself, without the held Enter.
					expected, _ := action.run(m)
					var want []recordedRequest
					if expected.busy {
						want = append(want, recordedRequest{command: expected.busyCommand})
						if expected.pending != nil {
							want[0].attemptID = expected.pending.AttemptID
						}
					}
					matches := filteredPaletteActions(m.paletteActions(), action.title)
					index := -1
					for i, candidate := range matches {
						if candidate.id == action.id {
							index = i
						}
					}
					if index < 0 {
						t.Fatalf("filtering by %q does not offer %q", action.title, action.id)
					}
					input := ctrlP + action.title + strings.Repeat("\n", index) + "\r\r\r" + ctrlC
					final := runInput(t, m, input)
					if final.paletteOpen {
						t.Fatalf("the palette stayed open; %q never ran", action.id)
					}
					if len(final.requests) != len(want) || (len(want) == 1 && final.requests[0] != want[0]) {
						t.Fatalf("held Enter after %q sent %+v, want only the action's own busy submission %+v", action.id, final.requests, want)
					}
					if final.input.Value() != expected.input.Value() {
						t.Fatalf("held Enter after %q left draft %q, want %q", action.id, final.input.Value(), expected.input.Value())
					}
				})
			}
		}
	}
}

func TestDeliberateSubmitAfterPaletteSelection(t *testing.T) {
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "")
	const ctrlP, ctrlS, ctrlC = "\x10", "\x13", "\x03"
	// The editor is unavailable, so the action refuses and leaves the draft and composer focus in place.
	selectEditor := ctrlP + "Edit draft in external editor\r"
	cases := []struct {
		name, input string
		requests    []recordedRequest
		draft       string
	}{
		{name: "held Enter only", input: selectEditor + "\r\r\r" + ctrlC, draft: "/attempt-continue 7"},
		{name: "Ctrl+S submits", input: selectEditor + "\r" + ctrlS + ctrlC, requests: []recordedRequest{{command: "continue-attempt", attemptID: 7}}},
		{name: "a typed key, then Enter submits", input: selectEditor + "\r\r \r" + ctrlC, requests: []recordedRequest{{command: "continue-attempt", attemptID: 7}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			final := runInput(t, uncertainDraftModel(t, "/attempt-continue 7"), tc.input)
			if len(final.requests) != len(tc.requests) || (len(tc.requests) == 1 && final.requests[0] != tc.requests[0]) || final.input.Value() != tc.draft {
				t.Fatalf("input %q: requests=%+v draft=%q notice=%q", tc.input, final.requests, final.input.Value(), final.notice)
			}
		})
	}
	m := uncertainDraftModel(t, "draft")
	m.paletteEnterHeld = true
	if keys := m.renderFooter(80)[1]; !strings.HasPrefix(keys, "Ctrl+S send") {
		t.Fatalf("footer does not say how to send after a palette selection: %q", keys)
	}
}

// TestUnknownVerbsInReservedNamespacesAreRefusedAndKept proves a mistyped command in a reserved namespace is never sent as a message.
func TestUnknownVerbsInReservedNamespacesAreRefusedAndKept(t *testing.T) {
	const ctrlC = "\x03"
	cases := []struct{ typed, notice string }{
		{typed: "/attempt-cont 7", notice: continuationUsage},
		{typed: "/attempt-cancel 7", notice: continuationUsage},
		{typed: "/attempt-", notice: continuationUsage},
		{typed: "/view-opne review", notice: "Unknown /view- command; nothing was sent"},
		{typed: "/skill-raed review", notice: "Unknown /skill- command; nothing was sent"},
		{typed: "/project-ad {}", notice: "Unknown /project- command; nothing was sent"},
		{typed: "/project-add", notice: "Unknown /project- command; nothing was sent"},
	}
	for _, tc := range cases {
		t.Run(tc.typed, func(t *testing.T) {
			final := runInput(t, uncertainDraftModel(t, ""), tc.typed+"\r\r"+ctrlC)
			if len(final.requests) != 0 || final.input.Value() != tc.typed || final.notice != tc.notice {
				t.Fatalf("typed %q: requests=%+v draft=%q notice=%q", tc.typed, final.requests, final.input.Value(), final.notice)
			}
			if row := final.fitNoticeRow(); row != final.notice {
				t.Fatalf("the 80-column notice row clipped the refusal: %q", row)
			}
		})
	}
}

func TestHelpFromAnotherSurfaceShowsTheContinuationCommand(t *testing.T) {
	m := typeText(t, paletteProgramModel(t, "Tasks", ""), "/help")
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	if rendered := flatView(m); m.surface != "Thread" || !strings.Contains(rendered, "Attempts: send /attempt-continue 7 to continue uncertain attempt #7") {
		t.Fatalf("/help on Tasks: surface=%q view=%q", m.surface, rendered)
	}
}
