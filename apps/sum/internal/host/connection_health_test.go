package host

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth/mcpauthtest"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// connectThroughHost registers a hosted MCP connection and authorizes it
// through the host's protocol, as the CLI does.
func connectThroughHost(t *testing.T, socket string, fake *mcpauthtest.Fake) store.Connection {
	t.Helper()
	ctx := context.Background()
	registered, err := protocol.Call(ctx, socket, protocol.Request{Command: "register-connection", ConnectionSpec: hostConnectionSpec(fake.ResourceURL())})
	if err != nil {
		t.Fatal(err)
	}
	connection := *registered.Connection
	config := &store.OAuthConfig{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, Provider: connection.Provider, RedirectURI: unusedLoopbackCallback(t), Scopes: []string{}, Mode: "loopback"}
	started, err := protocol.Call(ctx, socket, protocol.Request{Command: "start-connection-auth", OAuthConfig: config})
	if err != nil {
		t.Fatal(err)
	}
	redirect, err := fake.Authorize(started.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	query := redirect.Query()
	completed, err := protocol.Call(ctx, socket, protocol.Request{Command: "complete-connection-auth", ConnectionID: connection.ConnectionID, OAuthAttemptID: started.AuthAttemptID, OAuthState: query.Get("state"), OAuthCode: query.Get("code"), OAuthIssuer: query.Get("iss")})
	if err != nil || completed.CredentialState != auth.StateReady {
		t.Fatalf("complete oauth: %+v %v", completed, err)
	}
	return connection
}

// A health check refreshes a credential whose identity is still unverified, as
// it refreshes an expired one, so the connection does not wait for renewal.
func TestConnectionHealthRefreshesAnUnverifiedCredential(t *testing.T) {
	fake := mcpauthtest.New(t, mcpauthtest.Options{})
	fake.Identity = map[string]any{"user_id": "acct-1", "workspace_id": "ws-1"}
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	connection := connectThroughHost(t, socket, fake)
	ctx := context.Background()
	key := auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch)
	record, err := h.custody.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.custody.PutState(ctx, key, record.Credential, auth.StateUnverified); err != nil {
		t.Fatal(err)
	}
	health, err := protocol.Call(ctx, socket, protocol.Request{Command: "connection-health", ConnectionID: connection.ConnectionID})
	if err != nil || health.CredentialState != auth.StateReady || health.Connection == nil || health.Connection.Status != store.ConnectionActive {
		t.Fatalf("health of an unverified credential: %+v %v", health, err)
	}
	if got := h.custody.State(ctx, key); got != auth.StateReady {
		t.Fatalf("custody after the health check is %s, want %s", got, auth.StateReady)
	}
}

// A health check moves an unavailable connection whose credential custody
// reads cleanly again back to the status its credential supports.
func TestConnectionHealthRecoversAnUnavailableConnection(t *testing.T) {
	fake := mcpauthtest.New(t, mcpauthtest.Options{})
	fake.Identity = map[string]any{"user_id": "acct-1", "workspace_id": "ws-1"}
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	connection := connectThroughHost(t, socket, fake)
	ctx := context.Background()
	// A refresh earlier found custody unreadable; it reads cleanly now.
	if _, err := h.store.SetConnectionStatus(ctx, connection.ConnectionID, store.ConnectionUnavailable, "credential custody is unavailable", connectionNow(h)); err != nil {
		t.Fatal(err)
	}
	health, err := protocol.Call(ctx, socket, protocol.Request{Command: "connection-health", ConnectionID: connection.ConnectionID})
	if err != nil || health.CredentialState != auth.StateReady || health.Connection == nil {
		t.Fatalf("health of a recovered connection: %+v %v", health, err)
	}
	if health.Connection.Status != store.ConnectionActive || !strings.HasPrefix(health.Connection.HealthReason, "credential custody recovered: ") {
		t.Fatalf("after the health check the connection is %s (%s)", health.Connection.Status, health.Connection.HealthReason)
	}
}

// A health check whose refresh fails still answers with the connection as that
// refresh settled it, not as it stood before.
func TestConnectionHealthReturnsTheSettledConnectionWhenItsRefreshFails(t *testing.T) {
	fake := mcpauthtest.New(t, mcpauthtest.Options{})
	fake.Identity = map[string]any{"user_id": "acct-1", "workspace_id": "ws-1"}
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	connection := connectThroughHost(t, socket, fake)
	ctx := context.Background()
	key := auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch)
	record, err := h.custody.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	// An expired credential whose refresh grant the provider no longer knows.
	record.Credential.RefreshToken = "revoked-refresh-token"
	record.Credential.ExpiresAt = 1
	if err = h.custody.Put(ctx, key, record.Credential); err != nil {
		t.Fatal(err)
	}
	health, err := protocol.Call(ctx, socket, protocol.Request{Command: "connection-health", ConnectionID: connection.ConnectionID})
	if err == nil || health.CredentialState != auth.StateReauthRequired || health.Connection == nil {
		t.Fatalf("health with a revoked grant: %+v %v", health, err)
	}
	if health.Connection.Status != store.ConnectionReauthRequired {
		t.Fatalf("health answered the connection as %s (%s), not as the refresh settled it", health.Connection.Status, health.Connection.HealthReason)
	}
}
