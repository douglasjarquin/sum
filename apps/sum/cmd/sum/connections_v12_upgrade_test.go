package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/backup"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth/mcpauthtest"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// v12 connection ids and identities, as the frozen fixture holds them.
const (
	v12GoogleConnection = "cn_01a29816-ed8f-7199-b273-c3e5ee669da4"
	v12NotionConnection = "cn_01a29816-edbd-727e-878e-632b1793a73d"
	v12NotionMember     = "notion-member-fixture"
	v12NotionWorkspace  = "notion-workspace-fixture"
	notionHostedMCPURL  = "https://mcp.notion.com/mcp"
)

type routedTransport func(*http.Request) (*http.Response, error)

func (f routedTransport) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

// tableRows reads every row of every table as JSON objects, sorted, so two
// databases can be compared row for row.
func tableRows(t *testing.T, db *sql.DB) map[string][]map[string]any {
	t.Helper()
	tables, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var name string
		if err = tables.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err = tables.Close(); err != nil {
		t.Fatal(err)
	}
	all := map[string][]map[string]any{}
	for _, name := range names {
		rows, err := db.Query(`SELECT * FROM "` + name + `"`)
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		all[name] = []map[string]any{}
		for rows.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for index := range values {
				pointers[index] = &values[index]
			}
			if err = rows.Scan(pointers...); err != nil {
				t.Fatal(err)
			}
			row := map[string]any{}
			for index, column := range columns {
				if raw, ok := values[index].([]byte); ok {
					values[index] = string(raw)
				}
				row[column] = values[index]
			}
			all[name] = append(all[name], row)
		}
		if err = rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return all
}

// projected renders rows restricted to the given columns, sorted.
func projected(t *testing.T, rows []map[string]any, columns []string) []string {
	t.Helper()
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		kept := map[string]any{}
		for _, column := range columns {
			kept[column] = row[column]
		}
		encoded, err := json.Marshal(kept)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(encoded))
	}
	slices.Sort(out)
	return out
}

func columnsOf(rows []map[string]any) []string {
	if len(rows) == 0 {
		return nil
	}
	columns := make([]string, 0, len(rows[0]))
	for column := range rows[0] {
		columns = append(columns, column)
	}
	slices.Sort(columns)
	return columns
}

func requireRowsPreserved(t *testing.T, label string, before, after map[string][]map[string]any) {
	t.Helper()
	for table, rows := range before {
		later, ok := after[table]
		if !ok {
			t.Fatalf("%s dropped table %s", label, table)
		}
		columns := columnsOf(rows)
		if want, got := projected(t, rows, columns), projected(t, later, columns); !slices.Equal(want, got) {
			t.Fatalf("%s changed %s rows:\nbefore %v\nafter  %v", label, table, want, got)
		}
	}
}

