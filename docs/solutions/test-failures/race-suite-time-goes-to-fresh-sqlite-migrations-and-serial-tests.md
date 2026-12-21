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
  - "Parallel package runs under heavy load failed with SQLITE_BUSY in fixture writes and a missed two-second wait"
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
- After the speedup, whole-package runs under heavy artificial load failed in three tests to which this branch had added `t.Parallel()`: fixture writes returned `database is locked (5) (SQLITE_BUSY)`, and a routine restart test missed its two-second wait.

## What Didn't Work

- Looking for `time.Sleep` found almost nothing; the time was not in visible sleeps.
- Cutting the slowest test's real launches to a handful, all before its bulk state, dropped coverage the count had bought.
  The old test never reached the limit it was named for, but its later requests ran real launches and real nonstart cleanup at three-digit task and intent IDs.
  A first redesign ran its 18 real requests before the bulk accumulation and only required some sourced starts, and review showed it passed when nonstart cleanup skipped intent IDs of 100 and above.
- Raising a 30 millisecond test deadline to 2 seconds made a load-sensitive test pass, but it raised a timeout, and the test still passed when the guarded read ignored the caller's deadline.
- A fake context that reported one fixed deadline but canceled on a clock started at the read let a host pass that forwarded the caller's deadline while canceling on an independent timer.
- Timing a whole launch against a range from the injected bound to the production default still passed when the host substituted one second for the injected bound.
- Exact outcome counts per planned request position still passed when an unrelated error rejected a request before its spawn, because that request sat where an injected failure was planned.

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
The test now builds the containment context the way the host does and requires its deadline to lie between clock readings taken just before and just after the call, each plus the injected 250 milliseconds.
Those two readings bracket the deadline exactly, so load cannot fail the check, and a helper that substitutes any other bound, one second or the 10 second default, fails it at once.
The test keeps a one-sided check that the launch lasted at least the injected bound, but that check alone cannot show that containment waited.
Setup inside the measured interval can cover the bound, and a host that skipped containment passed it under load and with a 300 millisecond stall before the launch.
So the test also requires the returned error to hold a read on the core.
The failed readback becomes a plain error, so that read can only come from containment.
It checks the operation rather than `Timeout()`, because the read can end on the deadline or on a closed connection, and it shows that containment was attempted, not how long it waited.
The real containment context is not reachable from a test without a production seam, and the bracket reads the helper rather than that context.
A change that bypassed the shared bound at all three containment call sites, or only at the outer containment call, would still pass.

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
It checks each request by what happened to it rather than by its planned position.
Exactly one spawn reached the launcher and consumed any injected failure, the task holds the matching started or definitive nonstart record, and a nonstart fails with its own injected error.
The request's own handoff file existed at the spawn and survives only a sourced start.
Every late request must run above the largest bulk task and intent IDs, computed from the bulk records rather than assumed.
Between the phases, 505 handoffs go through the same store and host steps a launch takes around the HC spawn, and the second phase's last sourced start writes the 513th handoff file.
A calibration backup in a separate runtime proves the limit is still exactly 512, so a changed limit fails the test instead of silently leaving it below the boundary.
The test takes about 23 seconds under `-race`, down from about 110.
It catches every backup, cleanup, and rejection mutation used in both reviews.
These include the four the old test missed, the high-ID cleanup break the first redesign missed, and an unrelated rejection before the spawn that exact outcome counts alone accepted.

This proof has limits.
The bulk records skip the socket request, the checkout and scope checks, the HC spawn, readback, containment, and deferred cleanup.
They exercise long IDs in storage, handoff paths, backup, and restore, but not in those launch steps.
With 20 real socket launches, the test no longer runs hundreds of real launches on one runtime, so it cannot expose descriptor exhaustion or files leaked only after many real launches.
Neither the old test nor the new one notices a restore that skips rebasing artifact paths onto the new runtime.

Running in parallel exposed one tight wall-clock assumption: a 30 millisecond caller deadline had to cover race-instrumented task inspection before the read it guarded, and under load it expired first.
Do not give such a deadline more time, and do not fake a context whose reported deadline and cancellation disagree.
Prove the two properties separately with real contexts so that no test waits on the deadline at all.
One test gives the caller a real deadline and a read that returns at once, and asserts that List and the read received exactly that deadline.
Another blocks the read until its context is done, publishes that context, and cancels the caller with a distinct cause once the read signals that it is waiting.
The cause alone does not prove what released the read.
A context that keeps the caller's chain for value lookups but takes `Done` and `Err` from its own timer still reports the caller's cause once that timer fires, because `context.Cause` finds the already canceled parent through `Value`.
So the test requires the read's own context to be done the moment the caller's cancel returns.
It then joins reconcile and asserts the read's error and cause, the returned error, the claimed writer, and the shared List and Get deadline of a later recovery.
A host that forwards the caller's deadline but ends the read on its own clock, through a separate context or only through a detached `Done`, fails.
That check pins the synchronous cancellation propagation the standard library's context chain performs today.
The general `Context` interface allows `Done` to close later, so a production change that puts a custom context in that chain must revisit this test.
The 30 millisecond value is gone because nothing waits for a deadline any more, so it was not raised.
The caller deadline is now 4 seconds, and it never elapses in a passing run.
It must stay below the read's 5 second bound so that it is the deadline the read should receive, and it only has to outlast the setup before the read.

