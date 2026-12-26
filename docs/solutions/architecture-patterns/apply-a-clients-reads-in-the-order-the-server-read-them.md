---
title: Apply a client's reads in the order the server read them
date: 2026-12-25
last_updated: 2026-12-26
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
  - "A typed read resent after a lost host returned the header to connected without a recovery snapshot, and a notice for a dropped read replaced the mutation recovery warning"
  - "A retried recovery snapshot replaced a saved view and a rejection notice the operator got after the loss, and a list read before a revocation reappeared when the operator asked for that connection again"
  - "A retried recovery snapshot that kept the shown results moved the poll cursor past a new result, which then never appeared"
  - "Without a saved view, a retried recovery snapshot took its sequence, and a Results or Tasks answer the host read before it replaced the newer list, which no later poll showed again"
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
The version after that resent a typed read discarded with the host and wrote a notice for each dropped one.
The resent list could succeed before the reconnection poll and end the recovery without a snapshot, the notices replaced the mutation recovery warning and were cut off at 80 columns, and each fix added sentences the documentation then had to keep true, so both were removed.
The recovery retry that replaced the resend was an ordinary snapshot on a poll that otherwise changes nothing, so it replaced a saved view and a notice the operator got after the loss.
A grant change checked the grant-list target before discarding a list of its connection in flight, so asking for another connection and back let the older list apply, and a read discarded with the host left its predecessor looking current.
The retry that then kept a saved view's results still took the snapshot's sequence, so the next poll asked only for later updates and a result committed meanwhile never showed.
Leaving the cursor only when a saved view was set was not enough: without one the retry applied the whole snapshot and took its sequence, and a Results or Tasks answer the host read before the retry and delivered after it replaced the newer list with no update left to ask for it again.

## Solution

`apps/sum/internal/tui/reads.go` states the rules in its doc comment.

- One slot: at most one connection read is in flight, and `handleResponse` applies only the answer whose token matches it.
- Losing the host, reconnecting, or resynchronizing discards the answer in flight as a failure without resending it, drops every custody state, and owes a snapshot; each answered poll asks for one until one is applied, and no list, inspection, or grant read pays that debt or shows the host as connected.
  A poll with no update asks again with a retry that sets no notice.
  A retry newer than the snapshot shown applies only the rows and leaves the poll cursor and a lost acknowledgement, so the next poll's updates take an ordinary snapshot, which shows them and resolves it.
  A retry at the sequence shown crosses no update, so it is applied, except for the results once a saved view has been set, and resolves the lost acknowledgement, which on a quiet host no update would.
- Intent, not a queue: the last inspected connection and grant-list connection are read again after every applied snapshot or list, and forgotten only for rows sent after the operator asked.
- Grants are kept for the grant-list connection and shown only on its row at the epoch shown; a grant change the client makes discards a grant list of its connection in flight, whatever the target is by then; a change on the target is merged into the list shown, if one is, and that list is read again, and a change on another connection asks only for the change's snapshot.
- The idle list and those repeated reads are background reads, which change only rows, custody, and grants.
- A read that does not apply never leaves the earlier answer shown as current: failed rows, including rows a read lost with the host would have replaced, are marked as last read on Connections and above the rows the thread shows; a failed or unapplied inspection, or a failed grant list of the target, including one lost with the host, removes what it would have replaced; a grant list discarded by the client's own grant change keeps what is shown, the merged list or `Grants unknown`, until the read after the change applies or fails.
- A typed read shows as pending until it is answered, fails, or is dropped, and nothing writes a notice for a dropped read.

The TUI tests check these rules together; `TestTUIReportsConnectionHealthFromCustody/ConnectionReadsApplyInHostOrder` replays the reviews' interleavings against one local host with no waits.

## Prevention

When a client must apply reads of shared state in order, do not overlap them: a server that serves requests concurrently can read a later request first, so send order and request numbers say nothing about read order.
Accept only the answer to the read the client has in flight, and discard an answer to a request sent before the connection was lost or the server restarted.
Keep what the operator asked for as intent the client re-derives after every event that discards or replaces its result, not as a request in a queue that one discarded answer can lose.
Tag a derived cache with the identity it was read for, and accept and render it only for that identity.
After a change the client makes, discard any read of the changed thing that may have been served before it.
Owe a refresh until one is applied, retry it on an existing clock rather than from the failure path, and state the freshness bound the client actually enforces.
End a recovery only with the read that proves it: a narrower read that succeeds says the server answered, not that the client's whole view is current.
When a read fails, drop the value it would have replaced rather than flagging it as stale: a flag kept beside a value has to follow every way the value can stay, while an absence cannot be shown as current.
Record who asked for each read and check it at the one place answers are applied, and say plainly which paths drop an operator's request.
When a repair adds machinery to close one schedule, such as a resend or a notice, look at what it opens before adding more; removing it can be the smaller fix.
A retry added to a path that otherwise changes nothing must keep everything that path left alone except what the retry repairs.
A read that keeps part of what it shows must not move the update cursor past changes to that part; leave the cursor, and the next poll brings them.
A read that is not ordered with the client's other reads must not take the update cursor either: an earlier answer to one of them can land after it and undo what it applied, so apply only the state it alone owns and leave the cursor to the ordinary path.
Run an invalidation before any guard about the current target: the target can move away and back while the stale read is in flight.
Compare intent with reads by send order: only a read sent after the operator asked can show that what they asked about is gone.
In a test that shares a server's state with other tests, find the row by its identity, never by a substring another row could match.
Write the invariants down first, test each one, and write the documentation from the code, mapping each sentence to the line that keeps it.
