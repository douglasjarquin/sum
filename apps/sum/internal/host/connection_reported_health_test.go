package host

import (
	"context"
	jsonv2 "encoding/json/v2"
	"path/filepath"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// seedReportedHealthConnection registers an active connection whose stored
// health reads ready and whose credential custody holds a ready credential.
func seedReportedHealthConnection(t *testing.T, h *Host, socket, account string) store.Connection {
	t.Helper()
	ctx := context.Background()
	spec := hostConnectionSpec("https://mcp.example.test/mcp")
	spec.AccountID = account
	registered, err := protocol.Call(ctx, socket, protocol.Request{Command: "register-connection", ConnectionSpec: spec})
	if err != nil {
		t.Fatal(err)
	}
	connection := *registered.Connection
	if err = h.custody.Put(ctx, auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch), auth.Credential{AccessToken: "access-" + account, RefreshToken: "refresh-" + account, TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if err = h.store.ActivateConnectionForEpoch(ctx, connection.ConnectionID, connection.AccountEpoch, "oauth credential identity verified", time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	return connection
}

// The functional review's F2 on the host's surfaces: a connection whose
// renewed credential custody holds unverified, while the health write that
// would have said so was refused, is reported unverified by every host
// response and by the routine catalog, never ready. A ready connection and a
// locked one report the health they have.
func TestHostReportsTheCustodyStateOverAStoredReadyHealth(t *testing.T) {
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	unverified := seedReportedHealthConnection(t, h, socket, "acct-unverified")
	ready := seedReportedHealthConnection(t, h, socket, "acct-ready")
	locked := seedReportedHealthConnection(t, h, socket, "acct-locked")
	if _, err := h.store.SetConnectionStatus(ctx, locked.ConnectionID, store.ConnectionLocked, "credential custody is not ready", time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	db := openRuntimeDatabaseForTest(t, dir)
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER refuse_unverified_health BEFORE UPDATE OF health_state ON connections WHEN NEW.health_state='unverified' BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`); err != nil {
		t.Fatal(err)
	}
	key := auth.CredentialKey(unverified.ConnectionID, unverified.AccountEpoch)
	record, err := h.custody.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.custody.PutState(ctx, key, record.Credential, auth.StateUnverified); err != nil {
		t.Fatal(err)
	}
	if stored, inspectErr := h.store.InspectConnection(ctx, unverified.ConnectionID); inspectErr != nil || stored.HealthState != auth.StateReady {
		t.Fatalf("setup: stored health %s %v", stored.HealthState, inspectErr)
	}

	want := map[string][2]string{
		unverified.ConnectionID: {auth.StateUnverified, auth.IdentityUnverifiedReason},
		ready.ConnectionID:      {auth.StateReady, "oauth credential identity verified"},
		locked.ConnectionID:     {auth.StateLocked, "credential custody is not ready"},
	}
	check := func(surface string, connection store.Connection) {
		t.Helper()
		expected := want[connection.ConnectionID]
		if connection.HealthState != expected[0] || connection.HealthReason != expected[1] {
			t.Errorf("%s reported connection %s health %s (%s), want %s (%s)", surface, connection.AccountID, connection.HealthState, connection.HealthReason, expected[0], expected[1])
		}
	}
	listed, err := protocol.Call(ctx, socket, protocol.Request{Command: "list-connections"})
	if err != nil || len(listed.Connections) != 3 {
		t.Fatalf("list-connections: %d %v", len(listed.Connections), err)
	}
	for _, connection := range listed.Connections {
		check("list-connections", connection)
	}
	snapshot, err := protocol.Call(ctx, socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil || snapshot.Snapshot == nil || len(snapshot.Snapshot.Connections) != 3 {
		t.Fatalf("snapshot: %+v %v", snapshot.Snapshot, err)
	}
	for _, connection := range snapshot.Snapshot.Connections {
		check("snapshot", connection)
	}
	for _, command := range []string{"inspect-connection", "connection-health"} {
		for id := range want {
			response, callErr := protocol.Call(ctx, socket, protocol.Request{Command: command, ConnectionID: id})
			if callErr != nil || response.Connection == nil {
				t.Fatalf("%s: %v", command, callErr)
			}
			check(command, *response.Connection)
		}
	}
	catalog, err := h.routineConnectionCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The routine tool records the catalog as JSON; read it as a model does.
	body, err := jsonv2.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	var catalogued struct {
		Connections []store.Connection `json:"connections"`
	}
	if err = jsonv2.Unmarshal(body, &catalogued); err != nil || len(catalogued.Connections) != 2 {
		t.Fatalf("routine catalog: %s %v", body, err)
	}
	for _, connection := range catalogued.Connections {
		check("routine catalog", connection)
	}
	if stored, inspectErr := h.store.InspectConnection(ctx, unverified.ConnectionID); inspectErr != nil || stored.HealthState != auth.StateReady {
		t.Fatalf("setup: the unverified health write was not refused: stored health %s %v", stored.HealthState, inspectErr)
	}
}
