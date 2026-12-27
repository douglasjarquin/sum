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
// concurrent requests in any order, so:
//
//  1. The client counts at most one read as in flight (sendRead), and
//     applies only the answer whose token matches it (finishRead). Every
//     answer, rejection, transport failure or timeout frees the slot, and so
//     does abandoning a background read (rule 9), whose request still runs
//     on the host but whose answer is ignored.
//  2. A lost host, reconnection or resynchronization discards the answer in
//     flight without resending it, as a failure (rule 6), and drops every
//     custody state (invalidateReads). A lost host also drops, as failed,
//     every read the operator or the projection asked for that is not yet
//     sent (dropAsked). A discarded answer's rows, custody state and grants
//     are never applied; the rest of it applies as any answer's does
//     (applyDiscarded), though a snapshot sent before a resynchronization
//     leaves the update position where the resynchronization put it
//     (applySnapshot). The poll that finds the host again after a loss
//     asks for a recovery snapshot only if no answer since the loss reached
//     the host (rule 7); one told to resynchronize always asks, and either
//     still asks for an update it reports. A recovery snapshot asked for is
//     owed until a snapshot is sent, not until one is applied: if a loss
//     drops it unsent, the next answered poll asks again unless a snapshot
//     is wanted or in flight, and that snapshot keeps what was written since
//     the first ask, as main's, sent then, would have (owedSnapshot). That
//     re-asks only for a snapshot never sent: if the host rejects the
//     recovery snapshot, no other is asked for until a poll reports an
//     update or resynchronization, the host is lost again, or the operator
//     acts; meanwhile the client itself reads only connection state again
//     (rules 3 and 5). If the snapshot cannot reach the host, the host is
//     lost again.
//  3. Each applied snapshot or list reads the inspection and grant-list
//     targets again, and forgets a target whose connection it lacks only if
//     it was sent after the target was set and no read the operator or the
//     projection asked for of that target is waiting (afterRows).
//  4. Grants are kept for the grant-list target and shown on its row at the
//     epoch shown (shownGrants). A grant change the client makes discards a
//     grant list of its connection in flight, which is not a failure. A
//     change on the target is merged into the list shown, and that list is
//     read again; a change on another connection reads no grants
//     (grantChanged).
//  5. An answered poll with no update, reconnection or resynchronization
//     reads the list when the rows failed or idleRefreshInterval has
//     passed, unless a snapshot or list is wanted or in flight.
//  6. A failed snapshot or list marks the rows failed until one is applied;
//     an inspection that fails or is not applied drops its custody state; a
//     failed grant list of the target drops its grants (readDone). The
//     thread marks rows only when it shows some.
//  7. The reads of rules 3 to 5 are background reads (applyBackground):
//     they change only rows, custody states and grants, never the
//     connectivity shown, since a client that sent no such read would not
//     see its answer. Any other answer, applied or discarded, shows the host
//     connected, or lost if it could not reach it (answered).
//  8. A typed read is pending (typedPending) until it is answered, fails,
//     is superseded, or is dropped. A grant read asked for another
//     connection supersedes a typed grant read. One not yet sent is
//     replaced (want): the newer read is pending, and named if dropped,
//     only if the operator typed it too, so Enter on another connection
//     leaves nothing pending or named. One already sent stops being
//     pending, since its answer is not applied to the new target
//     (applyGrants). A typed read is dropped when it is discarded in
//     flight, whose answer still sets the notice and whose rows are marked
//     failed, or when a lost host drops it unsent (dropAsked). The typed
//     reads dropped unsent are named, by command, in a footer row of their
//     own (droppedRow), so the notice still shows what it would without
//     them: a change's error, a loss, or a later answer's outcome. Every
//     loss that drops a typed read, even one already named, restarts the
//     row's wait: it stays until the host answers, with success or a
//     rejection, a request the operator sent after that loss, such as a
//     change, an action, a surface read, or a typed read. A request that
//     could not reach the host answers nothing, and snapshots, connection
//     reads the client sends on its own or orders behind another read, and
//     whatever reading the Connections surface sends never remove it
//     (answered, surfaceRead).
//  9. A background read wanted for idleRefreshInterval is overdue: it is
//     sent before any read the operator or the projection asked for that is
//     not yet sent, and is not abandoned once sent. An idle list is overdue
//     when wanted, since the rows it refreshes are that old. Any other read
//     asked for is sent when asked unless another such read or an overdue
//     one is in flight: a background read in flight that is not overdue is
//     abandoned for it and wanted again since it was first wanted (sendRead).
//     Asked-for kinds take turns, which overdue reads do not move, so an
//     asked-for read waits for the read in flight, at most one waiting read
//     of each other kind, and at most one overdue read of each background
//     kind. A read that waited is applied as if it had been sent when it was
//     asked (kept). Of the pieces its answer replaces (answerPieces), one
//     last written whole while it waited is not replaced, unless that write
//     was a snapshot's, which the host read before this answer, or the
//     piece is a list or board that, as shown when the answer arrives, is
//     not known to include the answer's sequence; an item upserted into a
//     list while it waited is applied again on top of the answer's list
//     only if the answer's projection is known to be older than the item's
//     read. A write from the store is known to include only the sequence
//     the client knew when its request was sent, of the store history it
//     was sent in; a resynchronization starts a new history, so nothing
//     sent before one is known to include anything of the next, and
//     nothing is known to be as new as an answer sent before one
//     (includes). A store's sequence never goes back, so a snapshot of the
//     history it was sent in, below the sequence the client knew when it
//     sent it, was read from a store that replaced that one: it starts a
//     new history exactly as a resynchronization does, before it is kept
//     or applied (handleResponse). A snapshot's pieces supersede the items
//     written before them that are not known to be as new (landed). What
//     is not replaced is never installed, so selections are reconciled
//     once, against what is shown. Every list or board not replaced is
//     known to include the answer's sequence, so the answer sets the update
//     position as any answer does; the notice from before is put back
//     unless the answer lost the host, or was a rejection with no notice
//     before it (keepWritten).
//  10. While the results are a saved view's rows, because opening that view
//     was the operator's latest choice of results, a snapshot never
//     replaces them: every snapshot that applies leaves them, and the
//     client reads the view once more (readView). At most one such read is
//     in flight; a snapshot that applies meanwhile asks for exactly one more
//     after it. Its answer installs the view's rows, untruncated, and its
//     name, filter and revision, unless something else wrote the results
//     since it was sent (rereadStands); a rejection sets the notice, keeps
//     the rows, and is not sent again until another snapshot applies; a
//     failure to reach the host is a loss like any other, and the read is
//     sent again once an answer shows the host reachable. Opening the
//     Results list or another view ends it. A snapshot that lists the saved
//     views without this one ends it too: its results show, and the notice
//     says the view is no longer saved.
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
	// last read sent.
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
	// counts when the read in flight was asked for and sent: what was
	// written between the two is kept (rule 9).
	askedAt       [readKinds]uint64
	inFlightAsked uint64
	inFlightSent  uint64

	// wantedAt is when each kind became wanted, and inFlightWantedAt that
	// time for the read in flight; a background read wanted for
	// idleRefreshInterval is overdue (rule 9).
	wantedAt         [readKinds]time.Time
	inFlightWantedAt time.Time

	// lastRows is when the last applied snapshot or list was sent.
	lastRows time.Time

	// owed is set when a poll asks for a recovery snapshot, until a snapshot
	// is sent, and owedAt is written.count at that ask (rule 2).
	owed   bool
	owedAt uint64
	// losses counts lost hosts; dropped names, by command, the typed reads
	// losses dropped unsent, and droppedAt is losses at the latest loss that
	// dropped one (rule 8).
	losses    uint64
	dropped   []string
	droppedAt uint64

	// rowsFailed and grantsFailed are set when the latest read of the rows
	// or of the grant-list target failed, until one is applied.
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

