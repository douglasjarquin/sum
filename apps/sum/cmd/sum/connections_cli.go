package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/redact"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// cliStdout and cliStdin are the operator-facing IO streams. Tests swap them;
// secrets are only ever read from cliStdin, never from argv.
var (
	cliStdout io.Writer = os.Stdout
	cliStdin  io.Reader = os.Stdin
)

type stringList []string

func (list *stringList) String() string { return strings.Join(*list, ",") }
func (list *stringList) Set(value string) error {
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			return errors.New("empty list item")
		}
		*list = append(*list, item)
	}
	return nil
}

var providerDefaults = map[string]struct {
	serverURL string
	actions   []string
}{
	"notion": {serverURL: "https://mcp.notion.com/mcp", actions: []string{"notion.search", "notion.read_page", "notion.update_page", "notion.append_brief"}},
	"google": {serverURL: "https://www.googleapis.com", actions: []string{"google.drive.search", "google.docs.read"}},
	"github": {serverURL: "https://api.github.com", actions: []string{"github.repo.read", "github.ci.list_runs", "github.pr.read"}},
}

// Provider-specific synopses. The connections group help, the oauth group
// help, and each leaf command's help all print these same lines, so no help
// form can describe a flow another form contradicts.
const (
	addHostedSynopsis             = "sum connections add --provider notion --account-label LABEL [--account-id ID --workspace-id ID] [flags] [--json]   (hosted MCP: omit both ids to confirm them at the first oauth complete)"
	addOperatorSynopsis           = "sum connections add --provider google|github --account-id ID --account-label LABEL [flags] [--json]"
	oauthStartHostedSynopsis      = "sum connections oauth start CONNECTION --redirect-uri URL [--register-client] [--mode MODE] [--json]   (hosted MCP: notion)"
	oauthStartOperatorSynopsis    = "sum connections oauth start CONNECTION --client-id ID --auth-endpoint URL --token-endpoint URL --redirect-uri URL [flags] [--json]   (google, github)"
	oauthCompleteHostedSynopsis   = "sum connections oauth complete CONNECTION --attempt-id ID (--redirect-url-stdin | --redirect-url URL) [--accept-identity] [--json]   (hosted MCP: notion; only the full redirect URL carries the issuer it requires)"
	oauthCompleteOperatorSynopsis = "sum connections oauth complete CONNECTION --attempt-id ID (--redirect-url URL | --redirect-url-stdin | --code CODE --state STATE | --code-stdin --state STATE) [--json]   (google, github)"
	oauthRefreshSynopsis          = "sum connections oauth refresh CONNECTION [--json]"
)

func connectionsUsage() string {
	return `sum connections - manage connections to Google, Notion (hosted MCP), and GitHub

usage:
  sum connections list [--json]
  sum connections inspect CONNECTION [--json]
  ` + addHostedSynopsis + `
  ` + addOperatorSynopsis + `
  sum connections register ...                                  (alias of add)
  ` + oauthStartHostedSynopsis + `
  ` + oauthStartOperatorSynopsis + `
  ` + oauthCompleteHostedSynopsis + `
  ` + oauthCompleteOperatorSynopsis + `
  ` + oauthRefreshSynopsis + `
  sum connections reconnect CONNECTION [flags] [--json]
  sum connections grant add CONNECTION --action ACTION [scope flags] [--json]
  sum connections grant list CONNECTION [--json]
  sum connections grant revoke GRANT [--json]
  sum connections pause CONNECTION [--json]
  sum connections resume CONNECTION [--json]
  sum connections replace CONNECTION [flags] [--json]
  sum connections remove CONNECTION [--json]
  sum connections questions [CONNECTION] [--json]
  sum connections answer QUESTION PROVIDER_REQUEST_ID VERSION allow|decline CHOICE [--json]
  sum connections question-reconcile QUESTION [--json]
  sum connections reconcile ACTION_CALL_ID [--json]

add/replace/reconnect flags:
  --provider NAME           notion, google, or github (required for add)
  --server-url URL          provider endpoint; defaults to the hosted endpoint
  --account-id ID           verified provider account id the connection must bind to
                            (notion: the member's user id; omit it with --workspace-id
                            to confirm both from the first sign-in instead)
  --account-label LABEL     human label for the account
  --workspace-id ID         provider workspace id (notion)
  --workspace-label LABEL   human label for the workspace
  --action ACTION           supported action catalog entry (repeatable, comma-separated)
  --event-capability CAP    event capability catalog entry (repeatable, comma-separated)

oauth start flags:
  --redirect-uri URL        loopback redirect URI, e.g. http://127.0.0.1:PORT/callback (required)
  --mode MODE               loopback (default) or relay
  --relay-secret-stdin      read the relay secret privately from stdin (relay mode)
 hosted MCP connections (notion) discover the server's OAuth authorization
 server from the MCP endpoint, register a public OAuth client there once, and
 reuse it; they take no client id, secret, endpoints, or scopes:
  --register-client         explicitly replace the registered client with a new registration
 operator-configured OAuth (google, github):
  --client-id ID            OAuth client id (required)
  --auth-endpoint URL       provider authorization endpoint (required)
  --token-endpoint URL      provider token endpoint (required)
  --identity-endpoint URL   provider identity verification endpoint
  --scope SCOPE             OAuth scope (repeatable, comma-separated)
  --client-secret-stdin     read the client secret privately from stdin

oauth complete flags:
  --redirect-url-stdin      read the full redirect URL privately from stdin (recommended)
  --accept-identity         hosted MCP connection without ids: bind the member and
                            workspace the sign-in returns without the terminal prompt
 a hosted MCP connection takes only the full redirect URL, which carries the
 issuer it checks; --code and --code-stdin are for google and github

grant add scope flags (fail-closed on scopes the provider does not support):
  notion:  --workspace-id ID --page-id ID --parent-id ID (or --database-id ID)
  google:  --folder-id ID --doc-id ID
  github:  --owner OWNER --repo REPO
  --kind KIND               standing (default) or once
  --expires-at MS           optional unix-milliseconds expiry

Secrets and authorization codes are read only from flags the operator typed or
private stdin; they never enter Thread text, model prompts, logs, or artifacts.
--json output is redacted through internal/redact.`
}

type cliConn struct {
	socket string
}

func (c cliConn) call(ctx context.Context, req protocol.Request) (protocol.Response, error) {
	return protocol.Call(ctx, c.socket, req)
}

