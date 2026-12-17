package backup

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/buildinfo"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	"golang.org/x/sys/unix"
)

type validatedBackup struct {
	dir       string
	manifest  Manifest
	artifacts map[string]Artifact
}

func validHexSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func credentialLikeArtifact(path string) bool {
	base := filepath.Base(filepath.FromSlash(path))
	return base == "auth.json" || base == "custody.key" || strings.HasSuffix(base, ".sec")
}

func parseSHA256SUMS(body string) (map[string]string, error) {
	result := map[string]string{}
	for number, line := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		sum, artifactPath, found := strings.Cut(line, "  ")
		if !found || !validHexSHA256(sum) || artifactPath == "" {
			return nil, fmt.Errorf("SHA256SUMS line %d is malformed", number+1)
		}
		path, err := safeRelative(artifactPath)
		if err != nil {
			return nil, fmt.Errorf("SHA256SUMS line %d has an unsafe path: %w", number+1, err)
		}
		if result[path] != "" {
			return nil, fmt.Errorf("SHA256SUMS contains duplicate path %s", path)
		}
		result[path] = sum
	}
	return result, nil
}

func validateBackup(dir string) (validatedBackup, error) {
	validated := validatedBackup{dir: dir, artifacts: map[string]Artifact{}}
	info, err := os.Lstat(dir)
	if err != nil {
		return validated, fmt.Errorf("backup directory is unavailable: %w", err)
	}
	if !info.IsDir() {
		return validated, errors.New("backup source is not a directory")
	}
	manifestPath := filepath.Join(dir, "manifest.json")
	manifestInfo, err := os.Lstat(manifestPath)
	if err != nil {
		return validated, errors.New("backup manifest is missing; restore cannot validate the artifact set")
	}
	if !manifestInfo.Mode().IsRegular() {
		return validated, errors.New("backup manifest is not a regular file")
	}
	manifestBody, err := os.ReadFile(manifestPath)
	if err != nil {
		return validated, err
	}
	decoder := json.NewDecoder(strings.NewReader(string(manifestBody)))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&validated.manifest); err != nil {
		return validated, fmt.Errorf("backup manifest is not valid sum-backup JSON: %w", err)
	}
	var trailing any
	if err = decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return validated, errors.New("backup manifest contains trailing data and is not valid sum-backup JSON")
	}
	manifest := validated.manifest
	if manifest.Schema != ManifestSchema {
		return validated, fmt.Errorf("unsupported backup format %q: this binary supports %s", manifest.Schema, ManifestSchema)
	}
	if manifest.Timestamp == "" {
		return validated, errors.New("backup manifest does not record a snapshot timestamp")
	}
	if _, err = time.Parse(time.RFC3339Nano, manifest.Timestamp); err != nil {
		return validated, errors.New("backup manifest snapshot timestamp is not RFC3339 time")
	}
	if manifest.CredentialCustodyIncluded || manifest.EngineAuthIncluded {
		return validated, errors.New("backup manifest claims portable credential custody or engine auth material; refusing it by policy")
	}
	if manifest.App.SchemaVersion <= 0 || manifest.App.SchemaVersion > store.SchemaVersion {
		return validated, fmt.Errorf("backup schema version %d is unsupported: this sum binary supports at most schema version %d; upgrade sum before restoring", manifest.App.SchemaVersion, store.SchemaVersion)
	}
	if manifest.App.ProtocolVersion <= 0 || manifest.App.ProtocolVersion > protocol.Version {
		return validated, fmt.Errorf("backup protocol version %d is unsupported: this sum binary supports at most protocol version %d; upgrade sum before restoring", manifest.App.ProtocolVersion, protocol.Version)
	}
	if err = validateAppVersion(manifest.App.Version); err != nil {
		return validated, err
	}
	if strings.ContainsAny(manifest.RuntimeArtifactRoot, "\x00\r\n") || len(manifest.RuntimeArtifactRoot) > 4096 {
		return validated, errors.New("backup manifest runtime artifact root is unsafe")
	}
	if strings.ContainsAny(manifest.RuntimeArtifactHost, "\x00\r\n") || len(manifest.RuntimeArtifactHost) > 256 {
		return validated, errors.New("backup manifest runtime artifact host is unsafe")
	}
	if manifest.RuntimeArtifactRoot != "" && !filepath.IsAbs(filepath.Clean(filepath.FromSlash(manifest.RuntimeArtifactRoot))) {
		return validated, errors.New("backup manifest runtime artifact root is not absolute")
	}
	seen := map[string]bool{}
	for index, artifact := range manifest.Artifacts {
		clean, cleanErr := safeRelative(artifact.Path)
		if cleanErr != nil || clean != artifact.Path || (clean != "payload/state.sqlite" && !strings.HasPrefix(clean, "payload/artifacts/")) {
			return validated, fmt.Errorf("manifest artifact %d has an unsafe or non-artifact payload path", index+1)
		}
		if seen[clean] {
			return validated, fmt.Errorf("manifest contains duplicate artifact path %s", clean)
		}
		seen[clean] = true
		if !validHexSHA256(artifact.SHA256) || artifact.Size < 0 {
			return validated, fmt.Errorf("manifest artifact %s has an invalid checksum or size", clean)
		}
		if credentialLikeArtifact(clean) {
			return validated, fmt.Errorf("manifest artifact %s looks like portable credential material and is refused", clean)
		}
		validated.artifacts[clean] = artifact
	}
	artifactCount := 0
	var artifactTotal int64
	for path, artifact := range validated.artifacts {
		if path == "payload/state.sqlite" {
			continue
		}
		artifactCount++
		if artifact.Size > maxArtifactSize {
			return validated, fmt.Errorf("manifest artifact %s exceeds the %d byte safety limit", path, maxArtifactSize)
		}
		artifactTotal += artifact.Size
		if artifactTotal > maxArtifactTotal {
			return validated, fmt.Errorf("manifest artifacts exceed the %d byte aggregate safety limit", maxArtifactTotal)
		}
	}
	if artifactCount > maxArtifactCount {
		return validated, fmt.Errorf("manifest artifact count exceeds the %d file safety limit", maxArtifactCount)
	}
	if !seen["payload/state.sqlite"] {
		return validated, errors.New("backup manifest does not contain payload/state.sqlite")
	}
	databaseArtifact := validated.artifacts["payload/state.sqlite"]
	if !validHexSHA256(manifest.DatabaseSHA256) || manifest.DatabaseSHA256 != databaseArtifact.SHA256 {
		return validated, errors.New("backup manifest database checksum does not match the payload state database artifact")
	}
	for path := range seen {
		if strings.HasPrefix(path, "payload/artifacts/") && manifest.RuntimeArtifactRoot == "" {
			return validated, errors.New("backup manifest contains runtime artifacts but does not record their source runtime artifact root")
		}
		if strings.HasPrefix(path, "payload/artifacts/") && manifest.RuntimeArtifactHost == "" {
			return validated, errors.New("backup manifest contains runtime artifacts but does not record their source artifact host")
		}
	}
	sumsPath := filepath.Join(dir, "SHA256SUMS")
	sumsInfo, err := os.Lstat(sumsPath)
	if err != nil {
		return validated, errors.New("backup SHA256SUMS is missing; restore cannot validate the artifact set")
	}
	if !sumsInfo.Mode().IsRegular() {
		return validated, errors.New("backup SHA256SUMS is not a regular file")
	}
	sumsBody, err := os.ReadFile(sumsPath)
	if err != nil {
		return validated, errors.New("backup SHA256SUMS is unreadable; restore cannot validate the artifact set")
	}
	sums, err := parseSHA256SUMS(string(sumsBody))
	if err != nil {
		return validated, err
	}
	manifestSHA, _, err := sha256File(manifestPath)
	if err != nil {
		return validated, err
	}
	if sums["manifest.json"] != manifestSHA {
		return validated, errors.New("backup manifest checksum does not match SHA256SUMS; artifact set is corrupt or tampered")
	}
	payloadRoot := filepath.Join(dir, "payload")
	if payloadInfo, payloadErr := os.Lstat(payloadRoot); payloadErr != nil || !payloadInfo.IsDir() {
		return validated, errors.New("backup payload directory is missing")
	}
	filesOnDisk := map[string]bool{}
	walkErr := filepath.WalkDir(payloadRoot, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == payloadRoot {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		relative, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			return relErr
		}
		clean, cleanErr := safeRelative(filepath.ToSlash(relative))
		if cleanErr != nil {
			return cleanErr
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return fmt.Errorf("backup payload file %s is a symlink or non-regular file", clean)
		}
		filesOnDisk[clean] = true
		return nil
	})
	if walkErr != nil {
		return validated, walkErr
	}
	for path, artifact := range validated.artifacts {
		if !filesOnDisk[path] {
			return validated, fmt.Errorf("backup artifact %s is missing", path)
		}
		sha, size, shaErr := sha256File(filepath.Join(dir, filepath.FromSlash(path)))
		if shaErr != nil {
			return validated, shaErr
		}
		if sha != artifact.SHA256 || size != artifact.Size || sums[path] != artifact.SHA256 {
			return validated, fmt.Errorf("backup artifact %s checksum or size does not match the manifest; artifact set is corrupt or tampered", path)
		}
	}
	for path := range filesOnDisk {
		if !seen[path] {
			return validated, fmt.Errorf("backup payload contains unmanifested file %s", path)
		}
	}
	for path := range sums {
		if path != "manifest.json" && !seen[path] {
			return validated, fmt.Errorf("SHA256SUMS contains unmanifested artifact %s", path)
		}
	}
	databaseInfo, inspectErr := inspectDatabaseCopy(context.Background(), filepath.Join(dir, "payload", "state.sqlite"))
	if inspectErr != nil {
		return validated, fmt.Errorf("backup database validation failed before mutation: %w", inspectErr)
	}
	if !databaseInfo.Exists || databaseInfo.UserVersion == 0 || databaseInfo.UserVersion > store.SchemaVersion {
		return validated, fmt.Errorf("backup database schema version %d is unsupported: this sum binary supports at most schema version %d; upgrade sum before restoring", databaseInfo.UserVersion, store.SchemaVersion)
	}
	if databaseInfo.Integrity != "ok" {
		return validated, errors.New("backup database failed SQLite integrity validation before mutation")
	}
	return validated, nil
}

