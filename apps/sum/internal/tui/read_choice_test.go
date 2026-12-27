package tui

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow review 18's findings: the client's own read of the
// chosen view reconciles only the results selection; an answer is judged
// by the source it reads against the source chosen now, and a newest
// choice whose read failed while a view's rows show is followed by one
// snapshot, and marked until the newest rows show; an empty poll from a
// cursor below a sequence the client learned of its own store history
// reports the replacement a snapshot hid; and a loss drops neither the
// view read in flight nor the one a snapshot wanted after it.

// heldOwnRead opens the summaries view, adds a summary, polls, applies the
// poll's snapshot, and returns the client's own read of the view that
// snapshot sent, unanswered.
func heldOwnRead(t *testing.T, r *viewRun) response {
	t.Helper()
	r.open("summaries")
	add(r.h, "summary")
	snapshot := sentRequest(t, r.deliver(r.h.poll(r.m)), "snapshot")
	own := rereads(r.deliver(r.h.answer(snapshot, "")))
	if len(own) != 1 || !own[0].own {
		t.Fatalf("setup: the snapshot sent %d reads of the view", len(own))
	}
	return own[0]
}

// Review 18 finding P2 1: at width 100, with one Waiting task and no
// Backlog task, the operator opens Tasks and moves to the empty Backlog
// group while the client's own read of the summaries view is held. Its
// answer changes the results and nothing the operator focused: the group
// stays Backlog through four cursor polls, as on main. The answer leaves
// every other selection reconcileSelections would move as it was, and
// reconciles the results selection.
func TestTheViewsOwnAnswerReconcilesOnlyTheResults(t *testing.T) {
	t.Run("FocusedEmptyGroup", func(t *testing.T) {
		h := viewHost(3)
		h.tasks = []store.WorkTask{{ID: 1, Title: "task 1", Lifecycle: "open", Group: store.GroupWaiting}}
		r := &viewRun{driven: drivenClient(t, h)}
		own := heldOwnRead(t, r)
		r.answerAll(r.run(r.m.gotoSurface("Tasks")))
		r.deliver(runeKey('l'))
		if r.m.taskGroup != store.GroupBacklog || r.m.selectedTaskID != 1 {
			t.Fatalf("setup: group %s task %d", r.m.taskGroup, r.m.selectedTaskID)
		}
		if sent := r.deliver(h.answer(own, "summaries")); len(sent) != 0 || ids(r.m.results) != "[1 4]" {
			t.Fatalf("the view's answer: %d sent, results %s", len(sent), ids(r.m.results))
		}
		r.cursorPolls(4)
		if r.m.taskGroup != store.GroupBacklog || r.m.selectedTaskID != 1 {
			t.Fatalf("after the view's answer and four polls: group %s task %d, want Backlog and task 1", r.m.taskGroup, r.m.selectedTaskID)
		}
	})
	t.Run("EverySelection", func(t *testing.T) {
		h := viewHost(3)
		h.tasks = []store.WorkTask{{ID: 1, Title: "task 1", Lifecycle: "open", Group: store.GroupWaiting}}
		r := &viewRun{driven: drivenClient(t, h)}
		own := heldOwnRead(t, r)
		// Every selection reconcileSelections moves, set where it would.
		m := &r.m
		m.taskGroup, m.selectedTaskID = store.GroupBacklog, 1
		m.projects, m.activeProject = []store.Project{{Name: "p", Root: "/p"}}, "/gone"
		m.decisions, m.selectedDecisionID = []store.Decision{{ID: 7}}, 99
		m.questions, m.selectedQuestionID = []store.ProviderQuestion{question("pq_1", "pending")}, "pq_gone"
		m.routines, m.selectedRoutineID = []store.RoutineView{routineView("rt_1", "active")}, "rt_gone"
		m.selectedViewName, m.selectedViewActionIndex, m.selectedViewRowKey = "gone", 5, "row"
		m.memory, m.selectedMemoryKey = []store.Memory{{Name: "memory", Scope: "space"}}, "gone"
		m.skills, m.selectedSkillName = []store.SkillSource{{Name: "skill", Root: "/skills"}}, "gone"
		m.selectedConnectionID = "cn_gone"
		m.selectedResultID = 99
		before := *m
		r.deliver(h.answer(own, "summaries"))
		after := r.m
		for _, c := range []struct {
			name          string
			before, after any
		}{
			{"task group", before.taskGroup, after.taskGroup},
			{"task", before.selectedTaskID, after.selectedTaskID},
			{"project", before.activeProject, after.activeProject},
			{"decision", before.selectedDecisionID, after.selectedDecisionID},
			{"question", before.selectedQuestionID, after.selectedQuestionID},
			{"routine", before.selectedRoutineID, after.selectedRoutineID},
			{"view", before.selectedViewName, after.selectedViewName},
			{"view action", before.selectedViewActionIndex, after.selectedViewActionIndex},
			{"view row", before.selectedViewRowKey, after.selectedViewRowKey},
			{"memory", before.selectedMemoryKey, after.selectedMemoryKey},
			{"skill", before.selectedSkillName, after.selectedSkillName},
			{"connection", before.selectedConnectionID, after.selectedConnectionID},
		} {
			if c.before != c.after {
				t.Errorf("the view's answer moved the %s selection from %v to %v", c.name, c.before, c.after)
			}
		}
		if ids(after.results) != "[1 4]" || after.selectedResultID != after.results[0].ID {
			t.Fatalf("the view's answer: results %s selected %d, want the first row selected", ids(after.results), after.selectedResultID)
		}
	})
}