func printRedactedJSON(value any) error {
	body, err := json.MarshalIndent(redact.Value(value), "", "  ")
	if err != nil {
		return err
	}
	fmt.Fprintln(cliStdout, string(body))
	return nil
}

func printError(err error) error {
	fmt.Fprintln(cliStdout, redact.String(err.Error()))
	return nil
}

// secretLineReader shares one buffered stdin reader across every secret in a
// single CLI invocation. Reusing it is essential: a bufio reader may prefetch
// both piped lines, and discarding that reader would lose the second secret.
type secretLineReader struct {
	reader      *bufio.Reader
	file        *os.File
	interactive bool
}

func newSecretLineReader(source io.Reader) *secretLineReader {
	shared := &secretLineReader{reader: bufio.NewReader(source)}
	if file, ok := source.(*os.File); ok && term.IsTerminal(file.Fd()) {
		shared.file = file
		shared.interactive = true
	}
	return shared
}

func (reader *secretLineReader) readLine() (string, error) {
	if reader.interactive {
		// ReadPassword disables terminal echo while the operator types. It is
		// used only for a real terminal; pipes and test readers use the shared
		// buffered reader below.
		secret, err := term.ReadPassword(reader.file.Fd())
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(secret)), nil
	}
	line, err := reader.reader.ReadString('\n')
	if err != nil && !(errors.Is(err, io.EOF) && line != "") {
		if errors.Is(err, io.EOF) {
			return "", errors.New("no secret available on stdin")
		}
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func readSecretLine(reader io.Reader) (string, error) {
	return newSecretLineReader(reader).readLine()
}

// parseInterspersed parses flags and positional arguments in any order. The
// standard flag package stops at the first positional token, but operators
// write commands like `sum connections inspect cn_1 --json`, so parsing
// resumes after each positional. A `--` terminator ends flag parsing for the
// remainder exactly as it does in the standard package.
func parseInterspersed(set *flag.FlagSet, args []string) ([]string, error) {
	if len(args) != 0 && args[0] == "help" {
		set.Usage()
		return nil, flag.ErrHelp
	}
	head := args
	var tail []string
	for index, arg := range args {
		if arg == "--" {
			head = args[:index]
			tail = args[index+1:]
			break
		}
	}
	var positional []string
	rest := head
	for {
		if err := set.Parse(rest); err != nil {
			return nil, err
		}
		rest = set.Args()
		if len(rest) == 0 {
			return append(positional, tail...), nil
		}
		positional = append(positional, rest[0])
		rest = rest[1:]
	}
}

var leafCommandUsage = map[string]string{
	"connections list":               "sum connections list [--json]",
	"connections inspect":            "sum connections inspect CONNECTION [--json]",
	"connections add":                addHostedSynopsis + "\n  " + addOperatorSynopsis,
	"connections oauth start":        oauthStartHostedSynopsis + "\n  " + oauthStartOperatorSynopsis,
	"connections oauth complete":     oauthCompleteHostedSynopsis + "\n  " + oauthCompleteOperatorSynopsis,
	"connections oauth refresh":      oauthRefreshSynopsis,
	"connections reconnect":          "sum connections reconnect CONNECTION [flags] [--json]",
	"connections replace":            "sum connections replace CONNECTION [flags] [--json]",
	"connections grant add":          "sum connections grant add CONNECTION --action ACTION [scope flags] [--json]",
	"connections grant list":         "sum connections grant list CONNECTION [--json]",
	"connections grant revoke":       "sum connections grant revoke GRANT [--json]",
	"connections pause":              "sum connections pause CONNECTION [--json]",
	"connections resume":             "sum connections resume CONNECTION [--json]",
	"connections remove":             "sum connections remove CONNECTION [--json]",
	"connections questions":          "sum connections questions [CONNECTION] [--json]",
	"connections answer":             "sum connections answer QUESTION PROVIDER_REQUEST_ID VERSION allow|decline CHOICE [--json]",
	"connections question-reconcile": "sum connections question-reconcile QUESTION [--json]",
	"connections reconcile":          "sum connections reconcile ACTION_CALL_ID [--json]",
	"routines list":                  "sum routines list [--space SPACE] [--json]",
	"routines create":                "sum routines create [--space SPACE] (--spec-file PATH | --spec-stdin) [--request-id ID] [--json]",
	"routines inspect":               "sum routines inspect [--space SPACE] ROUTINE [--json]",
	"routines preview":               "sum routines preview [--space SPACE] ROUTINE [COUNT] [--json]",
	"routines enable":                "sum routines enable [--space SPACE] ROUTINE REVISION [--json]",
	"routines run":                   "sum routines run [--space SPACE] ROUTINE [--request-id ID] [--json]",
	"routines run-inspect":           "sum routines run-inspect [--space SPACE] RUN_ID [--json]",
	"routines history":               "sum routines history [--space SPACE] ROUTINE [--json]",
	"routines pause":                 "sum routines pause [--space SPACE] ROUTINE REVISION [--json]",
	"routines resume":                "sum routines resume [--space SPACE] ROUTINE REVISION [--json]",
	"routines delete":                "sum routines delete [--space SPACE] ROUTINE REVISION [--json]",
	"tasks board":                    "sum tasks board [--space SPACE] [--json]",
	"tasks create":                   "sum tasks create [--space SPACE] --policy on-request|when-ready [--request-id ID] TITLE... [--json]",
	"tasks inspect":                  "sum tasks inspect [--space SPACE] TASK [--json]",
	"tasks queue":                    "sum tasks queue [--space SPACE] TASK --expected-revision N [--json]",
	"tasks start":                    "sum tasks start [--space SPACE] TASK --expected-revision N [--json]",
	"tasks park":                     "sum tasks park [--space SPACE] TASK --expected-revision N [--json]",
	"tasks resume":                   "sum tasks resume [--space SPACE] TASK --expected-revision N [--json]",
	"tasks cancel":                   "sum tasks cancel [--space SPACE] TASK --expected-revision N [--json]",
	"tasks close":                    "sum tasks close [--space SPACE] TASK AUTHORITY EVIDENCE... --expected-revision N [--json]",
	"tasks record-turn":              "sum tasks record-turn [--space SPACE] TASK INTENT KIND (--text TEXT | --text-stdin) [--artifact-host HOST --artifact-path PATH] [--request-id ID] [--json]",
	"tasks link-factory":             "sum tasks link-factory [--space SPACE] TASK OWNER/REPO ISSUE [--json]",
	"results list":                   "sum results list [--space SPACE] [--json]",
	"results inspect":                "sum results inspect [--space SPACE] RESULT [--json]",
	"results export":                 "sum results export [--space SPACE] RESULT [--json]",
	"results add":                    "sum results add [--space SPACE] (--input-file PATH | --input-stdin) [--request-id ID] [--json]",
}

func newFlagSet(name string) *flag.FlagSet {
	set := flag.NewFlagSet(name, flag.ContinueOnError)
	set.SetOutput(cliStdout)
	set.Usage = func() {
		fmt.Fprintf(set.Output(), "Usage of %s:\n", name)
		if usage := leafCommandUsage[name]; usage != "" {
			fmt.Fprintf(set.Output(), "  %s\n", usage)
		}
		fmt.Fprintln(set.Output(), "flags:")
		set.PrintDefaults()
	}
	return set
}

type specFlags struct {
	provider       string
	serverURL      string
	accountID      string
	accountLabel   string
	workspaceID    string
	workspaceLabel string
	actions        stringList
	events         stringList
}

func (flags *specFlags) bind(set *flag.FlagSet) {
	set.StringVar(&flags.provider, "provider", "", "connection provider: notion, google, or github")
	set.StringVar(&flags.serverURL, "server-url", "", "provider endpoint URL (defaults to the hosted endpoint)")
	set.StringVar(&flags.accountID, "account-id", "", "verified provider account id")
	set.StringVar(&flags.accountLabel, "account-label", "", "account display label")
	set.StringVar(&flags.workspaceID, "workspace-id", "", "provider workspace id")
	set.StringVar(&flags.workspaceLabel, "workspace-label", "", "workspace display label")
	set.Var(&flags.actions, "action", "supported action catalog entry (repeatable, comma-separated)")
	set.Var(&flags.events, "event-capability", "event capability catalog entry (repeatable, comma-separated)")
}

func (flags specFlags) spec(existing *store.Connection) (store.ConnectionSpec, error) {
	var spec store.ConnectionSpec
	provider := flags.provider
	serverURL := flags.serverURL
	accountID := flags.accountID
	accountLabel := flags.accountLabel
	workspaceID := flags.workspaceID
	workspaceLabel := flags.workspaceLabel
	actions := append([]string{}, flags.actions...)
	events := append([]string{}, flags.events...)
	if existing != nil {
		if provider == "" {
			provider = existing.Provider
		}
		if serverURL == "" {
			serverURL = existing.ServerURL
		}
		if accountID == "" {
			accountID = existing.AccountID
		}
		if accountLabel == "" {
			accountLabel = existing.AccountLabel
		}
		if workspaceID == "" {
			workspaceID = existing.WorkspaceID
		}
		if workspaceLabel == "" {
			workspaceLabel = existing.WorkspaceLabel
		}
		if len(actions) == 0 {
			actions = append([]string{}, existing.SupportedActions...)
		}
		if len(events) == 0 {
			events = append([]string{}, existing.EventCapabilities...)
		}
	}
	if provider == "" {
		return spec, errors.New("--provider is required")
	}
	defaults, ok := providerDefaults[provider]
	if !ok {
		return spec, fmt.Errorf("unsupported provider %q: must be notion, google, or github", provider)
	}
	if serverURL == "" {
		serverURL = defaults.serverURL
	}
	if len(actions) == 0 {
		actions = append([]string{}, defaults.actions...)
	}
	if events == nil {
		events = []string{}
	}
	spec = store.ConnectionSpec{Provider: provider, AccountID: accountID, AccountLabel: accountLabel, WorkspaceID: workspaceID, WorkspaceLabel: workspaceLabel, ServerURL: serverURL, SupportedActions: actions, EventCapabilities: events}
	if store.HostedMCPProvider(provider) {
		if spec.AccountLabel == "" {
			return spec, errors.New("--account-label is required")
		}
		if (spec.AccountID == "") != (spec.WorkspaceID == "") {
			return spec, errors.New("a hosted MCP connection takes both --account-id and --workspace-id, or neither so the first oauth complete shows the member and workspace the sign-in returns for you to confirm")
		}
		return spec, nil
	}
	if spec.AccountID == "" || spec.AccountLabel == "" {
		return spec, errors.New("--account-id and --account-label are required")
	}
	return spec, nil
}

func runConnections(runtimeDir string, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		fmt.Fprintln(cliStdout, connectionsUsage())
		return nil
	}
	client := cliConn{socket: filepath.Join(runtimeDir, "host.sock")}
	ctx := context.Background()
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "list":
		return connectionsList(ctx, client, rest)
	case "inspect":
		return connectionsInspect(ctx, client, rest)
	case "add", "register":
		return connectionsAdd(ctx, client, rest)
	case "oauth":
		return connectionsOAuth(ctx, client, rest)
	case "reconnect", "replace":
		return connectionsReplace(ctx, client, rest, sub)
	case "grant":
		return connectionsGrant(ctx, client, rest)
	case "pause", "resume", "remove":
		return connectionsLifecycle(ctx, client, sub, rest)
	case "questions":
		return connectionsQuestions(ctx, client, rest)
	case "answer":
		return connectionsAnswer(ctx, client, rest)
	case "question-reconcile":
		return connectionsQuestionReconcile(ctx, client, rest)
	case "reconcile":
		return connectionsReconcile(ctx, client, rest)
	default:
		return fmt.Errorf("unknown connections subcommand %q\n%s", sub, connectionsUsage())
	}
}

