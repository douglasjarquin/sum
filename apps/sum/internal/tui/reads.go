package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// Connection-state reads.
//
// What the client shows of a connection comes from four reads: a snapshot,
// a connection list, an inspection, and a grant list. The host answers
// concurrent requests in any order, so the client orders them. These rules
// say what the code does; the architecture note on ordered reads in
// docs/solutions names the tests that exercise each, and no rule is claimed
// for orderings those tests do not exercise.
//
//  1. One read counts as in flight (sendRead), and only the answer whose
//     token matches it frees the slot (finishRead), whether it carries
//     the host's answer, a rejection, a transport failure or a timeout;
//     it is applied apart from its connection state when it was discarded
//     (rule 2). Abandoning a background read (rule 9) frees the slot too;
//     its request may still run on the host, and its answer is ignored.
//  2. A lost host, reconnection or resynchronization discards the answer in
//     flight as a failure, without resending it (rule 6), and drops custody
//     states
//     (invalidateReads); a lost host also drops, as failed, the reads the
//     operator or the projection asked for that are not yet sent
//     (dropAsked). A discarded answer's rows, custody state and grants are
//     not applied; the rest of it applies (applyDiscarded), though a
//     snapshot sent before a resynchronization leaves the update position
//     (applySnapshot).
//     The poll that finds the host after a loss asks for a recovery
//     snapshot when no answer since the loss reached the host (rule 7); one
//     told to resynchronize asks too, and either takes a snapshot for an
//     update it reports. A recovery snapshot, or the one a failed Results
//     list owes (resultsAnswer), is owed until a snapshot is sent (owed): a
//     poll that reports neither an update nor a resynchronization asks for
//     it again, unless a snapshot is wanted or in flight, with the window of
//     the first ask (owedSnapshot). Any other ask for a snapshot records
//     its own (want), so a snapshot sent meanwhile, such as one a poll
//     takes for an update it reports or Ctrl+R's, has its own window and
//     pays the debt. Once a recovery snapshot was sent, rejected or lost,
//     quiet polls do not ask for it again; they still ask for the snapshot
//     a later failed Results list owes, and for a confirmation.
//     A snapshot that applies after an answer that wrote a list, board or
//     item a snapshot carries was delivered while it was in flight leaves
//     what that answer wrote (rule 9) and owes a confirmation (confirm):
//     each answered poll asks for a snapshot while none is wanted or in
//     flight, until one applies that owes none; until then what that answer
//     wrote can be older than the host's, or read from a replaced store. The
//     confirmation goes before the list of rule 5, so while the host
//     rejects it the rows can stay failed.
//  3. Each snapshot or list whose rows apply wants a background read of
//     each inspection and grant-list target whose connection it shows,
//     sent, if still wanted, for the target current when its turn comes
//     (rule 9), and kept across a loss (dropAsked). It forgets a target
//     whose connection it lacks only when it was sent after the target
//     was set and no read the operator or the projection asked for of that
//     target is waiting, and otherwise keeps it unread (afterRows).
//  4. Grants are kept for the grant-list target and shown on its row at the
//     epoch shown (shownGrants). A grant change the client makes discards a
//     grant list of its connection in flight, which is not a failure. A
//     change on the target is merged into the list shown, and that list is
//     read again; a change on another connection reads no grants
//     (grantChanged).
//  5. An answered poll with no update, reconnection or resynchronization
//     reads the list when the rows failed or idleRefreshInterval has
//     passed, unless a snapshot or list is wanted or in flight or a snapshot
//     or confirmation is owed, which that poll asks for instead.
//  6. A failed snapshot or list marks the rows failed until one is applied;
//     an inspection that fails or is not applied drops its custody state; a
//     failed grant list of the target drops its grants (readDone). The
//     thread marks rows only when it shows some.
//  7. The reads of rules 3 to 5 are background reads (applyBackground):
//     they change rows, custody states and grants, and not the connectivity
//     shown. Other answers, applied or discarded, show the host connected,
//     or lost if they could not reach it (answered), apart from the client's
//     own reads of a saved view (rule 10).
//  8. A typed read is pending (typedPending) until its answer arrives,
//     with success or failure, its answer is discarded in flight (rule 2,
//     or for a grant list the client's own grant change on its connection,
//     grantChanged), or a lost host drops it before it is sent. A grant
//     read asked for another connection supersedes a typed grant read: one
//     not yet sent is replaced (want), and the newer read is pending, and
//     named if a loss drops it unsent, only if the operator typed it too;
//     one already sent is pending only while its connection is the
//     grant-list target (applyGrants), so asking for its connection again
//     before its answer arrives makes it pending again. Only the typed reads
//     a lost host drops unsent (dropAsked) are named, by command, in a
//     footer row of their own (droppedRow); one whose answer is discarded
//     in flight (invalidateReads) is not. A loss that drops a typed read
//     unsent restarts the row's wait: it stays until the host answers, with
//     success or a rejection, a request the operator sent after that loss
//     (answered, surfaceRead). A loss that only discards a typed read in
//     flight does not restart it, so an answer to a request sent before that
//     loss can end the row. Snapshots, connection reads the operator did not
//     type, and the reads opening Connections do not end it.
//  9. A background read wanted for idleRefreshInterval is overdue: it is
//     sent before the reads the operator or the projection asked for that
//     are not yet sent, and is not abandoned once sent; an idle list is
//     overdue when wanted. Another read asked for is sent when asked unless
//     another such read or an overdue one is in flight; a background read in
//     flight that is not overdue is abandoned for it, and its kind is
//     wanted again since it was first wanted, sent, if still wanted, for the
//     target current when its turn comes (sendRead). Asked-for kinds take
//     turns after the last kind sent that was not overdue (last). Each kind
//     has one wanted bit and one target, so asks for a snapshot, or for the
//     same kind of connection read, made while it waits share one request,
//     sent when its turn comes, an inspection or grant list for the
//     connection asked for last, unless a lost host drops it first; a lost
//     host drops only reads with an asked-for origin (dropAsked). The
//     request carries no store position, so the host reads the store when
//     it serves it, which can be later than the send. The send is the
//     boundary only for the client's own writes: the latest ask sets the
//     window that send closes, apart from the re-ask of an owed snapshot
//     (want, owedSnapshot).
//     A read that waited is applied as if it had been sent when last asked
//     for (kept, keepWritten), from the log of the pieces answers and the
//     operator wrote (written). For the notice, the focused task group and
//     the decision page, a recorded write between the read's last ask and
//     its send keeps the piece as it stands at delivery, whoever wrote the
//     value in it then. A message the client shows on its own is not
//     recorded, so after such a write it stays too and can hide a
//     rejection, and with no recorded write in that window the answer
//     replaces it. The notice is not put back when the answer could not
//     reach the host, or when it is a rejection and the notice at delivery
//     is empty. A snapshot replaces each list, board or item written before
//     it was sent, and leaves those an answer wrote after it was sent, even
//     when it starts a new store history, owing the confirmation of rule 2.
//     What is not replaced is not installed, so selections are reconciled
//     once, against what is shown: a selection in a list the snapshot
//     leaves stays while its row is shown, for a task anywhere on the board.
//     Memory and skills hide the project-scoped rows of projects other than
//     the active one, keep shared rows, and show every row the client has
//     while no project is active, so a snapshot that replaces the projects
//     can hide or show rows of a list it leaves.
//     A snapshot of the history it was sent in, below the sequence the
//     client knew when it sent it, starts a new history as a
//     resynchronization does, before it is applied (handleResponse). A
//     snapshot that applies sets the update position to its own sequence,
//     unless it was sent in a history since left (applySnapshot).
//  10. While the operator has chosen a saved view as the results, a
//     snapshot leaves them, and the client reads the view once more on its
//     own (results.go): that read is not a connection read, takes no part
//     in the slot, and does not change connectivity or another read.
type readKind int

