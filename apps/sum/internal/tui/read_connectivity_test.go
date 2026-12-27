package tui

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow the schedules of the eighth independent review of the
// ordered reads, on the model alone, with readHost standing in for the host.
// Ordering the connection reads changes which answers apply to connection
// state, never when the client counts the host as reached or when it takes
// a snapshot: each schedule ends as it does on main.

// settled fails if any host request the client sent is unanswered or any
// read is wanted.
func settled(t *testing.T, m model) {
	t.Helper()
	if m.busy || m.reads.inFlight || slices.Contains(m.reads.wanted[:], true) || m.choice.out > 0 || m.choice.wanted {
		t.Fatalf("requests are outstanding: busy %t (reads %+v, view %+v)", m.busy, m.reads, m.choice)
	}
}

var refused = pollResponse{err: errors.New("connection refused")}

// Review 8 finding P2 1, the reviewer's TestSettledView, as on main: a
// connection list held across a lost poll and answered after it shows the
// host reached, so the polls after it take no snapshot and a saved view
// keeps its filtered results.
func TestAListAnsweredAfterALossKeepsASavedView(t *testing.T) {
	summary := store.Result{ID: 1, Kind: "summary", Content: "a summary"}
	note := store.Result{ID: 2, Kind: "note", Content: "a note"}
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.results = []store.Result{summary, note}
	m := readsClientOn(t, h, "cn_a")
	m, _ = m.gotoSurface("Connections")
	held := h.answer(t, m)
	m = update(t, m, response{command: "list-provider-questions"})
	m, _ = typeCommand(t, m, "/view-open summaries")
	m = update(t, m, answering(m, response{command: "open-view", interactive: true, value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}, Results: []store.Result{summary}}}))
	m = update(t, m, refused)
	m = update(t, m, held)
	settled(t, m)
	m.surface = "Results"
	filtered := func(m model) bool {
		return m.view != nil && m.view.KindFilter == "summary" && len(m.results) == 1 && m.results[0].ID == summary.ID && !strings.Contains(m.View().Content, note.Content)
	}
	if !filtered(m) || !strings.Contains(headerLine(m), " · connected") {
		t.Fatalf("after the held list: view %+v results %+v header %q", m.view, m.results, headerLine(m))
	}
	for poll := range 3 {
		if m = quietPoll(t, h, m); !filtered(m) {
			t.Fatalf("poll %d replaced the view's results: %+v\n%s", poll+1, m.results, m.View().Content)
		}
	}
}

// Review 8 finding P2 1, the reviewer's TestSettledFocus, as on main: a
// typed list held across a lost poll and answered after it shows the host
// reached, so the task group the operator moves to stays focused through
// polls with no update, and the next l moves on from it.
func TestAListAnsweredAfterALossKeepsTheFocusedTaskGroup(t *testing.T) {
	waiting := store.WorkTask{ID: 1, Title: "a waiting task", Lifecycle: "waiting", Group: store.GroupWaiting}
	board := &store.Board{Waiting: []store.WorkTask{waiting}}
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.sequence, h.board = 9, board
	m := readsClientOn(t, h, "cn_a")
	m.width = 100
	m, _ = typeCommand(t, m, "/connections")
	held := h.answer(t, m)
	m, _ = m.gotoSurface("Tasks")
	m = update(t, m, response{command: "board", value: protocol.Response{Board: board}})
	m = update(t, m, refused)
	m = update(t, m, held)
	settled(t, m)
	m = update(t, m, letter("l"))
	focused := func(m model) bool {
		return m.taskGroup == store.GroupBacklog && strings.Contains(m.View().Content, "focused group Backlog (0)")
	}
	if !focused(m) {
		t.Fatalf("setup: l did not focus the empty Backlog: group %q\n%s", m.taskGroup, m.View().Content)
	}
	for poll := range 3 {
		if m = quietPoll(t, h, m); !focused(m) {
			t.Fatalf("poll %d moved the focused group to %q", poll+1, m.taskGroup)
		}
	}
	if m = update(t, m, letter("l")); m.taskGroup != store.GroupQueued {
		t.Fatalf("the next l focused %q, not Queued", m.taskGroup)
	}
}

