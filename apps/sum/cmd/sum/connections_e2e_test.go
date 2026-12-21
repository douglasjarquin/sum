package main

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth/mcpauthtest"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/googletest"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/mcptest"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
)

// oauthProviderFake is a deterministic local OAuth2 provider: it issues
// authorization codes through the browser redirect contract, validates the
// PKCE token exchange, and serves exact per-provider identity documents.
type oauthProviderFake struct {
	server *httptest.Server
	codes  map[string]string
	tokens map[string]string
}

func newOAuthProviderFake(t *testing.T) *oauthProviderFake {
	t.Helper()
	fake := &oauthProviderFake{codes: map[string]string{}, tokens: map[string]string{}}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/authorize":
			query := r.URL.Query()
			redirect := query.Get("redirect_uri")
			state := query.Get("state")
			clientID := query.Get("client_id")
			if redirect == "" || state == "" || query.Get("response_type") != "code" || query.Get("code_challenge") == "" {
				http.Error(w, "invalid authorization request", http.StatusBadRequest)
				return
			}
			code := "secret-code-CLEANSTATE-" + clientID
			fake.codes[clientID] = code
			target, err := url.Parse(redirect)
			if err != nil {
				http.Error(w, "invalid redirect", http.StatusBadRequest)
				return
			}
			values := target.Query()
			values.Set("code", code)
			values.Set("state", state)
			target.RawQuery = values.Encode()
			w.Header().Set("Location", target.String())
			w.WriteHeader(http.StatusFound)
		case "/token":
			if err := r.ParseForm(); err != nil {
				http.Error(w, "invalid form", http.StatusBadRequest)
				return
			}
			clientID := r.Form.Get("client_id")
			if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") != fake.codes[clientID] || r.Form.Get("code_verifier") == "" || r.Form.Get("redirect_uri") == "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
				return
			}
			token := "secret-access-CLEANSTATE-" + clientID
			fake.tokens[token] = clientID
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, fmt.Sprintf(`{"access_token":%q,"refresh_token":"secret-refresh-CLEANSTATE-%s","token_type":"Bearer","expires_in":3600}`, token, clientID))
		case "/identity-google":
			if !fake.authorized(w, r, "google-client") {
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"sub":"google-acct","email":"google-acct"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *oauthProviderFake) authorized(w http.ResponseWriter, r *http.Request, clientID string) bool {
	header := r.Header.Get("Authorization")
	token := strings.TrimPrefix(header, "Bearer ")
	if token == "" || f.tokens[token] != clientID {
		w.WriteHeader(http.StatusUnauthorized)
		return false
	}
	return true
}

func (f *oauthProviderFake) endpoint(path string) string { return f.server.URL + path }

// cliHarness captures everything the shipped CLI prints so the test can both
// parse operator output and scan it for leaked secrets.
type cliHarness struct {
	t      *testing.T
	out    *bytes.Buffer
	in     *bytes.Buffer
	oldOut io.Writer
	oldIn  io.Reader
}

func newCLIHarness(t *testing.T) *cliHarness {
	t.Helper()
	h := &cliHarness{t: t, out: &bytes.Buffer{}, in: &bytes.Buffer{}, oldOut: cliStdout, oldIn: cliStdin}
	cliStdout = h.out
	cliStdin = h.in
	t.Cleanup(func() { cliStdout = h.oldOut; cliStdin = h.oldIn })
	return h
}

// run drives one shipped CLI command exactly as the operator would.
func (h *cliHarness) run(args ...string) {
	h.t.Helper()
	if err := run(args); err != nil {
		h.t.Fatalf("sum %s: %v\noutput:\n%s", strings.Join(args, " "), err, h.out.String())
	}
}

func (h *cliHarness) runJSON(args ...string) map[string]any {
	h.t.Helper()
	before := h.out.Len()
	argv := append(append([]string{}, args...), "--json")
	if err := run(argv); err != nil {
		h.t.Fatalf("sum %s: %v\noutput:\n%s", strings.Join(argv, " "), err, h.out.String())
	}
	body := h.out.String()[before:]
	var decoded any
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		h.t.Fatalf("json output for %s did not decode: %v\n%s", strings.Join(argv, " "), err, body)
	}
	object, ok := decoded.(map[string]any)
	if !ok {
		h.t.Fatalf("json output for %s was not an object: %s", strings.Join(argv, " "), body)
	}
	return object
}

