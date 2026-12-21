---
title: A SQLite driver's cancellation interrupt can outlive the call that armed it
date: 2026-12-21
category: database-issues
module: sum-app
problem_type: database_issue
component: database
symptoms:
  - "WARNING: DATA RACE between modernc.org/sqlite (*conn).Close at conn.go:679 and interruptOnDone.func1 at sqlite.go:97 during Host.Close"
  - "A store call with an uncancelled context failed with \"interrupted (9)\" right after a cancelled call on the same connection"
root_cause: concurrency
resolution_type: dependency_update
severity: high
tags: [sqlite, modernc, context-cancellation, shutdown, data-race, dependency-upgrade]
---

# A SQLite driver's cancellation interrupt can outlive the call that armed it

## Problem

`modernc.org/sqlite` v1.41.0 arms a goroutine for every statement or transaction call that carries a cancellable context.
When the context is cancelled, that goroutine checks a shared done counter and then calls `interrupt(c.db)`.
The check and the interrupt were not synchronized with the call's own completion, so the goroutine could pass its check, lose the CPU, and interrupt after the call had already returned.
Sum's store uses one connection (`SetMaxOpenConns(1)`), so a late interrupt lands on whatever statement runs next on that connection, or races the connection's `Close`.
Host shutdown follows exactly that sequence: it cancels the startup recovery and credential renewal work, joins those workers, runs `MarkInterrupted`, and closes the store.
Joining Sum's own workers does not join the driver's goroutine.

## Symptoms

- Under heavy CPU load the host `-race` suite reported a race between `(*conn).Close` writing `c.db` and `interruptOnDone.func1` reading it, from `store.ListSettlementDrives` reached through `settlementRecoveryLoop` during a quick `Host.Close`.
- The same defect also comes from the credential renewal worker's `BeginTx`; all three driver arming sites (`stmt.exec`, `stmt.query`, `tx.exec`) are affected.
- On the store, a cancelled `ListSettlementDrives` followed by `MarkInterrupted` with an uncancelled context failed with `interrupted (9)` in about 1.5% of 1000-iteration runs under load.
- On the host, that would make shutdown report an error and leave attempts unmarked; any cancelled client call could likewise abort another caller's statement.

## What Didn't Work

- Treating the reported test as the cause: the race lives in production shutdown and in every cancellable call, not in the test that happened to observe it.
- Looking for a Sum-side join: no Sum code can wait for the driver's internal goroutine, and only the driver's `interrupt` and `Close` take the connection mutex.
- Reproducing by timing alone at low load: tens of thousands of iterations found nothing, because the window is a few instructions wide and needs the OS to deschedule that goroutine.
- Rejected workarounds: passing `context.WithoutCancel` to queries would remove cancellation everywhere; reordering shutdown would cover one call site while leaving every cancelled client call able to abort another caller's statement.

## Solution

Upgrade `modernc.org/sqlite` from v1.41.0 to v1.42.2, the first release with the upstream fix for [cznic/sqlite#241](https://gitlab.com/cznic/sqlite/-/issues/241).
The whole source difference between the two releases is `interruptOnDone` in `sqlite.go`; the transitive requirements and license files are unchanged.

```go
go func() {
	select {
	case <-ctx.Done():
		donemu.Lock()
		if atomic.CompareAndSwapInt32(done, 0, 1) {
			c.interrupt(c.db)
		}
		donemu.Unlock()
	case <-donech:
	}
}()

return func() {
	donemu.Lock()
	atomic.StoreInt32(done, 1)
	donemu.Unlock()
	close(donech)
}
```

`internal/store/cancel_interrupt_test.go` repeats the shutdown sequence: a cancelled recovery query, then `MarkInterrupted` with an uncancelled context, then `Close`.

## Why This Works

The stop function that every armed call defers now takes the same mutex the goroutine holds across its check and its interrupt.
Either the call finishes first and the goroutine's compare-and-swap fails, or the interrupt completes before the call can return.
That makes the goroutine's read of `c.db` happen before the call returns, before Sum's worker join, and before `Close`, so no interrupt is left behind for a later statement.

## Prevention

- Treat a driver's per-call goroutines as work that outlives your own worker joins, and read the driver's cancellation path when shutdown or single-connection behavior depends on it.
- When a race only appears under load, reproduce it deterministically by injecting a delay into a scratch copy of the dependency, selected with `go test -modfile` and a `replace` directive, so the worktree stays unchanged.
- Keep the store regression test; it catches a returning defect only under CPU load and `-race`, so run it with a high `-count` when changing the driver.
- Before upgrading the driver again, check that `interruptOnDone` still synchronizes its stop function with the interrupt.

## Related Issues

- [cznic/sqlite#241](https://gitlab.com/cznic/sqlite/-/issues/241), fixed by upstream commit `f8f5a75` in v1.42.2.
- [Track restartable worker lifecycles without WaitGroup reuse](../architecture-patterns/track-restartable-worker-lifecycles-without-waitgroup-reuse.md) covers the host-owned joins that this defect bypassed.
