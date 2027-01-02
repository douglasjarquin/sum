//go:build darwin

package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func TestApprovedSetupAndStartDoNotDuplicateRunningHost(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "sum-service-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	t.Setenv("HOME", root)
	t.Setenv("SUM_STATE_DIR", root)
	t.Setenv("SUM_SERVICE_LABEL", "org.sum.test-duplicate")
	bin := filepath.Join(root, "bin")
	if err = os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "launchctl-invoked")
	if err = exectest.WriteFile(filepath.Join(bin, "launchctl"), []byte("#!/bin/sh\ntouch '"+marker+"'\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	h, err := host.Open(filepath.Join(root, "sum", "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { h.Close(); <-done }()
	if err = run([]string{"host", "setup"}); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("setup while host runs: %v", err)
	}
	if err = run([]string{"host", "start"}); err != nil {
		t.Fatalf("start while host runs: %v", err)
	}
	if _, err = os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("duplicate service operation invoked launchctl: %v", err)
	}
}

func TestApprovedStopHandlesUnloadedServiceAndForegroundHost(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "sum-stop-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	t.Setenv("HOME", root)
	t.Setenv("SUM_STATE_DIR", root)
	t.Setenv("SUM_SERVICE_LABEL", "org.sum.test-stop")
	bin := filepath.Join(root, "bin")
	if err = os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if err = exectest.WriteFile(filepath.Join(bin, "launchctl"), []byte("#!/bin/sh\necho 'No such process' >&2\nexit 3\n"), 0700); err != nil {
		t.Fatal(err)
	}
	agents := filepath.Join(root, "Library", "LaunchAgents")
	if err = os.MkdirAll(agents, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(agents, "org.sum.test-stop.plist"), []byte("<plist/>"), 0600); err != nil {
		t.Fatal(err)
	}
	h, err := host.Open(filepath.Join(root, "sum", "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { h.Close(); <-done }()
	if err = run([]string{"host", "stop"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err = protocol.Call(ctx, filepath.Join(root, "sum", "runtime", "host.sock"), protocol.Request{Command: "status"}); err == nil {
		t.Fatal("foreground host still accepts requests")
	}
}

func TestApprovedStopReportsUnrecognizedHostResponse(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "sum-stop-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	t.Setenv("HOME", root)
	t.Setenv("SUM_STATE_DIR", root)
	t.Setenv("SUM_SERVICE_LABEL", "org.sum.test-stop")
	bin := filepath.Join(root, "bin")
	if err = os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if err = exectest.WriteFile(filepath.Join(bin, "launchctl"), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	agents := filepath.Join(root, "Library", "LaunchAgents")
	if err = os.MkdirAll(agents, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(agents, "org.sum.test-stop.plist"), []byte("<plist/>"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "sum", "runtime")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(dir, "host.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, e := listener.Accept()
		if e != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("{\"version\":999}\n"))
	}()
	if err = run([]string{"host", "stop"}); err == nil {
		t.Fatal("unrecognized host response was reported as a successful stop")
	}
	<-done
}
