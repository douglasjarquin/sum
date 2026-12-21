package host

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/backup"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	_ "modernc.org/sqlite"
)

// scaleLauncher reuses the scripted readback machinery but supports many
// sequential launches across distinct tasks with unique addresses, plus
// injected definitive nonstarts.
type scaleLauncher struct {
	scriptedLauncher
	failNext bool
	launches int
}

func (s *scaleLauncher) Launch(ctx context.Context, args []string) (store.LaunchRecord, error) {
	s.launches++
	s.scriptedLauncher.args = append([]string(nil), args...)
	if s.failNext {
		s.failNext = false
		return store.LaunchRecord{}, fmt.Errorf("hc spawn: %w", exec.ErrNotFound)
	}
	return store.LaunchRecord{Kind: "started", Address: "ts" + strconv.Itoa(s.launches), Host: "local", Workspace: cwdFromArgs(args)}, nil
}

func countFilesUnder(t *testing.T, root string) int {
	t.Helper()
	count := 0
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			count++
		}
		return nil
	}); err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	return count
}

// recordStartedKnowledgeHandoff records one started worker's knowledge
// handoff through the store and host steps a launch takes around the HC spawn:
// BeginLaunch, prepareWorkerServedSources, the dispatched boundary, and
// RecordLaunch's started delivery. It skips the spawn, readback, and checkout
// checks, which the end-to-end launches in the same test already cover.
func recordStartedKnowledgeHandoff(t *testing.T, ctx context.Context, h *Host, suffix, cwd string, now int64) {
	t.Helper()
	task, err := h.store.CreateTask(ctx, "work", "bulk-task-"+suffix, "Bulk knowledge "+suffix, "on-request", now)
	if err != nil {
		t.Fatalf("create bulk %s: %v", suffix, err)
	}
	if _, err = h.store.StartTaskGuarded(ctx, "work", task.ID, now+1, store.TaskMutationGuard{RequestID: "bulk-start-" + suffix, ExpectedRevision: task.Revision}); err != nil {
		t.Fatalf("start bulk %s: %v", suffix, err)
	}
	argv := []string{"codex", "--no-daemon"}
	intent, err := h.store.BeginLaunch(ctx, "work", task.ID, store.LaunchSpec{Profile: "pin", Harness: "codex", Argv: argv, Parentage: "no_parent", Cwd: cwd, CommandIdentity: store.CommandDigest(argv)})
	if err != nil {
		t.Fatalf("begin bulk %s: %v", suffix, err)
	}
	handoff, err := h.prepareWorkerServedSources(ctx, "work", cwd, task.ID, intent.ID)
	if err != nil {
		t.Fatalf("prepare bulk %s: %v", suffix, err)
	}
	if handoff.Path == "" {
		t.Fatalf("bulk %s inside the project wrote no knowledge handoff", suffix)
	}
	if err = h.store.MarkLaunchBoundary(ctx, intent.ID, "dispatched"); err != nil {
		t.Fatalf("dispatch bulk %s: %v", suffix, err)
	}
	if err = h.store.RecordLaunch(ctx, intent.ID, store.LaunchRecord{Kind: "started", Address: "tb" + suffix, Host: "local", Workspace: cwd}); err != nil {
		t.Fatalf("record bulk %s: %v", suffix, err)
	}
}

