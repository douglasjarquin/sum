package backup

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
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

func inventoryTree(t *testing.T, root string) map[string]string {
	t.Helper()
	inventory := map[string]string{}
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			inventory[relative] = "dir " + info.Mode().String()
		case entry.Type()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			inventory[relative] = "symlink " + info.Mode().String() + " -> " + target
		case info.Mode().IsRegular():
			sha := "unreadable"
			if _, err := os.ReadFile(path); err == nil {
				sha = fileSHA(t, path)
			}
			inventory[relative] = fmt.Sprintf("file %s size=%d sha256=%s", info.Mode().String(), info.Size(), sha)
		default:
			inventory[relative] = "special " + info.Mode().String()
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return inventory
}

func assertSameInventory(t *testing.T, before, after map[string]string, label string) {
	t.Helper()
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("%s changed during rejected restore:\nbefore: %#v\nafter: %#v", label, before, after)
	}
}

func copyFileForTest(t *testing.T, source, destination string) {
	t.Helper()
	body, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(destination, body, 0600); err != nil {
		t.Fatal(err)
	}
}

func custodyRecordNameForTest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:]) + ".sec"
}

func writeLegacyV1CustodyRecordForTest(t *testing.T, custodyDir, key string, credential auth.Credential) string {
	t.Helper()
	keyBody, err := os.ReadFile(filepath.Join(custodyDir, "custody.key"))
	if err != nil {
		t.Fatal(err)
	}
	keyBytes, err := hex.DecodeString(string(keyBody))
	if err != nil || len(keyBytes) != 32 {
		t.Fatalf("custody key fixture is invalid: %v length=%d", err, len(keyBytes))
	}
	block, err := aes.NewCipher(keyBytes)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := json.Marshal(credential)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err = io.ReadFull(rand.Reader, nonce); err != nil {
		t.Fatal(err)
	}
	wrapped := struct {
		Version    int    `json:"version"`
		State      string `json:"state"`
		Nonce      string `json:"nonce"`
		Ciphertext string `json:"ciphertext"`
	}{Version: 1, State: auth.StateReady, Nonce: hex.EncodeToString(nonce), Ciphertext: hex.EncodeToString(gcm.Seal(nil, nonce, plain, nil))}
	body, err := json.Marshal(wrapped)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(custodyDir, custodyRecordNameForTest(key))
	if err = os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func requireCaseInsensitiveFilesystem(t *testing.T, dir string) {
	t.Helper()
	lower := filepath.Join(dir, "caseprobe")
	if err := os.Mkdir(lower, 0700); err != nil {
		t.Fatal(err)
	}
	lowerInfo, err := os.Stat(lower)
	if err != nil {
		t.Fatal(err)
	}
	upperInfo, err := os.Stat(filepath.Join(dir, "CASEPROBE"))
	if err != nil || !os.SameFile(lowerInfo, upperInfo) {
		t.Skip("test requires a case-insensitive filesystem")
	}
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
	prepareExistingTargetState(t, target)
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

func TestApprovedRestoreRefusesRuntimeLookalikeTreesBeforeMutation(t *testing.T) {
	backupDir := validRepairBackup(t)
	fixtures := []struct {
		name  string
		setup func(t *testing.T, target string)
		want  string
	}{
		{
			name: "logs-only tree",
			setup: func(t *testing.T, target string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Join(target, "logs"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(target, "logs", "marker"), []byte("keep logs\n"), 0600); err != nil {
					t.Fatal(err)
				}
			},
			want: "positive sum runtime ownership",
		},
		{
			name: "artifacts-only tree",
			setup: func(t *testing.T, target string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Join(target, "artifacts"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(target, "artifacts", "marker"), []byte("keep artifacts\n"), 0600); err != nil {
					t.Fatal(err)
				}
			},
			want: "positive sum runtime ownership",
		},
		{
			name: "foreign sqlite database",
			setup: func(t *testing.T, target string) {
				t.Helper()
				db, err := sql.Open("sqlite", filepath.Join(target, "state.sqlite"))
				if err != nil {
					t.Fatal(err)
				}
				if _, err = db.Exec(`CREATE TABLE foreign_data (id INTEGER PRIMARY KEY, body TEXT)`); err != nil {
					db.Close()
					t.Fatal(err)
				}
				if err = db.Close(); err != nil {
					t.Fatal(err)
				}
			},
			want: "recognized sum schema",
		},
		{
			name: "foreign sqlite database claiming sum version",
			setup: func(t *testing.T, target string) {
				t.Helper()
				db, err := sql.Open("sqlite", filepath.Join(target, "state.sqlite"))
				if err != nil {
					t.Fatal(err)
				}
				if _, err = db.Exec(`CREATE TABLE foreign_data (id INTEGER PRIMARY KEY, body TEXT)`); err != nil {
					db.Close()
					t.Fatal(err)
				}
				if _, err = db.Exec(fmt.Sprintf("PRAGMA user_version=%d", store.SchemaVersion)); err != nil {
					db.Close()
					t.Fatal(err)
				}
				if err = db.Close(); err != nil {
					t.Fatal(err)
				}
			},
			want: "recognized sum",
		},
	}
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) {
			parent := t.TempDir()
			target := filepath.Join(parent, "unrelated")
			if err := os.MkdirAll(target, 0755); err != nil {
				t.Fatal(err)
			}
			fixture.setup(t, target)
			beforeTarget := inventoryTree(t, target)
			beforeParent := inventoryTree(t, parent)
			if _, err := Restore(context.Background(), backupDir, target); err == nil || !strings.Contains(err.Error(), fixture.want) {
				t.Fatalf("lookalike target restore error: %v want substring %q", err, fixture.want)
			}
			assertSameInventory(t, beforeTarget, inventoryTree(t, target), "target inventory")
			assertSameInventory(t, beforeParent, inventoryTree(t, parent), "parent inventory")
			if _, err := os.Lstat(filepath.Join(parent, ".unrelated.runtime.lock")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("rejected lookalike target created a sibling runtime lock: %v", err)
			}
		})
	}
}