const (
	readSnapshot readKind = iota
	readList
	readInspection
	readGrants
	readKinds
)

var readCommands = [readKinds]string{"snapshot", "list-connections", "inspect-connection", "list-connection-grants"}

// connectionRead reports which kind of connection-state read command is.
func connectionRead(command string) (readKind, bool) {
	index := slices.Index(readCommands[:], command)
	return readKind(index), index >= 0
}

// readOrigin says who asked for a read; a read asked for by more than one
// keeps the highest origin.
type readOrigin int

const (
	// readBackground is a read the client sends on its own (rule 7).
	readBackground readOrigin = iota
	// readAsked is a read the operator asked for, or a snapshot the
	// projection calls for.
	readAsked
	// readTyped is a read the operator typed, shown as pending (rule 8).
	readTyped
)

// idleRefreshInterval is how long after the last applied snapshot or list
// was sent the connection list is read again, and how long a background
// read can be wanted before it is overdue (rule 9). A row reports each
// connection's health from its credential custody, which can change with no
// store update: an access token expires, or the health write that would
// have said so failed.
const idleRefreshInterval = time.Minute

type connectionReads struct {
	wanted [readKinds]bool
	origin [readKinds]readOrigin
	// inspectTarget and grantTarget are the operator's targets, and
	// inspectSince and grantSince the token of the last read sent before
	// each was set.
	inspectTarget string
	grantTarget   string
	inspectSince  uint64
	grantSince    uint64

	// inFlight is set while a read is in flight; token identifies it, and its
	// answer carries the same token. discard is set when an event makes its
	// answer unusable. sentAt is when it was sent, and last the kind of the
	// last read sent that was not overdue, after which asked-for kinds take
	// turns (rule 9).
	inFlight           bool
	inFlightKind       readKind
	inFlightConnection string
	inFlightOrigin     readOrigin
	token              uint64
	discard            bool
	sentAt             time.Time
	last               readKind

	// askedAt is written.count when each kind was last asked for by the
	// operator or the projection, and inFlightAsked and inFlightSent the
	// counts when the read in flight was asked for and sent: the writes
	// recorded between the two decide what its answer keeps (rule 9).
	askedAt       [readKinds]uint64
	inFlightAsked uint64
	inFlightSent  uint64

	// wantedAt is the earliest time each kind counts as wanted since, given
	// by its asks: an ask's own time, the send of the last applied snapshot
	// or list for an idle list (handlePollResponse), or the time an
	// abandoned read was first wanted (sendRead). inFlightWantedAt is that
	// time for the read in flight; a background read wanted for
	// idleRefreshInterval is overdue (rule 9).
	wantedAt         [readKinds]time.Time
	inFlightWantedAt time.Time

	// lastRows is when the last applied snapshot or list was sent.
	lastRows time.Time

	// owed is set when a poll asks for a recovery snapshot, or a failed
	// Results list owes one, until a snapshot is sent, and owedAt is
	// written.count at that ask, which only owedSnapshot uses. confirm is
	// set while the last snapshot applied left shown a list, board or item
	// an answer wrote while it was in flight, until a snapshot applies that
	// owes none (rule 2); an answer that wrote none owes nothing.
	owed    bool
	owedAt  uint64
	confirm bool
	// losses counts lost hosts; dropped names, by command, the typed reads
	// losses dropped unsent, and droppedAt is losses at the latest loss that
	// dropped one unsent, which discarding one in flight does not move (rule
	// 8).
	losses    uint64
	dropped   []string
	droppedAt uint64

	// rowsFailed is set when the latest read of the rows failed, until one
	// is applied; grantsFailed when the latest grant list of the grant-list
	// target failed, until one is applied or the target changes or is
	// forgotten (want, afterRows).
	rowsFailed   bool
	grantsFailed bool
}

