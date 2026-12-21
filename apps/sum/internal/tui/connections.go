package tui

import (
	"encoding/json/v2"
	"net/url"
	"strconv"
	"strings"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func providerQuestionIdentity(question store.ProviderQuestion) string {
	return question.ConnectionID + "\x00" + question.AccountEpoch + "\x00" + question.ProviderRequestID + "\x00" + strconv.FormatInt(question.ProviderRequestVersion, 10)
}

func providerQuestionPreferred(candidate, current store.ProviderQuestion) bool {
	if candidate.QuestionID == current.QuestionID && candidate.UpdatedAt == current.UpdatedAt && candidate.State == current.State {
		return false
	}
	if current.State == "pending" && candidate.State != "pending" {
		return true
	}
	if current.State != "pending" && candidate.State == "pending" {
		return false
	}
	if candidate.UpdatedAt != current.UpdatedAt {
		return candidate.UpdatedAt > current.UpdatedAt
	}
	return candidate.QuestionID > current.QuestionID
}

func sameProviderQuestion(left, right store.ProviderQuestion) bool {
	return left.QuestionID == right.QuestionID || providerQuestionIdentity(left) == providerQuestionIdentity(right)
}

func projectAuthoritativeQuestions(current, incoming []store.ProviderQuestion) []store.ProviderQuestion {
	projected := make([]store.ProviderQuestion, 0, len(incoming))
	for _, question := range incoming {
		duplicate := -1
		for index, existing := range projected {
			if sameProviderQuestion(existing, question) {
				duplicate = index
				break
			}
		}
		if duplicate >= 0 {
			if providerQuestionPreferred(question, projected[duplicate]) {
				projected[duplicate] = question
			}
			continue
		}
		for _, prior := range current {
			if sameProviderQuestion(prior, question) && providerQuestionPreferred(prior, question) {
				question = prior
				break
			}
		}
		projected = append(projected, question)
	}
	return projected
}

func upsertProviderQuestion(questions []store.ProviderQuestion, question store.ProviderQuestion) []store.ProviderQuestion {
	updated := make([]store.ProviderQuestion, 0, len(questions)+1)
	inserted := false
	for _, existing := range questions {
		if sameProviderQuestion(existing, question) {
			if !inserted {
				if providerQuestionPreferred(question, existing) {
					updated = append(updated, question)
				} else {
					updated = append(updated, existing)
				}
				inserted = true
			}
			continue
		}
		updated = append(updated, existing)
	}
	if !inserted {
		updated = append(updated, question)
	}
	return updated
}

func connectionUsage() string {
	return "/connections · /connection-add JSON · /connection-oauth-start CONNECTION JSON · /connection-oauth-complete CONNECTION ATTEMPT REDIRECT_URL · /connection-oauth-confirm CONNECTION ATTEMPT accept|decline · /connection-oauth-refresh CONNECTION · /connection-reconnect CONNECTION · /connection-replace CONNECTION JSON · /connection-remove CONNECTION · /connection-grant CONNECTION JSON · /connection-grants CONNECTION · /connection-grant-revoke GRANT · /connection-pause CONNECTION · /connection-resume CONNECTION · /questions [CONNECTION] · /question-answer QUESTION PROVIDER_REQUEST VERSION allow|decline CHOICE · /question-reconcile QUESTION · /action-reconcile ACTION_CALL"
}

func connectionSpecFor(connections []store.Connection, connectionID string) (store.ConnectionSpec, bool) {
	for _, connection := range connections {
		if connection.ConnectionID == connectionID {
			return store.ConnectionSpec{Provider: connection.Provider, AccountID: connection.AccountID, AccountLabel: connection.AccountLabel, WorkspaceID: connection.WorkspaceID, WorkspaceLabel: connection.WorkspaceLabel, ServerURL: connection.ServerURL, SupportedActions: append([]string{}, connection.SupportedActions...), EventCapabilities: append([]string{}, connection.EventCapabilities...)}, true
		}
	}
	return store.ConnectionSpec{}, false
}

func connectionEpochFor(connections []store.Connection, connectionID string) string {
	for _, connection := range connections {
		if connection.ConnectionID == connectionID {
			return connection.AccountEpoch
		}
	}
	return ""
}

// parseOAuthRedirectURL extracts exactly one authorization code, one state,
// and the optional iss parameter (RFC 9207) from the redirect URL the operator
// copies out of the browser. The code and state only ever travel inside the
// protocol request to the local host; they are never written into Thread
// text, model prompts, or the persisted outbox.
func parseOAuthRedirectURL(text string) (string, string, string, bool) {
	parsed, err := url.Parse(strings.TrimSpace(text))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", "", "", false
	}
	query := parsed.Query()
	codes := query["code"]
	states := query["state"]
	if len(codes) != 1 || len(states) != 1 || codes[0] == "" || states[0] == "" {
		return "", "", "", false
	}
	issuers := query["iss"]
	if len(issuers) > 1 || (len(issuers) == 1 && issuers[0] == "") {
		return "", "", "", false
	}
	issuer := ""
	if len(issuers) == 1 {
		issuer = issuers[0]
	}
	return codes[0], states[0], issuer, true
}

