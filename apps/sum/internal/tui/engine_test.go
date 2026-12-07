package tui

import (
	"strings"
	"testing"
)

func TestApprovedThreadReportsEngineConfigurationWithoutClaimingConnection(t *testing.T) {
	m := model{width: 80, height: 24}
	if view := m.View().Content; !strings.Contains(view, "engine not configured") {
		t.Fatalf("unconfigured view: %s", view)
	}
	m.engineConfigured = true
	if view := m.View().Content; !strings.Contains(view, "engine configured") || strings.Contains(view, "engine connected") {
		t.Fatalf("configured view: %s", view)
	}
}