// requireBackupArtifactLimit proves, in a separate fresh runtime, that backup
// accepts exactly limit counted artifact files and refuses one more. It ties
// the scale test's handoff count to the real limit, so a changed limit cannot
// leave that test quietly below the boundary it exists to cross.
func requireBackupArtifactLimit(t *testing.T, ctx context.Context, limit int) {
	t.Helper()
	runtime := hostDir(t)
	h, err := Open(runtime)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	artifacts := filepath.Join(runtime, "artifacts", "calibration")
	if err = os.MkdirAll(artifacts, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(i int) {
		if err := os.WriteFile(filepath.Join(artifacts, "file-"+strconv.Itoa(i)+".txt"), []byte("x\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= limit; i++ {
		write(i)
	}
	report, err := backup.Backup(ctx, runtime, filepath.Join(t.TempDir(), "at-limit"))
	if err != nil {
		t.Fatalf("backup of exactly %d artifacts must succeed: %v", limit, err)
	}
	if report.ArtifactCount != limit {
		t.Fatalf("calibration backup counted %d artifacts, want %d", report.ArtifactCount, limit)
	}
	write(limit + 1)
	if _, err = backup.Backup(ctx, runtime, filepath.Join(t.TempDir(), "over-limit")); err == nil || !strings.Contains(err.Error(), "artifact count exceeds") {
		t.Fatalf("backup of %d artifacts must hit the artifact count limit, got %v", limit+1, err)
	}
}

// TestWorkerKnowledgeHandoffsSurviveBackupLimitsAtScale guards against
// per-launch handoff files disabling backup, a PR 454 review finding: handoff
// files once lived under the backup-counted artifacts tree, so the 513th
// knowledgeable launch would have pushed backup past its 512-file limit. The
// runtime here accumulates one handoff file more than that limit allows.
func TestWorkerKnowledgeHandoffsSurviveBackupLimitsAtScale(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("scale regression")
	}
	// The backup limit on counted artifact files; requireBackupArtifactLimit
	// below proves backup still enforces exactly this value.
	const backupArtifactLimit = 512
	const handoffTarget = backupArtifactLimit + 1
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			stopTestHost(t, h, done)
		}
	}
	defer stop()
	launcher := &scaleLauncher{scriptedLauncher: scriptedLauncher{t: t, dir: dir, listOK: true}}
	h.SetLauncher(launcher)
	h.SetScreenTiming(time.Millisecond, 300*time.Millisecond)
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	root, err := canonicalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	projectRoot := filepath.Join(root, "project")
	if err := os.MkdirAll(projectRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SaveProject(ctx, "work", "project-scale", "scale-project", projectRoot, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.EditMemory(ctx, "work", "memory-scale", "notes", "scale knowledge", "project", projectRoot, 0, "tester", "test", 1000); err != nil {
		t.Fatal(err)
	}
	// A real user artifact proves previous evidence still round-trips while
	// handoff accumulation is excluded from the artifact budget.
	evidence := filepath.Join(dir, "artifacts", "reports", "result.txt")
	if err := os.MkdirAll(filepath.Dir(evidence), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(evidence, []byte("host-local evidence\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Real launches through the socket cover the launch-to-handoff path: a
	// started worker inside the project keeps exactly one handoff file, one
	// outside it writes none, and an injected definitive nonstart, whether
	// sourced (i=9) or sourceless (i=18), leaves no file behind.
	const endToEndLaunches = 18
	const failureEvery = 9
	successful := 0
	failed := 0
	knowledgeableSuccessful := 0
	for i := 1; i <= endToEndLaunches; i++ {
		fail := i%failureEvery == 0
		launcher.failNext = fail
		// Odd iterations launch inside the project and are served knowledge;
		// even iterations launch outside it and carry no knowledge at all.
		cwd := filepath.Join(root, "w"+strconv.Itoa(i))
		knowledgeable := i%2 == 1
		if knowledgeable {
			cwd = filepath.Join(projectRoot, "w"+strconv.Itoa(i))
		}
		if err := os.MkdirAll(cwd, 0700); err != nil {
			t.Fatal(err)
		}
		suffix := strconv.Itoa(i)
		// Task creation is test setup, not the behavior under test.
		createdTask, err := h.store.CreateTask(ctx, "work", "scale-task-"+suffix, "Scale knowledge "+suffix, "on-request", 1000+int64(i))
		if err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
		if _, err = h.store.StartTaskGuarded(ctx, "work", createdTask.ID, 1001+int64(i), store.TaskMutationGuard{RequestID: "scale-start-" + suffix, ExpectedRevision: createdTask.Revision}); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
		launched, launchErr := protocol.Call(ctx, socket, protocol.Request{Command: "launch-worker", Space: "work", TaskID: createdTask.ID, Profile: "pin", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: cwd})
		if launchErr != nil {
			var rejection *protocol.Rejection
			if !errors.As(launchErr, &rejection) {
				t.Fatalf("launch transport %d: %v", i, launchErr)
			}
		}
		if fail {
			if launched.Error == "" {
				t.Fatalf("injected nonstart %d unexpectedly succeeded", i)
			}
			failed++
			continue
		}
		if launched.Error != "" || launched.Task == nil {
			t.Fatalf("launch %d: %+v", i, launched)
		}
		successful++
		if knowledgeable {
			knowledgeableSuccessful++
		}
	}
	if failed != 2 || knowledgeableSuccessful == 0 || successful-knowledgeableSuccessful == 0 {
		t.Fatalf("end-to-end launches did not mix sourced, sourceless, and failed launches: %d successful (%d sourced), %d failed", successful, knowledgeableSuccessful, failed)
	}
	if count := countFilesUnder(t, filepath.Join(dir, "knowledge-handoffs")); count != knowledgeableSuccessful {
		t.Fatalf("knowledge handoff files after real launches=%d, want exactly %d (one per started knowledgeable worker, none for nonstarts or sourceless launches)", count, knowledgeableSuccessful)
	}
	// The rest of the accumulation goes through the same handoff recording
	// steps without a full launch each, until the runtime holds one handoff
	// file more than backup would accept as counted artifacts.
	bulk := handoffTarget - knowledgeableSuccessful
	for n := 1; n <= bulk; n++ {
		cwd := filepath.Join(projectRoot, "b"+strconv.Itoa(n))
		if err := os.MkdirAll(cwd, 0700); err != nil {
			t.Fatal(err)
		}
		recordStartedKnowledgeHandoff(t, ctx, h, strconv.Itoa(n), cwd, 5000+2*int64(n))
	}
	startedHandoffs := knowledgeableSuccessful + bulk
	t.Logf("handoffs: %d from real launches (%d successful, %d failed), %d recorded directly", knowledgeableSuccessful, successful, failed, bulk)
	// Exactly one immutable handoff artifact per started knowledgeable worker
	// survives, and their number is past the backup artifact limit.
	handoffFiles := countFilesUnder(t, filepath.Join(dir, "knowledge-handoffs"))
	if handoffFiles != startedHandoffs || handoffFiles != handoffTarget {
		t.Fatalf("knowledge handoff files=%d, want exactly %d (one per started knowledgeable worker)", handoffFiles, handoffTarget)
	}
	requireBackupArtifactLimit(t, ctx, handoffFiles-1)
	// The backup-counted artifacts tree carries only the real user artifact.
	if count := countFilesUnder(t, filepath.Join(dir, "artifacts")); count != 1 {
		t.Fatalf("artifacts tree files=%d, want exactly 1 real user artifact", count)
	}
	backupDir := filepath.Join(t.TempDir(), "backup")
	report, err := backup.Backup(ctx, dir, backupDir)
	if err != nil {
		t.Fatalf("backup with %d accumulated knowledge handoffs: %v", handoffFiles, err)
	}
	if report.ArtifactCount != 1 {
		t.Fatalf("backup artifact count=%d, want exactly 1: handoffs must not enter the backup budget", report.ArtifactCount)
	}
	if count := countFilesUnder(t, filepath.Join(backupDir, "payload", "artifacts")); count != 1 {
		t.Fatalf("backup payload artifacts=%d, want exactly 1", count)
	}
	target := filepath.Join(t.TempDir(), "restored")
	if _, err = backup.Restore(ctx, backupDir, target); err != nil {
		t.Fatalf("restore after %d knowledge handoffs: %v", handoffFiles, err)
	}
	restoredArtifact, err := os.ReadFile(filepath.Join(target, "artifacts", "reports", "result.txt"))
	if err != nil || string(restoredArtifact) != "host-local evidence\n" {
		t.Fatalf("real user artifact did not round-trip: %q %v", restoredArtifact, err)
	}
	database, err := sql.Open("sqlite", filepath.Join(target, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var delivered, total, contentBytes int
	if err = database.QueryRow(`SELECT COUNT(*) FROM attempt_served_sources WHERE delivery_state='delivered'`).Scan(&delivered); err != nil {
		t.Fatal(err)
	}
	if err = database.QueryRow(`SELECT COUNT(*) FROM attempt_served_sources`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if err = database.QueryRow(`SELECT COALESCE(SUM(LENGTH(content)),0) FROM attempt_served_sources`).Scan(&contentBytes); err != nil {
		t.Fatal(err)
	}
	if contentBytes == 0 {
		t.Fatal("restored served-source snapshots lost their immutable content")
	}
	if delivered != startedHandoffs {
		t.Fatalf("restored delivered rows=%d, want %d: immutable snapshots were not preserved forever", delivered, startedHandoffs)
	}
	t.Logf("restored served-source rows: %d total, %d delivered", total, delivered)
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	// The documented operator workflow restores in place onto the stopped
	// runtime. That runtime holds the accumulated ephemeral knowledge-handoffs
	// tree, which must be a recognized runtime entry rather than blocking the
	// restore as unrecognized data.
	stop()
	inPlace, err := backup.Restore(ctx, backupDir, dir)
	if err != nil {
		t.Fatalf("in-place restore onto the handoff-accumulating runtime: %v", err)
	}
	if inPlace.ArtifactCount != 1 {
		t.Fatalf("in-place restore artifact count=%d, want 1", inPlace.ArtifactCount)
	}
	restoredInPlace, err := os.ReadFile(filepath.Join(dir, "artifacts", "reports", "result.txt"))
	if err != nil || string(restoredInPlace) != "host-local evidence\n" {
		t.Fatalf("in-place restore lost the real user artifact: %q %v", restoredInPlace, err)
	}
	inPlaceDB, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer inPlaceDB.Close()
	var inPlaceDelivered int
	if err = inPlaceDB.QueryRow(`SELECT COUNT(*) FROM attempt_served_sources WHERE delivery_state='delivered'`).Scan(&inPlaceDelivered); err != nil {
		t.Fatal(err)
	}
	if inPlaceDelivered != startedHandoffs {
		t.Fatalf("in-place restored delivered rows=%d, want %d", inPlaceDelivered, startedHandoffs)
	}
}
