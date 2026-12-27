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
  - "A snapshot that failed right after a reconnection left the connection rows unread while the client sat idle"
  - "The idle refresh replaced a saved view's filtered results, and its automatic grant re-read cleared the warning about a mutation whose acknowledgement was lost"
  - "A snapshot read before a connection existed cancelled the grant list the operator asked for that connection after it was sent"
  - "A rejected grant list left revoked grants shown as current"
  - "A failed inspection's stale mark disappeared when the operator inspected another connection or an ignored answer arrived, leaving the earlier custody shown as current"
  - "A typed read's pending indication vanished without an answer when a later list retired its target or a grant change reissued it as a background read"
  - "A typed read resent after a lost host returned the header to connected without a recovery snapshot, and a notice for a dropped read replaced the mutation recovery warning"
  - "A list read before a revocation reappeared when the operator asked for that connection again"
  - "Each version of a retried recovery snapshot disturbed something outside connection state: a saved view, a notice, the poll cursor, a later Results or Tasks answer, the focused task group, or a board read since"
  - "A connection read answered after a lost host left the header offline, so the next poll took a recovery snapshot the unordered client never took, which replaced a filtered view's results, moved the focused task group, and cleared a rejection notice"
  - "A snapshot that waited for the slot, behind a background read or another read, replaced the results of a saved view opened while it waited, moved a task group focused meanwhile, and cleared a later rejection's notice"
  - "A read asked for before a lost host was sent after it, and its answer ended the recovery without the snapshot the unordered client took"
  - "A snapshot that waited and kept an earlier results list, board, or routine advanced the poll cursor past a result committed after that answer, so the result never showed"
  - "A second loss dropped a queued recovery snapshot unsent, and a discarded list's answer then ended the recovery the unordered client completed"
  - "Steady operator reads abandoned the idle connection list each time it was read again, so an expired health stayed `ready` and unmarked"
  - "A rejected recovery snapshot that waited behind a list the loss discarded showed no rejection at all"
  - "Inspecting one routine while a snapshot waited put back a one-row routine list over the snapshot's complete one and still advanced the poll cursor, so the other routine never showed"
  - "A recovery snapshot asked for again after a loss dropped it replaced a saved view opened after the first ask"
  - "Background reads never sent before, the idle list and a grant re-read, waited forever behind steady typed reads"
  - "A typed read dropped at a loss left no notice when a waited snapshot's loss put back the notice from before it, and two dropped reads named only one"
  - "A connection list that waited put a routine inspected meanwhile back over a newer snapshot, so a routine paused or deleted since showed as it was"
  - "A snapshot that waited installed a projection it then put back, so a selection moved to a row of the list that never stayed"
  - "The notice naming a dropped typed read was replaced by a late answer to a request sent before the loss, or replaced a change's failure"
  - "A snapshot that waited behind another kept a Results list the earlier snapshot had already replaced and still advanced the poll cursor, so a new result never showed"
  - "A snapshot that waited kept a list, board, or routine read before a change it showed while the poll cursor already stood at its sequence, so holding the cursor changed nothing and the change never showed"
  - "An answer read from a store the host had since replaced was kept over the new store's snapshot for good, because its sequence compared as if from the new store"
  - "A snapshot that waited replaced a saved view the operator opened meanwhile with its unfiltered results, so the sole match disappeared, the selection moved, and truncation advice appeared"
  - "A store replaced at a lower sequence that kept every update after the client's cursor drew no resynchronization, so a list read from the old store stayed over the new store's snapshot"
  - "A saved view was read again only when a waited snapshot would have replaced it, so a redundant poll's snapshot, a recovery after a failed read, or a quiet snapshot replaced the view, kept its stale rows, or showed them under the old revision"
  - "A snapshot in flight when the host replaced its store moved the poll cursor to the old store's sequence, so the new store's snapshot looked older and polls reported nothing"
  - "A saved view's rows were headed by the view last inspected, opening Results kept the view when the host refused the Results list, and the view's read again counted as a connection read, so its failure alone showed the host lost and its resend repeated"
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
A grant change checked the grant-list target before discarding a list of its connection in flight, so asking for another connection and back let the older list apply, and a read discarded with the host left its predecessor looking current.
Four versions of a retried recovery snapshot on polls with no update each disturbed something outside connection state, because a snapshot replaces the whole projection, so the retry was removed and recovery after a rejected snapshot is what it was before.
The last divergence was a rule that a connection read's answer did not count as reaching the host, kept so a list answered after a loss could not end the recovery; it made the client take recovery snapshots the unordered client did not, with the same effects, so every answer but a background read's now counts as it did before.
That left the slot itself: a read the unordered client sent at once could wait, and then take effect later than it did there.
A snapshot that waited behind a background read, which the unordered client never sends, or behind another read, replaced what the operator did while it waited, and a read asked for before a loss and sent after it counted as reaching the host after the loss.
Keeping what was written while a snapshot waited then put back whole lists and boards read before a later store change, while the snapshot still moved the poll cursor past that change.
Dropping unsent reads at a loss also dropped a queued recovery snapshot that nothing asked for again, and abandoning every background read for an asked-for read let steady reads keep the idle list from ever being answered.
The repairs for those kept whole pieces with one lower bound each, which is sound only for a write that replaces a whole list read at a known position: one routine inspected while a snapshot waited put back a one-row list over the snapshot's complete one, and the bound recorded was the last write's, not the oldest kept.
A recovery snapshot asked for again recorded a new ask, so it replaced what the operator did after the first one, which the unordered client's snapshot, sent then, had not.
Letting only a background read already abandoned once go first left a read never sent waiting behind steady typed reads forever, and a loss's notice was put back by the read that waited, so a dropped typed read could leave no notice at all.
The repairs for those put back, for any answer, every piece written while it waited, so a connection list restored routines over a newer snapshot; they installed a snapshot before putting pieces back, so selections were derived from a projection that never stayed; and they named dropped reads in the notice, where any later answer replaced the names or the names replaced a change's failure.
A randomized schedule against a model host then found that a snapshot applied while another waited was not logged as a write, so a list read before it was put back over it.
The cursor bound for what stayed still came from the writes between the ask and the send, so an older answer that arrived after the send and before the answer was kept under a newer bound; and the dropped-reads row ignored a repeated drop of a read it already named, ended on an answer that never reached the host, and ended on the provider questions opening Connections sends.
Holding the poll cursor at what a kept list was known to include then made the next poll correct it only while the cursor stood below the snapshot's sequence.
When an earlier snapshot had already moved the cursor there, holding it changed nothing, the waited snapshot skipped the list, and the stale list stayed for good where the unordered client's snapshot replaced it.
The randomized check missed this because a list it excluded as stale was compared again only once it already matched a later snapshot, so the outcome decided whether it was checked.
Recording only the sequence an answer was known to include then compared sequences across a store replacement: once a poll rebuilt the client's sequence in the new store, an answer read from the replaced one compared as if it were as new as the new store's snapshot and stayed for good, and a reset to the client's known sequence at the replacement could not say which store an answer came from.
Replacing every list not known to be as new also replaced a saved view the operator opened while the snapshot waited with the snapshot's unfiltered results, losing the view, its selection, and its untruncated projection, where the unordered client had finished its refresh before the operator acted.
A randomized check that also replaced the store then found that a snapshot in flight across the replacement, read from the old store, moved the poll cursor into the new store's numbering, which the unordered client shares.
Reading the view again only when a waited snapshot would have replaced it gave every path its own condition: a snapshot that applied without waiting, one already as new as the view, and a recovery after a failed read each replaced the view or left its rows stale, and the read again left the view's revision as it was.
The randomized check had generated store replacements the host's cursor rule never produces, and accepted either outcome for a view, so it missed all of them.
With the host's rule, a store replaced at a lower sequence that still holds every update after the client's cursor reports updates, not a resynchronization, so a list read from the old store at a higher sequence was kept over the new store's snapshot as known to be as new.
Keeping the view by adding conditions to the slot gave it three owners: the heading came from the last view inspected, not from the rows' source; leaving the view waited for the host to answer the Results list; and the read again took part in connectivity, so its failure alone lost the host, took recovery snapshots, and dropped other reads.