func TestApprovedRestoreRejectsPartialForeignSchemaClaimingSumVersions(t *testing.T) {
	backupDir := validRepairBackup(t)
	for _, version := range []int64{1, store.SchemaVersion} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			parent := t.TempDir()
			target := filepath.Join(parent, fmt.Sprintf("partial%d", version))
			if err := os.MkdirAll(target, 0700); err != nil {
				t.Fatal(err)
			}
			databasePath := filepath.Join(target, "state.sqlite")
			db, err := sql.Open("sqlite", databasePath)
			if err != nil {
				t.Fatal(err)
			}
			statements := []string{
				`CREATE TABLE spaces(id,name)`,
				`CREATE TABLE threads(id,space_id,revision)`,
				`CREATE TABLE messages(id,space_id,text)`,
				`CREATE TABLE private_notes(body)`,
				`INSERT INTO private_notes(body) VALUES('do not lose')`,
				fmt.Sprintf(`PRAGMA user_version=%d`, version),
			}
			for _, statement := range statements {
				if _, err = db.Exec(statement); err != nil {
					db.Close()
					t.Fatalf("partial foreign fixture statement %q: %v", statement, err)
				}
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			beforeSHA := fileSHA(t, databasePath)
			beforeTarget := inventoryTree(t, target)
			beforeParent := inventoryTree(t, parent)
			if _, err = Restore(context.Background(), backupDir, target); err == nil || !strings.Contains(err.Error(), "recognized sum") || !strings.Contains(err.Error(), "private_notes") {
				t.Fatalf("partial foreign schema restore error: %v", err)
			}
			if got := fileSHA(t, databasePath); got != beforeSHA {
				t.Fatalf("partial foreign database bytes changed: %s != %s", got, beforeSHA)
			}
			db, err = sql.Open("sqlite", databasePath)
			if err != nil {
				t.Fatal(err)
			}
			var note string
			if err = db.QueryRow(`SELECT body FROM private_notes`).Scan(&note); err != nil || note != "do not lose" {
				db.Close()
				t.Fatalf("private_notes row was not preserved: %q %v", note, err)
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			assertSameInventory(t, beforeTarget, inventoryTree(t, target), "target inventory")
			assertSameInventory(t, beforeParent, inventoryTree(t, parent), "parent inventory")
			lockPath := filepath.Join(parent, "."+filepath.Base(target)+".runtime.lock")
			if _, err = os.Lstat(lockPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("rejected partial foreign target created a sibling runtime lock: %v", err)
			}
		})
	}
}

func replaceInitialSchemaStatement(t *testing.T, schema, old, replacement string) string {
	t.Helper()
	if !strings.Contains(schema, old) {
		t.Fatalf("initial schema does not contain expected statement %q", old)
	}
	return strings.Replace(schema, old, replacement, 1)
}

