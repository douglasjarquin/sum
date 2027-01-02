package main

import (
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func testCLIExitCode(err error) int {
	if err == nil {
		return 0
	}
	return 1
}

func TestHelpCommandsExitZero(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{name: "connections group help", args: []string{"connections", "--help"}, want: "sum connections - manage connections"},
		{name: "connections oauth group help", args: []string{"connections", "oauth", "--help"}, want: "sum connections oauth start"},
		{name: "connections oauth group help word", args: []string{"connections", "oauth", "help"}, want: "sum connections oauth complete"},
		{name: "connections grant group help", args: []string{"connections", "grant", "--help"}, want: "sum connections grant add"},
		{name: "connections grant group short help", args: []string{"connections", "grant", "-h"}, want: "sum connections grant revoke"},
		{name: "oauth start help", args: []string{"connections", "oauth", "start", "--help"}, want: "Usage of connections oauth start"},
		{name: "oauth start positional interspersed help", args: []string{"connections", "oauth", "start", "cn_test", "--help"}, want: "client-secret-stdin"},
		{name: "grant add positional interspersed help", args: []string{"connections", "grant", "add", "cn_test", "--help"}, want: "database-id"},
		{name: "connections list help", args: []string{"connections", "list", "--help"}, want: "Usage of connections list"},
		{name: "routines group help", args: []string{"routines", "--help"}, want: "sum routines - draft"},
		{name: "routines create help", args: []string{"routines", "create", "--help"}, want: "Usage of routines create"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			harness := newCLIHarness(t)
			err := run(tc.args)
			if got := testCLIExitCode(err); got != 0 {
				t.Fatalf("sum %s exit code %d err=%v output:\n%s", strings.Join(tc.args, " "), got, err, harness.out.String())
			}
			if !strings.Contains(harness.out.String(), tc.want) {
				t.Fatalf("sum %s output did not contain %q:\n%s", strings.Join(tc.args, " "), tc.want, harness.out.String())
			}
		})
	}
}

func buildCLIForHelpTest(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "sum-help-test")
	command := exec.Command("go", "build", "-o", binary, ".")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("go build for CLI help test failed: %v\n%s", err, output)
	}
	return binary
}

