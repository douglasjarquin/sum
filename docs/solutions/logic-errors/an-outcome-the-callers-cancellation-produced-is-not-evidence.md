---
title: An outcome the caller's own cancellation produced is not evidence to record
date: 2026-12-21
category: logic-errors
module: sum-connections
problem_type: logic_error
component: authentication
symptoms:
  - "A hosted MCP refresh cancelled by a timeout, disconnect, or shutdown left a healthy connection unavailable"
  - "Only replacing or removing the connection recovered it, because start, resume, and refresh all refuse unavailable"
  - "The same write invalidated the connection's pending provider questions and marked its pending intents uncertain"
root_cause: concurrency
resolution_type: code_fix
severity: medium
tags: [context, cancellation, withoutcancel, oauth, refresh, settlement, custody]
---

# An outcome the caller's own cancellation produced is not evidence to record

## Problem

The OAuth refresh in `apps/sum/internal/connections/auth/oauth.go` routes every state change through one guarded settlement.
That settlement ran under `context.WithoutCancel`, so a rotated refresh token is still stored when the caller gives up after the token request: the previous refresh token is already spent.
The refresh also settles outcomes of checks that run before any request, such as an unreadable custody record or a custody state that is not ready.
A cancelled context produces exactly those outcomes: the file custody's `Get` returns `ctx.Err()` first, and its `State` reports unavailable for a cancelled context.
So a request timeout, the renewal loop's timeout, a client disconnect, or host shutdown landing between reading the connection and checking custody was recorded as a custody failure, with `unavailable` persisted and its side effects applied.

## Root cause

A cancellation-independent context answers "should this write finish once it starts?", not "is this outcome worth writing?".
Applied to every outcome, it turned the caller's own cancellation into durable evidence about the external system.
The reasoning that justified it, a spent refresh token, holds only once a request was actually sent.

## Solution

The refresh records whether it has sent the token request.
Before that point, if its context has ended, it records nothing and returns the unchanged credential state with the cancellation as the cause; a context check immediately before the request does the same.
A settlement that begins still finishes under `WithoutCancel`, so a sent request's outcome is recorded and a half-applied settlement cannot leave custody and status disagreeing.
A real custody failure with a live context still settles `unavailable`.

`TestRefreshEndedBeforeItsTokenRequestRecordsNothing` ends the context at three points (before the custody read, after it, and before the token request) through four endings shaped like the host's: a cancelled request, the host's refresh timeout, the renewal loop's timeout, and shutdown.
It asserts that no token request is sent, that the connection and the custody record are unchanged, and that the next refresh renews.
It failed in all twelve cases before the fix.
`TestRefreshRecordsARealCustodyFailure` and `TestRefreshRecordsTheOutcomeOfASentRequestAfterItsContextEnds` pin what is still recorded.
The tests fire timeouts on demand with a test context whose deadline passes when called, then wait for the derived context to report done, so nothing sleeps.

## Prevention

When code records an outcome under `context.WithoutCancel`, check every path into that write for an outcome the cancellation itself could have caused, and drop those before the write begins.
This is the complement of [binding check and control to the same external identity](../architecture-patterns/bind-check-and-control-to-the-same-external-identity.md), which keeps cleanup alive through cancellation: cancellation must neither erase an obligation nor manufacture a fact.
