package tui

import (
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// Connection-state reads.
//
// What the client shows of a connection comes from four reads: a snapshot,
// a connection list, an inspection, and a grant list. The host serves
// concurrent requests independently, so two reads in flight together can be
// answered in either order. The client keeps these rules:
//
//  1. ask is the only way to want one of these reads, and sendRead the only
//     place that sends one. At most one is in flight, and handleResponse
//     applies only the answer whose token matches it (finishRead).
//  2. invalidate, run when the client loses the host, reconnects, or is told
//     to resynchronize, discards the answer to the read in flight and owes
//     the rows.
//  3. Each kind of read is wanted or not, and the inspection and grant-list
//     targets are kept with the token of the last read sent before each was
//     set. Every applied snapshot or list wants a read of each target whose
//     connection it has, and forgets a target whose connection it lacks only
//     if it was sent after the target was set (afterRows).
//  4. A grant list is applied only for the grant-list target (applyGrants),
//     and shown only on that connection at the account epoch shown
//     (shownGrants).
//  5. A grant or revocation the client makes for the grant-list target
//     discards a grant list of it in flight, merges the returned grant into
//     a list of it already kept, and wants the list again (grantChanged). A
//     revocation kept is never replaced by an unrevoked answer.
//  6. The rows are owed after invalidate or a failed snapshot or list, until
//     one is applied. A poll answered with no update, reconnection, or
//     resynchronization asks for the list if the rows are owed or the idle
//     interval has passed since the last applied snapshot or list was sent,
//     unless a snapshot or list is wanted, or in flight and not discarded.
//  7. A failed read is never asked for again where it fails (readDone). A
//     failed snapshot or list marks the rows failed until one is applied. An
//     inspection that fails or is not applied drops its connection's custody
//     state, and a failed one of the inspection target marks it failed until
//     one is applied. A failed grant list of the target drops the grant
//     lines and marks them failed until one is applied. Changing or
//     forgetting a target clears its mark.
//  8. The read in flight always ends: its answer, a rejection, a transport
//     failure, or the request timeout reaches handleResponse, which frees
//     the slot. Wanted kinds are sent in turn after the kind last sent, and
//     no mutation waits for a read.
//  9. Each wanted read keeps who asked for it (readOrigin); a kind wanted by
//     several keeps the highest, and a new target starts again. The answer
//     to a background read, one the client asks for on its own in rules 3,
//     5 and 6, goes to applyBackground, which changes only the rows, the
//     custody states and the grant lines; every other answer goes to
//     applyResponse.
//  10. A read the operator typed is pending (typedPending) while it is
//     wanted or in flight. It is not the busy state, which mutations wait
//     for. A grant change or invalidate wants it again, still typed.
//     forget drops it when its target is forgotten or replaced, sets the
//     notice saying why, even during a background answer, and applies a
//     dropped one in flight as a background read.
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
	// readBackground is a read the client sends on its own (rule 9).
	readBackground readOrigin = iota
	// readAsked is a read the operator asked for, or a snapshot the
	// projection calls for.
	readAsked
	// readTyped is a read the operator typed, shown as pending (rule 10).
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

	// owed is set until a snapshot or list is applied; lastRows is when the
	// last applied one was sent.
	owed     bool
	lastRows time.Time

	// rowsFailed, inspectFailed and grantsFailed are set when the latest
	// read of the rows or of a target failed, until one is applied.
	rowsFailed    bool
	inspectFailed bool
	grantsFailed  bool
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

func (m model) want(kind readKind, connectionID string, origin readOrigin) (model, tea.Cmd) {
	switch kind {
	case readInspection:
		if connectionID != m.reads.inspectTarget {
			m = m.forget(kind, "replaced by a read of "+safeText(connectionID))
			m.reads.inspectTarget, m.reads.inspectFailed = connectionID, false
		}
		m.reads.inspectSince = m.reads.token
	case readGrants:
		if connectionID != m.reads.grantTarget {
			m = m.forget(kind, "replaced by a read of "+safeText(connectionID))
			m.reads.grantTarget, m.reads.grantsFailed = connectionID, false
			m.connectionGrants, m.grantsFor = nil, ""
		}
		m.reads.grantSince = m.reads.token
	}
	m.reads.ask(kind, origin)
	return m.sendRead()
}

// forget records that kind is no longer wanted for its target, which is
// about to change. A read of kind the operator typed, wanted or in flight,
// will never be answered for them, so the notice says why, and a read in
// flight is from then on applied as a background read (rule 9).
func (m model) forget(kind readKind, why string) model {
	if m.reads.wanted[kind] && m.reads.origin[kind] == readTyped {
		m.notice = unanswered(kind, m.reads.target(kind), why)
	}
	if m.reads.inFlight && !m.reads.discard && m.reads.inFlightKind == kind && m.reads.inFlightOrigin == readTyped {
		m.notice = unanswered(kind, m.reads.inFlightConnection, why)
		m.reads.inFlightOrigin = readBackground
	}
	m.reads.drop(kind)
	return m
}

// unanswered is the notice for a read the operator typed that the client
// dropped before its answer was applied.
func unanswered(kind readKind, connectionID, why string) string {
	command := readCommands[kind]
	if connectionID != "" {
		command += " " + safeText(connectionID)
	}
	return "Connection read " + command + " was not answered: " + why
}

// target is the connection a read of kind is about, if any.
func (r connectionReads) target(kind readKind) string {
	switch kind {
	case readInspection:
		return r.inspectTarget
	case readGrants:
		return r.grantTarget
	}
	return ""
}

func (m model) snapshot() (model, tea.Cmd) { return m.wantRead(readSnapshot, "") }

// sendRead sends the next wanted read, taking kinds in turn after the one
// last sent, unless a read is in flight.
func (m model) sendRead() (model, tea.Cmd) {
	if m.reads.inFlight {
		return m, nil
	}
	for step := readKind(1); step <= readKinds; step++ {
		kind := (m.reads.last + step) % readKinds
		if !m.reads.wanted[kind] {
			continue
		}
		origin := m.reads.origin[kind]
		m.reads.drop(kind)
		req := protocol.Request{Command: readCommands[kind], Space: m.space}
		switch kind {
		case readInspection:
			req.ConnectionID = m.reads.inspectTarget
		case readGrants:
			req.ConnectionID = m.reads.grantTarget
		}
		if (kind == readInspection || kind == readGrants) && req.ConnectionID == "" {
			continue
		}
		m.reads.last = kind
		m.reads.inFlight, m.reads.inFlightKind, m.reads.inFlightConnection, m.reads.inFlightOrigin = true, kind, req.ConnectionID, origin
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
	return m, nil
}

// finishRead ends the read in flight with its answer. It reports whether the
// answer may be applied: only the answer to the read in flight, and only if
// nothing has invalidated it. Any other answer leaves the slot as it is.
func (m model) finishRead(msg response) (model, bool) {
	if !m.reads.inFlight || msg.readToken != m.reads.token {
		return m, false
	}
	m.reads.inFlight = false
	return m, !m.reads.discard
}

// invalidate discards the read in flight and owes a refresh. It runs when
// the client loses the host, reconnects, or is told to resynchronize. A
// read the operator typed that it discards is wanted again, still typed, so
// it is sent again and ends with its own answer.
func (r connectionReads) invalidate() connectionReads {
	if r.inFlight && !r.discard && r.inFlightOrigin == readTyped {
		r.ask(r.inFlightKind, readTyped)
	}
	r.discard, r.owed = true, true
	return r
}

// rowsPending reports whether a snapshot or list is wanted, or in flight
// with an answer that will be applied.
func (r connectionReads) rowsPending() bool {
	if r.wanted[readSnapshot] || r.wanted[readList] {
		return true
	}
	return r.inFlight && (r.inFlightKind == readSnapshot || r.inFlightKind == readList) && !r.discard
}

// typedPending reports whether a read the operator typed is wanted or in
// flight.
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
	const gone = "the connection is no longer listed"
	if target := m.reads.inspectTarget; target != "" {
		if shown(target) {
			m.reads.ask(readInspection, readBackground)
		} else if token > m.reads.inspectSince {
			m = m.forget(readInspection, gone)
			m.reads.inspectTarget, m.reads.inspectFailed = "", false
		}
	}
	if target := m.reads.grantTarget; target != "" {
		if shown(target) {
			m.reads.ask(readGrants, readBackground)
		} else if token > m.reads.grantSince {
			m = m.forget(readGrants, gone)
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
// returned. Only the grant-list target's grants are kept, so a grant of any
// other connection changes nothing, and the returned grant is merged only
// into a list of the target already shown. A grant list of the target in
// flight may have been read before the change, so its answer is discarded
// and the list is wanted again by whoever wanted the discarded one. A
// revocation shown is kept: the host never revokes a grant back, so an
// unrevoked grant returned after it is the older answer.
func (m model) grantChanged(grant store.ConnectionGrant) model {
	id := grant.ConnectionID
	if id == "" || id != m.reads.grantTarget {
		return m
	}
	origin := readBackground
	if m.reads.inFlight && m.reads.inFlightKind == readGrants && m.reads.inFlightConnection == id && !m.reads.discard {
		m.reads.discard, origin = true, m.reads.inFlightOrigin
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
	m.reads.ask(readGrants, origin)
	return m
}

// applyBackground applies the answer to a background read (rule 9): only
// the connection rows, the custody states and the grant list. A failure sets
// no notice; readDone marks what it would have replaced as stale.
func (m model) applyBackground(msg response) model {
	if msg.err != nil {
		return m
	}
	switch msg.command {
	case "snapshot":
		if snapshot := msg.value.Snapshot; snapshot != nil && snapshot.Sequence >= m.sequence {
			m = m.applyConnections(snapshot.Connections)
		}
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

// readDone keeps the records rules 3, 6 and 7 need after the answer to a
// read of kind for connectionID, sent as token at sentAt, was applied:
// failed, or replaced what the read is about (see replaces).
func (m model) readDone(kind readKind, connectionID string, token uint64, sentAt time.Time, failed, replaced bool) model {
	switch kind {
	case readSnapshot, readList:
		if replaced {
			m.reads.rowsFailed, m.reads.owed = false, false
			m.reads.lastRows = sentAt
			m = m.afterRows(token)
		} else if failed {
			m.reads.rowsFailed, m.reads.owed = true, true
		}
	case readInspection:
		// An inspection that failed or was not applied leaves no custody
		// state for its connection, so none is shown as current.
		if !replaced {
			m = m.dropCustody(connectionID)
		}
		if connectionID == m.reads.inspectTarget && (failed || replaced) {
			m.reads.inspectFailed = failed
		}
	case readGrants:
		// A failed grant list leaves no grant lines for its connection.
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