func writeCoreConstraintFixture(t *testing.T, path, schema string, statements []string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(schema); err != nil {
		db.Close()
		t.Fatalf("core constraint fixture schema: %v", err)
	}
	for _, statement := range statements {
		if _, err = db.Exec(statement); err != nil {
			db.Close()
			t.Fatalf("core constraint fixture statement %q: %v", statement, err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestApprovedRestoreRejectsWeakenedCoreConstraints(t *testing.T) {
	const spacesTable = `CREATE TABLE spaces (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE);`
	const messagesTable = `CREATE TABLE messages (id INTEGER PRIMARY KEY, space_id INTEGER NOT NULL REFERENCES spaces(id), text TEXT NOT NULL);`
	cases := []struct {
		name       string
		schema     func(t *testing.T) string
		statements []string
	}{
		{
			name: "partial unique index",
			schema: func(t *testing.T) string {
				schema := replaceInitialSchemaStatement(t, schemaConstant(t, "store.go", "initialSchema"), spacesTable, `CREATE TABLE spaces (id INTEGER PRIMARY KEY, name TEXT NOT NULL);`)
				return replaceInitialSchemaStatement(t, schema, `PRAGMA user_version=1;`, "CREATE UNIQUE INDEX fake ON spaces(name) WHERE 0;\nPRAGMA user_version=1;")
			},
			statements: []string{
				`INSERT INTO spaces(id,name) VALUES(1,'duplicate'),(2,'duplicate')`,
			},
		},
		{
			name: "composite primary key",
			schema: func(t *testing.T) string {
				return replaceInitialSchemaStatement(t, schemaConstant(t, "store.go", "initialSchema"), spacesTable, `CREATE TABLE spaces (id INTEGER, extra TEXT, name TEXT NOT NULL UNIQUE, PRIMARY KEY(id, extra));`)
			},
			statements: []string{
				`INSERT INTO spaces(id,extra,name) VALUES(1,'first','duplicate-id-one'),(1,'second','duplicate-id-two')`,
			},
		},
		{
			name: "composite foreign key",
			schema: func(t *testing.T) string {
				schema := replaceInitialSchemaStatement(t, schemaConstant(t, "store.go", "initialSchema"), spacesTable, `CREATE TABLE spaces (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE, UNIQUE(id,name));`)
				return replaceInitialSchemaStatement(t, schema, messagesTable, `CREATE TABLE messages (id INTEGER PRIMARY KEY, space_id INTEGER NOT NULL, other TEXT, text TEXT NOT NULL, FOREIGN KEY(space_id,other) REFERENCES spaces(id,name));`)
			},
			statements: []string{
				`PRAGMA foreign_keys=ON`,
				`INSERT INTO spaces(id,name) VALUES(1,'legitimate')`,
				`INSERT INTO messages(id,space_id,other,text) VALUES(1,999,NULL,'orphaned')`,
			},
		},
	}
	backupDir := validRepairBackup(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			target := filepath.Join(parent, "runtime")
			if err := os.MkdirAll(target, 0700); err != nil {
				t.Fatal(err)
			}
			databasePath := filepath.Join(target, "state.sqlite")
			writeCoreConstraintFixture(t, databasePath, tc.schema(t), tc.statements)
			beforeSHA := fileSHA(t, databasePath)
			beforeTarget := inventoryTree(t, target)
			beforeParent := inventoryTree(t, parent)
			if _, err := Restore(context.Background(), backupDir, target); err == nil || !strings.Contains(err.Error(), "recognized sum") {
				t.Fatalf("%s restore error: %v", tc.name, err)
			}
			if got := fileSHA(t, databasePath); got != beforeSHA {
				t.Fatalf("%s database bytes changed: %s != %s", tc.name, got, beforeSHA)
			}
			assertSameInventory(t, beforeTarget, inventoryTree(t, target), "target inventory")
			assertSameInventory(t, beforeParent, inventoryTree(t, parent), "parent inventory")
			lockPath := filepath.Join(parent, "."+filepath.Base(target)+".runtime.lock")
			if _, err := os.Lstat(lockPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("rejected %s target created a sibling runtime lock: %v", tc.name, err)
			}
		})
	}
}

func TestApprovedRestoreAcceptsHistoricalSumRuntimeTargets(t *testing.T) {
	backupDir := validRepairBackup(t)
	initial := schemaConstant(t, "store.go", "initialSchema")
	work := schemaConstant(t, "work_schema.go", "workSchema")
	selection := schemaConstant(t, "selection_schema.go", "selectionSchema")
	connections := schemaConstant(t, "connection_schema.go", "connectionsSchema")
	routines := schemaConstant(t, "routine_schema.go", "routinesSchema")
	events := schemaConstant(t, "routine_schema.go", "eventsSchema")
	cases := []struct {
		name    string
		schemas []string
		version int64
	}{
		{name: "v1", schemas: []string{initial}, version: 1},
		{name: "v4", schemas: []string{initial, work, selection}, version: 4},
		{name: "v8", schemas: []string{initial, work, selection, connections, routines, events}, version: 8},
		{name: "v9", version: store.SchemaVersion},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "runtime")
			if tc.schemas == nil {
				prepareExistingTargetState(t, target)
			} else {
				if err := os.MkdirAll(target, 0700); err != nil {
					t.Fatal(err)
				}
				writeMigrationFixture(t, filepath.Join(target, "state.sqlite"), tc.schemas...)
			}
			inspection, err := store.Inspect(context.Background(), filepath.Join(target, "state.sqlite"))
			if err != nil || inspection.UserVersion != tc.version {
				t.Fatalf("historical %s target did not pass inspection before restore: %+v %v", tc.name, inspection, err)
			}
			report, err := Restore(context.Background(), backupDir, target)
			if err != nil {
				t.Fatalf("historical %s target restore: %v", tc.name, err)
			}
			if report.PostRestore.UserVersion != store.SchemaVersion || report.PostRestore.Integrity != "ok" {
				t.Fatalf("historical %s target did not restore cleanly: %+v", tc.name, report.PostRestore)
			}
		})
	}
}

