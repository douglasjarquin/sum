---
title: Apply a client's reads in the order the server read them
date: 2026-12-25
last_updated: 2026-12-27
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
  - "The view's own read moved the focused task group, a refused or lost Results list left a view's rows or older newest results unmarked with no snapshot to come, and an empty poll below what the client had learned hid a replaced store's results"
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

Many review rounds each found an ordering the previous repair missed, because each repair patched the case it was shown.

- Numbering requests at send time ordered sends, not reads: a request numbered later could be read first.
- A FIFO queue of requests treated what the operator asked for as a queued message, so a reconnection that discarded a queued answer lost the operator's request, and an automatic re-read replaced it in the shared grant cache.
- Applying every answer the same way let the idle snapshot replace a saved view's filtered results, and let an automatic grant re-read clear the warning about a lost mutation acknowledgement.
- A stale flag kept beside an earlier value was cleared by retargeting or an ignored answer while the value stayed shown.
- Resending typed reads dropped at a loss ended a recovery without its snapshot, and notices naming dropped reads replaced the recovery warning; both were removed.
- Four versions of a recovery snapshot retried on quiet polls each disturbed something outside connection state, so the retry was removed.
- Making a read wait for the slot let it take effect later than the unordered client's answer did, so a snapshot that waited replaced what the operator did meanwhile.
  Keeping whole pieces with one lower bound put back stale lists, keeping every piece for any answer restored routines over a newer snapshot, and installing a snapshot before putting pieces back derived selections from a projection that did not stay.
- Holding or moving the poll cursor to carry a stale list's debt failed once the cursor already stood at the snapshot's sequence, and comparing sequences across a store replacement kept the old store's rows.
- Each version that let a snapshot end a chosen saved view ended an open that had succeeded in some ordering, because the client cannot know in which order the host read a snapshot and the reads of the view around it; send stamps and per-read bookkeeping each moved the race.
- The randomized check missed several of these: it generated store replacements the host does not produce, accepted either outcome for a view, chose what to compare from the outcome, and reset what the client had learned before judging a poll.
- The documentation repeatedly promised more than the code kept: an absolute such as "stays" or "never" was contradicted by a schedule no test covered, such as a message the client showed on its own after a recorded notice write, or a poll that reported an update while a recovery snapshot was owed.
- One word for two things the code tells apart let the same overstatement return for three reviews: the client sending a read and the host serving it, an answer delivered and one that wrote what is shown, a read dropped before it was sent and one discarded in flight, results received and results kept, and a filter said to show "only" some rows when it keeps others.

## Solution

`apps/sum/internal/tui/reads.go` and `apps/sum/internal/tui/results.go` state the rules in their doc comments, and the sum README's TUI limits say what an operator sees.
The rules below say what the code does; the tests named with each are the schedules that back it, and no rule here is claimed for orderings those tests and the seeded harnesses do not exercise.

- One slot (`sendRead`, `finishRead`): at most one connection read counts as in flight, and only the answer carrying its token applies; a background read in flight that is not yet overdue is abandoned for an asked-for read, may still run on the host with its answer ignored, and its kind is wanted again since it was first wanted, sent, if still wanted, for the target current when its turn comes, so an inspection or grant list the operator retargeted meanwhile is not sent for the old target (`TestTheClientAppliesOnlyTheAnswerToTheReadInFlight`, `TestEveryConnectionReadSenderWaitsForTheReadInFlight`, `TestABackgroundReadFollowsTheCurrentTarget`).
  Each kind has one wanted bit and one target, so asks for a snapshot, or for the same kind of connection read, made while it waits share one request, sent when its turn comes, an inspection or grant list for the connection asked for last, unless a loss drops it first, and the client can send fewer snapshots than the unordered client (`want`; `TestAsksForASnapshotWhileItWaitsAreSentAsOne`, `TestABackgroundReadFollowsTheCurrentTarget`).
  A loss drops only reads asked for, so a background read still wanted can be sent before a poll finds the host again (`dropAsked`; `TestALossKeepsTheBackgroundReadsTheClientWants`).
  The request carries no store position, so the host reads the store when it serves the request, which can be later than the send (`TestTheHostReadsAMergedSnapshotWhenItServesIt`).
  The send is the boundary only for the client's own writes: a later ask moves the window of what the answer keeps (below) to itself, and the send closes it, apart from the re-ask of an owed snapshot (`owedSnapshot`).