## Solution

`apps/sum/internal/tui/reads.go` states the rules in its doc comment.

- One slot: the client counts at most one connection read as in flight, and `handleResponse` applies only the one eligible answer, whose token matches it; a background read it abandoned still runs on the host, but its answer is ignored.
- Fairness by age: a background read wanted for the idle interval is overdue, and goes before any asked-for read not yet sent without moving the asked-for reads' turn; once sent it is not abandoned.
  The idle list counts as wanted since the rows it refreshes were read, so it is overdue when wanted; a list of failed rows, or any read wanted again after it was sent, counts from when it was wanted, so a kind that keeps failing goes first at most once per interval.
  A read the operator or the projection asks for is sent at once unless another such read or an overdue one is in flight; a background read in flight that is not overdue is abandoned for it and wanted again since it was first wanted.
  So an asked-for read waits for the read in flight, at most one overdue read of each of the three background kinds, and at most one waiting read of each other kind: seven 5-second request timeouts, of which overdue reads add 15 seconds.
  An overdue read waits for the read in flight and at most the two other background kinds; a custody-only change shows within the interval, a poll, and those reads.
- A wait is applied as if the read had been sent when it was asked for (`kept`, `keepWritten`): of what the answer replaces, what something else wrote between the ask and the send stays.
  One table, `answerPieces`, says what each answer replaces: any answer the notice, a successful one the focused task group, and a snapshot no older than the one shown also the decision page, memory, provider questions, routines, and each list or board it carries; a connection list, inspection, or grant list replaces nothing else, so it keeps nothing else.
  Writes are classified: a whole write replaces a piece, and an item write upserts one routine or provider question into its list; inspecting a result or a task writes no list at all.
  A piece last written whole while the read waited is not replaced, unless that write was a snapshot's, which the host read through the slot before the waited read, or the piece is a list or board not known to be as new as the answer (below); an item write is applied again on top of the answer's list only if the answer's projection is older than what the item's read is known to include.
  A snapshot's or a whole list read's piece supersedes the item writes of that piece before it that are not known to be as new, so a routine deleted since is never put back.
  What is not replaced is never installed, so `reconcileSelections` runs once, in `applyResponse`, against the projection that stays; `keepWritten` then puts back only the focused task group, which reconciling writes, and the notice.
  A rejection of the read that waited replaces an empty notice, so a rejected recovery snapshot is not hidden by a list that cleared the notice, and an answer that cannot reach the host leaves the loss's notice instead of putting back the earlier one.
  The client counts store histories: a resynchronization starts a new one, because the host renumbers its updates when it replaces its store, so a sequence orders only within one history.
  Each request carries the history it was sent in and the store sequence the client then knew of it, and each write from the store records both; a write is known to include a position only within its own history (`includes`), and nothing is known to be as new as an answer sent in an earlier history, so an answer read from a replaced store is never kept and never replays.
  A store's sequence never goes back, so a snapshot below the sequence the client knew of its history when it sent it was read from a store that replaced that one, whatever the polls said; `handleResponse` starts a new history there, before the answer is kept or applied, exactly as a resynchronization does, so it keeps nothing, replays nothing, and takes the snapshot's position.
  Only a snapshot carries a sequence; a store replaced with no poll saying so cannot be told apart from the old one when its snapshot is not below what the client knew when it sent the snapshot, so a list sent knowing at least that snapshot's sequence, read from either store, can stay until the store changes, as it could in the unordered client, which applied that list after the snapshot too.
  Which pieces stay is decided by the writes between the ask and the send, but what stays is what is shown when the answer arrives: each piece's last whole write up to the answer, which can come after the send, and the writes after it (`knownSince`).
  A list or board stays only if each of those writes is known to include the snapshot's position; otherwise the snapshot's own list replaces it, as the unordered client's snapshot, applied in full, did, and shows the change at once.
  So everything kept is known to include the snapshot's position, but for a chosen view's rows until they are read again (below) and such a list; the snapshot sets the poll cursor and settles an unknown acknowledgement as any applied snapshot does.
