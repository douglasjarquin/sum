// Package backup implements validated, custody-safe runtime snapshots and restores.
package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/buildinfo"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/redact"
	"github.com/douglasjarquin/sum/apps/sum/internal/runlock"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	sqlite "modernc.org/sqlite"
)

const (
	ManifestSchema   = "sum-backup-v1"
	maxArtifactSize  = 64 * 1024 * 1024
	maxArtifactTotal = 256 * 1024 * 1024
	maxArtifactCount = 512
)

type Artifact struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Mode   string `json:"mode"`
}

type AppMetadata struct {
	Version         string `json:"version"`
	Commit          string `json:"commit"`
	SchemaVersion   int64  `json:"schema_version"`
	ProtocolVersion int    `json:"protocol_version"`
}

type Manifest struct {
	RuntimeArtifactRoot       string      `json:"runtime_artifact_root"`
	RuntimeArtifactHost       string      `json:"runtime_artifact_host"`
	Schema                    string      `json:"schema"`
	Timestamp                 string      `json:"timestamp"`
	App                       AppMetadata `json:"app"`
	CredentialCustodyIncluded bool        `json:"credential_custody_included"`
	EngineAuthIncluded        bool        `json:"engine_auth_included"`
	ReauthenticationRequired  []string    `json:"reauthentication_required"`
	ArtifactNotice            string      `json:"artifact_notice"`
	DatabaseSHA256            string      `json:"database_sha256"`
	Snapshot                  store.Info  `json:"snapshot"`
	Artifacts                 []Artifact  `json:"artifacts"`
}

type BackupReport struct {
	Schema        string    `json:"schema"`
	CreatedAt     time.Time `json:"created_at"`
	BackupDir     string    `json:"backup_dir"`
	DatabaseSHA   string    `json:"database_sha256"`
	ArtifactCount int       `json:"artifact_count"`
	Manifest      Manifest  `json:"manifest"`
}

type RestoreReport struct {
	Schema                string             `json:"schema"`
	RestoredAt            time.Time          `json:"restored_at"`
	BackupDir             string             `json:"backup_dir"`
	RuntimeDir            string             `json:"runtime_dir"`
	BackupDatabaseSHA256  string             `json:"backup_database_sha256"`
	DatabaseSHA256        string             `json:"database_sha256"`
	ArtifactCount         int                `json:"artifact_count"`
	ArtifactPathRebases   int64              `json:"artifact_path_rebases"`
	ReconciledConnections []ConnectionReport `json:"reconciled_connections"`
	ReauthRequired        []string           `json:"reauth_required"`
	CustodyPreserved      bool               `json:"custody_preserved"`
	PostRestore           store.Info         `json:"post_restore"`
	CleanupWarning        string             `json:"cleanup_warning,omitempty"`
}

type ConnectionReport struct {
	ConnectionID string `json:"connection_id"`
	AccountEpoch string `json:"account_epoch"`
	BeforeStatus string `json:"before_status"`
	AfterStatus  string `json:"after_status"`
	CustodyState string `json:"custody_state"`
}

func safeRelative(path string) (string, error) {
	if path == "" || strings.ContainsAny(path, "\x00\r\n") || strings.Contains(path, "\\") {
		return "", errors.New("artifact path is empty or not portable")
	}
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(path)))
	if clean == "." || clean == "" || strings.HasPrefix(clean, "/") || clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") {
		return "", errors.New("artifact path escapes the backup root")
	}
	return clean, nil
}

func sha256File(path string) (string, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hash.Sum(nil)), size, nil
}

func writeOwnerFile(path string, body []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err = file.Write(body); err != nil {
		file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	return os.Chmod(path, 0600)
}

func copyRegularFile(source, destination string, consistent bool) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("backup artifact is not a regular file")
	}
	if err = os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
		return err
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if consistent {
		after, statErr := os.Lstat(source)
		if statErr != nil {
			return statErr
		}
		if after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
			return errors.New("backup artifact changed while it was being copied")
		}
	}
	return os.Chmod(destination, 0600)
}

type backupCreator interface {
	NewBackup(dstURI string) (*sqlite.Backup, error)
}

