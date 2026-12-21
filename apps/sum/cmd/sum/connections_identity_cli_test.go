package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth/mcpauthtest"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/mcptest"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// Every help form prints the same provider-specific synopses, so following any
// of them never contradicts what the command then accepts.
func TestOAuthHelpFormsShareProviderSynopses(t *testing.T) {
	binary := buildCLIForHelpTest(t)
	cases := []struct {
		path []string
		want []string
	}{
		{[]string{"connections"}, []string{addHostedSynopsis, addOperatorSynopsis, oauthStartHostedSynopsis, oauthStartOperatorSynopsis, oauthCompleteHostedSynopsis, oauthCompleteOperatorSynopsis, oauthRefreshSynopsis}},
		{[]string{"connections", "oauth"}, []string{oauthStartHostedSynopsis, oauthStartOperatorSynopsis, oauthCompleteHostedSynopsis, oauthCompleteOperatorSynopsis, oauthRefreshSynopsis}},
		{[]string{"connections", "add"}, []string{addHostedSynopsis, addOperatorSynopsis}},
		{[]string{"connections", "oauth", "start"}, []string{oauthStartHostedSynopsis, oauthStartOperatorSynopsis}},
		{[]string{"connections", "oauth", "complete"}, []string{oauthCompleteHostedSynopsis, oauthCompleteOperatorSynopsis}},
	}
	for _, tc := range cases {
		for _, form := range []string{"--help", "-h", "help"} {
			args := append(append([]string{}, tc.path...), form)
			output, err := exec.Command(binary, args...).CombinedOutput()
			if err != nil {
				t.Fatalf("sum %s: %v\n%s", strings.Join(args, " "), err, output)
			}
			for _, want := range tc.want {
				if !strings.Contains(string(output), "  "+want+"\n") {
					t.Errorf("sum %s does not print the shared synopsis line %q:\n%s", strings.Join(args, " "), want, output)
				}
			}
		}
	}
	// The hosted synopses name none of the flags a hosted connection refuses.
	for _, flag := range []string{"--client-id", "--auth-endpoint", "--token-endpoint", "--code", "--state"} {
		for _, synopsis := range []string{oauthStartHostedSynopsis, oauthCompleteHostedSynopsis} {
			if strings.Contains(synopsis, flag+" ") {
				t.Errorf("hosted synopsis %q names %s", synopsis, flag)
			}
		}
	}
}

