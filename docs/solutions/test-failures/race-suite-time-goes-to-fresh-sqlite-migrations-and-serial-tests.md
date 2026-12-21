---
title: Race-suite time goes to fresh SQLite migrations and serial tests
date: 2026-12-21
category: test-failures
module: sum-app
problem_type: test_failure
component: testing_framework
symptoms:
  - "go test -race ./internal/host/... took about 430 seconds against Go's 600 second package timeout"
  - "A loaded machine hit the 600 second timeout and the rerun passed"
  - "Hundreds of host tests each took about a second while asserting almost nothing time-dependent"
root_cause: test_isolation
resolution_type: test_fix
severity: medium
tags: [go-test, race-detector, sqlite, migrations, t-parallel, timeouts, flaky-tests]
---

# Race-suite time goes to fresh SQLite migrations and serial tests

## Problem

Under the race detector, the `apps/sum/internal/host` test package took about 430 seconds on an idle machine, which left little headroom below Go's default 600 second package timeout.
On a loaded machine the package timed out and then passed on a rerun, which made it a latent flake for every change.

## Symptoms

- `go test -json -race -count=1 ./internal/host/...` showed one 113 second test and a long tail of tests that each took 0.8 to 1 second, whatever they checked.
- Table-driven tests scaled with their row count, at about 0.9 seconds per subtest.
- No host test called `t.Parallel`, so 290 tests ran one at a time on a 14-core machine.

## What Didn't Work

- Looking for `time.Sleep` found almost nothing; the time was not in visible sleeps.
- Cutting the slowest test's real launches to a handful, all before its bulk state, dropped coverage the count had bought.
  The old test never reached the limit it was named for, but its later requests ran real launches and real nonstart cleanup at three-digit task and intent IDs.
  A first redesign ran its 18 real requests before the bulk accumulation and only required some sourced starts, and review showed it passed when nonstart cleanup skipped intent IDs of 100 and above.
- Raising a 30 millisecond test deadline to 2 seconds made a load-sensitive test pass, but it raised a timeout, and the test still passed when the guarded read ignored the caller's deadline.

## Solution

Measure first and rank by elapsed time, then profile a representative tail test rather than only the slowest one.
A CPU profile of a fixture-heavy test showed `store.migrate` taking 72% of its time.
Migrating an empty SQLite database through `store.Open` costs about 0.8 seconds under `-race` and about 20 milliseconds to reopen once migrated, and every disposable host runtime created a new database.

Seed new runtime databases from one migration per test binary.
`TestMain` migrates one database through the real `store.Open`, closes it, refuses a leftover WAL sidecar, and records its bytes.
`openWithClock` writes those bytes into a database file only when it has just created that file and the unexported `newDatabaseSeedForTest` is set; production never sets it.
One serial test clears the seed and still proves the real empty-file creation and migration path, including the schema version.

Then run isolated tests in parallel.
Go runs every serial top-level test before releasing any parallel one, and panics if a test combines `t.Setenv` with `t.Parallel`.
A test may be parallel only when it and every test helper it reaches leave process-global state alone, so find those transitively instead of by eye.
Treat environment variables, the working directory, umask, package-level hooks, and any seed variable as process-global state.
Keep tests that need `HC_SOCKET`, `PATH`, XDG, or judge environment serial.
Also keep serial any test whose precondition is that a descriptor it closed is gone from every process.
Parallel tests constantly fork `git` and helper processes, and a forked child holds every open descriptor until it execs, even one marked close-on-exec.
A stale-socket test failed this way: its closed listener was still accepting in a child, so `Open` reported the socket active.

Inject existing deadlines instead of waiting them out.
One test waited out a 10 second verified-control default because its mock HC core stopped accepting, and the existing `controlTimeout` field already bounded that path.
The test now asserts that the launch took at least the injected 250 milliseconds and less than the production default, so a host that ignores the injected value fails it.
That failure still takes the full 10 seconds, because the wait it measures is the one being ignored.

Rebuild a scale test around the boundary it exists for, and keep the coverage its iteration count actually bought.
`TestWorkerKnowledgeHandoffsSurviveBackupLimitsAtScale` guards a review finding that per-launch knowledge handoff files could disable backup once they passed its 512-file artifact limit.
The old test made 577 real launch requests: 513 started workers and 64 injected definitive nonstarts.
Only about half of the started workers carried knowledge, so it left 257 handoff files and never crossed 512.
It missed handoffs counted against the backup budget, an off-by-one, an ignored limit, and a raised limit.
Its later requests still ran real launches and real nonstart cleanup at three-digit task and intent IDs, so it did catch a nonstart that kept its handoff file at those IDs.