func snapshotSQLite(ctx context.Context, source, destination string) error {
	if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
		return err
	}
	sourceURL := url.URL{Scheme: "file", Path: source}
	db, err := sql.Open("sqlite", sourceURL.String())
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	destinationURL := url.URL{Scheme: "file", Path: destination}
	return conn.Raw(func(raw any) error {
		creator, ok := raw.(backupCreator)
		if !ok {
			return errors.New("sqlite driver does not expose online backup")
		}
		backup, err := creator.NewBackup(destinationURL.String())
		if err != nil {
			return err
		}
		for {
			more, stepErr := backup.Step(64)
			if stepErr != nil {
				_ = backup.Finish()
				return stepErr
			}
			if !more {
				break
			}
			select {
			case <-ctx.Done():
				_ = backup.Finish()
				return ctx.Err()
			default:
			}
		}
		if err = backup.Finish(); err != nil {
			return err
		}
		return os.Chmod(destination, 0600)
	})
}

func artifactRootRuntime(runtimeDir string) string {
	return filepath.Join(runtimeDir, "artifacts")
}

func splitAbsolutePath(path string) (string, []string) {
	volume := filepath.VolumeName(path)
	rest := strings.TrimPrefix(path, volume)
	root := volume
	separator := string(os.PathSeparator)
	if strings.HasPrefix(rest, separator) {
		root += separator
		rest = strings.TrimPrefix(rest, separator)
	}
	rest = strings.TrimSuffix(rest, separator)
	if rest == "" {
		return root, nil
	}
	return root, strings.Split(rest, separator)
}

func joinPathPrefix(root string, components []string) string {
	if len(components) == 0 {
		return root
	}
	parts := append([]string{root}, components...)
	return filepath.Join(parts...)
}

type existingPathPrefix struct {
	depth int
	info  os.FileInfo
}

func existingPathPrefixes(root string, components []string) ([]existingPathPrefix, error) {
	prefixes := []existingPathPrefix{}
	current := root
	if info, err := os.Stat(current); err == nil {
		prefixes = append(prefixes, existingPathPrefix{info: info})
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for index := range components {
		current = joinPathPrefix(root, components[:index+1])
		info, err := os.Stat(current)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return nil, err
		}
		prefixes = append(prefixes, existingPathPrefix{depth: index + 1, info: info})
	}
	return prefixes, nil
}

func tailsOverlap(first, second []string) bool {
	if len(first) == 0 || len(second) == 0 {
		return true
	}
	limit := len(first)
	if len(second) < limit {
		limit = len(second)
	}
	for index := 0; index < limit; index++ {
		if first[index] != second[index] {
			return false
		}
	}
	return true
}

func physicallyOverlapping(first, second string) (bool, error) {
	canonicalFirst, err := runlock.CanonicalPath(first)
	if err != nil {
		return false, fmt.Errorf("canonicalize %s: %w", first, err)
	}
	canonicalSecond, err := runlock.CanonicalPath(second)
	if err != nil {
		return false, fmt.Errorf("canonicalize %s: %w", second, err)
	}
	firstRoot, firstParts := splitAbsolutePath(canonicalFirst)
	secondRoot, secondParts := splitAbsolutePath(canonicalSecond)
	firstPrefixes, err := existingPathPrefixes(firstRoot, firstParts)
	if err != nil {
		return false, fmt.Errorf("inspect existing ancestors of %s: %w", first, err)
	}
	secondPrefixes, err := existingPathPrefixes(secondRoot, secondParts)
	if err != nil {
		return false, fmt.Errorf("inspect existing ancestors of %s: %w", second, err)
	}
	for _, firstPrefix := range firstPrefixes {
		for _, secondPrefix := range secondPrefixes {
			if !os.SameFile(firstPrefix.info, secondPrefix.info) {
				continue
			}
			firstTail := firstParts[firstPrefix.depth:]
			secondTail := secondParts[secondPrefix.depth:]
			if tailsOverlap(firstTail, secondTail) {
				return true, nil
			}
		}
	}
	return false, nil
}

