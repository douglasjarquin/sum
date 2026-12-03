# Native catch-up and status evidence

## Scope and baseline

Issue [#393](https://github.com/douglasjarquin/sum/issues/393) adds an observational natural-language catch-up/status presentation to the existing native Resume and factory records.
The merge base is `1c400dbf767feafc6961993b9f6be6b6cbe83d3e`; the final candidate identity is recorded in the implementation report.
The change is instruction and contract work.
It adds no dashboard, service, task store, inbox, reminder ledger, action engine, automatic notification service, presentation framework, or renamed command family.
The excluded Grok Bot product remains outside this implementation and unchanged.

## Automated contract evidence

`python3 -m unittest tests.test_native_catchup` checks active documentation links and anchors, the four-section walkthrough heading order, legacy/current fixture separation, and section-scoped placement in these walkthrough fixtures.
`python3 -m unittest tests.test_instruction_package` also checks that this file's local documentation links resolve and that package discovery still uses the existing skills without a runtime installation.
These are static and offline contract checks, not proof that an authenticated agent followed the instructions or produced the natural-language behavior.
They do not test read-only policy enforcement or runtime natural-language behavior; those remain walkthrough/manual evidence and authenticated live qualification.

## Saved-recap walkthrough fixture

The synthetic fixture has these records and visible conversation facts:

- The compact recovery checkpoint was written at `2026-12-03T01:40:00Z`, but context compaction removed the exact conversation boundary before `01:20:00Z`.
- Factory `last-pass.md` completed at `2026-12-03T01:30:00Z` and points to task notes `alpha.md` and `beta.md`.
- `alpha.md` is a current twelve-column task note.
- In `alpha.md`, open decision `D1` asks whether the target should use SQLite or Postgres.
  The question was visibly presented at `00:50:00Z`; the user's `00:55:00Z` message was an unrelated request about release wording, and two later transcript references point back to the same `D1` row.
- `beta.md` is a legacy four-column task note with an open row asking whether publication may proceed.
  It has no `Decision ID` or deferral columns; "the publication decision" is only a walkthrough alias in prose, not a persisted legacy field.
- `alpha.md` also has future-deferred open decision `D3`, due on `2026-12-10` in its recorded timezone with occurrence `1` pending.
- `alpha.md` has due deferred open decision `D4`, due on `2026-12-02` in its recorded timezone with occurrence `1` already confirmed presented.
- `alpha.md` has due deferred open decision `D5` with unresolved occurrence-keyed `uncertain` presentation evidence.
- `alpha.md` has due deferred open decision `D7`, due on `2026-12-02` in its recorded timezone with occurrence `1` still `pending` and no current-occurrence presentation evidence.
  `D7` asks who should own release approval.
- `alpha.md` has answered decision `D6` whose answer is recorded, but whose application evidence is empty.
- `alpha.md` records PR `https://github.com/example/project/pull/119` as merged after verification.
- `beta.md` records PR `https://github.com/example/project/pull/120` as ready after review, with no merge observation.
- `beta.md` records builder address `t-builder` as running at `01:30:00Z`, while its final report path is missing.
- The visible coverage omits task note `gamma.md` and does not refresh the project board.

When the user asks "where are we?", the saved/session recap scope applies.
It reads only the existing checkpoint, indexed task-note records, `last-pass.md`, saved reports, and supported visible conversation.
It does not inspect `t-builder`, GitHub, or the board merely to answer that request.
It also leaves both task notes byte-for-byte unchanged, including `D7`'s `pending` presentation state.

The bounded answer uses the four sections and observation labels:

```markdown
### Needs your decision

- `D1` from `alpha.md`, first presented at 2026-12-03T00:50:00Z: choose SQLite or Postgres.
  The later release-wording message did not answer it.
  This is the same decision as the two later transcript references, not three decisions.
- The publication decision from legacy note `beta.md`: decide whether publication may proceed.
  That alias is only walkthrough prose; the persisted legacy row has no `Decision ID` or deferral fields, and that absence does not hide the question.
- `D4` from `alpha.md`, due 2026-12-02 and already presented once: choose the support policy.
  It remains unanswered; the confirmed presentation is not an answer or a new decision.
- `D5` from `alpha.md`, due and uncertain whether its latest presentation became visible: reconcile that presentation evidence before treating it as freshly presented.
  It remains unanswered and discoverable.
- `D7` from `alpha.md`, due 2026-12-02 with occurrence `1` still `pending`: choose the release approval owner.
  This observational answer leaves the task-note bytes and `pending` state unchanged.

### Finished

- PR https://github.com/example/project/pull/119 was verified and observed merged at 2026-12-03T01:30:00Z.

### In progress

- PR https://github.com/example/project/pull/120 is ready after review as of the saved 2026-12-03T01:30:00Z record.
  It is not known to be merged, so its delivery remains open.
- Builder `t-builder` was recorded running at 2026-12-03T01:30:00Z.
  That old record does not prove it is running now, and its final report is missing.

### Next / deferred

- `D3` is deferred until 2026-12-10 in its recorded timezone and is not due now.
- `D6` has an answer recorded, but no application evidence.
  Applying or verifying that answer remains work, not another user question.
```

The answer then discloses coverage rather than manufacturing completion or emptiness:

```markdown
Coverage: saved checkpoint, `last-pass.md`, `alpha.md`, `beta.md`, and visible post-compaction conversation were used.
`gamma.md`, the board, GitHub live state, and `t-builder` live state were not inspected.
The exact pre-compaction recap boundary is unavailable, so earlier unsupported facts are omitted rather than treated as settled.
```

This example demonstrates the required provenance boundary: the ready PR is not called merged, the missing report is not finished work, and the historical worker record is not a live-state claim.
It also demonstrates deduplication by decision identity, preservation of an older unanswered question across an unrelated user message, legacy-note compatibility without inventing persisted fields, future-versus-due deferral placement, retention of already-presented unanswered and due-unpresented decisions, explicit treatment of uncertain presentation evidence, strict read-only display of a clean `pending` occurrence, and answered-but-unapplied work staying outside the question list.

A separate fully inspected fixture with no open decisions, no unfinished application work, no active work, and no eligible next item may use meaningful empty states such as "No decisions need you in the inspected records."
If any source is missing or uninspected, the same words are false precision; the answer instead says that emptiness is unknown for that uncovered source.

## Current-status walkthrough fixture

Using the same starting records, the user asks: "Refresh the current status of PR 120 and builder `t-builder` only."
That wording makes the request a current-status refresh, but only for the named relevant sources.
The responder inspects the exact saved builder address with `hc get t-builder` and the exact authorized PR state for `https://github.com/example/project/pull/120` through the existing role rules.

At `2026-12-03T02:05:00Z`, `hc get` reports `t-builder` as busy.
The same read shows current program `factory-builder`, immediate parent `t-coordinator`, and assignment identity `beta-pr120-builder`, matching the saved builder assignment row.
Those three facts bind the busy observation to the expected builder rather than to a shell or an unrelated conversation now using the same address.
At `2026-12-03T02:06:00Z`, the PR read reports that the PR is open, ready, and has one required check pending.
The final report file is still missing.
The board, `gamma.md`, other workers, and unrelated GitHub state are not refreshed because they were not relevant to the authorized request.
The refresh leaves both task notes byte-for-byte unchanged, including `D7`'s `pending` presentation state.

The answer names the refreshed sources, identity binding, and uncertainty explicitly:

```markdown
Refreshed: exact HC address `t-builder` at 2026-12-03T02:05:00Z; exact PR https://github.com/example/project/pull/120 at 2026-12-03T02:06:00Z.
Identity binding: `hc get` matched current program `factory-builder`, immediate parent `t-coordinator`, and assignment identity `beta-pr120-builder` to the saved builder assignment.
Not refreshed or unavailable: final report file, board state, `gamma.md`, other workers, and unrelated GitHub state.

### Needs your decision

- `D1`, the publication decision, `D4`, uncertain `D5`, and due-unpresented `D7` remain as recorded in the saved notes.
  This refresh did not answer or settle them, and it left their note bytes and presentation states unchanged.

### Finished

Nothing in the refreshed scope is complete delivery yet.

### In progress

- PR https://github.com/example/project/pull/120 is open and ready as of 2026-12-03T02:06:00Z with one required check pending.
  It is not merged, and its delivery remains open while that check is pending.
- `t-builder` was observed busy at 2026-12-03T02:05:00Z with the bound program, parent, and assignment identity named above.
  Its final report is unavailable, so the outcome of its work remains unverified.

### Next / deferred

- Future-deferred `D3` and the unapplied application work for `D6` remain as recorded.
  No new scheduling or application authority follows from this status refresh.
```

No worker is dispatched, no board or PR write is made, no enrollment or permission changes, and already-authorized independent work is not interrupted.
The answer is a status view rather than a mandatory interview.

## Optional decision-clearing walkthrough

The user then explicitly says: "Let's clear pending decisions."
Only now does decision clearing begin.
The facilitator keeps future-deferred `D3` deferred and treats uncertain `D5` as reconciliation work under the decision-deferral contract rather than as an answerable fresh choice.
It selects one eligible unresolved choice, `D4`, rather than presenting the entire inventory as a blocking interview.

```markdown
`D4` is due and unanswered: choose the support policy.
Context: the implementation can ship with the existing policy, or wait for the expanded policy; the recorded factory blocker says publication is the affected step.
Options: keep the existing policy, adopt the expanded policy, or defer again with a new explicit date and reason.
Recommendation: keep the existing policy because the candidate does not depend on expanded support.
```

The facilitator waits.
The user answers: "Keep the existing support policy for this release."
In this fixture the responder owns `alpha.md`, so it is the task-note owner permitted to replace that note.
The owner records that actual answer and source in `D4`, changes its disposition to `answered`, and leaves application evidence empty because nothing has yet been applied or verified.
If the responder were a bounded helper rather than the note owner, it would report the answer to its parent instead of editing the parent's task note.
The answer is not treated as application evidence, merge approval, publication approval, board authority, or permission to mutate unrelated state.
Only after that recorded answer does the facilitator continue to the next eligible unresolved choice, one at a time, if the user wants to continue.

## Authenticated live qualification

Not run in this change.
The development conversation has no `HC_TERMINAL_ID`, so it cannot exercise an authenticated native Resume conversation or an enrolled factory coordinator.
A later qualification must capture the user's natural-language request, exact refreshed and unrefreshed sources, observation timestamps, decision identity and deduplication, deferral placement, proof that plain catch-up/status display left note bytes and presentation state unchanged, presentation reconciliation evidence, one-at-a-time answer recording, and the absence of dispatch, board, PR, merge, issue-close, completion, permission, or unrelated note effects.
Without that evidence, the live rows in [acceptance](../ACCEPTANCE.md) and [the native feature map](../features/native.md) remain unrun.