func parseJSONFlag(set *flag.FlagSet) *bool {
	jsonOut := set.Bool("json", false, "print redacted JSON output")
	return jsonOut
}

func connectionsList(ctx context.Context, client cliConn, args []string) error {
	set := newFlagSet("connections list")
	jsonOut := parseJSONFlag(set)
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return flagHelpError(err)
	}
	if len(positional) != 0 {
		return errors.New("usage: sum connections list [--json]")
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	response, err := client.call(callCtx, protocol.Request{Command: "list-connections"})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printRedactedJSON(response.Connections)
	}
	if len(response.Connections) == 0 {
		fmt.Fprintln(cliStdout, "no connections registered")
		return nil
	}
	// Health goes beside status: an active connection whose credential is
	// unverified must not print like a healthy one.
	for _, connection := range response.Connections {
		fmt.Fprintf(cliStdout, "%s\t%s\t%s\thealth=%s\taccount=%s\tworkspace=%s\t%s\n", connection.ConnectionID, connection.Provider, connection.Status, connection.HealthState, connection.AccountLabel, connection.WorkspaceLabel, redact.String(connection.ServerURL))
	}
	return nil
}

func connectionsInspect(ctx context.Context, client cliConn, args []string) error {
	set := newFlagSet("connections inspect")
	jsonOut := parseJSONFlag(set)
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return flagHelpError(err)
	}
	if len(positional) != 1 {
		return errors.New("usage: sum connections inspect CONNECTION [--json]")
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	response, err := client.call(callCtx, protocol.Request{Command: "inspect-connection", ConnectionID: positional[0]})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printRedactedJSON(map[string]any{"connection": response.Connection, "credential_state": response.CredentialState})
	}
	connection := response.Connection
	accountID, workspaceID := connection.AccountID, connection.WorkspaceID
	if store.ConnectionUnbound(*connection) {
		accountID, workspaceID = "confirmed at the first oauth complete", "confirmed at the first oauth complete"
	}
	fmt.Fprintf(cliStdout, "connection: %s\nprovider: %s\nstatus: %s\naccount: %s (%s)\nworkspace: %s (%s)\nserver: %s\ncredential: %s\nactions: %s\nevent capabilities: %s\nhealth: %s %s\n",
		connection.ConnectionID, connection.Provider, connection.Status, connection.AccountLabel, accountID,
		connection.WorkspaceLabel, workspaceID, redact.String(connection.ServerURL), response.CredentialState,
		strings.Join(connection.SupportedActions, ","), strings.Join(connection.EventCapabilities, ","), connection.HealthState, redact.String(connection.HealthReason))
	return nil
}

