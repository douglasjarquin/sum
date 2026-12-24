---
title: An outcome the caller's own cancellation produced is not evidence to record
date: 2026-12-21
category: logic-errors
module: sum-connections
problem_type: logic_error
component: authentication
symptoms:
  - "A hosted MCP refresh cancelled by a timeout, disconnect, or shutdown left a healthy connection unavailable"
  - "A refresh cancelled while its transport was still dialing recorded expired, though no byte of the token request left the host"
  - "Only replacing or removing the connection recovered it, because start, resume, and refresh all refuse unavailable"
  - "The same write invalidated the connection's pending provider questions and marked its pending intents uncertain"
root_cause: concurrency
resolution_type: code_fix
severity: medium
tags: [context, cancellation, withoutcancel, oauth, refresh, settlement, custody, httptrace]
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
The reasoning that justified it, a spent refresh token, holds only once a request may have reached the provider.

The first repair drew that line at calling the HTTP client, which is still too early.
`http.Client.Do` returns without writing a byte when the context ends while the transport is resolving, dialing, or handshaking, and the generic failure was then recorded as `expired`.
Cancellation alone does not settle the question either: a request whose context ends after its bytes left may already have rotated the refresh token at the provider.

## Solution

The refresh decides from the transport's own trace whether its token request may have reached the provider.
`net/http` writes no byte of a request until it has a connection for it, and reports both steps through `net/http/httptrace`: `GetConn` before it creates or retrieves a connection, and `GotConn` once it has one, before any write, for HTTP/1 and HTTP/2.
The request cannot have been sent only when `GetConn` fired and `GotConn` did not.
A transport that reports neither step is treated as having possibly sent the request.
`WroteHeaderField` and `WroteHeaders` are not usable for this: they fire after bytes reach a buffered writer, which may already have flushed part of the request to the network.

| Refresh's context | Token request | Recorded |
| --- | --- | --- |
| Ended | Not made (custody read, custody state, or pre-request check) | Nothing |
| Ended | Made, no connection obtained | Nothing |
| Live | Made, no connection obtained (DNS, connect, or TLS failure) | The failed refresh, as before |
| Either | Connection obtained, failure or no response seen | The failed refresh, as before |
| Either | Response arrived | Its outcome, including a rotated refresh token |

Recording nothing returns the unchanged credential state with the cancellation as the cause; the connection status, custody, pending provider questions, and pending intents are untouched.
A settlement that begins still finishes under `WithoutCancel`, so a half-applied settlement cannot leave custody and status disagreeing.
A real custody failure with a live context still settles `unavailable`.
The refresh makes no discovery or metadata request.
The operator OAuth identity request follows a token response, so its failure, including one the cancellation causes, stores the renewed credential as unverified; see [a check after an irreversible exchange decides how its result is kept, not whether](a-check-after-an-irreversible-exchange-decides-how-its-result-is-kept.md).

`TestRefreshEndedBeforeItsTokenRequestRecordsNothing` ends the context at three points before the request through four endings shaped like the host's: a cancelled request, the host's refresh timeout, the renewal loop's timeout, and shutdown.
`TestRefreshRecordsNothingOnlyWhenItsRequestCannotHaveReachedTheProvider` drives hosted MCP and operator OAuth connections, each with a pending provider question and a pending action intent, through a transport cancelled while dialing, a dial refused with the context live, a cancellation once the headers are written, and a cancellation after a response that rotates the refresh token.
Only the dial cancellation leaves the connection, custody, question, and intent unchanged; before this repair it recorded `expired`, invalidated the question, and marked the intent uncertain.
`TestRefreshRecordsARealCustodyFailure` and `TestRefreshRecordsTheOutcomeOfASentRequestAfterItsContextEnds` pin what is still recorded.
The tests fire timeouts on demand with a test context whose deadline passes when called, then wait for the derived context to report done, so nothing sleeps.

## Prevention

When code records an outcome under `context.WithoutCancel`, check every path into that write for an outcome the cancellation itself could have caused, and drop those before the write begins.
Decide whether an external system may have seen a request from evidence of transmission, never from having called the client and never from the cancellation alone.
This is the complement of [binding check and control to the same external identity](../architecture-patterns/bind-check-and-control-to-the-same-external-identity.md), which keeps cleanup alive through cancellation: cancellation must neither erase an obligation nor manufacture a fact.