func TestEveryCommandHelpFormExitsZero(t *testing.T) {
	binary := buildCLIForHelpTest(t)
	commands := []struct {
		name string
		path []string
		want string
	}{
		{name: "root", want: "sum - operate the optional Sum Thread application"},
		{name: "version", path: []string{"version"}, want: "usage: sum version"},
		{name: "dev", path: []string{"dev"}, want: "usage: sum dev SPACE"},
		{name: "host", path: []string{"host"}, want: "sum host - run and supervise"},
		{name: "host setup", path: []string{"host", "setup"}, want: "usage: sum host setup"},
		{name: "host start", path: []string{"host", "start"}, want: "usage: sum host start"},
		{name: "host run", path: []string{"host", "run"}, want: "usage: sum host run"},
		{name: "host status", path: []string{"host", "status"}, want: "usage: sum host status"},
		{name: "host stop", path: []string{"host", "stop"}, want: "usage: sum host stop"},
		{name: "host uninstall", path: []string{"host", "uninstall"}, want: "usage: sum host uninstall"},
		{name: "engine", path: []string{"engine"}, want: "sum engine - manage"},
		{name: "engine login", path: []string{"engine", "login"}, want: "usage: sum engine login"},
		{name: "engine logout", path: []string{"engine", "logout"}, want: "usage: sum engine logout"},
		{name: "engine auth-lock", path: []string{"engine", "auth-lock"}, want: "usage: sum engine auth-lock"},
		{name: "tui", path: []string{"tui"}, want: "sum tui [--space NAME]"},
		{name: "service", path: []string{"service"}, want: "sum host setup"},
		{name: "doctor", path: []string{"doctor"}, want: "usage: sum doctor"},
		{name: "diagnostics", path: []string{"diagnostics"}, want: "usage: sum doctor"},
		{name: "backup", path: []string{"backup"}, want: "usage: sum backup"},
		{name: "restore", path: []string{"restore"}, want: "usage: sum restore"},
		{name: "connections", path: []string{"connections"}, want: "sum connections - manage connections"},
		{name: "connections list", path: []string{"connections", "list"}, want: "Usage of connections list"},
		{name: "connections inspect", path: []string{"connections", "inspect"}, want: "Usage of connections inspect"},
		{name: "connections add", path: []string{"connections", "add"}, want: "Usage of connections add"},
		{name: "connections register", path: []string{"connections", "register"}, want: "Usage of connections add"},
		{name: "connections oauth", path: []string{"connections", "oauth"}, want: "sum connections oauth start"},
		{name: "connections oauth start", path: []string{"connections", "oauth", "start"}, want: "Usage of connections oauth start"},
		{name: "connections oauth complete", path: []string{"connections", "oauth", "complete"}, want: "Usage of connections oauth complete"},
		{name: "connections oauth refresh", path: []string{"connections", "oauth", "refresh"}, want: "Usage of connections oauth refresh"},
		{name: "connections reconnect", path: []string{"connections", "reconnect"}, want: "Usage of connections reconnect"},
		{name: "connections replace", path: []string{"connections", "replace"}, want: "Usage of connections replace"},
		{name: "connections grant", path: []string{"connections", "grant"}, want: "sum connections grant add"},
		{name: "connections grant add", path: []string{"connections", "grant", "add"}, want: "Usage of connections grant add"},
		{name: "connections grant list", path: []string{"connections", "grant", "list"}, want: "Usage of connections grant list"},
		{name: "connections grant revoke", path: []string{"connections", "grant", "revoke"}, want: "Usage of connections grant revoke"},
		{name: "connections pause", path: []string{"connections", "pause"}, want: "Usage of connections pause"},
		{name: "connections resume", path: []string{"connections", "resume"}, want: "Usage of connections resume"},
		{name: "connections remove", path: []string{"connections", "remove"}, want: "Usage of connections remove"},
		{name: "connections questions", path: []string{"connections", "questions"}, want: "Usage of connections questions"},
		{name: "connections answer", path: []string{"connections", "answer"}, want: "Usage of connections answer"},
		{name: "connections question-reconcile", path: []string{"connections", "question-reconcile"}, want: "Usage of connections question-reconcile"},
		{name: "connections reconcile", path: []string{"connections", "reconcile"}, want: "Usage of connections reconcile"},
		{name: "routines", path: []string{"routines"}, want: "sum routines - draft"},
		{name: "routines list", path: []string{"routines", "list"}, want: "Usage of routines list"},
		{name: "routines create", path: []string{"routines", "create"}, want: "Usage of routines create"},
		{name: "routines inspect", path: []string{"routines", "inspect"}, want: "Usage of routines inspect"},
		{name: "routines preview", path: []string{"routines", "preview"}, want: "Usage of routines preview"},
		{name: "routines enable", path: []string{"routines", "enable"}, want: "Usage of routines enable"},
		{name: "routines run", path: []string{"routines", "run"}, want: "Usage of routines run"},
		{name: "routines run-inspect", path: []string{"routines", "run-inspect"}, want: "Usage of routines run-inspect"},
		{name: "routines history", path: []string{"routines", "history"}, want: "Usage of routines history"},
		{name: "routines pause", path: []string{"routines", "pause"}, want: "Usage of routines pause"},
		{name: "routines resume", path: []string{"routines", "resume"}, want: "Usage of routines resume"},
		{name: "routines delete", path: []string{"routines", "delete"}, want: "Usage of routines delete"},
		{name: "tasks", path: []string{"tasks"}, want: "sum tasks - inspect"},
		{name: "tasks board", path: []string{"tasks", "board"}, want: "Usage of tasks board"},
		{name: "tasks create", path: []string{"tasks", "create"}, want: "Usage of tasks create"},
		{name: "tasks inspect", path: []string{"tasks", "inspect"}, want: "Usage of tasks inspect"},
		{name: "tasks queue", path: []string{"tasks", "queue"}, want: "Usage of tasks queue"},
		{name: "tasks start", path: []string{"tasks", "start"}, want: "Usage of tasks start"},
		{name: "tasks park", path: []string{"tasks", "park"}, want: "Usage of tasks park"},
		{name: "tasks resume", path: []string{"tasks", "resume"}, want: "Usage of tasks resume"},
		{name: "tasks cancel", path: []string{"tasks", "cancel"}, want: "Usage of tasks cancel"},
		{name: "tasks close", path: []string{"tasks", "close"}, want: "Usage of tasks close"},
		{name: "tasks record-turn", path: []string{"tasks", "record-turn"}, want: "Usage of tasks record-turn"},
		{name: "tasks link-factory", path: []string{"tasks", "link-factory"}, want: "Usage of tasks link-factory"},
		{name: "results", path: []string{"results"}, want: "sum results - submit"},
		{name: "results list", path: []string{"results", "list"}, want: "Usage of results list"},
		{name: "results inspect", path: []string{"results", "inspect"}, want: "Usage of results inspect"},
		{name: "results export", path: []string{"results", "export"}, want: "Usage of results export"},
		{name: "results add", path: []string{"results", "add"}, want: "Usage of results add"},
	}
	forms := []string{"--help", "-h", "help"}
	for _, command := range commands {
		for _, form := range forms {
			t.Run(command.name+" "+form, func(t *testing.T) {
				args := append(append([]string{}, command.path...), form)
				invocation := exec.Command(binary, args...)
				output, err := invocation.CombinedOutput()
				if err != nil {
					t.Fatalf("sum %s returned error: %v\noutput:\n%s", strings.Join(args, " "), err, output)
				}
				if !strings.Contains(string(output), command.want) {
					t.Fatalf("sum %s output did not contain %q:\n%s", strings.Join(args, " "), command.want, output)
				}
				if strings.HasPrefix(command.want, "Usage of ") {
					leaf := strings.TrimPrefix(command.want, "Usage of ")
					if !strings.Contains(string(output), "  sum "+leaf) {
						t.Fatalf("sum %s output did not contain the exact leaf synopsis for %q:\n%s", strings.Join(args, " "), leaf, output)
					}
				}
			})
		}
	}
}

