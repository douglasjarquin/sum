package tui

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow the schedules of the first independent review of the
// ordered reads, on the model alone: readHost stands in for the host and
// answers whatever read the client has in flight from what it holds at that
// moment, so a test decides what the host had read by when it answers.

type readHost struct {
	sequence    int64
	connections []store.Connection
	custody     map[string]string
	grants      map[string][]store.ConnectionGrant
	results     []store.Result
	board       *store.Board
	routines    []store.RoutineView
	questions   []store.ProviderQuestion
	// truncated says the snapshot's results are the newest only; memory,
	// skills, projects and views are carried by the snapshot when set.
	truncated bool
	memory    []store.Memory
	skills    []store.SkillSource
	projects  []store.Project
	views     []store.View
	// fail makes the host answer every read of a command with an error.
	fail map[string]error
}

func newReadHost(connections ...store.Connection) *readHost {
	return &readHost{sequence: 1, connections: connections, custody: map[string]string{}, grants: map[string][]store.ConnectionGrant{}, fail: map[string]error{}}
}

// answer is the host's answer to the read m has in flight, sent in the
// store history m is in now. It carries no known sequence, which the
// client's request stamps (request), so a snapshot below what the client
// knew is not taken as a replacement here: tests of that use the requests
// the client sends (storeHost).
func (h *readHost) answer(t *testing.T, m model) response {
	t.Helper()
	if !m.reads.inFlight {
		t.Fatal("no read is in flight")
	}
	kind, id := m.reads.inFlightKind, m.reads.inFlightConnection
	msg := response{command: readCommands[kind], connectionID: id, readToken: m.reads.token, history: m.history, losses: m.reads.losses, operator: m.reads.inFlightOrigin == readTyped}
	if err := h.fail[msg.command]; err != nil {
		msg.err = err
		return msg
	}
	rows := append([]store.Connection{}, h.connections...)
	switch kind {
	case readSnapshot:
		msg.value.Snapshot = &store.Snapshot{Sequence: h.sequence, Connections: rows, Results: append([]store.Result{}, h.results...), ResultsTruncated: h.truncated, Board: h.board, Routines: append([]store.RoutineView{}, h.routines...), ProviderQuestions: append([]store.ProviderQuestion{}, h.questions...), Memory: slices.Clone(h.memory), SkillSources: slices.Clone(h.skills), Projects: slices.Clone(h.projects), Views: slices.Clone(h.views)}
	case readList:
		msg.value.Connections = rows
	case readInspection:
		for _, connection := range rows {
			if connection.ConnectionID == id {
				msg.value.Connection, msg.value.CredentialState = &connection, h.custody[id]
			}
		}
		if msg.value.Connection == nil {
			msg.err = &protocol.Rejection{Message: "connection not found"}
		}
	case readGrants:
		msg.value.ConnectionGrants = append([]store.ConnectionGrant{}, h.grants[id]...)
	}
	return msg
}

// serve answers every read m sends until none is in flight, and every read
// of the saved view its results show that the client sends meanwhile
// (readView), from what the host holds when it answers.
func (h *readHost) serve(t *testing.T, m model) model {
	t.Helper()
	m, _ = h.serveCounting(t, m)
	return m
}

// serveCounting is serve, and counts the snapshots it answers.
func (h *readHost) serveCounting(t *testing.T, m model) (model, int) {
	t.Helper()
	snapshots := 0
	type viewRead struct {
		req  response
		name string
	}
	var views []viewRead
	for range 16 {
		var msg tea.Msg
		switch {
		case m.reads.inFlight:
			if m.reads.inFlightKind == readSnapshot {
				snapshots++
			}
			msg = h.answer(t, m)
		case len(views) > 0:
			msg, views = h.view(views[0].req, views[0].name), views[1:]
		default:
			return m, snapshots
		}
		next, cmd := m.Update(msg)
		m = next.(model)
		for _, req := range rereads(sentBy(cmd)) {
			views = append(views, viewRead{req, m.choice.name})
		}
	}
	t.Fatalf("the client kept sending reads (reads %+v, view %+v)", m.reads, m.choice)
	return m, snapshots
}

