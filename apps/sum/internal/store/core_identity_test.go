package store

import "testing"

func TestApprovedTerminalEvidenceRequiresTheOriginalCore(t *testing.T) {
	intent := WorkIntent{Name: "sum-aaaaaaaaaaaaaaaaaaaaaaaaaa", OriginalHost: "local", OriginalCoreID: "core-1", OriginalCoreGeneration: 1, Address: "t9", Ordinal: 1}
	terminal := ListedTerminal{Address: "t9", Name: intent.Name, CoreID: "core-1", CoreGeneration: 1, TaskID: 1, Attempt: 1, Terminal: true}
	if !TerminalIdentityMatches(intent, 1, terminal) {
		t.Fatal("schema-shaped evidence from the original core was refused")
	}
	wrong := terminal
	wrong.CoreID = "core-2"
	if TerminalIdentityMatches(intent, 1, wrong) {
		t.Fatal("a different core qualified")
	}
	wrong = terminal
	wrong.CoreGeneration = 2
	if TerminalIdentityMatches(intent, 1, wrong) {
		t.Fatal("a different protocol generation qualified")
	}
	legacy := intent
	legacy.OriginalCoreID = ""
	legacy.OriginalCoreGeneration = 0
	if TerminalIdentityMatches(legacy, 1, terminal) {
		t.Fatal("later core identity qualified a pre-upgrade intent")
	}
	wrong = terminal
	wrong.Host = "elsewhere"
	if TerminalIdentityMatches(intent, 1, wrong) {
		t.Fatal("a contradictory host qualified")
	}
}
