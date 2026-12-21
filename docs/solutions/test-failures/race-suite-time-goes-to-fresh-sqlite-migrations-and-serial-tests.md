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
- Cutting the slowest test's launch count looked like dropping coverage, because its time went to real production launch work.
  Its history showed the opposite: it never reached the limit it was named for, so the count bought time without coverage.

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

Rebuild a scale test around the boundary it exists for, not around its iteration count.
`TestWorkerKnowledgeHandoffsSurviveBackupLimitsAtScale` guards a review finding that per-launch knowledge handoff files could disable backup once they passed its 512-file artifact limit.
It made 513 real launches, but only half of them carried knowledge and some failed on purpose, so it left about 257 handoff files and never crossed 512.
It now makes 18 real launches through the socket, which still cover sourced, sourceless, and failed launches.
The remaining handoffs, up to 513, go through the same store and host steps a launch takes around the HC spawn.
A calibration backup in a separate runtime proves the limit is still exactly 512, so a changed limit fails the test instead of silently leaving it below the boundary.
The test dropped from about 110 seconds to about 22 seconds under `-race`, and it now catches handoffs counted against the backup budget, an off-by-one, and an ignored limit, none of which the old run could see.

Running in parallel exposed one tight wall-clock assumption: a 30 millisecond deadline had to cover race-instrumented recovery work before the read it guarded.
Give such deadlines room for the work before the guarded point and keep the assertion unchanged.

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
- When a test only needs a deadline to expire, set the existing timeout field instead of waiting out a production default.
- When a test is named after a limit, assert that its state actually crosses that limit, and calibrate against the real limit rather than a copied constant.
- Build bulk state for a scale test through the cheapest real API that applies the production validation, and keep a few full end-to-end runs for the path itself.
- Remember that `-count=N` runs N full iterations inside one binary under one default timeout, so a single 100 second test caps how many iterations can fit.
- Never fix a slow suite by raising `-timeout`, adding retries, or skipping tests in the default run.

## Related Issues

- `docs/solutions/database-issues/checkpoint-sqlite-wal-before-handoff.md` explains why the seed is checked for a leftover WAL sidecar before its bytes are copied.
- A real host launch still costs about 120 to 140 milliseconds without `-race`, mostly from several `git rev-parse` subprocesses per launch and a scan that canonicalizes every earlier unresolved writer's path; that is a production follow-up, not a test fix.