// view is the host's answer to req, a read of saved view name: the view,
// its filter from the views the host holds or, for the summaries and notes
// views, from their kinds, and its results, oldest first.
func (h *readHost) view(req response, name string) response {
	if err := h.fail["open-view"]; err != nil {
		req.err = err
		return req
	}
	view := store.View{Name: name, KindFilter: viewKinds[name]}
	if i := slices.IndexFunc(h.views, func(saved store.View) bool { return saved.Name == name }); i >= 0 {
		view = h.views[i]
	}
	shown := slices.DeleteFunc(slices.Clone(h.results), func(result store.Result) bool { return result.Kind != view.KindFilter })
	slices.SortFunc(shown, func(a, b store.Result) int { return int(a.ID - b.ID) })
	req.err, req.value = nil, protocol.Response{View: &view, Results: shown}
	return req
}

// typeCommand submits text from the composer.
func typeCommand(t *testing.T, m model, text string) (model, tea.Cmd) {
	t.Helper()
	m.input.SetValue(text)
	return m.submitComposer()
}

// readsClientOn is a client focused on focus that has applied the host's
// snapshot.
func readsClientOn(t *testing.T, h *readHost, focus string) model {
	t.Helper()
	m := readsClient()
	m.selectedConnectionID = focus
	m, _ = m.snapshot()
	return h.serve(t, m)
}

// otherThanConnectionState prints m without what a background read may
// change, so two models compare by everything else they hold. It prints
// what every pointer, slice, map and interface holds, not where, so a
// change made in place to anything the model reaches shows.
func otherThanConnectionState(m model) string {
	m.connections, m.credentialStates, m.connectionGrants, m.grantsFor = nil, nil, nil, ""
	m.reads = connectionReads{}
	m.written.log = nil
	m.clock = nil
	var b strings.Builder
	printValue(&b, reflect.ValueOf(m), map[uintptr]bool{})
	return b.String()
}

// printValue prints v's value into b, following pointers; on reaches the
// pointers being printed, so a cycle prints once.
func printValue(b *strings.Builder, v reflect.Value, on map[uintptr]bool) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			b.WriteString("nil")
			return
		}
		if on[v.Pointer()] {
			b.WriteString("<cycle>")
			return
		}
		on[v.Pointer()] = true
		b.WriteString("&")
		printValue(b, v.Elem(), on)
		delete(on, v.Pointer())
	case reflect.Interface:
		if v.IsNil() {
			b.WriteString("nil")
			return
		}
		b.WriteString(v.Elem().Type().String())
		printValue(b, v.Elem(), on)
	case reflect.Struct:
		b.WriteString(v.Type().String() + "{")
		for i := range v.NumField() {
			b.WriteString(v.Type().Field(i).Name + ":")
			printValue(b, v.Field(i), on)
			b.WriteString(" ")
		}
		b.WriteString("}")
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.IsNil() {
			b.WriteString("nil")
			return
		}
		b.WriteString("[")
		for i := range v.Len() {
			printValue(b, v.Index(i), on)
			b.WriteString(" ")
		}
		b.WriteString("]")
	case reflect.Map:
		if v.IsNil() {
			b.WriteString("nil")
			return
		}
		var entries []string
		for iter := v.MapRange(); iter.Next(); {
			var entry strings.Builder
			printValue(&entry, iter.Key(), on)
			entry.WriteString(":")
			printValue(&entry, iter.Value(), on)
			entries = append(entries, entry.String())
		}
		slices.Sort(entries)
		b.WriteString("map[" + strings.Join(entries, " ") + "]")
	case reflect.Func, reflect.Chan, reflect.UnsafePointer:
		fmt.Fprintf(b, "%s(nil %t)", v.Kind(), v.IsNil())
	default:
		fmt.Fprintf(b, "%#v", v)
	}
}

func headerLine(m model) string {
	return strings.SplitN(m.View().Content, "\n", 2)[0]
}