func connectionsAdd(ctx context.Context, client cliConn, args []string) error {
	set := newFlagSet("connections add")
	jsonOut := parseJSONFlag(set)
	var flags specFlags
	flags.bind(set)
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return flagHelpError(err)
	}
	if len(positional) != 0 {
		return errors.New("usage:\n  " + addHostedSynopsis + "\n  " + addOperatorSynopsis)
	}
	spec, err := flags.spec(nil)
	if err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	response, err := client.call(callCtx, protocol.Request{Command: "register-connection", ConnectionSpec: &spec})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printRedactedJSON(response.Connection)
	}
	fmt.Fprintf(cliStdout, "connection registered: %s (%s)\n", response.Connection.ConnectionID, response.Connection.Provider)
	if store.HostedMCPProvider(response.Connection.Provider) {
		if store.ConnectionUnbound(*response.Connection) {
			fmt.Fprintln(cliStdout, "member and workspace: confirmed from the first sign-in at oauth complete")
		}
		fmt.Fprintf(cliStdout, "next: sum connections oauth start %s --redirect-uri http://127.0.0.1:PORT/callback\n", response.Connection.ConnectionID)
		return nil
	}
	fmt.Fprintf(cliStdout, "next: sum connections oauth start %s --client-id CLIENT_ID --auth-endpoint URL --token-endpoint URL --redirect-uri URL\n", response.Connection.ConnectionID)
	return nil
}

func inspectConnection(ctx context.Context, client cliConn, connectionID string) (store.Connection, error) {
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	response, err := client.call(callCtx, protocol.Request{Command: "inspect-connection", ConnectionID: connectionID})
	if err != nil {
		return store.Connection{}, err
	}
	if response.Connection == nil {
		return store.Connection{}, errors.New("host did not return the connection")
	}
	return *response.Connection, nil
}

func connectionsOAuthUsage() string {
	return "usage:\n  " + strings.Join([]string{oauthStartHostedSynopsis, oauthStartOperatorSynopsis, oauthCompleteHostedSynopsis, oauthCompleteOperatorSynopsis, oauthRefreshSynopsis}, "\n  ")
}

func connectionsOAuth(ctx context.Context, client cliConn, args []string) error {
	if len(args) == 0 {
		return errors.New(connectionsOAuthUsage())
	}
	if args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		fmt.Fprintln(cliStdout, connectionsOAuthUsage())
		return nil
	}
	switch args[0] {
	case "start":
		return connectionsOAuthStart(ctx, client, args[1:])
	case "complete":
		return connectionsOAuthComplete(ctx, client, args[1:])
	case "refresh":
		return connectionsOAuthRefresh(ctx, client, args[1:])
	default:
		return fmt.Errorf("unknown oauth subcommand %q: expected start, complete, or refresh", args[0])
	}
}

