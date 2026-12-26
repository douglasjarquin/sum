package tui

import (
	"errors"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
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
	if m.busy || m.reads.inFlight || slices.Contains(m.reads.wanted[:], true) {
		t.Fatalf("requests are outstanding: busy %t (reads %+v)", m.busy, m.reads)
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
	m = update(t, m, response{command: "open-view", interactive: true, value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}, Results: []store.Result{summary}}})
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
	sequence                                 int64
}

func (r *mainRule) answered(msg response) {
	if msg.err != nil && rejectionOf(msg.err) == nil {
		r.connected, r.disconnectSeen = false, true
		return
	}
	r.connected, r.everConnected, r.disconnectSeen = true, true, false
	if snapshot := msg.value.Snapshot; msg.err == nil && snapshot != nil && snapshot.Sequence >= r.sequence {
		r.sequence = snapshot.Sequence
	}
}

func (r *mainRule) polled(msg pollResponse) (snapshot bool) {
	if msg.err != nil {
		r.connected, r.disconnectSeen = false, true
		return false
	}
	lost := r.disconnectSeen || (r.everConnected && !r.connected)
	r.connected, r.everConnected, r.disconnectSeen = true, true, false
	if msg.updates.Resnapshot {
		r.sequence = 0
	}
	return lost || msg.updates.Resnapshot || len(msg.updates.Items) > 0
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
// was when an answer set it meanwhile, unless it is a rejection and no
// notice was shown, and leaves a focused group as the operator left it
// while the read waited; it leaves a view opened meanwhile as well, unless
// it is a snapshot that applies and the view is not known to include its
// sequence, which it then replaces with its own results, as main's next
// snapshot would; a results or board answer it keeps was read at or after
// its sequence; and an answer to a background read abandoned for another
// read changes nothing.
//
// One exception to main's rule is checked instead of skipped: a recovery
// snapshot main sent at once, which the client dropped unsent at a second
// loss, is asked for again by the next answered poll even when another
// answer reached the host first.
func TestOrderedReadsTakeTheSnapshotsMainTakes(t *testing.T) {
	transport := errors.New("connection refused")
	rejected := &protocol.Rejection{Message: "database is locked"}
	outcomes := []error{nil, nil, rejected, transport}
	summary := store.Result{ID: 1, Kind: "summary", Content: "a summary"}
	note := store.Result{ID: 2, Kind: "note", Content: "a note"}
	var asked, sent, waited, abandoned, replaced, reread, dropped, reasked, overdue, maxAsked, maxOverdue int
	for seed := range uint64(300) {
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
		// viewKnown and viewHistory are the sequence and store history the
		// last view opened is known to include: the client's when it was
		// opened. viewShown is set while its rows are the results shown:
		// no snapshot has installed its own results since.
		var viewKnown int64
		var viewHistory uint64
		viewShown := false
		// sends counts the reads sent; askedFrom and overdueFrom are sends
		// when each kind came to be asked for or overdue and was not yet
		// sent.
		sends := 0
		var askedFrom, overdueFrom [readKinds]int
		var overdueSeen [readKinds]bool
		// readAt is the host's sequence when the results or board an answer
		// wrote were read, and owed whether a recovery snapshot main sent is
		// still unsent by the client.
		// A store reset the host has not yet announced with a
		// resynchronization (unannounced) numbers its changes again, so
		// what the client knows of sequences says nothing until then.
		readAt := map[string]int64{}
		owed, unannounced := false, false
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
					// A view opened while the snapshot waited stays if it
					// is known to be as new: read in the store history the
					// snapshot was, at its sequence or later. Otherwise a
					// snapshot that applies undiscarded leaves the rows of
					// the view still shown until it is read again, and
					// any other replaces them.
					opened := steps[0] < viewAt && viewAt <= steps[1]
					asNew := snapshot != nil && viewHistory == before.history && answered.history == before.history && viewKnown >= snapshot.Sequence
					rereads := applies && opened && viewShown && !asNew && !before.reads.discard
					if applies {
						for piece, kept := range map[string]bool{
							"results": !rereads && !slices.Equal(resultIDs(m.results), resultIDs(snapshot.Results)),
							"board":   snapshot.Board != nil && !reflect.DeepEqual(m.board, snapshot.Board),
						} {
							if kept && !unannounced && m.sequence > readAt[piece] {
								t.Fatalf("seed %d, %s: the snapshot at %d kept the %s read at %d", seed, step, m.sequence, piece, readAt[piece])
							}
						}
					}
					if opened {
						switch {
						case rereads:
							reread++
							if !slices.Equal(resultIDs(m.results), resultIDs(before.results)) {
								t.Fatalf("seed %d, %s: a snapshot at %d that waited replaced the view still open, to be read again: %v, was %v", seed, step, snapshot.Sequence, resultIDs(m.results), resultIDs(before.results))
							}
						case applies && !asNew:
							replaced++
							if !slices.Equal(resultIDs(m.results), resultIDs(snapshot.Results)) {
								t.Fatalf("seed %d, %s: a snapshot at %d that waited kept a view opened meanwhile known to include only %d: %v", seed, step, snapshot.Sequence, viewKnown, resultIDs(m.results))
							}
						case !slices.Equal(resultIDs(m.results), resultIDs(before.results)):
							t.Fatalf("seed %d, %s: a read that waited replaced a view opened meanwhile: %v, was %v", seed, step, resultIDs(m.results), resultIDs(before.results))
						}
					}
					if applies && !(opened && (rereads || asNew)) {
						viewShown = false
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
			owedBefore := owed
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
				recovery := rule.disconnectSeen || (rule.everConnected && !rule.connected) || polled.updates.Resnapshot
				mainAsks = rule.polled(polled)
				// A recovery snapshot asked for again, when none is
				// wanted or in flight, keeps what was written since the
				// poll that first asked for it.
				if mainAsks {
					askedAt[readSnapshot], keptFrom[readSnapshot] = i, i
				} else if owed && !m.reads.pending(readSnapshot) {
					askedAt[readSnapshot], keptFrom[readSnapshot] = i, owedAt
				}
				if recovery {
					owed, owedAt = true, i
				}
				if polled.updates.Resnapshot {
					unannounced = false
				}
				m = update(t, m, polled)
			case 3:
				step = "a store update"
				h.sequence++
				if rng.IntN(8) == 0 {
					step = "a store reset"
					unannounced = true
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
				if msg.err == nil {
					readAt["board"] = h.sequence
				}
				rule.answered(msg)
				lost(i, msg.err)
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
				if m.reads.inFlightOrigin != readBackground {
					rule.answered(msg)
					lost(i, msg.err)
				}
				answered = &msg
				m = update(t, m, msg)
			case 12:
				step = "a view opened"
				msg := response{command: "open-view", interactive: true, history: m.history, known: m.known, value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}, Results: []store.Result{summary}}}
				rule.answered(msg)
				viewAt, noticeAt, viewKnown, viewHistory, viewShown = i, i, m.known, m.history, true
				readAt["results"] = h.sequence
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
	// Main sends a snapshot each time it asks; the client sends one for all
	// it asked for while a read was in flight.
	t.Logf("main would send %d snapshots; the client asked at the same steps and sent %d; %d answers to reads that waited; %d background reads abandoned; %d views opened while a snapshot waited replaced as not known to be as new, %d left shown to be read again; %d recovery snapshots dropped unsent, %d asked for again; %d overdue reads sent; at most %d reads sent while an asked-for read waited, %d while an overdue one did", asked, sent, waited, abandoned, replaced, reread, dropped, reasked, overdue, maxAsked, maxOverdue)
	if waited == 0 || abandoned == 0 || replaced == 0 || reread == 0 || dropped == 0 || reasked == 0 || overdue == 0 {
		t.Fatalf("the schedules never answered a read that waited (%d), abandoned a background read (%d), replaced a view opened while a snapshot waited (%d), left one to be read again (%d), dropped a recovery snapshot (%d), asked for one again (%d), or sent an overdue read (%d)", waited, abandoned, replaced, reread, dropped, reasked, overdue)
	}
}
