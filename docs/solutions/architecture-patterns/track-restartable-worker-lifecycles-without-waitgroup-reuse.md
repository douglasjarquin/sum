---
title: Restartable worker lifecycles must not reuse sync.WaitGroup across overlapping wait generations
date: 2026-12-18
last_updated: 2026-12-19
category: architecture-patterns
module: sum-routines
problem_type: logic_error
component: service_layer
symptoms:
  - "TestRealJudgeEventScreeningThroughHost panicked with sync: WaitGroup is reused before previous Wait has returned"
  - "The panic moved between subtests and appeared only under particular scheduler interleavings"
  - "A single-processor sweep could still hit the race when a worker completion notified the scheduler before Wait returned"
  - "TestAttachWorkerReadbackTimeoutAndCloseCancellation raced Host.Close under -race on Linux and printed sum: routine scheduler: sql: database is closed"
root_cause: concurrency
resolution_type: code_fix
severity: high
tags: [waitgroup, concurrency, worker-lifecycle, routines, shutdown, scheduler, admission]
---

# Restartable worker lifecycles must not reuse sync.WaitGroup across overlapping wait generations

## Problem

The routines service used one `sync.WaitGroup` as the lifetime quorum for successive generations of run and event-poll workers.
When a worker finished, it called `Done` and then notified the scheduler.
The scheduler could start a replacement worker before the goroutine blocked in `Wait` had actually returned, violating Go's reuse contract and panicking inside `Wait`.

## Symptoms

- `TestRealJudgeEventScreeningThroughHost` panicked with `sync: WaitGroup is reused before previous Wait has returned`.
- On Linux, an unmodified `origin/main` stress run with `-count=20` completed five iterations and then panicked on the sixth.
- A macOS `-cpu=1` full-suite run hit the same panic in a different subtest, so constraining parallelism did not remove the notification interleaving.

## What Didn't Work

- The per-run and per-routine active maps prevented duplicate overlapping units for the same identity, but they did not protect the service-wide completion quorum across worker generations.
- Serializing only the test's manual tick and wait calls did not help, because worker completion independently notified the routine scheduler, and that scheduler could start the next unit.
- Serializing every `Add` with every `Wait` behind another mutex is not a safe minimal repair either: a finishing run can admit follow-up work before its own completion defer runs, so blocking that admission behind an in-progress wait can deadlock the worker the wait is counting.

## Solution

The pending repair replaces the reusable wait group with lifecycle state owned by the service mutex.
Each start path increments `activeWorkers` while holding that mutex.
Each worker removes its identity from its dedup map and then decrements the same count through `finishWorker`.
`Wait` blocks on a `sync.Cond` until the count reaches zero.

```go
func (s *Service) Wait() {
	s.mu.Lock()
	for s.activeWorkers != 0 {
		s.idle.Wait()
	}
	s.mu.Unlock()
}

func (s *Service) finishWorker() {
	s.mu.Lock()
	s.activeWorkers--
	if s.activeWorkers == 0 {
		s.idle.Broadcast()
	}
	s.mu.Unlock()
	s.Notify()
}
```

The stress reproducer then passed 50 consecutive Linux iterations of `TestRealJudgeEventScreeningThroughHost`, and 10 consecutive Linux iterations under `-race` emitted neither the panic nor a race warning.

## Why This Works

`sync.WaitGroup` permits a positive `Add` while the counter is nonzero, but once reuse reaches zero, the next positive `Add` must happen after every prior `Wait` has returned.
A completion-triggered scheduler cannot know or control that return boundary, so a raw wait group is the wrong primitive for a continuously restartable worker lifecycle.
The mutex-owned count has no forbidden reuse window: registration, completion, and waiting are ordered through one lock, and a new worker simply raises the count before an older waiter can mistake the service for idle.
The dedup maps still answer whether the same run or routine may start; the count answers whether any worker generation is active.

## Prevention

- Do not use `sync.WaitGroup` directly for long-lived or restartable worker supervision when completion can trigger new work while another goroutine is waiting.
- Use a mutex/condition lifecycle counter, or structure supervision so no new unit can be added until every prior waiter has returned.
- When reviewing shutdown and quiescence logic, trace notification-driven restarts as well as direct call sites; the violating `Add` may occur in a scheduler woken by completion rather than in the code that originally started the worker.
- Stress lifecycle repairs with repeated multi-core and `-race` runs, and include at least one constrained-processor run because notification ordering is not the same as ordinary parallelism.

## Registration must also be ordered with shutdown

A second failure in the same family sat in the host rather than the routines service.
`Serve` started the routine scheduler loop through a `sync.Once` that called `h.worker.Add(1)` without looking at `Close`.
`Close` sets `closing` under `h.mu`, cancels shutdown, waits for clients, then calls `h.worker.Wait()` and closes the store.
Production allows that order, because a signal can trigger `Close` before `Serve` has run.
When `Close` won, the late `Add` either raced `Wait` at zero, which the race detector reported and which sometimes panicked with the same reuse message, or started the loop after teardown so it ticked against the closed store.
On Linux under `-race` the reproducer failed in its fourth iteration; macOS passed 50 of 50 runs before the fix, so a clean local loop was not evidence.

`sync.Once` only removes duplicate starts; it does not order a start against shutdown.
The pending repair replaces it with a `routineStarted` flag guarded by `h.mu`, and `startRoutineService` refuses to register once `closing` is set, which is the same gate client admission uses.
Either the registration happens before `Close` takes the lock, so `Close` joins the loop before closing the store, or the loop never starts.
Making the loop prefer cancellation over a pending tick was considered and not needed: once every loop is joined before store teardown, a tick that wins the select only sees a canceled context against an open store.

The test that exposed it waited for an absolute `terminal.get` count that launch and the first attach had already reached, so it called `Close` before `Serve` had registered anything.
It now waits for a count above a snapshot taken just before each call.
`TestCloseBeforeServeStartsNoRoutineScheduler` guards the product ordering, and failed every run with the closed-database diagnostic when the `closing` check was removed.

- Register every background loop or worker counted by a shutdown wait under the same lock and `closing` check that `Close` flips, never from an unordered lazy start.
- `ConfigureBackend` still assigns `h.workerCancel` and calls `h.worker.Add(1)` without `h.mu` or the `closing` check, so it is safe only when configuration returns before anything can call `Close`.
  Production meets that by configuring before `Serve` and before installing the signal handler, and the other tests that call it also configure before `Serve`.
  `TestRoutineEngineSynthesisUsesConfiguredBackendWithoutTools` configures after `startTestHost` has launched `Serve`, and stays safe only because nothing connects to the socket before configuration returns and its deferred `Close` runs afterward.
- In tests that wait for a side effect, compare against a count captured just before the triggering call, not against an absolute threshold that earlier setup may already satisfy.

## Related Issues

- `docs/solutions/architecture-patterns/compare-and-settle-identity-scoped-lifecycle-transitions.md` covers the adjacent requirement that lifecycle mutations be settled under the identity they claim to affect.