- Age before turn (`next`): a background read wanted for the idle interval is overdue, is sent before asked-for reads not yet sent without moving their turn, which follows the last kind sent that was not overdue (`last`), and is not abandoned once sent; the idle list counts as wanted since the last applied snapshot or list was sent, so it is overdue when wanted (`TestAnOverdueBackgroundReadTakesTheNextTurn`, `TestAnOverdueReadNeverTakesTheTurnOfAnAskedRead`, `TestAnIdleListKeepsTheTurnAndCountsFromTheRowsItRefreshes`).
  Background reads (`applyBackground`) change only rows, custody states, and grants (`TestABackgroundReadChangesOnlyConnectionState`, `TestAutomaticReadsKeepTheMutationRecoveryWarning`).
- A wait is applied as if the read had been sent when last asked for (`kept`, `keepWritten`), using a log of which pieces an answer or the operator wrote, and when.
  For the notice, the focused task group, and the decision page, a recorded write between the read's last ask and its send keeps the piece as it stands at delivery, whoever wrote the value it holds then.
  So a message the client shows on its own, which is not recorded, stays after such a write and can hide a rejection, while with no recorded write in that window the answer replaces it (`TestAWaitedSnapshotKeepsALocalMessageAfterARecordedNoticeWrite`, `TestAWaitedSnapshotReplacesAMessageTheClientShowedOnItsOwn`, `TestAWaitedSnapshotKeepsTheNoticeOfAChoiceTheClientsReadEnded`).
  The notice is not put back when the answer could not reach the host, or when it is a rejection and the notice at delivery is empty (`TestARejectedRecoverySnapshotThatWaitedShowsItsRejection`, `TestARecoverySnapshotThatWaitedKeepsTheNoticeOfTheAnswerBeforeIt`).
  A snapshot replaces each list and board written before its send, and leaves those an answer wrote after its send (`TestAWaitedSnapshotReplacesAListWithAnOlderItem`).
  What is put back is not installed first, so selections are reconciled once against what stays (`TestAWaitedSnapshotKeepsEverySelectionStillShown`, `TestAWaitedAnswerRestoresOnlyWhatItReplaces`): a selection in a list the snapshot leaves stays while its row is among the rows shown, a task anywhere on the board whichever group is focused (`TestASelectionInAListAnsweredWhileASnapshotIsInFlightStays`, `TestASelectedTaskAnywhereOnAKeptBoardStaysSelected`).
  Memory and Skills hide the project-scoped rows of projects other than the active one, keep shared rows, and show every row the client has while no project is active, so a snapshot that replaces the projects can hide the selected row and move or clear the selection, as before (`TestASelectionInAListASnapshotLeavesStaysOnlyWhileShownUnderTheActiveProject`, `TestAProjectFilterHidesOnlyProjectScopedRows`).
- Confirmation (`confirm`, `owesSnapshot`): a snapshot that applies after an answer delivered while it was in flight wrote a list, board, routine, or provider question it carries owes another snapshot, even when it started a new store history; each answered poll asks for it while no snapshot is wanted or in flight, until a snapshot that owes none applies, and until then what the answer wrote can be older than the host's or read from a replaced store (`TestARejectedConfirmationIsAskedForOncePerAnsweredPoll`, `TestANewerListStaysThroughRejectedConfirmations`, `TestAnOlderListShowsUntilAConfirmationApplies`, `TestABackwardsSnapshotLeavesAListAnsweredAfterItWasSent`).
  An answer delivered then that wrote nothing a snapshot carries owes none: a read of a saved view (`TestAReadThatEndsTheChoiceRecordsTheNoticeOnce`), or a Results list ignored because a view is chosen (`TestOnlyAnAnswerThatWroteWhatASnapshotCarriesOwesAConfirmation`).
