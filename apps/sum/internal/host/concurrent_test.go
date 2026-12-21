package host

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func TestApprovedConcurrentDuplicateSends(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "sum-host-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { h.Close(); <-done }()
	socket := filepath.Join(dir, "host.sock")
	for n := 0; n < 10; n++ {
		req := protocol.Request{Command: "send", Space: "work", RequestID: string(rune('a' + n)), Text: "Investigate the build"}
		var responses [2]protocol.Response
		var errs [2]error
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range 2 {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				responses[i], errs[i] = protocol.Call(context.Background(), socket, req)
			}(i)
		}
		close(start)
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		if responses[0].Receipt == nil || responses[1].Receipt == nil || *responses[0].Receipt != *responses[1].Receipt {
			t.Fatalf("different receipts: %+v", responses)
		}
	}
	snap, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Snapshot == nil || len(snap.Snapshot.Messages) != 10 || snap.Snapshot.Sequence != 10 {
		t.Fatalf("snapshot: %+v", snap)
	}
}
