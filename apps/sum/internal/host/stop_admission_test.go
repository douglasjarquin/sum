package host

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func TestApprovedStopClosesAdmissionBeforeAcknowledging(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "sum-stop-")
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
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "stop"}); err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("unix", socket)
	if err == nil {
		conn.Close()
		t.Fatal("listener admitted a connection after stop acknowledgement")
	}
}