// A Sum state database written by schema v12, with operator-configured OAuth
// for both a Google and a Notion connection, upgrades to v13 with every row
// intact. The operator then keeps Google as it was and moves Notion to the
// hosted MCP server's own OAuth with oauth start and complete, and a backup
// and in-place restore of the upgraded runtime round-trips every row.
func TestV12OAuthConnectionsUpgradeAndMoveNotionToHostedMCP(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("testdata", "v12-oauth-connections.sql"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp("/tmp", "sum-v12-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("SUM_STATE_DIR", root)
	runtimeDir := filepath.Join(root, "sum", "runtime")
	if err = os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(runtimeDir, "state.sqlite")
	raw, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = raw.Exec(string(script)); err != nil {
		t.Fatal(err)
	}
	var version int
	if err = raw.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 12 {
		t.Fatalf("fixture schema version %d %v", version, err)
	}
	v12 := tableRows(t, raw)
	if len(v12["connections"]) != 2 || len(v12["oauth_configs"]) != 2 || len(v12["oauth_attempts"]) != 2 {
		t.Fatalf("fixture rows: %d connections, %d configs, %d attempts", len(v12["connections"]), len(v12["oauth_configs"]), len(v12["oauth_attempts"]))
	}
	if err = raw.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(databasePath, 0600); err != nil { // as the v12 host kept it
		t.Fatal(err)
	}

	// The upgrade keeps every v12 row and fills the new columns with their
	// empty defaults.
	upgraded, err := store.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	google, err := upgraded.InspectConnection(t.Context(), v12GoogleConnection)
	if err != nil {
		t.Fatal(err)
	}
	notion, err := upgraded.InspectConnection(t.Context(), v12NotionConnection)
	if err != nil {
		t.Fatal(err)
	}
	if err = upgraded.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err = sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if err = raw.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 13 {
		t.Fatalf("upgraded schema version %d %v", version, err)
	}
	v13 := tableRows(t, raw)
	requireRowsPreserved(t, "the v12 to v13 upgrade", v12, v13)
	for _, table := range []string{"oauth_configs", "oauth_attempts"} {
		for _, row := range v13[table] {
			if row["issuer"] != "" || row["resource"] != "" || row["issuer_parameter_required"] != int64(0) {
				t.Fatalf("upgraded %s row has non-default discovery columns: %v", table, row)
			}
		}
	}
	if err = raw.Close(); err != nil {
		t.Fatal(err)
	}
	legacyNotionConfig := v13["oauth_configs"][slices.IndexFunc(v13["oauth_configs"], func(row map[string]any) bool { return row["connection_id"] == v12NotionConnection })]

	// The custody the v12 runtime held: each connection's credential and the
	// operator's client secret. Notion's access token has expired.
	custody, err := auth.OpenFileCustody(filepath.Join(runtimeDir, "custody"))
	if err != nil {
		t.Fatal(err)
	}
	for _, credential := range []struct {
		key   string
		value auth.Credential
	}{
		{auth.CredentialKey(google.ConnectionID, google.AccountEpoch), auth.Credential{AccessToken: "v12-google-access", RefreshToken: "v12-google-refresh", TokenType: "Bearer", ExpiresAt: time.Now().Add(24 * time.Hour).UnixMilli()}},
		{auth.CredentialKey(notion.ConnectionID, notion.AccountEpoch), auth.Credential{AccessToken: "v12-notion-access", RefreshToken: "v12-notion-refresh", TokenType: "Bearer", ExpiresAt: time.Now().Add(-time.Hour).UnixMilli()}},
		{"oauth-client-secret/" + google.ConnectionID + "/" + google.AccountEpoch, auth.Credential{AccessToken: "v12-google-client-secret"}},
		{"oauth-client-secret/" + notion.ConnectionID + "/" + notion.AccountEpoch, auth.Credential{AccessToken: "v12-notion-client-secret"}},
	} {
		if err = custody.Put(t.Context(), credential.key, credential.value); err != nil {
			t.Fatal(err)
		}
	}

	// Notion's hosted MCP server and its authorization server are local
	// fakes. No request leaves the machine: mcp.notion.com is routed to the
	// fake, loopback passes, and any other host is refused and recorded.
	authorization := mcpauthtest.New(t, mcpauthtest.Options{TLS: true, ResourceURL: notionHostedMCPURL})
	authorization.Identity = map[string]any{"user_id": v12NotionMember, "workspace_id": v12NotionWorkspace, "workspace_name": "Fixture Workspace"}
	resource := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if authorization.Gate(w, r, nil) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	defer resource.Close()
	resourceURL, err := url.Parse(resource.URL)
	if err != nil {
		t.Fatal(err)
	}
	trusted := authorization.Client().Transport
	var refusedMu sync.Mutex
	var refused []string
	original := http.DefaultTransport
	http.DefaultTransport = routedTransport(func(request *http.Request) (*http.Response, error) {
		switch host := request.URL.Hostname(); {
		case request.URL.Host == "mcp.notion.com":
			routed := request.Clone(request.Context())
			routed.URL.Host = resourceURL.Host
			routed.Host = resourceURL.Host
			return trusted.RoundTrip(routed)
		case host == "127.0.0.1" || host == "::1" || host == "localhost":
			return trusted.RoundTrip(request)
		default:
			refusedMu.Lock()
			refused = append(refused, request.Method+" "+request.URL.Host+request.URL.Path)
			refusedMu.Unlock()
			return nil, errors.New("test transport refuses requests that would leave the machine")
		}
	})
	t.Cleanup(func() { http.DefaultTransport = original })
	requireNothingRefused := func(step string) {
		t.Helper()
		refusedMu.Lock()
		defer refusedMu.Unlock()
		if len(refused) != 0 {
			t.Fatalf("%s tried to reach %v", step, refused)
		}
	}

	h, err := host.Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	hostClosed := false
	closeHost := func() {
		if !hostClosed {
			hostClosed = true
			_ = h.Close()
			<-done
		}
	}
	defer closeHost()
	cli := newCLIHarness(t)
	inspect := func(connectionID string) map[string]any {
		t.Helper()
		inspected := cli.runJSON("connections", "inspect", connectionID)
		connection, _ := inspected["connection"].(map[string]any)
		connection["credential_state"] = inspected["credential_state"]
		return connection
	}

	// Google is untouched by the upgrade.
	if connection := inspect(v12GoogleConnection); connection["status"] != "active" || connection["credential_state"] != auth.StateReady {
		t.Fatalf("upgraded Google connection: %v", connection)
	}
	// The v12 Notion credential came from an operator-configured client, not
	// from the hosted MCP server's authorization server. The host retires it
	// while it opens, before it serves a request or its renewal loop runs, so
	// the outcome does not depend on which comes first: the connection asks
	// for oauth start, the credential is never sent again, and the operator's
	// refresh is refused without a request.
	const preDiscoveryReason = "this connection was authorized with an operator-configured OAuth client, not by its hosted MCP server's own authorization server; run oauth start to authorize it again"
	if connection := inspect(v12NotionConnection); connection["status"] != "reauth_required" || connection["health_reason"] != preDiscoveryReason || connection["credential_state"] != auth.StateReauthRequired {
		t.Fatalf("v12 Notion connection after the host opened: %v", connection)
	}
	before := cli.out.Len()
	err = run([]string{"connections", "oauth", "refresh", v12NotionConnection})
	if err == nil || !strings.Contains(err.Error(), "connection cannot refresh OAuth credentials in its current state") {
		t.Fatalf("refresh of the retired v12 Notion credential: %v\n%s", err, cli.out.String()[before:])
	}
	requireNothingRefused("refreshing the v12 Notion credential")
	if authorization.Registrations() != 0 || len(authorization.Requests()) != 0 {
		t.Fatalf("retiring the v12 Notion credential reached the authorization server: %d requests", len(authorization.Requests()))
	}
	if connection := inspect(v12NotionConnection); connection["status"] != "reauth_required" || connection["health_reason"] != preDiscoveryReason {
		t.Fatalf("v12 Notion connection after its refresh: %v", connection)
	}

	// oauth start discovers the hosted server and registers a new public
	// client; the operator-configured v12 client is not reused.
	redirectURI := "http://127.0.0.1:" + freeLoopbackPort(t) + "/callback"
	before = cli.out.Len()
	cli.run("connections", "oauth", "start", v12NotionConnection, "--redirect-uri", redirectURI)
	started := cli.out.String()[before:]
	for _, want := range []string{"oauth client: registered a new public client at the provider's authorization server", "open this URL in your browser:", "sum connections oauth complete " + v12NotionConnection + " --attempt-id ", "--redirect-url-stdin"} {
		if !strings.Contains(started, want) {
			t.Fatalf("oauth start output lacks %q:\n%s", want, started)
		}
	}
	if authorization.Registrations() != 1 {
		t.Fatalf("registrations after oauth start: %d", authorization.Registrations())
	}
	var authorizationURL, attemptID string
	for _, line := range strings.Split(started, "\n") {
		if strings.HasPrefix(line, "https://") {
			authorizationURL = line
		}
		if rest, ok := strings.CutPrefix(line, "authorization attempt: "); ok {
			attemptID, _, _ = strings.Cut(rest, " ")
		}
	}
	if !strings.HasPrefix(authorizationURL, authorization.Issuer()) || attemptID == "" {
		t.Fatalf("authorization URL %q attempt %q", authorizationURL, attemptID)
	}
	// Until the operator completes it, the start changes nothing a refresh
	// reads.
	raw, err = sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	pending := tableRows(t, raw)
	if err = raw.Close(); err != nil {
		t.Fatal(err)
	}
	if want, got := projected(t, v13["oauth_configs"], columnsOf(v13["oauth_configs"])), projected(t, pending["oauth_configs"], columnsOf(v13["oauth_configs"])); !slices.Equal(want, got) {
		t.Fatalf("oauth start changed oauth_configs before completion:\nbefore %v\nafter  %v", want, got)
	}

	// The browser step and completion. The fixture's Notion connection names
	// its member and workspace, so the returned identity must match them.
	cli.in.WriteString(browserReturn(t, authorizationURL) + "\n")
	before = cli.out.Len()
	cli.run("connections", "oauth", "complete", v12NotionConnection, "--attempt-id", attemptID, "--redirect-url-stdin")
	requireNothingRefused("moving Notion to hosted MCP OAuth")
	if connection := inspect(v12NotionConnection); connection["status"] != "active" || connection["credential_state"] != auth.StateReady || connection["account_id"] != v12NotionMember || connection["workspace_id"] != v12NotionWorkspace {
		t.Fatalf("Notion connection after hosted authorization: %v\n%s", connection, cli.out.String()[before:])
	}
	cli.run("connections", "oauth", "refresh", v12NotionConnection)
	requireNothingRefused("refreshing the hosted Notion credential")

	// The upgraded runtime backs up and restores in place with every row.
	closeHost()
	raw, err = sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	beforeBackup := tableRows(t, raw)
	if err = raw.Close(); err != nil {
		t.Fatal(err)
	}
	moved := beforeBackup["oauth_configs"][slices.IndexFunc(beforeBackup["oauth_configs"], func(row map[string]any) bool { return row["connection_id"] == v12NotionConnection })]
	if moved["issuer"] != authorization.Issuer() || moved["resource"] != notionHostedMCPURL || moved["client_id"] == legacyNotionConfig["client_id"] || moved["has_client_secret"] != int64(0) || moved["identity_endpoint"] != "" {
		t.Fatalf("Notion config after hosted authorization: %v", moved)
	}
	if _, err = custody.Get(t.Context(), "oauth-client-secret/"+notion.ConnectionID+"/"+notion.AccountEpoch); err == nil {
		t.Fatal("the v12 Notion client secret outlived the hosted authorization")
	}
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err = backup.Backup(context.Background(), runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	report, err := backup.Restore(context.Background(), backupDir, runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	if !report.CustodyPreserved || len(report.ReauthRequired) != 0 {
		t.Fatalf("in-place restore: %+v", report)
	}
	raw, err = sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	restored := tableRows(t, raw)
	if err = raw.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 13 {
		t.Fatalf("restored schema version %d %v", version, err)
	}
	if err = raw.Close(); err != nil {
		t.Fatal(err)
	}
	requireRowsPreserved(t, "backup and restore", beforeBackup, restored)
	reopened, err := store.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if err = reopened.Close(); err != nil {
		t.Fatal(err)
	}
	requireNothingRefused("the upgrade test")
}
