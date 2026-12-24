package diagnostics

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// The functional review's F2 in doctor: an active connection whose stored
// health reads ready while custody holds its renewed credential unverified,
// as a refused health write leaves it, is reported unverified. A ready
// connection and a locked one report the health they have.
func TestDoctorReportsTheCustodyStateOverAStoredReadyHealth(t *testing.T) {
	runtimeDir := t.TempDir()
	custody, err := auth.OpenFileCustody(filepath.Join(runtimeDir, "custody"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	credential := auth.Credential{AccessToken: "doctor-access", RefreshToken: "doctor-refresh", TokenType: "Bearer"}
	connections := []store.ConnectionInfo{
		{ConnectionID: "cn_unverified", Provider: "google", Status: store.ConnectionActive, AccountEpoch: "ae_1", HealthState: auth.StateReady, HealthReason: "oauth credential identity verified"},
		{ConnectionID: "cn_ready", Provider: "google", Status: store.ConnectionActive, AccountEpoch: "ae_2", HealthState: auth.StateReady, HealthReason: "oauth credential identity verified"},
		{ConnectionID: "cn_locked", Provider: "google", Status: store.ConnectionLocked, AccountEpoch: "ae_3", HealthState: auth.StateLocked, HealthReason: "credential custody is not ready"},
	}
	for _, connection := range connections {
		if err = custody.Put(ctx, auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch), credential); err != nil {
			t.Fatal(err)
		}
	}
	if err = custody.PutState(ctx, auth.CredentialKey("cn_unverified", "ae_1"), credential, auth.StateUnverified); err != nil {
		t.Fatal(err)
	}
	check := checkConnections(runtimeDir, store.Info{Exists: true, UserVersion: store.SchemaVersion, Connections: connections}, nil)
	entries, _ := check.Details["connections"].([]map[string]any)
	want := map[string][2]string{
		"cn_unverified": {auth.StateUnverified, auth.IdentityUnverifiedReason},
		"cn_ready":      {auth.StateReady, "oauth credential identity verified"},
		"cn_locked":     {auth.StateLocked, "credential custody is not ready"},
	}
	if len(entries) != len(want) {
		t.Fatalf("doctor reported %d connections: %+v", len(entries), check.Details)
	}
	for _, entry := range entries {
		expected := want[entry["connection_id"].(string)]
		if entry["health_state"] != expected[0] || entry["health_reason"] != expected[1] {
			t.Errorf("doctor reported %s health %v (%v), want %s (%s)", entry["connection_id"], entry["health_state"], entry["health_reason"], expected[0], expected[1])
		}
	}
}