// owedSnapshot asks again for a recovery snapshot a loss dropped unsent
// (rule 2). Main sent it when the poll first asked for it, so it keeps what
// was written since that ask, not since this one.
func (m model) owedSnapshot() (model, tea.Cmd) {
	m.reads.ask(readSnapshot, readAsked, m.now())
	m.reads.askedAt[readSnapshot] = m.reads.owedAt
	return m.sendRead()
}

// sendRead sends the next wanted read unless a read is in flight (rule 9):
// first an overdue background read, the one wanted longest; then a read the
// operator or the projection asked for, taking kinds in turn after the last
// one sent; then any other background read, in the same turn. A background
// read in flight that is not overdue does not delay an asked-for read: it is
// abandoned, so its answer answers nothing, and it is wanted again since
// when it was first wanted, so it becomes overdue in its turn.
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
// msg answers the read in flight; any other answer leaves the slot as it is.
// The answer may be applied only if nothing has invalidated it (discard).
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
// place; every custody state is dropped.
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
// failed (rule 6), so nothing asked for before a loss is sent after it. A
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
// flight with an answer that will be applied: a grant list in flight applies
// only while its connection is still the grant-list target (applyGrants).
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
// shown rows. It wants every target whose connection is shown read again,
// and forgets a target whose connection is gone if the rows were read after
// the target was set.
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
// the grant-list target by then. Only the target's grants are kept, so a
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
// an answer to a read writes and that something else writes too: the
// operator, or another answer. answerPieces says which an answer to a read
// writes; the operator moves the focused task group and turns the decision
// page; and each other answer that replaces a list or board a snapshot
// carries, or upserts one routine or provider question into one, writes its
// piece (applyResponse).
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