func (h *cliHarness) jsonList(args ...string) []any {
	h.t.Helper()
	before := h.out.Len()
	argv := append(append([]string{}, args...), "--json")
	if err := run(argv); err != nil {
		h.t.Fatalf("sum %s: %v\noutput:\n%s", strings.Join(argv, " "), err, h.out.String())
	}
	body := h.out.String()[before:]
	var decoded []any
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		h.t.Fatalf("json output for %s did not decode: %v\n%s", strings.Join(argv, " "), err, body)
	}
	return decoded
}

func freeLoopbackPort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err = listener.Close(); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d", port)
}

// browserReturn simulates the operator's browser: it follows the
// authorization URL against the provider, refuses to follow the loopback
// redirect automatically, and returns the final redirect URL exactly as the
// operator would copy it out of the browser address bar.
func browserReturn(t *testing.T, authorizationURL string) string {
	t.Helper()
	client := &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }, Timeout: 5 * time.Second}
	response, err := client.Get(authorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusFound {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("authorization did not redirect: %d %s", response.StatusCode, body)
	}
	location := response.Header.Get("Location")
	if location == "" {
		t.Fatal("authorization redirect carried no location")
	}
	return location
}

// browserDeliver finishes what the operator's browser does after approval: it
// loads the redirect URL, which reaches the host's loopback listener, and
// returns the page the browser shows.
func browserDeliver(t *testing.T, redirect string) string {
	t.Helper()
	client := &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }, Timeout: 20 * time.Second}
	response, err := client.Get(redirect)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the loopback callback answered %d: %s", response.StatusCode, body)
	}
	return string(body)
}

