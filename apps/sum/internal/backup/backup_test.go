package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	_ "modernc.org/sqlite"
)

func prepareExistingTargetState(t *testing.T, runtimeDir string) {
	t.Helper()
	if err := os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(filepath.Join(runtimeDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
}

func prepareRuntimeAt(t *testing.T, runtimeDir string) store.Connection {
	t.Helper()
	if err := os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(filepath.Join(runtimeDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err = database.Send(ctx, "ops", "backup-message", "durable message"); err != nil {
		t.Fatal(err)
	}
	connection, err := database.RegisterConnection(ctx, store.ConnectionSpec{
		Provider:          "notion",
		AccountID:         "acct-backup",
		AccountLabel:      "backup fixture",
		WorkspaceID:       "workspace-backup",
		ServerURL:         "http://127.0.0.1:9",
		SupportedActions:  []string{"notion.update_page"},
		EventCapabilities: []string{},
	}, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(runtimeDir, "artifacts", "reports", "result.txt")
	if err := os.MkdirAll(filepath.Dir(artifact), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifact, []byte("host-local evidence\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return connection
}

func prepareRuntime(t *testing.T) (string, store.Connection) {
	t.Helper()
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	return runtimeDir, prepareRuntimeAt(t, runtimeDir)
}

func fileSHA(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func TestApprovedBackupIsConsistentDeterministicAndCustodySafe(t *testing.T) {
	runtimeDir, _ := prepareRuntime(t)
	custody, err := auth.OpenFileCustody(filepath.Join(runtimeDir, "custody"))
	if err != nil {
		t.Fatal(err)
	}
	if err = custody.Put(context.Background(), "cn_test/ae_test", auth.Credential{AccessToken: "portable-secret-must-not-appear", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "auth.json"), []byte(`{"access_token":"engine-secret-must-not-appear"}`), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(runtimeDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE connections SET health_reason='provider echoed ya29.health-token-abcdef123456'`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	firstDir := filepath.Join(t.TempDir(), "first")
	secondDir := filepath.Join(t.TempDir(), "second")
	first, err := Backup(context.Background(), runtimeDir, firstDir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Backup(context.Background(), runtimeDir, secondDir)
	if err != nil {
		t.Fatal(err)
	}
	if first.DatabaseSHA != second.DatabaseSHA {
		t.Fatalf("database capture hash changed without writes: %s != %s", first.DatabaseSHA, second.DatabaseSHA)
	}
	for _, relative := range []string{"payload/state.sqlite", "payload/artifacts/reports/result.txt", "manifest.json", "SHA256SUMS"} {
		if fileSHA(t, filepath.Join(firstDir, filepath.FromSlash(relative))) != fileSHA(t, filepath.Join(secondDir, filepath.FromSlash(relative))) {
			t.Fatalf("artifact capture %s changed without source writes", relative)
		}
	}
	manifestBody, err := os.ReadFile(filepath.Join(firstDir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest Manifest
	if err = json.Unmarshal(manifestBody, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.CredentialCustodyIncluded || manifest.EngineAuthIncluded {
		t.Fatalf("portable credential export flags are wrong: %+v", manifest)
	}
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Timestamp == "" || manifest.App.SchemaVersion != store.SchemaVersion || len(manifest.ReauthenticationRequired) == 0 || manifest.RuntimeArtifactRoot == "" || manifest.RuntimeArtifactHost != hostname {
		t.Fatalf("manifest missing required metadata: %+v", manifest)
	}
	encodedTree, err := os.ReadFile(filepath.Join(firstDir, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	combined := string(manifestBody) + string(encodedTree)
	for _, secret := range []string{"portable-secret-must-not-appear", "engine-secret-must-not-appear", "ya29.health-token-abcdef123456"} {
		if strings.Contains(combined, secret) {
			t.Fatalf("backup metadata leaked secret %q", secret)
		}
	}
	if !strings.Contains(combined, "provider echoed [redacted]") {
		t.Fatalf("backup snapshot did not preserve redacted health evidence: %s", combined)
	}
	if _, err = os.Lstat(filepath.Join(firstDir, "payload", "custody")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("custody was exported or artifact missing unexpectedly: %v", err)
	}
	for _, path := range []string{filepath.Join(firstDir, "payload", "state.sqlite"), filepath.Join(firstDir, "manifest.json"), filepath.Join(firstDir, "SHA256SUMS")} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("%s mode=%o, want 0600", path, info.Mode().Perm())
		}
	}
}

func TestApprovedBackupCapturesConsistentSnapshotDuringConcurrentWrites(t *testing.T) {
	runtimeDir := filepath.Join(t.TempDir(), "runtime space?")
	if err := os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(filepath.Join(runtimeDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	stop := make(chan struct{})
	writeErrors := make(chan error, 128)
	firstWrite := make(chan struct{}, 1)
	var writers sync.WaitGroup
	for worker := 0; worker < 2; worker++ {
		writers.Add(1)
		go func(worker int) {
			defer writers.Done()
			for index := 0; ; index++ {
				select {
				case <-stop:
					return
				default:
				}
				_, err := database.Send(ctx, "live", fmt.Sprintf("writer-%d-%d", worker, index), fmt.Sprintf("write %d/%d", worker, index))
				if err != nil {
					writeErrors <- err
					return
				}
				select {
				case firstWrite <- struct{}{}:
				default:
				}
			}
		}(worker)
	}
	select {
	case <-firstWrite:
	case <-time.After(2 * time.Second):
		t.Fatal("concurrent writer did not commit an initial write before backup")
	}
	backupDir := filepath.Join(t.TempDir(), "backup space?")
	report, err := Backup(ctx, runtimeDir, backupDir)
	close(stop)
	writers.Wait()
	close(writeErrors)
	for writeErr := range writeErrors {
		t.Fatalf("concurrent writer failed: %v", writeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	restored, err := store.Open(filepath.Join(backupDir, "payload", "state.sqlite"))
	if err != nil {
		t.Fatalf("online backup snapshot does not open: %v", err)
	}
	snapshot, err := restored.Snapshot(ctx, "live")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Messages) == 0 || report.Manifest.Snapshot.Integrity != "ok" {
		t.Fatalf("live backup snapshot is empty or invalid: messages=%d manifest=%+v", len(snapshot.Messages), report.Manifest.Snapshot)
	}
	if err = restored.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestApprovedRestoreCleanRuntimeAndReauthWithoutCustody(t *testing.T) {
	runtimeDir, connection := prepareRuntime(t)
	spacedArtifact := filepath.Join(runtimeDir, "artifacts", "reports", "report with spaces.txt")
	if err := os.WriteFile(spacedArtifact, []byte("spaces in names\n"), 0600); err != nil {
		t.Fatal(err)
	}
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := Backup(context.Background(), runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "restored")
	report, err := Restore(context.Background(), backupDir, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.ReauthRequired) != 1 || report.ReauthRequired[0] != connection.ConnectionID {
		t.Fatalf("restore did not require reauth for missing custody: %+v", report)
	}
	if report.CustodyPreserved {
		t.Fatalf("clean target unexpectedly reported preserved custody: %+v", report)
	}
	database, err := store.Open(filepath.Join(target, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	restoredConnection, err := database.InspectConnection(context.Background(), connection.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	if restoredConnection.Status != store.ConnectionReauthRequired || restoredConnection.AccountEpoch != connection.AccountEpoch {
		t.Fatalf("restored connection mismatch: %+v want reauth epoch %s", restoredConnection, connection.AccountEpoch)
	}
	snapshot, err := database.Snapshot(context.Background(), "ops")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Messages) != 1 || snapshot.Messages[0].Text != "durable message" {
		t.Fatalf("restored messages mismatch: %+v", snapshot.Messages)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	artifact, err := os.ReadFile(filepath.Join(target, "artifacts", "reports", "result.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(artifact) != "host-local evidence\n" {
		t.Fatalf("restored artifact mismatch: %q", artifact)
	}
	spaced, err := os.ReadFile(filepath.Join(target, "artifacts", "reports", "report with spaces.txt"))
	if err != nil || string(spaced) != "spaces in names\n" {
		t.Fatalf("artifact with spaces was not restored: %q %v", spaced, err)
	}
	lockInfo, err := os.Lstat(filepath.Join(target, "host.lock"))
	if err != nil || !lockInfo.Mode().IsRegular() || lockInfo.Mode().Perm() != 0600 {
		t.Fatalf("restored runtime did not carry an owner-only host lock: %+v %v", lockInfo, err)
	}
}

func TestApprovedRestorePreservesValidEncryptedCustodyInPlace(t *testing.T) {
	runtimeDir, connection := prepareRuntime(t)
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := Backup(context.Background(), runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "restored")
	prepareExistingTargetState(t, target)
	custody, err := auth.OpenFileCustody(filepath.Join(target, "custody"))
	if err != nil {
		t.Fatal(err)
	}
	secret := "preserved-encrypted-secret"
	if err = custody.Put(context.Background(), auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch), auth.Credential{AccessToken: secret, TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	if err = custody.Put(context.Background(), auth.CredentialKey("cn_absent_from_backup", "ae_absent_from_backup"), auth.Credential{AccessToken: "valid-orphaned-custody-token", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	beforeFiles, err := filepath.Glob(filepath.Join(target, "custody", "*"))
	if err != nil || len(beforeFiles) == 0 {
		t.Fatalf("custody fixture files: %v %v", beforeFiles, err)
	}
	beforeHashes := map[string]string{}
	for _, path := range beforeFiles {
		beforeHashes[filepath.Base(path)] = fileSHA(t, path)
	}
	report, err := Restore(context.Background(), backupDir, target)
	if err != nil {
		t.Fatal(err)
	}
	if !report.CustodyPreserved {
		t.Fatalf("custody was not preserved: %+v", report)
	}
	if len(report.ReauthRequired) != 0 {
		t.Fatalf("ready exact custody unexpectedly required reauth: %+v", report)
	}
	for name, before := range beforeHashes {
		if got := fileSHA(t, filepath.Join(target, "custody", name)); got != before {
			t.Fatalf("custody file %s changed during restore: %s != %s", name, got, before)
		}
	}
	database, err := store.Open(filepath.Join(target, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	restoredConnection, err := database.InspectConnection(context.Background(), connection.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	if restoredConnection.Status != store.ConnectionActive {
		t.Fatalf("ready custody connection status=%s, want active", restoredConnection.Status)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestApprovedRestoreRejectsTamperAndUnsupportedSchemaBeforeMutation(t *testing.T) {
	runtimeDir, _ := prepareRuntime(t)
	makeBackup := func() string {
		backupDir := filepath.Join(t.TempDir(), "backup")
		if _, err := Backup(context.Background(), runtimeDir, backupDir); err != nil {
			t.Fatal(err)
		}
		return backupDir
	}
	makeTarget := func() (string, map[string]string) {
		target := filepath.Join(t.TempDir(), "target")
		if err := os.MkdirAll(target, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(target, "state.sqlite"), []byte("canary"), 0600); err != nil {
			t.Fatal(err)
		}
		return target, map[string]string{"state.sqlite": fileSHA(t, filepath.Join(target, "state.sqlite"))}
	}
	assertUnchanged := func(target string, hashes map[string]string) {
		t.Helper()
		for name, before := range hashes {
			if got := fileSHA(t, filepath.Join(target, name)); got != before {
				t.Fatalf("target file %s mutated: %s != %s", name, got, before)
			}
		}
		entries, err := os.ReadDir(target)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != len(hashes) {
			t.Fatalf("target gained unexpected entries during failed restore: %+v", entries)
		}
	}
	rewriteManifest := func(backupDir string, mutate func(*Manifest)) {
		t.Helper()
		manifestPath := filepath.Join(backupDir, "manifest.json")
		manifestBody, err := os.ReadFile(manifestPath)
		if err != nil {
			t.Fatal(err)
		}
		var manifest Manifest
		if err = json.Unmarshal(manifestBody, &manifest); err != nil {
			t.Fatal(err)
		}
		mutate(&manifest)
		updatedManifest, err := marshalManifest(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(manifestPath, updatedManifest, 0600); err != nil {
			t.Fatal(err)
		}
		var sums strings.Builder
		for _, artifact := range manifest.Artifacts {
			fmt.Fprintf(&sums, "%s  %s\n", artifact.SHA256, artifact.Path)
		}
		manifestSHA, _, err := sha256File(manifestPath)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sums, "%s  manifest.json\n", manifestSHA)
		if err = os.WriteFile(filepath.Join(backupDir, "SHA256SUMS"), []byte(sums.String()), 0600); err != nil {
			t.Fatal(err)
		}
	}

	tampered := makeBackup()
	if err := os.WriteFile(filepath.Join(tampered, "payload", "artifacts", "reports", "result.txt"), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	target, hashes := makeTarget()
	if _, err := Restore(context.Background(), tampered, target); err == nil || !strings.Contains(err.Error(), "corrupt or tampered") {
		t.Fatalf("tampered artifact error: %v", err)
	}
	assertUnchanged(target, hashes)

	symlinkedSums := makeBackup()
	outsideSums := filepath.Join(t.TempDir(), "outside-sums")
	if err := os.WriteFile(outsideSums, []byte("not a valid checksum set\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(symlinkedSums, "SHA256SUMS")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideSums, filepath.Join(symlinkedSums, "SHA256SUMS")); err != nil {
		t.Fatal(err)
	}
	target, hashes = makeTarget()
	if _, err := Restore(context.Background(), symlinkedSums, target); err == nil || !strings.Contains(err.Error(), "SHA256SUMS is not a regular file") {
		t.Fatalf("symlink checksum-set error: %v", err)
	}
	assertUnchanged(target, hashes)

	missing := makeBackup()
	if err := os.Remove(filepath.Join(missing, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	target, hashes = makeTarget()
	if _, err := Restore(context.Background(), missing, target); err == nil || !strings.Contains(err.Error(), "manifest is missing") {
		t.Fatalf("missing manifest error: %v", err)
	}
	assertUnchanged(target, hashes)

	trailing := makeBackup()
	manifestFile, err := os.OpenFile(filepath.Join(trailing, "manifest.json"), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = manifestFile.WriteString("{}\n"); err != nil {
		manifestFile.Close()
		t.Fatal(err)
	}
	if err = manifestFile.Close(); err != nil {
		t.Fatal(err)
	}
	// The checksum file cannot make trailing JSON valid; validation must reject
	// the malformed manifest before checksum comparison.
	target, hashes = makeTarget()
	if _, err := Restore(context.Background(), trailing, target); err == nil || !strings.Contains(err.Error(), "trailing data") {
		t.Fatalf("trailing manifest error: %v", err)
	}
	assertUnchanged(target, hashes)

	mismatched := makeBackup()
	rewriteManifest(mismatched, func(manifest *Manifest) {
		manifest.DatabaseSHA256 = strings.Repeat("0", 64)
	})
	target, hashes = makeTarget()
	if _, err := Restore(context.Background(), mismatched, target); err == nil || !strings.Contains(err.Error(), "database checksum does not match") {
		t.Fatalf("database checksum mismatch error: %v", err)
	}
	assertUnchanged(target, hashes)

	unexpected := makeBackup()
	payloadLock := filepath.Join(unexpected, "payload", "host.lock")
	if err := os.WriteFile(payloadLock, []byte("not a valid payload artifact"), 0600); err != nil {
		t.Fatal(err)
	}
	rewriteManifest(unexpected, func(manifest *Manifest) {
		sha, size, err := sha256File(payloadLock)
		if err != nil {
			t.Fatal(err)
		}
		manifest.Artifacts = append(manifest.Artifacts, Artifact{Path: "payload/host.lock", SHA256: sha, Size: size, Mode: "0600"})
	})
	target, hashes = makeTarget()
	if _, err := Restore(context.Background(), unexpected, target); err == nil || !strings.Contains(err.Error(), "non-artifact payload path") {
		t.Fatalf("unexpected payload artifact error: %v", err)
	}
	assertUnchanged(target, hashes)

	missingTimestamp := makeBackup()
	rewriteManifest(missingTimestamp, func(manifest *Manifest) { manifest.Timestamp = "" })
	target, hashes = makeTarget()
	if _, err := Restore(context.Background(), missingTimestamp, target); err == nil || !strings.Contains(err.Error(), "snapshot timestamp") {
		t.Fatalf("missing timestamp error: %v", err)
	}
	assertUnchanged(target, hashes)

	newerProtocol := makeBackup()
	rewriteManifest(newerProtocol, func(manifest *Manifest) { manifest.App.ProtocolVersion = 999 })
	target, hashes = makeTarget()
	if _, err := Restore(context.Background(), newerProtocol, target); err == nil || !strings.Contains(err.Error(), "protocol version 999") {
		t.Fatalf("newer protocol error: %v", err)
	}
	assertUnchanged(target, hashes)

	unsupported := makeBackup()
	db, err := sql.Open("sqlite", filepath.Join(unsupported, "payload", "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`PRAGMA user_version=99`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	rewriteManifest(unsupported, func(manifest *Manifest) {
		for index := range manifest.Artifacts {
			if manifest.Artifacts[index].Path == "payload/state.sqlite" {
				sha, size, err := sha256File(filepath.Join(unsupported, "payload", "state.sqlite"))
				if err != nil {
					t.Fatal(err)
				}
				manifest.Artifacts[index].SHA256 = sha
				manifest.Artifacts[index].Size = size
				manifest.DatabaseSHA256 = sha
			}
		}
	})
	target, hashes = makeTarget()
	if _, err = Restore(context.Background(), unsupported, target); err == nil || !strings.Contains(err.Error(), "unsupported") || !strings.Contains(err.Error(), "upgrade sum") {
		t.Fatalf("unsupported schema error: %v", err)
	}
	assertUnchanged(target, hashes)
}

func TestApprovedRestoreRefusesLiveHostLock(t *testing.T) {
	runtimeDir, _ := prepareRuntime(t)
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := Backup(context.Background(), runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	targetRoot, err := os.MkdirTemp("", "sumlive")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(targetRoot)
	target := filepath.Join(targetRoot, "live")
	live, err := host.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Restore(context.Background(), backupDir, target); err == nil || !strings.Contains(err.Error(), "live host") || !strings.Contains(err.Error(), "sum host stop") {
		t.Fatalf("live host restore error: %v", err)
	}
	if err = live.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestApprovedBackupRejectsOverlappingDestinationAndHardLinkedArtifacts(t *testing.T) {
	runtimeDir, _ := prepareRuntime(t)
	if _, err := Backup(context.Background(), runtimeDir, filepath.Join(runtimeDir, "artifacts", "backup-inside")); err == nil || !strings.Contains(err.Error(), "outside the source runtime") {
		t.Fatalf("overlapping backup destination error: %v", err)
	}
	external := filepath.Join(t.TempDir(), "hardlink-source")
	if err := os.WriteFile(external, []byte("hardlinked evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(external, filepath.Join(runtimeDir, "artifacts", "hardlinked.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := Backup(context.Background(), runtimeDir, filepath.Join(t.TempDir(), "backup")); err == nil || !strings.Contains(err.Error(), "hard-linked") {
		t.Fatalf("hard-linked artifact backup error: %v", err)
	}
}

func TestApprovedRestoreRejectsOverlappingBackupAndRuntime(t *testing.T) {
	runtimeDir, _ := prepareRuntime(t)
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := Backup(context.Background(), runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(context.Background(), backupDir, filepath.Join(backupDir, "runtime-inside")); err == nil || !strings.Contains(err.Error(), "disjoint") {
		t.Fatalf("runtime inside backup restore error: %v", err)
	}
	if _, err := Restore(context.Background(), filepath.Join(backupDir, "payload"), filepath.Join(t.TempDir(), "target")); err == nil {
		t.Fatal("restore accepted a payload subdirectory as a complete backup")
	}
}

func TestApprovedBackupRejectsSymlinkAndCredentialLikeArtifacts(t *testing.T) {
	runtimeDir, _ := prepareRuntime(t)
	artifactRoot := filepath.Join(runtimeDir, "artifacts")
	if err := os.Symlink(filepath.Join(runtimeDir, "state.sqlite"), filepath.Join(artifactRoot, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := Backup(context.Background(), runtimeDir, filepath.Join(t.TempDir(), "backup")); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink artifact backup error: %v", err)
	}
	if err := os.Remove(filepath.Join(artifactRoot, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifactRoot, "auth.json"), []byte(`{"access_token":"not-exported"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Backup(context.Background(), runtimeDir, filepath.Join(t.TempDir(), "backup")); err == nil || !strings.Contains(err.Error(), "credential material") {
		t.Fatalf("credential-like artifact backup error: %v", err)
	}
}
