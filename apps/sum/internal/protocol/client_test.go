package protocol

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAttachCallRefusesMissingEmptyAndRelativeSocket(t *testing.T) {
	for _, tc := range []struct {
		name   string
		attach string
		socket string
	}{
		{name: "missing", attach: "t3"},
		{name: "empty", attach: "t3", socket: ""},
		{name: "relative", attach: "t3", socket: "relative.sock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "sum-protocol-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			socket := filepath.Join(dir, "host.sock")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				var req Request
				if json.NewDecoder(conn).Decode(&req) != nil {
					return
				}
				response := Response{Version: Version, Attach: tc.attach, AttachSocket: tc.socket}
				_ = json.NewEncoder(conn).Encode(response)
			}()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_, err = Call(ctx, socket, Request{Command: "attach-worker"})
			if err == nil || !strings.Contains(err.Error(), "verified absolute HC attach socket") {
				t.Fatalf("attach response was accepted: %v", err)
			}
		})
	}
}