func TestCleanStateConnectionOnboardingEndToEnd(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "sum-cleanstate-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("SUM_STATE_DIR", root)
	runtimeDir := filepath.Join(root, "sum", "runtime")

	// Deterministic local provider fakes: Google REST, Notion hosted MCP with
	// the strict settlement contract, and one OAuth2 provider serving both.
	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if googletest.ServeDocument(w, r) {
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer google.Close()
	strict := mcptest.NewStrictProvider()
	strict.GatedContent = "needs-approval"
	notion := mcptest.NewNotion()
	notion.RequireSession = true
	notion.Hook = strict.Hook
	defer notion.Close()
	// Notion's hosted MCP endpoint is its own OAuth-protected resource: the
	// authorization fake serves the published discovery metadata, registers
	// public clients, and gates every MCP request on a resource-bound token.
	notionAuth := mcpauthtest.New(t, mcpauthtest.Options{ResourceURL: notion.URL()})
	notionAuth.Identity = map[string]any{"user_id": "notion-acct", "workspace_id": "ws-1"}
	notion.Intercept = notionAuth.Gate
	oauthProvider := newOAuthProviderFake(t)

	// The host starts on an entirely empty runtime directory.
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

	// 1. Register both connections purely through the shipped CLI.
	googleAdd := cli.runJSON("connections", "add", "--provider", "google", "--server-url", google.URL, "--account-id", "google-acct", "--account-label", "Google Research")
	googleID, _ := googleAdd["connection_id"].(string)
	if googleID == "" {
		t.Fatalf("google registration did not return a connection id: %+v", googleAdd)
	}
	notionAdd := cli.runJSON("connections", "add", "--provider", "notion", "--server-url", notion.URL(), "--account-id", "notion-acct", "--account-label", "Notion Workspace", "--workspace-id", "ws-1", "--workspace-label", "Workspace")
	notionID, _ := notionAdd["connection_id"].(string)
	if notionID == "" {
		t.Fatalf("notion registration did not return a connection id: %+v", notionAdd)
	}

	// 2. Authorize both connections through the shipped CLI. As the README
	// says, a loopback return the browser delivers completes the sign-in in
	// the host, and the operator stops there: a manual oauth complete of
	// that attempt is refused. Manual completion is for a return that never
	// reached the host.
	requireDelivered := func(connectionID, attemptID, redirect string) {
		t.Helper()
		if page := browserDeliver(t, redirect); !strings.Contains(page, "Sum connection authorization is complete") {
			t.Fatalf("browser page after the loopback return: %s", page)
		}
		if inspected := cli.runJSON("connections", "inspect", connectionID); inspected["credential_state"] != "ready" {
			t.Fatalf("credential after the browser delivered the return: %+v", inspected)
		}
		if err := run([]string{"connections", "oauth", "complete", connectionID, "--attempt-id", attemptID, "--redirect-url", redirect}); err == nil || !strings.Contains(err.Error(), "oauth callback rejected") {
			t.Fatalf("manual completion of a delivered attempt: %v", err)
		}
	}
	completeOAuth := func(connectionID, clientID, identityPath string) {
		t.Helper()
		port := freeLoopbackPort(t)
		redirectURI := "http://127.0.0.1:" + port + "/callback"
		cli.in.Reset()
		cli.in.WriteString("secret-clientsecret-CLEANSTATE-" + clientID + "\n")
		started := cli.runJSON("connections", "oauth", "start", connectionID,
			"--client-id", clientID,
			"--auth-endpoint", oauthProvider.endpoint("/authorize"),
			"--token-endpoint", oauthProvider.endpoint("/token"),
			"--identity-endpoint", oauthProvider.endpoint(identityPath),
			"--redirect-uri", redirectURI,
			"--scope", "read",
			"--client-secret-stdin")
		attemptID, _ := started["attempt_id"].(string)
		authorizationURL, _ := started["authorization_url"].(string)
		if attemptID == "" || authorizationURL == "" {
			t.Fatalf("oauth start did not return attempt metadata: %+v", started)
		}
		requireDelivered(connectionID, attemptID, browserReturn(t, authorizationURL))
	}
	completeOAuth(googleID, "google-client", "/identity-google")

	// Notion takes only a redirect URI: Sum discovers the hosted server's
	// authorization server, registers a public client once, and reuses it to
	// reauthorize on the same redirect URI.
	notionRedirect := "http://127.0.0.1:" + freeLoopbackPort(t) + "/callback"
	authorizeNotion := func(wantRegistration string, delivered bool) {
		t.Helper()
		started := cli.runJSON("connections", "oauth", "start", notionID, "--redirect-uri", notionRedirect)
		attemptID, _ := started["attempt_id"].(string)
		authorizationURL, _ := started["authorization_url"].(string)
		if attemptID == "" || authorizationURL == "" || started["client_registration"] != wantRegistration {
			t.Fatalf("notion oauth start (want client %s): %+v", wantRegistration, started)
		}
		redirect := browserReturn(t, authorizationURL)
		if delivered {
			requireDelivered(notionID, attemptID, redirect)
			return
		}
		completed := cli.runJSON("connections", "oauth", "complete", notionID, "--attempt-id", attemptID, "--redirect-url", redirect)
		if state, _ := completed["credential_state"].(string); state != "ready" {
			t.Fatalf("notion oauth completion did not produce a ready credential: %+v", completed)
		}
	}
	authorizeNotion("registered", true)
	// The second return never reaches the host, so the operator pastes it.
	authorizeNotion("reused", false)
	if got := notionAuth.Registrations(); got != 1 {
		t.Fatalf("notion reauthorization registered %d clients, want exactly 1", got)
	}

	// Custody state transitions are visible and the stored credential is
	// ciphertext: no plaintext secret exists anywhere in the runtime.
	inspect := cli.runJSON("connections", "inspect", notionID)
	if state, _ := inspect["credential_state"].(string); state != "ready" {
		t.Fatalf("notion credential state after OAuth: %+v", inspect)
	}
	secrets := []string{"secret-access-CLEANSTATE", "secret-refresh-CLEANSTATE", "secret-code-CLEANSTATE", "secret-clientsecret-CLEANSTATE", "mcpauthtest-code-", "mcpauthtest-access-secret-", "mcpauthtest-refresh-secret-"}
	assertRuntimeFreeOfSecrets(t, runtimeDir, secrets)

	// 3. Scoped grants through the shipped CLI.
	googleGrant := cli.runJSON("connections", "grant", "add", googleID, "--action", "google.docs.read", "--doc-id", "doc-1")
	if googleGrant["grant_id"] == "" {
		t.Fatalf("google grant was not recorded: %+v", googleGrant)
	}
	notionGrant := cli.runJSON("connections", "grant", "add", notionID, "--action", "notion.append_brief", "--workspace-id", "ws-1", "--page-id", "page-1")
	notionGrantID, _ := notionGrant["grant_id"].(string)
	if notionGrantID == "" {
		t.Fatalf("notion grant was not recorded: %+v", notionGrant)
	}
	// Unsupported scope shapes fail closed.
	if err = run([]string{"connections", "grant", "add", notionID, "--action", "notion.append_brief", "--repo", "octo"}); err == nil {
		t.Fatal("a github-shaped scope was accepted for a notion grant")
	}

	// 4. Draft, preview, enable, and run a Google-to-Notion routine through
	// the shipped CLI only.
	googleConn, err := inspectStoreConnection(runtimeDir, googleID)
	if err != nil {
		t.Fatal(err)
	}
	notionConn, err := inspectStoreConnection(runtimeDir, notionID)
	if err != nil {
		t.Fatal(err)
	}
	spec := fmt.Sprintf(`{"name":"operations-brief","schedule_kind":"once","schedule":{"timezone":"UTC","weekdays":[],"once_at":%d},"originating_authority":"thread:cleanstate","created_by":"owner","prompt":"Write the operations brief.","steps":[{"step_id":"read_source","kind":"gateway_call","connection_id":%q,"action_id":"google.docs.read","input":{"document_id":"doc-1"}},{"step_id":"format_brief","kind":"format","template":"# Operations brief\n\n{{steps.read_source.text}}"},{"step_id":"append_brief","kind":"gateway_call","connection_id":%q,"action_id":"notion.append_brief","input":{"workspace_id":"ws-1","page_id":"page-1","content":"{{steps.format_brief.text}}"}}],"permitted_connections":[{"connection_id":%q,"account_epoch":%q,"action_id":"google.docs.read","target_scope":{"document_id":"doc-1"},"grant_id":%q},{"connection_id":%q,"account_epoch":%q,"action_id":"notion.append_brief","target_scope":{"workspace_id":"ws-1","page_id":"page-1"},"grant_id":%q}],"spend_policy":{"route":"none","paid_fallback":"denied","max_engine_steps":0,"max_output_bytes":65536}}`,
		time.Now().Add(time.Hour).UnixMilli(),
		googleConn.ConnectionID, notionConn.ConnectionID,
		googleConn.ConnectionID, googleConn.AccountEpoch, googleGrant["grant_id"],
		notionConn.ConnectionID, notionConn.AccountEpoch, notionGrantID)
	specPath := filepath.Join(root, "routine-spec.json")
	if err = os.WriteFile(specPath, []byte(spec), 0600); err != nil {
		t.Fatal(err)
	}
	created := cli.runJSON("routines", "create", "--spec-file", specPath)
	routine := created["routine"].(map[string]any)
	routineID, _ := routine["routine_id"].(string)
	revision := created["routine_revision"].(map[string]any)["revision"]
	if routineID == "" {
		t.Fatalf("routine create did not return an id: %+v", created)
	}
	preview := cli.runJSON("routines", "preview", routineID, "2")
	if preview["routine_preview"] == nil {
		t.Fatalf("routine preview returned nothing: %+v", preview)
	}
	revisionNumber := int64(revision.(float64))
	cli.run("routines", "enable", routineID, fmt.Sprintf("%d", revisionNumber))
	cli.run("routines", "run", routineID, "--request-id", "cleanstate-manual-run")

	// Wait for the run to complete by inspecting it through the shipped CLI.
	deadline := time.Now().Add(5 * time.Second)
	completedRun := false
	var history map[string]any
	for time.Now().Before(deadline) {
		history = cli.runJSON("routines", "history", routineID)
		view, _ := history["routine_view"].(map[string]any)
		occurrences, _ := view["occurrences"].([]any)
		for _, item := range occurrences {
			occurrence, _ := item.(map[string]any)
			if occurrence["state"] == "completed" {
				completedRun = true
			}
		}
		if completedRun {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !completedRun {
		t.Fatalf("routine run did not complete through the shipped CLI surface: %+v", history)
	}
	writeContents := strict.WriteContents()
	if len(writeContents) != 1 || !strings.Contains(writeContents[0], "# Operations brief\n\n"+googletest.DocumentText) {
		t.Fatalf("notion write did not carry the google document text: %v", writeContents)
	}

	// 5. Raise a pending provider question through a gated write, then verify
	// replacement invalidates it together with grants and bindings.
	questionSpec := fmt.Sprintf(`{"name":"approval-write","schedule_kind":"once","schedule":{"timezone":"UTC","weekdays":[],"once_at":%d},"originating_authority":"thread:cleanstate","created_by":"owner","prompt":"Write the gated brief.","steps":[{"step_id":"write_question","kind":"gateway_call","connection_id":%q,"action_id":"notion.append_brief","input":{"workspace_id":"ws-1","page_id":"page-1","content":"needs-approval"}}],"permitted_connections":[{"connection_id":%q,"account_epoch":%q,"action_id":"notion.append_brief","target_scope":{"workspace_id":"ws-1","page_id":"page-1"},"grant_id":%q}],"spend_policy":{"route":"none","paid_fallback":"denied","max_engine_steps":0,"max_output_bytes":4096}}`,
		time.Now().Add(time.Hour).UnixMilli(), notionConn.ConnectionID, notionConn.ConnectionID, notionConn.AccountEpoch, notionGrantID)
	questionSpecPath := filepath.Join(root, "question-routine-spec.json")
	if err = os.WriteFile(questionSpecPath, []byte(questionSpec), 0600); err != nil {
		t.Fatal(err)
	}
	questionCreated := cli.runJSON("routines", "create", "--spec-file", questionSpecPath)
	questionRoutineID := questionCreated["routine"].(map[string]any)["routine_id"].(string)
	questionRevision := int64(questionCreated["routine_revision"].(map[string]any)["revision"].(float64))
	cli.run("routines", "enable", questionRoutineID, fmt.Sprintf("%d", questionRevision))
	cli.run("routines", "run", questionRoutineID, "--request-id", "cleanstate-question-run")

	questionID := ""
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && questionID == "" {
		for _, item := range cli.jsonList("connections", "questions") {
			question, _ := item.(map[string]any)
			if question["state"] == "pending" {
				questionID, _ = question["question_id"].(string)
			}
		}
		if questionID == "" {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if questionID == "" {
		t.Fatal("gated write never produced a pending provider question")
	}

	// Replacement through the shipped CLI invalidates the incompatible grant,
	// the pending question, and every binding tied to the prior epoch.
	cli.run("connections", "replace", notionID, "--account-id", "notion-acct-2", "--account-label", "Replacement")
	replaced := cli.runJSON("connections", "inspect", notionID)
	replacedConn, _ := replaced["connection"].(map[string]any)
	if replacedConn["account_epoch"] == notionConn.AccountEpoch {
		t.Fatalf("replacement did not change the account epoch: %+v", replacedConn)
	}
	grantsAfter := cli.jsonList("connections", "grant", "list", notionID)
	grantRevoked := false
	for _, item := range grantsAfter {
		grant, _ := item.(map[string]any)
		if grant["grant_id"] == notionGrantID && grant["revoked_at"] != nil && grant["revoked_at"] != float64(0) {
			grantRevoked = true
		}
	}
	if !grantRevoked {
		t.Fatalf("replacement did not revoke the incompatible grant: %+v", grantsAfter)
	}
	questionInvalidated := false
	for _, item := range cli.jsonList("connections", "questions") {
		question, _ := item.(map[string]any)
		if question["question_id"] == questionID && question["state"] == "invalidated" {
			questionInvalidated = true
		}
	}
	if !questionInvalidated {
		t.Fatal("replacement did not invalidate the pending provider question")
	}

	// Secrets never entered stdout, SQLite, custody plaintext, or any artifact.
	assertRuntimeFreeOfSecrets(t, runtimeDir, secrets)
	stdoutText := cli.out.String()
	for _, secret := range secrets {
		if strings.Contains(stdoutText, secret) {
			t.Fatalf("secret material %q appeared in CLI stdout", secret)
		}
	}
}

func inspectStoreConnection(runtimeDir, connectionID string) (struct{ ConnectionID, AccountEpoch string }, error) {
	var result struct{ ConnectionID, AccountEpoch string }
	out := &bytes.Buffer{}
	old := cliStdout
	cliStdout = out
	defer func() { cliStdout = old }()
	if err := run([]string{"connections", "inspect", connectionID, "--json"}); err != nil {
		return result, err
	}
	var decoded map[string]any
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
		return result, err
	}
	connection, _ := decoded["connection"].(map[string]any)
	result.ConnectionID, _ = connection["connection_id"].(string)
	result.AccountEpoch, _ = connection["account_epoch"].(string)
	return result, nil
}

func assertRuntimeFreeOfSecrets(t *testing.T, runtimeDir string, secrets []string) {
	t.Helper()
	err := filepath.Walk(runtimeDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if info.Size() > 64<<20 {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, secret := range secrets {
			if bytes.Contains(body, []byte(secret)) {
				t.Errorf("secret material %q present in runtime artifact %s", secret, path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestOAuthStartConsumesClientAndRelaySecretsFromOnePipe(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "sum-dual-secret-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("SUM_STATE_DIR", root)
	runtimeDir := filepath.Join(root, "sum", "runtime")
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
	oauthProvider := newOAuthProviderFake(t)
	cli := newCLIHarness(t)
	added := cli.runJSON("connections", "add", "--provider", "google", "--server-url", oauthProvider.endpoint(""), "--account-id", "google-acct", "--account-label", "Google Research")
	connectionID, _ := added["connection_id"].(string)
	if connectionID == "" {
		t.Fatalf("connection registration: %+v", added)
	}
	cli.in.WriteString("client-secret-dual-test\nrelay-secret-dual-test\n")
	started := cli.runJSON("connections", "oauth", "start", connectionID,
		"--client-id", "google-client",
		"--auth-endpoint", oauthProvider.endpoint("/authorize"),
		"--token-endpoint", oauthProvider.endpoint("/token"),
		"--identity-endpoint", oauthProvider.endpoint("/identity-google"),
		"--redirect-uri", "http://127.0.0.1:"+freeLoopbackPort(t)+"/callback",
		"--client-secret-stdin",
		"--relay-secret-stdin")
	if started["attempt_id"] == "" || started["authorization_url"] == "" {
		t.Fatalf("oauth start with dual stdin secrets failed: %+v\noutput:\n%s", started, cli.out.String())
	}
	if strings.Contains(cli.out.String(), "client-secret-dual-test") || strings.Contains(cli.out.String(), "relay-secret-dual-test") {
		t.Fatalf("oauth start output leaked a stdin secret:\n%s", cli.out.String())
	}
	assertRuntimeFreeOfSecrets(t, runtimeDir, []string{"client-secret-dual-test", "relay-secret-dual-test"})

	notionAdd := cli.runJSON("connections", "add", "--provider", "notion", "--server-url", oauthProvider.endpoint(""), "--account-id", "notion-acct", "--account-label", "Notion Workspace", "--workspace-id", "ws-1")
	notionID, _ := notionAdd["connection_id"].(string)
	if notionID == "" {
		t.Fatalf("notion registration: %+v", notionAdd)
	}
	grant := cli.runJSON("connections", "grant", "add", notionID, "--action", "notion.update_page", "--database-id", "parent-1")
	scope, _ := grant["target_scope"].(map[string]any)
	if scope["parent_id"] != "parent-1" {
		t.Fatalf("database-id CLI grant did not map to parent scope: %+v", grant)
	}
	if err = run([]string{"connections", "grant", "add", notionID, "--action", "notion.update_page", "--parent-id", "parent-1", "--database-id", "parent-2"}); err == nil || !strings.Contains(err.Error(), "aliases conflict") {
		t.Fatalf("conflicting parent/database CLI aliases: %v", err)
	}
}