// Review 8 finding P2 1, the reviewer's TestOfflineFocus, as on main: a
// typed list sent and answered while the host is lost shows it reached, so
// with the Tasks board answer still held, the task group the operator moves
// to stays focused through polls with no update.
func TestAListAnsweredWhileOfflineKeepsTheFocusedTaskGroup(t *testing.T) {
	waiting := store.WorkTask{ID: 1, Title: "a waiting task", Lifecycle: "waiting", Group: store.GroupWaiting}
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.sequence, h.board = 9, &store.Board{Waiting: []store.WorkTask{waiting}}
	m := readsClientOn(t, h, "cn_a")
	m.width = 100
	m = update(t, m, refused)
	m, _ = typeCommand(t, m, "/connections")
	if m = h.serve(t, m); !strings.Contains(headerLine(m), " · connected") {
		t.Fatalf("a list answered while offline left the header %q", headerLine(m))
	}
	settled(t, m)
	// The board answer this navigation asks for is held through the polls.
	m, _ = m.gotoSurface("Tasks")
	if m = update(t, m, letter("l")); m.taskGroup != store.GroupBacklog {
		t.Fatalf("setup: l focused %q", m.taskGroup)
	}
	for poll := range 3 {
		if m = quietPoll(t, h, m); m.taskGroup != store.GroupBacklog {
			t.Fatalf("poll %d moved the focused group to %q", poll+1, m.taskGroup)
		}
	}
	if m = update(t, m, letter("l")); m.taskGroup != store.GroupQueued {
		t.Fatalf("the next l focused %q, not Queued", m.taskGroup)
	}
}

// Review 8 finding P2 1, the reviewer's TestOfflineNotice, as on main: the
// host's rejection of a list typed while it was lost shows the host
// reached, so its notice stays through polls with no update.
func TestARejectionWhileOfflineKeepsItsNotice(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := readsClientOn(t, h, "cn_a")
	m = update(t, m, refused)
	h.fail["list-connections"] = &protocol.Rejection{Message: "database is locked"}
	m, _ = typeCommand(t, m, "/connections")
	m = h.serve(t, m)
	delete(h.fail, "list-connections")
	settled(t, m)
	if m.notice != "database is locked" || !strings.Contains(headerLine(m), " · connected") {
		t.Fatalf("the rejection: notice %q header %q", m.notice, headerLine(m))
	}
	for poll := range 3 {
		if m = quietPoll(t, h, m); m.notice != "database is locked" {
			t.Fatalf("poll %d replaced the rejection's notice with %q", poll+1, m.notice)
		}
	}
}

// Review 8 finding P2 2, the reviewer's TestTransport, as on main: a
// recovery snapshot that cannot reach the host is another loss, so the next
// poll that finds the host takes another snapshot, which resolves the lost
// acknowledgement with no update or operator action.
func TestARecoverySnapshotThatCannotReachTheHostIsTakenAgain(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := readsClientOn(t, h, "cn_a")
	m = lostAck(t, m, "cn_a")
	h.fail["snapshot"] = errors.New("write unix host.sock: use of closed network connection")
	if m = update(t, m, emptyPoll()); !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
		t.Fatalf("setup: the reconnection asked for no snapshot (reads %+v)", m.reads)
	}
	if m = h.serve(t, m); !strings.Contains(headerLine(m), "OFFLINE") || m.detachedMutation == "" {
		t.Fatalf("the failed recovery snapshot: header %q detached %q", headerLine(m), m.detachedMutation)
	}
	delete(h.fail, "snapshot")
	if m = update(t, m, emptyPoll()); !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
		t.Fatalf("the next reconnection asked for no snapshot (reads %+v)", m.reads)
	}
	m = h.serve(t, m)
	settled(t, m)
	if m.detachedMutation != "" || !strings.Contains(m.notice, "authoritative host projection resynchronized") || !strings.Contains(headerLine(m), " · connected") {
		t.Fatalf("the second recovery snapshot: detached %q notice %q header %q", m.detachedMutation, m.notice, headerLine(m))
	}
}

