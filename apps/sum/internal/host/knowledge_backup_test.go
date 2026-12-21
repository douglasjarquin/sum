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

// scaleSpawn is what the scale launcher observed at one HC spawn.
type scaleSpawn struct {
	task         string // the sum_task label
	knowledgeRef string // the sum_knowledge label, empty for a sourceless launch
	handoff      string // that task's handoff file for knowledgeRef on disk at spawn
	injected     bool   // the spawn returned the injected definitive nonstart
}

// scaleLauncher reuses the scripted readback machinery but supports many
// sequential launches across distinct tasks with unique addresses, plus
// injected definitive nonstarts. It records every spawn it receives.
type scaleLauncher struct {
	scriptedLauncher
	runtimeDir string
	failNext   bool
	spawns     []scaleSpawn
}

func (s *scaleLauncher) Launch(ctx context.Context, args []string) (store.LaunchRecord, error) {
	s.scriptedLauncher.args = append([]string(nil), args...)
	spawn := scaleSpawn{injected: s.failNext}
	for i := 1; i < len(args); i++ {
		if args[i-1] != "--label" {
			continue
		}
		if task, ok := strings.CutPrefix(args[i], "sum_task="); ok {
			spawn.task = task
		}
		if ref, ok := strings.CutPrefix(args[i], "sum_knowledge="); ok {
			spawn.knowledgeRef = ref
		}
	}
	if spawn.knowledgeRef != "" {
		matches, err := filepath.Glob(filepath.Join(s.runtimeDir, "knowledge-handoffs", "task-"+spawn.task, "intent-*", spawn.knowledgeRef+".json"))
		if err == nil && len(matches) == 1 {
			spawn.handoff = matches[0]
		}
	}
	s.spawns = append(s.spawns, spawn)
	if s.failNext {
		s.failNext = false
		return store.LaunchRecord{}, fmt.Errorf("hc spawn: injected nonstart %d: %w", len(s.spawns), exec.ErrNotFound)
	}
	return store.LaunchRecord{Kind: "started", Address: "ts" + strconv.Itoa(len(s.spawns)), Host: "local", Workspace: cwdFromArgs(args)}, nil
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
// checks, which the end-to-end launches in the same test already cover. It
// returns the task and intent IDs it used.
func recordStartedKnowledgeHandoff(t *testing.T, ctx context.Context, h *Host, suffix, cwd string, now int64) (int64, int64) {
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
	return task.ID, intent.ID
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
	launcher := &scaleLauncher{scriptedLauncher: scriptedLauncher{t: t, dir: dir, listOK: true}, runtimeDir: h.runtimeDir}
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
	// outside it writes none, and a definitive nonstart, sourced or sourceless,
	// leaves no file behind. One phase runs at low task and intent IDs before
	// the bulk accumulation and one at high IDs after it, so real launches and
	// real nonstart cleanup also run against the accumulated runtime. Every
	// request is checked by what happened to it, not by its planned position:
	// its spawn reached the launcher, an injected nonstart was consumed by that
	// spawn, its task holds the matching launch record, and its own handoff
	// file existed at the spawn and survives only a start.
	type realOutcomes struct{ sourcedStarts, sourcelessStarts, sourcedNonstarts, sourcelessNonstarts int }
	var outcomes realOutcomes
	request := 0
	handoffs := func() int { return countFilesUnder(t, filepath.Join(dir, "knowledge-handoffs")) }
	// realPhase sends ten requests: odd positions run inside the project and
	// are served knowledge, even ones run outside it. Position 5 is a sourced
	// nonstart and position 10 a sourceless one. Every task and intent ID it
	// uses must exceed aboveTask and aboveIntent.
	const realPhaseSize = 10
	realPhase := func(aboveTask, aboveIntent int64) {
		for k := 1; k <= realPhaseSize; k++ {
			request++
			suffix := strconv.Itoa(request)
			sourced := k%2 == 1
			fail := k == 5 || k == realPhaseSize
			cwd := filepath.Join(root, "w"+suffix)
			if sourced {
				cwd = filepath.Join(projectRoot, "w"+suffix)
			}
			if err := os.MkdirAll(cwd, 0700); err != nil {
				t.Fatal(err)
			}
			// Task creation is test setup, not the behavior under test.
			createdTask, err := h.store.CreateTask(ctx, "work", "scale-task-"+suffix, "Scale knowledge "+suffix, "on-request", 1000+int64(request))
			if err != nil {
				t.Fatalf("create %d: %v", request, err)
			}
			if _, err = h.store.StartTaskGuarded(ctx, "work", createdTask.ID, 1001+int64(request), store.TaskMutationGuard{RequestID: "scale-start-" + suffix, ExpectedRevision: createdTask.Revision}); err != nil {
				t.Fatalf("start %d: %v", request, err)
			}
			spawned, filesBefore := len(launcher.spawns), handoffs()
			launcher.failNext = fail
			launched, launchErr := protocol.Call(ctx, socket, protocol.Request{Command: "launch-worker", Space: "work", TaskID: createdTask.ID, Profile: "pin", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: cwd})
			if launchErr != nil {
				var rejection *protocol.Rejection
				if !errors.As(launchErr, &rejection) {
					t.Fatalf("launch transport %d: %v", request, launchErr)
				}
			}
			if len(launcher.spawns) != spawned+1 || launcher.failNext {
				t.Fatalf("request %d did not reach exactly one HC spawn that consumed its injection: spawns %d->%d, unconsumed=%v, response=%+v", request, spawned, len(launcher.spawns), launcher.failNext, launched)
			}
			spawn := launcher.spawns[spawned]
			if spawn.injected != fail || spawn.task != strconv.FormatInt(createdTask.ID, 10) {
				t.Fatalf("request %d spawn=%+v, want task %d injected=%v", request, spawn, createdTask.ID, fail)
			}
			inspected, err := h.store.InspectTask(ctx, "work", createdTask.ID, 1)
			if err != nil || len(inspected.Intents) != 1 {
				t.Fatalf("request %d intents=%+v err=%v", request, inspected.Intents, err)
			}
			intent := inspected.Intents[0]
			if inspected.ID <= aboveTask || intent.ID <= aboveIntent {
				t.Fatalf("request %d ran at task %d intent %d, want above task %d intent %d", request, inspected.ID, intent.ID, aboveTask, aboveIntent)
			}
			if (spawn.knowledgeRef != "") != sourced {
				t.Fatalf("request %d sourced=%v but its spawn carried knowledge %q", request, sourced, spawn.knowledgeRef)
			}
			if sourced && spawn.handoff != knowledgeHandoffPath(h.runtimeDir, createdTask.ID, intent.ID, spawn.knowledgeRef) {
				t.Fatalf("request %d handoff at spawn=%q, want its own %q", request, spawn.handoff, knowledgeHandoffPath(h.runtimeDir, createdTask.ID, intent.ID, spawn.knowledgeRef))
			}
			_, statErr := os.Stat(spawn.handoff)
			filesAfter := handoffs()
			if fail {
				if want := fmt.Sprintf("injected nonstart %d", spawned+1); !strings.Contains(launched.Error, want) {
					t.Fatalf("request %d error=%q, want its injected %q", request, launched.Error, want)
				}
				if intent.State != "nonstart" || intent.Outcome != "nonstart" {
					t.Fatalf("request %d holds %s/%s, want a definitive nonstart", request, intent.State, intent.Outcome)
				}
				if filesAfter != filesBefore || (sourced && !os.IsNotExist(statErr)) {
					t.Fatalf("nonstart %d kept its handoff: files %d->%d, own file err=%v", request, filesBefore, filesAfter, statErr)
				}
				if sourced {
					outcomes.sourcedNonstarts++
				} else {
					outcomes.sourcelessNonstarts++
				}
				continue
			}
			if launched.Error != "" || launched.Task == nil || intent.State != "started" {
				t.Fatalf("launch %d: state=%s response=%+v", request, intent.State, launched)
			}
			if sourced {
				if filesAfter != filesBefore+1 || statErr != nil {
					t.Fatalf("sourced start %d: files %d->%d, own file err=%v", request, filesBefore, filesAfter, statErr)
				}
				outcomes.sourcedStarts++
			} else {
				if filesAfter != filesBefore {
					t.Fatalf("sourceless start %d wrote a handoff: files %d->%d", request, filesBefore, filesAfter)
				}
				outcomes.sourcelessStarts++
			}
		}
	}
	realPhase(0, 0)
	if want := (realOutcomes{4, 4, 1, 1}); outcomes != want {
		t.Fatalf("early real launches=%+v, want %+v", outcomes, want)
	}
	if count := handoffs(); count != outcomes.sourcedStarts {
		t.Fatalf("knowledge handoff files after early real launches=%d, want exactly %d (one per started sourced worker, none for nonstarts or sourceless launches)", count, outcomes.sourcedStarts)
	}
	// The bulk of the accumulation goes through the same handoff recording
	// steps without a full launch each. It leaves room for the late phase's
	// four sourced starts, whose last one is the handoff file past the limit.
	bulk := handoffTarget - 2*outcomes.sourcedStarts
	var maxBulkTask, maxBulkIntent int64
	for n := 1; n <= bulk; n++ {
		cwd := filepath.Join(projectRoot, "b"+strconv.Itoa(n))
		if err := os.MkdirAll(cwd, 0700); err != nil {
			t.Fatal(err)
		}
		taskID, intentID := recordStartedKnowledgeHandoff(t, ctx, h, strconv.Itoa(n), cwd, 5000+2*int64(n))
		maxBulkTask, maxBulkIntent = max(maxBulkTask, taskID), max(maxBulkIntent, intentID)
	}
	if count := handoffs(); count != outcomes.sourcedStarts+bulk {
		t.Fatalf("knowledge handoff files after bulk accumulation=%d, want exactly %d", count, outcomes.sourcedStarts+bulk)
	}
	// The late phase, nonstart cleanup included, runs at task and intent IDs
	// past every bulk record, not only at the low IDs of the early phase.
	realPhase(maxBulkTask, maxBulkIntent)
	if want := (realOutcomes{8, 8, 2, 2}); outcomes != want {
		t.Fatalf("real launches=%+v, want %+v", outcomes, want)
	}
	startedHandoffs := outcomes.sourcedStarts + bulk
	t.Logf("handoffs: %d from real launches %+v, %d recorded directly", outcomes.sourcedStarts, outcomes, bulk)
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
