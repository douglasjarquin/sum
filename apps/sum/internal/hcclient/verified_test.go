package hcclient

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestVerifiedConnectionRejectsWrongCoreAndDoesNotReplayDisconnect(t *testing.T) {
	for _, tc := range []struct {
		name, expected string
		disconnect     bool
		wantCall       bool
	}{
		{"wrong core", "other-core", false, false},
		{"lost run reply", "core-1", true, true},
		{"schema shaped get", "core-1", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("", "hct-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			socket := filepath.Join(dir, "hc.sock")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			seen := make(chan string, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					seen <- "accept-error"
					return
				}
				defer conn.Close()
				dec := json.NewDecoder(conn)
				enc := json.NewEncoder(conn)
				var hello struct {
					ID     int    `json:"id"`
					Method string `json:"method"`
				}
				if dec.Decode(&hello) != nil || hello.Method != "hello" {
					seen <- "bad-hello"
					return
				}
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": hello.ID, "result": map[string]any{"generation": 1, "version": "0.1.17", "methods": []string{"terminal.get", "terminal.run"}, "core": map[string]any{"id": "core-1"}}})
				var request struct {
					ID     int    `json:"id"`
					Method string `json:"method"`
				}
				if dec.Decode(&request) != nil {
					seen <- "no-call"
					return
				}
				seen <- request.Method
				if tc.disconnect {
					return
				}
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": map[string]any{"address": "t7", "cwd": "/work/repo", "state": "live", "name": "worker", "labels": map[string]string{"sum_task": "1", "sum_attempt": "1"}}})
			}()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			expected := CoreIdentity{ID: tc.expected, Generation: 1}
			c, err := DialVerified(ctx, socket, expected)
			if !tc.wantCall {
				if err == nil {
					c.Close()
					t.Fatal("accepted wrong core")
				}
				if got := <-seen; got != "no-call" {
					t.Fatalf("unexpected operation: %s", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			method := "terminal.get"
			params := map[string]any{"terminal": "t7"}
			if tc.disconnect {
				method = "terminal.run"
				params = map[string]any{"argv": []string{"echo", "hello"}}
			}
			var result struct {
				Address string `json:"address"`
				Cwd     string `json:"cwd"`
			}
			err = c.Call(expected, method, params, &result)
			if got := <-seen; got != method {
				t.Fatalf("got call %q", got)
			}
			if tc.disconnect {
				if err == nil {
					t.Fatal("lost reply treated as success")
				}
				return
			}
			if err != nil || result.Address != "t7" || result.Cwd != "/work/repo" {
				t.Fatalf("result %+v, error %v", result, err)
			}
			if err = c.Call(expected, "terminal.get", map[string]any{"terminal": "other/t7"}, &result); err == nil {
				t.Fatal("accepted unbound remote terminal")
			}
		})
	}
}

func TestVerifiedConnectionRejectsFramedDowngrade(t *testing.T) {
	dir, err := os.MkdirTemp("", "hct-framed-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "hc.sock")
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
		dec := json.NewDecoder(conn)
		enc := json.NewEncoder(conn)
		var hello struct {
			ID int `json:"id"`
		}
		if dec.Decode(&hello) != nil {
			return
		}
		_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": hello.ID, "result": map[string]any{"generation": 1, "version": "0.1.23", "framed": true, "methods": []string{"terminal.get", "terminal.run"}, "core": map[string]any{"id": "core-1"}}})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	conn, err := DialVerified(ctx, socket, CoreIdentity{ID: "core-1", Generation: 1})
	if err == nil {
		_ = conn.Close()
		t.Fatal("framed connection was accepted for line-protocol operations")
	}
}
