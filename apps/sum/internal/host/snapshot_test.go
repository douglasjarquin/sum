package host

import (
	"context"
	"fmt"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestApprovedConcurrentSnapshotAndSendAreConsistent(t *testing.T) {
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
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		start := make(chan struct{})
		var wg sync.WaitGroup
		var snap protocol.Response
		var sendErr, snapErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, sendErr = protocol.Call(ctx, socket, protocol.Request{Command: "send", Space: "work", RequestID: fmt.Sprintf("send-%d", i), Text: "Inspect the build"})
		}()
		go func() {
			defer wg.Done()
			<-start
			snap, snapErr = protocol.Call(ctx, socket, protocol.Request{Command: "snapshot", Space: "work"})
		}()
		close(start)
		wg.Wait()
		if sendErr != nil || snapErr != nil {
			t.Fatalf("send=%v snapshot=%v", sendErr, snapErr)
		}
		if snap.Snapshot == nil || snap.Snapshot.Sequence != int64(len(snap.Snapshot.Messages)) {
			t.Fatalf("inconsistent snapshot: %+v", snap)
		}
	}
}
