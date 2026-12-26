package tui

import (
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests pin what the fifth independent review found the docs must say
// about a grant change the client makes, on the model alone, with readHost
// standing in for the host.

// Review 5 finding P2 2 (the reviewer's TestReviewOtherGrant): a grant list
// discarded by a revocation the client made keeps the merged list, without
// `Grants unknown`, until the grant read after the change refreshes it. A
// revocation made elsewhere shows only then.
func TestAGrantChangeDiscardKeepsTheMergedListUntilReadAgain(t *testing.T) {
	first := store.ConnectionGrant{GrantID: "cg_1", ConnectionID: "cn_a", AccountEpoch: "ae_1"}
	second := store.ConnectionGrant{GrantID: "cg_2", ConnectionID: "cn_a", AccountEpoch: "ae_1"}
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.grants["cn_a"] = []store.ConnectionGrant{first, second}
	m := readsClientOn(t, h, "cn_a")
	m, _ = m.wantRead(readGrants, "cn_a")
	if m = h.serve(t, m); !strings.HasPrefix(grantLine(m, first), "Grant live ") || !strings.HasPrefix(grantLine(m, second), "Grant live ") {
		t.Fatalf("setup: the grants are not shown:\n%s", m.View().Content)
	}
	revokedElsewhere := second
	revokedElsewhere.RevokedAt = 1
	h.grants["cn_a"] = []store.ConnectionGrant{first, revokedElsewhere}
	m, _ = m.wantRead(readGrants, "cn_a")
	held := h.answer(t, m)
	revoked := first
	revoked.RevokedAt = 2
	h.grants["cn_a"] = []store.ConnectionGrant{revoked, revokedElsewhere}
	m = update(t, m, response{command: "revoke-connection-grant", connectionID: "cn_a", mutation: true, interactive: true, value: protocol.Response{ConnectionGrant: &revoked}})
	m = update(t, m, held)
	if surface := m.View().Content; !strings.HasPrefix(grantLine(m, first), "Grant revoked ") || !strings.HasPrefix(grantLine(m, second), "Grant live ") || strings.Contains(surface, "Grants unknown") {
		t.Fatalf("the discard did not keep the merged list:\n%s", surface)
	}
	if m = h.serve(t, m); !strings.HasPrefix(grantLine(m, second), "Grant revoked ") || !strings.HasPrefix(grantLine(m, first), "Grant revoked ") {
		t.Fatalf("the grant read after the change did not refresh the list:\n%s", m.View().Content)
	}
}

// Review 5 finding P2 2 (the reviewer's TestReviewTargetRead): a grant change
// on another connection than the grant-list target asks for no grant read;
// only the change's snapshot is wanted, and the target's grants are read
// after the next snapshot or list the client applies.
func TestAGrantChangeOnAnotherConnectionReadsTheTargetOnlyAfterRows(t *testing.T) {
	grant := store.ConnectionGrant{GrantID: "cg_a", ConnectionID: "cn_a", AccountEpoch: "ae_1"}
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"), row("cn_b", "ae_1", "active", "ready"))
	h.grants["cn_b"] = []store.ConnectionGrant{{GrantID: "cg_b", ConnectionID: "cn_b", AccountEpoch: "ae_1"}}
	m := readsClientOn(t, h, "cn_b")
	m, _ = m.wantRead(readGrants, "cn_b")
	m = h.serve(t, m)
	revoked := grant
	revoked.RevokedAt = 1
	h.fail["snapshot"] = &protocol.Rejection{Message: "database is locked"}
	m = update(t, m, response{command: "revoke-connection-grant", connectionID: "cn_a", mutation: true, interactive: true, value: protocol.Response{ConnectionGrant: &revoked}})
	if !m.reads.inFlight || m.reads.inFlightKind != readSnapshot || m.reads.wanted[readGrants] {
		t.Fatalf("the change asked for more than its snapshot (reads %+v)", m.reads)
	}
	if m = update(t, m, h.answer(t, m)); m.reads.inFlight || m.reads.wanted[readGrants] {
		t.Fatalf("the rejected snapshot was followed by a grant read (reads %+v)", m.reads)
	}
	delete(h.fail, "snapshot")
	m, _ = m.wantRead(readList, "")
	if m = update(t, m, h.answer(t, m)); !m.reads.inFlight || m.reads.inFlightKind != readGrants || m.reads.inFlightConnection != "cn_b" {
		t.Fatalf("the applied list did not read the target's grants (reads %+v)", m.reads)
	}
}