// failedList is answer with failure in place of the host's answer.
func failedList(answer response, failure error) response {
	answer.err, answer.value = failure, protocol.Response{}
	return answer
}

var locked = &protocol.Rejection{Message: "database is locked"}

// newestShown checks that the client shows the host's newest results as
// its snapshot carries them, truncated as it is, with the newest selected
// when the summary is not shown, under no view and no marker on either
// surface.
func newestShown(t *testing.T, r *viewRun, when string) {
	t.Helper()
	want := r.h.snapshot()
	selected := int64(1)
	if want.ResultsTruncated {
		selected = r.h.sequence
	}
	if fmt.Sprint(sortedResults(r.m.results)) != fmt.Sprint(sortedResults(want.Results)) || r.m.resultsTruncated != want.ResultsTruncated || r.m.resultsFrom != nil || r.m.choice.name != "" || r.m.selectedResultID != selected || r.marked() {
		t.Fatalf("%s: %d results %s from %+v truncated %t selected %d marked %t; want the host's %d newest, truncated %t, selected %d", when, len(r.m.results), firstResults(r.m.results), r.m.resultsFrom, r.m.resultsTruncated, r.m.selectedResultID, r.marked(), len(want.Results), want.ResultsTruncated, selected)
	}
	r.heads(when, "")
}

func firstResults(results []store.Result) string {
	ids := resultIDs(results)
	if len(ids) > 3 {
		ids = ids[:3]
	}
	return fmt.Sprint(ids)
}

