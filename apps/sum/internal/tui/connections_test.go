package tui

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestActionReconcileCommandParsing(t *testing.T) {
	req, ok := connectionRequest("/action-reconcile ac_test", "request-1")
	if !ok || req.Command != "reconcile-action" || req.ActionCallID != "ac_test" {
		t.Fatalf("action reconcile request=%+v ok=%v", req, ok)
	}
	if _, ok = connectionRequest("/action-reconcile", "request-2"); ok {
		t.Fatal("missing action call parsed")
	}
}

func TestConnectionCommandsParseExactProviderQuestionSettlement(t *testing.T) {
	connections, ok := connectionRequest("/connections", "req-1")
	if !ok || connections.Command != "list-connections" {
		t.Fatalf("connections parse: %+v %v", connections, ok)
	}
	pause, ok := connectionRequest("/connection-pause cn_test", "req-2")
	if !ok || pause.Command != "pause-connection" || pause.ConnectionID != "cn_test" {
		t.Fatalf("pause parse: %+v %v", pause, ok)
	}
	questions, ok := connectionRequest("/questions cn_test", "req-3")
	if !ok || questions.Command != "list-provider-questions" || questions.ConnectionID != "cn_test" {
		t.Fatalf("questions parse: %+v %v", questions, ok)
	}
	answer, ok := connectionRequest("/question-answer pq_test provider-request 7 allow exact-choice", "req-4")
	if !ok || answer.Command != "settle-provider-question" || answer.QuestionID != "pq_test" || answer.ProviderRequestID != "provider-request" || answer.ProviderRequestVersion != 7 || answer.QuestionOperation != "allow" || answer.Choice != "exact-choice" || answer.SettledBy != "tui" {
		t.Fatalf("answer parse: %+v %v", answer, ok)
	}
	quotedAnswer, ok := connectionRequest(`/question-answer pq_test provider-request 7 decline "decline for this document"`, "req-5")
	if !ok || quotedAnswer.Choice != "decline for this document" {
		t.Fatalf("quoted exact choice parse: %+v %v", quotedAnswer, ok)
	}
	for _, malformed := range []string{"/question-answer pq provider-request nope allow choice", "/question-answer pq provider-request 7 retry choice", "/connection-pause"} {
		if req, parsed := connectionRequest(malformed, "req-bad"); parsed || req.Command != "" {
			t.Fatalf("malformed command parsed: %q %+v", malformed, req)
		}
	}
}

func TestConnectionSnapshotAndQuestionRenderWithoutReceiptLoss(t *testing.T) {
	m := model{width: 100, height: 40}
	question := store.ProviderQuestion{QuestionID: "pq_1", ConnectionID: "cn_1", State: "pending", ProviderAction: "notion.confirm_write", Target: jsontext.Value(`{"page_id":"page-1"}`), Choices: []string{"allow", "decline"}, PriorCompletedStepReceipts: jsontext.Value(`[{"step":"write","state":"confirmed"}]`), ContinuationRef: "continuation-1", CreatedAt: time.Now().UnixMilli()}
	next, _ := answerRead(t, m, response{command: "snapshot", value: protocol.Response{Snapshot: &store.Snapshot{Sequence: 1, Connections: []store.Connection{{ConnectionID: "cn_1", Provider: "notion", Status: "active", HealthState: "ready", AccountLabel: "Research"}}, ProviderQuestions: []store.ProviderQuestion{question}}}})
	m = next.(model)
	rendered := m.View().Content
	for _, want := range []string{"Connection cn_1 · notion · active · health ready · Research", "Provider question pq_1 · pending · notion.confirm_write", "choices allow,decline", `Target {"page_id":"page-1"}`, `Prior completed steps [{"step":"write","state":"confirmed"}]`, "Continuation continuation-1"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered connections missing %q:\n%s", want, rendered)
		}
	}
	settled := question
	settled.State = "allowed"
	settled.SettledChoice = "allow"
	next, _ = m.Update(response{command: "settle-provider-question", value: protocol.Response{ProviderQuestion: &settled}})
	m = next.(model)
	if len(m.questions) != 1 || m.questions[0].State != "allowed" || !strings.Contains(m.View().Content, "Provider question pq_1 · allowed") {
		t.Fatalf("settled projection: %+v\n%s", m.questions, m.View().Content)
	}
}

