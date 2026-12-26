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
  - "A failed inspection's stale mark disappeared when the operator inspected another connection or an ignored answer arrived, leaving the earlier custody shown as current"
  - "A typed read's pending indication vanished without an answer when a later list retired its target or a grant change reissued it as a background read"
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
The next version kept the earlier value and added a stale flag bound to the current target, so retargeting or an ignored answer cleared the flag while the value stayed; it also let a typed read's pending state end on paths that never answered it, and its documentation promised more than the code kept.

## Solution

`apps/sum/internal/tui/reads.go` states ten rules in its doc comment; each names the function that keeps it.

- One slot: `ask` is the only way to want a connection read and `sendRead` the only place that sends one; at most one is in flight, and `handleResponse` applies only the answer whose token matches it (`finishRead`).
- `invalidate`, run when the client loses the host, reconnects, or is told to resynchronize, discards the answer in flight and owes the rows.
- Intent, not a queue: each kind is wanted or not, and the inspection and grant-list targets are kept with the token of the last read sent before each was set; `afterRows` wants a read of each target after every applied snapshot or list and forgets a target only for rows sent after it was set.
- One grant list, tagged with its connection, is applied only for the grant-list target and shown only on that connection at the epoch shown.
- `grantChanged` discards a grant list of the target in flight, merges the returned grant only into a list of the target already kept, and wants the list again; a kept revocation is never replaced by an unrevoked answer.
- Rows are owed after `invalidate` or a failed snapshot or list; a poll with no update, reconnection, or resynchronization asks for the list when rows are owed or a minute has passed since the last applied rows were sent, unless rows are wanted or in flight.
- A failure never asks again where it fails, and never leaves the earlier answer shown as current: failed rows are marked as last read; an inspection that fails or is not applied drops its connection's custody state; a failed grant list drops the grant lines.
  The target's failure mark clears only when a read of it is applied or the target changes, and it marks an absence, so no other path can expose a stale value.
- The answer to a background read goes to `applyBackground`, which changes only rows, custody states, and grant lines; every other answer goes to `applyResponse`.
- A typed read is pending while it is wanted or in flight; a grant change or `invalidate` wants it again, still typed, and `forget` drops it only with a notice, when its target is forgotten or replaced, applying a dropped one in flight as a background read.

`TestTUIReportsConnectionHealthFromCustody/ConnectionReadsApplyInHostOrder` reproduces each earlier interleaving against one local host with no waits, and its custody steps check the connection's own row by ID because the host's other connections share the screen.
`reads_test.go` checks each rule on the model alone; `background_reads_test.go` and `read_endings_test.go` replay the first and second reviews' schedules against a model-only host.

## Prevention

When a client must apply reads of shared state in order, do not overlap them: a server that serves requests concurrently can read a later request first, so send order and request numbers say nothing about read order.
Accept only the answer to the read the client has in flight, and discard an answer to a request sent before the connection was lost or the server restarted.
Keep what the operator asked for as intent the client re-derives after every event that discards or replaces its result, not as a request in a queue that one discarded answer can lose.
Tag a derived cache with the identity it was read for, and accept and render it only for that identity.
After a change the client makes, discard any read of the changed thing that may have been served before it.
Owe a refresh until one is applied, retry it on an existing clock rather than from the failure path, and state the freshness bound the client actually enforces.
When a read fails, drop the value it would have replaced rather than flagging it as stale: a flag kept beside a value has to follow every way the value can stay, while an absence cannot be shown as current.
Record who asked for each read and check it at the one place answers are applied, and account for every path that ends an operator's request: each must answer it, fail it, or say why it was dropped.
Compare intent with reads by send order: only a read sent after the operator asked can show that what they asked about is gone.
In a test that shares a server's state with other tests, find the row by its identity, never by a substring another row could match.
Write the invariants down first, test each one, and write the documentation from the code, mapping each sentence to the line that keeps it.