func TestApprovedRestoreFailsClosedForUnreadableOrMalformedTargetDatabase(t *testing.T) {
	backupDir := validRepairBackup(t)

	t.Run("non-sqlite garbage", func(t *testing.T) {
		parent := t.TempDir()
		target := filepath.Join(parent, "runtime")
		if err := os.MkdirAll(target, 0700); err != nil {
			t.Fatal(err)
		}
		databasePath := filepath.Join(target, "state.sqlite")
		if err := os.WriteFile(databasePath, []byte("not a sqlite database\n"), 0600); err != nil {
			t.Fatal(err)
		}
		beforeSHA := fileSHA(t, databasePath)
		beforeTarget := inventoryTree(t, target)
		beforeParent := inventoryTree(t, parent)
		if _, err := Restore(context.Background(), backupDir, target); err == nil {
			t.Fatal("restore replaced non-SQLite target garbage")
		}
		if got := fileSHA(t, databasePath); got != beforeSHA {
			t.Fatalf("non-SQLite target bytes changed: %s != %s", got, beforeSHA)
		}
		assertSameInventory(t, beforeTarget, inventoryTree(t, target), "target inventory")
		assertSameInventory(t, beforeParent, inventoryTree(t, parent), "parent inventory")
	})

	t.Run("chmod 000 newer schema", func(t *testing.T) {
		parent := t.TempDir()
		target := filepath.Join(parent, "runtime")
		prepareExistingTargetState(t, target)
		databasePath := filepath.Join(target, "state.sqlite")
		db, err := sql.Open("sqlite", databasePath)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(fmt.Sprintf(`PRAGMA user_version=%d`, store.SchemaVersion+1)); err != nil {
			db.Close()
			t.Fatal(err)
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
		beforeSHA := fileSHA(t, databasePath)
		if err = os.Chmod(databasePath, 0000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Chmod(databasePath, 0600); err != nil {
				t.Errorf("restore database fixture permissions: %v", err)
			}
		})
		beforeTarget := inventoryTree(t, target)
		beforeParent := inventoryTree(t, parent)
		if _, err = Restore(context.Background(), backupDir, target); err == nil {
			t.Fatal("restore replaced an unreadable newer target database")
		}
		assertSameInventory(t, beforeTarget, inventoryTree(t, target), "target inventory")
		assertSameInventory(t, beforeParent, inventoryTree(t, parent), "parent inventory")
		if err = os.Chmod(databasePath, 0600); err != nil {
			t.Fatal(err)
		}
		if got := fileSHA(t, databasePath); got != beforeSHA {
			t.Fatalf("unreadable target database bytes changed: %s != %s", got, beforeSHA)
		}
	})
}

func TestApprovedRejectedRestoreDoesNotCreateSQLiteSidecarsOrSiblingLock(t *testing.T) {
	backupDir := validRepairBackup(t)
	sourceRoot := t.TempDir()
	source := filepath.Join(sourceRoot, "source-runtime")
	if err := os.MkdirAll(source, 0700); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(filepath.Join(source, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = database.Send(context.Background(), "ops", "wal-fixture", "write retained in WAL"); err != nil {
		t.Fatal(err)
	}
	sourceDatabase := filepath.Join(source, "state.sqlite")
	if _, err = os.Lstat(sourceDatabase + "-wal"); err != nil {
		database.Close()
		t.Fatalf("WAL fixture did not retain a write-ahead log: %v", err)
	}
	parent := t.TempDir()
	target := filepath.Join(parent, "runtime")
	if err = os.MkdirAll(filepath.Join(target, "custody"), 0700); err != nil {
		t.Fatal(err)
	}
	copyFileForTest(t, sourceDatabase, filepath.Join(target, "state.sqlite"))
	copyFileForTest(t, sourceDatabase+"-wal", filepath.Join(target, "state.sqlite-wal"))
	if _, err = os.Lstat(sourceDatabase + "-shm"); err == nil {
		copyFileForTest(t, sourceDatabase+"-shm", filepath.Join(target, "state.sqlite-shm"))
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(target, "custody", "custody.key"), []byte("malformed"), 0600); err != nil {
		t.Fatal(err)
	}
	inspection, err := store.Inspect(context.Background(), filepath.Join(target, "state.sqlite"))
	if err != nil || inspection.UserVersion != store.SchemaVersion {
		t.Fatalf("WAL-aware isolated inspection did not recover the copied schema: %+v %v", inspection, err)
	}
	beforeTarget := inventoryTree(t, target)
	beforeParent := inventoryTree(t, parent)
	if _, err = Restore(context.Background(), backupDir, target); err == nil || !strings.Contains(err.Error(), "custody.key") {
		t.Fatalf("malformed custody over WAL target error: %v", err)
	}
	assertSameInventory(t, beforeTarget, inventoryTree(t, target), "target inventory")
	assertSameInventory(t, beforeParent, inventoryTree(t, parent), "parent inventory")
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, statErr := os.Lstat(filepath.Join(target, "state.sqlite"+suffix)); statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("target sidecar %s inspection error: %v", suffix, statErr)
		}
	}
	if _, err = os.Lstat(filepath.Join(parent, ".runtime.runtime.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rejected WAL custody target created a sibling runtime lock: %v", err)
	}
}

