---
title: Compare-and-settle identity-scoped lifecycle transitions
date: 2026-12-14
category: architecture-patterns
module: sum-host
problem_type: security_issue
component: service_layer
symptoms:
  - "A provider write interrupted by account replacement could be overwritten from uncertain back to confirmed"
  - "A replaced connection identity could be reactivated by an OAuth completion belonging to the prior epoch"
  - "A late credential write could survive replacement cleanup as orphaned secret material"
  - "A same-epoch pause or transient OAuth activation failure could delete the live epoch credential"
  - "A revocation after dispatch could make read-only reconciliation impossible when the write grant was re-evaluated as current authority"
root_cause: concurrency
resolution_type: code_fix
severity: high
tags: [compare-and-settle, concurrency, identity-epoch, uncertain-write, oauth, reconciliation, action-intent, lifecycle]
---

# Compare-and-settle identity-scoped lifecycle transitions

## Problem

Issue #433 review round 1 found that connection lifecycle state was being rechecked and then written in separate steps.
An ordinary action-completion update accepted both `pending` and `uncertain` rows, so a mid-flight identity replacement could mark a write uncertain and the provider response could then erase that evidence by confirming the same row.
OAuth completion and refresh had the same shape: token-endpoint I/O, an identity re-inspection, a custody write, and then an unconditional status activation.
Replacement could land between those steps, leaving the replacement epoch active without its own credential or leaving an old-epoch credential behind after cleanup.
Review round 2 found that treating every failed activation as a stale epoch had the opposite failure mode for a same-epoch pause or transient store error: the overwrite could destroy the live credential that the connection still needed.

## Symptoms

- A blocked Notion write replaced mid-flight finished as `confirmed` even though replacement had recorded an uncertain outcome.
- OAuth activation matched only connection status, so the `reauth_required` replacement epoch satisfied the same predicate as the old epoch.
- Reconciliation treated the write grant as current authority rather than as provenance recorded when the write was authorized.
- Pausing a connection during OAuth completion or refresh could delete the existing epoch credential even though the connection remained on that epoch.
- Global dispatch serialization either blocked unrelated connections or still failed to make lifecycle mutation and external dispatch atomic.

## What Didn't Work

- Rechecking connection identity before separate custody and status writes did not close the time-of-check/time-of-use gap.
- Letting ordinary completion write `uncertain` rows made uncertainty a temporary overwriteable hint rather than durable evidence.
- Using one gateway-wide mutex prevented unrelated providers from proceeding while preserving no atomicity with store lifecycle mutations.
- Re-evaluating the mutating grant during reconciliation confused authority needed to perform reconciliation with the historical authority under which the write was dispatched.

## Solution

The Issue #433 Slice C1 repair separates ordinary execution completion from reconciliation.
Ordinary completion is a compare-and-settle update over the exact action call, connection, account epoch, and `pending` state:

```sql
UPDATE action_intents
SET state=?, receipt_json=?, error_text=?, updated_at=?, confirmed_at=?
WHERE action_call_id=?
  AND connection_id=?
  AND account_epoch=?
  AND state='pending'
```

A zero-row update returns the preserved row with an explicit superseded outcome.
Only the reconciliation path may transition an exact-identity `uncertain` row to `confirmed` or `failed`.
The intent records its authorizing grant as provenance, so later revocation or expiry does not block read-only provider readback.

OAuth activation uses the same pattern in one conditional transition.
The custody write and activation are serialized per connection with replacement and removal, while activation itself requires the exact connection and account epoch:

```sql
UPDATE connections
SET status='active', health_state='ready', health_reason=?, checked_at=?, updated_at=?
WHERE connection_id=?
  AND account_epoch=?
  AND status IN ('active','expired','reauth_required','unavailable')
```

Before the custody write, the serialized critical section rejects paused, locked, or otherwise non-activatable states without touching custody.
An `unavailable` connection is activatable: its custody could not be read, and a completed authorization replaces that credential.
If activation fails because the epoch changed or the connection was removed, the just-written stale credential is deleted.
If activation fails while the connection remains on the same epoch, the prior credential for that exact epoch is restored; when no prior credential existed, the unactivated new credential is removed.
A paused or locked connection, or a transient activation failure, therefore cannot destroy the live credential for the current epoch.
Regression coverage includes a blocked provider write racing replacement, grant revocation before reconciliation, replacement during token exchange and refresh, pause during OAuth completion and refresh, transient activation failure, and restart-after-dispatch reconciliation.

## Why This Works

The durable compare-and-settle predicate carries the same identity and state assumptions that the code validated before external I/O.
A lifecycle mutation that commits first changes those facts, so the late transition affects zero rows instead of rewriting newer evidence.
Moving uncertain settlement into a separate transition makes uncertainty a durable state with a single explicit resolution owner.
Recording authorization provenance preserves the facts needed for safe readback without treating a revoked mutation grant as continuing permission.

## Prevention

- Never let an ordinary completion path overwrite a state whose whole purpose is to preserve interrupted external-effect evidence.
- Make lifecycle transitions conditional on the exact identity epoch and prior state in the same durable update; do not rely on a prior readback.
- If credentials or other non-transactional artifacts must be written beside the transition, serialize that critical section with replacement and cleanup.
  Delete the artifact only when the failed transition is stale or removed; when the current epoch survives, restore the prior artifact instead of destroying live state.
- Keep authority-to-mutate separate from authority-to-inspect; store the original grant provenance when reconciliation is read-only.
- A race regression must coordinate the contender inside the external operation, not merely overlap wall-clock time.

## Related Issues

- Issue #433 Milestone C Slice C1 review rounds 1 and 2.