func TestProviderQuestionProjectionKeepsNewerSettlementAndEpochDistinctRows(t *testing.T) {
	m := model{width: 100, height: 40}
	pendingOldEpoch := store.ProviderQuestion{QuestionID: "pq_old", ConnectionID: "cn_1", AccountEpoch: "ae_old", State: "pending", ProviderRequestID: "provider-request", ProviderRequestVersion: 2, ProviderAction: "notion.confirm_write", Choices: []string{"allow", "decline"}, Target: jsontext.Value(`{}`), UpdatedAt: 10}
	pendingNewEpoch := pendingOldEpoch
	pendingNewEpoch.QuestionID = "pq_new"
	pendingNewEpoch.AccountEpoch = "ae_new"
	next, _ := answerRead(t, m, response{command: "snapshot", value: protocol.Response{Snapshot: &store.Snapshot{Sequence: 1, ProviderQuestions: []store.ProviderQuestion{pendingOldEpoch, pendingNewEpoch, pendingNewEpoch}}}})
	m = next.(model)
	if len(m.questions) != 2 {
		t.Fatalf("projection duplicated exact question identity: %+v", m.questions)
	}
	settledNew := pendingNewEpoch
	settledNew.State = "allowed"
	settledNew.SettledChoice = "allow"
	settledNew.UpdatedAt = 11
	next, _ = m.Update(response{command: "settle-provider-question", value: protocol.Response{ProviderQuestion: &settledNew}})
	m = next.(model)
	staleSnapshot := &store.Snapshot{Sequence: 2, ProviderQuestions: []store.ProviderQuestion{pendingOldEpoch, pendingNewEpoch}}
	next, _ = answerRead(t, m, response{command: "snapshot", value: protocol.Response{Snapshot: staleSnapshot}})
	m = next.(model)
	if len(m.questions) != 2 {
		t.Fatalf("projection lost epoch-distinct questions: %+v", m.questions)
	}
	states := map[string]string{}
	for _, question := range m.questions {
		states[question.QuestionID] = question.State
	}
	if states["pq_old"] != "pending" || states["pq_new"] != "allowed" {
		t.Fatalf("stale snapshot regressed or merged distinct epochs: %+v", states)
	}
}

func TestRenderedProviderQuestionContainsExactAnswerCommandIdentity(t *testing.T) {
	m := model{width: 140, height: 40}
	question := store.ProviderQuestion{QuestionID: "pq_render", ConnectionID: "cn_1", AccountEpoch: "ae_1", State: "pending", ProviderRequestID: "provider-request-render", ProviderRequestVersion: 9, ProviderAction: "notion.confirm_write", Choices: []string{"allow", "decline"}, Target: jsontext.Value(`{}`), ExpiresAt: 1735689600000}
	next, _ := answerRead(t, m, response{command: "snapshot", value: protocol.Response{Snapshot: &store.Snapshot{Sequence: 1, ProviderQuestions: []store.ProviderQuestion{question}}}})
	m = next.(model)
	content := m.View().Content
	if !strings.Contains(content, "Provider request provider-request-render · version 9 · expires 2025-01-01T00:00:00Z UTC (1735689600000)") {
		t.Fatalf("provider request identity and expiry not rendered exactly:\n%s", content)
	}
	var command string
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "Answer command ") {
			command = strings.TrimPrefix(line, "Answer command ")
		}
	}
	if command == "" {
		t.Fatalf("rendered output has no answer command:\n%s", content)
	}
	parsed, ok := connectionRequest(command, "rendered-command")
	if !ok || parsed.Command != "settle-provider-question" || parsed.QuestionID != question.QuestionID || parsed.ProviderRequestID != question.ProviderRequestID || parsed.ProviderRequestVersion != question.ProviderRequestVersion || parsed.QuestionOperation != "allow" || parsed.Choice != "allow" {
		t.Fatalf("answer command derived from render did not parse cleanly: %+v %v command=%q", parsed, ok, command)
	}
}

