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
// a connection list, an inspection, and a grant list. The host answers
// concurrent requests in any order, so the client keeps these rules:
//
//  1. ask records a wanted read and sendRead sends it; at most one is in
//     flight, and handleResponse applies only the answer whose token matches
//     it (finishRead). The slot frees when the answer, a rejection, a
//     transport failure or the request timeout arrives.
//  2. When the client loses the host, reconnects, or is told to
//     resynchronize, invalidateReads discards the answer to the read in
//     flight, drops every custody state, and owes a snapshot. Nothing is
//     sent again in its place. Only an applied snapshot pays that debt; until
//     then every answered poll asks for one unless one is wanted or in
//     flight.
//  3. Each applied snapshot or list wants the last inspected connection and
//     grant-list connection read again as background reads, and forgets
//     either target whose connection it lacks if it was sent after the
//     target was set (afterRows).
//  4. Grants are kept for the grant-list target only and shown only on its
//     row at the account epoch shown (shownGrants). A grant or revocation the
//     client makes for it discards a grant list of it in flight, merges the
//     returned grant into the kept list, and wants the list again
//     (grantChanged).
//  5. Otherwise an answered poll with no update asks for the list as a
//     background read when the last snapshot or list failed or the idle
//     interval has passed since the last applied one was sent, unless one
//     is wanted or in flight.
//  6. A failed snapshot or list marks the rows as last read until one is
//     applied. An inspection that fails or is not applied drops its
//     connection's custody state. A failed grant list of the target drops
//     its grants and marks them unknown until one is applied.
//  7. A background read (readBackground) goes to applyBackground, which
//     changes only the rows, the custody states and the grants. Any other
//     answer goes to applyResponse. There a list, inspection or grant list
//     that reaches the host leaves the connectivity shown as it was; one
//     that cannot reach it shows the host as lost.
//  8. A read the operator typed is pending (typedPending) until it is
//     answered, fails, or is dropped: its in-flight answer discarded, or the
//     wanted read forgotten because its target changed or disappeared.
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

	// recover is set from a lost host, reconnection or resynchronization
	// until a snapshot is applied. lastRows is when the last applied
	// snapshot or list was sent.
	recover  bool
	lastRows time.Time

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
	return m.sendRead()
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

// invalidateReads runs when the client loses the host, reconnects, or is
// told to resynchronize (rule 2). The answer to the read in flight is
// discarded and nothing is sent in its place, every custody state is
// dropped, and a snapshot is owed until one is applied.
func (m model) invalidateReads() model {
	m.reads.discard, m.reads.recover = true, true
	m.credentialStates = nil
	return m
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
// returned. Only the grant-list target's grants are kept, so a grant of any
// other connection changes nothing, and the returned grant is merged only
// into a list of the target already shown. A grant list of the target in
// flight may have been read before the change, so its answer is discarded
// and the list is wanted again as a background read. A revocation shown is
// kept: the host never revokes a grant back, so an unrevoked grant returned
// after it is the older answer.
func (m model) grantChanged(grant store.ConnectionGrant) model {
	id := grant.ConnectionID
	if id == "" || id != m.reads.grantTarget {
		return m
	}
	if m.reads.inFlight && m.reads.inFlightKind == readGrants && m.reads.inFlightConnection == id {
		m.reads.discard = true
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

// applyBackground applies the answer to a background read (rule 7): only
// the connection rows, the custody states and the grant list. A failure sets
// no notice; readDone records what it leaves unknown.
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

// readDone keeps the records rules 2, 3 and 6 need after the answer to a
// read of kind for connectionID, sent as token at sentAt, was applied:
// failed, or replaced what the read is about (see replaces).
func (m model) readDone(kind readKind, connectionID string, token uint64, sentAt time.Time, failed, replaced bool) model {
	switch kind {
	case readSnapshot, readList:
		if replaced {
			m.reads.rowsFailed = false
			m.reads.recover = m.reads.recover && kind != readSnapshot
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