- The results are a small thing of their own, in `results.go`, with three rules, each at one place.
  Their source, the view, revision, and filter their rows were read with, or none for the newest results, is written only with them (`showResults`), and both surfaces head them from it alone (`resultsHeading`), never from a view inspected or evaluated since.
  Which results show is the operator's choice, made when the operator asks (`chooseResults`): opening Results or typing `/results` chooses the newest results, and `/view-open NAME` chooses that view, whatever the host answers; only an answer to the current choice writes the results (`resultsAnswer`), so a late, failed, or refused answer to an earlier one, a Results list refused over its limit included, changes nothing, and the next applied snapshot shows its newest results with their truncation.
  `Ctrl+R` and inspecting or evaluating a view keep the choice; a snapshot whose saved views lack the chosen one ends it, and its results then show with a notice that the view is no longer saved.
  While a view is chosen, every snapshot that applies leaves its rows, and the client reads the view once more on its own (`readView`): one read per applied snapshot, at most one in flight, and snapshots that apply meanwhile send exactly one more after its answer; nothing else sends it.
  The unordered client replaced the rows with the snapshot's newest results, so the view was gone; keeping it is a deliberate difference, at the cost of that one read per applied snapshot.
  That read is the client's own, outside the slot: its answer goes only to the results (`viewAnswer`), success or failure, and never changes connectivity, the notice, the busy state, the dropped-reads row, or any other read, so a poll never takes a recovery snapshot for it.
  Reads of the chosen view, the operator's and the client's, apply in the order they were sent, so one sent before a read already answered changes nothing.
  A success installs the view's rows, untruncated, with their source; a failure, refused or unable to reach the host, keeps the rows and marks them as last read on a line under the heading on both surfaces until a read of the view succeeds or the operator chooses again; the next applied snapshot, or `Ctrl+R` through its snapshot, reads it again.
  A loss does not discard a read of the view already sent: its answer, even after a rejected recovery snapshot, installs the rows the host read of the chosen view and changes nothing else.