// answerPieces is the pieces applying msg, the answer to a connection read,
// replaces, when the update position shown is shown:
//
//	answer                                pieces it replaces
//	any, failed or rejected               notice (answered)
//	any that succeeds                     notice, task group (reconcileSelections)
//	a snapshot no older than the one      notice, task group, decision page, memory,
//	shown, applied or discarded           provider questions, routines, and each of
//	                                      results, skills, projects, views and board
//	                                      it carries (applySnapshot)
//
// So a connection list, an inspection or a grant list replaces only the
// notice and the task group, whatever it says.
func answerPieces(msg response, shown int64) pieces {
	set := pieces(1 << pieceNotice)
	if msg.err != nil {
		return set
	}
	set |= 1 << pieceTaskGroup
	snapshot := msg.value.Snapshot
	if msg.command != readCommands[readSnapshot] || snapshot == nil || snapshot.Sequence < shown {
		return set
	}
	set |= 1<<pieceDecisionPage | 1<<pieceMemory | 1<<pieceQuestions | 1<<pieceRoutines
	for p, carried := range map[piece]bool{pieceResults: snapshot.Results != nil, pieceSkills: snapshot.SkillSources != nil, pieceProjects: snapshot.Projects != nil, pieceViews: snapshot.Views != nil, pieceBoard: snapshot.Board != nil} {
		if carried {
			set |= 1 << p
		}
	}
	return set
}

// pieceWrite is one write of a piece made anywhere but in
// reconcileSelections. A whole write replaces the piece: the operator's
// group or page, the notice, or a list or board an answer read from the
// store. An item write upserts one routine or provider question into its
// list. A write from the store was read from store history history and is
// known to include sequence known of it (includes). slot marks a
// snapshot's: the host read it before any read that waited for the slot
// behind it.
type pieceWrite struct {
	at       uint64
	piece    piece
	history  uint64
	known    int64
	slot     bool
	routine  *store.RoutineView
	question *store.ProviderQuestion
}

func (w pieceWrite) whole() bool { return w.routine == nil && w.question == nil }

// includes reports whether w is known to include sequence position of store
// history history. A sequence says nothing about another history, so a
// write read before a resynchronization includes nothing read after it.
func (w pieceWrite) includes(history uint64, position int64) bool {
	return w.history == history && w.known >= position
}