func TestServiceWithoutArgumentsPrintsHostGuidance(t *testing.T) {
	harness := newCLIHarness(t)
	if err := run([]string{"service"}); err != nil {
		t.Fatalf("sum service returned error: %v", err)
	}
	for _, want := range []string{"no separate \"sum service\" command", "sum host setup", "sum host status", "sum host uninstall"} {
		if !strings.Contains(harness.out.String(), want) {
			t.Fatalf("sum service output did not contain %q:\n%s", want, harness.out.String())
		}
	}
}

func TestSharedSecretReaderReadsBothBufferedPipeSecrets(t *testing.T) {
	readerPipe, writerPipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fmt.Fprint(writerPipe, "client-secret-test\nrelay-secret-test\n"); err != nil {
		t.Fatal(err)
	}
	if err = writerPipe.Close(); err != nil {
		t.Fatal(err)
	}
	defer readerPipe.Close()
	secrets := newSecretLineReader(readerPipe)
	clientSecret, err := secrets.readLine()
	if err != nil {
		t.Fatalf("client secret read: %v", err)
	}
	relaySecret, err := secrets.readLine()
	if err != nil {
		t.Fatalf("relay secret read after shared buffered input: %v", err)
	}
	if clientSecret != "client-secret-test" || relaySecret != "relay-secret-test" {
		t.Fatalf("shared stdin secrets client=%q relay=%q", clientSecret, relaySecret)
	}
}

func TestPrintRedactedJSONRedactsNestedProviderQuestionProofFields(t *testing.T) {
	harness := newCLIHarness(t)
	question := store.ProviderQuestion{QuestionID: "pq_test", SettlementReceipt: jsontext.Value(`{"receipt_token":"test-only","nested":{"continuation_token":"test-only"}}`)}
	if err := printRedactedJSON(map[string]any{"question": &question}); err != nil {
		t.Fatal(err)
	}
	output := harness.out.String()
	if strings.Contains(output, "test-only") {
		t.Fatalf("CLI JSON leaked nested provider proof material:\n%s", output)
	}
	if !strings.Contains(output, "[redacted]") {
		t.Fatalf("CLI JSON did not show redacted replacement:\n%s", output)
	}
}

// A failed oauth refresh names what resolves it: a retry, unless the
// credential needs a new authorization, and oauth start either way.
func TestRefreshFailureGuidanceNamesTheRetryAndOAuthStart(t *testing.T) {
	for _, state := range []string{"expired", "unverified", "unavailable"} {
		got := refreshFailureGuidance("conn-1", state)
		if !strings.Contains(got, "sum connections oauth refresh conn-1 again to retry") || !strings.Contains(got, "sum connections oauth start conn-1") || !strings.Contains(got, state) {
			t.Errorf("guidance for %s: %q", state, got)
		}
	}
	got := refreshFailureGuidance("conn-1", "reauth_required")
	if strings.Contains(got, "oauth refresh") || !strings.Contains(got, "sum connections oauth start conn-1") {
		t.Errorf("guidance for reauth_required: %q", got)
	}
}

// Plain connections list shows each connection's health beside its status,
// so an active connection whose credential awaits its identity check does not
// print like a healthy one.
func TestConnectionsListShowsHealthBesideStatus(t *testing.T) {
	dir, err := os.MkdirTemp("", "sum-list")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	listener, err := net.Listen("unix", filepath.Join(dir, "host.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan error, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			done <- acceptErr
			return
		}
		defer conn.Close()
		var request protocol.Request
		if decodeErr := json.NewDecoder(conn).Decode(&request); decodeErr != nil || request.Command != "list-connections" {
			done <- fmt.Errorf("request %q: %v", request.Command, decodeErr)
			return
		}
		done <- json.NewEncoder(conn).Encode(protocol.Response{Version: protocol.Version, Connections: []store.Connection{
			{ConnectionID: "cn_1", Provider: "google", Status: "active", HealthState: "unverified", AccountLabel: "Research"},
			{ConnectionID: "cn_2", Provider: "google", Status: "active", HealthState: "ready", AccountLabel: "Ops"},
		}})
	}()
	harness := newCLIHarness(t)
	if err = connectionsList(t.Context(), cliConn{socket: filepath.Join(dir, "host.sock")}, nil); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"cn_1\tgoogle\tactive\thealth=unverified\taccount=Research", "cn_2\tgoogle\tactive\thealth=ready\taccount=Ops"} {
		if !strings.Contains(harness.out.String(), want) {
			t.Fatalf("connections list output missing %q:\n%s", want, harness.out.String())
		}
	}
}
