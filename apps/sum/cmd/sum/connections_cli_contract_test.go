package main

import (
	"encoding/json/jsontext"
	"fmt"
	"os"
	"strings"
	"testing"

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
