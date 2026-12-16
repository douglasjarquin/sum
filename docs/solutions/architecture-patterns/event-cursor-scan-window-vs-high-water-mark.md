---
title: Event polling cursors must separate scan continuity from event identity
date: 2026-12-16
category: architecture-patterns
module: sum-routines
problem_type: logic_error
component: service_layer
symptoms:
  - "A re-attempted workflow run whose id equaled the high-water cursor was never detected as a new event"
  - "Continuous retained history was falsely reported as a continuity gap"
  - "A lost or corrupted cursor re-baselined silently without recording the gap because the baseline path discarded itself"
  - "A late poll discarded by a lifecycle change left the routine immediately due with no scan progress recorded"
root_cause: incorrect_invariant
resolution_type: code_fix
severity: high
tags: [event-polling, cursor, dedup, continuity-gap, routines, github-ci, snapshot-verify, lifecycle]
---

# Event polling cursors must separate scan continuity from event identity

## Problem

Issue #433 Slice C3 introduced host-owned polling of the GitHub workflow-runs API for `github.ci.failure` routine triggers.
The first design stored one monotonically increasing high-water run id as the cursor and derived every guarantee from it: dedup was "run id greater than cursor", scan termination was "run id at or below cursor", and gap detection was "the cursor id missing from the retained window".
Three independent acceptance tests exposed that the single scalar cannot carry those three meanings at once.

## Symptoms

- A failed run re-attempted by its author kept the same run id with a new `run_attempt`; because the id equaled the cursor, the retry was filtered as already seen and the new failure never produced an occurrence.
- After a connection pause shorter than the retained window, the cursor run had aged out of the first page or shifted position, so the scan treated continuous history as truncated and recorded a false continuity gap.
- When the durable cursor was corrupted, the rebaseline commit was discarded by the guard that prevents a second baseline after one exists, so resync completed with no gap evidence at all.
- The dedup key was correct (`repo + run_id + run_attempt`), but the scan-position logic defeated it before dedup ever ran.

## What Didn't Work

- Treating `run_id > cursor` as the dedup test conflates scan position with event identity; identity must be the full canonical key, because GitHub reuses the run id across attempts.
- Using the cursor's presence in the retained window as the continuity test assumes scan order and retention are stable; pagination boundaries and newly pushed runs shift positions even when history is intact.
- Letting the baseline commit double as the resync commit made one transaction serve two policies with contradictory guards.

## Solution

The implementation separates the concerns into distinct durable fields.

Scan continuity is a bounded-window scan: each poll pages the runs listing until it reaches the persisted scan floor or the retention end, collecting failure events above the floor.
The scan floor is the lowest run id observed in a completed scan, not a watermark of processed events.
A continuity gap exists only when a scan ends by hitting the page limit or the floor moved forward past unobserved ids, never merely because an old cursor id is absent.

Event identity is the canonical dedup key `github.ci.failure:<owner/repo>:<run_id>:<run_attempt>`, filtered through the durable screenings table inside the commit transaction, so re-polls, retries, restarts, and overlapping windows cannot duplicate an occurrence regardless of scan position.

The baseline lifecycle is explicit: first enablement or rule resume records baseline-skipped markers for everything visible at first look, so the skip policy is auditable; resync after cursor loss is a distinct path that may re-establish the baseline but must also record the continuity gap and increment the resync count in the same transaction.

Finally, every mutation of cursor state is guarded by the pre-poll snapshot (`revision`, `routine state`, `connection`, `account epoch`, `cursor generation`) re-verified inside the commit transaction, so a late poll result that crosses any lifecycle change is discarded without advancing anything — including the recovery and rebaseline paths, not only the success path.

## Verification

- `TestEventDedupAcrossOverlappingPolls` proves re-attempts at the same run id are distinct events while exact re-polls never duplicate.
- `TestEventConnectionPauseResumeCatchUp` proves continuous retained history produces catch-up with no false gap.
- `TestEventCursorLossResyncsWithGap` proves cursor loss records the gap and resync count instead of silently re-baselining.
- `TestEventLatePollResultDiscardedAcrossRulePause` and `TestEventPollLateSnapshotDiscarded` prove in-flight results are discarded across every lifecycle dimension.

## Lesson

A polling cursor is never one number.
Scan position, event identity, baseline policy, and lifecycle validity are independent invariants; collapsing any two of them into a shared scalar produces exactly the bugs that only appear when a provider reuses identifiers or shifts its retention window.
Persist each concern in its own field and re-verify lifecycle identity inside the commit transaction rather than around it.