// mainRule is how main decides connectivity, the poll cursor, and which
// polls take a snapshot, from the answers it receives in order: every
// answer that reaches the host shows it connected, one that cannot shows
// it lost, and a poll asks for a snapshot after a loss, on a
// resynchronization, or on an update.
type mainRule struct {
	connected, everConnected, disconnectSeen bool
	sequence, known                          int64
	// replaced counts the polls the client's one exception to main's
	// cursor resynchronized (polled).
	replaced int
}

// answered is main's rule for an answer.
func (r *mainRule) answered(msg response) {
	if msg.err != nil && rejectionOf(msg.err) == nil {
		r.connected, r.disconnectSeen = false, true
		return
	}
	r.connected, r.everConnected, r.disconnectSeen = true, true, false
	if snapshot := msg.value.Snapshot; msg.err == nil && snapshot != nil && snapshot.Sequence >= r.sequence {
		r.sequence, r.known = snapshot.Sequence, max(r.known, snapshot.Sequence)
	}
}

// polled is main's rule for an answered poll, but for the client's one
// exception: a poll that finds no update after a cursor below a sequence
// an earlier poll reported resynchronizes, as one told to would.
func (r *mainRule) polled(msg pollResponse) (snapshot bool) {
	if msg.err != nil {
		r.connected, r.disconnectSeen = false, true
		return false
	}
	lost := r.disconnectSeen || (r.everConnected && !r.connected)
	r.connected, r.everConnected, r.disconnectSeen = true, true, false
	empty := len(msg.updates.Items) == 0
	if empty && !msg.updates.Resnapshot && r.sequence < r.known {
		r.replaced++
	} else if !msg.updates.Resnapshot {
		for _, item := range msg.updates.Items {
			r.known = max(r.known, item.Sequence)
		}
		return lost || !empty
	}
	r.sequence, r.known = 0, 0
	return true
}

// owesBoard is whether a snapshot sent at the second step window holds owes
// a confirmation, as rule 2 says: a board answer was written at one of
// steps after it was sent.
func owesBoard(steps []int, window [2]int) bool {
	return slices.ContainsFunc(steps, func(step int) bool { return step > window[1] })
}