func TestHostedConnectionIdentityIsConfirmedAtFirstCompletion(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "sum-identity-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("SUM_STATE_DIR", root)
	runtimeDir := filepath.Join(root, "sum", "runtime")
	notion := mcptest.NewNotion()
	defer notion.Close()
	notionAuth := mcpauthtest.New(t, mcpauthtest.Options{ResourceURL: notion.URL()})
	const member, workspace = "member-c41d9e", "workspace-77ab02"
	notionAuth.Identity = map[string]any{"user_id": member, "workspace_id": workspace, "workspace_name": "Operations HQ"}
	notion.Intercept = notionAuth.Gate
	if err = os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	h, err := host.Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() {
		_ = h.Close()
		<-done
	}()
	cli := newCLIHarness(t)
	var questions []string
	answer := ""
	oldPrompter := cliIdentityPrompter
	terminal := false
	cliIdentityPrompter = func() func(string) (string, error) {
		if !terminal {
			return nil
		}
		return func(question string) (string, error) {
			questions = append(questions, question)
			return answer, nil
		}
	}
	t.Cleanup(func() { cliIdentityPrompter = oldPrompter })
	tokenRequests := func() int {
		count := 0
		for _, request := range notionAuth.Requests() {
			if request.Path == "/token" {
				count++
			}
		}
		return count
	}
	redirectURI := "http://127.0.0.1:" + freeLoopbackPort(t) + "/callback"
	start := func(connectionID string) (string, string) {
		t.Helper()
		started := cli.runJSON("connections", "oauth", "start", connectionID, "--redirect-uri", redirectURI)
		attemptID, _ := started["attempt_id"].(string)
		authorizationURL, _ := started["authorization_url"].(string)
		return attemptID, browserReturn(t, authorizationURL)
	}
	connectionOf := func(connectionID string) map[string]any {
		t.Helper()
		inspected := cli.runJSON("connections", "inspect", connectionID)
		connection, _ := inspected["connection"].(map[string]any)
		connection["credential_state"] = inspected["credential_state"]
		return connection
	}

	// Google keeps requiring its account id; Notion may name both or neither.
	if err = run([]string{"connections", "add", "--provider", "google", "--account-label", "Google"}); err == nil || !strings.Contains(err.Error(), "--account-id and --account-label are required") {
		t.Fatalf("google add without an account id: %v", err)
	}
	if err = run([]string{"connections", "add", "--provider", "notion", "--server-url", notion.URL(), "--account-label", "Notion", "--account-id", member}); err == nil || !strings.Contains(err.Error(), "both --account-id and --workspace-id, or neither") {
		t.Fatalf("notion add with only an account id: %v", err)
	}
	added := cli.runJSON("connections", "add", "--provider", "notion", "--server-url", notion.URL(), "--account-label", "Notion")
	connectionID, _ := added["connection_id"].(string)
	if connectionID == "" || added["account_id"] != "" {
		t.Fatalf("unbound notion connection: %+v", added)
	}
	googleAdd := cli.runJSON("connections", "add", "--provider", "google", "--server-url", "https://www.googleapis.com", "--account-id", "google-acct", "--account-label", "Google")
	googleID, _ := googleAdd["connection_id"].(string)
	if err = run([]string{"connections", "oauth", "complete", googleID, "--attempt-id", "oa_none", "--redirect-url", "http://127.0.0.1:1/cb?code=c&state=s", "--accept-identity"}); err == nil || !strings.Contains(err.Error(), "only to hosted MCP") {
		t.Fatalf("--accept-identity on google: %v", err)
	}

	attemptID, redirect := start(connectionID)
	// The code-and-state forms cannot carry the issuer, so they are refused
	// before anything reaches the host.
	for _, args := range [][]string{
		{"--code", "c", "--state", "s"},
		{"--code-stdin", "--state", "s"},
	} {
		argv := append([]string{"connections", "oauth", "complete", connectionID, "--attempt-id", attemptID}, args...)
		if err = run(argv); err == nil || !strings.Contains(err.Error(), "the attempt is still usable: rerun with --redirect-url-stdin") {
			t.Fatalf("hosted completion with %v: %v", args, err)
		}
	}
	// Without a terminal or --accept-identity nothing is submitted.
	if err = run([]string{"connections", "oauth", "complete", connectionID, "--attempt-id", attemptID, "--redirect-url", redirect}); err == nil || !strings.Contains(err.Error(), "stdin is not a terminal") {
		t.Fatalf("non-interactive completion without --accept-identity: %v", err)
	}
	if tokenRequests() != 0 {
		t.Fatal("a refused completion reached the token endpoint")
	}

	// On a terminal, declining discards the credential and stores nothing.
	terminal = true
	answer = "no"
	if err = run([]string{"connections", "oauth", "complete", connectionID, "--attempt-id", attemptID, "--redirect-url", redirect}); err == nil || !strings.Contains(err.Error(), "identity declined") {
		t.Fatalf("declined completion: %v", err)
	}
	if len(questions) != 1 || tokenRequests() != 1 {
		t.Fatalf("decline asked %d questions after %d token requests", len(questions), tokenRequests())
	}
	if connection := connectionOf(connectionID); connection["account_id"] != "" || connection["workspace_id"] != nil && connection["workspace_id"] != "" || connection["credential_state"] != "unavailable" {
		t.Fatalf("connection after decline: %+v", connection)
	}
	assertRuntimeFreeOfSecrets(t, runtimeDir, append([]string{member, workspace}, notionAuth.IssuedSecrets()...))

	// Confirming binds the returned identity in the same command.
	answer = "yes"
	attemptID, redirect = start(connectionID)
	before := cli.out.Len()
	if err = run([]string{"connections", "oauth", "complete", connectionID, "--attempt-id", attemptID, "--redirect-url", redirect}); err != nil {
		t.Fatalf("confirmed completion: %v", err)
	}
	if printed := cli.out.String()[before:]; !strings.Contains(printed, "connection bound to member "+member+" in workspace "+workspace+" (Operations HQ)") || !strings.Contains(printed, "credential ready") {
		t.Fatalf("confirmed completion output: %s", printed)
	}
	if connection := connectionOf(connectionID); connection["account_id"] != member || connection["workspace_id"] != workspace || connection["workspace_label"] != "Operations HQ" || connection["credential_state"] != "ready" {
		t.Fatalf("connection after confirmation: %+v", connection)
	}

	// Once bound, a sign-in as another member is refused exactly as for a
	// connection that named its identity up front.
	notionAuth.Identity = map[string]any{"user_id": "member-other", "workspace_id": workspace}
	attemptID, redirect = start(connectionID)
	questionsBefore := len(questions)
	if err = run([]string{"connections", "oauth", "complete", connectionID, "--attempt-id", attemptID, "--redirect-url", redirect}); err == nil || !strings.Contains(err.Error(), "browser account does not match") {
		t.Fatalf("other member after binding: %v", err)
	}
	if len(questions) != questionsBefore {
		t.Fatal("a bound connection asked to confirm an identity")
	}
	if connection := connectionOf(connectionID); connection["account_id"] != member {
		t.Fatalf("binding after a mismatched sign-in: %+v", connection)
	}

	// --accept-identity binds without a terminal.
	terminal = false
	notionAuth.Identity = map[string]any{"user_id": "member-second", "workspace_id": "workspace-second"}
	second := cli.runJSON("connections", "add", "--provider", "notion", "--server-url", notion.URL(), "--account-label", "Second", "--workspace-label", "Mine")
	secondID, _ := second["connection_id"].(string)
	attemptID, redirect = start(secondID)
	completed := cli.runJSON("connections", "oauth", "complete", secondID, "--attempt-id", attemptID, "--redirect-url", redirect, "--accept-identity")
	binding, _ := completed["identity_binding"].(map[string]any)
	if completed["credential_state"] != "ready" || binding["state"] != "bound" || binding["account_id"] != "member-second" || binding["workspace_id"] != "workspace-second" {
		t.Fatalf("--accept-identity completion: %+v", completed)
	}
	if connection := connectionOf(secondID); connection["workspace_label"] != "Mine" {
		t.Fatalf("operator workspace label after binding: %+v", connection)
	}
}