// Rule 9: a read the client sends on its own, whether the host answers it,
// rejects it, or cannot be reached, changes the connection rows, custody
// and grants and nothing else: not a saved view's results, a selection,
// a notice, a warning, the busy state, or focus.
func TestABackgroundReadChangesOnlyConnectionState(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	a, b := row("cn_a", "ae_1", "active", "ready"), row("cn_b", "ae_1", "active", "ready")
	grant := store.ConnectionGrant{GrantID: "cg_a", ConnectionID: "cn_a", AccountEpoch: "ae_1"}
	h := newReadHost(a, b)
	h.custody["cn_a"] = "ready"
	h.grants["cn_a"] = []store.ConnectionGrant{grant}
	h.results = []store.Result{{ID: 5, Kind: "summary", Content: "kept"}}
	m := readsClient()
	m.clock = func() time.Time { return now }
	m.selectedConnectionID = "cn_b"
	m, _ = m.snapshot()
	m = h.serve(t, m)
	m, _ = m.wantRead(readInspection, "cn_a")
	m, _ = m.wantRead(readGrants, "cn_a")
	m = h.serve(t, m)
	m, open := chosen(m, response{command: "open-view", value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}, Results: []store.Result{{ID: 5, Kind: "summary", Content: "kept"}}}})
	m = update(t, m, open)
	m.selectedResultID, m.scroll = 5, 3
	m.notice = "Keep this notice"
	m.detachedMutation = "pause-connection was not acknowledged by the host"
	m.busy, m.busyCommand = true, "resume-connection"

	revoked := grant
	revoked.RevokedAt = 9
	h.connections = []store.Connection{row("cn_a", "ae_1", "active", "expired")}
	h.custody["cn_a"] = "expired"
	h.grants["cn_a"] = []store.ConnectionGrant{revoked}
	h.results = []store.Result{{ID: 9, Kind: "note", Content: "outside the view"}, {ID: 5, Kind: "summary", Content: "kept"}}
	h.sequence = 2
	for _, round := range []struct {
		name string
		fail map[string]error
	}{
		{"answered", nil},
		{"inspection and grants rejected", map[string]error{"inspect-connection": &protocol.Rejection{Message: "database is locked"}, "list-connection-grants": &protocol.Rejection{Message: "database is locked"}}},
		{"inspection and grants unreachable", map[string]error{"inspect-connection": errors.New("connection refused"), "list-connection-grants": errors.New("connection refused")}},
		{"rows rejected", map[string]error{"snapshot": &protocol.Rejection{Message: "database is locked"}, "list-connections": &protocol.Rejection{Message: "database is locked"}}},
		{"rows unreachable", map[string]error{"snapshot": errors.New("connection refused"), "list-connections": errors.New("connection refused")}},
		{"answered after the failures", nil},
	} {
		h.fail = round.fail
		now = now.Add(idleRefreshInterval)
		before := otherThanConnectionState(m)
		m = h.serve(t, update(t, m, emptyPoll()))
		if after := otherThanConnectionState(m); after != before {
			t.Fatalf("%s: the idle refresh changed more than connection state:\nbefore %s\nafter  %s", round.name, before, after)
		}
	}
	m.selectedConnectionID = "cn_a"
	if !strings.Contains(m.View().Content, "cn_a · health expired · status active · notion") || !strings.HasPrefix(grantLine(m, grant), "Grant revoked ") {
		t.Fatalf("the background reads did not update connection state:\n%s", m.View().Content)
	}
}