// inspectDatabaseCopy validates database bytes in a temporary copy so SQLite
// WAL/shared-memory side files never alter the validated backup or staged
// payload. The copy is owner-only and removed with its temporary directory.
func inspectDatabaseCopy(ctx context.Context, path string) (store.Info, error) {
	tempDir, err := os.MkdirTemp("", "sum-sqlite-inspect-")
	if err != nil {
		return store.Info{}, err
	}
	defer os.RemoveAll(tempDir)
	copyPath := filepath.Join(tempDir, "state.sqlite")
	if err = copyRegularFile(path, copyPath, false); err != nil {
		return store.Info{}, err
	}
	return store.Inspect(ctx, copyPath)
}

var semverPattern = regexp.MustCompile(`^v?([0-9]+)\.([0-9]+)\.([0-9]+)(?:[-+].*)?$`)

func parseSemver(value string) ([3]int, bool) {
	var version [3]int
	match := semverPattern.FindStringSubmatch(value)
	if match == nil {
		return version, false
	}
	for index := 1; index <= 3; index++ {
		part, err := strconv.Atoi(match[index])
		if err != nil {
			return version, false
		}
		version[index-1] = part
	}
	return version, true
}

func validateAppVersion(backupVersion string) error {
	currentVersion := currentBuildVersion()
	if backupVersion == "" {
		return errors.New("backup manifest does not record the sum app version; restore fails closed")
	}
	if backupVersion == currentVersion {
		return nil
	}
	development := func(value string) bool { return value == "dev" || value == "unknown" || value == "" }
	if development(backupVersion) {
		if development(currentVersion) {
			return nil
		}
		return fmt.Errorf("backup was produced by an unversioned sum build and cannot be restored by release version %s", currentVersion)
	}
	backupSemver, backupOK := parseSemver(backupVersion)
	if !backupOK {
		return fmt.Errorf("backup app version %q is not a supported semantic version; use the matching sum release", backupVersion)
	}
	if development(currentVersion) {
		return nil
	}
	currentSemver, currentOK := parseSemver(currentVersion)
	if !currentOK {
		return fmt.Errorf("current sum app version %q cannot establish compatibility with backup version %s", currentVersion, backupVersion)
	}
	for index := 0; index < 3; index++ {
		if backupSemver[index] > currentSemver[index] {
			return fmt.Errorf("backup was created by newer sum version %s; restore with current version %s is unsupported, upgrade sum first", backupVersion, currentVersion)
		}
		if backupSemver[index] < currentSemver[index] {
			return nil
		}
	}
	return nil
}

