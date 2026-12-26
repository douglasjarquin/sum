---
title: Apply a client's reads in the order the server read them
date: 2026-12-25
category: architecture-patterns
module: sum-tui
problem_type: logic_error
component: frontend
symptoms:
  - "A late answer to an earlier connection read put a `ready` health back on screen over a fresher snapshot that showed `unverified`"
  - "A read sent after another was served first, so request numbering applied the older observation"
  - "Grant lines followed the last grant list applied, whatever connection was focused, and a revocation the TUI made could stay shown as `revoked false`"
  - "An inspection the operator asked for disappeared when a reconnection discarded its answer"
  - "A snapshot that failed right after a reconnection was not retried while the client sat idle"
root_cause: concurrency
resolution_type: code_fix
severity: medium
tags: [tui, ordering, concurrency, reads, intent, reconnect, freshness]
---

# Apply a client's reads in the order the server read them

## Problem

`sum tui` shows connection state from four reads: a snapshot, the connection list, an inspection, and a grant list.
It sent each as soon as something asked for it and applied whichever answer arrived.
The host serves concurrent requests independently, so two reads in flight together can be read and answered in either order, whatever order they were sent in.

## What did not work

Seven review rounds of an earlier attempt each found one more interleaving, because each repair patched the case it was shown.
Numbering requests at send time and applying an answer only if no later-numbered answer had been applied ordered sends, not reads: a request numbered later could be read first.
A FIFO queue of requests, coalesced by command and connection, fixed the overlap, but it treated what the operator asked for as a queued message.
A reconnection that discarded a queued inspection's answer lost the operator's request, an automatic grant re-read queued behind the operator's request replaced it in the single grant cache, and a revocation answered while an earlier grant list was in flight left that list applied after it.

## Solution

`apps/sum/internal/tui/reads.go` states eight rules and makes them true by construction:

- One slot: `wantRead` is the only way to ask for a connection read and `sendRead` the only place that sends one; at most one is in flight, its answer carries a token, and `handleResponse` applies only the answer whose token matches the read in flight.
- An answer to a read sent before a lost host, a reconnection, or a resynchronization is discarded (`invalidate`), but still frees the slot.
- Intent, not a queue: each kind of read is wanted or not, and the operator's inspection and grant-list targets are remembered.
  Every applied snapshot or list replaces the rows and custody those targets describe, so it makes them wanted again (`afterRows`); a target is forgotten only when an applied snapshot or list no longer has its connection.
- The grant list belongs to the grant-list target: an answer for another connection is not applied, and the list is rendered only on its connection's row at the account epoch shown.
  One list tagged with its connection replaced the shared cache; a cache per connection would keep lists for connections nothing re-reads.
- A grant or revocation the client makes discards a grant list of that connection in flight, shows the grant it returned, and makes the list wanted again (`grantChanged`).
- A refresh is owed from a lost host, a reconnection, a resynchronization, a failed snapshot, or the idle interval until a snapshot is applied, and each answered poll asks for one unless one is wanted or in flight.
  Nothing re-asks from the failure path, so a failure never becomes a tight loop.
- The idle interval, one minute, is measured from when the last applied snapshot was sent and checked at the existing one-second poll, with no new timer.
- Wanted reads are taken in turn after the kind last sent, so each is sent within three other reads; mutations never go through the slot.

Reads stay wanted while the host is down only through these targets and the owed snapshot: a read that fails is not asked for again, so a client that cannot reach the host sends at most one more of each kind on its own and then nothing until a poll succeeds.

`TestTUIConnectionReadsApplyInHostOrder` reproduces each reviewed interleaving against one local host, delivering answers in a chosen order with no waits; `reads_test.go` checks each rule on the model alone.

## Prevention

When a client must apply reads of shared state in order, do not overlap them: a server that serves requests concurrently can read a later request first, so send order and request numbers say nothing about read order.
Accept only the answer to the read the client has in flight, and discard an answer to a request sent before the connection was lost or the server restarted.
Keep what the operator asked for as intent the client re-derives after every event that discards or replaces its result, not as a request in a queue that one discarded answer can lose.
Tag a derived cache with the identity it was read for, and accept and render it only for that identity.
After a change the client makes, discard any read of the changed thing that may have been served before it.
Owe a refresh until one is applied, retry it on an existing clock rather than from the failure path, and state the freshness bound the client actually enforces.
Write the invariants down first, then test each one, rather than patching the interleaving a review found.