func connectionRequest(text, requestID string, connections ...[]store.Connection) (protocol.Request, bool) {
	parts, quoted := splitQuoted(strings.TrimSpace(text))
	if !quoted || len(parts) == 0 {
		return protocol.Request{}, false
	}
	var projected []store.Connection
	if len(connections) == 1 {
		projected = connections[0]
	}
	req := protocol.Request{RequestID: requestID}
	// JSON-bearing onboarding and lifecycle commands are parsed before the
	// tokenized forms because their payloads can contain spaces.
	if handled, parsed, ok := connectionJSONCommand(parts[0], text, projected, requestID); handled {
		return parsed, ok
	}
	switch parts[0] {
	case "/connections":
		if len(parts) != 1 {
			return req, false
		}
		req.Command = "list-connections"
	case "/connection-pause", "/connection-resume":
		if len(parts) != 2 {
			return req, false
		}
		req.ConnectionID = parts[1]
		if parts[0] == "/connection-pause" {
			req.Command = "pause-connection"
		} else {
			req.Command = "resume-connection"
		}
	case "/questions":
		if len(parts) != 1 && len(parts) != 2 {
			return req, false
		}
		req.Command = "list-provider-questions"
		if len(parts) == 2 {
			req.ConnectionID = parts[1]
		}
	case "/action-reconcile":
		if len(parts) != 2 {
			return req, false
		}
		req.Command = "reconcile-action"
		req.ActionCallID = parts[1]
	case "/question-answer":
		if len(parts) != 6 {
			return req, false
		}
		version, err := strconv.ParseInt(parts[3], 10, 64)
		if err != nil || (parts[4] != "allow" && parts[4] != "decline") {
			return req, false
		}
		req.Command = "settle-provider-question"
		req.QuestionID = parts[1]
		req.ProviderRequestID = parts[2]
		req.ProviderRequestVersion = version
		req.QuestionOperation = parts[4]
		req.Choice = parts[5]
		req.SettledBy = "tui"
	case "/question-reconcile":
		if len(parts) != 2 {
			return req, false
		}
		req.Command = "reconcile-provider-question"
		req.QuestionID = parts[1]
	case "/connection-oauth-complete":
		if len(parts) != 4 {
			return req, false
		}
		code, state, issuer, valid := parseOAuthRedirectURL(parts[3])
		if !valid {
			return req, false
		}
		req.Command = "complete-connection-auth"
		req.ConnectionID = parts[1]
		req.OAuthAttemptID = parts[2]
		req.OAuthCode = code
		req.OAuthState = state
		req.OAuthIssuer = issuer
		// The TUI is interactive: an unbound hosted MCP connection's returned
		// identity is shown and settled with /connection-oauth-confirm.
		for _, connection := range projected {
			if connection.ConnectionID == parts[1] && store.ConnectionUnbound(connection) {
				req.OAuthIdentityConfirmation = "prompt"
			}
		}
	case "/connection-oauth-confirm":
		if len(parts) != 4 || (parts[3] != "accept" && parts[3] != "decline") {
			return req, false
		}
		req.Command = "confirm-connection-identity"
		req.ConnectionID = parts[1]
		req.OAuthAttemptID = parts[2]
		req.OAuthIdentityConfirmation = parts[3]
	case "/connection-oauth-refresh":
		if len(parts) != 2 {
			return req, false
		}
		req.Command = "refresh-connection-auth"
		req.ConnectionID = parts[1]
	case "/connection-reconnect":
		if len(parts) != 2 {
			return req, false
		}
		spec, found := connectionSpecFor(projected, parts[1])
		if !found {
			return req, false
		}
		req.Command = "reconnect-connection"
		req.ConnectionID = parts[1]
		req.ConnectionSpec = &spec
	case "/connection-remove":
		if len(parts) != 2 {
			return req, false
		}
		req.Command = "remove-connection"
		req.ConnectionID = parts[1]
	case "/connection-grants":
		if len(parts) != 2 {
			return req, false
		}
		req.Command = "list-connection-grants"
		req.ConnectionID = parts[1]
	case "/connection-grant-revoke":
		if len(parts) != 2 {
			return req, false
		}
		req.Command = "revoke-connection-grant"
		req.GrantID = parts[1]
	default:
		return req, false
	}
	return req, req.Command != ""
}