// read is a whole write of p from msg, an answer read from the store.
func (msg response) read(p piece) pieceWrite {
	return pieceWrite{piece: p, history: msg.history, known: msg.known}
}

// written counts the writes of pieces, and keeps those a read asked for and
// not yet answered may still keep (pruneWritten). wholeAt is the count of
// each piece's latest whole write.
type written struct {
	count   uint64
	log     []pieceWrite
	wholeAt [pieceKinds]uint64
}

func (w *written) record(write pieceWrite) {
	if write.piece >= pieceResults && write.whole() {
		w.landed(write)
	}
	w.count++
	write.at = w.count
	if write.whole() {
		w.wholeAt[write.piece] = w.count
	}
	w.log = append(slices.Clip(w.log), write)
}

// landed records that whole, a whole projection of its piece, is shown: it
// supersedes every item write of that piece recorded before it that is not
// known to include what whole does, which is never applied again (see
// kept).
func (w *written) landed(whole pieceWrite) {
	w.log = slices.DeleteFunc(slices.Clone(w.log), func(write pieceWrite) bool {
		return write.piece == whole.piece && !write.whole() && !write.includes(whole.history, whole.known)
	})
}

// wrote records a whole write of p.
func (w *written) wrote(p piece) { w.record(pieceWrite{piece: p}) }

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
// can keep: those made before the oldest such read was asked for, or before
// an owed recovery snapshot was (rule 2), and every whole write of a piece
// followed by another, unless the read in flight was sent between the two.
// Of the whole writes of a piece, kept reads only the last one up to the
// sending of the read it keeps for, and the last one shown.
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
		if write.whole() {
			last[write.piece] = write.at
			if write.at <= sent {
				lastSent[write.piece] = write.at
			}
		}
	}
	m.written.log = slices.DeleteFunc(slices.Clone(m.written.log), func(write pieceWrite) bool {
		return write.at <= oldest || write.whole() && write.at != last[write.piece] && write.at != lastSent[write.piece]
	})
	return m
}

// keep is what applying the answer to a read that waited for the slot
// leaves as something else wrote it (see kept): pieces are not replaced,
// and items are applied again on top of the answer's lists.
type keep struct {
	pieces pieces
	items  []pieceWrite
}

// kept is what applying msg, the answer to a read that waited for the slot
// and was asked for at written count asked and sent at sent, keeps (rule 9).
// Main sent that read when it was asked for, so what was written between
// that ask and its sending came after its answer there. Of the pieces the answer replaces (answerPieces),
// and only those:
//
//   - a piece written whole in that time is not replaced, unless that write
//     is a snapshot's, which the host read before the answer, or the piece
//     is a list or board not known to be as new as the answer. What a list
//     or board shows when the answer arrives is its last whole write up to
//     then, which can come after the send, with every item written into it
//     after that write, and it is known to include a position only if each
//     of those writes is (knownSince, includes). A write or an answer sent
//     before the latest resynchronization was read from a store since
//     replaced, or from either, so it compares with no position after.
//     Short of the answer's position, a list can lack a change the answer
//     shows, and nothing after the answer would show it, so the answer's
//     list replaces it, as main's answer, applied in full, does. A list or
//     board kept is known to include the answer's sequence, so the update
//     position can be the answer's;
//   - an item written into a piece no whole write replaced is applied again
//     on top of the answer's list only if the answer is a snapshot known to
//     be older than the item's read: otherwise the answer, read after the
//     item was, already includes it.
func (m model) kept(msg response, asked, sent uint64) keep {
	replaced := answerPieces(msg, m.sequence)
	var k keep
	waited, shown := m.written.between(asked, sent), m.written.between(asked, m.written.count)
	// A request sent before the latest resynchronization may have been read
	// from either store, so nothing is known to be as new as its answer.
	current := msg.history == m.history
	for p := range pieceKinds {
		last := lastWhole(waited, p)
		if last < 0 || waited[last].slot || !replaced.has(p) {
			continue
		}
		if p >= pieceResults && !(current && knownSince(shown, p, m.history, msg.value.Snapshot.Sequence)) {
			continue
		}
		k.pieces |= 1 << p
	}
	if snapshot := msg.value.Snapshot; snapshot != nil && current {
		for _, write := range waited {
			if replaced.has(write.piece) && !write.whole() && !k.pieces.has(write.piece) && write.includes(m.history, snapshot.Sequence+1) {
				k.items = append(k.items, write)
			}
		}
	}
	return k
}

