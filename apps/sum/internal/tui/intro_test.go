package tui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func introQuit(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

func introText(m intro) string { return ansi.Strip(m.View().Content) }

func TestIntroSettlesIntoTheMarkAndWaitsForTheHost(t *testing.T) {
	var m tea.Model = intro{}
	for frame := 0; frame < introFrames; frame++ {
		var cmd tea.Cmd
		if m, cmd = m.Update(introTick{}); introQuit(cmd) {
			t.Fatalf("intro ended at frame %d before the host was ready", frame)
		}
	}
	m, _ = m.Update(introStatus("Starting the host"))
	text := introText(m.(intro))
	if !strings.Contains(text, strings.Join(introMark, "\n")) || !strings.Contains(text, "Starting the host") {
		t.Fatalf("settled intro:\n%s", text)
	}
	if _, cmd := m.Update(introReady{}); !introQuit(cmd) {
		t.Fatal("intro stayed open after the animation and the host were both done")
	}
}

func TestIntroPlaysOutAfterAnEarlyHost(t *testing.T) {
	var m tea.Model = intro{}
	m, cmd := m.Update(introReady{})
	if introQuit(cmd) {
		t.Fatal("intro ended before its animation")
	}
	if strings.Contains(introText(m.(intro)), introMark[0]) {
		t.Fatal("the mark is settled on the first frame")
	}
	for frame := 1; frame < introFrames; frame++ {
		if m, cmd = m.Update(introTick{}); introQuit(cmd) {
			t.Fatalf("intro ended at frame %d of %d", frame, introFrames)
		}
	}
	if _, cmd = m.Update(introTick{}); !introQuit(cmd) {
		t.Fatal("intro stayed open after its last frame")
	}
}

func TestIntroKeysSkipTheAnimationButNotTheHost(t *testing.T) {
	var m tea.Model = intro{}
	m, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if introQuit(cmd) {
		t.Fatal("a key ended the intro before the host was ready")
	}
	if !strings.Contains(introText(m.(intro)), strings.Join(introMark, "\n")) {
		t.Fatal("a skipped intro does not show the settled mark")
	}
	if _, cmd = m.Update(introReady{}); !introQuit(cmd) {
		t.Fatal("a skipped intro stayed open once the host was ready")
	}
}

func TestIntroEndsOnAHostFailureAndOnCancel(t *testing.T) {
	failed := errors.New("no user service manager")
	m, cmd := intro{}.Update(introReady{err: failed})
	if !introQuit(cmd) || !errors.Is(m.(intro).err, failed) {
		t.Fatalf("host failure: %v", m.(intro).err)
	}
	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyEscape}, {Code: 'c', Mod: tea.ModCtrl}} {
		m, cmd = intro{}.Update(key)
		if !introQuit(cmd) || !errors.Is(m.(intro).err, ErrCanceled) {
			t.Fatalf("%s: %v", key, m.(intro).err)
		}
	}
}

func TestIntroShowsOnlyTheStatusWhenTheMarkDoesNotFit(t *testing.T) {
	m := intro{width: introMarkWidth - 1, height: 24, status: "Starting the host", frame: introFrames}
	text := introText(m)
	if strings.Contains(text, "█") || !strings.Contains(text, "Starting the host") {
		t.Fatalf("narrow intro:\n%s", text)
	}
}
