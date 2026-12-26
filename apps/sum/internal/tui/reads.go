package tui

import (
	"math"
	"slices"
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
//     owed until a snapshot is sent: if a loss drops it unsent, the next
//     answered poll asks again unless a snapshot is wanted or in flight.
//     That re-asks only for a snapshot never sent: if the host rejects the
//     recovery snapshot, no other is asked for until a poll reports an
//     update or resynchronization, the host is lost again, or the operator
//     acts; meanwhile the client itself reads only connection state again
//     (rules 3 and 5). If the snapshot cannot reach the host, the host is
//     lost again.
//  3. Each applied snapshot or list reads the inspection and grant-list
//     targets again, and forgets a target whose connection it lacks only if
//     it was sent after the target was set (afterRows).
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
//     or is dropped: discarded in flight, dropped unsent with a lost host,
//     which names it in the notice unless the loss is a change's lost
//     acknowledgement, or forgotten with its target.
//  9. A read the operator or the projection asks for is sent when asked
//     unless another such read is in flight, or a background read already
//     abandoned once: any other background read in flight is abandoned for
//     it and wanted again, in turn with the asked-for reads (sendRead).
//     Kinds take turns, so the read in flight and one waiting read of each
//     other kind can go first. A read that waited is applied as if it had
//     been sent when it was asked: what was written while it waited, apart
//     from connection state, is kept, and the update position advances only
//     as far as a kept list or board is known to include (keepWritten).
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
// was sent the connection list is read again. A row reports each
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
	// operator or the projection, and inFlightKeep the pieces written
	// between that ask and the sending of the read in flight (rule 9).
	askedAt      [readKinds]uint64
	inFlightKeep pieces

	// lastRows is when the last applied snapshot or list was sent.
	lastRows time.Time

	// owed is set when a poll asks for a recovery snapshot, until a snapshot
	// is sent (rule 2).
	owed bool

	// abandoned is set for a kind whose background read was abandoned,
	// until a read of that kind is answered (rule 9).
	abandoned [readKinds]bool

	// rowsFailed and grantsFailed are set when the latest read of the rows
	// or of the grant-list target failed, until one is applied.
	rowsFailed   bool
	grantsFailed bool
}

// ask records that kind is wanted by origin.
func (r *connectionReads) ask(kind readKind, origin readOrigin) {
	r.wanted[kind] = true
	r.origin[kind] = max(r.origin[kind], origin)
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
	m.reads.ask(kind, origin)
	if origin != readBackground {
		m.reads.askedAt[kind] = m.written.count
	}
	return m.sendRead()
}

func (m model) snapshot() (model, tea.Cmd) { return m.wantRead(readSnapshot, "") }

// sendRead sends the next wanted read, taking kinds in turn after the one
// last sent, unless a read is in flight. A read the operator or the
// projection asked for goes before any background read, and a background
// read in flight does not delay it: that read is abandoned, so its answer
// answers nothing, and it is wanted again (rule 9). A kind is abandoned at
// most once until a read of it is answered: read again, it goes with the
// asked-for reads and is not abandoned, so steady asked-for reads cannot
// keep its answer away.
func (m model) sendRead() (model, tea.Cmd) {
	if m.reads.inFlight {
		if m.reads.inFlightOrigin != readBackground || m.reads.abandoned[m.reads.inFlightKind] || !m.reads.askedFor() {
			return m, nil
		}
		m.reads.inFlight = false
		m.reads.abandoned[m.reads.inFlightKind] = true
		m.reads.ask(m.reads.inFlightKind, readBackground)
	}
	for _, first := range []bool{true, false} {
		for step := readKind(1); step <= readKinds; step++ {
			kind := (m.reads.last + step) % readKinds
			if !m.reads.wanted[kind] || (m.reads.origin[kind] != readBackground || m.reads.abandoned[kind]) != first {
				continue
			}
			origin := m.reads.origin[kind]
			m.reads.drop(kind)
			req := protocol.Request{Command: readCommands[kind], Space: m.space, ConnectionID: m.reads.target(kind)}
			if (kind == readInspection || kind == readGrants) && req.ConnectionID == "" {
				continue
			}
			m.reads.last = kind
			if kind == readSnapshot {
				m.reads.owed = false
			}
			m.reads.inFlight, m.reads.inFlightKind, m.reads.inFlightConnection, m.reads.inFlightOrigin = true, kind, req.ConnectionID, origin
			m.reads.inFlightKeep = m.written.since(m.reads.askedAt[kind])
			m.reads.token++
			m.reads.discard = false
			m.reads.sentAt = m.now()
			token, send := m.reads.token, m.request(req, false)
			return m, func() tea.Msg {
				msg := send().(response)
				msg.readToken = token
				return msg
			}
		}
	}
	return m, nil
}

