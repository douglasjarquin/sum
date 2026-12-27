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
//     resultsFrom, not from a view inspected or evaluated.
//  2. Which results show is the operator's choice, made when the operator
//     asks (chooseResults): opening the Results surface or typing /results
//     chooses the newest results, and /view-open NAME chooses that view,
//     whatever the host answers. An answer applies when it read the source
//     chosen when it arrives and no later read of that source took effect
//     first, and the two sources keep different bounds (resultsAnswer): a
//     Results list applies unless a list sent after it already applied
//     (listed), so a later list that was refused or failed, answered but
//     not applied, does not stop it; a read of the chosen view applies
//     unless a read of a view sent after it was already answered, success
//     or failure, while that view was chosen (answered), whichever choice
//     either was sent under, since a choice keeps both bounds. So a list
//     that succeeds, read by the host before a newer snapshot and
//     delivered after it while the newest results are chosen, replaces the
//     snapshot's results unless a later list applied. Any other answer
//     replaces no rows and no marker. A snapshot that applies installs its
//     results, with their truncation, only while the newest results are
//     chosen and no Results list was written after it was sent (kept),
//     even one that starts a new store history; while a view is chosen
//     they are kept aside as the newest results the client keeps (newest),
//     again unless such a list was written, whose results then stay the
//     newest kept, which can be older than the snapshot received. A
//     snapshot does not end the choice, since the client cannot know in
//     which order the host read it and the reads of the view around it. A
//     read of the chosen view that was alone, sent while no other read of
//     a view was unanswered and answered before another was sent (alone),
//     and is answered not found, ends the choice: the newest results the
//     client kept show, which can be older than the last snapshot received
//     until a snapshot or list applies, and the notice says the view is
//     not saved (endView). Another not-found answer to a read of the
//     chosen view, even one sent before a read already answered, wants the
//     client's own read (rule 3), whose answer can show the rows, mark
//     them, or end the choice. A read of a view writes nothing a snapshot
//     carries, nor does an answer ignored here, such as a list delivered
//     while a view is chosen, so a snapshot in flight owes no confirmation
//     for either (owesSnapshot).
//  3. While a view is chosen, each snapshot that applies leaves the results
//     and wants the client's own read of the view (readView), as a not-found
//     answer that was not alone does (rule 2): one read for any number of
//     such causes, sent once no read of a view, the operator's or its own, is
//     unanswered, so it is alone unless the operator types /view-open while
//     it is out. A loss drops neither the read wanted nor one sent, whose
//     answer applies as rule 2 says. Ctrl+R, which does nothing while the
//     busy state is held, reads it only through the snapshot it asks for,
//     once that snapshot is sent and applies. Its answer goes to the
//     results and their selection (viewAnswer),
//     not to connectivity, the notice, the busy state, the dropped-reads row
//     or another read, unless, alone and not found, it ends the choice (rule
//     2): then the notice says so, and that write is recorded as an answer's,
//     so a read that waited across it keeps the notice field (reads.go rule
//     9).
//  4. A failed read of the chosen source that applies marks the rows shown
//     (stale) on both surfaces: a read of the chosen view refused, unable to
//     reach the host, or not found without ending the choice, or a Results
//     list that failed while the rows are not the newest results the client
//     keeps (latest). Such a list owes one snapshot as a recovery
//     snapshot is owed, until one is sent, unless a snapshot is in flight
//     (reads.go rule 2). The marker clears when rows of the chosen source
//     show (showResults) or the operator chooses another source; choosing
//     the same source again keeps it until that read's rows show
//     (chooseResults).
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
	// newest are the newest results the client keeps, with their
	// truncation: the last a Results list or snapshot installed or put aside,
	// which a snapshot that left a list written after its send does not
	// replace (rule 2). latest is set while they are the rows shown (rule 4).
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
// view (rule 3): to the results and their selection, unless, alone and not
// found, it ends the choice, which also sets the notice (rule 2), and then
// sends the read wanted meanwhile, if a view is still chosen. That notice
// write is recorded, as answered records an operator answer's, so a read
// that waited across it keeps the notice field as it stands at delivery
// (reads.go rule 9), whatever the client shows there by then.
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
// it reads the source chosen now and no later read of that source took
// effect first: for a list, a later list that applied; for a read of the
// view, a later read of a view answered while it was chosen (rules 2 and
// 4). The caller reconciles the result selection.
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
// 2): the notice says so, and the newest results the client kept show.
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
