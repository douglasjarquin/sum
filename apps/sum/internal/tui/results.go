package tui

import (
	"database/sql"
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
//     a read of a view sent after it was already answered while that view was
//     chosen, whichever choice either was sent under, since a choice keeps
//     both bounds; any other answer replaces no rows and no marker, though a
//     read of the chosen view not found still wants a read (below). A
//     snapshot that applies installs its results, with their truncation, only
//     while the newest results are chosen, and never over a Results list
//     written after it was sent (kept), even one that starts a new store
//     history; while a view is chosen they are kept as the newest results the
//     client last received (newest). The client cannot know in which order
//     the host read a snapshot and reads of a view that overlapped it, so no
//     snapshot ends the choice, whatever saved views it installs, and only a
//     read of the chosen view that was alone says the view is gone: one sent
//     while no other read of a view was unanswered, and answered before
//     another was sent (alone). Not found, it ends the choice: the newest
//     results show, and the notice says the view is not saved (endView). Any
//     other read of it not found, even one sent before a read already
//     answered, leaves the choice in doubt, so the client reads the view once
//     more on its own (rule 3), alone, and that answer decides: it can show
//     the rows, mark them, or end the choice. A success of a read of the
//     chosen view that applies shows its rows and keeps it; any other failure
//     of one marks the rows (rule 4). A read of a view writes nothing a
//     snapshot carries, so a snapshot in flight owes no confirmation for it
//     (owesSnapshot).
//  3. While a view is chosen, every snapshot that applies leaves the results,
//     and the client reads the view once more on its own (readView), as it
//     does after a read of it not found that was not alone (rule 2): one
//     read for any number of snapshots and such answers, sent only once no
//     read of a view, the operator's or its own, is unanswered, so it is
//     alone unless the operator types /view-open while it is out. A loss
//     drops neither the read wanted nor one sent: the one wanted is sent
//     after their answers, even when the recovery snapshot was rejected
//     meanwhile. Nothing else sends it; Ctrl+R reads it through the
//     snapshot it takes. Its answer is the client's own, as a background
//     connection read's is: success or failure, it never changes
//     connectivity, the notice, the busy state, the dropped-reads row, any
//     other read, or any selection but the results' (viewAnswer), except
//     that, alone and not found, it ends the choice (rule 2): the notice
//     says so, replacing any other, a rejected recovery snapshot's
//     included, and no more read is wanted. A loss does not discard a read
//     in flight: its answer still applies as rule 2 says, so a success
//     installs the rows the host read of the chosen view unless a later
//     read of a view was already answered.
//  4. A failed read of the chosen source marks the rows shown (stale) on both
//     surfaces until rows of it show: a read of the chosen view that applies
//     and failed, refused, unable to reach the host, or not found, unless it
//     ends the choice (rule 2), or a Results list that failed while the rows
//     are not the newest results the client last received, a view's or those
//     of a list or snapshot older than the last snapshot applied, whose
//     results a chosen view left. Such a list is followed by one snapshot the
//     client asks for itself, owed as a recovery snapshot is until it is
//     sent, so the next answered poll sends it even after an answer reached
//     the host meanwhile, unless a snapshot is already sent: one only wanted,
//     which a loss can drop, does not count. It shows the newest results,
//     with their truncation. The marker clears when rows of the chosen source
//     show (showResults) or the operator chooses another source; choosing the
//     same source again, a view or the newest results, keeps it until that
//     read's rows show (chooseResults).
type resultsChoice struct {
	// name is the saved view chosen, or empty for the newest results.
	name string
	// sent numbers the reads of results sent, Results lists and reads of
	// saved views; answered is the number of the latest read of a view
	// answered while that view was chosen, whichever choice, and listed
	// that of the latest Results list applied.
	sent, answered, listed uint64
	// out counts the reads of saved views sent and unanswered, whatever
	// choice they were sent under, and alone numbers the last one sent while
	// none was out, until another is sent (rule 2).
	out   int
	alone uint64
	// wanted is set while the client's own read of the chosen view is
	// wanted (rule 3), and stale while a failed read of the chosen source
	// marks the rows (rule 4).
	wanted, stale bool
	// newest are the newest results the client last received, with their
	// truncation, and latest is set while they are the rows shown (rule 4).
	// They are about the rows, so, like every count above, a choice keeps
	// them.
	newest          []store.Result
	newestTruncated bool
	latest          bool
}

// chooseResults records the operator's choice of results: the saved view
// name, or the newest results when name is empty. Choosing the source
// chosen already keeps the marker of a failed read of it (rule 4).
func (m model) chooseResults(name string) model {
	c := &m.choice
	c.name, c.wanted, c.stale = name, false, c.stale && name == c.name
	return m
}

// resultsRequest is a request for the results the operator chooses.
func resultsRequest(command string) bool { return command == "list-results" || command == "open-view" }

// readResults sends req, a Results list or a read of a saved view,
// numbered as the next read of results.
func (m model) readResults(req protocol.Request) (model, tea.Cmd) {
	c := &m.choice
	c.sent++
	if req.Command == "open-view" {
		c.alone = 0
		if c.out == 0 {
			c.alone = c.sent
		}
		c.out++
	}
	return m, m.request(req, false)
}

// readView sends the client's own read of the chosen view once it is
// wanted and no read of a view is unanswered (rule 3).
func (m model) readView() (model, tea.Cmd) {
	c := &m.choice
	if c.name == "" || !c.wanted || c.out > 0 {
		return m, nil
	}
	c.wanted = false
	m, send := m.readResults(protocol.Request{Command: "open-view", Space: m.space, Name: c.name})
	return m, func() tea.Msg {
		msg := send().(response)
		msg.interactive, msg.operator, msg.own = false, false, true
		return msg
	}
}

// viewAnswer applies the answer to the client's own read of the chosen
// view (rule 3): only to the results and their selection, unless, alone
// and not found, it ends the choice, which also sets the notice (rule 2),
// and then sends the read wanted meanwhile, if a view is still chosen.
// The notice it sets is recorded, as answered records an operator's, so a
// read that waited keeps it (reads.go rule 9).
func (m model) viewAnswer(msg response) (model, tea.Cmd) {
	chosen := m.choice.name
	if m = m.resultsAnswer(msg); m.choice.name != chosen {
		m.written.wrote(pieceNotice)
	}
	return m.reconcileResult().readView()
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

// missingView reports whether err is the host's answer that the saved view
// read is not saved.
func missingView(err error) bool {
	rejection := rejectionOf(err)
	return rejection != nil && rejection.Message == sql.ErrNoRows.Error()
}

// resultsAnswer applies msg, a Results list or a read of a saved view, if
// it reads the source chosen now and no read of that source sent after it
// was answered first (rules 2 and 4). The caller reconciles the result
// selection.
func (m model) resultsAnswer(msg response) model {
	c := &m.choice
	if msg.command == "open-view" {
		c.out--
		missing := missingView(msg.err)
		switch {
		case msg.name != c.name:
			return m
		case missing && msg.resultsRead == c.alone:
			return m.endView()
		}
		// Not found while another read of a view overlapped it, the read
		// says nothing of the order the host read them in, even when a read
		// sent after it was answered first, so it wants the read alone.
		c.wanted = c.wanted || missing
		if msg.resultsRead <= c.answered {
			return m
		}
		c.answered = msg.resultsRead
		switch {
		case msg.err != nil:
			c.stale = true
		case msg.value.View != nil:
			m = m.showResults(msg.value.Results, false, msg.value.View)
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

// endView ends the choice of a saved view a read alone found gone (rule
// 2): the notice says so, and the newest results show.
func (m model) endView() model {
	m.notice = viewGone(m.choice.name)
	m = m.chooseResults("")
	return m.showResults(m.choice.newest, m.choice.newestTruncated, nil)
}

// viewGone is the notice that the chosen view name is not saved.
func viewGone(name string) string {
	return "View " + safeText(name) + " is not saved; showing the newest results"
}

// showResults is the one place the results and their source are written:
// rows, whether they are a truncated projection, and the saved view they
// were read from, nil for the newest results (rule 1). Rows of the chosen
// source clear the marker, and the newest results are the latest (rule 4).
func (m model) showResults(results []store.Result, truncated bool, from *store.View) model {
	m.results, m.resultsTruncated, m.resultsFrom = append([]store.Result{}, results...), truncated, nil
	m.choice.latest = from == nil
	if from == nil {
		m.choice.newest, m.choice.newestTruncated = m.results, truncated
	} else {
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
