package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow review 29's findings, each a statement the
// documentation made without the condition the code checks: when the host
// read an answer, the origin and current target of a background read,
// whether a grant read's connection is still the target, whether a
// snapshot applied, whether a later read of a view was answered while its
// view was chosen, whether a failed Results list was itself obsolete,
// whether Ctrl+R was ignored while busy, what a quiet poll reads, which
// sends move the turn, and which answers free the slot. The last tests pin
// the real history transition of an older snapshot and two limits the
// randomized harness excludes.

// twoRows is a host at sequence 1 with connections cn_a and cn_b, both
// ready.
func twoRows() *storeHost {
	return &storeHost{sequence: 1, next: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready"), row("cn_b", "ae_1", "active", "ready")}}
}

// rowAnswer is h's answer to req, with an inspection reading the row of
// the connection it names, or refused if h holds none.
func rowAnswer(h *storeHost, req response) response {
	answer := h.answer(req, "")
	if req.command != "inspect-connection" {
		return answer
	}
	answer.value = protocol.Response{}
	index := slices.IndexFunc(h.rows, func(connection store.Connection) bool { return connection.ConnectionID == req.connectionID })
	if index < 0 {
		answer.err = &protocol.Rejection{Message: "connection not found"}
		return answer
	}
	shown := h.rows[index]
	answer.value.Connection, answer.value.CredentialState = &shown, "ready"
	return answer
}

// answerRows answers each request, read when it is delivered, and every
// request sent in reply, and returns each connection read it answered, as
// its command and connection.
func (d *driven) answerRows(sent []response) []string {
	var reads []string
	for range 64 {
		if len(sent) == 0 {
			return reads
		}
		req := sent[0]
		if req.readToken != 0 {
			reads = append(reads, strings.TrimSpace(req.command+" "+req.connectionID))
		}
		answer := rowAnswer(d.h, req)
		if req.command == "open-view" {
			answer = d.h.answer(req, req.name)
		}
		sent = append(sent[1:], d.deliver(answer)...)
	}
	d.t.Fatal("the client kept sending requests")
	return reads
}

// enter presses Enter on connection id's row of the Connections surface.
func (d *driven) enter(id string) []response {
	d.t.Helper()
	d.m.surface, d.m.bodyFocus, d.m.selectedConnectionID = "Connections", true, id
	return d.deliver(tea.KeyPressMsg{Code: tea.KeyEnter})
}

// Review 29 finding P2 1 (the reviewer's TestReview29Age, first part): a
// change to custody alone shows only in a read the host served after it.
//
// Snapshot: a snapshot read while cn_a is ready is held, the host's
// reported health changes to unverified without a store update, and the
// held snapshot is delivered: it applies and shows ready. The idle list a
// minute after it was sent is the first read the host serves after the
// change, and shows unverified.
// Epoch: an inspection of cn_a that succeeds at another account epoch is
// not applied, so its health does not show, and the custody state shown
// for cn_a is dropped.
func TestACustodyChangeShowsOnlyInAReadTheHostServedAfterIt(t *testing.T) {
	t.Parallel()
	t.Run("Snapshot", func(t *testing.T) {
		now := time.Unix(1_800_000_000, 0)
		h := &storeHost{sequence: 1, next: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
		d := clockedDriven(t, h, &now)
		read := h.answer(sentRequest(t, d.run(d.m.snapshot()), "snapshot"), "")
		h.rows[0].HealthState = "unverified"
		if d.answerAll(d.deliver(read)); d.m.connections[0].HealthState != "ready" || d.m.reads.rowsFailed {
			t.Fatalf("the snapshot read before the change shows %q (rows failed %t), want ready", d.m.connections[0].HealthState, d.m.reads.rowsFailed)
		}
		now = now.Add(idleRefreshInterval)
		if reads := d.answerRows(d.deliver(emptyPoll())); !slices.Equal(reads, []string{"list-connections"}) || d.m.connections[0].HealthState != "unverified" {
			t.Fatalf("the idle list: reads %v, health %q; want one list showing unverified", reads, d.m.connections[0].HealthState)
		}
	})
	t.Run("Epoch", func(t *testing.T) {
		h := &storeHost{sequence: 1, next: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
		d := drivenClient(t, h)
		d.m.credentialStates = map[string]string{"cn_a": "ready"}
		inspection := sentRequest(t, d.enter("cn_a"), "inspect-connection")
		answer := rowAnswer(h, inspection)
		other := row("cn_a", "ae_2", "active", "unverified")
		answer.value.Connection, answer.value.CredentialState = &other, "expired"
		d.answerRows(d.deliver(answer))
		if shown := d.m.connections[0]; shown.AccountEpoch != "ae_1" || shown.HealthState != "ready" {
			t.Fatalf("the inspection at another epoch was applied: row %+v", shown)
		}
		if state, ok := d.m.credentialStates["cn_a"]; ok {
			t.Fatalf("the custody state %q stays shown after an inspection at another epoch", state)
		}
	})
}

// Review 29 finding P2 2 (the reviewer's TestReview29Age, second part): a
// read the client sends on its own goes to the target current when it is
// sent, so the old target's read is not sent again.
//
// Abandoned: cn_a is inspected, and a snapshot that applies starts the
// automatic inspection of cn_a, held. Enter on cn_b abandons it; only
// inspection cn_b and grants cn_b follow, and the held answer about cn_a
// changes nothing.
// Waiting: with the Connections list held, Enter on cn_a twice and then on
// cn_b sends only the reads of cn_b after the list, without a loss.
func TestABackgroundReadFollowsTheCurrentTarget(t *testing.T) {
	t.Parallel()
	t.Run("Abandoned", func(t *testing.T) {
		h := twoRows()
		d := drivenClient(t, h)
		d.answerRows(d.enter("cn_a"))
		h.sequence, h.next = 2, 2
		snapshot := sentRequest(t, d.deliver(h.poll(d.m)), "snapshot")
		held := sentRequest(t, d.deliver(rowAnswer(h, snapshot)), "inspect-connection")
		if held.connectionID != "cn_a" || d.m.reads.inFlightOrigin != readBackground {
			t.Fatalf("setup: the read in flight is %s %q from origin %d, want the automatic inspection of cn_a", held.command, held.connectionID, d.m.reads.inFlightOrigin)
		}
		if reads := d.answerRows(d.enter("cn_b")); !slices.Equal(reads, []string{"inspect-connection cn_b", "list-connection-grants cn_b"}) {
			t.Fatalf("after Enter on cn_b the client read %v, want inspection and grants of cn_b only", reads)
		}
		before := otherThanConnectionState(d.m)
		if reads := d.answerRows(d.deliver(rowAnswer(h, held))); len(reads) != 0 || otherThanConnectionState(d.m) != before || d.m.reads.inspectTarget != "cn_b" {
			t.Fatalf("the abandoned answer about cn_a sent %v or changed the client (target %q)", reads, d.m.reads.inspectTarget)
		}
		settled(t, d.m)
	})
	t.Run("Waiting", func(t *testing.T) {
		h := twoRows()
		d := drivenClient(t, h)
		sent := d.run(d.m.gotoSurface("Connections"))
		d.answerAll([]response{sentRequest(t, sent, "list-provider-questions")})
		list := sentRequest(t, sent, "list-connections")
		for range 2 {
			if sent := d.enter("cn_a"); len(sent) != 0 {
				t.Fatalf("setup: Enter on cn_a sent %d requests while the list was in flight", len(sent))
			}
		}
		d.enter("cn_b")
		if reads := d.answerRows([]response{list}); !slices.Equal(reads, []string{"list-connections", "inspect-connection cn_b", "list-connection-grants cn_b"}) {
			t.Fatalf("the client read %v, want the list and then cn_b's reads only", reads)
		}
		settled(t, d.m)
	})
}

// Review 29 finding P2 2 (the reviewer's TestReview29Queue): a loss drops
// only the reads the operator or the projection asked for.
//
// Background: both targets are cn_a, a snapshot applies, and the poll is
// lost while the automatic inspection is in flight and the automatic grant
// list waits. Delivering the discarded inspection sends grants cn_a while
// the host is still lost.
// Asked: the grant list waiting at the loss is the one Enter asked for, so
// the loss drops it and nothing is sent after the discarded answer.
func TestALossKeepsTheBackgroundReadsTheClientWants(t *testing.T) {
	t.Parallel()
	for _, asked := range []bool{false, true} {
		t.Run(map[bool]string{false: "Background", true: "Asked"}[asked], func(t *testing.T) {
			h := twoRows()
			d := drivenClient(t, h)
			var held response
			if asked {
				sent := d.run(d.m.gotoSurface("Connections"))
				d.answerAll([]response{sentRequest(t, sent, "list-provider-questions")})
				held = sentRequest(t, sent, "list-connections")
				d.enter("cn_a")
			} else {
				d.answerRows(d.enter("cn_a"))
				h.sequence, h.next = 2, 2
				snapshot := sentRequest(t, d.deliver(h.poll(d.m)), "snapshot")
				held = sentRequest(t, d.deliver(rowAnswer(h, snapshot)), "inspect-connection")
			}
			if !d.m.reads.wanted[readGrants] || d.m.reads.asked(readGrants) != asked {
				t.Fatalf("setup: grants wanted %t asked %t, want wanted and asked %t", d.m.reads.wanted[readGrants], d.m.reads.asked(readGrants), asked)
			}
			d.deliver(refused)
			sent := d.deliver(rowAnswer(h, held))
			grants := slices.IndexFunc(sent, func(req response) bool { return req.command == "list-connection-grants" })
			if asked {
				if grants >= 0 || d.m.reads.wanted[readGrants] {
					t.Fatalf("the asked grant list was sent after the loss (sent %d, wanted %t)", len(sent), d.m.reads.wanted[readGrants])
				}
				return
			}
			if grants < 0 || sent[grants].connectionID != "cn_a" || d.m.connected || !strings.Contains(headerLine(d.m), "OFFLINE") {
				t.Fatalf("the automatic grant list: sent %t, connected %t, header %q; want grants of cn_a sent while offline", grants >= 0, d.m.connected, headerLine(d.m))
			}
		})
	}
}

// Review 29 finding P2 2 (the reviewer's TestReview29Queue, forgetting): a
// target is forgotten by the token of the rows' send, not by when the host
// served them. Grants of cn_b are asked for while an earlier snapshot is
// in flight; cn_b is removed and the snapshot served after, lacking it:
// both targets survive, and the reads asked for are sent. A snapshot sent
// after the ask and lacking cn_b forgets them.
func TestATargetSurvivesRowsSentBeforeItWasAskedFor(t *testing.T) {
	t.Parallel()
	h := twoRows()
	d := drivenClient(t, h)
	snapshot := sentRequest(t, d.run(d.m.snapshot()), "snapshot")
	if sent := d.enter("cn_b"); len(sent) != 0 {
		t.Fatalf("setup: Enter on cn_b sent %d requests while the snapshot was in flight", len(sent))
	}
	h.rows, h.sequence, h.next = h.rows[:1], 2, 2
	reads := d.answerRows([]response{snapshot})
	if !slices.Equal(reads, []string{"snapshot", "inspect-connection cn_b", "list-connection-grants cn_b"}) || d.m.reads.inspectTarget != "cn_b" || d.m.reads.grantTarget != "cn_b" {
		t.Fatalf("reads %v, targets %q and %q; want cn_b's reads sent and both targets kept", reads, d.m.reads.inspectTarget, d.m.reads.grantTarget)
	}
	if d.answerRows(d.refresh()); d.m.reads.inspectTarget != "" || d.m.reads.grantTarget != "" {
		t.Fatalf("a snapshot sent after the ask kept the targets %q and %q", d.m.reads.inspectTarget, d.m.reads.grantTarget)
	}
}

// Review 29 finding P2 3 (the reviewer's TestReview29Age, forgotten
// target): cn_b's grant list fails, so Grants unknown shows; cn_b is
// removed and a snapshot sent after the ask applies without it. The target
// is forgotten, and Grants unknown ends with it, without another choice or
// a grant list that applies.
func TestForgettingTheGrantTargetEndsGrantsUnknown(t *testing.T) {
	t.Parallel()
	h := twoRows()
	d := drivenClient(t, h)
	sent := d.deliver(rowAnswer(h, sentRequest(t, d.enter("cn_b"), "inspect-connection")))
	d.answerRows(d.deliver(failedList(rowAnswer(h, sentRequest(t, sent, "list-connection-grants")), locked)))
	if !d.m.reads.grantsFailed || !strings.Contains(d.m.View().Content, "Grants unknown") {
		t.Fatalf("setup: grants failed %t; want Grants unknown shown on cn_b", d.m.reads.grantsFailed)
	}
	h.rows, h.sequence, h.next = h.rows[:1], 2, 2
	d.answerRows(d.deliver(h.poll(d.m)))
	if d.m.reads.grantTarget != "" || d.m.reads.grantsFailed || strings.Contains(d.m.View().Content, "Grants unknown") {
		t.Fatalf("after the snapshot without cn_b: target %q, grants failed %t", d.m.reads.grantTarget, d.m.reads.grantsFailed)
	}
}

// Review 29 finding P2 3 (the reviewer's TestReview29Pending): a typed
// grant read in flight is pending only while its connection is the grant
// target and its answer is not discarded.
//
// Retarget: /connection-grants cn_a is typed and held; Enter on cn_b hides
// read pending, and Enter on cn_a shows it again, with both new reads
// asked, not typed. The held answer then applies to cn_a and ends it.
// Revoked: a revocation the client made on cn_a discards the typed read in
// flight, so read pending ends before its answer arrives, without a loss
// or another target, and that answer is not applied.
func TestATypedGrantReadIsPendingWhileItsConnectionIsTheTarget(t *testing.T) {
	t.Parallel()
	for _, revoked := range []bool{false, true} {
		t.Run(map[bool]string{false: "Retarget", true: "Revoked"}[revoked], func(t *testing.T) {
			h := twoRows()
			d := drivenClient(t, h)
			pending := func() bool { return strings.Contains(headerLine(d.m), "read pending") }
			typed, cmd := typeCommand(t, d.m, "/connection-grants cn_a")
			held := sentRequest(t, d.run(typed, cmd), "list-connection-grants")
			if !pending() {
				t.Fatal("setup: the typed grant read is not pending")
			}
			answer := rowAnswer(h, held)
			grant := store.ConnectionGrant{GrantID: "cg_1", ConnectionID: "cn_a", AccountEpoch: "ae_1", ActionID: "notion.read_page", GrantKind: "standing"}
			answer.value.ConnectionGrants = []store.ConnectionGrant{grant}
			if revoked {
				revocation := grant
				revocation.RevokedAt = 1
				d.deliver(response{command: "revoke-connection-grant", connectionID: "cn_a", mutation: true, interactive: true, value: protocol.Response{ConnectionGrant: &revocation}})
				if pending() || !d.m.reads.inFlight || !d.m.reads.discard || d.m.reads.losses != 0 || d.m.reads.grantTarget != "cn_a" {
					t.Fatalf("after the revocation: pending %t (reads %+v); want the typed read discarded in flight", pending(), d.m.reads)
				}
				if d.deliver(answer); d.m.grantsFor == "cn_a" {
					t.Fatalf("the discarded grant list was applied: %+v", d.m.connectionGrants)
				}
				return
			}
			d.enter("cn_b")
			if pending() || d.m.reads.origin[readGrants] != readAsked {
				t.Fatalf("after Enter on cn_b: pending %t, grants origin %d", pending(), d.m.reads.origin[readGrants])
			}
			d.enter("cn_a")
			if !pending() || d.m.reads.origin[readGrants] != readAsked || d.m.reads.origin[readInspection] != readAsked {
				t.Fatalf("after Enter on cn_a: pending %t, origins %v; want pending again with asked reads", pending(), d.m.reads.origin)
			}
			sent := d.deliver(answer)
			if pending() || d.m.grantsFor != "cn_a" || len(d.m.connectionGrants) != 1 {
				t.Fatalf("the held answer: pending %t, grants of %q %+v; want cn_a's applied", pending(), d.m.grantsFor, d.m.connectionGrants)
			}
			d.answerRows(sent)
		})
	}
}

// Review 29 finding P2 4 (the reviewer's TestReview29Confirm): Thread's
// snapshot is sent, and Tasks' board is answered while it is in flight.
// Rejected: the snapshot is rejected (locked), so it applies nothing and
// owes no confirmation: three quiet polls take no snapshot.
// Applied: the snapshot applies and owes one, which the polls take.
// Discarded: a loss discards the snapshot, which still applies all but
// connection state, so it owes one too.
func TestOnlyASnapshotThatAppliesOwesAConfirmation(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{"Rejected", "Applied", "Discarded"} {
		t.Run(answer, func(t *testing.T) {
			h := &storeHost{sequence: 1, next: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
			h.tasks = []store.WorkTask{{ID: 1, Title: "task 1", Lifecycle: "open", Group: store.GroupWaiting}}
			d := drivenClient(t, h)
			d.m.surface = "Tasks"
			snapshot := sentRequest(t, d.run(d.m.gotoSurface("Thread")), "snapshot")
			d.answerAll([]response{sentRequest(t, d.run(d.m.gotoSurface("Tasks")), "board")})
			read := h.answer(snapshot, "")
			switch answer {
			case "Rejected":
				read = failedList(read, locked)
			case "Discarded":
				d.deliver(refused)
			}
			d.answerAll(d.deliver(read))
			if want := answer != "Rejected"; d.m.reads.confirm != want {
				t.Fatalf("confirmation owed %t, want %t", d.m.reads.confirm, want)
			}
			if answer == "Discarded" {
				return
			}
			if got, want := d.cursorPolls(3), map[string]int{"Rejected": 0, "Applied": 1}[answer]; got != want {
				t.Fatalf("three quiet polls took %d snapshots, want %d", got, want)
			}
		})
	}
}

// Review 29 finding P2 5 (the reviewer's TestReview29Views): summaries is
// opened (read 1); summary 3 is added, and a poll's snapshot applies and
// sends the client's own read of summaries (2), held. /view-open notes is
// typed (3), Results opened (4) and answered, and read 3 answered while
// the newest results are chosen. /view-open summaries is typed again (5)
// and held, and read 2 delivered.
// Chosen (the reviewer's schedule): read 3 was answered while its view was
// not chosen, so read 2 applies, [1 2 3] to [1 3].
// Answered: Results is not opened, so read 3 is answered while notes is
// chosen, and bounds read 2, which is ignored.
func TestOnlyAViewReadAnsweredWhileItsViewWasChosenBoundsAnEarlierOne(t *testing.T) {
	t.Parallel()
	for _, results := range []bool{true, false} {
		t.Run(map[bool]string{true: "Chosen", false: "Answered"}[results], func(t *testing.T) {
			h := viewHost(2)
			d := drivenClient(t, h)
			open := func(name string) response {
				t.Helper()
				typed, cmd := typeCommand(t, d.m, "/view-open "+name)
				return sentRequest(t, d.run(typed, cmd), "open-view")
			}
			d.answerAll(d.deliver(h.answer(open("summaries"), "summaries")))
			add(h, "summary")
			own := d.deliverAnswering(h.poll(d.m))
			if len(own) != 1 || own[0].resultsRead != 2 {
				t.Fatalf("setup: the snapshot sent %d own reads, want read 2", len(own))
			}
			notes := open("notes")
			want, answered := "[1 3]", uint64(2)
			if results {
				d.answerAll([]response{sentRequest(t, d.run(d.m.gotoSurface("Results")), "list-results")})
				if ids(d.m.results) != "[1 2 3]" {
					t.Fatalf("setup: the Results list shows %s", ids(d.m.results))
				}
			} else {
				want, answered = "[2]", 3
			}
			d.answerAll(d.deliver(h.answer(notes, "notes")))
			again := open("summaries")
			if d.answerAll(d.deliver(h.answer(own[0], "summaries"))); ids(d.m.results) != want || d.m.choice.answered != answered {
				t.Fatalf("read 2 delivered: rows %s, answered %d; want %s, %d", ids(d.m.results), d.m.choice.answered, want, answered)
			}
			if d.answerAll(d.deliver(h.answer(again, "summaries"))); ids(d.m.results) != "[1 3]" {
				t.Fatalf("read 5 shows %s, want [1 3]", ids(d.m.results))
			}
			settled(t, d.m)
		})
	}
}

// Review 29 finding P2 6 (the reviewer's TestReview29Lists): Results list A
// is sent and held, a later list B applies ([1 2]), summaries is opened
// ([1]), and Results opened again sends list C, held.
// Earlier: A is rejected: a list sent after it applied, so it changes
// nothing, with the newest results chosen and rows [1] that are not the
// newest kept; C rejected then marks the rows and owes a snapshot, which
// the next quiet poll takes.
// SnapshotInFlight: C is rejected while a snapshot is in flight, so the
// rows are marked and no snapshot is owed, even when that snapshot is
// then rejected: three quiet polls take none, and the marker stays.
func TestOnlyAFailedResultsListNoLaterListBoundsMarksTheRows(t *testing.T) {
	t.Parallel()
	for _, inFlight := range []bool{false, true} {
		t.Run(map[bool]string{false: "Earlier", true: "SnapshotInFlight"}[inFlight], func(t *testing.T) {
			h := viewHost(2)
			d := drivenClient(t, h)
			first := sentRequest(t, d.run(d.m.gotoSurface("Results")), "list-results")
			d.answerAll([]response{sentRequest(t, d.run(d.m.gotoSurface("Results")), "list-results")})
			typed, cmd := typeCommand(t, d.m, "/view-open summaries")
			d.answerAll(d.deliver(h.answer(sentRequest(t, d.run(typed, cmd), "open-view"), "summaries")))
			last := sentRequest(t, d.run(d.m.gotoSurface("Results")), "list-results")
			marked := func(step string, stale, owed bool) {
				t.Helper()
				if d.m.choice.name != "" || ids(d.m.results) != "[1]" || ids(d.m.choice.newest) != "[1 2]" || d.m.choice.stale != stale || d.m.reads.owed != owed {
					t.Fatalf("%s: chosen %q, rows %s, newest kept %s, stale %t owed %t; want newest chosen, [1], [1 2], %t, %t", step, d.m.choice.name, ids(d.m.results), ids(d.m.choice.newest), d.m.choice.stale, d.m.reads.owed, stale, owed)
				}
			}
			if !inFlight {
				d.answerAll(d.deliver(failedList(h.answer(first, ""), locked)))
				marked("A rejected", false, false)
				d.answerAll(d.deliver(failedList(h.answer(last, ""), locked)))
				marked("C rejected", true, true)
				if snapshots := d.cursorPolls(1); snapshots != 1 || ids(d.m.results) != "[1 2]" || d.m.choice.stale {
					t.Fatalf("the quiet poll took %d snapshots, rows %s, stale %t", snapshots, ids(d.m.results), d.m.choice.stale)
				}
				return
			}
			snapshot := sentRequest(t, d.run(d.m.snapshot()), "snapshot")
			d.answerAll(d.deliver(failedList(h.answer(last, ""), locked)))
			marked("C rejected", true, false)
			d.answerAll(d.deliver(failedList(h.answer(snapshot, ""), locked)))
			marked("the snapshot rejected", true, false)
			if snapshots := d.rejectingPolls(3); snapshots != 0 {
				t.Fatalf("three quiet polls took %d snapshots, want none", snapshots)
			}
			marked("after three polls", true, false)
		})
	}
}

// Review 29 finding P2 7 (the reviewer's TestReview29Busy): /view-open
// summaries is typed, and Ctrl+R pressed before its answer is ignored:
// nothing is sent and no snapshot is wanted. After the answer, Ctrl+R
// takes one.
func TestCtrlRDoesNothingWhileBusy(t *testing.T) {
	t.Parallel()
	h := viewHost(2)
	d := drivenClient(t, h)
	typed, cmd := typeCommand(t, d.m, "/view-open summaries")
	open := sentRequest(t, d.run(typed, cmd), "open-view")
	if sent := d.refresh(); len(sent) != 0 || !d.m.busy || d.m.reads.wanted[readSnapshot] || d.m.reads.inFlight {
		t.Fatalf("Ctrl+R while busy sent %d requests (busy %t, reads %+v)", len(sent), d.m.busy, d.m.reads)
	}
	d.answerAll(d.deliver(h.answer(open, "summaries")))
	if snapshots := d.answerAll(d.refresh()); snapshots != 1 || d.m.busy {
		t.Fatalf("Ctrl+R after the answer took %d snapshots (busy %t)", snapshots, d.m.busy)
	}
}

// Review 29 finding P2 8 (the reviewer's TestReview29Recovery): summaries
// is chosen, a pause's acknowledgement is lost, and the reconnection's
// snapshot is rejected. Five quiet polls read connection state only: the
// view stays chosen, and no read of it is sent or wanted. A snapshot that
// applies, for the next update, reads it.
func TestAfterARejectedRecoveryAChosenViewIsReadOnlyWhenASnapshotApplies(t *testing.T) {
	t.Parallel()
	h := viewHost(2)
	d := drivenClient(t, h)
	typed, cmd := typeCommand(t, d.m, "/view-open summaries")
	d.answerAll(d.deliver(h.answer(sentRequest(t, d.run(typed, cmd), "open-view"), "summaries")))
	d.m = lostAck(t, d.m, "cn_a")
	snapshot := sentRequest(t, d.deliver(h.poll(d.m)), "snapshot")
	d.answerAll(d.deliver(failedList(h.answer(snapshot, ""), locked)))
	if d.cursorPolls(5); d.m.choice.name != "summaries" || d.m.choice.sent != 1 || d.m.choice.out != 0 || d.m.choice.wanted || d.m.detachedMutation == "" {
		t.Fatalf("after five quiet polls: chosen %q, view reads sent %d out %d wanted %t, detached %q", d.m.choice.name, d.m.choice.sent, d.m.choice.out, d.m.choice.wanted, d.m.detachedMutation)
	}
	add(h, "summary")
	if snapshots := d.cursorPolls(1); snapshots != 1 || d.m.choice.sent != 2 || ids(d.m.results) != "[1 3]" {
		t.Fatalf("the update poll took %d snapshots, view reads sent %d, rows %s", snapshots, d.m.choice.sent, ids(d.m.results))
	}
}

// Review 29 finding P2 9: the turn follows the last kind sent that was not
// overdue. After a snapshot with no targets, the clock moves a minute and
// an empty poll sends the idle list, which counts as wanted since that
// snapshot was sent and is overdue, so the turn stays at the snapshot.
func TestAnIdleListKeepsTheTurnAndCountsFromTheRowsItRefreshes(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	h := &storeHost{sequence: 1, next: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
	d := clockedDriven(t, h, &now)
	sentAt := d.m.reads.lastRows
	now = now.Add(idleRefreshInterval)
	list := sentRequest(t, d.deliver(emptyPoll()), "list-connections")
	if d.m.reads.inFlightKind != readList || d.m.reads.last != readSnapshot || !d.m.reads.inFlightWantedAt.Equal(sentAt) {
		t.Fatalf("the idle list: in flight %s, last %s, wanted since %v; want the turn at the snapshot and wanted since %v", readCommands[d.m.reads.inFlightKind], readCommands[d.m.reads.last], d.m.reads.inFlightWantedAt, sentAt)
	}
	d.answerAll(d.deliver(h.answer(list, "")))
	settled(t, d.m)
}

// Review 29 finding P2 10: only the answer carrying the token of the read
// in flight frees the slot, and a discarded one is applied without its
// connection state, or not at all for a background read.
//
// OtherToken: an answer carrying the next token leaves the snapshot in
// flight and is not applied.
// Discarded: a loss discards the snapshot in flight; its answer frees the
// slot, installs the board, moves the update position in the same history
// and shows the host connected, but not its rows.
// Background: a loss discards the idle list in flight; its answer frees
// the slot and changes nothing, the host still shown offline.
// Busy: a typed /connections in flight when a typed /view-open takes the
// busy state, and answered before it, leaves it held.
func TestOnlyTheMatchingAnswerFreesTheSlotAndADiscardedOneKeepsConnectionState(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, now *time.Time) (*storeHost, *driven) {
		h := &storeHost{sequence: 1, next: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
		h.tasks = []store.WorkTask{{ID: 1, Title: "task 1", Lifecycle: "open", Group: store.GroupWaiting}}
		return h, clockedDriven(t, h, now)
	}
	change := func(h *storeHost) {
		h.sequence, h.next = 2, 2
		h.rows = []store.Connection{row("cn_a", "ae_1", "active", "expired")}
		h.tasks = append(slices.Clone(h.tasks), store.WorkTask{ID: 2, Title: "task 2", Lifecycle: "open", Group: store.GroupBacklog})
	}
	t.Run("OtherToken", func(t *testing.T) {
		now := time.Unix(1_800_000_000, 0)
		h, d := start(t, &now)
		snapshot := sentRequest(t, d.run(d.m.snapshot()), "snapshot")
		change(h)
		other := h.answer(snapshot, "")
		other.readToken++
		if sent := d.deliver(other); len(sent) != 0 || !d.m.reads.inFlight || d.m.reads.token != snapshot.readToken || findTask(d.m.board, 2) != nil || d.m.sequence != 1 {
			t.Fatalf("the answer with another token: sent %d, in flight %t, task 2 shown %t, sequence %d", len(sent), d.m.reads.inFlight, findTask(d.m.board, 2) != nil, d.m.sequence)
		}
		if d.answerAll(d.deliver(h.answer(snapshot, ""))); findTask(d.m.board, 2) == nil || d.m.sequence != 2 {
			t.Fatal("the matching answer was not applied")
		}
	})
	t.Run("Discarded", func(t *testing.T) {
		now := time.Unix(1_800_000_000, 0)
		h, d := start(t, &now)
		snapshot := sentRequest(t, d.run(d.m.snapshot()), "snapshot")
		change(h)
		read := h.answer(snapshot, "")
		d.deliver(refused)
		history := d.m.history
		d.deliver(read)
		if d.m.reads.inFlight || findTask(d.m.board, 2) == nil || d.m.sequence != 2 || d.m.history != history || !d.m.connected || d.m.connections[0].HealthState != "ready" {
			t.Fatalf("the discarded snapshot: in flight %t, task 2 shown %t, sequence %d in history %d (was %d), connected %t, health %q", d.m.reads.inFlight, findTask(d.m.board, 2) != nil, d.m.sequence, d.m.history, history, d.m.connected, d.m.connections[0].HealthState)
		}
	})
	t.Run("Background", func(t *testing.T) {
		now := time.Unix(1_800_000_000, 0)
		h, d := start(t, &now)
		now = now.Add(idleRefreshInterval)
		list := sentRequest(t, d.deliver(emptyPoll()), "list-connections")
		change(h)
		read := h.answer(list, "")
		d.deliver(refused)
		before := otherThanConnectionState(d.m)
		if d.deliver(read); d.m.reads.inFlight || d.m.connected || d.m.connections[0].HealthState != "ready" || otherThanConnectionState(d.m) != before {
			t.Fatalf("the discarded background list: in flight %t, connected %t, health %q", d.m.reads.inFlight, d.m.connected, d.m.connections[0].HealthState)
		}
	})
	t.Run("Busy", func(t *testing.T) {
		h := viewHost(2)
		d := drivenClient(t, h)
		typed, cmd := typeCommand(t, d.m, "/connections")
		list := sentRequest(t, d.run(typed, cmd), "list-connections")
		typed, cmd = typeCommand(t, d.m, "/view-open summaries")
		open := sentRequest(t, d.run(typed, cmd), "open-view")
		if d.answerAll(d.deliver(h.answer(list, ""))); !d.m.busy {
			t.Fatal("the typed connection read cleared the busy state of the typed open")
		}
		d.answerAll(d.deliver(h.answer(open, "summaries")))
		settled(t, d.m)
	})
}

// Review 29 finding P3 1 (the reviewer's TestReview29Known): the real
// transition TestASnapshotOlderThanTheOneShownResolvesNothing's synthetic
// answer leaves out. The client applied 9 and lost a pause's
// acknowledgement; the store is replaced at 1, and the snapshot the client
// sends carries the sequence it knew, 9, so the answer at 1 starts a new
// history, applies, and resolves the acknowledgement as resynchronized.
func TestASnapshotBelowWhatTheClientKnewWhenSentResolvesTheLostAcknowledgement(t *testing.T) {
	t.Parallel()
	h := &storeHost{sequence: 9, next: 9, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
	d := drivenClient(t, h)
	d.m = lostAck(t, d.m, "cn_a")
	history := d.m.history
	h.replace(1, false)
	snapshot := sentRequest(t, d.run(d.m.snapshot()), "snapshot")
	if snapshot.known != 9 || snapshot.history != history {
		t.Fatalf("setup: the snapshot was sent knowing %d in history %d, want 9 in %d", snapshot.known, snapshot.history, history)
	}
	d.answerAll(d.deliver(h.answer(snapshot, "")))
	if d.m.history != history+1 || d.m.sequence != 1 || d.m.detachedMutation != "" || !strings.Contains(d.m.notice, "resynchronized") || strings.Contains(headerLine(d.m), "acknowledgment unknown") {
		t.Fatalf("the snapshot at 1: history %d (was %d), sequence %d, detached %q, notice %q, header %q", d.m.history, history, d.m.sequence, d.m.detachedMutation, d.m.notice, headerLine(d.m))
	}
}

// Review 29's limits (the reviewer's TestReview29Limits), shared with main
// and excluded by the randomized harness.
// Resync: the results show rows 1 and 2 at 2; the store is replaced empty
// at 0, the resynchronization's snapshot is rejected, and five quiet polls
// leave the old rows at 0.
// Hidden: the results show rows 1 to 3 at 3; result 4 is added and a
// snapshot read at 4 is held; the store is replaced at 4 with result 42
// and a poll reports update 4; the old snapshot applies at 4 and the
// update's snapshot is rejected, and five quiet polls leave the old rows
// at 4.
// Either way Ctrl+R shows the store's rows.
func TestAReplacementAStaleSnapshotHidesKeepsTheOldRowsUntilCtrlR(t *testing.T) {
	t.Parallel()
	for _, hidden := range []bool{false, true} {
		t.Run(map[bool]string{false: "Resync", true: "Hidden"}[hidden], func(t *testing.T) {
			h := viewHost(map[bool]int64{false: 2, true: 3}[hidden])
			d := drivenClient(t, h)
			old, at, fresh := "[1 2]", int64(0), "[]"
			if hidden {
				add(h, "note")
				read := h.answer(sentRequest(t, d.run(d.m.snapshot()), "snapshot"), "")
				h.replace(4, false)
				h.results = []store.Result{{ID: 42, Kind: "note", Content: fmt.Sprint("result ", 42)}}
				if sent := d.deliver(h.poll(d.m)); len(sent) != 0 {
					t.Fatalf("setup: the update's snapshot was sent while the old one was in flight")
				}
				update := sentRequest(t, d.deliver(read), "snapshot")
				d.answerAll(d.deliver(failedList(h.answer(update, ""), locked)))
				old, at, fresh = "[1 2 3 4]", 4, "[42]"
			} else {
				h.replace(0, false)
				h.results = []store.Result{}
				snapshot := sentRequest(t, d.deliver(h.poll(d.m)), "snapshot")
				d.answerAll(d.deliver(failedList(h.answer(snapshot, ""), locked)))
			}
			if snapshots := d.cursorPolls(5); snapshots != 0 || ids(d.m.results) != old || d.m.sequence != at {
				t.Fatalf("five quiet polls took %d snapshots, rows %s at %d; want none, %s at %d", snapshots, ids(d.m.results), d.m.sequence, old, at)
			}
			if d.answerAll(d.refresh()); ids(d.m.results) != fresh {
				t.Fatalf("Ctrl+R shows %s, want %s", ids(d.m.results), fresh)
			}
		})
	}
}
