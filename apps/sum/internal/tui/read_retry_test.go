package tui

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow the schedules of the fourth independent review of the
// ordered reads, on the model alone, with readHost standing in for the host.

// Review 4 finding P3 2: at 80 columns, with IDs as long as the store makes
// them, a grant line shows whether the grant is revoked, and a connection
// row shows its health.
func TestGrantStateAndHealthFitEightyColumns(t *testing.T) {
	grantID := "cg_0193a5b2-7c4d-7e8f-9a0b-1c2d3e4f5a6b"
	grant := store.ConnectionGrant{GrantID: grantID, ConnectionID: fullID, AccountEpoch: "ae_0193a5b2-7c4d-7e8f-9a0b-1c2d3e4f5a6b", ActionID: "notion.read_page", GrantKind: "standing", RevokedAt: 1}
	h := newReadHost(row(fullID, grant.AccountEpoch, "reauth_required", "reauth_required"))
	h.grants[fullID] = []store.ConnectionGrant{grant}
	m := readsClientOn(t, h, fullID)
	m.width, m.height = 80, 30
	m, _ = m.wantRead(readGrants, fullID)
	m = h.serve(t, m)
	var row, line string
	for _, shown := range strings.Split(m.View().Content, "\n") {
		if lipgloss.Width(shown) > 80 {
			t.Fatalf("a line is wider than 80 columns: %q", shown)
		}
		switch shown = strings.TrimSpace(shown); {
		case strings.HasPrefix(shown, "> "+fullID):
			row = shown
		case strings.HasPrefix(shown, "Grant "):
			line = shown
		}
	}
	if !strings.Contains(row, " · health reauth_required") {
		t.Fatalf("the connection row does not show its health: %q", row)
	}
	if !strings.HasPrefix(line, "Grant revoked · "+grantID) {
		t.Fatalf("the grant line does not show the revocation: %q", line)
	}
}
