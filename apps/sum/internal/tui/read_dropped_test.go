package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow the dropped-reads and supersession schedules of the
// thirteenth independent review of the ordered reads, and neighbors of
// each, on the model alone, with readHost standing in for the host.

const droppedGrants = "/connection-grants dropped: the host was lost; type it again"

// typedBehindASnapshot opens the thread, whose snapshot the host has not
// answered, and types each read in typed behind it.
func typedBehindASnapshot(t *testing.T, h *readHost, typed ...string) model {
	t.Helper()
	m := readsClientOn(t, h, "cn_a")
	m.width = 80
	m, _ = m.gotoSurface("Thread")
	for _, text := range typed {
		m, _ = typeCommand(t, m, text)
	}
	if !m.reads.inFlight || m.reads.inFlightKind != readSnapshot || !m.reads.typedPending() {
		t.Fatalf("setup: the typed reads are not waiting behind the snapshot (reads %+v)", m.reads)
	}
	return m
}

// droppedShown fails unless the dropped-reads row is want, on screen too,
// or absent when want is empty.
func droppedShown(t *testing.T, m model, want, step string) {
	t.Helper()
	got := m.reads.droppedRow(79)
	if got != want || (want != "" && !strings.Contains(m.View().Content, want)) || (want == "" && strings.Contains(m.View().Content, "dropped")) {
		t.Fatalf("%s: dropped row %q, want %q; notice %q", step, got, want, m.notice)
	}
}

// answeredWith is the host's answer to req, sent by the client: success with
// value, or err.
func answeredWith(req response, value protocol.Response, err error) response {
	req.value, req.err = value, err
	return req
}