// askedFor reports whether a read the operator or the projection asked
// for is wanted.
func (r connectionReads) askedFor() bool {
	for kind := range readKinds {
		if r.wanted[kind] && r.origin[kind] != readBackground {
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
	m.reads.abandoned[m.reads.inFlightKind] = false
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
// dropped typed read names itself in the notice (rule 8). A recovery
// snapshot dropped here stays owed (rule 2).
func (m model) dropAsked() model {
	for kind := range readKinds {
		if m.reads.wanted[kind] && m.reads.origin[kind] != readBackground {
			if m.reads.origin[kind] == readTyped {
				m.notice = typedCommand(kind, m.reads.target(kind)) + " dropped: the host was lost; type it again"
			}
			m.reads.drop(kind)
			m = m.readDone(kind, m.reads.target(kind), 0, time.Time{}, true, false)
		}
	}
	return m
}

// typedCommand is how the operator types a read of kind about connectionID.
func typedCommand(kind readKind, connectionID string) string {
	if kind == readGrants {
		return "/connection-grants " + safeText(connectionID)
	}
	return "/connections"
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
			m.reads.ask(readInspection, readBackground)
		} else if token > m.reads.inspectSince {
			m.reads.drop(readInspection)
			m.reads.inspectTarget = ""
		}
	}
	if target := m.reads.grantTarget; target != "" {
		if shown(target) {
			m.reads.ask(readGrants, readBackground)
		} else if token > m.reads.grantSince {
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
	m.reads.ask(readGrants, readBackground)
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
		return m.answered(msg.err), nil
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
// list or board a snapshot carries writes its piece (applyResponse).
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

// written counts the writes of each piece made anywhere but in
// applySnapshot and reconcileSelections: at[p] is count as of p's last
// such write.
type written struct {
	count uint64
	at    [pieceKinds]uint64
	// known[p] is the store sequence p's last write is known to include,
	// for the pieces an answer writes from the store.
	known [pieceKinds]int64
}

func (w *written) wrote(p piece) {
	w.count++
	w.at[p] = w.count
}

// read records a write of p from an answer read with at least the store
// sequence known.
func (w *written) read(p piece, known int64) {
	w.wrote(p)
	w.known[p] = known
}

// includes is the lowest store sequence the pieces in set that hold store
// data are known to include, or the highest sequence if set has none.
func (w written) includes(set pieces) int64 {
	lowest := int64(math.MaxInt64)
	for p := pieceResults; p < pieceKinds; p++ {
		if set.has(p) {
			lowest = min(lowest, w.known[p])
		}
	}
	return lowest
}

// since is the set of pieces written after count.
func (w written) since(count uint64) pieces {
	var set pieces
	for p := range pieceKinds {
		if w.at[p] > count {
			set |= 1 << p
		}
	}
	return set
}

// keepWritten runs after the answer to a read that waited for the slot was
// applied (rule 9). Main sent that read when it was asked for, so what was
// written while it waited came after its answer there; each piece in set
// is put back as it was before the answer (before).
//
// A list or board put back can lack store changes a snapshot read later
// includes, so the update position advances only to the lowest sequence
// the pieces put back are known to include: the next poll then reports the
// rest, and the snapshot it asks for shows them and settles an unknown
// acknowledgement, which this one leaves as it was.
//
// The notice is put back too, unless the answer is a rejection and the
// notice before it was empty, so a rejected read that waited still shows.
func (m model) keepWritten(before model, set pieces, rejected bool) model {
	if set == 0 {
		return m
	}
	if cursor := max(before.sequence, m.written.includes(set)); m.sequence > cursor {
		m.sequence, m.detachedMutation, m.notice = cursor, before.detachedMutation, before.notice
	}
	if set.has(pieceResults) {
		m.results, m.resultsTruncated = before.results, before.resultsTruncated
	}
	if set.has(pieceMemory) {
		m.memory = before.memory
	}
	if set.has(pieceSkills) {
		m.skills = before.skills
	}
	if set.has(pieceProjects) {
		m.projects = before.projects
	}
	if set.has(pieceViews) {
		m.views = before.views
	}
	if set.has(pieceQuestions) {
		m.questions = before.questions
	}
	if set.has(pieceRoutines) {
		m.routines = before.routines
	}
	if set.has(pieceBoard) {
		m.board = before.board
	}
	if set.has(pieceDecisionPage) {
		m.decisionPage = before.decisionPage
	}
	m = m.reconcileSelections()
	if set.has(pieceTaskGroup) {
		m.taskGroup = before.taskGroup
	}
	if set.has(pieceNotice) && (before.notice != "" || !rejected) {
		m.notice = before.notice
	}
	return m
}