func TestConnectionOnboardingCommandsParse(t *testing.T) {
	projected := []store.Connection{{ConnectionID: "cn_1", AccountEpoch: "ae_1", Provider: "notion", AccountID: "acct-1", AccountLabel: "Research", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: "https://mcp.notion.com/mcp", SupportedActions: []string{"notion.append_brief"}, EventCapabilities: []string{}}}

	add, ok := connectionRequest(`/connection-add {"provider":"notion","account_id":"acct-1","account_label":"Research","server_url":"https://mcp.notion.com/mcp","supported_actions":["notion.append_brief"],"event_capabilities":[]}`, "req-add", projected)
	if !ok || add.Command != "register-connection" || add.ConnectionSpec == nil || add.ConnectionSpec.Provider != "notion" || len(add.ConnectionSpec.SupportedActions) != 1 {
		t.Fatalf("connection-add parse: %+v %v", add, ok)
	}
	if _, ok = connectionRequest(`/connection-add {"provider":"notion","unknown_field":true}`, "req-add-bad", projected); ok {
		t.Fatal("connection-add with unknown field parsed")
	}

	start, ok := connectionRequest(`/connection-oauth-start cn_1 {"redirect_uri":"http://127.0.0.1:8765/callback","register_client":true}`, "req-start", projected)
	if !ok || start.Command != "start-connection-auth" || start.OAuthConfig == nil || start.OAuthConfig.AccountEpoch != "ae_1" || start.OAuthConfig.Provider != "notion" || start.OAuthConfig.Mode != "loopback" || start.OAuthConfig.ClientID != "" || !start.RegisterOAuthClient {
		t.Fatalf("hosted MCP oauth-start parse: %+v %v", start, ok)
	}
	if _, ok = connectionRequest(`/connection-oauth-start cn_1 {"client_id":"client","auth_endpoint":"https://provider.example/auth","token_endpoint":"https://provider.example/token","redirect_uri":"http://127.0.0.1:8765/callback"}`, "req-start-operator", projected); ok {
		t.Fatal("hosted MCP oauth-start accepted operator-supplied client and endpoints")
	}
	withGoogle := append(append([]store.Connection{}, projected...), store.Connection{ConnectionID: "cn_2", AccountEpoch: "ae_2", Provider: "google", AccountID: "acct-2", AccountLabel: "Docs", ServerURL: "https://www.googleapis.com", SupportedActions: []string{"google.docs.read"}, EventCapabilities: []string{}})
	googleStart, ok := connectionRequest(`/connection-oauth-start cn_2 {"client_id":"client","auth_endpoint":"https://provider.example/auth","token_endpoint":"https://provider.example/token","redirect_uri":"http://127.0.0.1:8765/callback","scopes":["read"],"client_secret":"sensitive-secret"}`, "req-start-google", withGoogle)
	if !ok || googleStart.OAuthConfig == nil || googleStart.OAuthConfig.Provider != "google" || googleStart.OAuthConfig.ClientID != "client" || googleStart.ClientSecret != "sensitive-secret" || googleStart.RegisterOAuthClient {
		t.Fatalf("operator-configured oauth-start parse: %+v %v", googleStart, ok)
	}
	if _, ok = connectionRequest(`/connection-oauth-start cn_2 {"client_id":"client","auth_endpoint":"https://provider.example/auth","token_endpoint":"https://provider.example/token","redirect_uri":"http://127.0.0.1:8765/callback","register_client":true}`, "req-start-google-register", withGoogle); ok {
		t.Fatal("operator-configured oauth-start accepted client registration")
	}
	if _, ok = connectionRequest(`/connection-oauth-start cn_unknown {"redirect_uri":"http://127.0.0.1:8765/callback"}`, "req-start-unknown", projected); ok {
		t.Fatal("oauth-start for an unknown connection parsed")
	}
	complete, ok := connectionRequest("/connection-oauth-complete cn_1 oa_1 https://localhost:8765/callback?code=private-code&state=state-1&iss=https%3A%2F%2Fissuer.example", "req-complete", projected)
	if !ok || complete.Command != "complete-connection-auth" || complete.OAuthCode != "private-code" || complete.OAuthState != "state-1" || complete.OAuthIssuer != "https://issuer.example" {
		t.Fatalf("oauth-complete parse: %+v %v", complete, ok)
	}
	if complete.OAuthIdentityConfirmation != "" {
		t.Fatalf("a bound connection's completion asked for identity confirmation: %+v", complete)
	}
	unbound := append(append([]store.Connection{}, projected...), store.Connection{ConnectionID: "cn_3", AccountEpoch: "ae_3", Provider: "notion", AccountLabel: "New", ServerURL: "https://mcp.notion.com/mcp", SupportedActions: []string{"notion.append_brief"}, EventCapabilities: []string{}})
	unboundComplete, ok := connectionRequest("/connection-oauth-complete cn_3 oa_3 https://localhost:8765/callback?code=c&state=s&iss=https%3A%2F%2Fissuer.example", "req-complete-unbound", unbound)
	if !ok || unboundComplete.OAuthIdentityConfirmation != "prompt" {
		t.Fatalf("unbound hosted completion must hold the identity for confirmation: %+v %v", unboundComplete, ok)
	}
	for _, decision := range []string{"accept", "decline"} {
		confirm, ok := connectionRequest("/connection-oauth-confirm cn_3 oa_3 "+decision, "req-confirm", unbound)
		if !ok || confirm.Command != "confirm-connection-identity" || confirm.ConnectionID != "cn_3" || confirm.OAuthAttemptID != "oa_3" || confirm.OAuthIdentityConfirmation != decision {
			t.Fatalf("oauth-confirm %s parse: %+v %v", decision, confirm, ok)
		}
	}
	for _, bad := range []string{"/connection-oauth-confirm cn_3 oa_3", "/connection-oauth-confirm cn_3 oa_3 yes", "/connection-oauth-confirm cn_3 oa_3 accept extra"} {
		if _, ok = connectionRequest(bad, "req-confirm-bad", unbound); ok {
			t.Fatalf("%q parsed", bad)
		}
	}
	notice := identityBindingNotice(store.IdentityBinding{ConnectionIdentity: store.ConnectionIdentity{AccountID: "member-1", WorkspaceID: "ws-9", WorkspaceName: "Ops\x1b[2J"}, State: store.IdentityBindingPending})
	if !strings.Contains(notice, "member-1") || !strings.Contains(notice, "ws-9") || !strings.Contains(notice, "/connection-oauth-confirm") || strings.Contains(notice, "\x1b") {
		t.Fatalf("pending identity notice: %q", notice)
	}
	if _, ok = connectionRequest("/connection-oauth-complete cn_1 oa_1 https://localhost/callback?state=only-state", "req-complete-bad", projected); ok {
		t.Fatal("oauth-complete without exactly one code parsed")
	}
	if _, ok = connectionRequest("/connection-oauth-complete cn_1 oa_1 https://localhost/callback?code=c&state=s&iss=a&iss=b", "req-complete-two-iss", projected); ok {
		t.Fatal("oauth-complete with two iss parameters parsed")
	}
	refresh, ok := connectionRequest("/connection-oauth-refresh cn_1", "req-refresh", projected)
	if !ok || refresh.Command != "refresh-connection-auth" || refresh.ConnectionID != "cn_1" {
		t.Fatalf("oauth-refresh parse: %+v %v", refresh, ok)
	}

	reconnect, ok := connectionRequest("/connection-reconnect cn_1", "req-reconnect", projected)
	if !ok || reconnect.Command != "reconnect-connection" || reconnect.ConnectionSpec == nil || reconnect.ConnectionSpec.AccountID != "acct-1" || reconnect.ConnectionSpec.ServerURL != "https://mcp.notion.com/mcp" {
		t.Fatalf("reconnect parse: %+v %v", reconnect, ok)
	}

	replace, ok := connectionRequest(`/connection-replace cn_1 {"provider":"notion","account_id":"acct-2","account_label":"New","server_url":"https://mcp.notion.com/mcp","supported_actions":["notion.append_brief"],"event_capabilities":[]}`, "req-replace", projected)
	if !ok || replace.Command != "replace-connection-account" || replace.ConnectionSpec.AccountID != "acct-2" {
		t.Fatalf("replace parse: %+v %v", replace, ok)
	}

	remove, ok := connectionRequest("/connection-remove cn_1", "req-remove", projected)
	if !ok || remove.Command != "remove-connection" || remove.ConnectionID != "cn_1" {
		t.Fatalf("remove parse: %+v %v", remove, ok)
	}

	grant, ok := connectionRequest(`/connection-grant cn_1 {"action_id":"notion.append_brief","target_scope":{"page_id":"page-1","workspace_id":"ws-1"},"grant_kind":"standing"}`, "req-grant", projected)
	if !ok || grant.Command != "grant-connection" || grant.GrantSpec == nil || grant.GrantSpec.AccountEpoch != "ae_1" || grant.GrantSpec.TargetScope.PageID != "page-1" {
		t.Fatalf("grant parse: %+v %v", grant, ok)
	}
	if _, ok = connectionRequest(`/connection-grant cn_1 {"target_scope":{"page_id":"page-1"}}`, "req-grant-bad", projected); ok {
		t.Fatal("grant without an action parsed")
	}

	grants, ok := connectionRequest("/connection-grants cn_1", "req-grants", projected)
	if !ok || grants.Command != "list-connection-grants" {
		t.Fatalf("grants parse: %+v %v", grants, ok)
	}
	revoke, ok := connectionRequest("/connection-grant-revoke cg_1", "req-revoke", projected)
	if !ok || revoke.Command != "revoke-connection-grant" || revoke.GrantID != "cg_1" {
		t.Fatalf("revoke parse: %+v %v", revoke, ok)
	}
	reconcile, ok := connectionRequest("/question-reconcile pq_1", "req-reconcile", projected)
	if !ok || reconcile.Command != "reconcile-provider-question" || reconcile.QuestionID != "pq_1" {
		t.Fatalf("question reconcile parse: %+v %v", reconcile, ok)
	}
}

