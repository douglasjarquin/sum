package auth

// Regressions for the binding properties the independent token-handling
// review found held but untested (its R3 to R7), plus hosted MCP relay mode.
// They run only against local fakes.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth/mcpauthtest"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// No OAuth request follows a redirect, so a 307 from the token, probe, or
// registration endpoint cannot carry a code, verifier, or refresh token
// elsewhere.
func TestOAuthRequestsFollowNoRedirect(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		elsewhere.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer other.Close()
	redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/capture", http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()
	manager := NewManager(nil, nil, redirector.Client(), nil)
	defer func() { _ = manager.Close() }()
	if _, _, err := manager.tokenRequest(context.Background(), redirector.URL+"/token", url.Values{"refresh_token": {"redirect-refresh"}, "code_verifier": {"redirect-verifier"}}); err == nil {
		t.Fatal("a redirected token request succeeded")
	}
	if _, err := manager.probeMCPChallenge(context.Background(), redirector.URL+"/mcp"); err == nil {
		t.Fatal("a redirected probe succeeded")
	}
	if _, err := manager.registerMCPClient(context.Background(), mcpAuthorizationServer{RegistrationEndpoint: redirector.URL + "/register"}, "http://127.0.0.1:1/cb"); err == nil {
		t.Fatal("a redirected registration succeeded")
	}
	if elsewhere.Load() != 0 {
		t.Fatalf("a redirect was followed %d times", elsewhere.Load())
	}
}

// Plain HTTP is allowed only for a loopback-HTTP MCP server and only at a
// literal loopback host; a name that merely resolves to loopback is refused.
func TestMCPAuthorizationLoopbackHTTPAllowance(t *testing.T) {
	for _, tc := range []struct {
		raw          string
		loopbackHTTP bool
		ok           bool
	}{
		{"http://127.0.0.1:9/token", false, false},
		{"http://127.0.0.1:9/token", true, true},
		{"http://[::1]:9/token", true, true},
		{"http://localhost:9/token", true, true},
		{"http://localtest.me:9/token", true, false},
		{"http://127.0.0.1.nip.io:9/token", true, false},
		{"http://LOCALHOST:9/token", true, false},
		{"http://example.test/token", true, false},
		{"https://u:p@example.test/token", false, false},
		{"https://example.test/token#f", false, false},
	} {
		if _, err := allowedMCPAuthorizationURL("endpoint", tc.raw, tc.loopbackHTTP); (err == nil) != tc.ok {
			t.Errorf("%s loopbackHTTP=%v: err=%v want ok=%v", tc.raw, tc.loopbackHTTP, err, tc.ok)
		}
	}
	for raw, want := range map[string]bool{"http://localhost/mcp": true, "http://127.0.0.2/mcp": true, "https://127.0.0.1/mcp": false, "http://mcp.example.test/mcp": false} {
		parsed, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := parsed.Scheme == "http" && isLoopbackHost(parsed.Hostname()); got != want {
			t.Errorf("loopback HTTP server %s = %v, want %v", raw, got, want)
		}
	}
}

// Resource comparison folds scheme and host case and the default port, and
// nothing else.
func TestCanonicalResourceNormalization(t *testing.T) {
	for _, pair := range [][2]string{
		{"https://mcp.notion.com/mcp", "HTTPS://MCP.NOTION.COM/mcp"},
		{"https://mcp.notion.com/mcp", "https://mcp.notion.com:443/mcp"},
		{"https://[::1]:443/mcp", "https://[::1]/mcp"},
	} {
		a, okA := canonicalResource(pair[0])
		b, okB := canonicalResource(pair[1])
		if !okA || !okB || a != b {
			t.Errorf("expected equal: %s %s -> %s %s", pair[0], pair[1], a, b)
		}
	}
	for _, pair := range [][2]string{
		{"https://mcp.notion.com/mcp", "https://mcp.notion.com/mcp/"},
		{"https://mcp.notion.com/mcp", "https://mcp.notion.com/MCP"},
		{"https://mcp.notion.com/mcp", "https://xn--mcp-notion.com/mcp"},
		{"https://mcp.notion.com/mcp", "https://mcp.notion.com/mcp?x=1"},
	} {
		a, _ := canonicalResource(pair[0])
		b, _ := canonicalResource(pair[1])
		if a == b {
			t.Errorf("expected different: %s %s", pair[0], pair[1])
		}
	}
	for _, bad := range []string{"https://u@mcp.notion.com/mcp", "https://mcp.notion.com/mcp#f", "/mcp", ""} {
		if _, ok := canonicalResource(bad); ok {
			t.Errorf("accepted %q", bad)
		}
	}
}

