package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

// Host shutdown cancels the startup recovery query, then marks interrupted
// attempts and closes the store, all on the store's single connection. A
// cancelled call must not leave an interrupt behind for a later statement or
// touch the connection after it returns. modernc.org/sqlite before v1.42.2
// (cznic/sqlite#241) let its cancellation goroutine pass its done check, lose
// the CPU, and interrupt after the call had returned: the next statement failed
// with "interrupted (9)" and a Close in that window raced the goroutine's read
// of the connection handle. The window is a few instructions wide, so this loop
// catches a regression under CPU load and -race rather than on every run.
func TestCancelledCallLeavesNoInterruptForShutdown(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "thread.db"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1000; i++ {
		cancelled, cancel := context.WithCancel(ctx)
		go cancel()
		if _, err = s.ListSettlementDrives(cancelled); err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled recovery query %d: %v", i, err)
		}
		cancel()
		if err = s.MarkInterrupted(ctx); err != nil {
			t.Fatalf("shutdown write after cancelled query %d: %v", i, err)
		}
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
}
