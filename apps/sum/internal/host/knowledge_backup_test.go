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

func TestWorkerKnowledgeHandoffsSurviveBackupLimitsAtScale(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("scale regression")
	}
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
	root := t.TempDir()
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
	const successfulTarget = 513
	const failureEvery = 9
	successful := 0
	failed := 0
	knowledgeableSuccessful := 0
	for i := 1; successful < successfulTarget; i++ {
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
		// Task creation is test setup, not the behavior under test: the store
		// boundary keeps the scale run focused on real host launches.
		createdTask, err := h.store.CreateTask(ctx, "work", "scale-task-"+suffix, "Scale knowledge "+suffix, "on-request", 1000+int64(i))
		if err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
		if _, err = h.store.StartTaskGuarded(ctx, "work", createdTask.ID, 1001+int64(i), store.TaskMutationGuard{RequestID: "scale-start-" + suffix, ExpectedRevision: createdTask.Revision}); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
		started := protocol.Response{Task: &store.WorkTask{ID: createdTask.ID}}
		launched, launchErr := protocol.Call(ctx, socket, protocol.Request{Command: "launch-worker", Space: "work", TaskID: started.Task.ID, Profile: "pin", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: cwd})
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
	if failed == 0 {
		t.Fatal("the scale run included no failed launches")
	}
	t.Logf("launches: %d successful, %d failed", successful, failed)
	// Exactly one immutable handoff artifact per started worker survives.
	// Injected definitive nonstarts never crossed HC, so their ephemeral
	// files are gone even though their immutable SQLite rows honestly remain.
	if count := countFilesUnder(t, filepath.Join(dir, "knowledge-handoffs")); count != knowledgeableSuccessful {
		t.Fatalf("knowledge handoff files=%d, want exactly %d (one per started knowledgeable worker, none for nonstarts or sourceless launches)", count, knowledgeableSuccessful)
	}
	if knowledgeableSuccessful < successful/2 || successful-knowledgeableSuccessful == 0 {
		t.Fatalf("scale run did not mix sourced and sourceless launches: %d of %d", knowledgeableSuccessful, successful)
	}
	// The backup-counted artifacts tree carries only the real user artifact.
	if count := countFilesUnder(t, filepath.Join(dir, "artifacts")); count != 1 {
		t.Fatalf("artifacts tree files=%d, want exactly 1 real user artifact", count)
	}
	backupDir := filepath.Join(t.TempDir(), "backup")
	report, err := backup.Backup(ctx, dir, backupDir)
	if err != nil {
		t.Fatalf("backup with %d accumulated knowledge handoffs: %v", successful, err)
	}
	if report.ArtifactCount != 1 {
		t.Fatalf("backup artifact count=%d, want exactly 1: handoffs must not enter the backup budget", report.ArtifactCount)
	}
	if count := countFilesUnder(t, filepath.Join(backupDir, "payload", "artifacts")); count != 1 {
		t.Fatalf("backup payload artifacts=%d, want exactly 1", count)
	}
	target := filepath.Join(t.TempDir(), "restored")
	if _, err = backup.Restore(ctx, backupDir, target); err != nil {
		t.Fatalf("restore after %d launches: %v", successful+failed, err)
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
	if delivered != knowledgeableSuccessful {
		t.Fatalf("restored delivered rows=%d, want %d: immutable snapshots were not preserved forever", delivered, knowledgeableSuccessful)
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
	if inPlaceDelivered != knowledgeableSuccessful {
		t.Fatalf("in-place restored delivered rows=%d, want %d", inPlaceDelivered, knowledgeableSuccessful)
	}
}