func connectionsOAuthStart(ctx context.Context, client cliConn, args []string) error {
	set := newFlagSet("connections oauth start")
	jsonOut := parseJSONFlag(set)
	clientID := set.String("client-id", "", "OAuth client id")
	authEndpoint := set.String("auth-endpoint", "", "provider authorization endpoint")
	tokenEndpoint := set.String("token-endpoint", "", "provider token endpoint")
	identityEndpoint := set.String("identity-endpoint", "", "provider identity verification endpoint")
	redirectURI := set.String("redirect-uri", "", "loopback redirect URI")
	mode := set.String("mode", "loopback", "oauth mode: loopback or relay")
	var scopes stringList
	set.Var(&scopes, "scope", "OAuth scope (repeatable, comma-separated)")
	clientSecretStdin := set.Bool("client-secret-stdin", false, "read the client secret privately from stdin")
	relaySecretStdin := set.Bool("relay-secret-stdin", false, "read the relay secret privately from stdin")
	registerClient := set.Bool("register-client", false, "hosted MCP: explicitly replace the registered OAuth client with a new registration")
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return flagHelpError(err)
	}
	if len(positional) != 1 {
		return errors.New("usage: sum connections oauth start CONNECTION --redirect-uri URL [flags]")
	}
	connectionID := positional[0]
	if *redirectURI == "" {
		return errors.New("oauth start requires --redirect-uri")
	}
	if *mode != "loopback" && *mode != "relay" {
		return errors.New("--mode must be loopback or relay")
	}
	connection, err := inspectConnection(ctx, client, connectionID)
	if err != nil {
		return err
	}
	hostedMCP := store.HostedMCPProvider(connection.Provider)
	if hostedMCP {
		if *clientID != "" || *authEndpoint != "" || *tokenEndpoint != "" || *identityEndpoint != "" || len(scopes) != 0 || *clientSecretStdin {
			return errors.New("hosted MCP connections discover their authorization server and register their own OAuth client; omit --client-id, --auth-endpoint, --token-endpoint, --identity-endpoint, --scope, and --client-secret-stdin")
		}
	} else {
		if *registerClient {
			return errors.New("--register-client applies only to hosted MCP connections")
		}
		if *clientID == "" || *authEndpoint == "" || *tokenEndpoint == "" {
			return errors.New("oauth start requires --client-id, --auth-endpoint, --token-endpoint, and --redirect-uri")
		}
	}
	var clientSecret, relaySecret string
	secrets := newSecretLineReader(cliStdin)
	if *clientSecretStdin {
		fmt.Fprintln(os.Stderr, "enter the client secret (input is not echoed to logs or artifacts):")
		clientSecret, err = secrets.readLine()
		if err != nil {
			return err
		}
	}
	if *relaySecretStdin {
		fmt.Fprintln(os.Stderr, "enter the relay secret (input is not echoed to logs or artifacts):")
		relaySecret, err = secrets.readLine()
		if err != nil {
			return err
		}
	}
	config := store.OAuthConfig{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, Provider: connection.Provider, ClientID: *clientID, AuthEndpoint: *authEndpoint, TokenEndpoint: *tokenEndpoint, IdentityEndpoint: *identityEndpoint, RedirectURI: *redirectURI, Scopes: append([]string{}, scopes...), Mode: *mode}
	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	response, err := client.call(callCtx, protocol.Request{Command: "start-connection-auth", OAuthConfig: &config, ClientSecret: clientSecret, RelaySecret: relaySecret, RegisterOAuthClient: *registerClient})
	if err != nil {
		return err
	}
	if *jsonOut {
		output := map[string]any{"attempt_id": response.AuthAttemptID, "authorization_url": response.AuthorizationURL, "expires_at": response.AuthExpiresAt}
		if response.OAuthClientRegistration != "" {
			output["client_registration"] = response.OAuthClientRegistration
		}
		return printRedactedJSON(output)
	}
	switch response.OAuthClientRegistration {
	case "registered":
		fmt.Fprintln(cliStdout, "oauth client: registered a new public client at the provider's authorization server")
	case "reused":
		fmt.Fprintln(cliStdout, "oauth client: reused the client registered for this connection")
	}
	fmt.Fprintf(cliStdout, "authorization attempt: %s (expires at %d)\n", response.AuthAttemptID, response.AuthExpiresAt)
	fmt.Fprintf(cliStdout, "open this URL in your browser:\n%s\n", redact.String(response.AuthorizationURL))
	complete := fmt.Sprintf("sum connections oauth complete %s --attempt-id %s --redirect-url-stdin", connectionID, response.AuthAttemptID)
	if *mode == "loopback" {
		fmt.Fprintln(cliStdout, "when the browser says Sum connection authorization is complete, you are done.")
		fmt.Fprintf(cliStdout, "only if the browser page asks you to, or its return never reached the host, complete with: %s\n", complete)
	} else {
		fmt.Fprintf(cliStdout, "after the browser returns, complete with: %s\n", complete)
	}
	return nil
}

// cliIdentityPrompter returns a function that asks the operator a question on
// the terminal and reads the typed answer, or nil when stdin is not a
// terminal and so nobody can answer.
var cliIdentityPrompter = func() func(question string) (string, error) {
	file, ok := cliStdin.(*os.File)
	if !ok || !term.IsTerminal(file.Fd()) {
		return nil
	}
	return func(question string) (string, error) {
		fmt.Fprint(os.Stderr, question)
		line, err := bufio.NewReader(file).ReadString('\n')
		if err != nil && line == "" {
			return "", err
		}
		return strings.TrimSpace(line), nil
	}
}