// ask records that kind is wanted by origin, and has been since since or
// earlier.
func (r *connectionReads) ask(kind readKind, origin readOrigin, since time.Time) {
	if !r.wanted[kind] || since.Before(r.wantedAt[kind]) {
		r.wantedAt[kind] = since
	}
	r.wanted[kind] = true
	r.origin[kind] = max(r.origin[kind], origin)
}

// asked reports whether a read of kind the operator or the projection asked
// for is wanted.
func (r connectionReads) asked(kind readKind) bool {
	return r.wanted[kind] && r.origin[kind] != readBackground
}

// overdue reports whether a background read of kind has been wanted for
// idleRefreshInterval or longer at now.
func (r connectionReads) overdue(kind readKind, now time.Time) bool {
	return r.wanted[kind] && r.origin[kind] == readBackground && now.Sub(r.wantedAt[kind]) >= idleRefreshInterval
}

// drop records that kind is no longer wanted.
func (r *connectionReads) drop(kind readKind) {
	r.wanted[kind], r.origin[kind] = false, readBackground
}

func (m model) now() time.Time {
	if m.clock != nil {
		return m.clock()
	}
	return time.Now()
}

// wantRead asks for a connection-state read the operator or the projection
// calls for, and sends one if none is in flight. An inspection or grant list
// makes connectionID that read's target.
func (m model) wantRead(kind readKind, connectionID string) (model, tea.Cmd) {
	return m.want(kind, connectionID, readAsked)
}