- Store histories (`newHistory`, `handleResponse`, `handlePollResponse`): a resynchronization starts a new history, and so does a snapshot below the sequence the client knew of its history when it sent it, or an empty poll while the cursor is below what the client knew (`TestASnapshotBelowWhatTheClientKnewStartsANewHistory`, `TestAnEmptyPollBelowWhatTheClientLearnedReportsAReplacement`, `TestASnapshotFromTheReplacedStoreLeavesTheUpdatePosition`).
  A store replaced at or above every sequence the client knew of it is not detected, as before the reads were ordered.
- Losses (`invalidateReads`, `dropAsked`): a loss, reconnection, or resynchronization discards the answer in flight and drops custody states; a loss also drops asked reads not yet sent and names the typed ones on a footer row, which a host answer to an operator request sent after the latest such loss ends (`TestAnAnswerToAReadSentBeforeTheHostChangedIsDiscarded`, `TestAGrantListAskedForBeforeALossIsNotSentAfterIt`, `TestTheDroppedReadsRowEndsOnlyWithAHostAnswerToTheOperator`).
- Connectivity (`answered`): answers other than a background read's and the client's own read of a saved view say whether the host was reached, as before the reads were ordered (`TestEveryAnswerButABackgroundReadsSaysWhetherTheHostIsReached`, `TestAFailedViewReadOnlyMarksTheRows`, `TestOrderedReadsTakeTheSnapshotsMainTakes`).
- Recovery debt (`owed`, `owedAt`, `owedSnapshot`): a recovery snapshot, or the one a failed Results list owes, is owed until a snapshot is sent; a poll that reports neither an update nor a resynchronization asks for it again with the window of the first ask (`TestARecoverySnapshotDroppedUnsentIsAskedForAgain`, `TestARecoveryOwedAcrossASnapshotThatOwesKeepsItsFirstAsk`, `TestAFailedListsSnapshotIsOwedUntilOneIsSent`).
  Another snapshot sent meanwhile, such as the one a poll takes for an update it reports or `Ctrl+R`'s, has its own window and pays the debt, so an operator piece changed before that poll is not kept, as before the reads were ordered; the focused group it can move is derived from the selection only below 120 columns (`TestAnUpdatePollTakesAnOrdinarySnapshotNotTheRecoverysFirstAsk`).
  A reconnection or resynchronization poll starts a debt with a new first ask.
  A recovery snapshot that was sent is not asked for again on quiet polls (`TestARejectedRecoverySnapshotIsNotSentAgainOverASavedView`, `TestAfterARejectedRecoverySnapshotQuietPollsChangeOnlyConnectionState`).