// Review 13 findings P2 2, P2 3 and P2 4, the reviewer's schedules and
// neighbors: the dropped-reads row dates from the latest loss that dropped
// a typed read, even one already named; only a success or a rejection of a
// request the operator sent after that loss removes it, never a request
// that could not reach the host; and nothing reading Connections sends,
// on opening it or on a refresh there, removes it.
func TestTheDroppedReadsRowEndsOnlyWithAHostAnswerToTheOperator(t *testing.T) {
	board := protocol.Response{Board: &store.Board{}}
	rejected := &protocol.Rejection{Message: "database is locked"}

	// The reviewer's P2 2 schedule: the board, sent between two losses that
	// each drop the same typed read, is answered after the second.
	t.Run("RepeatedDropAfterARequestSentBetween", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := typedBehindASnapshot(t, h, "/connection-grants cn_a")
		m = update(t, m, refused)
		next, cmd := m.gotoSurface("Tasks")
		between := sentRequest(t, sentBy(cmd), "board")
		m, _ = typeCommand(t, next, "/connection-grants cn_a")
		if !m.reads.wanted[readGrants] || m.reads.origin[readGrants] != readTyped {
			t.Fatalf("setup: the second grant read does not wait (reads %+v)", m.reads)
		}
		m = update(t, m, refused)
		if m.reads.droppedAt != m.reads.losses {
			t.Fatalf("the repeated drop left the row dated at loss %d of %d", m.reads.droppedAt, m.reads.losses)
		}
		m = update(t, m, answeredWith(between, board, nil))
		droppedShown(t, m, droppedGrants, "after the board sent between the losses")
		next, cmd = m.gotoSurface("Tasks")
		m = update(t, next, answeredWith(sentRequest(t, sentBy(cmd), "board"), board, nil))
		droppedShown(t, m, "", "after a board sent after the second loss")
	})

	// The reviewer's P2 3 schedule and neighbors: a request sent after the
	// loss that cannot reach the host, by refusal or timeout, answers
	// nothing; a later rejection or success of one does.
	for _, failure := range []struct {
		name string
		err  error
	}{
		{"Refused", errors.New("dial unix: connection refused")},
		{"TimedOut", context.DeadlineExceeded},
	} {
		t.Run("BoardThatCannotReachTheHost/"+failure.name, func(t *testing.T) {
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			m := typedBehindASnapshot(t, h, "/connection-grants cn_a")
			m = update(t, m, refused)
			next, cmd := m.gotoSurface("Tasks")
			m = update(t, next, answeredWith(sentRequest(t, sentBy(cmd), "board"), protocol.Response{}, failure.err))
			droppedShown(t, m, droppedGrants, "after the board failed")
			next, cmd = m.gotoSurface("Tasks")
			m = update(t, next, answeredWith(sentRequest(t, sentBy(cmd), "board"), protocol.Response{}, rejected))
			droppedShown(t, m, "", "after a board the host rejected")
		})
	}

	// The reviewer's P2 4 schedule: opening Connections after the loss,
	// with its provider questions answered and then its list.
	t.Run("OpeningConnections", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := typedBehindASnapshot(t, h, "/connections")
		m = update(t, m, refused)
		next, cmd := m.gotoSurface("Connections")
		questions := sentRequest(t, sentBy(cmd), "list-provider-questions")
		if questions.operator {
			t.Fatalf("opening Connections sent its provider questions as the operator's request")
		}
		m = update(t, next, answeredWith(questions, protocol.Response{ProviderQuestions: []store.ProviderQuestion{}}, nil))
		droppedShown(t, m, "/connections dropped: the host was lost; type it again", "after the provider questions")
		m = h.serve(t, m)
		if m.reads.lastRows.IsZero() || m.reads.rowsFailed {
			t.Fatalf("setup: the list opening Connections was not applied (reads %+v)", m.reads)
		}
		droppedShown(t, m, "/connections dropped: the host was lost; type it again", "after the list")
	})

	// Ctrl+R on Connections reads it as opening it does.
	t.Run("RefreshOnConnections", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := typedBehindASnapshot(t, h, "/connection-grants cn_a")
		m = update(t, m, refused)
		m.surface = "Connections"
		next, cmd := m.Update(ctrlKey('r'))
		m = next.(model)
		m = update(t, m, answeredWith(sentRequest(t, sentBy(cmd), "list-provider-questions"), protocol.Response{}, nil))
		m = h.serve(t, m)
		droppedShown(t, m, droppedGrants, "after the refresh")
	})

	// Provider questions the operator types are the operator's request.
	t.Run("TypedProviderQuestions", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := typedBehindASnapshot(t, h, "/connection-grants cn_a")
		m = update(t, m, refused)
		next, cmd := typeCommand(t, m, "/questions")
		m = update(t, next, answeredWith(sentRequest(t, sentBy(cmd), "list-provider-questions"), protocol.Response{}, nil))
		droppedShown(t, m, "", "after the typed questions")
	})
}