func connectionsOAuthComplete(ctx context.Context, client cliConn, args []string) error {
	set := newFlagSet("connections oauth complete")
	jsonOut := parseJSONFlag(set)
	attemptID := set.String("attempt-id", "", "authorization attempt id from oauth start")
	redirectURL := set.String("redirect-url", "", "full redirect URL copied from the browser")
	redirectURLStdin := set.Bool("redirect-url-stdin", false, "read the redirect URL privately from stdin")
	code := set.String("code", "", "authorization code (google, github; hosted MCP needs the full redirect URL)")
	codeStdin := set.Bool("code-stdin", false, "read the authorization code privately from stdin (google, github; hosted MCP needs the full redirect URL)")
	state := set.String("state", "", "oauth state value (google, github)")
	acceptIdentity := set.Bool("accept-identity", false, "hosted MCP connection without ids: bind the member and workspace the sign-in returns without the terminal prompt, for non-interactive use")
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return flagHelpError(err)
	}
	if len(positional) != 1 {
		return errors.New("usage:\n  " + oauthCompleteHostedSynopsis + "\n  " + oauthCompleteOperatorSynopsis)
	}
	connectionID := positional[0]
	if *attemptID == "" {
		return errors.New("--attempt-id is required")
	}
	connection, err := inspectConnection(ctx, client, connectionID)
	if err != nil {
		return err
	}
	hostedMCP := store.HostedMCPProvider(connection.Provider)
	if !hostedMCP && *acceptIdentity {
		return errors.New("--accept-identity applies only to hosted MCP connections")
	}
	// Refuse forms a hosted MCP completion cannot use before anything reaches
	// the host, so the authorization attempt stays usable.
	if hostedMCP && (*code != "" || *codeStdin || *state != "") {
		return errors.New("a hosted MCP connection checks the issuer that only the full redirect URL carries, so --code, --code-stdin, and --state cannot complete it; nothing was submitted and the attempt is still usable: rerun with --redirect-url-stdin and paste the browser's full address")
	}
	confirmation := ""
	var prompt func(string) (string, error)
	if store.ConnectionUnbound(connection) {
		if *acceptIdentity {
			confirmation = "accept"
		} else if prompt = cliIdentityPrompter(); prompt != nil {
			confirmation = "prompt"
		} else {
			return errors.New("this connection does not name its member and workspace yet, and stdin is not a terminal on which to confirm the identity the sign-in returns; nothing was submitted and the attempt is still usable: rerun on a terminal, or pass --accept-identity to bind whatever member and workspace the sign-in returns")
		}
	}
	codeValue := *code
	stateValue := *state
	issuerValue := ""
	if *redirectURL != "" || *redirectURLStdin {
		urlText := *redirectURL
		if *redirectURLStdin {
			fmt.Fprintln(os.Stderr, "paste the full redirect URL (input is not echoed to logs or artifacts):")
			urlText, err = readSecretLine(cliStdin)
			if err != nil {
				return err
			}
		}
		codeValue, stateValue, issuerValue, err = parseOAuthRedirect(urlText)
		if err != nil {
			return err
		}
	} else if *codeStdin {
		fmt.Fprintln(cliStdout, "paste the authorization code (input is not echoed to logs or artifacts):")
		codeValue, err = readSecretLine(cliStdin)
		if err != nil {
			return err
		}
	}
	if codeValue == "" || stateValue == "" {
		return errors.New("oauth complete requires the redirect URL or both code and state")
	}
	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	response, err := client.call(callCtx, protocol.Request{Command: "complete-connection-auth", ConnectionID: connectionID, OAuthAttemptID: *attemptID, OAuthCode: codeValue, OAuthState: stateValue, OAuthIssuer: issuerValue, OAuthIdentityConfirmation: confirmation})
	if err != nil {
		return err
	}
	binding := response.OAuthIdentityBinding
	if binding != nil && binding.State == store.IdentityBindingPending {
		if prompt == nil {
			return errors.New("the host is holding a returned identity for confirmation that this command did not ask for")
		}
		fmt.Fprint(os.Stderr, describeReturnedIdentity(connection, binding.ConnectionIdentity))
		answer, promptErr := prompt(identityConfirmationQuestion)
		decision := "decline"
		if promptErr == nil && (strings.EqualFold(answer, "yes") || strings.EqualFold(answer, "y")) {
			decision = "accept"
		}
		confirmCtx, confirmCancel := context.WithTimeout(ctx, 20*time.Second)
		defer confirmCancel()
		response, err = client.call(confirmCtx, protocol.Request{Command: "confirm-connection-identity", ConnectionID: connectionID, OAuthAttemptID: *attemptID, OAuthIdentityConfirmation: decision})
		if err != nil {
			return err
		}
		if promptErr != nil {
			return fmt.Errorf("could not read the confirmation, so the returned credential was discarded and the connection still names no member or workspace: %w", promptErr)
		}
		binding = response.OAuthIdentityBinding
	}
	declined := binding != nil && binding.State == store.IdentityBindingDeclined
	if *jsonOut {
		output := map[string]any{"connection_id": connectionID, "credential_state": response.CredentialState}
		if binding != nil {
			output["identity_binding"] = binding
		}
		if err = printRedactedJSON(output); err != nil {
			return err
		}
	} else if !declined {
		if binding != nil && binding.State == store.IdentityBindingBound {
			fmt.Fprintf(cliStdout, "connection bound to member %s in workspace %s (%s)\n", binding.AccountID, binding.WorkspaceID, workspaceNameText(binding.WorkspaceName))
		}
		fmt.Fprintf(cliStdout, "connection authorized: %s (credential %s)\n", connectionID, response.CredentialState)
	}
	if declined {
		return fmt.Errorf("identity declined: the returned credential was discarded and connection %s still names no member or workspace; to try again, sign in as the intended member after sum connections oauth start %s --redirect-uri SAME_REDIRECT_URI", connectionID, connectionID)
	}
	return nil
}

func workspaceNameText(name string) string {
	if name == "" {
		return "no workspace name returned"
	}
	return name
}

const identityConfirmationQuestion = "Bind this connection to that member user id and workspace id? Type yes within five minutes to confirm; anything else declines: "

// describeReturnedIdentity tells the operator, on their own terminal, which
// member and workspace the sign-in returned before they bind the connection.
// The two ids are what is bound; the workspace name only helps recognize the
// workspace, and cannot tell apart workspaces or members that share a name.
func describeReturnedIdentity(connection store.Connection, identity store.ConnectionIdentity) string {
	return fmt.Sprintf(`The sign-in for connection %s (%s) returned:
  member user id: %s
  workspace id:   %s
  workspace name: %s
Confirming binds this connection to exactly that member user id and workspace id. Every later sign-in must return both ids, and they must match; a refresh checks only the ids it returns.
The workspace name only helps you recognize the workspace: two workspaces, or two members, can share a name.
If you need certainty, decline, and give this connection the ids you checked yourself with --account-id and --workspace-id (sum connections replace %s); a sign-in must then match them before anything is stored.
Nothing is stored until you confirm. The host holds this sign-in in memory for five minutes: if that passes or the host restarts, run sum connections oauth start again.
`, connection.ConnectionID, connection.AccountLabel, identity.AccountID, identity.WorkspaceID, workspaceNameText(identity.WorkspaceName), connection.ConnectionID)
}

// parseOAuthRedirect returns the code, state, and optional iss parameter
// (RFC 9207) of the redirect URL the operator copied from the browser.
func parseOAuthRedirect(text string) (string, string, string, error) {
	text = strings.TrimSpace(text)
	parsed, err := url.Parse(text)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", "", "", errors.New("redirect URL is not a valid absolute URL")
	}
	query := parsed.Query()
	if failure := query.Get("error"); failure != "" {
		return "", "", "", fmt.Errorf("provider returned an authorization error: %s", redact.String(failure))
	}
	codes := query["code"]
	states := query["state"]
	if len(codes) != 1 || len(states) != 1 || codes[0] == "" || states[0] == "" {
		return "", "", "", errors.New("redirect URL does not carry exactly one code and one state")
	}
	issuers := query["iss"]
	if len(issuers) > 1 || (len(issuers) == 1 && issuers[0] == "") {
		return "", "", "", errors.New("redirect URL carries a malformed iss parameter")
	}
	issuer := ""
	if len(issuers) == 1 {
		issuer = issuers[0]
	}
	return codes[0], states[0], issuer, nil
}

