package main

import (
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestApprovedAttachWaitsForHostReadiness(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-host-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := host.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { h.Close(); <-done }()
	if err = waitForHost(filepath.Join(dir, "host.sock"), time.Second); err != nil {
		t.Fatal(err)
	}
	if err = waitForHost(filepath.Join(dir, "missing.sock"), 20*time.Millisecond); err == nil {
		t.Fatal("missing host was reported ready")
	}
}
