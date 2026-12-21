package host

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func TestApprovedHostOwnershipAndStop(t *testing.T) {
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
	if other, err := Open(dir); err == nil {
		other.Close()
		h.Close()
		t.Fatal("second host acquired the lock")
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	c, err := net.Dial("unix", filepath.Join(dir, "host.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err = json.NewEncoder(c).Encode(protocol.Request{Version: protocol.Version, Command: "status"}); err != nil {
		t.Fatal(err)
	}
	var response protocol.Response
	if err = json.NewDecoder(c).Decode(&response); err != nil || response.Error != "" {
		t.Fatalf("status: %+v %v", response, err)
	}
	if response.HostPID != os.Getpid() || response.HostStartedAt <= 0 {
		t.Fatalf("status missing host identity diagnostics: %+v", response)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if err = json.NewDecoder(c).Decode(&response); err == nil {
		t.Fatal("client remained connected after stop")
	}
	next, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = next.Close(); err != nil {
		t.Fatal(err)
	}
}