func currentBuildVersion() string {
	return buildinfo.Version
}

func acquireRuntimeLock(runtimeDir string) (*os.File, error) {
	info, err := os.Lstat(runtimeDir)
	if errors.Is(err, os.ErrNotExist) {
		if err = os.MkdirAll(runtimeDir, 0700); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else if !info.IsDir() {
		return nil, errors.New("restore target runtime path exists but is not a directory")
	}
	lockPath := filepath.Join(runtimeDir, "host.lock")
	fd, err := unix.Open(lockPath, unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	lock := os.NewFile(uintptr(fd), "host.lock")
	lockInfo, err := lock.Stat()
	if err != nil || !lockInfo.Mode().IsRegular() || lockInfo.Mode().Perm() != 0600 {
		lock.Close()
		return nil, errors.New("host lock must be an owner-only regular file")
	}
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		return nil, errors.New("a live host holds the runtime lock; stop it with sum host stop before restoring")
	}
	if err = os.Chmod(runtimeDir, 0700); err != nil {
		_ = unix.Flock(int(lock.Fd()), unix.LOCK_UN)
		lock.Close()
		return nil, err
	}
	return lock, nil
}

func releaseRuntimeLock(lock *os.File) {
	if lock == nil {
		return
	}
	_ = unix.Flock(int(lock.Fd()), unix.LOCK_UN)
	_ = lock.Close()
}

func validateCustodyTree(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 {
		return errors.New("existing credential custody is not an owner-only directory; repair or remove it before restoring")
	}
	records := 0
	keyExists := false
	walkErr := filepath.WalkDir(dir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == dir {
			return nil
		}
		if entry.IsDir() {
			return errors.New("existing credential custody contains an unexpected nested directory")
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return errors.New("existing credential custody contains a symlink or non-regular file")
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return infoErr
		}
		if info.Mode().Perm() != 0600 {
			return errors.New("existing credential custody contains a file that is not mode 0600")
		}
		switch entry.Name() {
		case "custody.key":
			keyExists = true
		default:
			if !strings.HasSuffix(entry.Name(), ".sec") {
				return errors.New("existing credential custody contains an unexpected non-credential file")
			}
			records++
		}
		return nil
	})
	if walkErr != nil {
		return walkErr
	}
	if records != 0 && !keyExists {
		return errors.New("existing credential custody is missing custody.key encryption material; restore fails closed instead of locking credentials")
	}
	return nil
}