// Review finding P2 2: an idle client with a saved view open keeps the
// view's filtered results and the selected result; the idle refresh reads
// only the connection rows.
func TestAnIdlePollKeepsASavedViewsFilteredResults(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.results = []store.Result{{ID: 1, Kind: "summary", Content: "old summary"}}
	m := readsClient()
	m.clock = func() time.Time { return now }
	m, _ = m.snapshot()
	m = h.serve(t, m)
	m.surface = "Results"
	filtered := []store.Result{{ID: 1, Kind: "summary", Content: "old summary"}}
	m, open := chosen(m, response{command: "open-view", value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}, Results: filtered}})
	m = update(t, m, open)
	m.selectedResultID = 1
	h.results = []store.Result{{ID: 2, Kind: "note", Content: "a note"}, {ID: 3, Kind: "note", Content: "another note"}}
	h.sequence = 2
	now = now.Add(idleRefreshInterval)
	m = h.serve(t, update(t, m, emptyPoll()))
	if len(m.results) != 1 || m.results[0].ID != 1 || m.view == nil || m.view.KindFilter != "summary" || m.selectedResultID != 1 {
		t.Fatalf("the idle refresh replaced the view's results: results %+v view %+v selected %d", m.results, m.view, m.selectedResultID)
	}
	if surface := m.View().Content; strings.Contains(surface, "a note") {
		t.Fatalf("the idle refresh shows results outside the view's filter:\n%s", surface)
	}
}

// Review finding P2 1: a snapshot or list the host read before a
// connection existed never cancels a grant list the operator asked for
// that connection after it was sent; the grant list is read and shown.
func TestAnEarlierRowReadNeverForgetsALaterTarget(t *testing.T) {
	for _, kind := range []readKind{readSnapshot, readList} {
		t.Run(readCommands[kind], func(t *testing.T) {
			a, b := row("cn_a", "ae_1", "active", "ready"), row("cn_b", "ae_1", "active", "ready")
			h := newReadHost(a)
			m := readsClientOn(t, h, "cn_a")
			m, _ = m.wantRead(kind, "")
			held := h.answer(t, m)
			grant := store.ConnectionGrant{GrantID: "cg_b", ConnectionID: "cn_b", AccountEpoch: "ae_1"}
			h.connections = append(h.connections, b)
			h.grants["cn_b"] = []store.ConnectionGrant{grant}
			h.sequence = 2
			m, _ = typeCommand(t, m, "/connection-grants cn_b")
			m = update(t, m, held)
			if !m.reads.inFlight || m.reads.inFlightKind != readGrants || m.reads.inFlightConnection != "cn_b" {
				t.Fatalf("the earlier %s cancelled the grant list asked for after it (reads %+v)", readCommands[kind], m.reads)
			}
			m = h.serve(t, m)
			m, _ = m.snapshot()
			m = h.serve(t, m)
			m.selectedConnectionID = "cn_b"
			if line := grantLine(m, grant); !strings.HasPrefix(line, "Grant live ") {
				t.Fatalf("the grant asked for is not shown on its connection:\n%s", m.View().Content)
			}
		})
	}
}

// Review finding P2 3: after a mutation's acknowledgement is lost, the
// recovery snapshot shows the warning, and the reads it makes the client
// send again do not clear it, whichever order their answers arrive in.
func TestAutomaticReadsKeepTheMutationRecoveryWarning(t *testing.T) {
	a := row("cn_a", "ae_1", "active", "ready")
	h := newReadHost(a)
	h.custody["cn_a"] = "ready"
	m := readsClientOn(t, h, "cn_a")
	m = h.serve(t, update(t, m, tea.KeyPressMsg{Code: tea.KeyEnter}))
	m = update(t, m, response{command: "pause-connection", mutation: true, interactive: true, err: errors.New("connection refused")})
	m = update(t, m, emptyPoll())
	m = h.serve(t, m)
	if !strings.Contains(m.notice, "pause-connection was not acknowledged by the host") {
		t.Fatalf("the recovery warning was cleared by the reads after it: notice %q", m.notice)
	}
	if surface := m.View().Content; !strings.Contains(surface, "pause-connection was not acknowledged by the host") {
		t.Fatalf("the recovery warning is not shown:\n%s", surface)
	}
}

