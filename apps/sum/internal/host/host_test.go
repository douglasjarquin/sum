package host

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func TestApprovedTwoClientsRetryAndResnapshot(t *testing.T) {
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
	c1, err := net.Dial("unix", filepath.Join(dir, "host.sock"))
	if err != nil {
		t.Fatal(err)
	}
	c2, err := net.Dial("unix", filepath.Join(dir, "host.sock"))
	if err != nil {
		t.Fatal(err)
	}
	call := func(c net.Conn, r protocol.Request) protocol.Response {
		t.Helper()
		if err := json.NewEncoder(c).Encode(r); err != nil {
			t.Fatal(err)
		}
		var out protocol.Response
		if err := json.NewDecoder(c).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	send := protocol.Request{Version: protocol.Version, Command: "send", Space: "work", RequestID: "send-1", Text: "Inspect the build"}
	first := call(c1, send)
	again := call(c2, send)
	if first.Error != "" || again.Error != "" || first.Receipt == nil || again.Receipt == nil || *first.Receipt != *again.Receipt {
		t.Fatalf("receipts: %+v %+v", first, again)
	}
	snapshot := call(c2, protocol.Request{Version: protocol.Version, Command: "snapshot", Space: "work"})
	if snapshot.Snapshot == nil || snapshot.Snapshot.Sequence != first.Receipt.Sequence || len(snapshot.Snapshot.Messages) != 1 || snapshot.Snapshot.Messages[0].Text != send.Text {
		t.Fatalf("snapshot: %+v", snapshot)
	}
	c1.Close()
	c2.Close()
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