func copyCustodyTree(source, destination string) (bool, error) {
	info, err := os.Lstat(source)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, errors.New("existing credential custody is not a directory")
	}
	walkErr := filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, relErr := filepath.Rel(source, path)
		if relErr != nil {
			return relErr
		}
		target := filepath.Join(destination, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		return copyRegularFile(path, target, false)
	})
	return true, walkErr
}

func custodyState(ctx context.Context, custodyDir, connectionID, accountEpoch string) string {
	info, err := os.Lstat(custodyDir)
	if err != nil || !info.IsDir() {
		return auth.StateUnavailable
	}
	custody, err := auth.OpenFileCustody(custodyDir)
	if err != nil {
		return auth.StateLocked
	}
	return custody.State(ctx, auth.CredentialKey(connectionID, accountEpoch))
}

func artifactRebases(manifest Manifest, runtimeDir string) (map[string]string, error) {
	rebases := map[string]string{}
	if manifest.RuntimeArtifactRoot == "" {
		return rebases, nil
	}
	sourceRoot := filepath.Clean(filepath.FromSlash(manifest.RuntimeArtifactRoot))
	if !filepath.IsAbs(sourceRoot) {
		return nil, errors.New("backup manifest runtime artifact root is not absolute")
	}
	targetRoot := filepath.Join(filepath.Clean(runtimeDir), "artifacts")
	for _, artifact := range manifest.Artifacts {
		if !strings.HasPrefix(artifact.Path, "payload/artifacts/") {
			continue
		}
		relative := strings.TrimPrefix(artifact.Path, "payload/artifacts/")
		clean, err := safeRelative(relative)
		if err != nil {
			return nil, err
		}
		oldPath := filepath.Join(sourceRoot, filepath.FromSlash(clean))
		newPath := filepath.Join(targetRoot, filepath.FromSlash(clean))
		if oldPath != newPath {
			rebases[oldPath] = newPath
		}
	}
	return rebases, nil
}

