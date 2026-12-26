package tui

import (
	"math"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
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
//     (applyDiscarded). The poll that finds the host again after a loss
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
//     or is dropped: discarded in flight, whose answer still sets the
//     notice and whose rows are marked failed, or dropped unsent with a
//     lost host. One notice names every typed read a loss drops, by command,
//     unless the loss is a change's lost acknowledgement, whose error is the
//     notice instead. A read that waited does not put back the notice from
//     before it over a loss (keepWritten), and a successful answer to a
//     request sent before the loss does not clear it (answered); an answer
//     to a request sent after it replaces it as any notice is replaced.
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
//     asked: a piece last written whole while it waited is kept, an item
//     upserted into a list is applied again on top of the answer's list,
//     and the update position advances only as far as everything kept is
//     known to include (keepWritten).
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
	// losses counts lost hosts, and dropNotice is the notice the latest
	// loss that dropped a typed read wrote (rule 8).
	losses     uint64
	dropNotice string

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
			msg.readToken = token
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
// failed (rule 6), so nothing asked for before a loss is sent after it. The
// notice names every typed read dropped (rule 8). A recovery snapshot
// dropped here stays owed (rule 2).
func (m model) dropAsked() model {
	var typed []string
	for kind := range readKinds {
		if m.reads.asked(kind) {
			if m.reads.origin[kind] == readTyped {
				typed = append(typed, typedCommands[kind])
			}
			m.reads.drop(kind)
			m = m.readDone(kind, m.reads.target(kind), 0, time.Time{}, true, false)
		}
	}
	switch len(typed) {
	case 0:
		return m
	case 1:
		m.notice = typed[0] + " dropped: the host was lost; type it again"
	default:
		m.notice = strings.Join(typed, " and ") + " dropped: the host was lost; type them again"
	}
	m.reads.dropNotice = m.notice
	return m
}

// typedCommands is the command the operator types for a read of each kind,
// for the kinds the operator can type.
var typedCommands = [readKinds]string{readList: "/connections", readGrants: "/connection-grants"}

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
// flight with an answer that will be applied.
func (r connectionReads) typedPending() bool {
	for kind := range readKinds {
		if r.wanted[kind] && r.origin[kind] == readTyped {
			return true
		}
	}
	return r.inFlight && r.inFlightOrigin == readTyped && !r.discard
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
// operator, or another answer. Applying a snapshot writes every piece but
// the notice, the focused task group only as reconcileSelections derives
// it; every answer writes the notice (answered); the operator moves the
// group and turns the decision page; and each other answer that replaces a
// list or board a snapshot carries, or upserts one routine or provider
// question into one, writes its piece (applyResponse).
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

// pieceWrite is one write of a piece made anywhere but in applySnapshot
// and reconcileSelections. A whole write replaces the piece: the operator's
// group or page, the notice, or a list or board an answer read from the
// store. An item write upserts one routine or provider question into its
// list. known is the store sequence a write from the store is known to
// include.
type pieceWrite struct {
	at       uint64
	piece    piece
	known    int64
	routine  *store.RoutineView
	question *store.ProviderQuestion
}

func (w pieceWrite) whole() bool { return w.routine == nil && w.question == nil }

// written counts the writes of pieces, and keeps those a read asked for and
// not yet answered may still keep (pruneWritten).
type written struct {
	count uint64
	log   []pieceWrite
}

func (w *written) record(write pieceWrite) {
	w.count++
	write.at = w.count
	w.log = append(slices.Clip(w.log), write)
}

// wrote records a whole write of p.
func (w *written) wrote(p piece) { w.record(pieceWrite{piece: p}) }

// read records a whole write of p from an answer read with at least the
// store sequence known.
func (w *written) read(p piece, known int64) { w.record(pieceWrite{piece: p, known: known}) }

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
// an owed recovery snapshot was (rule 2).
func (m model) pruneWritten() model {
	oldest := m.written.count
	for kind := range readKinds {
		if m.reads.asked(kind) {
			oldest = min(oldest, m.reads.askedAt[kind])
		}
	}
	if m.reads.inFlight && m.reads.inFlightOrigin != readBackground {
		oldest = min(oldest, m.reads.inFlightAsked)
	}
	if m.reads.owed {
		oldest = min(oldest, m.reads.owedAt)
	}
	m.written.log = slices.DeleteFunc(slices.Clone(m.written.log), func(write pieceWrite) bool { return write.at <= oldest })
	return m
}

// keepWritten runs after the answer to a read that waited for the slot was
// applied (rule 9). Main sent that read when it was asked for, so what was
// written between that ask and its sending came after its answer there.
//
// A piece last written whole in that time is put back as it was before the
// answer (before). A piece written only by item writes keeps the answer's
// list with each item upserted again on top, so the rest of the list is the
// answer's.
//
// What is kept can lack store changes a snapshot read later includes, so
// the update position advances only to the lowest sequence the writes kept
// are known to include: the next poll then reports the rest, and the
// snapshot it asks for shows them and settles an unknown acknowledgement,
// which this one leaves as it was.
//
// The notice is put back too, unless the answer could not reach the host,
// whose loss or dropped reads are the latest news, or it is a rejection and
// the notice before it was empty, so a rejected read that waited still
// shows.
func (m model) keepWritten(before model, asked, sent uint64, lost, rejected bool) model {
	writes := m.written.between(asked, sent)
	if len(writes) == 0 {
		return m
	}
	var set pieces
	cursor := int64(math.MaxInt64)
	for p := range pieceKinds {
		var own []pieceWrite
		for _, write := range writes {
			if write.piece == p {
				own = append(own, write)
			}
		}
		if len(own) == 0 {
			continue
		}
		set |= 1 << p
		last := len(own) - 1
		for last >= 0 && !own[last].whole() {
			last--
		}
		if last >= 0 {
			m = m.putBack(before, p)
			own = own[last:]
		} else {
			for _, write := range own {
				m = m.upsert(write)
			}
		}
		if p >= pieceResults {
			for _, write := range own {
				cursor = min(cursor, write.known)
			}
		}
	}
	if cursor = max(before.sequence, cursor); m.sequence > cursor {
		m.sequence, m.detachedMutation, m.notice = cursor, before.detachedMutation, before.notice
	}
	m = m.reconcileSelections()
	if set.has(pieceTaskGroup) {
		m.taskGroup = before.taskGroup
	}
	if set.has(pieceNotice) && !lost && (before.notice != "" || !rejected) {
		m.notice = before.notice
	}
	return m
}

// putBack puts piece p back as it is in before; keepWritten puts the
// focused task group and the notice back itself.
func (m model) putBack(before model, p piece) model {
	switch p {
	case pieceDecisionPage:
		m.decisionPage = before.decisionPage
	case pieceResults:
		m.results, m.resultsTruncated = before.results, before.resultsTruncated
	case pieceMemory:
		m.memory = before.memory
	case pieceSkills:
		m.skills = before.skills
	case pieceProjects:
		m.projects = before.projects
	case pieceViews:
		m.views = before.views
	case pieceQuestions:
		m.questions = before.questions
	case pieceRoutines:
		m.routines = before.routines
	case pieceBoard:
		m.board = before.board
	}
	return m
}

// upsert applies an item write again.
func (m model) upsert(write pieceWrite) model {
	if write.routine != nil {
		m.routines = upsertRoutineView(m.routines, *write.routine)
	}
	if write.question != nil {
		m.questions = upsertProviderQuestion(m.questions, *write.question)
	}
	return m
}