// Review 18 finding P2 2: choosing the newest results ends with the newest
// results, or with a marker saying the rows are not them.
//
//   - Refused after the last change: summary 1 and notes 2 to 101 with the
//     summaries view open; note 102 is added and its poll, snapshot and
//     read of the view all answered before Results opens; the list is
//     refused over 100, and five cursor polls report no change. The
//     client takes one snapshot of its own, which shows the newest 100,
//     truncated, 102 selected, as main shows.
//   - A late success after a rejected reopening: with three results and
//     the view open, Results opens and its list is held, read now; Tasks
//     opens; Results opens again and that list is rejected; the first
//     list then answers. It reads the newest results chosen now, so it
//     shows [1 2 3] at once, as on main; the snapshot the rejected list
//     owed is still taken by the next answered poll.
//   - Opened repeatedly, every list refused: one snapshot, the newest.
//   - A lost list followed by an answer that reaches the host, so no poll
//     takes a recovery snapshot: the snapshot the failure owes is taken by
//     the next answered poll.
//   - Older newest rows under a view, extended seed 24758 (115 events,
//     stream 17): with three results, the summaries view is chosen and its
//     read rejected, so the newest rows [1 2 3] stay, marked; note 4 is
//     added and its snapshot applies under the view, whose own read is
//     rejected again; Results opens and its list is rejected. The rows
//     are newest results older than the snapshot applied, so they are
//     marked and the client takes one snapshot, which shows [1 2 3 4].
//   - Its neighbor: the rows are the newest results of the last snapshot
//     applied when Results opens again and its list is rejected; nothing
//     is marked and no snapshot is taken, as on main.
//   - A waited snapshot over kept view rows: a poll reports note 3 and its
//     snapshot waits behind the Connections list; the summaries view opens
//     and answers, knowing note 3, so the snapshot would keep its rows;
//     Results opens and its list is rejected, which owes no snapshot of its
//     own since one is waiting. The snapshot that waited shows the newest
//     [1 2 3] over the view's rows, so nothing stays marked with no
//     snapshot to come.
//   - Chosen offline: the list cannot reach the host; the reconnecting
//     poll's recovery snapshot shows the newest results; with that
//     snapshot rejected, the view's rows stay marked on both surfaces at
//     80 columns until a snapshot shows the newest.
func TestChoosingTheNewestResultsEndsWithThem(t *testing.T) {
	t.Parallel()
	t.Run("OlderNewestRowsUnderAView", olderNewestRowsUnderAView)
	t.Run("LatestRowsNeedNoSnapshot", latestRowsNeedNoSnapshot)
	t.Run("WaitedSnapshotOverKeptViewRows", waitedSnapshotOverKeptViewRows)
	t.Run("RefusedAfterTheLastChange", func(t *testing.T) {
		h := viewHost(101)
		r := &viewRun{driven: drivenClient(t, h)}
		r.open("summaries")
		add(h, "note")
		r.cursorPolls(1)
		if ids(r.m.results) != "[1]" || r.m.resultsFrom == nil {
			t.Fatalf("setup: results %s from %+v", ids(r.m.results), r.m.resultsFrom)
		}
		list := sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results")
		if answer := h.answer(list, ""); answer.err == nil {
			t.Fatal("setup: the list was not refused")
		} else {
			r.answerAll(r.deliver(answer))
		}
		if !r.marked() {
			t.Fatalf("the refused list left the view's rows unmarked")
		}
		if snapshots := r.cursorPolls(5); snapshots != 1 {
			t.Fatalf("five quiet polls took %d snapshots, want 1", snapshots)
		}
		newestShown(t, r, "after five polls")
	})
	t.Run("LateSuccessAfterARejectedReopening", func(t *testing.T) {
		h := viewHost(3)
		r := &viewRun{driven: drivenClient(t, h)}
		r.open("summaries")
		first := h.answer(sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results"), "")
		r.answerAll(r.run(r.m.gotoSurface("Tasks")))
		second := sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results")
		r.answerAll(r.deliver(failedList(h.answer(second, ""), locked)))
		r.answerAll(r.deliver(first))
		newestShown(t, r, "after the late list")
		// The rejected list owed a snapshot, which the late list does not
		// cancel: the next answered poll takes it (a stated limit).
		if snapshots := r.cursorPolls(4); snapshots != 1 {
			t.Fatalf("four quiet polls took %d snapshots, want the one the rejected list owed", snapshots)
		}
		newestShown(t, r, "after the late list and four polls")
	})
	t.Run("OpenedRepeatedly", func(t *testing.T) {
		h := viewHost(101)
		r := &viewRun{driven: drivenClient(t, h)}
		r.open("summaries")
		add(h, "note")
		r.cursorPolls(1)
		var lists []response
		for range 3 {
			lists = append(lists, h.answer(sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results"), ""))
		}
		for _, list := range lists {
			r.answerAll(r.deliver(list))
		}
		if snapshots := r.cursorPolls(5); snapshots != 1 {
			t.Fatalf("five quiet polls took %d snapshots, want 1", snapshots)
		}
		newestShown(t, r, "after five polls")
	})
	t.Run("LostThenAReachingAnswer", func(t *testing.T) {
		h := viewHost(3)
		r := &viewRun{driven: drivenClient(t, h)}
		r.open("summaries")
		list := sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results")
		r.answerAll(r.deliver(failedList(list, errors.New("connection refused"))))
		if r.m.connected || !r.marked() {
			t.Fatalf("setup: the lost list left connected %t, marked %t", r.m.connected, r.marked())
		}
		r.answerAll(r.run(r.m.gotoSurface("Tasks")))
		if !r.m.connected {
			t.Fatal("setup: the board did not reach the host")
		}
		if snapshots := r.cursorPolls(4); snapshots != 1 {
			t.Fatalf("four polls took %d snapshots, want 1", snapshots)
		}
		newestShown(t, r, "after four polls")
	})
	for _, recovery := range []error{nil, locked} {
		t.Run(fmt.Sprint("ChosenOffline/recovery ", recovery), func(t *testing.T) {
			h := viewHost(3)
			r := &viewRun{driven: drivenClient(t, h)}
			r.open("summaries")
			r.deliver(refused)
			list := sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results")
			r.answerAll(r.deliver(failedList(list, errors.New("connection refused"))))
			r.deliver(refused)
			snapshot := sentRequest(t, r.deliver(h.poll(r.m)), "snapshot")
			answer := h.answer(snapshot, "")
			if recovery != nil {
				answer = failedList(answer, recovery)
			}
			r.answerAll(r.deliver(answer))
			r.cursorPolls(4)
			if recovery == nil {
				newestShown(t, r, "after the recovery and four polls")
				return
			}
			if ids(r.m.results) != "[1]" || r.m.resultsFrom == nil || r.m.choice.name != "" || !r.marked() {
				t.Fatalf("the rejected recovery: results %s from %+v choice %+v marked %t", ids(r.m.results), r.m.resultsFrom, r.m.choice, r.marked())
			}
			add(h, "note")
			r.cursorPolls(1)
			newestShown(t, r, "after the next change")
		})
	}
}

// Review 18 finding P2 3: a snapshot above the sequence the client knew
// when it sent it, but below one it learned since, applied from a store
// that replaced the one the client knew. The Connections list is held and
// Thread opened, so its snapshot waits; Results is read at 1; the list is
// released and the snapshot sent, knowing 1, and held. The store reaches
// 10 with result 10, a poll reports it, and its snapshot waits behind the
// held one; Results is read at 10. The store is replaced by one at 3
// holding result 23, with every update up to 3, and nothing says so. The
// held snapshot is read now, at 3, and applies, leaving the list read at
// 10 while it was in flight and owing a confirmation; the poll's snapshot
// is rejected. The next poll, from 3, finds no update after it, so the
// store's latest is 3, below the 10 the client learned of its own history:
// that store was replaced. The client resynchronizes and shows result 23,
// as main does.
func TestAnEmptyPollBelowWhatTheClientLearnedReportsAReplacement(t *testing.T) {
	h := &storeHost{sequence: 1, next: 1, results: []store.Result{{ID: 1, Kind: "note", Content: "result 1"}}, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
	d := drivenClient(t, h)
	sent := d.run(d.m.gotoSurface("Connections"))
	d.answerAll([]response{sentRequest(t, sent, "list-provider-questions")})
	list := sentRequest(t, sent, "list-connections")
	if sent := d.run(d.m.gotoSurface("Thread")); len(sent) != 0 {
		t.Fatalf("setup: Thread's snapshot was sent at once (%d)", len(sent))
	}
	d.answerAll(d.run(d.m.gotoSurface("Results")))
	held := sentRequest(t, d.deliver(h.answer(list, "")), "snapshot")
	h.sequence, h.next, h.results = 10, 10, []store.Result{{ID: 10, Kind: "note", Content: "result 10"}}
	if sent := d.deliver(h.poll(d.m)); len(sent) != 0 || d.m.known != 10 {
		t.Fatalf("setup: the poll's snapshot did not wait (sent %d, known %d)", len(sent), d.m.known)
	}
	d.answerAll(d.run(d.m.gotoSurface("Results")))
	h.replace(3, false)
	h.results = []store.Result{{ID: 23, Kind: "note", Content: "result 23"}}
	queued := sentRequest(t, d.deliver(h.answer(held, "")), "snapshot")
	if d.m.sequence != 3 || ids(d.m.results) != "[10]" || !d.m.reads.confirm {
		t.Fatalf("setup: the held snapshot left sequence %d results %s confirming %t", d.m.sequence, ids(d.m.results), d.m.reads.confirm)
	}
	d.answerAll(d.deliver(failedList(h.answer(queued, ""), locked)))
	history := d.m.history
	d.cursorPolls(5)
	if d.m.sequence != 3 || ids(d.m.results) != "[23]" || d.m.history != history+1 {
		t.Fatalf("after five polls: sequence %d results %s, %d resynchronizations; want 3 and [23], 1", d.m.sequence, ids(d.m.results), d.m.history-history)
	}
}

// Review 18 finding P2 4, review 17's two bounds schedules combined: the
// client's own read of the summaries view is held after summary 4; summary
// 5 is added and its snapshot applies, wanting one more read; a poll fails,
// and the reconnecting poll's recovery snapshot is rejected. A loss drops
// neither read: when the held read answers, with the view's rows the host
// reads now, exactly the one more read is sent. Its success shows the
// view's rows; its failure, rejected or unable to reach the host, marks
// them as last read. Either way the notice still shows the rejection, the
// host stays connected, and quiet polls send no further read of the view.
func TestAViewReadWantedBeforeALossIsSentAfterIt(t *testing.T) {
	for _, failure := range []error{nil, locked, errors.New("connection refused")} {
		t.Run(fmt.Sprint("followed by ", failure), func(t *testing.T) {
			h := viewHost(3)
			r := &viewRun{driven: drivenClient(t, h)}
			own := heldOwnRead(t, r)
			add(h, "summary")
			if replies := r.answerAllAndCollect(r.deliver(h.poll(r.m))); len(rereads(replies)) != 0 || !r.m.choice.wanted {
				t.Fatalf("setup: the second snapshot sent %d reads, choice %+v", len(rereads(replies)), r.m.choice)
			}
			r.deliver(refused)
			recovery := sentRequest(t, r.deliver(h.poll(r.m)), "snapshot")
			r.deliver(failedList(h.answer(recovery, ""), locked))
			add(h, "summary")
			sent := r.deliver(h.answer(own, "summaries"))
			if len(sent) != 1 || !sent[0].own || ids(r.m.results) != "[1 4 5 6]" {
				t.Fatalf("the held read's answer: %d sent, results %s", len(sent), ids(r.m.results))
			}
			add(h, "summary")
			answer := h.answer(sent[0], "summaries")
			if failure != nil {
				answer = failedList(answer, failure)
			}
			if more := r.deliver(answer); len(more) != 0 {
				t.Fatalf("the one more read sent %d more", len(more))
			}
			want := map[bool]string{true: "[1 4 5 6 7]", false: "[1 4 5 6]"}[failure == nil]
			if ids(r.m.results) != want || r.marked() != (failure != nil) || r.m.notice != "database is locked" || !r.m.connected {
				t.Fatalf("after the one more read: results %s, marked %t, notice %q, connected %t", ids(r.m.results), r.marked(), r.m.notice, r.m.connected)
			}
			// The rejected snapshot marked the rows failed, so a quiet poll
			// reads the connection list (rule 5 in reads.go), and nothing
			// else.
			for range 4 {
				sent := r.deliver(emptyPoll())
				if slices.ContainsFunc(sent, func(req response) bool { return req.command != "list-connections" }) {
					t.Fatalf("a quiet poll sent %d requests", len(sent))
				}
				r.answerAll(sent)
			}
			if ids(r.m.results) != want || r.m.notice != "database is locked" {
				t.Fatalf("after four quiet polls: results %s notice %q", ids(r.m.results), r.m.notice)
			}
		})
	}
}

func olderNewestRowsUnderAView(t *testing.T) {
	h := viewHost(3)
	r := &viewRun{driven: drivenClient(t, h)}
	typed, cmd := typeCommand(t, r.m, "/view-open summaries")
	r.answerAll(r.deliver(failedList(h.answer(sentRequest(t, r.run(typed, cmd), "open-view"), "summaries"), locked)))
	if ids(r.m.results) != "[1 2 3]" || r.m.resultsFrom != nil || !r.marked() {
		t.Fatalf("setup: the rejected view read: results %s from %+v marked %t", ids(r.m.results), r.m.resultsFrom, r.marked())
	}
	add(h, "note")
	if snapshots, views := r.failViews(r.deliver(h.poll(r.m)), locked); snapshots != 1 || views != 1 {
		t.Fatalf("setup: the poll took %d snapshots and %d reads of the view", snapshots, views)
	}
	if ids(r.m.results) != "[1 2 3]" || r.m.resultsFrom != nil {
		t.Fatalf("setup: the snapshot under the view: results %s from %+v", ids(r.m.results), r.m.resultsFrom)
	}
	list := sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results")
	r.answerAll(r.deliver(failedList(h.answer(list, ""), locked)))
	if !r.marked() {
		t.Fatalf("the rejected list left the older newest rows %s unmarked", ids(r.m.results))
	}
	if snapshots := r.cursorPolls(4); snapshots != 1 {
		t.Fatalf("four quiet polls took %d snapshots, want 1", snapshots)
	}
	if ids(r.m.results) != "[1 2 3 4]" || r.m.resultsFrom != nil || r.m.resultsTruncated || r.marked() {
		t.Fatalf("after four polls: results %s from %+v truncated %t marked %t; want the newest [1 2 3 4]", ids(r.m.results), r.m.resultsFrom, r.m.resultsTruncated, r.marked())
	}
	r.heads("after four polls", "")
}

func latestRowsNeedNoSnapshot(t *testing.T) {
	h := viewHost(3)
	r := &viewRun{driven: drivenClient(t, h)}
	add(h, "note")
	r.cursorPolls(1)
	list := sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results")
	r.answerAll(r.deliver(failedList(h.answer(list, ""), locked)))
	if r.marked() {
		t.Fatal("the rejected list marked the latest newest rows")
	}
	if snapshots := r.cursorPolls(4); snapshots != 0 {
		t.Fatalf("four quiet polls took %d snapshots, want none", snapshots)
	}
	if ids(r.m.results) != "[1 2 3 4]" || r.m.resultsFrom != nil || r.m.resultsTruncated || r.marked() {
		t.Fatalf("after four polls: results %s from %+v truncated %t marked %t; want the newest [1 2 3 4]", ids(r.m.results), r.m.resultsFrom, r.m.resultsTruncated, r.marked())
	}
	r.heads("after four polls", "")
}

func waitedSnapshotOverKeptViewRows(t *testing.T) {
	h := viewHost(2)
	r := startViewRun(t, h, "note", true)
	list := sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results")
	r.answerAll(r.deliver(failedList(h.answer(list, ""), locked)))
	if !r.marked() || !r.m.reads.owed || !r.m.reads.wanted[readSnapshot] {
		t.Fatalf("setup: the rejected list: marked %t owed %t reads %+v", r.marked(), r.m.reads.owed, r.m.reads)
	}
	r.answerAll(r.release())
	if snapshots := r.cursorPolls(4); snapshots != 0 {
		t.Fatalf("four quiet polls took %d snapshots, want none", snapshots)
	}
	if ids(r.m.results) != "[1 2 3]" || r.m.resultsFrom != nil || r.marked() {
		t.Fatalf("after the snapshot that waited: results %s from %+v marked %t; want the newest [1 2 3]", ids(r.m.results), r.m.resultsFrom, r.marked())
	}
	r.heads("after the snapshot that waited", "")
}

// Rule 2's source: a read of one saved view answered after the operator
// chose another changes nothing, success or failure. With three results,
// the summaries view opens, summary 4 is added, and the read of the view
// its snapshot sends is held;
// the notes view is chosen and, before its answer, the held read of
// summaries answers, read now or rejected: the rows stay [1], unmarked.
// The notes view then answers [2 3], which stays, unmarked, through four
// quiet polls that take no snapshot.
func TestAReadOfAnotherViewChangesNothing(t *testing.T) {
	for _, failure := range []error{nil, locked} {
		t.Run(fmt.Sprint("answered with ", failure), func(t *testing.T) {
			h := viewHost(3)
			r := &viewRun{driven: drivenClient(t, h)}
			held := heldOwnRead(t, r)
			typed, cmd := typeCommand(t, r.m, "/view-open notes")
			notes := sentRequest(t, r.run(typed, cmd), "open-view")
			answer := h.answer(held, "summaries")
			if failure != nil {
				answer = failedList(answer, failure)
			}
			r.answerAll(r.deliver(answer))
			if ids(r.m.results) != "[1]" || r.marked() {
				t.Fatalf("the read of summaries before the notes answer: results %s marked %t; want the rows as they were, [1]", ids(r.m.results), r.marked())
			}
			r.answerAll(r.deliver(h.answer(notes, "notes")))
			if snapshots := r.cursorPolls(4); snapshots != 0 {
				t.Fatalf("four quiet polls took %d snapshots, want none", snapshots)
			}
			if ids(r.m.results) != "[2 3]" || r.m.resultsFrom == nil || r.m.resultsFrom.Name != "notes" || r.marked() {
				t.Fatalf("the read of summaries: results %s from %+v marked %t; want the notes view's [2 3]", ids(r.m.results), r.m.resultsFrom, r.marked())
			}
			r.heads("after the read of summaries", "notes", "Result 2 ·", "Result 3 ·")
		})
	}
}
