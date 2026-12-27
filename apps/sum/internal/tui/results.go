package tui

import (
	"fmt"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// The results shown, and the saved view the operator chose.
//
//  1. The results come with their source, resultsFrom: the saved view their
//     rows were read from, at the revision and with the filter it had then,
//     or nil for the newest results. showResults is the one place either is
//     written, and the results heading, on Thread and on Results, comes from
//     resultsFrom alone, never from a view inspected or evaluated.
//  2. Which results show is the operator's choice, made when the operator
//     asks (chooseResults): opening the Results surface or typing /results
//     chooses the newest results, and /view-open NAME chooses that view. A
//     choice ends the one before it whatever the host answers, and only an
//     answer to the current choice writes the results (resultsAnswer), so a
//     late, failed or rejected answer to an earlier choice changes none. A
//     snapshot that applies installs its results, with their truncation,
//     only while the newest results are chosen, even over a view's rows a
//     waited snapshot would otherwise keep. A snapshot that lists the saved
//     views without the chosen one ends the choice: its results show, and
//     the notice says the view is no longer saved.
//  3. While a view is chosen, every snapshot that applies leaves the results,
//     and the client reads the view once more on its own (readView): one
//     read per applied snapshot, at most one in flight, and snapshots that
//     apply while one is in flight send exactly one more after its answer.
//     Nothing else sends it; Ctrl+R reads it through the snapshot it takes.
//     Its answer is the client's own, as a background connection read's is:
//     success or failure, it never changes connectivity, the notice, the
//     busy state, the dropped-reads row, or any other read (viewAnswer).
//     Answers to reads of the chosen view, the operator's or the client's,
//     apply in the order they were sent: one sent before a read already
//     answered changes nothing. A success installs the view's rows,
//     untruncated, with their source; a failure, rejected or unable to reach
//     the host, leaves the rows and marks them as last read (stale) until a
//     read of the view succeeds or the operator chooses again. A loss does
//     not discard a read in flight: its answer still installs the rows the
//     host read of the chosen view, newer than those shown.
type resultsChoice struct {
	// count numbers the choices, and name is the saved view chosen, or
	// empty for the newest results.
	count uint64
	name  string
	// sent numbers the reads of chosen views sent; answered is the number
	// of the latest read of this choice's view answered.
	sent, answered uint64
	// wanted is set when a snapshot applied since the client last sent its
	// own read of the view, reading while that read is in flight, whatever
	// choice it was sent for, and stale while the latest answered read of
	// the view failed.
	wanted, reading, stale bool
}

// chooseResults records the operator's choice of results: the saved view
// name, or the newest results when name is empty. A view chosen is read
// by the request about to be sent, numbered as the next read.
func (m model) chooseResults(name string) model {
	c := m.choice
	m.choice = resultsChoice{count: c.count + 1, name: name, sent: c.sent, reading: c.reading}
	if name != "" {
		m.choice.sent++
	}
	return m
}

// resultsRequest is a request for the results the operator chooses.
func resultsRequest(command string) bool { return command == "list-results" || command == "open-view" }

// readView sends the client's own read of the chosen view once a snapshot
// applied, unless one is in flight (rule 3).
func (m model) readView() (model, tea.Cmd) {
	c := &m.choice
	if c.name == "" || !c.wanted || c.reading {
		return m, nil
	}
	c.wanted, c.reading = false, true
	c.sent++
	send := m.request(protocol.Request{Command: "open-view", Space: m.space, Name: c.name}, false)
	return m, func() tea.Msg {
		msg := send().(response)
		msg.interactive, msg.operator, msg.own = false, false, true
		return msg
	}
}

// viewAnswer applies the answer to the client's own read of the chosen
// view (rule 3): only to the results, and then sends the read a snapshot
// asked for meanwhile.
func (m model) viewAnswer(msg response) (model, tea.Cmd) {
	m.choice.reading = false
	before := m.written.wholeAt[pieceResults]
	if m = m.resultsAnswer(msg); m.written.wholeAt[pieceResults] != before {
		m = m.reconcileSelections()
	}
	return m.readView()
}

// resultsAnswer applies msg, a Results list or a read of a saved view, only
// if it answers the current choice and, for a view, was sent after every
// read of it already answered (rules 2 and 3).
func (m model) resultsAnswer(msg response) model {
	c := &m.choice
	view := msg.command == "open-view"
	if msg.choice != c.count || view && msg.viewRead <= c.answered {
		return m
	}
	if view {
		c.answered = msg.viewRead
		c.stale = msg.err != nil
	}
	if msg.err == nil && (!view || msg.value.View != nil) {
		m = m.showResults(msg.value.Results, false, msg.value.View)
		m.written.record(msg.read(pieceResults))
	}
	return m
}

// showResults is the one place the results and their source are written:
// rows, whether they are a truncated projection, and the saved view they
// were read from, nil for the newest results (rule 1).
func (m model) showResults(results []store.Result, truncated bool, from *store.View) model {
	m.results, m.resultsTruncated, m.resultsFrom = append([]store.Result{}, results...), truncated, nil
	if from != nil {
		source := *from
		m.resultsFrom = &source
	}
	return m
}

// staleView marks results shown while the chosen view's latest read failed.
const staleView = "Saved view not read · rows as last read · Ctrl+R reads it again"

// resultsHeading is what heads the results on Thread and Results: the view
// they were read from, with its revision and filter, and whether the
// chosen view's latest read failed.
func (m model) resultsHeading() []string {
	var lines []string
	if from := m.resultsFrom; from != nil {
		filter := from.KindFilter
		if filter == "" {
			filter = "all"
		}
		lines = append(lines, fmt.Sprintf("View %s (revision %d) · filter %s", safeText(from.Name), from.Revision, safeText(filter)))
	}
	if m.choice.stale {
		lines = append(lines, staleView)
	}
	return lines
}