// viewSource is the saved view whose rows the results show, when the
// operator's latest choice of results was a view: an open-view answer
// wrote them, and no Results list or other view did since. wanted is set
// when a snapshot applied since the client last sent a read of it, or that
// read could not reach the host, and reading while that read is in
// flight.
type viewSource struct {
	name            string
	wanted, reading bool
}

// readView reads the saved view the results show once more after a
// snapshot applied (rule 10), which leaves its rows in place (applySnapshot): the
// rows can lack a change the snapshot includes, and filtering the
// snapshot's newest results cannot find them. At most one such read is in
// flight; a snapshot applied meanwhile sends one more when it answers.
// The client sends it on its own: it never holds or clears the busy state,
// never removes the dropped-reads row, and its success leaves the notice.
// Its answer applies in full only if the results did not change since it
// was sent (rereadStands); a rejection shows its error and leaves the rows.
// A failure to reach the host loses the host, as any answer's does, and
// leaves the read wanted: the rows are behind a snapshot that applied, so
// the read is sent once an answer shows the host reachable again, and
// never while it is not.
func (m model) readView() (model, tea.Cmd) {
	view := &m.resultsView
	if view.name == "" || !view.wanted || view.reading || !m.connected {
		return m, nil
	}
	view.wanted, view.reading = false, true
	send, shown := m.request(protocol.Request{Command: "open-view", Space: m.space, Name: view.name}, false), m.written.wholeAt[pieceResults]
	return m, func() tea.Msg {
		msg := send().(response)
		msg.interactive, msg.operator, msg.reread, msg.rereadOf = false, false, true, shown
		return msg
	}
}

// rereadStands reports whether msg, an open-view answer, may replace the
// results: any but the client's own reread, and that one only while the
// results are those it was sent to read again.
func (m model) rereadStands(msg response) bool {
	return !msg.reread || m.written.wholeAt[pieceResults] == msg.rereadOf
}

// knownSince reports whether what writes leave shown of p, its last whole
// write and every item written into it after, is known to include position
// of store history history.
func knownSince(writes []pieceWrite, p piece, history uint64, position int64) bool {
	for _, write := range writes[max(lastWhole(writes, p), 0):] {
		if write.piece == p && !write.includes(history, position) {
			return false
		}
	}
	return true
}

// lastWhole is the index of the last whole write of p in writes, or -1.
func lastWhole(writes []pieceWrite, p piece) int {
	last := -1
	for i, write := range writes {
		if write.piece == p && write.whole() {
			last = i
		}
	}
	return last
}

// keepWritten runs after the answer to a read that waited for the slot was
// applied keeping k (see kept), with before the model before it. The
// projection kept was never replaced, so applySnapshot and
// reconcileSelections derived every selection from it once; this puts back
// the operator's focused task group, which reconcileSelections writes, and
// the notice. Every list or board kept is known to include the answer's
// sequence, but for a saved view's rows the client reads again, so the
// update position the answer sets stands.
//
// The notice is put back too, unless the answer could not reach the host,
// whose loss is the latest news, or it is a rejection and the notice before
// it was empty, so a rejected read that waited still shows.
func (m model) keepWritten(before model, k keep, lost, rejected bool) model {
	if k.pieces.has(pieceTaskGroup) {
		m.taskGroup = before.taskGroup
	}
	if k.pieces.has(pieceNotice) && !lost && (before.notice != "" || !rejected) {
		m.notice = before.notice
	}
	return m
}