On the same 14-core machine at a load average of about 4 to 5, with the optional Rust helpers built so the real resolver and judge tests also run, the package went from 493 seconds to 81 seconds.
Five iterations with `-count=5` now finish in about 400 seconds, inside the default 600 second timeout.

### Heavy load exposed fixed windows and unconfigured fixture connections

Twelve busy loops on the same 14 CPUs, at one-minute load averages of 32 to 58, failed 5 of 8 whole-package runs.
A routine restart test failed in 4 of them, and a fixture write failed with `SQLITE_BUSY` in 2.
The fixtures' raw database opens and the restart test's two-second poll predated parallelization, but this branch added `t.Parallel()` to all three tests that failed.
The same 22 affected tests passed every one of 15 loaded iterations on the base, where they run one at a time, and on the candidate when only they were selected.
The failures appeared only in the full parallel runs sampled, with dozens of disposable hosts competing for starved CPUs.
That comparison changes scheduling and seeding together, so it cannot say which one stretched the timing, and it does not prove the serial tests could never fail.

A served host keeps writing on its own.
Its routine loop runs a scheduler tick on each signal from the routine service and on a one-second ticker.
Ticks run one at a time, so a slow tick delays the next one.
A tick that lists its due routines then opens a write transaction for `RevalidateProviderQuestions`, whose `UPDATE` takes SQLite's write lock even when no row matches.
`store.Open` gives the host's connection a 5 second busy timeout, but the fixtures opened `state.sqlite` with a bare `sql.Open`, whose busy timeout is zero.
Such a handle fails as soon as one of its writes meets a tick's transaction, and starved CPUs hold those transactions open long enough for the two to meet.
Fixtures that change a served runtime's rows now open it through `openRuntimeDatabaseForTest`, which applies the store's busy timeout and foreign keys, so they wait for the lock exactly as the host's own connection does.
No database path, seed copy, or WAL file is shared between tests; each test creates its own runtime directory, and the seed is copied in as bytes.

The restart test settled a provider question and then polled the run's state for two seconds.
The resume takes the settlement's notification, a scheduler tick, a worker start, and a provider round trip, and under load that chain took longer than the window.
The test now waits for the one event only the resumed worker can produce: the fake provider accepting the approval-gated write.
That write happens while the worker waits for the provider's reply, so the routine service's existing `Wait` then returns only after that worker has recorded the run's outcome, and the test asserts the same final state as before.
Nothing bounds this wait, because the host promises the resume but not how soon it happens.
A run that never resumes holds the test until go test's deadline, which names it as the test still running; the old window reported that failure sooner, but it also failed correct runs.

## Why This Works

Migration is deterministic for an empty database, so copying its migrated bytes produces the same schema as migrating again, and only the file's creation path differs.
The race detector multiplies the cost of SQLite's transpiled C, so per-fixture database setup dominated a suite whose assertions were cheap.
Parallel tests overlap independent fixture work, while Go's ordering keeps every environment-mutating serial test off the parallel phase.

## Prevention

- Profile a typical slow test, not only the slowest one; repeated setup hides in the tail.
- Call `t.Parallel()` in new host tests that touch no process-global state, and prefer an existing per-host setter over `t.Setenv` when one exists.
- Do not add a new process-global hook that parallel tests would read while a test changes it; Go only forbids that for the environment.
- Do not make a test parallel if it needs a closed listener, port, or lock to be released everywhere at once; release paths that unlink or explicitly unlock are safe.
- When a test only needs a deadline to expire, set the existing timeout field instead of waiting out a production default, and assert the injected value where it becomes a deadline, for example by bracketing that deadline between two clock readings, rather than timing the wait.
- When a test must prove that an operation honors its caller's deadline, assert the deadline the operation received, and separately assert that the caller's cancellation ended it, identified by its cause and by the operation's own context being done when the cancel returns; do not raise the deadline or fake a context whose deadline and cancellation disagree.
- When a test is named after a limit, assert that its state actually crosses that limit, and calibrate against the real limit rather than a copied constant.
- Build bulk state for a scale test through the cheapest real API that applies the production validation.
  Keep full end-to-end runs both before and after the bulk state, cover each outcome in each group, and assert exact outcome counts.
  Check each request by what actually happened to it, such as whether it reached the spawn and consumed its injected failure, rather than by its planned position.
- Before cutting a scale test, list what its late iterations reach that its early ones do not, such as larger IDs, fuller directories, and cleanup at scale.
- Remember that `-count=N` runs N full iterations inside one binary under one default timeout, so a single 100 second test caps how many iterations can fit.
- Never fix a slow suite by raising `-timeout`, adding retries, or skipping tests in the default run.
- Open a served runtime's database in a fixture only with the store's pragmas; a bare `sql.Open` has no busy timeout and fails against the host's own background writer.
- Wait for the event the code under test produces, such as a fake provider's accepted call followed by the service's existing `Wait`, instead of polling state inside a fixed window.
- Verify a parallel suite under heavy artificial load as well as on an idle machine; a failure that appears only with the whole package running points at a fixed window or a shared lock rather than at the test's own logic.

## Related Issues

- `docs/solutions/database-issues/checkpoint-sqlite-wal-before-handoff.md` explains why the seed is checked for a leftover WAL sidecar before its bytes are copied.
- A real host launch still costs about 120 to 140 milliseconds without `-race`, mostly from several `git rev-parse` subprocesses per launch and a scan that canonicalizes every earlier unresolved writer's path; that is a production follow-up, not a test fix.