// want is wantRead for any origin. A new target drops the read wanted for
// the old one, so the new one starts from origin.
func (m model) want(kind readKind, connectionID string, origin readOrigin) (model, tea.Cmd) {
	switch kind {
	case readInspection:
		if connectionID != m.reads.inspectTarget {
			m.reads.drop(kind)
			m.reads.inspectTarget = connectionID
		}
		m.reads.inspectSince = m.reads.token
	case readGrants:
		if connectionID != m.reads.grantTarget {
			m.reads.drop(kind)
			m.reads.grantTarget, m.reads.grantsFailed = connectionID, false
			m.connectionGrants, m.grantsFor = nil, ""
		}
		m.reads.grantSince = m.reads.token
	}
	m.reads.ask(kind, origin, m.now())
	if origin != readBackground {
		m.reads.askedAt[kind] = m.written.count
	}
	return m.sendRead()
}

func (m model) snapshot() (model, tea.Cmd) { return m.wantRead(readSnapshot, "") }

// owedSnapshot asks for a snapshot owed and not yet sent: a recovery
// snapshot a loss dropped unsent, or the one a failed Results list owes
// (rule 2). Main sent a recovery snapshot when it was first asked for, so
// this re-ask keeps what was written since the first ask of the debt, not
// since this one, and the failed list's debt does the same. Only this
// re-ask uses that window: another snapshot sent meanwhile, such as one a
// poll takes for an update it reports, has its own and pays the debt. A
// confirmation alone is asked for now.
func (m model) owedSnapshot() (model, tea.Cmd) {
	if !m.reads.owed {
		return m.snapshot()
	}
	m.reads.ask(readSnapshot, readAsked, m.now())
	m.reads.askedAt[readSnapshot] = m.reads.owedAt
	return m.sendRead()
}

// sendRead sends the next wanted read unless a read is in flight (rule 9):
// first an overdue background read, the one wanted longest; then a read the
// operator or the projection asked for, taking kinds in turn after the last
// kind sent that was not overdue; then any other background read, in the
// same turn. A background
// read in flight that is not overdue does not delay an asked-for read: it is
// abandoned, so its answer answers nothing, and its kind is wanted again
// since when it was first wanted, so it becomes overdue in its turn, for
// the target current when it is sent.
func (m model) sendRead() (model, tea.Cmd) {
	now := m.now()
	if m.reads.inFlight {
		if m.reads.inFlightOrigin != readBackground || now.Sub(m.reads.inFlightWantedAt) >= idleRefreshInterval || !m.reads.askedFor() {
			return m.pruneWritten(), nil
		}
		m.reads.inFlight = false
		m.reads.ask(m.reads.inFlightKind, readBackground, m.reads.inFlightWantedAt)
	}
	for {
		kind, overdue, ok := m.reads.next(now)
		if !ok {
			return m.pruneWritten(), nil
		}
		origin, wantedAt := m.reads.origin[kind], m.reads.wantedAt[kind]
		m.reads.drop(kind)
		req := protocol.Request{Command: readCommands[kind], Space: m.space, ConnectionID: m.reads.target(kind)}
		if (kind == readInspection || kind == readGrants) && req.ConnectionID == "" {
			continue
		}
		// An overdue read does not move the turn, so it never sends an
		// asked-for read later than its turn.
		if !overdue {
			m.reads.last = kind
		}
		if kind == readSnapshot {
			m.reads.owed = false
		}
		m.reads.inFlight, m.reads.inFlightKind, m.reads.inFlightConnection, m.reads.inFlightOrigin = true, kind, req.ConnectionID, origin
		m.reads.inFlightAsked, m.reads.inFlightSent, m.reads.inFlightWantedAt = m.reads.askedAt[kind], m.written.count, wantedAt
		m.reads.token++
		m.reads.discard = false
		m.reads.sentAt = now
		token, send := m.reads.token, m.request(req, false)
		return m.pruneWritten(), func() tea.Msg {
			msg := send().(response)
			msg.readToken, msg.operator = token, origin == readTyped
			return msg
		}
	}
}

