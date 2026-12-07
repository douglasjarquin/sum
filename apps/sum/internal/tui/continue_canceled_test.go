package tui

import (
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	"testing"
)

func TestApprovedCanceledContinuationCanBeOfferedAgain(t *testing.T) {
	m := model{attempts: []store.Attempt{{ID: 1, State: "uncertain"}, {ID: 2, ParentAttemptID: 1, State: "canceled"}}}
	if got := m.continuableAttempt(); got != 1 {
		t.Fatalf("continuable attempt: %d", got)
	}
}