// Review finding P2 4: a connection read the operator types shows as
// pending until it is answered, without the busy state, so a mutation can
// still be sent; a background read shows nothing.
func TestATypedReadShowsAsPendingAndABackgroundReadDoesNot(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := readsClient()
	m.clock = func() time.Time { return now }
	m.selectedConnectionID = "cn_a"
	m, _ = m.snapshot()
	m = h.serve(t, m)
	for _, typed := range []string{"/connections", "/connection-grants cn_a"} {
		m, _ = typeCommand(t, m, typed)
		if header := headerLine(m); !strings.Contains(header, "read pending") {
			t.Fatalf("%s shows no pending read: %q", typed, header)
		}
		next, cmd := typeCommand(t, m, "/connection-pause cn_a")
		if cmd == nil || !next.busy {
			t.Fatalf("a mutation waited for %s", typed)
		}
		if m = h.serve(t, m); strings.Contains(headerLine(m), "read pending") {
			t.Fatalf("%s still shows pending after its answer: %q", typed, headerLine(m))
		}
	}
	now = now.Add(idleRefreshInterval)
	if m = update(t, m, emptyPoll()); !m.reads.inFlight || strings.Contains(headerLine(m), "pending") || strings.Contains(headerLine(m), "in flight") {
		t.Fatalf("the idle refresh shows as pending: %q (reads %+v)", headerLine(m), m.reads)
	}
}

// Review finding P2 5: when the host rejects a read of what is shown, the
// client never presents the earlier answer as current: it marks the rows as
// last read, shows custody as unknown, and shows grants as unknown because
// the latest read failed. It asks for the read again only at the next poll (rows) or the
// next applied rows (custody and grants), and shows the fresh answer then.
func TestAFailedReadIsShownStaleUntilARetryApplies(t *testing.T) {
	locked := &protocol.Rejection{Message: "database is locked"}
	t.Run("Grants", func(t *testing.T) {
		now := time.Unix(1_800_000_000, 0)
		grant := store.ConnectionGrant{GrantID: "cg_a", ConnectionID: "cn_a", AccountEpoch: "ae_1"}
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		h.grants["cn_a"] = []store.ConnectionGrant{grant}
		m := readsClient()
		m.clock = func() time.Time { return now }
		m.selectedConnectionID = "cn_a"
		m, _ = m.snapshot()
		m = h.serve(t, m)
		m, _ = m.wantRead(readGrants, "cn_a")
		m = h.serve(t, m)
		revoked := grant
		revoked.RevokedAt = 9
		h.grants["cn_a"] = []store.ConnectionGrant{revoked}
		h.fail["list-connection-grants"] = locked
		h.sequence = 2
		m = h.serve(t, update(t, m, pollResponse{updates: &store.Updates{Items: []store.Update{{Sequence: 2, Kind: "connections"}}}}))
		if surface := m.View().Content; !strings.Contains(surface, "Grants unknown · the latest grant read failed") || grantLine(m, grant) != "" {
			t.Fatalf("a rejected grant list leaves the earlier grants shown as current:\n%s", surface)
		}
		if m = update(t, m, emptyPoll()); m.reads.inFlight {
			t.Fatalf("the rejected grant list was asked for again before rows were applied (reads %+v)", m.reads)
		}
		delete(h.fail, "list-connection-grants")
		now = now.Add(idleRefreshInterval)
		m = h.serve(t, update(t, m, emptyPoll()))
		if line := grantLine(m, grant); !strings.HasPrefix(line, "Grant revoked ") || strings.Contains(m.View().Content, "Grants unknown") {
			t.Fatalf("the grant list read again is not shown as current: %q\n%s", line, m.View().Content)
		}
	})
	t.Run("Inspection", func(t *testing.T) {
		a := row("cn_a", "ae_1", "active", "ready")
		h := newReadHost(a)
		h.custody["cn_a"] = "ready"
		m := readsClientOn(t, h, "cn_a")
		m = h.serve(t, update(t, m, tea.KeyPressMsg{Code: tea.KeyEnter}))
		h.fail["inspect-connection"] = locked
		m = h.serve(t, update(t, m, tea.KeyPressMsg{Code: tea.KeyEnter}))
		if custody := custodyLine(m); custody != custodyNotRead {
			t.Fatalf("a rejected inspection leaves the earlier custody shown as current: %q", custody)
		}
		m, _ = m.wantRead(readList, "")
		if m = h.serve(t, m); custodyLine(m) != custodyNotRead {
			t.Fatalf("a rejected inspection after new rows shows %q", custodyLine(m))
		}
		delete(h.fail, "inspect-connection")
		m, _ = m.wantRead(readList, "")
		if m = h.serve(t, m); custodyLine(m) != "Credential custody state ready" {
			t.Fatalf("the inspection read again is not shown as current: %q", custodyLine(m))
		}
	})
	t.Run("Rows", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := readsClientOn(t, h, "cn_a")
		h.fail["snapshot"] = locked
		h.connections = []store.Connection{row("cn_a", "ae_1", "active", "expired")}
		m, _ = m.snapshot()
		if m = h.serve(t, m); !strings.Contains(m.View().Content, "Connections as last read") {
			t.Fatalf("a rejected snapshot leaves the earlier rows shown as current:\n%s", m.View().Content)
		}
		delete(h.fail, "snapshot")
		if m = h.serve(t, update(t, m, emptyPoll())); strings.Contains(m.View().Content, "Connections as last read") || !strings.Contains(m.View().Content, "health expired") {
			t.Fatalf("the rows read at the next poll are not shown as current:\n%s", m.View().Content)
		}
	})
}