// Review 13 finding P2 5, each supersession case: a typed read not yet
// sent is replaced by a newer read of another target of its kind, typed or
// not, and the newer one decides whether a read is pending and what a loss
// names; a typed read already sent that the operator retargets is
// superseded too, since its answer is not applied to the new target, so it
// no longer shows as pending.
func TestASupersededTypedReadIsNeitherPendingNorNamed(t *testing.T) {
	twoRows := func() *readHost {
		return newReadHost(row("cn_a", "ae_1", "active", "ready"), row("cn_b", "ae_1", "active", "ready"))
	}
	enterOnB := func(t *testing.T, m model) model {
		t.Helper()
		m.surface, m.bodyFocus, m.selectedConnectionID = "Connections", true, "cn_b"
		return update(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	}

	// (a) Enter on B replaces an unsent typed grant read for A: the
	// replacement is not typed, nothing is pending, and a loss names
	// nothing.
	t.Run("UnsentReplacedByEnter", func(t *testing.T) {
		m := typedBehindASnapshot(t, twoRows(), "/connection-grants cn_a")
		if m = enterOnB(t, m); m.reads.grantTarget != "cn_b" || m.reads.origin[readGrants] != readAsked || m.reads.typedPending() || strings.Contains(headerLine(m), "read pending") {
			t.Fatalf("Enter on B: target %q header %q (reads %+v)", m.reads.grantTarget, headerLine(m), m.reads)
		}
		droppedShown(t, update(t, m, refused), "", "after a loss")
	})

	// (b) A grant read typed for B replaces an unsent one typed for A: B
	// is typed, pending, and named once if a loss drops it.
	t.Run("UnsentReplacedByATypedRead", func(t *testing.T) {
		m := typedBehindASnapshot(t, twoRows(), "/connection-grants cn_a", "/connection-grants cn_b")
		if m.reads.grantTarget != "cn_b" || m.reads.origin[readGrants] != readTyped || !strings.Contains(headerLine(m), "read pending") {
			t.Fatalf("the typed read for B: target %q header %q (reads %+v)", m.reads.grantTarget, headerLine(m), m.reads)
		}
		droppedShown(t, update(t, m, refused), droppedGrants, "after a loss")
	})

	// (c) Enter on B while the grant read typed for A is in flight: A's
	// answer is not applied to B, so A is not pending; B's reads, asked
	// for, follow it and apply.
	t.Run("SentThenRetargetedByEnter", func(t *testing.T) {
		h := twoRows()
		h.grants["cn_a"] = []store.ConnectionGrant{{GrantID: "gr_a", ConnectionID: "cn_a", AccountEpoch: "ae_1"}}
		h.grants["cn_b"] = []store.ConnectionGrant{{GrantID: "gr_b", ConnectionID: "cn_b", AccountEpoch: "ae_1"}}
		m := readsClientOn(t, h, "cn_a")
		if m, _ = typeCommand(t, m, "/connection-grants cn_a"); !m.reads.inFlight || m.reads.inFlightConnection != "cn_a" || !strings.Contains(headerLine(m), "read pending") {
			t.Fatalf("setup: the typed read for A is not in flight and pending: %q (reads %+v)", headerLine(m), m.reads)
		}
		held := h.answer(t, m)
		if m = enterOnB(t, m); m.reads.typedPending() || strings.Contains(headerLine(m), "read pending") || !m.reads.inFlight || m.reads.inFlightConnection != "cn_a" {
			t.Fatalf("the retargeted read in flight still shows as pending: %q (reads %+v)", headerLine(m), m.reads)
		}
		if m = update(t, m, held); m.grantsFor == "cn_a" || strings.Contains(headerLine(m), "read pending") {
			t.Fatalf("A's answer applied to the grants shown, for %q: header %q", m.grantsFor, headerLine(m))
		}
		if m = h.serve(t, m); m.grantsFor != "cn_b" || len(m.connectionGrants) != 1 || m.connectionGrants[0].GrantID != "gr_b" {
			t.Fatalf("B's grants are not shown: for %q %+v", m.grantsFor, m.connectionGrants)
		}
	})

	// Neighbors of (c): a grant read typed for B while A's is in flight is
	// pending as B; Enter on A itself leaves A pending until its answer,
	// which applies.
	t.Run("SentThenATypedReadForB", func(t *testing.T) {
		m := readsClientOn(t, twoRows(), "cn_a")
		m, _ = typeCommand(t, m, "/connection-grants cn_a")
		if m, _ = typeCommand(t, m, "/connection-grants cn_b"); !m.reads.typedPending() || m.reads.origin[readGrants] != readTyped {
			t.Fatalf("the typed read for B is not pending (reads %+v)", m.reads)
		}
	})
	t.Run("SentThenEnterOnTheSameConnection", func(t *testing.T) {
		h := twoRows()
		h.grants["cn_a"] = []store.ConnectionGrant{{GrantID: "gr_a", ConnectionID: "cn_a", AccountEpoch: "ae_1"}}
		m := readsClientOn(t, h, "cn_a")
		m, _ = typeCommand(t, m, "/connection-grants cn_a")
		held := h.answer(t, m)
		m.surface, m.bodyFocus = "Connections", true
		if m = update(t, m, tea.KeyPressMsg{Code: tea.KeyEnter}); !strings.Contains(headerLine(m), "read pending") {
			t.Fatalf("Enter on A ended the typed read for A in flight: %q (reads %+v)", headerLine(m), m.reads)
		}
		if m = update(t, m, held); m.grantsFor != "cn_a" || strings.Contains(headerLine(m), "read pending") {
			t.Fatalf("A's answer: grants for %q header %q", m.grantsFor, headerLine(m))
		}
	})
}
