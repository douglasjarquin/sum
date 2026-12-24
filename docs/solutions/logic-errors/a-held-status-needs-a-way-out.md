---
title: A held status needs a way out
date: 2026-12-23
category: logic-errors
module: sum-connections
problem_type: logic_error
component: authentication
symptoms:
  - "A connection settled unavailable when a refresh could not read its credential custody stayed unavailable after custody recovered"
  - "oauth start, resume, oauth refresh, and the renewal loop all refused it, so only replacing or removing the connection recovered it"
root_cause: logic_error
resolution_type: code_fix
severity: medium
tags: [oauth, custody, connection-status, settlement, recovery]
---

# A held status needs a way out

## Problem

A refresh in `apps/sum/internal/connections/auth/oauth.go` settles a connection `unavailable` when it cannot read the credential from custody.
`StartAuth` refused `unavailable`, `ResumeConnection` accepts only `paused`, `Refresh` and `RenewExpired` accepted only `active` and `expired`, and the activation predicates in `internal/store/connections.go` excluded it.
The guarded settlement also treated `unavailable` as a status no refresh outcome moves.
Its own comment said only "the operator or custody" moves a connection out, but neither path existed, so a single unreadable read, which a transient file error can cause, ended in `connections replace` or removal.
No README text, test, or commit message stated that this dead end was intended.

## Root cause

`unavailable` was added to the set of held statuses beside `paused` and `locked`, which protect an operator's decision and a custody fault that needs the operator.
Holding a status is only safe when something owns the exit.
For `paused` that owner is resume; for `unavailable` the intended owner, custody becoming readable again, had no code path.

## Solution

Recovery follows custody, through the same guarded settlement:

- `Refresh` accepts an `unavailable` connection.
  When it reads the credential from custody, the settlement may move the connection out of `unavailable` into the `active`, `expired`, or `reauth_required` status the outcome records, with a reason starting `credential custody recovered:`.
  A credential that is still `ready` is settled `active` without a token request.
- The renewal loop and the host's health check refresh an `unavailable` connection only when custody reports a state other than `unavailable` or `locked` (`RecoveryDue`), so a still-broken custody costs no refresh.
- `StartAuth` and activation accept `unavailable`, so the operator can always authorize again.
- A credential that reads but is still `unverified` after its identity check moves the connection to `expired`, not `active`; renewal verifies it.
  Restore leaves an `unavailable` connection with a preserved `unverified` credential held, so this path recovers it.
- An outcome that did not read the credential, or one that would record `unavailable` or `locked`, leaves the status alone.
  `paused` and `locked` stay held, and the epoch, config, and read-credential guards still apply.

Entering `unavailable` still invalidates pending provider questions and marks pending action intents uncertain.
That remains right once the status is recoverable: `expired` is recoverable and has the same side effects, and while custody is unreadable no write outcome can be confirmed.
Recovery does not restore them, and a routine run waiting on an invalidated question stays waiting until it is cancelled and started again.

`TestUnavailableConnectionRecoversWhenCustodyIsReadableAgain` drives renewal and an explicit refresh to each recovered status.
`TestUnavailableConnectionStaysUnavailableWhileCustodyIsUnreadable`, `TestUnavailableRecoveryDoesNotCrossEpochs`, `TestRecoveryDoesNotReviveALockedConnection`, and `TestOAuthStartAuthorizesAnUnavailableConnection` pin the limits, and `TestConnectionHealthRecoversAnUnavailableConnection` drives the host's health check.

## Prevention

When a status is added to a set that guards refuse to move, name the event that moves it out and make sure that path exists and is tested.
A comment that names an owner for the exit is a claim to check, not a description of the code.
