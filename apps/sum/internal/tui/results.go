package tui

import (
	"fmt"
	"slices"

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
//     chooses the newest results, and /view-open NAME chooses that view,
//     whatever the host answers. An answer is judged by the source it read
//     against the source chosen when it arrives (resultsAnswer): a Results
//     list applies while the newest results are chosen, unless a list sent
//     after it already applied, and a read of the chosen view applies unless
//     a read of a view sent after it was already answered while that view
//     was chosen, whichever choice either was sent under, since a choice
//     keeps both bounds; any other answer changes no results. A snapshot
//     that applies installs its results, with their truncation, only while
//     the newest results are chosen, and never over a Results list written
//     after it was sent (kept), even one that starts a new store history.
//     Only a snapshot the client sent after the operator made the choice
//     (at) says whether the chosen view is saved (savedViews): one sent
//     before may have been read before the view was saved, so it never ends
//     the choice nor says the view is gone. One sent after that installs
//     saved views without it ends the choice, its results show, and the
//     notice says the view is no longer saved, unless a read of the view,
//     the operator's or the client's own, is sent and unanswered (viewed):
//     the host may have read that after the view was saved again, so the
//     choice's reads decide as they apply (resultsAnswer). The success of a
//     read sent since the choice keeps the view and shows its rows; the
//     failure of the latest read sent ends the choice then, showing that
//     snapshot's results, with the notice. An earlier read's failure, or one
//     sent before the choice, only marks the rows while a later read is
//     out, and a read sent before the choice never keeps the view. A later
//     snapshot sent after the choice that lists the view settles it. A read
//     of a view writes nothing a snapshot carries, so a snapshot in flight
//     owes no confirmation for it (owesSnapshot).
//  3. While a view is chosen, every snapshot that applies leaves the results,
//     and the client reads the view once more on its own (readView): one read
//     per applied snapshot, at most one in flight, and snapshots that apply
//     while one is in flight send exactly one more after its answer. A loss
//     drops neither: the one more is sent after the answer even when the
//     recovery snapshot was rejected meanwhile, unless that answer ended the
//     choice, and its failure marks the rows as any failed read of the view
//     does (rule 4), or ends the choice (rule 2). Nothing else sends
//     it; Ctrl+R reads it through the snapshot it takes. Its answer is the
//     client's own, as a background connection read's is: success or failure,
//     it never changes connectivity, the notice, the busy state, the
//     dropped-reads row, any other read, or any selection but the results'
//     (viewAnswer), except that, the latest read failing while a snapshot
//     that lacked the view waits on it, it ends the choice (rule 2): the
//     notice says so, replacing any other, a rejected recovery snapshot's
//     included, and no more read is wanted. A loss does not discard a read
//     in flight: its answer still installs the rows the host read of the
//     chosen view.
//  4. A failed read of the chosen source marks the rows shown (stale) on both
//     surfaces until rows of it show: a read of the chosen view that was
//     rejected or could not reach the host, unless it ends the choice
//     (rule 2), or a Results list that failed
//     while the rows are not the newest results the client last received, a
//     view's or those of a list or snapshot older than the last snapshot
//     applied, whose results a chosen view left. Such a list is followed by
//     one snapshot the client asks for itself, owed as a recovery snapshot is
//     until it is sent, so the next answered poll sends it even after an
//     answer reached the host meanwhile, unless a snapshot is already sent:
//     one only wanted, which a loss can drop, does not count. It shows the
//     newest results, with their truncation. The marker clears when rows of
//     the chosen source show (showResults) or the operator chooses another
//     source; choosing the same source again, a view or the newest results,
//     keeps it until that read's rows show (chooseResults).
type resultsChoice struct {
	// name is the saved view chosen, or empty for the newest results.
	name string
	// sent numbers the reads of results sent, Results lists and reads of
	// saved views; answered is the number of the latest read of a view
	// answered while that view was chosen, whichever choice, and listed
	// that of the latest Results list applied. A choice keeps all three,
	// and at is sent when the operator made it; viewed is the number of
	// the latest read of the chosen view sent since.
	sent, answered, listed, at, viewed uint64
	// gone is the last snapshot sent after the choice whose saved views
	// lacked the chosen one while a read of it was sent and unanswered,
	// until that choice's reads decide (rule 2).
	gone *store.Snapshot
	// wanted is set when a snapshot applied since the client last sent its
	// own read of the view, reading while that read is in flight, whatever
	// view it reads, and stale while a failed read of the chosen source
	// marks the rows (rule 4).
	wanted, reading, stale bool
	// latest is set while the rows shown are the newest results the client
	// last received: those of the last snapshot applied, or of a Results
	// list applied since (rule 4). It is about the rows, so a choice keeps
	// it.
	latest bool
}

// chooseResults records the operator's choice of results: the saved view
// name, or the newest results when name is empty. Choosing the source
// chosen already keeps the marker of a failed read of it (rule 4).
func (m model) chooseResults(name string) model {
	c := m.choice
	m.choice = resultsChoice{name: name, sent: c.sent, answered: c.answered, listed: c.listed, at: c.sent, reading: c.reading, latest: c.latest, stale: c.stale && name == c.name}
	return m
}

// resultsRequest is a request for the results the operator chooses.
func resultsRequest(command string) bool { return command == "list-results" || command == "open-view" }

// readResults sends req, a Results list or a read of a saved view,
// numbered as the next read of results.
func (m model) readResults(req protocol.Request) (model, tea.Cmd) {
	m.choice.sent++
	if req.Command == "open-view" {
		m.choice.viewed = m.choice.sent
	}
	return m, m.request(req, false)
}

// readView sends the client's own read of the chosen view once a snapshot
// applied, unless one is in flight (rule 3).
func (m model) readView() (model, tea.Cmd) {
	c := &m.choice
	if c.name == "" || !c.wanted || c.reading {
		return m, nil
	}
	c.wanted, c.reading = false, true
	m, send := m.readResults(protocol.Request{Command: "open-view", Space: m.space, Name: c.name})
	return m, func() tea.Msg {
		msg := send().(response)
		msg.interactive, msg.operator, msg.own = false, false, true
		return msg
	}
}

// viewAnswer applies the answer to the client's own read of the chosen
// view (rule 3): only to the results and their selection, unless its
// failure ends the choice, which also sets the notice (rule 2), and then
// sends the read a snapshot asked for meanwhile, if a view is still chosen.
func (m model) viewAnswer(msg response) (model, tea.Cmd) {
	m.choice.reading = false
	return m.resultsAnswer(msg).reconcileResult().readView()
}

// reconcileResult keeps the selected result among the results shown, or
// selects the first.
func (m model) reconcileResult() model {
	if !slices.ContainsFunc(m.results, func(result store.Result) bool { return result.ID == m.selectedResultID }) {
		m.selectedResultID = 0
		if len(m.results) > 0 {
			m.selectedResultID = m.results[0].ID
		}
	}
	return m
}

// resultsAnswer applies msg, a Results list or a read of a saved view, if
// it reads the source chosen now and no read of that source sent after it
// was answered first (rules 2 and 4).
func (m model) resultsAnswer(msg response) model {
	c := &m.choice
	if msg.command == "open-view" {
		if msg.name != c.name || msg.resultsRead <= c.answered {
			return m
		}
		c.answered = msg.resultsRead
		switch gone := c.gone; {
		case msg.err == nil:
			// A success of a read sent since the choice settles it.
			if msg.resultsRead > c.at {
				c.gone = nil
			}
			if msg.value.View != nil {
				m = m.showResults(msg.value.Results, false, msg.value.View)
			}
		case gone != nil && msg.resultsRead == c.viewed:
			// The latest read of the choice failed, so no read still out can
			// apply. The selection follows the rows here: a failed typed
			// answer returns before applyResponse reconciles.
			m = m.endView()
			if gone.Results != nil {
				m = m.showResults(gone.Results, gone.ResultsTruncated, nil)
			}
			m = m.reconcileResult()
		default:
			c.stale = true
		}
		return m
	}
	switch {
	case c.name != "" || msg.resultsRead < c.listed:
	case msg.err == nil:
		c.listed = msg.resultsRead
		m = m.showResults(msg.value.Results, false, nil)
		m.written.wrote(pieceResults)
	case !c.latest:
		c.stale = true
		// Only a snapshot sent, whose answer applies even if a loss
		// discards it, discharges the debt: one only wanted may be dropped
		// unsent, and the debt stays until one is sent (rule 2).
		if !(m.reads.inFlight && m.reads.inFlightKind == readSnapshot) && !m.reads.owed {
			m.reads.owed, m.reads.owedAt = true, m.written.count
		}
	}
	return m
}

// savedViews applies the saved views of snapshot, which the client sent
// after the operator chose the view chosen now (rule 2). Listing the view,
// it settles any earlier snapshot that lacked it. Lacking it, it ends the
// choice, and applySnapshot shows its results, unless a read of the view
// is sent and unanswered: the host may have read that after the view was
// saved again, so the choice's reads decide (resultsAnswer).
func (m model) savedViews(snapshot store.Snapshot) model {
	c := &m.choice
	c.gone = nil
	switch name := c.name; {
	case slices.ContainsFunc(snapshot.Views, func(view store.View) bool { return view.Name == name }):
	case c.viewed > c.answered:
		c.gone = &snapshot
	default:
		m = m.endView()
	}
	return m
}

// endView ends the choice of a saved view a snapshot lacked, and the
// notice says the view is no longer saved; the caller shows that
// snapshot's results.
func (m model) endView() model {
	m.notice = viewGone(m.choice.name)
	return m.chooseResults("")
}

// viewGone is the notice that the chosen view name is no longer saved.
func viewGone(name string) string {
	return "View " + safeText(name) + " is no longer saved; showing the newest results"
}

// showResults is the one place the results and their source are written:
// rows, whether they are a truncated projection, and the saved view they
// were read from, nil for the newest results (rule 1). Rows of the chosen
// source clear the marker, and the newest results are the latest (rule 4).
func (m model) showResults(results []store.Result, truncated bool, from *store.View) model {
	m.results, m.resultsTruncated, m.resultsFrom = append([]store.Result{}, results...), truncated, nil
	m.choice.latest = from == nil
	if from != nil {
		source := *from
		m.resultsFrom = &source
	}
	if from == nil && m.choice.name == "" || from != nil && from.Name == m.choice.name {
		m.choice.stale = false
	}
	return m
}

// staleView marks the results shown while rows of the chosen source are
// not, after a failed read of it (rule 4).
const staleView = "Chosen results not read · rows as last read · Ctrl+R reads them again"

// resultsHeading is what heads the results on Thread and Results: the view
// they were read from, with its revision and filter, and whether rows of
// the chosen source are not shown after a failed read of it.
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