func connectionsOAuthRefresh(ctx context.Context, client cliConn, args []string) error {
	set := newFlagSet("connections oauth refresh")
	jsonOut := parseJSONFlag(set)
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return flagHelpError(err)
	}
	if len(positional) != 1 {
		return errors.New("usage: sum connections oauth refresh CONNECTION [--json]")
	}
	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	response, err := client.call(callCtx, protocol.Request{Command: "refresh-connection-auth", ConnectionID: positional[0]})
	if err != nil {
		var rejection *protocol.Rejection
		if errors.As(err, &rejection) && response.CredentialState != "" {
			return fmt.Errorf("%w\n%s", err, refreshFailureGuidance(positional[0], response.CredentialState))
		}
		return err
	}
	if *jsonOut {
		return printRedactedJSON(map[string]any{"connection_id": positional[0], "credential_state": response.CredentialState})
	}
	fmt.Fprintf(cliStdout, "credential refreshed: %s (%s)\n", positional[0], response.CredentialState)
	return nil
}

// refreshFailureGuidance tells the operator what resolves a refresh that
// failed with the credential in state: a credential that needs a new
// authorization only oauth start resolves; any other can also be retried.
func refreshFailureGuidance(connectionID, state string) string {
	start := "sum connections oauth start " + connectionID
	if state == "reauth_required" {
		return "credential " + state + ": run " + start + " to authorize it again"
	}
	return "credential " + state + ": run sum connections oauth refresh " + connectionID + " again to retry, or " + start + " to authorize it again"
}

func connectionsReplace(ctx context.Context, client cliConn, args []string, command string) error {
	set := newFlagSet("connections " + command)
	jsonOut := parseJSONFlag(set)
	var flags specFlags
	flags.bind(set)
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return flagHelpError(err)
	}
	if len(positional) != 1 {
		return fmt.Errorf("usage: sum connections %s CONNECTION [flags] [--json]", command)
	}
	connectionID := positional[0]
	existing, err := inspectConnection(ctx, client, connectionID)
	if err != nil {
		return err
	}
	spec, err := flags.spec(&existing)
	if err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	hostCommand := "replace-connection-account"
	if command == "reconnect" {
		hostCommand = "reconnect-connection"
	}
	response, err := client.call(callCtx, protocol.Request{Command: hostCommand, ConnectionID: connectionID, ConnectionSpec: &spec})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printRedactedJSON(response.Connection)
	}
	fmt.Fprintf(cliStdout, "connection %s: %s (epoch %s); incompatible grants, bindings, and pending questions were invalidated\n", command+"d", connectionID, response.Connection.AccountEpoch)
	fmt.Fprintf(cliStdout, "reauthorize with: sum connections oauth start %s ...\n", connectionID)
	return nil
}

func connectionsGrantUsage() string {
	return `usage:
  sum connections grant add CONNECTION --action ACTION [scope flags] [--json]
  sum connections grant list CONNECTION [--json]
  sum connections grant revoke GRANT [--json]`
}

func connectionsGrant(ctx context.Context, client cliConn, args []string) error {
	if len(args) == 0 {
		return errors.New(connectionsGrantUsage())
	}
	if args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		fmt.Fprintln(cliStdout, connectionsGrantUsage())
		return nil
	}
	switch args[0] {
	case "add":
		return connectionsGrantAdd(ctx, client, args[1:])
	case "list":
		return connectionsGrantList(ctx, client, args[1:])
	case "revoke":
		return connectionsGrantRevoke(ctx, client, args[1:])
	default:
		return fmt.Errorf("unknown grant subcommand %q: expected add, list, or revoke", args[0])
	}
}

func connectionsGrantAdd(ctx context.Context, client cliConn, args []string) error {
	set := newFlagSet("connections grant add")
	jsonOut := parseJSONFlag(set)
	action := set.String("action", "", "action id the grant covers")
	workspaceID := set.String("workspace-id", "", "notion workspace scope")
	pageID := set.String("page-id", "", "notion page scope")
	parentID := set.String("parent-id", "", "notion parent (database or page container) scope")
	databaseID := set.String("database-id", "", "notion database scope (alias of parent)")
	docID := set.String("doc-id", "", "google document scope")
	folderID := set.String("folder-id", "", "google folder scope")
	owner := set.String("owner", "", "github owner scope")
	repo := set.String("repo", "", "github repository scope")
	kind := set.String("kind", "standing", "grant kind: standing or once")
	expiresAt := set.Int64("expires-at", 0, "optional unix-milliseconds expiry")
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return flagHelpError(err)
	}
	if len(positional) != 1 {
		return errors.New("usage: sum connections grant add CONNECTION --action ACTION [scope flags] [--json]")
	}
	connectionID := positional[0]
	if *action == "" {
		return errors.New("--action is required")
	}
	if *kind != "standing" && *kind != "once" {
		return errors.New("--kind must be standing or once")
	}
	connection, err := inspectConnection(ctx, client, connectionID)
	if err != nil {
		return err
	}
	if *parentID != "" && *databaseID != "" && *parentID != *databaseID {
		return errors.New("--parent-id and --database-id aliases conflict")
	}
	parent := *parentID
	if parent == "" {
		parent = *databaseID
	}
	scope := store.TargetScope{WorkspaceID: *workspaceID, PageID: *pageID, ParentID: parent, DocumentID: *docID, FolderID: *folderID, Owner: *owner, Repo: *repo}
	if err = store.ValidateTargetScope(connection.Provider, scope); err != nil {
		return fmt.Errorf("scope is not valid for %s: %w", connection.Provider, err)
	}
	spec := store.GrantSpec{ConnectionID: connectionID, AccountEpoch: connection.AccountEpoch, ActionID: *action, TargetScope: scope, GrantKind: *kind, GrantedBy: "local-user", OriginatingAuthority: "cli", ExpiresAt: *expiresAt}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	response, err := client.call(callCtx, protocol.Request{Command: "grant-connection", GrantSpec: &spec})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printRedactedJSON(response.ConnectionGrant)
	}
	fmt.Fprintf(cliStdout, "grant recorded: %s action=%s kind=%s\n", response.ConnectionGrant.GrantID, response.ConnectionGrant.ActionID, response.ConnectionGrant.GrantKind)
	return nil
}