func TestConnectionSecretBearingCommandsAreNotOutboxEligible(t *testing.T) {
	for _, command := range []string{"start-connection-auth", "complete-connection-auth", "refresh-connection-auth"} {
		if validPendingCommand(command) {
			t.Fatalf("secret-bearing command %s must never persist to the outbox", command)
		}
	}
}

// A returned identity awaiting confirmation stays on screen, wrapped, with
// the actual connection, attempt, workspace name, both identifiers, and the
// exact settle commands, on any surface, until it is settled.
func TestIdentityConfirmationRendersWhole(t *testing.T) {
	const (
		connectionID = "cn_01a29816-edbd-727e-878e-632b1793a73d"
		attemptID    = "oa_01a29816-ee0c-7d2a-9a51-4f0d2c6e8b17"
		member       = "4f1c2b9a-8e4d-4f30-92ab-45cd6e7f8a90"
		workspace    = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"
	)
	binding := &store.IdentityBinding{ConnectionIdentity: store.ConnectionIdentity{AccountID: member, WorkspaceID: workspace, WorkspaceName: "Operations"}, State: store.IdentityBindingPending}
	for _, width := range []int{80, 160} {
		for _, surface := range []string{"Connections", "Tasks"} {
			m := model{width: width, height: 24, surface: surface}
			next, _ := m.Update(response{command: "complete-connection-auth", connectionID: connectionID, attemptID: attemptID, mutation: true, value: protocol.Response{OAuthIdentityBinding: binding, CredentialState: "unavailable"}})
			m = next.(model)
			rendered := m.View().Content
			lines := strings.Split(rendered, "\n")
			for _, whole := range []string{connectionID, attemptID, member, workspace, "Workspace name: Operations", "five minutes"} {
				found := false
				for _, line := range lines {
					found = found || strings.Contains(line, whole)
				}
				if !found {
					t.Fatalf("width %d %s: no line shows %q whole:\n%s", width, surface, whole, rendered)
				}
			}
			flowed := strings.Join(strings.Fields(rendered), " ")
			for _, command := range []string{"/connection-oauth-confirm " + connectionID + " " + attemptID + " accept", "/connection-oauth-confirm " + connectionID + " " + attemptID + " decline"} {
				if !strings.Contains(flowed, command) {
					t.Fatalf("width %d %s: the command %q is not shown whole:\n%s", width, surface, command, rendered)
				}
			}
			for _, line := range m.renderIdentityConfirmation(width) {
				if len([]rune(line)) >= width {
					t.Fatalf("width %d: confirmation line overflows: %q", width, line)
				}
			}

			// A refusal for another reason keeps it; settling it removes it.
			next, _ = m.Update(response{command: "confirm-connection-identity", connectionID: connectionID, attemptID: attemptID, mutation: true, err: errors.New("host unreachable")})
			m = next.(model)
			if !strings.Contains(m.View().Content, member) {
				t.Fatalf("width %d: a failed confirmation request hid the pending identity", width)
			}
			next, _ = m.Update(response{command: "confirm-connection-identity", connectionID: connectionID, attemptID: attemptID, mutation: true, value: protocol.Response{OAuthIdentityBinding: &store.IdentityBinding{ConnectionIdentity: binding.ConnectionIdentity, State: store.IdentityBindingBound}}})
			m = next.(model)
			if len(m.pendingIdentities) != 0 || strings.Contains(m.View().Content, "Confirm the identity") {
				t.Fatalf("width %d: the settled identity is still awaiting confirmation", width)
			}
		}
	}
}

