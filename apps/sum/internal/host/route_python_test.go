package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
)

// A supervised host runs with the interpreter recorded at setup, not whatever python3 the service PATH finds.
// When that interpreter refuses, the operator sees the resolver's own reason instead of an opaque missing-output state.
func TestSelectionUsesTheRecordedInterpreterAndShowsItsRefusal(t *testing.T) {
	checkout := t.TempDir()
	script := filepath.Join(checkout, "tools", "route", "discover.py")
	if err := os.MkdirAll(filepath.Dir(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("# resolver placeholder\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	interpreter := filepath.Join(t.TempDir(), "python3.9")
	refusal := "sum-route discovery requires Python 3.11 or newer for tomllib; use a Python 3.11+ interpreter"
	if err := exectest.WriteFile(interpreter, []byte("#!/bin/sh\necho '"+refusal+"' >&2\nexit 2\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(route.PythonEnv, interpreter)
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	if status := call(protocol.Request{Version: protocol.Version, Command: "status"}); status.RouteInterpreter == nil || *status.RouteInterpreter != (protocol.RouteInterpreter{}) {
		t.Fatalf("a host without route selection did not say so explicitly: %+v", status.RouteInterpreter)
	}
	h.SetHelper(checkout, "", "")
	if status := call(protocol.Request{Version: protocol.Version, Command: "status"}); status.RouteInterpreter == nil || *status.RouteInterpreter != (protocol.RouteInterpreter{HelperCheckout: true, Path: interpreter}) {
		t.Fatalf("host status did not report the recorded interpreter for doctor: %+v", status.RouteInterpreter)
	}
	t.Setenv(route.PythonEnv, "relative/python3")
	if status := call(protocol.Request{Version: protocol.Version, Command: "status"}); status.RouteInterpreter == nil || !status.RouteInterpreter.HelperCheckout || !strings.Contains(status.RouteInterpreter.Error, route.PythonEnv) {
		t.Fatalf("host status did not report its interpreter error: %+v", status.RouteInterpreter)
	}
	t.Setenv(route.PythonEnv, interpreter)
	task := startSelectionTask(t, call, "recorded-python")
	selected := call(protocol.Request{Version: protocol.Version, Command: "select-worker", Space: "work", TaskID: task, Role: "worker", Cwd: t.TempDir()})
	if selected.Error != "" || selected.Task == nil || selected.Task.Selection == nil {
		t.Fatalf("select: %+v", selected)
	}
	text := selected.Task.Selection.Text
	if selected.Task.Selection.HelperState != "failed" || !strings.Contains(text, "resolver stderr: "+refusal) {
		t.Fatalf("selection did not carry the recorded interpreter's refusal: state=%s text=%s", selected.Task.Selection.HelperState, text)
	}
}
