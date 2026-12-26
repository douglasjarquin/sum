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
// What the client shows of a connection comes from four reads: a snapshot, a
// connection list, an inspection, and a grant list. The host serves
// concurrent requests independently, so two of these in flight together can
// be answered in either order whatever order they were sent in, and the
// older answer can undo the newer one. The client keeps these rules:
//
//  1. At most one of these reads is in flight, and only the answer to that
//     one is applied, so answers are applied in the order the host read
//     them. wantRead is the only way to ask for one, and sendRead the only
//     place that sends one.
//  2. An answer to a read sent before the client lost the host, reconnected,
//     or was told to resynchronize is not applied (see invalidate).
//  3. What the client wants read is intent, not a queue: each kind of read is
//     wanted or not, and the operator's latest inspection and grant-list
//     targets are remembered. Every snapshot or list the client applies
//     replaces the rows and custody those targets describe, so it makes the
//     targets wanted again; a target is forgotten only when an applied
//     snapshot or list no longer has its connection.
//  4. The grant list shown belongs to the grant-list target: an answer for
//     any other connection is not applied, and the list is shown only on that
//     connection's row, filtered to the account epoch shown (see
//     renderConnections).
//  5. A grant or revocation the client makes discards a grant list of that
//     connection in flight, which may have been read before it, and makes
//     the list wanted again.
//  6. A refresh is owed from a lost host, a reconnection, a resynchronization,
//     a failed snapshot, or the idle interval until a snapshot is applied;
//     each answered poll asks for a snapshot while one is owed and none is
//     wanted or in flight, so a failed snapshot is asked for again at the
//     next poll, never in a tight loop.
//  7. The idle interval is measured from when the last applied snapshot was
//     sent, so what an open, connected client shows is re-read at most about
//     that interval plus one poll after it was read; the grant-list target is
//     re-read with every snapshot.
//  8. The read in flight always ends: its answer, a rejection, a transport
//     failure, and the request timeout all reach handleResponse, which frees
//     the slot. Wanted reads are taken in turn after the kind last sent, so
//     each is sent within three other reads; mutations never wait for a read.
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

// idleRefreshInterval is how long after the last applied snapshot was sent
// a refresh is owed. A snapshot reports each connection's health from its
// credential custody, which can change with no store update: an access token
// expires, or the health write that would have said so failed.
const idleRefreshInterval = time.Minute

type connectionReads struct {
	wanted        [readKinds]bool
	inspectTarget string
	grantTarget   string

	// inFlight is set while a read is in flight; token identifies it, and its
	// answer carries the same token. discard is set when an event makes its
	// answer unusable. sentAt is when it was sent, and last the kind of the
	// last read sent.
	inFlight           bool
	inFlightKind       readKind
	inFlightConnection string
	token              uint64
	discard            bool
	sentAt             time.Time
	last               readKind

	// owed is set until a snapshot is applied; lastSnapshot is when the last
	// applied snapshot was sent.
	owed         bool
	lastSnapshot time.Time
}

func (m model) now() time.Time {
	if m.clock != nil {
		return m.clock()
	}
	return time.Now()
}

// wantRead asks for a connection-state read and sends one if none is in
// flight. An inspection or grant list makes connectionID that read's target.
func (m model) wantRead(kind readKind, connectionID string) (model, tea.Cmd) {
	switch kind {
	case readInspection:
		m.reads.inspectTarget = connectionID
	case readGrants:
		if connectionID != m.reads.grantTarget {
			m.reads.grantTarget = connectionID
			m.connectionGrants, m.grantsFor = nil, ""
		}
	}
	m.reads.wanted[kind] = true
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
		m.reads.wanted[kind] = false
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
		m.reads.inFlight, m.reads.inFlightKind, m.reads.inFlightConnection = true, kind, req.ConnectionID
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
// the client loses the host, reconnects, or is told to resynchronize.
func (r connectionReads) invalidate() connectionReads {
	r.discard = true
	r.owed = true
	return r
}

// snapshotPending reports whether a snapshot is wanted, or in flight with an
// answer that will be applied.
func (r connectionReads) snapshotPending() bool {
	return r.wanted[readSnapshot] || (r.inFlight && r.inFlightKind == readSnapshot && !r.discard)
}

// inspecting reports whether an inspection of connectionID is wanted or in
// flight.
func (r connectionReads) inspecting(connectionID string) bool {
	if connectionID == "" || connectionID != r.inspectTarget {
		return false
	}
	return r.wanted[readInspection] || (r.inFlight && r.inFlightKind == readInspection && r.inFlightConnection == connectionID && !r.discard)
}

// afterRows runs when a snapshot or list replaces the shown rows. It forgets
// a target whose connection is gone and wants the others read again.
func (m model) afterRows() model {
	shown := func(id string) bool {
		return slices.ContainsFunc(m.connections, func(connection store.Connection) bool { return connection.ConnectionID == id })
	}
	if target := m.reads.inspectTarget; target != "" {
		if shown(target) {
			m.reads.wanted[readInspection] = true
		} else {
			m.reads.inspectTarget, m.reads.wanted[readInspection] = "", false
		}
	}
	if target := m.reads.grantTarget; target != "" {
		if shown(target) {
			m.reads.wanted[readGrants] = true
		} else {
			m.reads.grantTarget, m.reads.wanted[readGrants] = "", false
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
	return m
}

// grantChanged applies the grant a grant or revocation the client made
// returned. A grant list of its connection in flight may have been read
// before the change, so its answer is discarded and the list is wanted again.
func (m model) grantChanged(grant store.ConnectionGrant) model {
	id := grant.ConnectionID
	if m.reads.inFlight && m.reads.inFlightKind == readGrants && m.reads.inFlightConnection == id {
		m.reads.discard = true
	}
	if m.grantsFor == id {
		grants := slices.Clone(m.connectionGrants)
		if index := slices.IndexFunc(grants, func(shown store.ConnectionGrant) bool { return shown.GrantID == grant.GrantID }); index >= 0 {
			grants[index] = grant
		} else {
			grants = append(grants, grant)
		}
		m.connectionGrants = grants
	}
	if m.reads.grantTarget == id {
		m.reads.wanted[readGrants] = true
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