// next is the kind sendRead sends next, and whether it is overdue.
func (r connectionReads) next(now time.Time) (readKind, bool, bool) {
	oldest, found := readKind(0), false
	for kind := range readKinds {
		if r.overdue(kind, now) && (!found || r.wantedAt[kind].Before(r.wantedAt[oldest])) {
			oldest, found = kind, true
		}
	}
	if found {
		return oldest, true, true
	}
	for _, asked := range []bool{true, false} {
		for step := readKind(1); step <= readKinds; step++ {
			if kind := (r.last + step) % readKinds; r.wanted[kind] && r.asked(kind) == asked {
				return kind, false, true
			}
		}
	}
	return 0, false, false
}

// askedFor reports whether a read the operator or the projection asked
// for is wanted.
func (r connectionReads) askedFor() bool {
	for kind := range readKinds {
		if r.asked(kind) {
			return true
		}
	}
	return false
}

// target is the connection a read of kind is about: the inspection or
// grant-list target, or none.
func (r connectionReads) target(kind readKind) string {
	switch kind {
	case readInspection:
		return r.inspectTarget
	case readGrants:
		return r.grantTarget
	}
	return ""
}

// finishRead ends the read in flight with its answer. It reports whether
// msg answers the read in flight, by its token: only such an answer frees
// the slot, and any other leaves the slot as it is. Such an answer frees it
// even when discarded (discard); then nothing of a background read's
// answer is applied, and of any other everything but its connection state
// (applyDiscarded).
func (m model) finishRead(msg response) (model, bool) {
	if !m.reads.inFlight || msg.readToken != m.reads.token {
		return m, false
	}
	m.reads.inFlight = false
	return m, true
}

// invalidateReads runs when the client loses the host, reconnects, or is
// told to resynchronize (rule 2). The answer to the read in flight is
// discarded, and recorded as failed (rule 6), and nothing is sent in its
// place; every custody state is dropped. A typed read discarded here ends
// without being named, and leaves the loss the dropped-reads row dates
// from (rule 8).
func (m model) invalidateReads() model {
	if m.reads.inFlight && !m.reads.discard {
		m = m.readDone(m.reads.inFlightKind, m.reads.inFlightConnection, m.reads.token, m.reads.sentAt, true, false)
	}
	m.reads.discard = true
	m.credentialStates = nil
	return m
}

// dropAsked runs when the client loses the host. Every read the operator or
// the projection asked for that is not yet sent is dropped and recorded as
// failed (rule 6), so no read asked for before a loss is sent after it; a
// background read wanted and not yet sent is kept, and can be sent before a
// poll finds the host, and the targets stay (rule 3). A
// typed read dropped moves the loss the dropped-reads row dates from to this
// one, even if its command is already named, and is named once (rule 8). A
// recovery snapshot dropped here stays owed (rule 2).
func (m model) dropAsked() model {
	for kind := range readKinds {
		if m.reads.asked(kind) {
			if m.reads.origin[kind] == readTyped {
				m.reads.droppedAt = m.reads.losses
				if command := typedCommands[kind]; !slices.Contains(m.reads.dropped, command) {
					m.reads.dropped = append(slices.Clip(m.reads.dropped), command)
				}
			}
			m.reads.drop(kind)
			m = m.readDone(kind, m.reads.target(kind), 0, time.Time{}, true, false)
		}
	}
	return m
}

// typedCommands is the command the operator types for a read of each kind,
// for the kinds the operator can type.
var typedCommands = [readKinds]string{readList: "/connections", readGrants: "/connection-grants"}

// droppedRow is the footer row that names the typed reads losses dropped
// (rule 8), shortened to width: first without the advice, then naming only
// the first read and counting the rest, then only counting them.
func (r connectionReads) droppedRow(width int) string {
	names := r.dropped
	if len(names) == 0 {
		return ""
	}
	again := "type it again"
	if len(names) > 1 {
		again = "type them again"
	}
	rows := []string{
		strings.Join(names, " and ") + " dropped: the host was lost; " + again,
		strings.Join(names, " and ") + " dropped: the host was lost",
	}
	if len(names) > 1 {
		rows = append(rows, fmt.Sprintf("%s and %d more dropped: the host was lost", names[0], len(names)-1))
	}
	count := "a typed read"
	if len(names) > 1 {
		count = fmt.Sprintf("%d typed reads", len(names))
	}
	rows = append(rows, count+" dropped")
	for _, row := range rows {
		if lipgloss.Width(row) <= width {
			return row
		}
	}
	return rows[len(rows)-1]
}