// Review finding P2 7: a grant the client makes on a connection other than
// the grant-list target leaves the target's grants shown on the target and
// shows nothing on the other connection, which the client keeps no grants
// for.
func TestAGrantChangeOnAnotherConnectionLeavesTheShownGrants(t *testing.T) {
	a, b := row("cn_a", "ae_1", "active", "ready"), row("cn_b", "ae_1", "active", "ready")
	shown := store.ConnectionGrant{GrantID: "cg_a", ConnectionID: "cn_a", AccountEpoch: "ae_1"}
	h := newReadHost(a, b)
	h.grants["cn_a"] = []store.ConnectionGrant{shown}
	m := readsClientOn(t, h, "cn_a")
	m, _ = m.wantRead(readGrants, "cn_a")
	m = h.serve(t, m)
	other := store.ConnectionGrant{GrantID: "cg_b", ConnectionID: "cn_b", AccountEpoch: "ae_1", RevokedAt: 9}
	m = update(t, m, response{command: "revoke-connection-grant", mutation: true, interactive: true, value: protocol.Response{ConnectionGrant: &other}})
	m = h.serve(t, m)
	if line := grantLine(m, shown); !strings.HasPrefix(line, "Grant live ") {
		t.Fatalf("a revocation on another connection displaced the shown grants:\n%s", m.View().Content)
	}
	m.selectedConnectionID = "cn_b"
	if surface := m.View().Content; strings.Contains(surface, "Grant ") {
		t.Fatalf("the other connection shows grants the client does not keep:\n%s", surface)
	}
}

// Review finding P3: a grant's creation answer delivered after a grant list
// showed the grant revoked never shows it unrevoked again.
func TestALateGrantAnswerNeverUndoesAShownRevocation(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := readsClientOn(t, h, "cn_a")
	m, _ = m.wantRead(readGrants, "cn_a")
	m = h.serve(t, m)
	created := store.ConnectionGrant{GrantID: "cg_new", ConnectionID: "cn_a", AccountEpoch: "ae_1"}
	ack := response{command: "grant-connection", mutation: true, interactive: true, value: protocol.Response{ConnectionGrant: &created}}
	revoked := created
	revoked.RevokedAt = 9
	h.grants["cn_a"] = []store.ConnectionGrant{revoked}
	h.sequence = 2
	m = h.serve(t, update(t, m, pollResponse{updates: &store.Updates{Items: []store.Update{{Sequence: 2, Kind: "connections"}}}}))
	if line := grantLine(m, created); !strings.HasPrefix(line, "Grant revoked ") {
		t.Fatalf("setup: the revocation is shown as %q", line)
	}
	m = update(t, m, ack)
	if line := grantLine(m, created); !strings.HasPrefix(line, "Grant revoked ") {
		t.Fatalf("the late creation answer shows the revoked grant as %q", line)
	}
}
