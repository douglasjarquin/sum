package tui

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

var f5 = tea.KeyPressMsg{Code: tea.KeyF5}

// reloaded fails unless F5 ends m for the launcher to open again.
func reloaded(t *testing.T, m model, step string) model {
	t.Helper()
	next, cmd := m.Update(f5)
	got := next.(model)
	if !got.reloading || cmd == nil {
		t.Fatalf("%s: F5 did not reload (notice %q, reads %+v)", step, got.notice, got.reads)
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("%s: a reload must end the program", step)
	}
	return got
}

// refusedReload fails unless F5 leaves m running with notice, and changes
// nothing but the notice: the reads, the write log, the saved view and the
// draft stay as they were.
func refusedReload(t *testing.T, m model, notice, step string) model {
	t.Helper()
	next, cmd := m.Update(f5)
	got := next.(model)
	if got.reloading || cmd != nil || got.notice != notice {
		t.Fatalf("%s: F5 reload=%t cmd=%v notice %q, want refusal %q", step, got.reloading, cmd != nil, got.notice, notice)
	}
	if !reflect.DeepEqual(got.reads, m.reads) || !reflect.DeepEqual(got.written, m.written) || !reflect.DeepEqual(got.choice, m.choice) || got.input.Value() != m.input.Value() {
		t.Fatalf("%s: the refusal changed client state (reads %+v, was %+v)", step, got.reads, m.reads)
	}
	return got
}

func TestDevelopmentReload(t *testing.T) {
	m := model{input: newComposer()}
	if got, _ := m.handleKeyPress(f5); got.reloading {
		t.Fatal("ordinary session requested a rebuild")
	}
	m.development = true
	m.input.SetValue("draft")
	refusedReload(t, m, "Send or clear your draft before reloading", "with a draft")
	m.input.Reset()
	reloaded(t, m, "with an empty composer")
}

// F5 inside the palette is a palette key, and F5 after a palette action's
// Enter ends the held Enter as any other key does before reloading.
func TestReloadFollowsThePaletteRules(t *testing.T) {
	m := model{input: newComposer(), development: true, paletteOpen: true}
	if got, cmd := m.Update(f5); got.(model).reloading || cmd != nil {
		t.Fatal("F5 reloaded from inside the palette")
	}
	m.paletteOpen, m.paletteEnterHeld = false, true
	if got := reloaded(t, m, "after a palette Enter"); got.paletteEnterHeld {
		t.Fatal("the reload kept the palette Enter held")
	}
}

// The README's key rules for ./tui with a draft and the palette open: F5 is a
// palette key with no notice, Esc only closes the palette, and Ctrl+C exits.
func TestDevelopmentKeysWithThePaletteOpen(t *testing.T) {
	m := model{input: newComposer(), development: true}
	m.input.SetValue("draft")
	m = update(t, m, ctrlKey('p'))
	if !m.paletteOpen {
		t.Fatal("setup: Ctrl+P did not open the palette")
	}
	next, cmd := m.Update(f5)
	got := next.(model)
	if got.reloading || cmd != nil || got.notice != "" || !got.paletteOpen || got.input.Value() != "draft" {
		t.Fatalf("F5 in the palette: reload=%t cmd=%t notice=%q open=%t draft=%q", got.reloading, cmd != nil, got.notice, got.paletteOpen, got.input.Value())
	}
	if _, cmd := got.Update(ctrlKey('c')); cmd == nil {
		t.Fatal("Ctrl+C in the palette with a draft did not exit")
	} else if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("Ctrl+C in the palette with a draft did not exit")
	}
	next, cmd = got.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	got = next.(model)
	if cmd != nil || got.paletteOpen || got.input.Value() != "draft" {
		t.Fatalf("Esc in the palette: cmd=%t open=%t draft=%q, want only the palette closed", cmd != nil, got.paletteOpen, got.input.Value())
	}
	refusedReload(t, got, "Send or clear your draft before reloading", "after the palette closed")
}

// Esc ends the client in both modes, but only the ordinary host outlives it:
// the development host stops with the TUI. The footer and /help say so.
func TestEscHintNamesWhatEscStops(t *testing.T) {
	for _, tc := range []struct {
		development bool
		want, not   string
	}{
		{false, "Esc detach", "stop host"},
		{true, "Esc exit and stop host", "detach"},
	} {
		m := model{input: newComposer(), development: tc.development}
		footer := m.renderFooter(80)
		keys := footer[len(footer)-1]
		m.help = true
		help := strings.Join(m.renderThread(200), "\n")
		for name, text := range map[string]string{"footer": keys, "/help": help} {
			if !strings.Contains(text, tc.want) || strings.Contains(text, tc.not) {
				t.Errorf("development=%t %s = %q, want %q and no %q", tc.development, name, text, tc.want, tc.not)
			}
		}
		m.help = false
		if _, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape}); cmd == nil {
			t.Errorf("development=%t: Esc did not end the client", tc.development)
		} else if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Errorf("development=%t: Esc did not end the client", tc.development)
		}
	}
}