- Losing the host, reconnecting, or resynchronizing discards the answer in flight as a failure without resending it and drops every custody state; losing the host also drops, as failed, every read asked for and not yet sent, so nothing asked for before a loss is sent after it.
  The typed reads dropped this way are named, by command, on a footer row of their own, so the notice still shows what it would have: a change's lost acknowledgement, the loss, or a later answer's outcome.
  Every loss that drops a typed read, even one already named, restarts the row's wait: it stays until the host answers, with success or a rejection, a request the operator sent after that loss, such as a change, a message, an action, a surface read, or a typed read; a request that cannot reach the host answers nothing.
  Each answer carries the loss count at its send, so a late answer to a request from before the loss, the client's own snapshots and connection reads, and whatever reading the Connections surface sends never remove it; at 80 columns it fits beside any notice, and a narrower terminal shortens it in steps that say what they cut.
  A discarded answer never applies rows, custody, or grants; the rest of it, and what it says about the host, apply as any answer's do, so a discarded snapshot still applies its projection apart from the rows, though one sent before a resynchronization leaves the poll cursor where the resynchronization put it, so the new store's snapshot and updates follow.
- Connectivity follows every answer except a background read's, as it did before the reads were ordered: an answer that reaches the host shows it connected, and one that cannot shows it lost.
  So the poll that finds the host after a loss asks for the recovery snapshot only if no answer reached the host in between, though it still asks for an update it reports, and resynchronizing always asks for one, even with no update.
  A recovery snapshot asked for is owed until a snapshot is sent, not until one applies: if a later loss drops it unsent, the next answered poll asks for it again even if another answer reached the host meanwhile, unless a snapshot is wanted or in flight, and it keeps what was written since the first ask; one that was sent, rejected or lost, is never asked for again this way.
  The slot sends an asked-for read later than the unordered client did, and once for all asks made while another read was in flight, so a snapshot can see a later store than the unordered client's, and the client can take a snapshot it would not have, for a dropped recovery snapshot.
  If the host rejects the recovery snapshot while it stays reachable, the client asks for no other snapshot on its own, as before, and reads only connection state again: the connection list, and the inspection and grant targets after a list applies; once nothing the operator asked for is outstanding, the projection, the notice, and `mutation acknowledgment unknown` wait for an update or resynchronizing poll or an operator action that takes a snapshot, such as `Ctrl+R`.
  Before that, the answer to a request already sent can still change them, as it could before the reads were ordered, but a read that waited behind the rejected snapshot does not replace its notice, and the answer to a read of the chosen view already sent changes only the results.
  If the recovery snapshot cannot reach the host, that is another loss, and the next poll that finds the host asks for another snapshot, unless another answer reaches the host first.
- Intent, not a queue: the last inspected connection and grant-list connection are read again after every applied snapshot or list, and forgotten only for rows sent after the operator asked while no read of it the operator asked for is waiting; such a read is sent and its answer applies as any answer's does.
- Grants are kept for the grant-list connection and shown only on its row at the epoch shown; a grant change the client makes discards a grant list of its connection in flight, whatever the target is by then; a change on the target is merged into the list shown, if one is, and that list is read again, and a change on another connection asks only for the change's snapshot.
- The idle list, the list read again after failed rows, and those repeated reads are background reads, which change only rows, custody, and grants, not even the connectivity shown; apart from the snapshots a poll's update, reconnection, or resynchronization, or a recovery snapshot still owed, asks for, they and the read of a chosen view after each applied snapshot are the only reads the client sends on its own.
  The failed-rows list repeats only while the rows stay failed and no snapshot or list is wanted or in flight, and each list that applies reads the inspection and grant targets again.