func connectionsGrantList(ctx context.Context, client cliConn, args []string) error {
	set := newFlagSet("connections grant list")
	jsonOut := parseJSONFlag(set)
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return flagHelpError(err)
	}
	if len(positional) != 1 {
		return errors.New("usage: sum connections grant list CONNECTION [--json]")
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	response, err := client.call(callCtx, protocol.Request{Command: "list-connection-grants", ConnectionID: positional[0]})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printRedactedJSON(response.ConnectionGrants)
	}
	if len(response.ConnectionGrants) == 0 {
		fmt.Fprintln(cliStdout, "no grants recorded")
		return nil
	}
	for _, grant := range response.ConnectionGrants {
		scope, _ := json.Marshal(grant.TargetScope)
		state := "active"
		if grant.RevokedAt != 0 {
			state = "revoked"
		}
		fmt.Fprintf(cliStdout, "%s\t%s\t%s\t%s\t%s\n", grant.GrantID, grant.ActionID, grant.GrantKind, state, string(scope))
	}
	return nil
}

func connectionsGrantRevoke(ctx context.Context, client cliConn, args []string) error {
	set := newFlagSet("connections grant revoke")
	jsonOut := parseJSONFlag(set)
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return flagHelpError(err)
	}
	if len(positional) != 1 {
		return errors.New("usage: sum connections grant revoke GRANT [--json]")
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	response, err := client.call(callCtx, protocol.Request{Command: "revoke-connection-grant", GrantID: positional[0]})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printRedactedJSON(response.ConnectionGrant)
	}
	fmt.Fprintf(cliStdout, "grant revoked: %s\n", response.ConnectionGrant.GrantID)
	return nil
}

func connectionsLifecycle(ctx context.Context, client cliConn, command string, args []string) error {
	set := newFlagSet("connections " + command)
	jsonOut := parseJSONFlag(set)
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return flagHelpError(err)
	}
	if len(positional) != 1 {
		return fmt.Errorf("usage: sum connections %s CONNECTION [--json]", command)
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	response, err := client.call(callCtx, protocol.Request{Command: command + "-connection", ConnectionID: positional[0]})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printRedactedJSON(response.Connection)
	}
	fmt.Fprintf(cliStdout, "connection %s: %s (status %s)\n", command+"d", response.Connection.ConnectionID, response.Connection.Status)
	return nil
}

func connectionsQuestions(ctx context.Context, client cliConn, args []string) error {
	set := newFlagSet("connections questions")
	jsonOut := parseJSONFlag(set)
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return flagHelpError(err)
	}
	if len(positional) > 1 {
		return errors.New("usage: sum connections questions [CONNECTION] [--json]")
	}
	request := protocol.Request{Command: "list-provider-questions"}
	if len(positional) == 1 {
		request.ConnectionID = positional[0]
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	response, err := client.call(callCtx, request)
	if err != nil {
		return err
	}
	if *jsonOut {
		return printRedactedJSON(response.ProviderQuestions)
	}
	if len(response.ProviderQuestions) == 0 {
		fmt.Fprintln(cliStdout, "no provider questions")
		return nil
	}
	for _, question := range response.ProviderQuestions {
		fmt.Fprintf(cliStdout, "%s\t%s\t%s\trequest=%s\tversion=%d\tchoices=%s\tconnection=%s\n", question.QuestionID, question.State, question.ProviderAction, question.ProviderRequestID, question.ProviderRequestVersion, redact.String(strings.Join(question.Choices, "|")), question.ConnectionID)
	}
	return nil
}

func connectionsAnswer(ctx context.Context, client cliConn, args []string) error {
	set := newFlagSet("connections answer")
	jsonOut := parseJSONFlag(set)
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return flagHelpError(err)
	}
	if len(positional) != 5 {
		return errors.New("usage: sum connections answer QUESTION PROVIDER_REQUEST_ID VERSION allow|decline CHOICE [--json]")
	}
	version, err := strconv.ParseInt(positional[2], 10, 64)
	if err != nil {
		return errors.New("VERSION must be the exact integer provider request version")
	}
	operation := positional[3]
	if operation != "allow" && operation != "decline" {
		return errors.New("operation must be allow or decline")
	}
	requestID, err := newCLIRequestID()
	if err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	response, err := client.call(callCtx, protocol.Request{Command: "settle-provider-question", QuestionID: positional[0], ProviderRequestID: positional[1], ProviderRequestVersion: version, QuestionOperation: operation, Choice: positional[4], SettledBy: "local-user", RequestID: "cli-answer-" + requestID})
	if err != nil {
		if response.ProviderQuestion != nil && response.ProviderQuestion.State == "uncertain" {
			fmt.Fprintf(cliStdout, "settlement outcome is UNCERTAIN for %s: the remote response was lost after dispatch; reconcile with: sum connections question-reconcile %s\n", positional[0], positional[0])
			return errors.New(redact.String(err.Error()))
		}
		return err
	}
	if *jsonOut {
		return printRedactedJSON(response.ProviderQuestion)
	}
	question := response.ProviderQuestion
	fmt.Fprintf(cliStdout, "question %s: %s (choice %s)\n", question.QuestionID, question.State, redact.String(question.SettledChoice))
	return nil
}

func connectionsQuestionReconcile(ctx context.Context, client cliConn, args []string) error {
	set := newFlagSet("connections question-reconcile")
	jsonOut := parseJSONFlag(set)
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return flagHelpError(err)
	}
	if len(positional) != 1 {
		return errors.New("usage: sum connections question-reconcile QUESTION [--json]")
	}
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	response, err := client.call(callCtx, protocol.Request{Command: "reconcile-provider-question", QuestionID: positional[0]})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printRedactedJSON(response.ProviderQuestion)
	}
	fmt.Fprintf(cliStdout, "question %s reconciled: %s\n", response.ProviderQuestion.QuestionID, response.ProviderQuestion.State)
	return nil
}

func connectionsReconcile(ctx context.Context, client cliConn, args []string) error {
	set := newFlagSet("connections reconcile")
	jsonOut := parseJSONFlag(set)
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return flagHelpError(err)
	}
	if len(positional) != 1 {
		return errors.New("usage: sum connections reconcile ACTION_CALL_ID [--json]")
	}
	callCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	response, err := client.call(callCtx, protocol.Request{Command: "reconcile-action", ActionCallID: positional[0]})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printRedactedJSON(response.ActionIntent)
	}
	fmt.Fprintf(cliStdout, "action %s reconciled: %s\n", response.ActionIntent.ActionCallID, response.ActionIntent.State)
	return nil
}

func flagHelpError(err error) error {
	if errors.Is(err, flag.ErrHelp) {
		return errHelpRequested
	}
	return err
}

var errHelpRequested = errors.New("help requested")

func newCLIRequestID() (string, error) {
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", random[:]), nil
}