- Intent, not a queue (`afterRows`): after each snapshot or list whose rows apply, the operator's inspection and grant-list targets whose connections those rows show are wanted again as background reads, which go to the target current when sent and survive a loss; a target the rows lack is forgotten only when the rows were sent after the operator asked and no asked read of it waits, and is otherwise kept unread (`TestTheOperatorsReadTargetsAreReadAgainAfterEverySnapshot`, `TestAnEarlierRowReadNeverForgetsALaterTarget`, `TestATargetSurvivesRowsSentBeforeItWasAskedFor`).
- Grants (`shownGrants`, `grantChanged`): grants are kept for the grant-list target and shown on its row at the epoch shown, and the client's own grant change discards a list of its connection in flight (`TestAGrantListIsShownOnlyOnItsConnectionAtTheShownEpoch`, `TestAGrantChangeDiscardsAListOfItsConnectionWhateverTheTarget`).
- Failed reads (`readDone`): failed rows are marked as last read, and a failed inspection or grant list removes the custody state or grants it would have replaced (`TestStaleRowsAreMarkedWhereverHealthIsShown`, `TestAFailedInspectionNeverLeavesItsEarlierCustodyShown`, `TestAReadDiscardedWithTheHostMarksWhatItWouldHaveReplaced`).
- Results (`results.go`): the operator's choice decides which results show (`chooseResults`); the rows' source is written with them (`showResults`) and heads them (`resultsHeading`) (`TestTheResultsHeadingNamesTheViewTheRowsCameFrom`).
  An answer applies when it read the source chosen now and no later read of that source took effect first, and the two sources keep different bounds (`resultsAnswer`): a Results list is bounded by the latest list that applied (`listed`), so a later list that was refused or failed, answered but not applied, does not stop it; a read of the chosen view is bounded by the latest read of a view answered while that view was chosen (`answered`), whether it succeeded or failed (`TestOnlyAnAppliedListBoundsAnEarlierOne`, `TestAViewReadSentEarlierAndAnsweredLaterChangesNothing`).
  So a Results list the host read before a newer snapshot and delivered after it can replace the snapshot's rows while the newest results are chosen and no later list has applied, where the unordered client's late list always did; a late answer to another surface that succeeds writes its list or board over the snapshot's, as before (`TestALateResultsListReplacesASnapshotUnlessALaterListApplied`).
  While a view is chosen, a snapshot keeps its newest results aside as the newest the client keeps, unless a Results list applied while the snapshot was in flight, whose results it keeps instead, and wants the client's own read of the view, sent once no read of a view is out (`readView`; `TestASnapshotLeavesASavedViewAndReadsItAgain`, `TestAViewReadAgainIsBounded`); that read goes to the results alone unless it ends the choice (`viewAnswer`; `TestTheViewsOwnAnswerReconcilesOnlyTheResults`).
  A snapshot does not end the choice; a read of the view that was alone and is answered not saved does (`endView`), showing the newest results the client kept, which can be older than the last snapshot received until a snapshot or list applies (`TestAViewThatEndsShowsTheNewestResultsTheClientKept`), and an overlapping not-found answer, even an earlier one, wants the read alone (`TestARemovedViewEndsAfterTheOneReadAlone`, `TestAHeldSnapshotLackingAViewNeverEndsAnOpenThatSucceeded`, `TestAnEarlierNotFoundAnswerAsksForTheOneReadAlone`).
  Keeping the view through snapshots is a deliberate, owner-approved difference from the unordered client, which replaced it with the snapshot's newest results; it costs up to one read of the view per applied snapshot while the view is chosen, and a removed view whose reads keep being refused or lost stays chosen with its rows marked until a read of it alone is answered not saved.
- Typed reads (`typedPending`, `dropAsked`, `droppedRow`): a typed read is pending until its answer arrives, its answer is discarded in flight, by a loss, reconnection, or resynchronization, or for a grant list by a grant change the client makes on its connection, or a loss drops it before it is sent; a grant read asked for another connection replaces a typed grant read not yet sent, and the newer read is pending, and named if a loss drops it unsent, only if the operator typed it too; a typed grant read already sent is pending only while its connection is the grant-list target, so asking for its connection again before its answer arrives makes it pending again (`TestASupersededTypedReadIsNeitherPendingNorNamed`, `TestATypedGrantReadIsPendingWhileItsConnectionIsTheTarget`).
  The dropped-reads row names only typed reads a loss dropped before sending them, and ends only with a host answer to a request the operator sent after the latest loss that dropped one unsent; a loss that discards a typed read in flight neither names it nor moves that boundary (`TestOnlyALossThatDropsATypedReadBeforeSendingItMovesTheDroppedReadsRow`); snapshots, connection reads the operator did not type, and the reads opening Connections do not end it (`TestTheDroppedReadsRowEndsOnlyWithAHostAnswerToTheOperator`, `TestOnlyAnAnswerToARequestTheOperatorSentEndsTheDroppedReadsRow`).

`TestSeededSchedulesSettleOnTheHostsLists` runs seeded schedules of store changes and replacements, operator reads and view choices, polls, and held answers released in any order against a model host with the host's cursor rule, and checks after settling that the client's lists, results, surfaces, and selections match what it derives independently, excluding orderings the unordered client shares; it does not check the notice, and does not compare a Memory or Skills selection across a snapshot that replaced the projects.
`TestOrderedReadsTakeTheSnapshotsMainTakes` checks connectivity, the poll cursor, and snapshot decisions against the unordered client's rule over seeded schedules, with the exceptions it names.
The other tests in `apps/sum/internal/tui/read_*_test.go` each pin a schedule a review found, with its neighbors.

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
Describe a kept field by what the code checks, such as a recorded write in a window, not by who wrote the value it holds; and before writing an absolute such as "stays" or "never", name the test that tries to break it with a later local write, an intervening update, a loss, a rejection, an overlapping read, and a narrow terminal, or leave the absolute out.