- A read that does not apply never leaves the earlier answer shown as current: failed rows, including rows a read lost with the host would have replaced, are marked as last read on Connections and above the rows the thread shows; a failed or unapplied inspection, or a failed grant list of the target, including one lost with the host, removes what it would have replaced; a grant list discarded by the client's own grant change keeps what is shown, the merged list or `Grants unknown`, until the read after the change applies or fails.
- A typed read shows as pending until it is answered, fails, is superseded, or is dropped: discarded in flight, whose answer sets the notice as any answer's does, or unsent with a lost host, then named on the dropped-reads row.
  A grant read asked for another connection supersedes a typed grant read: one not yet sent is replaced, and the newer read is pending, and named if dropped, only if the operator typed it too, so `Enter` on another connection's row leaves nothing pending or named; one already sent stops being pending, since its answer is not applied to the new target.

The TUI tests check these rules together; `TestTUIReportsConnectionHealthFromCustody/ConnectionReadsApplyInHostOrder` replays the reviews' interleavings against one local host with no waits.
`TestSeededSchedulesSettleOnTheHostsLists` runs seeded schedules of store changes to every list a snapshot carries, operator reads, polls, and held answers released in any order, each read by the host when it is sent or when it is delivered, and checks that once everything settles the client is at the host's sequence and shows, list by list, what a host snapshot there shows.
Its host answers polls with the store's cursor rule: a resynchronization only when the cursor is ahead of the store, or the updates after it are missing, so a store replaced at a lower sequence often reports ordinary updates.
It replaces the store at a sequence no higher than the old one's, sometimes without one of the saved views, saves and revises views, opens, inspects, and evaluates them, and opens Results; half the seeds scale the store's result limit down so Results lists and views are refused over it and snapshots are truncated, and a quarter fail every read of the view the client sends on its own, rejected or timed out.
It tracks the expected results from the operator's acts alone: the choice each act makes whatever the host answers, ended by an applied snapshot without the chosen view, and, per choice, the latest read of the view answered and whether it failed.
It always compares the choice, the heading on both surfaces, the source, the truncation, and the rows: the host's evaluation of the chosen view, untruncated, from that view at its revision and with its filter, or the snapshot's results and truncation from no view.
It excludes only orderings the unordered client shares, and, per list or routine, never a whole seed: an answer the host read before the snapshot that last applied, earlier in its store or from a store since replaced, delivered after that snapshot applied, which replaces newer data as it did before the reads were ordered; a list a snapshot kept that was read before it, which the harness checks on its own was sent knowing at least the snapshot's sequence of a store the snapshot's has replaced, the replacement neither client can see; a resynchronization whose snapshot did not apply, after which neither client asks for one while the new store has no update to report, which still requires no read outstanding and the cursor at the host's; and, for the view, only that the rows, source, and truncation may be the last read's while the marker shows.
The first exclusion ends at the next snapshot that applies or the next answer read since that replaces the list whole, whatever either leaves shown, and only a later older answer starts it again, so whether a list is compared never depends on what it shows.
`TestAnAnswerFromAReplacedStoreIsNeverKeptOverASnapshot`, `TestASnapshotFromTheReplacedStoreLeavesTheUpdatePosition`, and `TestASnapshotBelowWhatTheClientKnewStartsANewHistory` run the store replacement schedules and their neighbors; `TestASnapshotLeavesASavedViewAndReadsItAgain`, `TestARedundantPollLeavesTheSavedView`, `TestAFailedViewReadOnlyMarksTheRows`, `TestAnObsoleteFailedViewReadDropsNothing`, `TestAViewReadAgainShowsTheRevisionItReads`, `TestTheResultsHeadingNamesTheViewTheRowsCameFrom`, `TestOpeningResultsLeavesTheView`, `TestChoosingOtherResultsClearsTheMarker`, `TestAViewReadSentEarlierAndAnsweredLaterChangesNothing`, `TestAViewReadSentBeforeALossStillShowsTheView`, and `TestAViewReadAgainIsBounded` run the saved view schedules and the read's limits.
`TestTheSettleHarnessComparesAnAnswerDeliveredBeforeAWaitedSnapshot` runs the late answer kept under a newer bound, and `TestTheSettleHarnessComparesAListAfterAWaitedSnapshotApplies` the stale list kept under a cursor already at the snapshot's sequence, through the same harness, so the exclusion is shown not to cover either.

