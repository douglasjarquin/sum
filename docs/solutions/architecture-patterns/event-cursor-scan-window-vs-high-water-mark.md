---
title: Event polling cursors must separate scan continuity from event identity
date: 2026-12-16
last_updated: 2026-12-16
category: architecture-patterns
module: sum-routines
problem_type: logic_error
component: service_layer
symptoms:
  - "A re-attempted or late-completing workflow run pushed beyond the first page was never detected"
  - "The first catch-up after an empty baseline stopped before page two without recording a continuity gap"
  - "Continuous retained history was falsely reported as a continuity gap when the old high-water id shifted"
  - "A lost or corrupted cursor re-baselined silently without recording the gap because the baseline path discarded itself"
  - "A discarded terminal poll failure paused a routine across a connection pause or rule resume"
root_cause: incorrect_invariant
resolution_type: code_fix
severity: high
tags: [event-polling, cursor, dedup, continuity-gap, routines, github-ci, snapshot-verify, lifecycle]
---

# Event polling cursors must separate scan continuity from event identity

## Problem

Issue #433 Slice C3 introduced host-owned polling of the GitHub workflow-runs API for `github.ci.failure` routine triggers.
The first design stored one monotonically increasing high-water run id as the cursor and derived every guarantee from it: dedup was "run id greater than cursor", scan termination was "run id at or below cursor", and gap detection was "the cursor id missing from the retained window".
The next design made event identity explicit but still treated the high-water id as the pagination terminator.
Independent review showed that this still confined every ordinary catch-up to page one, because the high-water id is normally the newest run.
The same review showed that terminal provider failures wrote recovery evidence under one snapshot guard and then paused the rule in a second unguarded transaction.

## Symptoms

- A failed run re-attempted by its author kept the same run id with a new `run_attempt`; because the id equaled the cursor, the retry was filtered as already seen and the new failure never produced an occurrence.
- After more than one page of newer runs appeared, a retry or late completion of an older run stayed beyond the first page and was never examined.
- The first catch-up after an empty baseline treated cursor `"0"` as overlap before reading anything, so page two and later were truncated without a continuity gap.
- After a connection pause shorter than the retained window, the cursor run had aged out of the first page or shifted position, so the scan treated continuous history as truncated and recorded a false continuity gap.
- When the durable cursor was corrupted, the rebaseline commit was discarded by the guard that prevents a second baseline after one exists, so resync completed with no gap evidence at all.
- An in-flight terminal failure could be discarded as stale and still pause the routine after the operator paused the connection or resumed the rule.
- Distinct CI failures could be folded into an earlier pending occurrence, losing their own event keys and payloads.

## What Didn't Work

- Treating `run_id > cursor` as the dedup test conflates scan position with event identity; identity must be the full canonical key, because GitHub reuses the run id across attempts.
- Treating the high-water id's presence as the scan-completion test makes page one look complete even when the durable scan window continues on later pages.
- Forcing overlap when the cursor is `"0"` special-cases an empty baseline in exactly the wrong direction, because that case has no floor and must scan until retained history ends or the page cap is hit.
- Using the cursor's presence in the retained window as the continuity test assumes scan order and retention are stable; pagination boundaries and newly pushed runs shift positions even when history is intact.
- Splitting a terminal recovery write and fail-closed pause across two transactions leaves a lifecycle-change window that the snapshot guard cannot close after the fact.
- Coalescing occurrences only because they belong to the same routine destroys distinct event identity even though run-level execution must remain serialized.

## Solution

The implementation separates the concerns into distinct durable fields and transactions.

Scan continuity is a bounded-window scan.
Each catch-up poll pages the newest-first runs listing until it reaches the persisted scan floor, reaches a short or empty page that proves the end of provider-retained history, or hits the page cap.
The high-water cursor is never the stopping condition.