// assertIdentityShown fails unless the rendered view shows each value whole on
// one line and each settle command for the attempt whole once wrapping is
// undone.
func assertIdentityShown(t *testing.T, label, rendered, connectionID, attemptID string, values ...string) {
	t.Helper()
	lines := strings.Split(rendered, "\n")
	for _, whole := range append([]string{connectionID, attemptID}, values...) {
		found := false
		for _, line := range lines {
			found = found || strings.Contains(line, whole)
		}
		if !found {
			t.Fatalf("%s: no line shows %q whole:\n%s", label, whole, rendered)
		}
	}
	flowed := strings.Join(strings.Fields(rendered), " ")
	for _, command := range []string{"/connection-oauth-confirm " + connectionID + " " + attemptID + " accept", "/connection-oauth-confirm " + connectionID + " " + attemptID + " decline"} {
		if !strings.Contains(flowed, command) {
			t.Fatalf("%s: the command %q is not shown whole:\n%s", label, command, rendered)
		}
	}
}

// Two connections can each await confirmation of a returned identity at once:
// the host holds both. Completing B before answering A keeps A on screen, and
// settling B leaves A, whole, until A is settled or its hold ends.
func TestEveryPendingIdentityStaysOnScreenUntilSettled(t *testing.T) {
	type held struct{ connectionID, attemptID, member, workspace, name string }
	a := held{"cn_01a29816-edbd-727e-878e-632b1793a73d", "oa_01a29816-ee0c-7d2a-9a51-4f0d2c6e8b17", "4f1c2b9a-8e4d-4f30-92ab-45cd6e7f8a90", "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d", "Operations"}
	b := held{"cn_01a29817-1b2c-7d3e-8f40-5a6b7c8d9e0f", "oa_01a29817-2c3d-7e4f-9051-6b7c8d9e0f1a", "7e6d5c4b-3a29-4180-9f7e-6d5c4b3a2918", "1f2e3d4c-5b6a-4798-8a7b-6c5d4e3f2a1b", "Marketing"}
	complete := func(m model, h held) model {
		binding := &store.IdentityBinding{ConnectionIdentity: store.ConnectionIdentity{AccountID: h.member, WorkspaceID: h.workspace, WorkspaceName: h.name}, State: store.IdentityBindingPending}
		next, _ := m.Update(response{command: "complete-connection-auth", connectionID: h.connectionID, attemptID: h.attemptID, mutation: true, value: protocol.Response{OAuthIdentityBinding: binding, CredentialState: "unavailable"}})
		return next.(model)
	}
	settle := func(m model, h held, state string) model {
		next, _ := m.Update(response{command: "confirm-connection-identity", connectionID: h.connectionID, attemptID: h.attemptID, mutation: true, value: protocol.Response{OAuthIdentityBinding: &store.IdentityBinding{ConnectionIdentity: store.ConnectionIdentity{AccountID: h.member, WorkspaceID: h.workspace, WorkspaceName: h.name}, State: state}}})
		return next.(model)
	}
	for _, width := range []int{80, 160} {
		for _, surface := range []string{"Connections", "Tasks"} {
			label := fmt.Sprintf("width %d %s", width, surface)
			// Tall enough to show both confirmations at once.
			m := model{width: width, height: 60, surface: surface}
			m = complete(m, a)
			m = complete(m, b)
			both := m.View().Content
			assertIdentityShown(t, label+", A and B pending", both, a.connectionID, a.attemptID, a.member, a.workspace, "Workspace name: "+a.name)
			assertIdentityShown(t, label+", A and B pending", both, b.connectionID, b.attemptID, b.member, b.workspace, "Workspace name: "+b.name)
			if !strings.Contains(both, "these 2 sign-ins") {
				t.Fatalf("%s: the view does not say two identities await confirmation:\n%s", label, both)
			}
			for _, line := range m.renderIdentityConfirmation(width) {
				if len([]rune(line)) >= width {
					t.Fatalf("%s: confirmation line overflows: %q", label, line)
				}
			}

			// Settling B, at an ordinary terminal height, leaves A whole.
			m.height = 24
			m = settle(m, b, store.IdentityBindingDeclined)
			afterB := m.View().Content
			assertIdentityShown(t, label+", after B was declined", afterB, a.connectionID, a.attemptID, a.member, a.workspace, "Workspace name: "+a.name, "five minutes")
			// The notice reports B's declined ids; nothing asks to settle B.
			for _, gone := range []string{b.connectionID, b.attemptID, "Workspace id: " + b.workspace, "Member user id: " + b.member} {
				if strings.Contains(afterB, gone) {
					t.Fatalf("%s: settled B still awaits confirmation (%q):\n%s", label, gone, afterB)
				}
			}
			if !strings.Contains(afterB, "Confirm the identity this sign-in returned") {
				t.Fatalf("%s: the view does not show one identity awaiting confirmation:\n%s", label, afterB)
			}

			// A new start, a refused confirmation, or settling B again does
			// not touch A; a new start for A's connection ends A's hold.
			for _, other := range []response{
				{command: "start-connection-auth", connectionID: b.connectionID, mutation: true, value: protocol.Response{AuthAttemptID: "oa_other", AuthorizationURL: "https://auth.example.test/authorize"}},
				{command: "confirm-connection-identity", connectionID: a.connectionID, attemptID: a.attemptID, mutation: true, err: errors.New("host unreachable")},
				{command: "remove-connection", connectionID: b.connectionID, mutation: true},
			} {
				next, _ := m.Update(other)
				m = next.(model)
			}
			assertIdentityShown(t, label+", after unrelated results", m.View().Content, a.connectionID, a.attemptID, a.member, a.workspace)
			next, _ := m.Update(response{command: "start-connection-auth", connectionID: a.connectionID, mutation: true, value: protocol.Response{AuthAttemptID: "oa_again", AuthorizationURL: "https://auth.example.test/authorize"}})
			m = next.(model)
			if len(m.pendingIdentities) != 0 || strings.Contains(m.View().Content, a.attemptID) {
				t.Fatalf("%s: a restarted authorization left A awaiting confirmation", label)
			}

			// A confirmation the host refuses because it no longer holds the
			// identity removes it; settling it removes it too.
			m = complete(complete(m, a), b)
			next, _ = m.Update(response{command: "confirm-connection-identity", connectionID: b.connectionID, attemptID: b.attemptID, mutation: true, err: &protocol.Rejection{Message: "connection is paused"}})
			m = next.(model)
			assertIdentityShown(t, label+", after a refusal for another reason", m.View().Content, b.connectionID, b.attemptID, b.member, b.workspace)
			next, _ = m.Update(response{command: "confirm-connection-identity", connectionID: a.connectionID, attemptID: a.attemptID, mutation: true, err: &protocol.Rejection{Message: "no returned identity awaits confirmation for this connection and attempt: it was already settled, it expired, or authorization restarted; run oauth start again"}})
			m = next.(model)
			assertIdentityShown(t, label+", after A's hold ended", m.View().Content, b.connectionID, b.attemptID, b.member, b.workspace)
			if strings.Contains(m.View().Content, a.attemptID) {
				t.Fatalf("%s: A is shown after the host refused it as no longer held", label)
			}
			m = settle(m, b, store.IdentityBindingBound)
			if len(m.pendingIdentities) != 0 || strings.Contains(m.View().Content, "Confirm the identit") {
				t.Fatalf("%s: a settled identity is still awaiting confirmation", label)
			}
		}
	}
}