## Prevention

When a client must apply reads of shared state in order, do not overlap them: a server that serves requests concurrently can read a later request first, so send order and request numbers say nothing about read order.
Accept only the answer to the read the client has in flight, and discard an answer to a request sent before the connection was lost or the server restarted.
Keep what the operator asked for as intent the client re-derives after every event that discards or replaces its result, not as a request in a queue that one discarded answer can lose.
Tag a derived cache with the identity it was read for, and accept and render it only for that identity.
After a change the client makes, discard any read of the changed thing that may have been served before it.
Retry a failed read on an existing clock rather than from the failure path, and state the freshness bound the client actually enforces.
Keep what an answer says about the connection separate from what it says about the view: ordering reads should change which payloads apply, not when the client counts the server as reachable, because every recovery decision downstream reads that state.
When a read fails, drop the value it would have replaced rather than flagging it as stale: a flag kept beside a value has to follow every way the value can stay, while an absence cannot be shown as current.
Record who asked for each read and check it at the one place answers are applied, and say plainly which paths drop an operator's request.
When a client that once sent requests at once makes one wait, apply the answer as if it had been sent when it was asked for: keep whatever something else wrote while it waited, and never send after a loss what was asked for before it.
Keep an earlier value over an answer only if it is known to be at least as new as the answer; otherwise apply the answer's.
A sequence orders only within one history: stamp each request with the history it was sent in and compare nothing across histories, instead of resetting or capping the sequence at the boundary.
When the value an answer would replace is the operator's own narrower choice, such as a filter, keep it on screen and read that choice again once, rather than overwriting it with a broader answer; bound the read by the event that caused it, and drop its answer if anything replaced the value meanwhile.
A cursor that never moves back cannot carry the debt of a stale value: once it stands at the answer's position, holding it changes nothing, and nothing later corrects the value.
A request dropped unsent is not a request answered: anything that depended on it, such as a recovery, stays owed.
When one kind of work may preempt another, bound how long the preempted work waits by its age, counting from its first ask and not from its last dispatch, or work never dispatched can starve; and keep the preempting work's turn order untouched by it, so its own wait stays bounded.
When keeping what was written meanwhile, classify each writer: a whole read at a known position can be kept when that position is at least the answer's, but a write of one item can only be merged into a list older than its read, with its own position as a bound.
Log every writer, including the ones through the same ordered slot: a write the server read before the waiting read is older than its answer and must be replaced, and an unlogged one is mistaken for whatever was logged before it.
Bound what is kept by what is on screen when the answer is applied, not when its request was sent: whatever lands in between is what stays.
Restore only what the answer being applied replaces, from one table per answer kind, and never install what will be put back: state derived from a projection that does not stay is wrong.
When an ask is repeated on behalf of an earlier one, carry the earlier ask's boundary: a new boundary drops what happened in between.
A loss is the latest news: nothing restored afterwards may put back what it replaced, and no late answer to a request sent before it may clear what it wrote.
When a repair adds machinery to close one schedule, such as a resend or a notice, look at what it opens before adding more; removing it can be the smaller fix.
Give a message that must outlast ordinary notices its own place on screen, ended by an answer to something the operator sent after the event, instead of competing for the notice line; count only answers that reached the server, and date the event from its latest occurrence, not its first.
Check a whole-screen property with seeded random schedules against a model server; hand-built schedules covered every case reviewers named but not the one an unlogged write opened.
Make such a check's exclusions independent of the outcome: one that ends only when the screen already matches lets the result decide whether it is checked.
Retry only the narrow read that owns the state that must stay fresh, never one that replaces the whole view from a path that otherwise changes nothing: each way of narrowing what the whole-view read replaced left something else for it to disturb.
Run an invalidation before any guard about the current target: the target can move away and back while the stale read is in flight.
Compare intent with reads by send order: only a read sent after the operator asked can show that what they asked about is gone.
In a test that shares a server's state with other tests, find the row by its identity, never by a substring another row could match.
Write the invariants down first, test each one, and write the documentation from the code, mapping each sentence to the line that keeps it.