The test now sends 20 real requests through the socket in two phases of 10.
The first phase runs before the bulk accumulation, and the second runs after it, at task and intent IDs past every bulk record.
Each phase has four sourced starts, four sourceless starts, one sourced nonstart, and one sourceless nonstart.
The test asserts those exact outcomes and the exact handoff file count after each phase and after the bulk step.
Between the phases, 505 handoffs go through the same store and host steps a launch takes around the HC spawn, and the second phase's last sourced start writes the 513th handoff file.
A calibration backup in a separate runtime proves the limit is still exactly 512, so a changed limit fails the test instead of silently leaving it below the boundary.
The test takes about 23 seconds under `-race`, down from about 110.
It catches all nine backup and cleanup mutations used in review, including the four the old test missed and the high-ID cleanup break the first redesign missed.

This proof has limits.
The bulk records skip the socket request, the checkout and scope checks, the HC spawn, readback, containment, and deferred cleanup.
They exercise long IDs in storage, handoff paths, backup, and restore, but not in those launch steps.
With 20 real socket launches, the test no longer runs hundreds of real launches on one runtime, so it cannot expose descriptor exhaustion or files leaked only after many real launches.
Neither the old test nor the new one notices a restore that skips rebasing artifact paths onto the new runtime.

Running in parallel exposed one tight wall-clock assumption: a 30 millisecond caller deadline had to cover race-instrumented task inspection before the read it guarded, and under load it expired first.
Do not give such a deadline more time.
Start its clock where the guarded operation starts instead.
The test now passes a context whose fixed 30 millisecond deadline starts counting only when the recovery read begins, and it asserts that the read saw exactly that deadline.
Setup under load can no longer spend the budget, and a read detached from the caller's deadline fails at once instead of waiting out its own 5 second bound.

On the same 14-core machine at a load average of about 4 to 5, with the optional Rust helpers built so the real resolver and judge tests also run, the package went from 493 seconds to 81 seconds.
Five iterations with `-count=5` now finish in about 400 seconds, inside the default 600 second timeout.

## Why This Works

Migration is deterministic for an empty database, so copying its migrated bytes produces the same schema as migrating again, and only the file's creation path differs.
The race detector multiplies the cost of SQLite's transpiled C, so per-fixture database setup dominated a suite whose assertions were cheap.
Parallel tests overlap independent fixture work, while Go's ordering keeps every environment-mutating serial test off the parallel phase.

## Prevention

- Profile a typical slow test, not only the slowest one; repeated setup hides in the tail.
- Call `t.Parallel()` in new host tests that touch no process-global state, and prefer an existing per-host setter over `t.Setenv` when one exists.
- Do not add a new process-global hook that parallel tests would read while a test changes it; Go only forbids that for the environment.
- Do not make a test parallel if it needs a closed listener, port, or lock to be released everywhere at once; release paths that unlink or explicitly unlock are safe.
- When a test only needs a deadline to expire, set the existing timeout field instead of waiting out a production default, and assert that the injected value bounded the wait.
- When a short deadline must bound one operation, start its clock at that operation rather than raising it, and assert the deadline the operation actually received.
- When a test is named after a limit, assert that its state actually crosses that limit, and calibrate against the real limit rather than a copied constant.
- Build bulk state for a scale test through the cheapest real API that applies the production validation.
  Keep full end-to-end runs both before and after the bulk state, cover each outcome in each group, and assert exact outcome counts.
- Before cutting a scale test, list what its late iterations reach that its early ones do not, such as larger IDs, fuller directories, and cleanup at scale.
- Remember that `-count=N` runs N full iterations inside one binary under one default timeout, so a single 100 second test caps how many iterations can fit.
- Never fix a slow suite by raising `-timeout`, adding retries, or skipping tests in the default run.

## Related Issues

- `docs/solutions/database-issues/checkpoint-sqlite-wal-before-handoff.md` explains why the seed is checked for a leftover WAL sidecar before its bytes are copied.
- A real host launch still costs about 120 to 140 milliseconds without `-race`, mostly from several `git rev-parse` subprocesses per launch and a scan that canonicalizes every earlier unresolved writer's path; that is a production follow-up, not a test fix.