The scan floor is the lowest run id observed in the first-look bounded baseline scan.
A nonzero floor terminates a later scan when a run id at or below it appears, because the listing is newest-first and GitHub run ids increase with creation.
The floor is zero only when the baseline observed no runs.
A zero floor therefore means that the scan has no lower boundary and must continue until retention end or the page cap.
When a capped baseline cannot scan all retained history, the floor honestly marks the boundary below which pre-baseline history is unobservable.

Every scanned completed failure at or above the floor is a candidate.
Durable dedup evidence keyed by `github.ci.failure:<owner/repo>:<run_id>:<run_attempt>` decides novelty inside the commit transaction, so re-polls, retries, restarts, and overlapping windows cannot duplicate an occurrence regardless of scan position.
Each distinct admitted failure receives its own pending occurrence, event key, event JSON, and screening row.
Run-level serialization still admits only one active run at a time, and queued distinct occurrences drain in durable insertion order.
The per-poll cap bounds how many newly screened events one poll admits; unprocessed keys remain unseen in durable dedup evidence and stay eligible on a later poll.

A continuity gap is recorded when the page cap ends a scan before its required boundary, or when provider-retained history ends before a nonzero scan floor is reached.
It is never inferred from the high-water cursor id being absent or present.
A capped first-look baseline is not itself a continuity gap, because first look is intentionally bounded and the scan floor records that boundary.

The baseline lifecycle is explicit.
First enablement or rule resume records baseline-skipped markers for every completed failure visible at first look, so the skip policy is auditable.
Rule resume clears the cursor, baseline flag, scan floor, continuity evidence, and recovery evidence while incrementing the cursor generation.
Resync after cursor loss may re-establish the baseline but must also record the continuity gap and increment the resync count in the same transaction.

Every mutation of cursor state is guarded by the pre-poll snapshot (`revision`, `routine state`, `connection`, `account epoch`, `cursor generation`) re-verified inside the commit transaction.
A late poll result that crosses any lifecycle change is discarded without advancing anything.
Terminal provider recovery goes further: the typed recovery write and fail-closed pause commit in one transaction, and the pause update repeats the exact routine, connection, account-epoch, and cursor-generation predicate.
A discarded late failure therefore cannot override a connection pause, rule pause, resume, revision, or account replacement.

## Verification

- `TestEventDedupAcrossOverlappingPolls` proves re-attempts at the same run id are distinct events while exact re-polls never duplicate.
- `TestEventEmptyBaselineCatchUpScansBeyondFirstPage` proves an empty baseline does not truncate the first multi-page catch-up.
- `TestEventLateCompletionBeyondFirstPageIsDelivered` proves a late completion beyond page one is delivered when the bounded scan reaches it.
- `TestEventCatchUpPageCapRecordsContinuityGap` proves hitting the page cap before the scan floor records an honest gap.
- `TestEventConnectionPauseResumeCatchUp` proves continuous retained history produces catch-up with no false gap.
- `TestEventCursorLossResyncsWithGap` proves cursor loss records the gap and resync count instead of silently re-baselining.
- `TestEventLatePollResultDiscardedAcrossRulePause` and `TestEventPollLateSnapshotDiscarded` prove in-flight successful results are discarded across lifecycle changes.
- `TestEventConnectionPauseDuringInFlightAuthFailureDoesNotRulePause` and `TestEventRuleResumeDuringInFlightTransportExhaustionDoesNotRulePause` prove discarded terminal failures cannot override the lifecycle state chosen during the poll.
- `TestDistinctEventFailuresQueueAndDrainInOrder` proves distinct event occurrences keep their own identity and drain serially in order.

## Lesson

A polling cursor is never one number.
Scan position, event identity, occurrence identity, baseline policy, and lifecycle validity are independent invariants; collapsing any two of them into a shared scalar or ownership rule produces exactly the bugs that only appear when a provider reuses identifiers or shifts its retention window.
Persist each concern in its own field, keep distinct events distinct, and re-verify lifecycle identity inside the transaction that mutates state rather than around it.