// Over seeded schedules of polls that succeed, report updates, fail, or
// resynchronize, connection reads held and answered, rejected, or unable to
// reach the host, operator reads and refreshes, saved views opened, task
// groups focused, and other answers, the client's connectivity, poll
// cursor, and snapshot decisions are main's for the same answers in the
// same order. A background read, which main never sends, is the only answer
// main's rule does not see. So ordering the reads never adds a snapshot main
// would not take or skips one main would.
//
// The same schedules check rule 9 against when each read was asked for,
// sent, and answered: a read asked for before a loss is never sent after
// it; an answer to a read that waited for the slot leaves the notice as it
// stands at delivery when an answer set it meanwhile, unless it is a
// rejection and no notice was shown, and leaves a focused group as the operator left it
// while the read waited; it leaves a view opened meanwhile as well, and a
// snapshot that applies while the results are a view's leaves the view's
// rows and has the client read the view again, where main replaces them
// with the snapshot's results; a snapshot that applies keeps a board an
// answer wrote after it was sent, unless it starts a new history, and
// otherwise shows its own; and an answer to a background read abandoned
// for another read changes nothing.
//
// Three exceptions to main's rule are checked instead of skipped: a
// recovery snapshot main sent at once, which the client dropped unsent at a
// second loss, is asked for again by the next answered poll even when
// another answer reached the host first; a poll that finds no update after
// a cursor below a sequence an earlier poll reported, which only a store
// reset the host did not announce answers, resynchronizes (mainRule); and a
// snapshot that applies after a board answer was written while it was in
// flight owes a confirmation, which each answered poll asks for while no
// snapshot is wanted or in flight, until a snapshot that applies owes none,
// and main does not (owesBoard).
func TestOrderedReadsTakeTheSnapshotsMainTakes(t *testing.T) {
	t.Parallel()
	transport := errors.New("connection refused")
	rejected := &protocol.Rejection{Message: "database is locked"}
	outcomes := []error{nil, nil, rejected, transport}
	summary := store.Result{ID: 1, Kind: "summary", Content: "a summary"}
	note := store.Result{ID: 2, Kind: "note", Content: "a note"}
	var asked, sent, waited, abandoned, reread, dropped, reasked, overdue, maxAsked, maxOverdue, replaced, confirmed int
	var mu sync.Mutex
	merge := func(c [12]int) {
		mu.Lock()
		defer mu.Unlock()
		for i, total := range []*int{&asked, &sent, &waited, &abandoned, &reread, &dropped, &reasked, &overdue, &maxAsked, &maxOverdue, &replaced, &confirmed} {
			if i == 8 || i == 9 {
				*total = max(*total, c[i])
			} else {
				*total += c[i]
			}
		}
	}
	// The seeds run in parallel chunks, each counting on its own.
	t.Run("Seeds", func(t *testing.T) {
		for chunk := range uint64(seedChunks) {
			t.Run(fmt.Sprint(chunk), func(t *testing.T) {
				t.Parallel()
				var asked, sent, waited, abandoned, reread, dropped, reasked, overdue, maxAsked, maxOverdue, replaced, confirmed int
				defer func() {
					merge([12]int{asked, sent, waited, abandoned, reread, dropped, reasked, overdue, maxAsked, maxOverdue, replaced, confirmed})
				}()
				for seed := chunk; seed < 300; seed += seedChunks {
					rng := rand.New(rand.NewPCG(seed, 8))
					now := time.Unix(1_800_000_000, 0)
					h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
					h.custody["cn_a"] = "ready"
					h.results = []store.Result{summary, note}
					h.board = &store.Board{Waiting: []store.WorkTask{{ID: 1, Title: "a waiting task", Lifecycle: "waiting", Group: store.GroupWaiting}}}
					m := readsClient()
					m.width = 100
					m.clock = func() time.Time { return now }
					m.selectedConnectionID = "cn_a"
					var rule mainRule
					step := ""
					// askedAt is the step of each kind's last ordinary ask, lostAt the
					// step of the last loss, viewAt and focusAt the steps of the last
					// view opened and group focused, and window the steps at which each
					// read sent was asked for and sent.
					var askedAt, keptFrom [readKinds]int
					lostAt, viewAt, focusAt, noticeAt, owedAt := -1, -1, -1, -1, -1
					// viewShown is set once a view is opened: its rows are the results
					// shown from then on, since nothing here writes them otherwise.
					viewShown := false
					// sends counts the reads sent; askedFrom and overdueFrom are sends
					// when each kind came to be asked for or overdue and was not yet
					// sent.
					sends := 0
					var askedFrom, overdueFrom [readKinds]int
					var overdueSeen [readKinds]bool
					// owed is whether a recovery snapshot main sent is still unsent by
					// the client, and confirm whether the last snapshot that applied
					// left a board written while it was in flight, until one that
					// applies leaves none; keepsBoard is whether the answer being
					// applied leaves the board shown.
					owed, confirm, keepsBoard := false, false, false
					// boards are the steps a board answer wrote the board at.
					var boards []int
					window := map[uint64][2]int{}
					var late []response
					check := func(i int, before model, mainAsks bool, answered *response) {
						t.Helper()
						if answered != nil && before.reads.inFlightOrigin != readBackground {
							if steps, ok := window[answered.readToken]; ok && steps[0] < steps[1] {
								waited++
								want := before.notice
								if rejectionOf(answered.err) != nil && before.notice == "" {
									want = answered.err.Error()
								}
								// An answer that cannot reach the host shows the loss:
								// its error, beside the typed reads it dropped.
								if answered.err != nil && rejectionOf(answered.err) == nil {
									want = answered.err.Error()
								}
								// Only an answer sets the notice it keeps; behind a
								// background read none may have come.
								if steps[0] < noticeAt && noticeAt <= steps[1] && m.notice != want {
									t.Fatalf("seed %d, %s: a read that waited changed the notice from %q to %q", seed, step, before.notice, m.notice)
								}
								snapshot := answered.value.Snapshot
								applies := snapshot != nil && answered.err == nil && snapshot.Sequence >= before.sequence
								// Results that are a saved view's rows, the
								// operator's latest choice of results, stay when a
								// snapshot applies, discarded or not, and the view is
								// read again; nothing else writes the results here.
								opened := steps[0] < viewAt && viewAt <= steps[1]
								rereads := applies && viewShown
								if applies {
									if !rereads && !slices.Equal(resultIDs(m.results), resultIDs(snapshot.Results)) {
										t.Fatalf("seed %d, %s: the snapshot at %d kept the results", seed, step, m.sequence)
									}
									if want := map[bool]*store.Board{true: before.board, false: snapshot.Board}[keepsBoard]; snapshot.Board != nil && !reflect.DeepEqual(m.board, want) {
										t.Fatalf("seed %d, %s: the snapshot at %d showed the board %+v, want %+v (keeping %t)", seed, step, m.sequence, m.board, want, keepsBoard)
									}
								}
								switch {
								case rereads:
									if opened {
										reread++
									}
									if !slices.Equal(resultIDs(m.results), resultIDs(before.results)) || m.choice.name != "summaries" || !m.choice.wanted && m.choice.out == 0 {
										t.Fatalf("seed %d, %s: a snapshot at %d that waited replaced the view the results show, or left it unread: %v, was %v (view %+v)", seed, step, snapshot.Sequence, resultIDs(m.results), resultIDs(before.results), m.choice)
									}
								case opened && !slices.Equal(resultIDs(m.results), resultIDs(before.results)):
									t.Fatalf("seed %d, %s: a read that waited replaced a view opened meanwhile: %v, was %v", seed, step, resultIDs(m.results), resultIDs(before.results))
								}
								if steps[0] < focusAt && focusAt <= steps[1] && m.taskGroup != before.taskGroup {
									t.Fatalf("seed %d, %s: a read that waited moved a group focused meanwhile to %q from %q", seed, step, m.taskGroup, before.taskGroup)
								}
							}
						}
						if m.connected != rule.connected || m.everConnected != rule.everConnected || m.disconnectSeen != rule.disconnectSeen || m.sequence != rule.sequence {
							t.Fatalf("seed %d, %s: client connected %t ever %t lost %t sequence %d, main %+v", seed, step, m.connected, m.everConnected, m.disconnectSeen, m.sequence, rule)
						}
						sentRead := m.reads.inFlight && m.reads.token != before.reads.token
						if sentRead && before.reads.inFlight && before.reads.inFlightOrigin == readBackground && answered == nil {
							abandoned++
							late = append(late, h.answer(t, before))
						}
						// Fairness: an asked-for read waits for at most three turns of
						// other asked-for reads and one overdue read of each
						// background kind; an overdue read for at most the other two
						// background kinds.
						for kind := range readKinds {
							if !before.reads.asked(kind) && m.reads.asked(kind) {
								askedFrom[kind] = sends
							}
						}
						if sentRead {
							kind := m.reads.inFlightKind
							if m.reads.inFlightOrigin != readBackground && before.reads.asked(kind) {
								if ahead := sends - askedFrom[kind]; ahead > 6 {
									t.Fatalf("seed %d, %s: a %s waited for %d reads", seed, step, readCommands[kind], ahead)
								} else {
									maxAsked = max(maxAsked, ahead)
								}
							}
							if m.reads.inFlightOrigin == readBackground && overdueSeen[kind] {
								overdue++
								if ahead := sends - overdueFrom[kind]; ahead > 2 {
									t.Fatalf("seed %d, %s: an overdue %s waited for %d reads", seed, step, readCommands[kind], ahead)
								} else {
									maxOverdue = max(maxOverdue, ahead)
								}
							}
							sends++
						}
						for kind := range readKinds {
							if !m.reads.overdue(kind, m.now()) {
								overdueSeen[kind] = false
							} else if !overdueSeen[kind] {
								overdueSeen[kind], overdueFrom[kind] = true, sends
							}
						}
						if sentRead && m.reads.inFlightOrigin != readBackground {
							kind := m.reads.inFlightKind
							if askedAt[kind] <= lostAt {
								t.Fatalf("seed %d, %s: a %s asked for at step %d, before the loss at step %d, was sent after it", seed, step, readCommands[kind], askedAt[kind], lostAt)
							}
							window[m.reads.token] = [2]int{keptFrom[kind], i}
						}
						sentSnapshot := sentRead && m.reads.inFlightKind == readSnapshot
						if sentSnapshot {
							sent++
						}
						owedBefore := owed || confirm
						if sentSnapshot {
							owed = false
						}
						if mainAsks {
							asked++
						}
						// A snapshot already wanted hides whether this step asked again.
						if before.reads.wanted[readSnapshot] {
							return
						}
						clientAsks := m.reads.wanted[readSnapshot] || sentSnapshot
						if clientAsks && !mainAsks && owedBefore && step == "an answered poll" {
							reasked++
						} else if clientAsks != mainAsks {
							t.Fatalf("seed %d, %s: the client asked for a snapshot %t, main %t (reads %+v)", seed, step, clientAsks, mainAsks, m.reads)
						}
					}
					lost := func(i int, err error) {
						noticeAt = i
						if err != nil && rejectionOf(err) == nil {
							lostAt = i
							if owed && m.reads.wanted[readSnapshot] {
								dropped++
							}
						}
					}
					before := m
					m, _ = m.snapshot()
					step = "start"
					check(0, before, true, nil)
					for i := 1; i <= 40; i++ {
						before = m
						mainAsks := false
						var answered *response
						switch event := rng.IntN(15); event {
						case 0:
							step = "a failed poll"
							if owed && m.reads.wanted[readSnapshot] {
								dropped++
							}
							rule.polled(refused)
							m = update(t, m, refused)
							lostAt = i
						case 1, 2:
							step = "an answered poll"
							polled := h.poll(m)
							recovery, replacedBefore := rule.disconnectSeen || (rule.everConnected && !rule.connected) || polled.updates.Resnapshot, rule.replaced
							mainAsks = rule.polled(polled)
							if rule.replaced != replacedBefore {
								recovery = true
								replaced++
							}
							// A recovery snapshot asked for again, when none is
							// wanted or in flight, keeps what was written since the
							// poll that first asked for it.
							if mainAsks {
								askedAt[readSnapshot], keptFrom[readSnapshot] = i, i
							} else if (owed || confirm) && !m.reads.pending(readSnapshot) {
								askedAt[readSnapshot], keptFrom[readSnapshot] = i, i
								if owed {
									keptFrom[readSnapshot] = owedAt
								}
							}
							if recovery {
								owed, owedAt = true, i
							}
							m = update(t, m, polled)
						case 3:
							step = "a store update"
							h.sequence++
							if rng.IntN(8) == 0 {
								step = "a store reset"
								h.sequence = 1
							}
						case 4:
							step = "a typed list"
							askedAt[readList], keptFrom[readList] = i, i
							m, _ = typeCommand(t, m, "/connections")
						case 5:
							step = "Connections opened"
							askedAt[readList], keptFrom[readList] = i, i
							m, _ = m.gotoSurface("Connections")
						case 6:
							step = "an inspection and grant list"
							askedAt[readInspection], askedAt[readGrants] = i, i
							keptFrom[readInspection], keptFrom[readGrants] = i, i
							m, _ = m.wantRead(readInspection, "cn_a")
							m, _ = m.wantRead(readGrants, "cn_a")
						case 7:
							step = "a refresh"
							mainAsks = true
							askedAt[readSnapshot], askedAt[readList] = i, i
							keptFrom[readSnapshot], keptFrom[readList] = i, i
							m = update(t, m, ctrlKey('r'))
						case 8:
							step = "a board answer"
							msg := response{command: "board", known: m.known, value: protocol.Response{Board: &store.Board{}}, err: outcomes[rng.IntN(len(outcomes))]}
							rule.answered(msg)
							lost(i, msg.err)
							if msg.err == nil {
								boards = append(boards, i)
							}
							m = update(t, m, msg)
						case 9:
							step = "a pause answer"
							msg := response{command: "pause-connection", connectionID: "cn_a", mutation: true, interactive: true, err: outcomes[rng.IntN(len(outcomes))]}
							rule.answered(msg)
							lost(i, msg.err)
							if mainAsks = msg.err == nil; mainAsks {
								askedAt[readSnapshot], keptFrom[readSnapshot] = i, i
							}
							m = update(t, m, msg)
						case 10, 11:
							if !m.reads.inFlight {
								step = "nothing to answer"
								break
							}
							msg := h.answer(t, m)
							if err := outcomes[rng.IntN(len(outcomes))]; err != nil {
								msg.err, msg.value = err, protocol.Response{}
							}
							step = "an answer to " + msg.command
							// A snapshot below what the client knew when it sent it
							// starts a new history, applies, and keeps nothing.
							snapshot := msg.value.Snapshot
							backwards := msg.command == "snapshot" && msg.err == nil && msg.history == m.history && snapshot.Sequence < msg.known
							applies := msg.command == "snapshot" && msg.err == nil && (snapshot.Sequence >= m.sequence || backwards)
							owes := applies && owesBoard(boards, window[msg.readToken])
							keepsBoard = owes && !backwards
							if m.reads.inFlightOrigin != readBackground {
								rule.answered(msg)
								lost(i, msg.err)
							}
							if applies {
								confirm = owes
								if owes {
									confirmed++
								}
							}
							answered = &msg
							m = update(t, m, msg)
						case 12:
							step = "a view opened"
							var msg response
							m, msg = chosen(m, response{command: "open-view", interactive: true, history: m.history, known: m.known, value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}, Results: []store.Result{summary}}})
							rule.answered(msg)
							viewAt, noticeAt, viewShown = i, i, true
							m = update(t, m, msg)
						case 13:
							step = "a group focused"
							focusAt = i
							m.surface = "Tasks"
							m = update(t, m, letter("l"))
							m.surface = "Connections"
						case 14:
							if len(late) == 0 {
								step = "no abandoned read"
								break
							}
							step = "an answer to an abandoned " + late[0].command
							m = update(t, m, late[0])
							late = late[1:]
							if !reflect.DeepEqual(m.reads, before.reads) || otherThanConnectionState(m) != otherThanConnectionState(before) || !reflect.DeepEqual(m.connections, before.connections) {
								t.Fatalf("seed %d, %s changed the client (reads %+v)", seed, step, m.reads)
							}
						}
						if rng.IntN(6) == 0 {
							now = now.Add(idleRefreshInterval)
						}
						check(i, before, mainAsks, answered)
					}
				}
			})
		}
	})
	// Main sends a snapshot each time it asks; the client sends one for all
	// it asked for while a read was in flight.
	t.Logf("main would send %d snapshots; the client asked at the same steps and sent %d; %d answers to reads that waited; %d background reads abandoned; %d views opened while a snapshot waited left shown to be read again; %d recovery snapshots dropped unsent, %d asked for again; %d overdue reads sent; at most %d reads sent while an asked-for read waited, %d while an overdue one did; %d unannounced resets found by an empty poll; %d snapshots that owed one more for a board written while they were in flight", asked, sent, waited, abandoned, reread, dropped, reasked, overdue, maxAsked, maxOverdue, replaced, confirmed)
	if waited == 0 || abandoned == 0 || reread == 0 || dropped == 0 || reasked == 0 || overdue == 0 || replaced == 0 || confirmed == 0 {
		t.Fatalf("the schedules never answered a read that waited (%d), abandoned a background read (%d), left a view opened while a snapshot waited to be read again (%d), dropped a recovery snapshot (%d), asked for one again (%d), sent an overdue read (%d), found a reset by an empty poll (%d), or owed a snapshot for a board written while one was in flight (%d)", waited, abandoned, reread, dropped, reasked, overdue, replaced, confirmed)
	}
}