// A reload is refused while the operator waits for something the host has
// not answered, as the status line shows: a request in flight, or a typed
// read wanted or in flight. Once it is answered, F5 reloads.
func TestReloadWaitsForWhatTheOperatorAwaits(t *testing.T) {
	t.Run("HostRequestInFlight", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := readsClientOn(t, h, "cn_a")
		m.development = true
		m, _ = typeCommand(t, m, "/view-open summaries")
		if !m.busy || !strings.Contains(m.View().Content, "host request in flight") {
			t.Fatalf("setup: /view-open is not in flight (busy %t)", m.busy)
		}
		m = refusedReload(t, m, "Wait for the host request in flight before reloading", "while /view-open is in flight")
		m = update(t, m, answering(m, response{command: "open-view", interactive: true, value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}}}))
		settled(t, m)
		reloaded(t, m, "after /view-open was answered")
	})

	t.Run("TypedReadWantedBehindASnapshot", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := typedBehindASnapshot(t, h, "/connection-grants cn_a")
		m.development = true
		m = refusedReload(t, m, "Wait for the pending read before reloading", "while the typed read waits")
		m = h.serve(t, m)
		settled(t, m)
		reloaded(t, m, "after the typed read was answered")
	})

	t.Run("TypedReadInFlight", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := typedBehindASnapshot(t, h, "/connection-grants cn_a")
		m.development = true
		m = update(t, m, h.answer(t, m))
		if !m.reads.inFlight || m.reads.inFlightOrigin != readTyped || !m.reads.typedPending() || !strings.Contains(m.View().Content, "read pending") {
			t.Fatalf("setup: the typed read is not in flight (reads %+v)", m.reads)
		}
		m = refusedReload(t, m, "Wait for the pending read before reloading", "while the typed read is in flight")
		m = update(t, m, h.answer(t, m))
		reloaded(t, m, "after the typed read in flight was answered")
	})
}

// What the client keeps in memory does not refuse a reload and does not
// reach the next client: a background read in flight, the operator's
// inspection and grant-list targets, a chosen saved view and the
// dropped-reads row. The next client opens as any launch does, and its
// first snapshot takes the read slot.
func TestReloadLeavesTheReadModelToTheNextClient(t *testing.T) {
	summary := store.Result{ID: 1, Kind: "summary", Content: "a summary"}
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.results = []store.Result{summary}
	m := readsClientOn(t, h, "cn_a")
	m.development = true
	m, _ = typeCommand(t, m, "/connection-grants cn_a")
	m = h.serve(t, m)
	m, _ = m.wantRead(readInspection, "cn_a")
	m = h.serve(t, m)
	m, _ = typeCommand(t, m, "/view-open summaries")
	m = update(t, m, answering(m, response{command: "open-view", interactive: true, value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}, Results: []store.Result{summary}}}))
	m = h.serve(t, m)
	settled(t, m)
	if m.reads.inspectTarget != "cn_a" || m.reads.grantTarget != "cn_a" || m.choice.name != "summaries" {
		t.Fatalf("setup: targets %q/%q, view %q", m.reads.inspectTarget, m.reads.grantTarget, m.choice.name)
	}
	// A snapshot whose rows apply wants the targets read again in the
	// background (reads.go rule 3); the first of them is sent.
	m, _ = m.snapshot()
	m = update(t, m, h.answer(t, m))
	if !m.reads.inFlight || m.reads.inFlightOrigin != readBackground || m.reads.typedPending() || m.busy {
		t.Fatalf("setup: no background read in flight (reads %+v, busy %t)", m.reads, m.busy)
	}
	reloaded(t, m, "with a background read in flight, kept targets and a saved view")

	// The dropped-reads row ends with the client and does not refuse a
	// reload; the F5 key stays on the keys row beside it.
	d := typedBehindASnapshot(t, newReadHost(row("cn_a", "ae_1", "active", "ready")), "/connection-grants cn_a")
	d.development = true
	d = update(t, d, refused)
	if d.reads.droppedRow(79) == "" || !strings.Contains(d.View().Content, "F5 reload") {
		t.Fatalf("setup: dropped row %q, footer:\n%s", d.reads.droppedRow(79), d.View().Content)
	}
	reloaded(t, d, "with the dropped-reads row shown")

	next, err := newClient(filepath.Join(t.TempDir(), "host.sock"), "work", true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(next.reads, connectionReads{}) || !reflect.DeepEqual(next.choice, resultsChoice{}) || next.surface != "Thread" || next.reloading || next.pending != nil {
		t.Fatalf("the next client starts with state: reads %+v view %+v surface %q", next.reads, next.choice, next.surface)
	}
	next = update(t, next, initialSnapshot{})
	if !next.reads.inFlight || next.reads.inFlightKind != readSnapshot {
		t.Fatalf("the next client's first snapshot did not take the read slot (reads %+v)", next.reads)
	}
}