// pending reports whether a read of one of kinds is wanted, or in flight
// with an answer that will be applied.
func (r connectionReads) pending(kinds ...readKind) bool {
	for _, kind := range kinds {
		if r.wanted[kind] || (r.inFlight && r.inFlightKind == kind && !r.discard) {
			return true
		}
	}
	return false
}

// typedPending reports whether a read the operator typed is wanted, or in
// flight with an answer that would apply if it arrived now: not discarded,
// and for a grant list only while its connection is the grant-list target
// (applyGrants), which can move away and back while it is in flight, so
// the read can stop and start being pending again.
func (r connectionReads) typedPending() bool {
	for kind := range readKinds {
		if r.wanted[kind] && r.origin[kind] == readTyped {
			return true
		}
	}
	return r.inFlight && r.inFlightOrigin == readTyped && !r.discard && (r.inFlightKind != readGrants || r.inFlightConnection == r.grantTarget)
}

// inspecting reports whether an inspection of connectionID is wanted or in
// flight.
func (r connectionReads) inspecting(connectionID string) bool {
	if connectionID == "" || connectionID != r.inspectTarget {
		return false
	}
	return r.wanted[readInspection] || (r.inFlight && r.inFlightKind == readInspection && r.inFlightConnection == connectionID && !r.discard)
}

// afterRows runs when a snapshot or list sent as read token replaces the
// shown rows. It wants a background read of every target whose connection
// is shown, sent for the target current when its turn comes. It forgets a
// target whose connection is gone if the rows were sent after the target
// was set and no read of it the operator or the projection asked for is
// waiting, and otherwise keeps it without reading it; forgetting the
// grant-list target also ends Grants unknown (grantsFailed).
func (m model) afterRows(token uint64) model {
	shown := func(id string) bool {
		return slices.ContainsFunc(m.connections, func(connection store.Connection) bool { return connection.ConnectionID == id })
	}
	if target := m.reads.inspectTarget; target != "" {
		if shown(target) {
			m.reads.ask(readInspection, readBackground, m.now())
		} else if token > m.reads.inspectSince && !m.reads.asked(readInspection) {
			m.reads.drop(readInspection)
			m.reads.inspectTarget = ""
		}
	}
	if target := m.reads.grantTarget; target != "" {
		if shown(target) {
			m.reads.ask(readGrants, readBackground, m.now())
		} else if token > m.reads.grantSince && !m.reads.asked(readGrants) {
			m.reads.drop(readGrants)
			m.reads.grantTarget, m.reads.grantsFailed = "", false
			m.connectionGrants, m.grantsFor = nil, ""
		}
	}
	return m
}

// applyGrants applies a grant list read for connectionID, unless the
// grant-list target has moved to another connection since it was sent.
func (m model) applyGrants(connectionID string, grants []store.ConnectionGrant) model {
	if connectionID == "" || connectionID != m.reads.grantTarget {
		return m
	}
	m.connectionGrants = append([]store.ConnectionGrant{}, grants...)
	m.grantsFor = connectionID
	m.reads.grantsFailed = false
	return m
}

// grantChanged applies the grant a grant or revocation the client made
// returned. A grant list of its connection in flight may have been read
// before the change, so its answer is discarded, whichever connection is
// the grant-list target by then; a typed one stops being pending (rule 8).
// Only the target's grants are kept, so a
// grant of any other connection changes nothing more; the returned grant
// is merged only into a list of the target already shown, and the list is
// wanted again as a background read. A revocation shown is
// kept: the host never revokes a grant back, so an unrevoked grant returned
// after it is the older answer.
func (m model) grantChanged(grant store.ConnectionGrant) model {
	id := grant.ConnectionID
	if id == "" {
		return m
	}
	if m.reads.inFlight && m.reads.inFlightKind == readGrants && m.reads.inFlightConnection == id {
		m.reads.discard = true
	}
	if id != m.reads.grantTarget {
		return m
	}
	if m.grantsFor == id {
		grants := slices.Clone(m.connectionGrants)
		if index := slices.IndexFunc(grants, func(shown store.ConnectionGrant) bool { return shown.GrantID == grant.GrantID }); index < 0 {
			grants = append(grants, grant)
		} else if grants[index].RevokedAt == 0 || grant.RevokedAt != 0 {
			grants[index] = grant
		}
		m.connectionGrants = grants
	}
	m.reads.ask(readGrants, readBackground, m.now())
	return m
}

