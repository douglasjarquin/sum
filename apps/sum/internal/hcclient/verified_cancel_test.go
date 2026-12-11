package hcclient

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestApprovedConnectionCancellationInterruptsUnansweredHello(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "hc-cancel-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "core.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, e := listener.Accept()
		if e == nil {
			accepted <- c
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		c, e := DialVerified(ctx, socket, CoreIdentity{})
		if c != nil {
			_ = c.Close()
		}
		done <- e
	}()
	var peer net.Conn
	select {
	case peer = <-accepted:
	case <-time.After(time.Second):
		t.Fatal("mock did not accept connection")
	}
	defer peer.Close()
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled hello succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("canceled hello remained blocked")
	}
}