func sourceTimestamp(paths []string) string {
	var newest time.Time
	for _, path := range paths {
		if info, err := os.Lstat(path); err == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	if newest.IsZero() {
		newest = time.Unix(0, 0)
	}
	return newest.UTC().Format(time.RFC3339Nano)
}

func marshalManifest(manifest Manifest) ([]byte, error) {
	body, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

func redactedSnapshot(snapshot store.Info) store.Info {
	body, err := json.Marshal(snapshot)
	if err != nil {
		return store.Info{Exists: snapshot.Exists, UserVersion: snapshot.UserVersion, SupportedVersion: snapshot.SupportedVersion, Integrity: snapshot.Integrity}
	}
	var decoded any
	if err = json.Unmarshal(body, &decoded); err != nil {
		return store.Info{Exists: snapshot.Exists, UserVersion: snapshot.UserVersion, SupportedVersion: snapshot.SupportedVersion, Integrity: snapshot.Integrity}
	}
	redacted, err := json.Marshal(redact.Value(decoded))
	if err != nil {
		return store.Info{Exists: snapshot.Exists, UserVersion: snapshot.UserVersion, SupportedVersion: snapshot.SupportedVersion, Integrity: snapshot.Integrity}
	}
	var out store.Info
	if err = json.Unmarshal(redacted, &out); err != nil {
		return store.Info{Exists: snapshot.Exists, UserVersion: snapshot.UserVersion, SupportedVersion: snapshot.SupportedVersion, Integrity: snapshot.Integrity}
	}
	return out
}

// Backup writes an owner-only backup directory. Provider OAuth custody and the
// engine auth.json are deliberately not exported into the portable artifact set.
func Backup(ctx context.Context, runtimeDir, destination string) (BackupReport, error) {
	report := BackupReport{Schema: "sum-backup-report-v1", CreatedAt: time.Now().UTC(), BackupDir: destination}
	if runtimeDir == "" || destination == "" || strings.ContainsAny(runtimeDir+destination, "\x00") {
		return report, errors.New("backup requires explicit runtime and destination directories")
	}
	absRuntime, err := filepath.Abs(runtimeDir)
	if err != nil {
		return report, err
	}
	runtimeDir = absRuntime
	absDestination, err := filepath.Abs(destination)
	if err != nil {
		return report, err
	}
	destination = absDestination
	report.BackupDir = destination
	overlap, err := physicallyOverlapping(absDestination, runtimeDir)
	if err != nil {
		return report, err
	}
	if overlap {
		return report, errors.New("backup destination must be physically outside the source runtime directory")
	}
	runtimeInfo, err := os.Lstat(runtimeDir)
	if err != nil {
		return report, fmt.Errorf("backup source runtime is unavailable: %w", err)
	}
	if !runtimeInfo.IsDir() {
		return report, errors.New("backup source runtime is not a directory")
	}
	sourceDB := filepath.Join(runtimeDir, "state.sqlite")
	dbInfo, err := os.Lstat(sourceDB)
	if err != nil {
		return report, fmt.Errorf("backup source database is unavailable: %w", err)
	}
	if !dbInfo.Mode().IsRegular() {
		return report, errors.New("backup source database is not a regular file")
	}
	if _, err = os.Lstat(destination); err == nil {
		return report, errors.New("backup destination already exists; choose an empty or new directory")
	} else if !errors.Is(err, os.ErrNotExist) {
		return report, err
	}
	if err = os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
		return report, err
	}
	stage, err := os.MkdirTemp(filepath.Dir(destination), ".sum-backup-")
	if err != nil {
		return report, err
	}
	defer os.RemoveAll(stage)
	if err = os.Chmod(stage, 0700); err != nil {
		return report, err
	}
	payload := filepath.Join(stage, "payload")
	stagedDB := filepath.Join(payload, "state.sqlite")
	if err = snapshotSQLite(ctx, sourceDB, stagedDB); err != nil {
		return report, fmt.Errorf("consistent SQLite online backup failed: %w", err)
	}
	if err = os.Chmod(payload, 0700); err != nil {
		return report, err
	}
	snapshot, err := inspectDatabaseCopy(ctx, stagedDB)
	if err != nil {
		return report, fmt.Errorf("backup snapshot validation failed: %w", err)
	}
	if !snapshot.Exists || snapshot.UserVersion == 0 || snapshot.Integrity != "ok" {
		return report, errors.New("backup snapshot is not a valid integral sum database")
	}
	// Custody is not exported, so the manifest reports each connection's
	// health as the source custody supported it when the backup was taken.
	reportSnapshotHealth(ctx, filepath.Join(runtimeDir, "custody"), &snapshot)
	dbSHA, dbSize, err := sha256File(stagedDB)
	if err != nil {
		return report, err
	}
	artifacts := []Artifact{{Path: "payload/state.sqlite", SHA256: dbSHA, Size: dbSize, Mode: "0600"}}
	sourcePaths := []string{sourceDB}
	if _, err = os.Lstat(sourceDB + "-wal"); err == nil {
		sourcePaths = append(sourcePaths, sourceDB+"-wal")
	}
	artifactRoot := artifactRootRuntime(runtimeDir)
	var total int64
	if rootInfo, rootErr := os.Lstat(artifactRoot); rootErr == nil {
		if !rootInfo.IsDir() {
			return report, errors.New("runtime artifacts path is not a directory")
		}
		count := 0
		walkErr := filepath.WalkDir(artifactRoot, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if path == artifactRoot {
				return nil
			}
			relative, relErr := filepath.Rel(artifactRoot, path)
			if relErr != nil {
				return relErr
			}
			clean, cleanErr := safeRelative(filepath.ToSlash(relative))
			if cleanErr != nil {
				return fmt.Errorf("unsafe runtime artifact %s: %w", relative, cleanErr)
			}
			if entry.IsDir() {
				return nil
			}
			if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
				return fmt.Errorf("runtime artifact %s is a symlink or non-regular file and cannot be archived safely", clean)
			}
			if credentialLikeArtifact(clean) {
				return fmt.Errorf("runtime artifact %s looks like credential material and is not exported", clean)
			}
			count++
			if count > maxArtifactCount {
				return fmt.Errorf("runtime artifact count exceeds the %d file safety limit", maxArtifactCount)
			}
			info, infoErr := entry.Info()
			if infoErr != nil {
				return infoErr
			}
			if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Nlink != 1 {
				return fmt.Errorf("runtime artifact %s is hard-linked and cannot be archived safely", clean)
			}
			if info.Size() > maxArtifactSize {
				return fmt.Errorf("runtime artifact %s exceeds the %d byte safety limit", clean, maxArtifactSize)
			}
			total += info.Size()
			if total > maxArtifactTotal {
				return fmt.Errorf("runtime artifacts exceed the %d byte aggregate safety limit", maxArtifactTotal)
			}
			staged := filepath.Join(payload, "artifacts", filepath.FromSlash(clean))
			if err = copyRegularFile(path, staged, true); err != nil {
				return fmt.Errorf("copy runtime artifact %s: %w", clean, err)
			}
			sha, size, shaErr := sha256File(staged)
			if shaErr != nil {
				return shaErr
			}
			artifacts = append(artifacts, Artifact{Path: filepath.ToSlash(filepath.Join("payload", "artifacts", clean)), SHA256: sha, Size: size, Mode: "0600"})
			sourcePaths = append(sourcePaths, path)
			return nil
		})
		if walkErr != nil {
			return report, walkErr
		}
	} else if !errors.Is(rootErr, os.ErrNotExist) {
		return report, rootErr
	}
	payloadArtifacts := artifacts[1:]
	sort.Slice(payloadArtifacts, func(i, j int) bool { return payloadArtifacts[i].Path < payloadArtifacts[j].Path })
	snapshot.Path = ""
	snapshot = redactedSnapshot(snapshot)
	runtimeArtifactHost, hostErr := os.Hostname()
	if hostErr != nil || runtimeArtifactHost == "" {
		return report, errors.New("backup cannot record the source artifact host")
	}
	manifest := Manifest{
		RuntimeArtifactRoot:       artifactRoot,
		RuntimeArtifactHost:       runtimeArtifactHost,
		Schema:                    ManifestSchema,
		Timestamp:                 sourceTimestamp(sourcePaths),
		App:                       AppMetadata{Version: buildinfo.Version, Commit: buildinfo.Commit, SchemaVersion: store.SchemaVersion, ProtocolVersion: protocol.Version},
		CredentialCustodyIncluded: false,
		EngineAuthIncluded:        false,
		ReauthenticationRequired:  []string{"provider OAuth connections when restoring without the original host custody store", "structured engine login because auth.json is never exported"},
		ArtifactNotice:            "provider credential custody, custody keys, engine auth.json, live sockets, locks, external project files, and worker worktrees are intentionally excluded; host-local runtime artifact paths are rebound to the restore runtime root",
		DatabaseSHA256:            dbSHA,
		Snapshot:                  snapshot,
		Artifacts:                 artifacts,
	}
	manifestBody, err := marshalManifest(manifest)
	if err != nil {
		return report, err
	}
	if err = writeOwnerFile(filepath.Join(stage, "manifest.json"), manifestBody); err != nil {
		return report, err
	}
	manifestSHA, _, err := sha256File(filepath.Join(stage, "manifest.json"))
	if err != nil {
		return report, err
	}
	var sums strings.Builder
	for _, artifact := range artifacts {
		fmt.Fprintf(&sums, "%s  %s\n", artifact.SHA256, artifact.Path)
	}
	fmt.Fprintf(&sums, "%s  manifest.json\n", manifestSHA)
	if err = writeOwnerFile(filepath.Join(stage, "SHA256SUMS"), []byte(sums.String())); err != nil {
		return report, err
	}
	if err = os.Rename(stage, destination); err != nil {
		return report, err
	}
	report.DatabaseSHA = dbSHA
	report.ArtifactCount = len(artifacts) - 1
	report.Manifest = manifest
	return report, nil
}