// applyBackground applies the answer to a background read (rule 7), a
// connection list, an inspection or a grant list: only the connection rows,
// the custody states and the grant list. A failure sets no notice; readDone
// records what it leaves unknown.
func (m model) applyBackground(msg response) model {
	if msg.err != nil {
		return m
	}
	switch msg.command {
	case "list-connections":
		m = m.applyConnections(msg.value.Connections)
	case "inspect-connection":
		if msg.value.Connection != nil {
			m = m.applyInspection(*msg.value.Connection, msg.value.CredentialState)
		}
	case "list-connection-grants":
		m = m.applyGrants(msg.connectionID, msg.value.ConnectionGrants)
	}
	return m
}

// applyDiscarded applies an answer rule 2 discarded to a read that is not a
// background read, as any answer is applied apart from connection state. A
// list, inspection or grant list reads nothing else, so it says only what
// any answer says about the host (see answered). A snapshot is applied with
// the rows shown in place of its own, which stay marked failed.
func (m model) applyDiscarded(msg response) (model, tea.Cmd) {
	if msg.command != readCommands[readSnapshot] {
		return m.answered(msg), nil
	}
	if snapshot := msg.value.Snapshot; snapshot != nil {
		kept := *snapshot
		kept.Connections = m.connections
		msg.value.Snapshot = &kept
	}
	return m.applyResponse(msg)
}

// replaces reports whether msg, the answer to a read of kind, replaces what
// that read is about when it is applied: the rows, for a connection list or
// a snapshot no older than the one shown, or one row and its custody state,
// for an inspection of a shown connection at the account epoch shown.
func (m model) replaces(kind readKind, msg response) bool {
	if msg.err != nil {
		return false
	}
	switch kind {
	case readSnapshot:
		return msg.value.Snapshot != nil && msg.value.Snapshot.Sequence >= m.sequence
	case readList:
		return true
	case readInspection:
		return msg.value.Connection != nil && m.shownRow(*msg.value.Connection) >= 0
	}
	return false
}

// readDone keeps the records rules 3, 5 and 6 need after the answer to a
// read of kind for connectionID, sent as token at sentAt, was applied:
// failed, or replaced what the read is about (see replaces).
func (m model) readDone(kind readKind, connectionID string, token uint64, sentAt time.Time, failed, replaced bool) model {
	switch kind {
	case readSnapshot, readList:
		if replaced {
			m.reads.rowsFailed = false
			m.reads.lastRows = sentAt
			m = m.afterRows(token)
		} else if failed {
			m.reads.rowsFailed = true
		}
	case readInspection:
		if !replaced {
			m = m.dropCustody(connectionID)
		}
	case readGrants:
		if failed && connectionID == m.reads.grantTarget {
			m.reads.grantsFailed = true
			m.connectionGrants, m.grantsFor = nil, ""
		}
	}
	return m
}

// shownGrants is the grant list shown for connection: the grant-list
// target's, when connection is that target, at the account epoch shown.
func (m model) shownGrants(connection store.Connection) []store.ConnectionGrant {
	if connection.ConnectionID == "" || connection.ConnectionID != m.grantsFor {
		return nil
	}
	var grants []store.ConnectionGrant
	for _, grant := range m.connectionGrants {
		if grant.ConnectionID == connection.ConnectionID && grant.AccountEpoch == connection.AccountEpoch {
			grants = append(grants, grant)
		}
	}
	return grants
}

// piece is a part of what the client shows, outside connection state, that
// an answer to a read replaces and that something else writes too: the
// operator moves the focused task group and turns the decision page, each
// answer but a background read's and the client's own read of a saved view
// sets the notice, as does that own read when it ends the choice
// (viewAnswer), and each other answer that replaces a list
// or board a snapshot carries, or upserts one routine or provider question
// into one, writes its piece (applyResponse).
type piece int

const (
	pieceNotice piece = iota
	pieceTaskGroup
	pieceDecisionPage
	pieceResults
	pieceMemory
	pieceSkills
	pieceProjects
	pieceViews
	pieceQuestions
	pieceRoutines
	pieceBoard
	pieceKinds
)

// pieces is a set of pieces.
type pieces uint

func (set pieces) has(p piece) bool { return set&(1<<p) != 0 }

// pieceWrite is one write of a piece made anywhere but in
// reconcileSelections and applySnapshot: the operator's group or page, the
// notice, or a list, board or item an answer read from the store.
type pieceWrite struct {
	at    uint64
	piece piece
}

