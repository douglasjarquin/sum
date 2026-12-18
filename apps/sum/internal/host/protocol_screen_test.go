package host

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func TestReadWorkerWirePreservesEmptyScreenPresence(t *testing.T) {
	core, h, req, task := containedSocketLaunchFixture(t)
	ctx := context.Background()
	const now int64 = 1700000000000
	if _, err := h.launchWorker(ctx, req, now, ""); err != nil {
		t.Fatalf("launch for empty read wire evidence: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	t.Cleanup(func() {
		_ = h.Close()
		<-done
	})
	socket := filepath.Join(h.runtimeDir, "host.sock")
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	request := protocol.Request{Version: protocol.Version, Command: "read-worker", Space: "work", TaskID: task.ID}
	if err = json.NewEncoder(conn).Encode(request); err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err = json.NewDecoder(conn).Decode(&wire); err != nil {
		t.Fatal(err)
	}
	rawScreen, ok := wire["screen"]
	if !ok {
		t.Fatalf("successful empty read-worker omitted screen on the wire: %v", wire)
	}
	var screen string
	if err = json.Unmarshal(rawScreen, &screen); err != nil || screen != "" {
		t.Fatalf("wire screen %s error %v", rawScreen, err)
	}
	response, err := protocol.Call(ctx, socket, protocol.Request{Command: "read-worker", Space: "work", TaskID: task.ID})
	if err != nil {
		t.Fatalf("empty read-worker response was refused: %v", err)
	}
	if response.Screen == nil || *response.Screen != "" {
		t.Fatalf("empty read-worker screen was not preserved: %+v", response.Screen)
	}
	core.mu.Lock()
	core.screen = "non-empty screen"
	core.mu.Unlock()
	response, err = protocol.Call(ctx, socket, protocol.Request{Command: "read-worker", Space: "work", TaskID: task.ID})
	if err != nil || response.Screen == nil || *response.Screen != "non-empty screen" {
		t.Fatalf("non-empty read-worker screen response=%+v error=%v", response.Screen, err)
	}
}
