# Dated decision deferrals

This contract governs the optional deferral fields in the existing [task-note decision table](../templates/task.md#decisions).
It creates no separate decision registry, reminder service, acknowledgement protocol, notification queue, database, watcher, cron entry, or timer.
The task note remains the durable decision record.
A pre-existing `## Decisions` table in the older four-column format remains usable as ordinary decision history until the first write that uses the current schema.
On that first write, the note owner must prepare one complete replacement that upgrades the table header, separator, and every existing row together, then atomically replace the note.
Before replacement, validate the complete `## Decisions` section through the next second-level heading or end of file.
Blank-line-separated trailing rows, unbordered rows, mixed-width rows, or malformed non-table lines in that section must fail closed with the original bytes unchanged.
Never place a twelve-cell row under a four-column header or leave a four-cell row under the twelve-column header.
Preserve each legacy row's question, answer/source, disposition, and application evidence in its corresponding new columns, assign stable unused decision IDs in existing row order, and only then record deferral fields.
Absence of deferral fields in such a migrated row means no recorded deferral, not corruption.

## Record

Each decision has a stable `Decision ID` formed as `D` followed by a positive decimal integer, unique within its task note and never reused for another decision on that task.
The `Question`, `Actual answer and source`, `Disposition`, and `Application evidence` columns retain their ordinary meanings and are never overwritten by deferral presentation metadata.
`Disposition` is exactly `open`, `answered`, `applied`, `withdrawn`, or `resolved`.

A decision that has never been deferred may leave every deferral column empty; empty occurrence and presentation cells mean no active dated occurrence.
A deferral is recorded in the same row as the decision it concerns:

- `Deferral instruction and source` preserves the user's wording and where it came from; do not paraphrase it away or treat it as an answer.
  If that wording contains a literal pipe, render it as a backslash-escaped pipe (`\|`); render a literal backslash as `\\`, a newline as `\n`, and a carriage return as `\r`; reverse those escapes when parsing so the recovered text preserves the wording exactly.
- `Revisit date` is the resolved local calendar date in `YYYY-MM-DD` form, or empty when no date was resolved.
- `Timezone` is the intended IANA timezone used for that date, or empty when the timezone is not established.
- `Deferral reason` is a concise record of why the user deferred the decision.
- `Deferral occurrence` is a positive integer beginning at `1` for the first active dated deferral.
- `Presentation state` is exactly `none`, `pending`, `presented`, or `uncertain`.
- `Presentation evidence` names the ordinary Resume/pass output or durable artifact that confirmed or conflicts with presentation, with each entry qualified by its occurrence (for example `O1 presented: pass-2026-03-09`).

The occurrence identity is the decision ID plus the occurrence integer.
Changing the revisit date or timezone creates a newly eligible occurrence: increment the integer and reset presentation state to `pending`.
Editing only the reason or evidence does not create a new occurrence.
Re-dating preserves prior occurrence-qualified evidence while the new occurrence starts unconfirmed.
Do not suppress the new occurrence merely because an older occurrence was presented.

## Resolving dates

Resolve relative instructions such as `tomorrow` or `revisit Friday` in the user's established timezone or an explicitly approved timezone for the task.
Record both the resolved date and that timezone.
Never silently use UTC.
Ask only when missing timezone context could change the resulting calendar date; otherwise use the established context without another question.
An instruction with no resolvable date stays an ordinary open decision rather than becoming hidden work.
Such an undated deferral has no dated occurrence and no automatic eligibility.

Validate the calendar date and timezone when recording.
An invalid date, invalid IANA timezone, or missing timezone never receives an inferred date, a substituted timezone, or automatic eligibility.
Preserve the raw instruction and malformed field, record the exact defect, and surface that defect for clarification or repair.
If `Deferral occurrence` is malformed in a structurally valid row, preserve the raw occurrence value together with the readable question, answer, disposition, and application evidence, emit a row-level defect, and continue evaluating sibling rows.
Unreadable or corrupt decision data is not a resolved decision and not authorization to erase it.
If a whole note cannot be read, preserve it and reconcile through recovery before changing the decision record.

## Ordinary-pass evaluation

Resume and an already enrolled factory's ordinary bounded pass evaluate the durable fields whenever they read the task's decision details.
There is no exact-time scheduling behavior.
A dated open decision becomes eligible on the first ordinary pass whose local calendar date in the recorded timezone is on or after the revisit date.
Calendar-date comparison is the whole rule across DST transitions; do not infer a wall-clock reminder time.

Before eligibility, a valid deferral leaves the decision out of immediate attention while the row remains inspectable in the note.
On or after eligibility, an open decision is surfaced with its underlying question, enough task context to answer it, the original deferral wording, the resolved date, timezone, reason, and any available options or consequences.
Before emitting that visible reminder, the note owner first records `uncertain` with an occurrence-keyed attempt and evidence locator in the decision row, using the note's atomic replacement rule.
After the ordinary output or durable artifact confirms that the exact occurrence became visible, the owner atomically updates the row to `presented` with confirmed occurrence-qualified evidence.
When visibility or either write is uncertain, the owner preserves `uncertain` instead of upgrading to `presented`.
After a confirmed presentation, do not repeat that occurrence on later passes or restarts.
The open decision still remains in the pending-decision inventory until its disposition changes.
Multiple decisions on one task are independent: eligibility, occurrence revisions, and presentation evidence never transfer between rows.

`answered` means the real answer and source are present; the remaining obligation is application evidence, not another answer request.
`applied`, `withdrawn`, and `resolved` decisions never resurface merely because an old revisit date arrived.
Deferral state does not override those dispositions.

## Presentation and uncertainty

`none` means the decision has no active dated occurrence.
`pending` means the occurrence has not been confirmed as presented.
`presented` is used only when the ordinary pass output or another durable artifact confirms that the exact occurrence's question and context were made visible.
`uncertain` preserves a possible interruption or conflicting evidence between user-visible presentation and the durable write.
Each `uncertain` attempt must carry occurrence-qualified evidence that names the ordinary output or artifact locator to reconcile.
On restart or the next pass, reconcile the named output or artifact before retrying.
If it confirms visibility, record `presented` for that occurrence; if it conclusively conflicts with visibility, correct the state to `pending` before retrying; if it remains inconclusive, do not repeat the reminder, keep the open decision in the pending-decision inventory, and report the uncertainty.
When non-visibility is conclusive, replace that attempt's occurrence-qualified `uncertain` evidence entry with an `absent` entry for the same locator before returning the state to `pending`, so settled history cannot block a later retry.
`absent` is an evidence-entry outcome, not a presentation state.
Do not manufacture certainty: reconcile the named output or artifact, then either correct the state with evidence or leave the item visibly unresolved.
Uncertainty is a state to reconcile, not proof of exactly-once delivery.

Presentation evidence is intentionally ordinary evidence such as a Resume/pass record or transcript path.
A `presented` state suppresses a due occurrence only when its evidence includes a non-empty entry qualified to that same occurrence; blank or older-occurrence evidence requires reconciliation instead of silent suppression.
No acknowledgement protocol is required or implied.

## Authority boundary

A revisit date is only a reconsideration cue.
Its arrival does not answer the question, apply an answer, clear a hold, authorize dispatch, change permissions, promote a PR, change board status, imply merge permission, close an issue, complete work, or start any new autonomous process.
Without an active qualified factory, documentation and agents may promise only Resume/manual reconsideration, never autonomous reminders.
A future catch-up view may consume these fields as data, but reminder policy remains owned by the ordinary Resume/factory procedures and must not reinterpret the prose instruction.