// written counts the writes of pieces, and keeps those a read asked for and
// not yet answered may still keep or owe for (pruneWritten).
type written struct {
	count uint64
	log   []pieceWrite
}

// wrote records a write of p.
func (w *written) wrote(p piece) {
	w.count++
	w.log = append(slices.Clip(w.log), pieceWrite{at: w.count, piece: p})
}

// between is the writes made after count after and up to count through.
func (w written) between(after, through uint64) []pieceWrite {
	var writes []pieceWrite
	for _, write := range w.log {
		if after < write.at && write.at <= through {
			writes = append(writes, write)
		}
	}
	return writes
}

// pruneWritten forgets the writes no read asked for and not yet answered
// can keep or owe for: those made before the oldest such read was asked
// for, or before an owed snapshot was (rule 2), and every write of a piece
// followed by another, unless the read in flight was sent between the two.
// Of the writes of a piece, kept and owesSnapshot read only whether one
// was made before and after the sending of the read in flight.
func (m model) pruneWritten() model {
	oldest := m.written.count
	for kind := range readKinds {
		if m.reads.asked(kind) {
			oldest = min(oldest, m.reads.askedAt[kind])
		}
	}
	sent := uint64(0)
	if m.reads.inFlight && m.reads.inFlightOrigin != readBackground {
		oldest, sent = min(oldest, m.reads.inFlightAsked), m.reads.inFlightSent
	}
	if m.reads.owed {
		oldest = min(oldest, m.reads.owedAt)
	}
	var last, lastSent [pieceKinds]uint64
	for _, write := range m.written.log {
		last[write.piece] = write.at
		if write.at <= sent {
			lastSent[write.piece] = write.at
		}
	}
	m.written.log = slices.DeleteFunc(slices.Clone(m.written.log), func(write pieceWrite) bool {
		return write.at <= oldest || write.at != last[write.piece] && write.at != lastSent[write.piece]
	})
	return m
}

// kept is the pieces an answer to a read asked for at written count asked
// and sent at sent does not replace (rule 9): the notice, the task group
// and the decision page when a write of them was recorded between the two,
// since main sent that read when it was asked for, and each list, board or
// item an answer wrote after it was sent, which the host may have read
// after it, even when the answer starts a new store history: the host may
// have read that list from the new store too. A piece kept stays as it
// stands at delivery, whoever wrote its value by then (keepWritten). Each
// place an answer replaces a piece consults this set; only a snapshot
// replaces lists (applySnapshot).
func (m model) kept(asked, sent uint64) pieces {
	var k pieces
	for _, write := range m.written.between(asked, m.written.count) {
		if write.piece < pieceResults && write.at <= sent || write.piece >= pieceResults && write.at > sent {
			k |= 1 << write.piece
		}
	}
	return k
}

// owesSnapshot reports whether an answer wrote a list, board or item a
// snapshot carries after written count sent, when a snapshot was sent
// (rule 2). The host may have read it before or after that snapshot, from
// the snapshot's store or one that replaced it or that it replaced, at any
// sequence, and no poll would tell, so the snapshot, applied, owes a
// confirmation the host reads after both. A read of a saved view, whose
// rows a snapshot does not replace while it is chosen (results.go), is not
// such an answer.
func (w written) owesSnapshot(sent uint64) bool {
	return slices.ContainsFunc(w.between(sent, w.count), func(write pieceWrite) bool { return write.piece >= pieceResults })
}

// keepWritten runs after the answer to a read was applied keeping k (see
// kept), with before the model just before delivery. The decision page and
// the lists kept were not replaced, so applySnapshot and
// reconcileSelections derived the selections once, from what is shown;
// this puts back the focused task group, which reconcileSelections writes,
// and the notice, as they stood at delivery. The record says only that a
// piece was written in the window, not who wrote the value it holds now, so
// a message the client showed on its own after that write is put back too.
//
// The notice is not put back when the answer could not reach the host,
// whose loss is the latest news, or when it is a rejection and the notice
// before it was empty, so that rejection shows.
func (m model) keepWritten(before model, k pieces, lost, rejected bool) model {
	if k.has(pieceTaskGroup) {
		m.taskGroup = before.taskGroup
	}
	if k.has(pieceNotice) && !lost && (before.notice != "" || !rejected) {
		m.notice = before.notice
	}
	return m
}