func TestApprovedBackupRestoreRejectsCaseInsensitivePhysicalOverlap(t *testing.T) {
	t.Run("backup destination inside mixed-case runtime", func(t *testing.T) {
		parent := t.TempDir()
		requireCaseInsensitiveFilesystem(t, parent)
		runtimeDir := filepath.Join(parent, "renamed")
		prepareRuntimeAt(t, runtimeDir)
		destination := filepath.Join(parent, "RENAMED", "missing", "bak")
		if _, err := Backup(context.Background(), runtimeDir, destination); err == nil || !strings.Contains(err.Error(), "physically outside") {
			t.Fatalf("mixed-case backup overlap error: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(runtimeDir, "missing", "bak")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("mixed-case overlapping backup was created: %v", err)
		}
	})

	t.Run("restore backup inside mixed-case runtime", func(t *testing.T) {
		parent := t.TempDir()
		requireCaseInsensitiveFilesystem(t, parent)
		target := filepath.Join(parent, "caseDir")
		prepareRuntimeAt(t, target)
		backupDir := validRepairBackup(t)
		nestedBackup := filepath.Join(target, "logs", "bak")
		if err := os.MkdirAll(filepath.Dir(nestedBackup), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(backupDir, nestedBackup); err != nil {
			t.Fatal(err)
		}
		mixedCaseBackup := filepath.Join(parent, "CASEDIR", "logs", "bak")
		if _, err := Restore(context.Background(), mixedCaseBackup, target); err == nil || !strings.Contains(err.Error(), "physically disjoint") {
			t.Fatalf("mixed-case restore overlap error: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(nestedBackup, "manifest.json")); err != nil {
			t.Fatalf("mixed-case overlapping backup was deleted or mutated: %v", err)
		}
	})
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
	stateHashes := map[string]string{}
	newTarget := func() string {
		target := filepath.Join(t.TempDir(), "target")
		prepareExistingTargetState(t, target)
		stateHashes[target] = fileSHA(t, filepath.Join(target, "state.sqlite"))
		if err := os.MkdirAll(filepath.Join(target, "custody"), 0700); err != nil {
			t.Fatal(err)
		}
		return target
	}
	assertStateUnchanged := func(target string) {
		t.Helper()
		if got := fileSHA(t, filepath.Join(target, "state.sqlite")); got != stateHashes[target] {
			t.Fatal("corrupt custody restore replaced the target state database")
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
		assertStateUnchanged(target)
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
		assertStateUnchanged(target)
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
		assertStateUnchanged(target)
	})
}

func TestApprovedRestoreFailsClosedForMalformedCustodyNonceWithoutPanic(t *testing.T) {
	backupDir := validRepairBackup(t)
	for _, fixture := range []struct {
		name  string
		nonce string
	}{
		{name: "short nonce", nonce: "00"},
		{name: "empty nonce", nonce: ""},
		{name: "oversized nonce", nonce: strings.Repeat("00", 32)},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			parent := t.TempDir()
			target := filepath.Join(parent, "runtime")
			prepareExistingTargetState(t, target)
			custodyDir := filepath.Join(target, "custody")
			if err := os.MkdirAll(custodyDir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(custodyDir, "custody.key"), []byte(strings.Repeat("0", 64)), 0600); err != nil {
				t.Fatal(err)
			}
			recordPath := filepath.Join(custodyDir, strings.Repeat("a", 64)+".sec")
			body := []byte(`{"version":1,"nonce":"` + fixture.nonce + `","ciphertext":"ab"}`)
			if err := os.WriteFile(recordPath, body, 0600); err != nil {
				t.Fatal(err)
			}
			beforeTarget := inventoryTree(t, target)
			beforeParent := inventoryTree(t, parent)
			if _, err := Restore(context.Background(), backupDir, target); err == nil || !strings.Contains(err.Error(), "authenticated and decrypted") {
				t.Fatalf("malformed nonce custody restore error: %v", err)
			}
			assertSameInventory(t, beforeTarget, inventoryTree(t, target), "target inventory")
			assertSameInventory(t, beforeParent, inventoryTree(t, parent), "parent inventory")
		})
	}
}

func TestApprovedRestoreRejectsWrongEpochCustodyRecordRename(t *testing.T) {
	runtimeDir, connection := prepareRuntime(t)
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := Backup(context.Background(), runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	target := filepath.Join(parent, "runtime")
	prepareExistingTargetState(t, target)
	custodyDir := filepath.Join(target, "custody")
	custody, err := auth.OpenFileCustody(custodyDir)
	if err != nil {
		t.Fatal(err)
	}
	expectedKey := auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch)
	otherKey := auth.CredentialKey(connection.ConnectionID, "ae_other")
	if err = custody.Put(context.Background(), expectedKey, auth.Credential{AccessToken: "expected-epoch-restore-token", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	expectedPath := filepath.Join(custodyDir, custodyRecordNameForTest(expectedKey))
	if err = os.Remove(expectedPath); err != nil {
		t.Fatal(err)
	}
	if err = custody.Put(context.Background(), otherKey, auth.Credential{AccessToken: "other-epoch-restore-token", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(filepath.Join(custodyDir, custodyRecordNameForTest(otherKey)), expectedPath); err != nil {
		t.Fatal(err)
	}
	beforeTarget := inventoryTree(t, target)
	beforeParent := inventoryTree(t, parent)
	report, err := Restore(context.Background(), backupDir, target)
	if err == nil {
		t.Fatalf("restore accepted a wrong-epoch custody record: %+v", report)
	}
	if !strings.Contains(err.Error(), "authenticated and decrypted") {
		t.Fatalf("wrong-epoch custody restore error: %v", err)
	}
	if strings.Contains(err.Error(), "other-epoch-restore-token") {
		t.Fatalf("wrong-epoch custody restore error leaked plaintext: %v", err)
	}
	assertSameInventory(t, beforeTarget, inventoryTree(t, target), "target inventory")
	assertSameInventory(t, beforeParent, inventoryTree(t, parent), "parent inventory")
}

func TestApprovedRestoreRejectsSwappedCustodyRecordsIncludingOrphans(t *testing.T) {
	runtimeDir, connection := prepareRuntime(t)
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := Backup(context.Background(), runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	target := filepath.Join(parent, "runtime")
	prepareExistingTargetState(t, target)
	custodyDir := filepath.Join(target, "custody")
	custody, err := auth.OpenFileCustody(custodyDir)
	if err != nil {
		t.Fatal(err)
	}
	backupKey := auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch)
	orphanKey := auth.CredentialKey("cn_absent_from_backup", "ae_absent_from_backup")
	if err = custody.Put(context.Background(), backupKey, auth.Credential{AccessToken: "backup-connection-token", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	if err = custody.Put(context.Background(), orphanKey, auth.Credential{AccessToken: "orphan-connection-token", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(custodyDir, custodyRecordNameForTest(backupKey))
	orphanPath := filepath.Join(custodyDir, custodyRecordNameForTest(orphanKey))
	temporaryPath := filepath.Join(custodyDir, "temporary-swap.sec")
	if err = os.Rename(backupPath, temporaryPath); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(orphanPath, backupPath); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(temporaryPath, orphanPath); err != nil {
		t.Fatal(err)
	}
	beforeTarget := inventoryTree(t, target)
	beforeParent := inventoryTree(t, parent)
	report, err := Restore(context.Background(), backupDir, target)
	if err == nil {
		t.Fatalf("restore accepted swapped custody records: %+v", report)
	}
	if !strings.Contains(err.Error(), "authenticated and decrypted") {
		t.Fatalf("swapped custody restore error: %v", err)
	}
	assertSameInventory(t, beforeTarget, inventoryTree(t, target), "target inventory")
	assertSameInventory(t, beforeParent, inventoryTree(t, parent), "parent inventory")
}

func TestApprovedRestoreRequiresReauthenticationForLegacyUnboundCustody(t *testing.T) {
	runtimeDir, connection := prepareRuntime(t)
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := Backup(context.Background(), runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "runtime")
	prepareExistingTargetState(t, target)
	custodyDir := filepath.Join(target, "custody")
	custody, err := auth.OpenFileCustody(custodyDir)
	if err != nil {
		t.Fatal(err)
	}
	if err = custody.Put(context.Background(), "bootstrap", auth.Credential{AccessToken: "bootstrap-token"}); err != nil {
		t.Fatal(err)
	}
	if err = custody.Delete(context.Background(), "bootstrap"); err != nil {
		t.Fatal(err)
	}
	key := auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch)
	legacyPath := writeLegacyV1CustodyRecordForTest(t, custodyDir, key, auth.Credential{AccessToken: "legacy-unbound-token", TokenType: "Bearer"})
	legacySHA := fileSHA(t, legacyPath)
	report, err := Restore(context.Background(), backupDir, target)
	if err != nil {
		t.Fatalf("legacy unbound custody restore did not complete with reauthentication: %v", err)
	}
	if !report.CustodyPreserved || len(report.ReauthRequired) != 1 || report.ReauthRequired[0] != connection.ConnectionID {
		t.Fatalf("legacy unbound custody restore report: %+v", report)
	}
	matched := false
	for _, item := range report.ReconciledConnections {
		if item.ConnectionID == connection.ConnectionID && item.CustodyState == auth.StateReauthRequired && item.AfterStatus == store.ConnectionReauthRequired {
			matched = true
		}
	}
	if !matched {
		t.Fatalf("legacy unbound custody was not reconciled to reauthentication: %+v", report.ReconciledConnections)
	}
	if got := fileSHA(t, legacyPath); got != legacySHA {
		t.Fatal("legacy unbound custody record bytes changed during restore")
	}
	if _, err = custody.Get(context.Background(), key); err == nil {
		t.Fatal("legacy unbound custody credential remained usable after restore")
	}
	if got := custody.State(context.Background(), key); got != auth.StateReauthRequired {
		t.Fatalf("legacy unbound custody state after restore=%s, want %s", got, auth.StateReauthRequired)
	}
}

// A preserved credential a refresh stored before its identity was verified
// keeps its grant, and its connection keeps its status, as it does when a live
// identity check cannot complete: restore leaves an active connection active
// with the identity-pending reason, its pending provider question stays
// pending, and renewal verifies the credential.
func TestApprovedRestoreKeepsAnActiveConnectionWithAnUnverifiedCredentialActive(t *testing.T) {
	runtimeDir, connection := prepareRuntime(t)
	source, err := store.Open(filepath.Join(runtimeDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	question, created, err := source.RaiseProviderQuestion(context.Background(), store.ProviderQuestionInput{ConnectionID: connection.ConnectionID, ProviderRequestID: "request-restore", ProviderRequestVersion: 1, ProviderAction: "provider.confirm", Target: []byte(`{}`), Choices: []string{"allow", "decline"}, PriorCompletedStepReceipts: []byte(`[]`)}, connection.CreatedAt+1)
	if closeErr := source.Close(); err != nil || closeErr != nil || !created || question.State != "pending" {
		t.Fatalf("raise a pending provider question: %+v created=%v %v %v", question, created, err, closeErr)
	}
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err = Backup(context.Background(), runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "runtime")
	prepareExistingTargetState(t, target)
	custody, err := auth.OpenFileCustody(filepath.Join(target, "custody"))
	if err != nil {
		t.Fatal(err)
	}
	key := auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch)
	if err = custody.PutState(context.Background(), key, auth.Credential{AccessToken: "unverified-access-token", RefreshToken: "rotated-refresh-token", TokenType: "Bearer"}, auth.StateUnverified); err != nil {
		t.Fatal(err)
	}
	report, err := Restore(context.Background(), backupDir, target)
	if err != nil {
		t.Fatal(err)
	}
	if !report.CustodyPreserved || len(report.ReauthRequired) != 0 {
		t.Fatalf("unverified custody restore report: %+v", report)
	}
	matched := false
	for _, item := range report.ReconciledConnections {
		if item.ConnectionID == connection.ConnectionID && item.CustodyState == auth.StateUnverified && item.BeforeStatus == store.ConnectionActive && item.AfterStatus == store.ConnectionActive {
			matched = true
		}
	}
	if !matched {
		t.Fatalf("the active connection with unverified custody did not stay active: %+v", report.ReconciledConnections)
	}
	restored, err := store.Open(filepath.Join(target, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	reconciled, err := restored.InspectConnection(context.Background(), connection.ConnectionID)
	if err != nil {
		_ = restored.Close()
		t.Fatal(err)
	}
	pending, err := restored.InspectProviderQuestion(context.Background(), question.QuestionID)
	_ = restored.Close()
	if err != nil {
		t.Fatal(err)
	}
	if reconciled.Status != store.ConnectionActive || reconciled.HealthState != auth.StateUnverified || reconciled.HealthReason != auth.IdentityUnverifiedReason {
		t.Fatalf("restored connection %s, health %s (%q); want it active with the identity-pending reason", reconciled.Status, reconciled.HealthState, reconciled.HealthReason)
	}
	if pending.State != "pending" {
		t.Fatalf("restore moved the pending provider question to %s", pending.State)
	}
	if got := custody.State(context.Background(), key); got != auth.StateUnverified {
		t.Fatalf("unverified custody state after restore=%s, want %s", got, auth.StateUnverified)
	}
}

func TestApprovedRestoreCleanEmptyCustodyRequiresReauthentication(t *testing.T) {
	runtimeDir, connection := prepareRuntime(t)
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := Backup(context.Background(), runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	prepareExistingTargetState(t, target)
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
	mutated := false
	var probeErr error
	restorePayloadCopyProbeForTest = func() {
		if mutated {
			return
		}
		mutated = true
		file, err := os.OpenFile(artifact, os.O_RDWR, 0600)
		if err == nil {
			_, err = file.WriteAt([]byte("X"), 0)
			if closeErr := file.Close(); err == nil {
				err = closeErr
			}
		}
		probeErr = err
	}
	defer func() { restorePayloadCopyProbeForTest = nil }()
	stage := filepath.Join(t.TempDir(), "stage")
	copyErr := restorePayloadFiles(validated, stage)
	if !mutated {
		t.Fatal("payload copy probe did not run")
	}
	if probeErr != nil {
		t.Fatal(probeErr)
	}
	if copyErr == nil || !strings.Contains(copyErr.Error(), "approved checksum") {
		t.Fatalf("post-validation tamper staging error: %v", copyErr)
	}
}

func TestApprovedRestoreRejectsConcurrentCustodyMutationOnStagedCopy(t *testing.T) {
	runtimeDir, connection := prepareRuntime(t)
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := Backup(context.Background(), runtimeDir, backupDir); err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	target := filepath.Join(parent, "runtime")
	prepareExistingTargetState(t, target)
	custody, err := auth.OpenFileCustody(filepath.Join(target, "custody"))
	if err != nil {
		t.Fatal(err)
	}
	if err = custody.Put(context.Background(), auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch), auth.Credential{AccessToken: "valid-before-concurrent-mutation", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	records, err := filepath.Glob(filepath.Join(target, "custody", "*.sec"))
	if err != nil || len(records) != 1 {
		t.Fatalf("custody record fixture: %+v %v", records, err)
	}
	recordPath := records[0]
	beforeTarget := inventoryTree(t, target)
	beforeParent := inventoryTree(t, parent)
	mutated := false
	restoreCustodyCopyProbeForTest = func() {
		if mutated {
			return
		}
		mutated = true
		if err := os.WriteFile(recordPath, []byte("corrupt ciphertext"), 0600); err != nil {
			t.Errorf("mutate custody record in probe: %v", err)
		}
	}
	defer func() { restoreCustodyCopyProbeForTest = nil }()
	if _, err = Restore(context.Background(), backupDir, target); err == nil || !strings.Contains(err.Error(), "staged credential custody validation") {
		t.Fatalf("concurrent staged custody mutation error: %v", err)
	}
	if !mutated {
		t.Fatal("custody copy probe did not run")
	}
	recordRelative := filepath.Join("custody", filepath.Base(recordPath))
	afterTarget := inventoryTree(t, target)
	if afterTarget[recordRelative] == beforeTarget[recordRelative] {
		t.Fatal("probe mutation did not change the source custody record")
	}
	delete(beforeTarget, recordRelative)
	delete(afterTarget, recordRelative)
	assertSameInventory(t, beforeTarget, afterTarget, "target inventory outside the probe-mutated record")
	parentRecordRelative := filepath.Join("runtime", recordRelative)
	afterParent := inventoryTree(t, parent)
	if afterParent[parentRecordRelative] == beforeParent[parentRecordRelative] {
		t.Fatal("probe mutation did not change the parent inventory record")
	}
	delete(beforeParent, parentRecordRelative)
	delete(afterParent, parentRecordRelative)
	if _, present := afterParent[".runtime.runtime.lock"]; !present {
		t.Fatal("legitimately acquired runtime transition lock is missing after restore")
	}
	delete(afterParent, ".runtime.runtime.lock")
	assertSameInventory(t, beforeParent, afterParent, "parent inventory outside the probe-mutated record and legitimate transition lock")
	body, err := os.ReadFile(recordPath)
	if err != nil || string(body) != "corrupt ciphertext" {
		t.Fatalf("restore rewrote the probe-mutated custody record: %q %v", body, err)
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

func TestApprovedRestoreRejectsIncompleteVersionTenSettlementSchemaBeforeMutation(t *testing.T) {
	backupDir := validRepairBackup(t)
	parent := t.TempDir()
	target := filepath.Join(parent, "runtime")
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(target, "state.sqlite")
	current, err := store.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if err = current.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"settlement_operation", "settlement_remote_key", "settlement_receipt_json", "settlement_receipt_ref", "settlement_error"} {
		if _, err = db.Exec(`ALTER TABLE provider_questions DROP COLUMN ` + column); err != nil {
			db.Close()
			t.Fatalf("drop provider_questions.%s: %v", column, err)
		}
	}
	if _, err = db.Exec(`ALTER TABLE routine_steps DROP COLUMN settlement_question_id`); err != nil {
		db.Close()
		t.Fatalf("drop routine_steps.settlement_question_id: %v", err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	beforeSHA := fileSHA(t, databasePath)
	beforeTarget := inventoryTree(t, target)
	if _, err = Restore(context.Background(), backupDir, target); err == nil || !strings.Contains(err.Error(), "missing migration column") {
		t.Fatalf("incomplete v10 target restore error: %v", err)
	}
	if got := fileSHA(t, databasePath); got != beforeSHA {
		t.Fatalf("incomplete v10 target bytes changed during rejected restore: %s != %s", got, beforeSHA)
	}
	assertSameInventory(t, beforeTarget, inventoryTree(t, target), "target inventory")
}
