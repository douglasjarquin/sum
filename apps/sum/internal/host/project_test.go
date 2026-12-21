package host

import (
	"context"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedProjectRemainsScopedAndRevisionBound(t *testing.T) {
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
	root := t.TempDir()
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	save := protocol.Request{Command: "save-project", Space: "work", RequestID: "project-1", Name: "app", Root: root}
	if _, err = protocol.Call(ctx, socket, save); err != nil {
		t.Fatal(err)
	}
	if _, err = protocol.Call(ctx, socket, save); err != nil {
		t.Fatal(err)
	}
	stale := save
	stale.RequestID = "project-2"
	stale.Root = t.TempDir()
	if _, err = protocol.Call(ctx, socket, stale); err == nil {
		t.Fatal("stale project update was accepted")
	}
	listed, err := protocol.Call(ctx, socket, protocol.Request{Command: "list-projects", Space: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Projects) != 1 || listed.Projects[0].Root != root || listed.Projects[0].Revision != 1 {
		t.Fatalf("projects: %+v", listed.Projects)
	}
	other, err := protocol.Call(ctx, socket, protocol.Request{Command: "list-projects", Space: "other"})
	if err != nil {
		t.Fatal(err)
	}
	if len(other.Projects) != 0 {
		t.Fatalf("project crossed space: %+v", other.Projects)
	}
}