// The terminal confirmation shows both identifiers on their own lines, says
// they are what is bound, says why a workspace name is not enough and how to
// supply checked ids instead, and says how long the host holds the sign-in.
func TestReturnedIdentityConfirmationNamesWhatIsBound(t *testing.T) {
	member := strings.Repeat("m", 36)
	workspace := strings.Repeat("w", 36)
	text := describeReturnedIdentity(store.Connection{ConnectionID: "cn_example", AccountLabel: "Notion"}, store.ConnectionIdentity{AccountID: member, WorkspaceID: workspace, WorkspaceName: "Operations"})
	for _, want := range []string{
		"\n  member user id: " + member + "\n",
		"\n  workspace id:   " + workspace + "\n",
		"\n  workspace name: Operations\n",
		"binds this connection to exactly that member user id and workspace id",
		"Every later sign-in must return both ids, and they must match; a refresh checks only the ids it returns.",
		"two workspaces, or two members, can share a name",
		"--account-id and --workspace-id (sum connections replace cn_example)",
		"holds this sign-in in memory for five minutes: if that passes or the host restarts, run sum connections oauth start again",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("confirmation lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "sign-in and refresh must match") {
		t.Errorf("confirmation claims every refresh is checked against both ids:\n%s", text)
	}
	if !strings.Contains(identityConfirmationQuestion, "within five minutes") {
		t.Errorf("confirmation question does not state the deadline: %s", identityConfirmationQuestion)
	}
}