func reconcileStaged(ctx context.Context, databasePath, custodyDir string, rebases map[string]string, localHosts []string, now int64) ([]ConnectionReport, []string, int64, error) {
	database, err := store.Open(databasePath)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("restored database cannot be opened in staging: %w", err)
	}
	rebased, err := database.RebaseRestoredArtifactPaths(ctx, rebases, localHosts)
	if err != nil {
		database.Close()
		return nil, nil, 0, fmt.Errorf("rebase restored runtime artifact paths: %w", err)
	}
	connections, err := database.ListConnections(ctx)
	if err != nil {
		database.Close()
		return nil, nil, 0, err
	}
	reports := []ConnectionReport{}
	reauth := []string{}
	for _, connection := range connections {
		state := custodyState(ctx, custodyDir, connection.ConnectionID, connection.AccountEpoch)
		before := connection.Status
		after := before
		if connection.Status != store.ConnectionRemoved && connection.Status != store.ConnectionPaused && connection.Status != store.ConnectionLocked {
			if state == auth.StateReady {
				if connection.Status == store.ConnectionExpired || connection.Status == store.ConnectionReauthRequired {
					if err = database.ActivateConnectionForEpoch(ctx, connection.ConnectionID, connection.AccountEpoch, "matching encrypted credential custody preserved through restore", now); err != nil {
						database.Close()
						return nil, nil, 0, err
					}
					after = store.ConnectionActive
				}
			} else {
				desired := store.ConnectionReauthRequired
				if state == auth.StateExpired {
					desired = store.ConnectionExpired
				}
				if connection.Status != desired {
					updated, updateErr := database.SetConnectionStatus(ctx, connection.ConnectionID, desired, "credential custody is unavailable or non-ready after restore; reauthenticate this connection before provider writes", now)
					if updateErr != nil {
						database.Close()
						return nil, nil, 0, updateErr
					}
					after = updated.Status
				}
			}
		}
		if after == store.ConnectionReauthRequired {
			reauth = append(reauth, connection.ConnectionID)
		}
		reports = append(reports, ConnectionReport{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, BeforeStatus: before, AfterStatus: after, CustodyState: state})
	}
	if err = database.Checkpoint(); err != nil {
		database.Close()
		return nil, nil, 0, fmt.Errorf("checkpoint restored database reconciliation: %w", err)
	}
	if err = database.Close(); err != nil {
		return nil, nil, 0, err
	}
	sort.Strings(reauth)
	return reports, reauth, rebased, nil
}

func restorePayloadFiles(validated validatedBackup, stage string) error {
	paths := make([]string, 0, len(validated.artifacts))
	for path := range validated.artifacts {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		relative := strings.TrimPrefix(path, "payload/")
		clean, err := safeRelative(relative)
		if err != nil {
			return err
		}
		if err = copyRegularFile(filepath.Join(validated.dir, filepath.FromSlash(path)), filepath.Join(stage, filepath.FromSlash(clean)), false); err != nil {
			return err
		}
	}
	return nil
}

func restoreSwap(runtimeDir, stage string) (warning string, err error) {
	parent := filepath.Dir(runtimeDir)
	oldParent, err := os.MkdirTemp(parent, ".sum-restore-old-")
	if err != nil {
		return "", err
	}
	old := filepath.Join(oldParent, "runtime")
	_, statErr := os.Lstat(runtimeDir)
	hadTarget := statErr == nil
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return "", statErr
	}
	movedOld := false
	if hadTarget {
		if err = os.Rename(runtimeDir, old); err != nil {
			return "", fmt.Errorf("move existing runtime aside for rollback: %w", err)
		}
		movedOld = true
	}
	if err = os.Rename(stage, runtimeDir); err != nil {
		if movedOld {
			if rollbackErr := os.Rename(old, runtimeDir); rollbackErr != nil {
				return "", errors.Join(fmt.Errorf("install restored runtime: %w", err), fmt.Errorf("rollback failed; original runtime remains at %s: %w", old, rollbackErr))
			}
		}
		return "", fmt.Errorf("install restored runtime; original runtime was rolled back: %w", err)
	}
	if movedOld {
		if removeErr := os.RemoveAll(oldParent); removeErr != nil {
			warning = fmt.Sprintf("restored runtime is active, but the replaced copy could not be removed from %s: %v", oldParent, removeErr)
		}
	} else {
		_ = os.Remove(oldParent)
	}
	return warning, nil
}