// A challenge may name protected-resource metadata on another origin, but
// that metadata must describe the connection's own resource.
func TestCrossOriginResourceMetadataMustNameTheResource(t *testing.T) {
	other := mcpauthtest.New(t, mcpauthtest.Options{TLS: true})
	fixture := newHostedFixture(t, func(f *mcpauthtest.Fake) {
		f.Challenge = `Bearer resource_metadata="` + other.ProtectedResourceMetadataURL() + `"`
	}, nil)
	if _, err := fixture.manager.StartAuth(t.Context(), fixture.startInput(false)); err == nil || !strings.Contains(err.Error(), "different resource") {
		t.Fatalf("cross-origin metadata for another resource: %v", err)
	}
	if other.Registrations() != 0 || fixture.fake.Registrations() != 0 {
		t.Fatal("registered a client after metadata for another resource")
	}
}

// RFC 8414 lets the token endpoint sit on another HTTPS origin than the
// issuer; the issuer's TLS authenticates the metadata naming it. The code is
// exchanged there and nowhere else.
func TestCrossOriginTokenEndpointIsUsed(t *testing.T) {
	var exchanged atomic.Int32
	sink := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			exchanged.Add(1)
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer sink.Close()
	fixture := newHostedFixture(t, func(f *mcpauthtest.Fake) {
		f.MutateAuthorizationServer = func(document map[string]any) { document["token_endpoint"] = sink.URL + "/token" }
	}, nil)
	fixture.manager.client.Transport = sink.Client().Transport // trusts every httptest TLS server
	started := fixture.start(t, false)
	attempt, err := fixture.store.InspectOAuthAttempt(t.Context(), started.AttemptID)
	if err != nil || attempt.TokenEndpoint != sink.URL+"/token" || attempt.Issuer != fixture.fake.Issuer() {
		t.Fatalf("attempt endpoints: %+v %v", attempt, err)
	}
	if err = fixture.complete(t, started, fixture.authorize(t, started)); err == nil {
		t.Fatal("the sink's refusal did not fail the exchange")
	}
	if exchanged.Load() != 1 {
		t.Fatalf("token requests at the discovered endpoint: %d", exchanged.Load())
	}
	for _, request := range fixture.fake.Requests() {
		if request.Path == "/token" {
			t.Fatal("the issuer's own origin received the code")
		}
	}
}

// Hosted MCP authorization also works in relay mode: the completion needs
// the relay signature, and the relay secret stays in custody.
func TestHostedMCPRelayCompletion(t *testing.T) {
	fixture := newHostedFixture(t, nil, nil)
	input := fixture.startInput(false)
	input.Config.Mode = "relay"
	input.Config.RedirectURI = "https://relay.example.test/oauth/callback"
	input.RelaySecret = "hosted-relay-secret"
	started, err := fixture.manager.StartAuth(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	query := fixture.authorize(t, started)
	callback := CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: query.Get("state"), Code: query.Get("code"), Issuer: query.Get("iss")}
	if _, err = fixture.manager.CompleteAuth(t.Context(), callback); err == nil || !strings.Contains(err.Error(), "relay authentication") {
		t.Fatalf("unsigned hosted relay completion: %v", err)
	}
	callback.RelayTime = fixture.clock.Now().UnixMilli()
	mac := hmac.New(sha256.New, []byte(input.RelaySecret))
	_, _ = mac.Write([]byte(callback.AttemptID + "\n" + callback.State + "\n" + callback.ConnectionID + "\n" + callback.Code + "\n" + strconv.FormatInt(callback.RelayTime, 10)))
	callback.RelaySignature = hex.EncodeToString(mac.Sum(nil))
	if _, err = fixture.manager.CompleteAuth(t.Context(), callback); err != nil {
		t.Fatalf("signed hosted relay completion: %v", err)
	}
	config, err := fixture.store.LoadOAuthConfig(t.Context(), fixture.connection.ConnectionID)
	if err != nil || config.Mode != "relay" || !config.HasRelaySecret || config.RedirectURI != input.Config.RedirectURI {
		t.Fatalf("hosted relay config: %+v %v", config, err)
	}
	if connection := fixture.inspectConnection(t); connection.Status != store.ConnectionActive {
		t.Fatalf("hosted relay connection: %+v", connection)
	}
	fixture.clock.Add(2 * time.Hour)
	if state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); err != nil || state != StateReady {
		t.Fatalf("hosted relay refresh: %s %v", state, err)
	}
}