// connectionJSONCommand parses the onboarding and lifecycle slash commands
// whose structured payloads cannot be tokenized. handled reports whether the
// command name belongs to the JSON family at all, so malformed input fails
// parsing instead of falling through to unrelated forms.
func connectionJSONCommand(command, text string, projected []store.Connection, requestID string) (handled bool, parsed protocol.Request, ok bool) {
	req := protocol.Request{RequestID: requestID}
	body := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), command))
	switch command {
	case "/connection-add":
		var spec store.ConnectionSpec
		if err := json.Unmarshal([]byte(body), &spec, json.RejectUnknownMembers(true)); err != nil {
			return true, req, false
		}
		req.Command = "register-connection"
		req.ConnectionSpec = &spec
		return true, req, true
	case "/connection-replace":
		fields := strings.Fields(strings.TrimSpace(text))
		if len(fields) < 3 {
			return true, req, false
		}
		jsonBody := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), command+" "+fields[1]))
		var spec store.ConnectionSpec
		if err := json.Unmarshal([]byte(jsonBody), &spec, json.RejectUnknownMembers(true)); err != nil {
			return true, req, false
		}
		req.Command = "replace-connection-account"
		req.ConnectionID = fields[1]
		req.ConnectionSpec = &spec
		return true, req, true
	case "/connection-oauth-start":
		fields := strings.Fields(strings.TrimSpace(text))
		if len(fields) < 3 {
			return true, req, false
		}
		jsonBody := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), command+" "+fields[1]))
		var input struct {
			ClientID         string   `json:"client_id"`
			AuthEndpoint     string   `json:"auth_endpoint"`
			TokenEndpoint    string   `json:"token_endpoint"`
			IdentityEndpoint string   `json:"identity_endpoint"`
			RedirectURI      string   `json:"redirect_uri"`
			Scopes           []string `json:"scopes"`
			Mode             string   `json:"mode"`
			ClientSecret     string   `json:"client_secret"`
			RelaySecret      string   `json:"relay_secret"`
			RegisterClient   bool     `json:"register_client"`
		}
		if err := json.Unmarshal([]byte(jsonBody), &input, json.RejectUnknownMembers(true)); err != nil {
			return true, req, false
		}
		if input.RedirectURI == "" {
			return true, req, false
		}
		mode := input.Mode
		if mode == "" {
			mode = "loopback"
		}
		if mode != "loopback" && mode != "relay" {
			return true, req, false
		}
		epoch := connectionEpochFor(projected, fields[1])
		if epoch == "" {
			return true, req, false
		}
		provider := ""
		for _, connection := range projected {
			if connection.ConnectionID == fields[1] {
				provider = connection.Provider
			}
		}
		// A hosted MCP connection discovers its authorization server and
		// registers its own client; operator-configured OAuth names both.
		operatorOAuth := input.ClientID != "" || input.AuthEndpoint != "" || input.TokenEndpoint != "" || input.IdentityEndpoint != "" || len(input.Scopes) != 0 || input.ClientSecret != ""
		if store.HostedMCPProvider(provider) {
			if operatorOAuth {
				return true, req, false
			}
		} else if input.RegisterClient || input.ClientID == "" || input.AuthEndpoint == "" || input.TokenEndpoint == "" {
			return true, req, false
		}
		scopes := input.Scopes
		if scopes == nil {
			scopes = []string{}
		}
		config := store.OAuthConfig{ConnectionID: fields[1], AccountEpoch: epoch, Provider: provider, ClientID: input.ClientID, AuthEndpoint: input.AuthEndpoint, TokenEndpoint: input.TokenEndpoint, IdentityEndpoint: input.IdentityEndpoint, RedirectURI: input.RedirectURI, Scopes: scopes, Mode: mode}
		req.Command = "start-connection-auth"
		req.OAuthConfig = &config
		// Secrets travel only inside the one-shot protocol request. The
		// command is not outbox-eligible, so they never reach the disk.
		req.ClientSecret = input.ClientSecret
		req.RelaySecret = input.RelaySecret
		req.RegisterOAuthClient = input.RegisterClient
		return true, req, true
	case "/connection-grant":
		fields := strings.Fields(strings.TrimSpace(text))
		if len(fields) < 3 {
			return true, req, false
		}
		jsonBody := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), command+" "+fields[1]))
		var input struct {
			ActionID    string            `json:"action_id"`
			TargetScope store.TargetScope `json:"target_scope"`
			GrantKind   string            `json:"grant_kind"`
			ExpiresAt   int64             `json:"expires_at"`
		}
		if err := json.Unmarshal([]byte(jsonBody), &input, json.RejectUnknownMembers(true)); err != nil {
			return true, req, false
		}
		if input.ActionID == "" {
			return true, req, false
		}
		epoch := connectionEpochFor(projected, fields[1])
		if epoch == "" {
			return true, req, false
		}
		kind := input.GrantKind
		if kind == "" {
			kind = "standing"
		}
		spec := store.GrantSpec{ConnectionID: fields[1], AccountEpoch: epoch, ActionID: input.ActionID, TargetScope: input.TargetScope, GrantKind: kind, GrantedBy: "tui", OriginatingAuthority: "tui", ExpiresAt: input.ExpiresAt}
		req.Command = "grant-connection"
		req.GrantSpec = &spec
		return true, req, true
	}
	return false, req, false
}