// Restore validates the complete portable artifact set before replacing the
// target runtime. Existing encrypted custody is copied only within the target
// host runtime and is never decrypted, unlocked, or exported.
func Restore(ctx context.Context, backupDir, runtimeDir string) (RestoreReport, error) {
	report := RestoreReport{Schema: "sum-restore-report-v1", RestoredAt: time.Now().UTC(), BackupDir: backupDir, RuntimeDir: runtimeDir}
	if backupDir == "" || runtimeDir == "" || strings.ContainsAny(backupDir+runtimeDir, "\x00") {
		return report, errors.New("restore requires explicit backup and runtime directories")
	}
	absRuntime, err := filepath.Abs(runtimeDir)
	if err != nil {
		return report, err
	}
	runtimeDir = absRuntime
	report.RuntimeDir = runtimeDir
	absBackup, err := filepath.Abs(backupDir)
	if err != nil {
		return report, err
	}
	if pathWithin(absBackup, runtimeDir) || pathWithin(runtimeDir, absBackup) {
		return report, errors.New("backup and restore runtime directories must be disjoint")
	}
	validated, err := validateBackup(backupDir)
	if err != nil {
		return report, err
	}
	if err = validateCustodyTree(filepath.Join(runtimeDir, "custody")); err != nil {
		return report, err
	}
	lock, err := acquireRuntimeLock(runtimeDir)
	if err != nil {
		return report, err
	}
	defer releaseRuntimeLock(lock)
	parent := filepath.Dir(runtimeDir)
	stage, err := os.MkdirTemp(parent, ".sum-restore-new-")
	if err != nil {
		return report, err
	}
	stageOwned := true
	defer func() {
		if stageOwned {
			_ = os.RemoveAll(stage)
		}
	}()
	if err = os.Chmod(stage, 0700); err != nil {
		return report, err
	}
	if err = restorePayloadFiles(validated, stage); err != nil {
		return report, fmt.Errorf("stage validated restore payload: %w", err)
	}
	rebases, err := artifactRebases(validated.manifest, runtimeDir)
	if err != nil {
		return report, err
	}
	custodyPreserved, err := copyCustodyTree(filepath.Join(runtimeDir, "custody"), filepath.Join(stage, "custody"))
	if err != nil {
		return report, fmt.Errorf("preserve existing encrypted credential custody: %w", err)
	}
	reconciled, reauth, rebaseCount, err := reconcileStaged(ctx, filepath.Join(stage, "state.sqlite"), filepath.Join(stage, "custody"), rebases, []string{"local", "localhost", validated.manifest.RuntimeArtifactHost}, time.Now().UnixMilli())
	if err != nil {
		return report, err
	}
	post, err := inspectDatabaseCopy(ctx, filepath.Join(stage, "state.sqlite"))
	if err != nil {
		return report, fmt.Errorf("post-restore staged database validation failed: %w", err)
	}
	post.Path = ""
	restoredSHA, _, err := sha256File(filepath.Join(stage, "state.sqlite"))
	if err != nil {
		return report, err
	}
	// Create and lock the replacement runtime's lock file before the directory
	// swap. The locked inode then moves with the staged runtime, so there is no
	// post-swap window in which another host or restore can create a different
	// unlocked host.lock at the target path.
	stagedLock, err := acquireRuntimeLock(stage)
	if err != nil {
		return report, fmt.Errorf("lock staged replacement runtime: %w", err)
	}
	stagedLockHeld := true
	defer func() {
		if stagedLockHeld {
			releaseRuntimeLock(stagedLock)
		}
	}()
	warning, err := restoreSwap(runtimeDir, stage)
	if err != nil {
		return report, err
	}
	releaseRuntimeLock(stagedLock)
	stagedLockHeld = false
	stageOwned = false
	report.BackupDatabaseSHA256 = validated.manifest.DatabaseSHA256
	report.DatabaseSHA256 = restoredSHA
	report.ArtifactCount = len(validated.artifacts) - 1
	report.ArtifactPathRebases = rebaseCount
	report.ReconciledConnections = reconciled
	report.ReauthRequired = reauth
	report.CustodyPreserved = custodyPreserved
	report.PostRestore = post
	report.CleanupWarning = warning
	return report, nil
}
