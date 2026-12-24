package backup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// The functional review's F2 in backup manifests and restore reports: a
// connection whose stored health reads ready is reported with the state its
// credential custody holds. An active connection whose renewed credential
// is unverified, as a refused health write leaves it, appears unverified in
// the manifest. A paused one whose credential is ready keeps its ready health
// in the manifest, and appears unavailable in the report of a restore that
// brought no custody.
func TestBackupAndRestoreReportTheCustodyStateOverAStoredReadyHealth(t *testing.T) {
	runtimeDir, unverified := prepareRuntime(t)
	ctx := context.Background()
	database, err := store.Open(filepath.Join(runtimeDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	paused, err := database.RegisterConnection(ctx, store.ConnectionSpec{Provider: "notion", AccountID: "acct-paused", AccountLabel: "paused fixture", WorkspaceID: "workspace-backup", ServerURL: "http://127.0.0.1:9", SupportedActions: []string{"notion.update_page"}, EventCapabilities: []string{}}, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	custody, err := auth.OpenFileCustody(filepath.Join(runtimeDir, "custody"))
	if err != nil {
		t.Fatal(err)
	}
	credential := auth.Credential{AccessToken: "backup-access", RefreshToken: "backup-refresh", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}
	for _, connection := range []store.Connection{unverified, paused} {
		if err = custody.Put(ctx, auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch), credential); err != nil {
			t.Fatal(err)
		}
		if err = database.ActivateConnectionForEpoch(ctx, connection.ConnectionID, connection.AccountEpoch, "oauth credential identity verified", time.Now().UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = database.PauseConnection(ctx, paused.ConnectionID, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	if err = custody.PutState(ctx, auth.CredentialKey(unverified.ConnectionID, unverified.AccountEpoch), credential, auth.StateUnverified); err != nil {
		t.Fatal(err)
	}

	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err = Backup(ctx, runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(backupDir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest Manifest
	if err = json.Unmarshal(body, &manifest); err != nil {
		t.Fatal(err)
	}
	health := func(info store.Info) map[string][2]string {
		reported := map[string][2]string{}
		for _, connection := range info.Connections {
			reported[connection.ConnectionID] = [2]string{connection.HealthState, connection.HealthReason}
		}
		return reported
	}
	inManifest := health(manifest.Snapshot)
	if got := inManifest[unverified.ConnectionID]; got != [2]string{auth.StateUnverified, auth.IdentityUnverifiedReason} {
		t.Fatalf("manifest reports the unverified credential's connection with health %v", got)
	}
	if got := inManifest[paused.ConnectionID]; got != [2]string{auth.StateReady, "paused by local authority"} {
		t.Fatalf("manifest reports the ready paused connection with health %v", got)
	}

	report, err := Restore(ctx, backupDir, filepath.Join(t.TempDir(), "restored"))
	if err != nil {
		t.Fatal(err)
	}
	afterRestore := health(report.PostRestore)
	if got := afterRestore[paused.ConnectionID]; got[0] != auth.StateUnavailable {
		t.Fatalf("restore report shows the paused connection restored without custody with health %v", got)
	}
	if got := afterRestore[unverified.ConnectionID]; got[0] == auth.StateReady {
		t.Fatalf("restore report shows the connection restored without custody with health %v", got)
	}
}
