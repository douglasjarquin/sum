package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	_ "modernc.org/sqlite"
)

func rewriteBackupManifest(t *testing.T, backupDir string, mutate func(*Manifest)) {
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

func validRepairBackup(t *testing.T) string {
	t.Helper()
	runtimeDir, _ := prepareRuntime(t)
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := Backup(context.Background(), runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	return backupDir
}

func TestApprovedRestoreRefusesUnrelatedTargetBeforeMutation(t *testing.T) {
	backupDir := validRepairBackup(t)
	target := filepath.Join(t.TempDir(), "unrelated")
	if err := os.MkdirAll(target, 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0750); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(target, "keep-me.txt")
	if err := os.WriteFile(marker, []byte("unrelated user data\n"), 0600); err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Restore(context.Background(), backupDir, target); err == nil || !strings.Contains(err.Error(), "unrecognized entry") {
		t.Fatalf("unrelated target restore error: %v", err)
	}
	body, err := os.ReadFile(marker)
	if err != nil || string(body) != "unrelated user data\n" {
		t.Fatalf("unrelated marker changed: %q %v", body, err)
	}
	afterInfo, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	if afterInfo.Mode().Perm() != beforeInfo.Mode().Perm() {
		t.Fatalf("target mode changed during refused restore: before %o after %o", beforeInfo.Mode().Perm(), afterInfo.Mode().Perm())
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "keep-me.txt" {
		t.Fatalf("refused restore changed target entries: %+v", entries)
	}
}

func TestApprovedRestoreAcceptsCompletelyEmptyTarget(t *testing.T) {
	backupDir := validRepairBackup(t)
	target := filepath.Join(t.TempDir(), "empty")
	if err := os.MkdirAll(target, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(context.Background(), backupDir, target); err != nil {
		t.Fatalf("empty target restore: %v", err)
	}
	info, err := store.Inspect(context.Background(), filepath.Join(target, "state.sqlite"))
	if err != nil || !info.Exists || info.UserVersion != store.SchemaVersion {
		t.Fatalf("empty target did not receive a valid restore: %+v %v", info, err)
	}
}

func TestApprovedRestoreRefusesNewerTargetSchemaWithoutClobbering(t *testing.T) {
	backupDir := validRepairBackup(t)
	target := filepath.Join(t.TempDir(), "target")
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(target, "state.sqlite")
	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(fmt.Sprintf("PRAGMA user_version=%d", store.SchemaVersion+1)); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	before := fileSHA(t, databasePath)
	if _, err = Restore(context.Background(), backupDir, target); err == nil || !strings.Contains(err.Error(), "newer") || !strings.Contains(err.Error(), "upgrade sum") {
		t.Fatalf("newer target schema restore error: %v", err)
	}
	if got := fileSHA(t, databasePath); got != before {
		t.Fatalf("newer target database bytes changed: %s != %s", got, before)
	}
}

func TestApprovedBackupRestoreRejectSymlinkedPhysicalOverlap(t *testing.T) {
	runtimeDir, _ := prepareRuntime(t)
	alias := filepath.Join(t.TempDir(), "runtime-alias")
	if err := os.Symlink(runtimeDir, alias); err != nil {
		t.Fatal(err)
	}
	aliasedDestination := filepath.Join(alias, "backup-inside")
	if _, err := Backup(context.Background(), runtimeDir, aliasedDestination); err == nil || !strings.Contains(err.Error(), "physically outside") {
		t.Fatalf("symlinked backup destination error: %v", err)
	}
	if _, err := os.Lstat(aliasedDestination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("symlinked backup destination was created: %v", err)
	}

	backupDir := validRepairBackup(t)
	nestedRoot := t.TempDir()
	nested := filepath.Join(nestedRoot, "nested")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	movedBackup := filepath.Join(nested, "bak")
	if err := os.Rename(backupDir, movedBackup); err != nil {
		t.Fatal(err)
	}
	nestedAlias := filepath.Join(nestedRoot, "alias")
	if err := os.Symlink(nested, nestedAlias); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(context.Background(), filepath.Join(nestedAlias, "bak"), nested); err == nil || !strings.Contains(err.Error(), "physically disjoint") {
		t.Fatalf("symlinked restore overlap error: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(movedBackup, "manifest.json")); err != nil {
		t.Fatalf("overlapping backup was deleted or mutated through alias: %v", err)
	}
}

func TestApprovedRestoreFailsClosedForMalformedOrCorruptCustody(t *testing.T) {
	backupDir := validRepairBackup(t)
	newTarget := func() string {
		target := filepath.Join(t.TempDir(), "target")
		if err := os.MkdirAll(filepath.Join(target, "custody"), 0700); err != nil {
			t.Fatal(err)
		}
		return target
	}
	assertNoDatabase := func(target string) {
		t.Helper()
		if _, err := os.Lstat(filepath.Join(target, "state.sqlite")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("corrupt custody restore created or replaced state.sqlite: %v", err)
		}
	}

	t.Run("malformed key", func(t *testing.T) {
		target := newTarget()
		keyPath := filepath.Join(target, "custody", "custody.key")
		if err := os.WriteFile(keyPath, []byte("not-a-valid-key"), 0600); err != nil {
			t.Fatal(err)
		}
		before := fileSHA(t, keyPath)
		if _, err := Restore(context.Background(), backupDir, target); err == nil || !strings.Contains(err.Error(), "custody.key") || !strings.Contains(err.Error(), "malformed") {
			t.Fatalf("malformed custody key error: %v", err)
		}
		if got := fileSHA(t, keyPath); got != before {
			t.Fatal("malformed custody key changed during refused restore")
		}
		assertNoDatabase(target)
	})

	t.Run("invalid short record name", func(t *testing.T) {
		target := newTarget()
		keyPath := filepath.Join(target, "custody", "custody.key")
		if err := os.WriteFile(keyPath, []byte(strings.Repeat("0", 64)), 0600); err != nil {
			t.Fatal(err)
		}
		recordPath := filepath.Join(target, "custody", "a.sec")
		if err := os.WriteFile(recordPath, []byte("corrupt"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Restore(context.Background(), backupDir, target); err == nil || !strings.Contains(err.Error(), "invalid name") {
			t.Fatalf("invalid custody record name error: %v", err)
		}
		assertNoDatabase(target)
	})

	t.Run("ciphertext authentication failure", func(t *testing.T) {
		target := newTarget()
		custodyDir := filepath.Join(target, "custody")
		custody, err := auth.OpenFileCustody(custodyDir)
		if err != nil {
			t.Fatal(err)
		}
		if err = custody.Put(context.Background(), "cn_repair/ae_repair", auth.Credential{AccessToken: "must-not-leak", TokenType: "Bearer"}); err != nil {
			t.Fatal(err)
		}
		entries, err := filepath.Glob(filepath.Join(custodyDir, "*.sec"))
		if err != nil || len(entries) != 1 {
			t.Fatalf("custody record fixture: %+v %v", entries, err)
		}
		if err = os.WriteFile(entries[0], []byte("corrupt ciphertext"), 0600); err != nil {
			t.Fatal(err)
		}
		before := fileSHA(t, entries[0])
		if _, err = Restore(context.Background(), backupDir, target); err == nil || !strings.Contains(err.Error(), "authenticated and decrypted") {
			t.Fatalf("corrupt custody ciphertext error: %v", err)
		}
		if strings.Contains(err.Error(), "must-not-leak") {
			t.Fatalf("custody validation leaked plaintext in error: %v", err)
		}
		if got := fileSHA(t, entries[0]); got != before {
			t.Fatal("corrupt custody record changed during refused restore")
		}
		assertNoDatabase(target)
	})
}

func TestApprovedRestoreCleanEmptyCustodyRequiresReauthentication(t *testing.T) {
	runtimeDir, connection := prepareRuntime(t)
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := Backup(context.Background(), runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.MkdirAll(filepath.Join(target, "custody"), 0700); err != nil {
		t.Fatal(err)
	}
	report, err := Restore(context.Background(), backupDir, target)
	if err != nil {
		t.Fatal(err)
	}
	if !report.CustodyPreserved || len(report.ReauthRequired) != 1 || report.ReauthRequired[0] != connection.ConnectionID {
		t.Fatalf("clean empty custody restore report: %+v want preserved empty custody and reauth", report)
	}
}

func TestApprovedBackupRejectsCaseInsensitiveCredentialArtifacts(t *testing.T) {
	runtimeDir, _ := prepareRuntime(t)
	artifactRoot := filepath.Join(runtimeDir, "artifacts")
	for _, name := range []string{"oauth-token.json", "OAUTH-TOKEN.JSON", "Auth.JSON", "Custody.Key", "secret.txt", "password-notes.txt", "id_rsa_backup", ".env.local"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(artifactRoot, name)
			if err := os.WriteFile(path, []byte("not portable"), 0600); err != nil {
				t.Fatal(err)
			}
			defer os.Remove(path)
			if _, err := Backup(context.Background(), runtimeDir, filepath.Join(t.TempDir(), "backup")); err == nil || !strings.Contains(err.Error(), "credential material") {
				t.Fatalf("credential artifact %s backup error: %v", name, err)
			}
		})
	}
}

func TestApprovedRestoreRejectsCaseInsensitiveCredentialArtifacts(t *testing.T) {
	for _, name := range []string{"oauth-token.json", "OAUTH-TOKEN.JSON", "Auth.JSON", "Custody.Key", "secret.txt"} {
		t.Run(name, func(t *testing.T) {
			backupDir := validRepairBackup(t)
			payloadPath := filepath.Join(backupDir, "payload", "artifacts", name)
			if err := os.WriteFile(payloadPath, []byte("not portable"), 0600); err != nil {
				t.Fatal(err)
			}
			rewriteBackupManifest(t, backupDir, func(manifest *Manifest) {
				sha, size, err := sha256File(payloadPath)
				if err != nil {
					t.Fatal(err)
				}
				manifest.Artifacts = append(manifest.Artifacts, Artifact{Path: "payload/artifacts/" + name, SHA256: sha, Size: size, Mode: "0600"})
			})
			target := filepath.Join(t.TempDir(), "target")
			if _, err := Restore(context.Background(), backupDir, target); err == nil || !strings.Contains(err.Error(), "credential") {
				t.Fatalf("credential artifact %s restore error: %v", name, err)
			}
			if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("credential artifact restore created target: %v", err)
			}
		})
	}
}

func TestApprovedBackupAcceptsRelativeDestinations(t *testing.T) {
	runtimeDir, _ := prepareRuntime(t)
	root := t.TempDir()
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chdir(previous); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	}()
	for _, name := range []string{"relative-dir", "bak"} {
		report, err := Backup(context.Background(), runtimeDir, name)
		if err != nil {
			t.Fatalf("relative backup %s: %v", name, err)
		}
		if !filepath.IsAbs(report.BackupDir) {
			t.Fatalf("relative backup report did not canonicalize destination: %q", report.BackupDir)
		}
		if _, err = validateBackup(filepath.Join(root, name)); err != nil {
			t.Fatalf("relative backup %s is not valid: %v", name, err)
		}
	}
	target := filepath.Join(t.TempDir(), "restored")
	if _, err = Restore(context.Background(), filepath.Join(root, "bak"), target); err != nil {
		t.Fatalf("relative backup is not restorable: %v", err)
	}
}

func TestApprovedRestoreRejectsHardLinkedPayloadFile(t *testing.T) {
	backupDir := validRepairBackup(t)
	artifact := filepath.Join(backupDir, "payload", "artifacts", "reports", "result.txt")
	external := filepath.Join(t.TempDir(), "hardlink-source")
	if err := os.WriteFile(external, []byte("host-local evidence\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(artifact); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(external, artifact); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if _, err := Restore(context.Background(), backupDir, target); err == nil || !strings.Contains(err.Error(), "hard-linked") {
		t.Fatalf("hard-linked payload restore error: %v", err)
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hard-linked payload restore created target: %v", err)
	}
}

func TestApprovedRestoreRejectsHardLinkedTrustRoots(t *testing.T) {
	for _, name := range []string{"manifest.json", "SHA256SUMS"} {
		t.Run(name, func(t *testing.T) {
			backupDir := validRepairBackup(t)
			trustRoot := filepath.Join(backupDir, name)
			external := filepath.Join(t.TempDir(), name)
			body, err := os.ReadFile(trustRoot)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(external, body, 0600); err != nil {
				t.Fatal(err)
			}
			if err = os.Remove(trustRoot); err != nil {
				t.Fatal(err)
			}
			if err = os.Link(external, trustRoot); err != nil {
				t.Fatal(err)
			}
			if _, err = Restore(context.Background(), backupDir, filepath.Join(t.TempDir(), "target")); err == nil || !strings.Contains(err.Error(), "hard-linked") {
				t.Fatalf("hard-linked trust root %s restore error: %v", name, err)
			}
		})
	}
}

func TestApprovedRestoreDetectsPostValidationConcurrentSourceTamper(t *testing.T) {
	backupDir := validRepairBackup(t)
	validated, err := validateBackup(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(backupDir, "payload", "artifacts", "reports", "result.txt")
	writeDone := make(chan error, 1)
	go func() {
		file, err := os.OpenFile(artifact, os.O_RDWR, 0600)
		if err == nil {
			_, err = file.WriteAt([]byte("X"), 0)
			if closeErr := file.Close(); err == nil {
				err = closeErr
			}
		}
		writeDone <- err
	}()
	stage := filepath.Join(t.TempDir(), "stage")
	copyErr := restorePayloadFiles(validated, stage)
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
	if copyErr == nil || !strings.Contains(copyErr.Error(), "approved checksum") {
		t.Fatalf("post-validation tamper staging error: %v", copyErr)
	}
}

func TestApprovedRestoreTransitionLockPreventsHostStartupDuringSwap(t *testing.T) {
	backupDir := validRepairBackup(t)
	targetRoot, err := os.MkdirTemp("", "sumrst")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(targetRoot)
	target := filepath.Join(targetRoot, "runtime")
	var probeErr error
	restoreSwapProbeForTest = func() {
		if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
			probeErr = fmt.Errorf("host startup created a gap runtime directory: %v", err)
			return
		}
		started, err := host.Open(target)
		if err == nil {
			_ = started.Close()
			probeErr = errors.New("host started inside the restore rename gap")
			return
		}
		if !strings.Contains(err.Error(), "runtime restore") {
			probeErr = fmt.Errorf("host startup failed for an unexpected reason: %w", err)
		}
	}
	defer func() { restoreSwapProbeForTest = nil }()
	if _, err := Restore(context.Background(), backupDir, target); err != nil {
		t.Fatalf("restore with transition probe: %v", err)
	}
	if probeErr != nil {
		t.Fatal(probeErr)
	}
	started, err := host.Open(target)
	if err != nil {
		t.Fatalf("host cannot open the completed restored runtime: %v", err)
	}
	if err = started.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := store.Inspect(context.Background(), filepath.Join(target, "state.sqlite"))
	if err != nil || !info.Exists || info.UserVersion != store.SchemaVersion || info.SpaceCount != 1 {
		t.Fatalf("completed restore booted or retained empty state: %+v %v", info, err)
	}
}
