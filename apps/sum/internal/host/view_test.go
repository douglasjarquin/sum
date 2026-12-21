package host

import (
	"context"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestApprovedViewCanBeSavedAndReopened(t *testing.T) {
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
	ctx := context.Background()
	socket := filepath.Join(dir, "host.sock")
	req := protocol.Request{Command: "add-result", Space: "work", RequestID: "result-1", Kind: "markdown", Text: "# Findings", Origin: "thread:1"}
	created, err := protocol.Call(ctx, socket, req)
	if err != nil {
		t.Fatal(err)
	}
	again, err := protocol.Call(ctx, socket, req)
	if err != nil {
		t.Fatal(err)
	}
	if created.Result == nil || again.Result == nil || !reflect.DeepEqual(*created.Result, *again.Result) {
		t.Fatalf("duplicate result: %+v %+v", created, again)
	}
	saved, err := protocol.Call(ctx, socket, protocol.Request{Command: "save-view", Space: "work", RequestID: "view-1", Name: "reports", Kind: "markdown"})
	if err != nil {
		t.Fatal(err)
	}
	if saved.View == nil || saved.View.Revision != 1 {
		t.Fatalf("view: %+v", saved)
	}
	opened, err := protocol.Call(ctx, socket, protocol.Request{Command: "open-view", Space: "work", Name: "reports"})
	if err != nil {
		t.Fatal(err)
	}
	if opened.View == nil || len(opened.Results) != 1 || opened.Results[0].Content != "# Findings" {
		t.Fatalf("opened: %+v", opened)
	}
}
