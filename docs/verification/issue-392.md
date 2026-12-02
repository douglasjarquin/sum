# Dated decision deferral evidence

## Scope and baseline

Issue [#392](https://github.com/douglasjarquin/sum/issues/392) adds durable dated decision deferrals to the existing task-note decision record.
The merge base is `c9f56571713cfb122207658d11370809e1122ddf`; the final candidate identity is recorded in the implementation report.
The change is instruction and contract work: it adds no runtime service, scheduler, notification queue, database, watcher, cron entry, timer, acknowledgement protocol, or separate decision registry.

## Automated contract evidence

`python3 -m unittest tests.test_dated_decision_deferrals` exercises a deterministic reference evaluation over synthetic decision rows, including a row render/parse round trip that simulates restart from the task-note table.
It covers stable decision identity, preservation of question/answer/disposition/application facts, timezone-controlled calendar eligibility, DST spring-forward and fall-back dates, future versus due visibility, occurrence re-dating, duplicate suppression after confirmed presentation, continued inventory visibility, uncertain presentation, independent decisions, answered application work, terminal dispositions, invalid or missing timezone/date data, corrupt presentation state, and the empty authority-effect set.
Static assertions bind that contract to `docs/decision-deferrals.md`, `templates/task.md`, Work, Resume, factory operations, the feature map, and this acceptance surface.
These are executable contract checks, not proof that an authenticated agent followed the instructions.

The canonical package suite also runs `tests/test_instruction_package.py`, including the immutable excluded-Bot comparison.
That comparison is the regression evidence that the deferral implementation did not use or alter the legacy lane.

## Walkthrough evidence

The deterministic fixture uses `America/New_York` and a decision due on `2026-03-09`.
At `2026-03-09T01:00:00Z`, the UTC date has arrived but the New York local date is still `2026-03-08`, so no reminder is produced.
At `2026-03-09T04:00:00Z`, the New York local date is `2026-03-09`, so the open question is eligible.
After the occurrence is recorded as presented with pass evidence, repeated evaluations on later instants produce no duplicate reminder while the open decision remains in the pending inventory.
Re-dating that decision to `2026-03-12` increments its occurrence from `1` to `2`, resets presentation to pending, retains the occurrence-qualified `O1` evidence, and makes it newly eligible only on the later local calendar date.
A spring-forward evaluation at `2026-03-08T07:30:00Z` and a fall-back evaluation at `2026-11-01T05:30:00Z` both use only the local calendar date and require no exact wall-clock interpretation.

Rows with `2026-02-30`, an empty timezone, an invalid IANA timezone, or an unknown presentation state are returned as attention-required records.
Their original fields are unchanged, none becomes due, and none is manufactured into an answered, applied, withdrawn, or resolved decision.
An `answered` row without application evidence appears in application work rather than answer reminders.
`applied`, `withdrawn`, and `resolved` rows do not resurface merely because their dates are in the past.

## Authenticated live qualification

Not run in this change.
The development conversation has no `HC_TERMINAL_ID` and cannot exercise an authenticated Resume or an enrolled ordinary factory pass.
A later qualification must record the task note before restart, the exact local date/timezone interpretation, the visible due-question presentation, the pass or transcript evidence used to confirm presentation, repeated-pass duplicate suppression, unresolved inventory visibility after presentation, uncertainty reconciliation, and the absence of board, dispatch, PR, merge, issue-close, or completion effects.
Without that evidence, the live rows in [acceptance](../ACCEPTANCE.md) and [the native feature map](../features/native.md) remain unrun.
