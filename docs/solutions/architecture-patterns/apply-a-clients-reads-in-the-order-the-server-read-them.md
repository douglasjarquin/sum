---
title: Apply a client's reads in the order the server read them
date: 2026-12-25
last_updated: 2026-12-25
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
  - "The idle refresh replaced a saved view's filtered results, and its automatic grant re-read cleared the warning about a mutation whose acknowledgement was lost"
  - "A snapshot read before a connection existed cancelled the grant list the operator asked for that connection after it was sent"
  - "A rejected grant list left revoked grants shown as current"
root_cause: concurrency
resolution_type: code_fix
severity: medium
tags: [tui, ordering, concurrency, reads, intent, reconnect, freshness, background-reads]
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
The first version of the rules below fixed the ordering but applied every answer the same way.
Its idle snapshot replaced a saved view's filtered results and could move the selected result, and the grant re-read after a recovery snapshot cleared the warning that snapshot had just shown, because an ordinary answer clears the notice.
It also forgot an operator's target whenever an applied snapshot lacked the connection, even a snapshot the host read before the operator asked, and it kept a rejected grant list's predecessor on screen as if current.

## Solution

`apps/sum/internal/tui/reads.go` states nine rules and makes them true by construction:

- One slot: `wantRead` is the only way to ask for a connection read and `sendRead` the only place that sends one; at most one is in flight, its answer carries a token, and `handleResponse` applies only the answer whose token matches the read in flight.
- An answer to a read sent before a lost host, a reconnection, or a resynchronization is discarded (`invalidate`), but still frees the slot.
- Intent, not a queue: each kind of read is wanted or not, and the operator's inspection and grant-list targets are remembered with the token of the last read sent before each was set.
  Every applied snapshot or list replaces the rows and custody those targets describe, so it makes them wanted again (`afterRows`); a target is forgotten only when a snapshot or list sent after it was set no longer has its connection, since an earlier one may predate the connection.
- The grant list belongs to the grant-list target: an answer for another connection is not applied, and the list is rendered only on its connection's row at the account epoch shown.
  One list tagged with its connection replaced the shared cache; a cache per connection would keep lists for connections nothing re-reads.
- A grant or revocation the client makes for the grant-list target discards a grant list in flight, shows the grant it returned, and makes the list wanted again (`grantChanged`); one for any other connection changes nothing shown, because nothing about that connection's grants is kept.
  A revocation already shown is kept over a later unrevoked answer for the same grant, since the host never revokes a grant back.
- Connection rows are owed from a lost host, a reconnection, a resynchronization, or a failed snapshot or list until one is applied, and each answered poll asks for the list unless rows are wanted or in flight.
  Nothing re-asks from the failure path, so a failure never becomes a tight loop.
- The idle interval, one minute, is measured from when the last applied snapshot or list was sent and checked at the existing one-second poll, with no new timer; it reads the connection list, not a snapshot.
  A failed read of the rows, the inspected custody, or the shown grants is marked stale on screen until a read of it is applied, so the freshness bound is stated only for reads that succeed.
- Wanted reads are taken in turn after the kind last sent, so each is sent within three other reads; mutations never go through the slot.
- Each wanted read records who asked for it, and `handleResponse` checks that origin where it applies the answer.
  A background read, one the client sends on its own (the idle list, an owed list, and the re-reads of the targets), goes to `applyBackground`, which changes only connection rows, custody, and grants, so it never replaces a view or filter, moves a selection, sets or clears a notice, or changes the busy state.
  The snapshots the client took before reads were ordered (startup, store updates, reconnection, resynchronization, and after its own changes) are applied as before, and a read the operator typed shows `connection read pending` in the header without taking the mutation lock.

Reads stay wanted while the host is down only through these targets and the owed rows: a read that fails is not asked for again, so a client that cannot reach the host sends at most one more of each kind on its own and then nothing until a poll succeeds.

`TestTUIReportsConnectionHealthFromCustody/ConnectionReadsApplyInHostOrder` reproduces each earlier interleaving against one local host, delivering answers in a chosen order with no waits; `reads_test.go` checks each rule on the model alone, and `background_reads_test.go` replays the first review's schedules of the rules against a model-only host.

## Prevention

When a client must apply reads of shared state in order, do not overlap them: a server that serves requests concurrently can read a later request first, so send order and request numbers say nothing about read order.
Accept only the answer to the read the client has in flight, and discard an answer to a request sent before the connection was lost or the server restarted.
Keep what the operator asked for as intent the client re-derives after every event that discards or replaces its result, not as a request in a queue that one discarded answer can lose.
Tag a derived cache with the identity it was read for, and accept and render it only for that identity.
After a change the client makes, discard any read of the changed thing that may have been served before it.
Owe a refresh until one is applied, retry it on an existing clock rather than from the failure path, and state the freshness bound the client actually enforces, including what the operator sees when a read fails.
Record who asked for each read and check it at the one place answers are applied: a read the client sends on its own must change only the state it maintains, or upkeep starts replacing what the operator is looking at.
Compare intent with reads by send order: only a read sent after the operator asked can show that what they asked about is gone.
Write the invariants down first, then test each one, rather than patching the interleaving a review found.
