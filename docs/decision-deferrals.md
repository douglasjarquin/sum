# Dated decision deferrals

This contract governs the optional deferral fields in the existing [task-note decision table](../templates/task.md#decisions).
It creates no separate decision registry, reminder service, acknowledgement protocol, notification queue, database, watcher, cron entry, or timer.
The task note remains the durable decision record.
A pre-existing decision row in the older four-column format remains usable as ordinary decision history; when the note owner next updates that row, preserve its content while assigning a stable ID and expanding it to the current columns.
Absence of deferral fields in such a row means no recorded deferral, not corruption.

## Record

Each decision has a stable `Decision ID` formed as `D` followed by a positive decimal integer, unique within its task note and never reused for another decision on that task.
The `Question`, `Actual answer and source`, `Disposition`, and `Application evidence` columns retain their ordinary meanings and are never overwritten by deferral presentation metadata.
`Disposition` is exactly `open`, `answered`, `applied`, `withdrawn`, or `resolved`.

A decision that has never been deferred may leave every deferral column empty; empty occurrence and presentation cells mean no active dated occurrence.
A deferral is recorded in the same row as the decision it concerns:

- `Deferral instruction and source` preserves the user's wording and where it came from; do not paraphrase it away or treat it as an answer.
  If that wording contains Markdown table syntax, escape only the syntax needed to keep one row; the recovered text must preserve the wording exactly.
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
Unreadable or corrupt decision data is not a resolved decision and not authorization to erase it.
If a whole note cannot be read, preserve it and reconcile through recovery before changing the decision record.

## Ordinary-pass evaluation

Resume and an already enrolled factory's ordinary bounded pass evaluate the durable fields whenever they read the task's decision details.
There is no exact-time scheduling behavior.
A dated open decision becomes eligible on the first ordinary pass whose local calendar date in the recorded timezone is on or after the revisit date.
Calendar-date comparison is the whole rule across DST transitions; do not infer a wall-clock reminder time.

Before eligibility, a valid deferral leaves the decision out of immediate attention while the row remains inspectable in the note.
On or after eligibility, an open decision is surfaced with its underlying question, enough task context to answer it, the original deferral wording, the resolved date, timezone, reason, and any available options or consequences.
After a confirmed presentation, do not repeat that occurrence on later passes or restarts.
The note owner records `presented` only with the ordinary pass output or durable artifact that confirms visibility, using the note's atomic replacement rule.
When visibility or that write is uncertain, the owner records or preserves `uncertain` instead of upgrading to `presented`.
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
Do not manufacture certainty: reconcile the named output or artifact, then either correct the state with evidence or leave the item visibly unresolved.
Uncertainty is a state to reconcile, not proof of exactly-once delivery.

Presentation evidence is intentionally ordinary evidence such as a Resume/pass record or transcript path.
No acknowledgement protocol is required or implied.

## Authority boundary

A revisit date is only a reconsideration cue.
Its arrival does not answer the question, apply an answer, clear a hold, authorize dispatch, change permissions, promote a PR, change board status, imply merge permission, close an issue, complete work, or start any new autonomous process.
Without an active qualified factory, documentation and agents may promise only Resume/manual reconsideration, never autonomous reminders.
A future catch-up view may consume these fields as data, but reminder policy remains owned by the ordinary Resume/factory procedures and must not reinterpret the prose instruction.