// identityBindingNotice tells the operator which member and workspace a hosted
// MCP sign-in returned for a connection that did not name them, and how to
// settle it. The values come from the provider, so they are shown as safe text.
func identityBindingNotice(binding store.IdentityBinding) string {
	name := binding.WorkspaceName
	if name == "" {
		name = "no workspace name returned"
	}
	identity := "workspace " + safeText(name) + " (" + safeText(binding.WorkspaceID) + "), member " + safeText(binding.AccountID)
	switch binding.State {
	case store.IdentityBindingPending:
		return "Sign-in returned " + identity + ". Nothing is stored yet: /connection-oauth-confirm CONNECTION ATTEMPT accept|decline"
	case store.IdentityBindingBound:
		return "Connection bound to " + identity
	default:
		return "Declined " + identity + "; the credential was discarded and the connection still names no member or workspace"
	}
}

type pendingIdentity struct {
	connectionID string
	attemptID    string
	identity     store.ConnectionIdentity
}

// dropPendingIdentities returns the pending identities without those drop
// matches, keeping their order.
func dropPendingIdentities(pending []pendingIdentity, drop func(pendingIdentity) bool) []pendingIdentity {
	kept := make([]pendingIdentity, 0, len(pending))
	for _, held := range pending {
		if !drop(held) {
			kept = append(kept, held)
		}
	}
	return kept
}

// identitySettledElsewhere reports a confirmation the host refused because
// it no longer holds the identity: it was settled, it expired, or
// authorization restarted. Only an answer from the host says so.
func identitySettledElsewhere(err error) bool {
	return rejectionOf(err) != nil && strings.Contains(err.Error(), "no returned identity awaits confirmation")
}

// renderIdentityConfirmation wraps, at the given width, everything the
// operator needs to settle each returned identity: its connection, its
// attempt, both identifiers that would be bound, and the exact commands.
// Guidance that applies to every one is shown once, after them.
func (m model) renderIdentityConfirmation(width int) []string {
	if len(m.pendingIdentities) == 0 {
		return nil
	}
	lines := []string{"Confirm the identity this sign-in returned"}
	if len(m.pendingIdentities) > 1 {
		lines = []string{"Confirm the identities these " + strconv.Itoa(len(m.pendingIdentities)) + " sign-ins returned, each on its own"}
	}
	for _, pending := range m.pendingIdentities {
		name := pending.identity.WorkspaceName
		if name == "" {
			name = "no workspace name returned"
		}
		connection, attempt := safeText(pending.connectionID), safeText(pending.attemptID)
		for _, text := range []string{
			"Connection " + connection + " · attempt " + attempt,
			"Member user id: " + safeText(pending.identity.AccountID),
			"Workspace id: " + safeText(pending.identity.WorkspaceID),
			"Workspace name: " + safeText(name),
			"Accept: /connection-oauth-confirm " + connection + " " + attempt + " accept",
			"Decline: /connection-oauth-confirm " + connection + " " + attempt + " decline",
		} {
			lines = appendWrapped(lines, text, width)
		}
	}
	for _, text := range []string{
		"Accepting binds exactly the two ids shown; a workspace name cannot tell apart workspaces or members that share it. Every later sign-in must return both ids, and they must match; a refresh checks only the ids it returns.",
		"Nothing is stored until you accept. The host holds each sign-in in memory for five minutes; after that or a host restart, run /connection-oauth-start again. For certainty, decline and set checked ids with /connection-replace.",
	} {
		lines = appendWrapped(lines, text, width)
	}
	return lines
}
