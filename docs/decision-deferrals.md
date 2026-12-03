# Dated decision deferrals

This contract governs the optional deferral fields in the existing [task-note decision table](../templates/task.md#decisions).
It creates no separate decision registry, reminder service, acknowledgement protocol, notification queue, database, watcher, cron entry, or timer.
The task note remains the durable decision record.
A pre-existing `## Decisions` table in the older four-column format remains usable as ordinary decision history until the first write that uses the current schema.
On that first write, the note owner must prepare one complete replacement that upgrades the table header, separator, and every existing row together, then atomically replace the note.
Before replacement, validate the complete `## Decisions` section through the next second-level heading or end of file.
Reads that use the current schema validate the same complete section rather than silently returning a contiguous prefix of rows.
Within that section, only blank lines may precede the table header, and the header and separator must be followed by one contiguous block of data rows.
Only blank lines may follow that contiguous block through the next second-level heading or end of file.
Malformed non-table text, blank-line-separated trailing rows, unbordered rows, mixed-width rows, or rows after the contiguous block must fail closed.
Markdown rows are separated only by CRLF, LF, or CR; Unicode line and paragraph separators inside ordinary text are cell content, not row boundaries.
Migration or in-place table replacement splices only the exact table span and preserves every character and line ending outside that span byte-for-byte.
Migration failures leave the original bytes unchanged, and current-schema read failures preserve the note for recovery rather than dropping valid rows silently.
Never place a twelve-cell row under a four-column header or leave a four-cell row under the twelve-column header.
Legacy four-column cells do not use the current twelve-column escape convention.
Legacy header, separator, and data cells use ordinary Markdown horizontal padding: remove all leading and trailing spaces and tabs before interpreting each cell.
When reading them, unescape only the legacy Markdown pipe escape (`\|` as `|`) and preserve other backslash-containing text byte-for-byte, then re-encode the recovered values with the current cell encoding in the migrated table.
Preserve each legacy row's question, answer/source, disposition, and application evidence in its corresponding new columns, assign stable unused decision IDs in existing row order, and only then record deferral fields.
Absence of deferral fields in such a migrated row means no recorded deferral, not corruption.

## Record

Each decision has a stable `Decision ID` formed as `D` followed by a positive decimal integer, unique within its task note and never reused for another decision on that task.
The `Question`, `Actual answer and source`, `Disposition`, and `Application evidence` columns retain their ordinary meanings and are never overwritten by deferral presentation metadata.
`Disposition` is exactly `open`, `answered`, `applied`, `withdrawn`, or `resolved`.

A decision that has never been deferred may leave every deferral column empty; empty occurrence and presentation cells mean no active dated occurrence.
A deferral is recorded in the same row as the decision it concerns:

- `Deferral instruction and source` preserves the user's wording and where it came from; do not paraphrase it away or treat it as an answer.
  Current table cells render a literal pipe as `\|`, a literal backslash as `\\`, a newline as `\n`, a carriage return as `\r`, and a tab as `\t`; reverse those escapes when parsing so recovered text preserves the wording exactly.
  Rendered rows use one space of Markdown padding inside each border pipe, and readers remove only that padding, so meaningful leading and trailing whitespace in a cell remains part of the recovered value.
- `Revisit date` is the resolved local calendar date in `YYYY-MM-DD` form, or empty when no date was resolved.
- `Timezone` is the intended IANA timezone used for that date, or empty when the timezone is not established.
- `Deferral reason` is a concise record of why the user deferred the decision.
- `Deferral occurrence` is a positive integer beginning at `1` for the first active dated deferral.
- `Presentation state` is exactly `none`, `pending`, `presented`, or `uncertain`.
- `Presentation evidence` names the ordinary Resume/pass output or durable artifact that confirmed or conflicts with presentation, with each semicolon-separated entry qualified by its occurrence (for example `O1 presented: pass-2026-03-09`).
  Every presentation attempt uses a non-empty locator unique within that occurrence, even when the attempts share one append-only transcript or artifact; use an attempt-specific fragment or offset such as `transcript.txt#attempt-1` and `transcript.txt#attempt-2` rather than reusing bare `transcript.txt`.
  The writer rejects a new attempt whose locator is already recorded for the same occurrence before changing the row or emitting output; confirming an existing uncertain attempt deliberately reuses that attempt's locator, while a later retry uses a fresh locator.
  Within a locator, render a literal backslash as `\\`, a literal semicolon as `\;`, a newline as `\n`, a carriage return as `\r`, a tab as `\t`, and a leading or trailing space as `\s`; render other whitespace and control characters as `\uXXXX` or `\UXXXXXXXX` before applying ordinary table-cell encoding, so artifact paths containing those characters, Unicode whitespace, embedded line endings, or meaningful boundary whitespace remain lossless.
  A literal backslash in the artifact name is escaped before any escape-like text, so literal `\n`, `\s`, `\t`, or `\u00a0` sequences remain literal rather than being unescaped a second time.
  The writer verifies that parsing the serialized entry recovers the identical occurrence, state, and locator before persisting it, and treats a failed round trip as a write failure.
  Evidence entries are parsed structurally as occurrence, state, and locator values; only ASCII spaces and tabs immediately after the colon or at either end of a serialized entry are entry formatting rather than part of the locator, never Python-style Unicode whitespace stripping, and reconciliation rewrites parsed entries rather than matching one canonicalized string.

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
Before emitting that visible reminder, the note owner first records `uncertain` with an occurrence-keyed attempt and evidence locator that is unique to that attempt in the decision row, using the note's atomic replacement rule.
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
Each `uncertain` attempt must carry occurrence-qualified evidence that names the attempt-specific ordinary output or artifact locator to reconcile.
On restart or the next pass, reconcile the named output or artifact before retrying.
If it confirms visibility, record `presented` for that occurrence; if it conclusively conflicts with visibility, correct the state to `pending` before retrying; if it remains inconclusive, do not repeat the reminder, keep the open decision in the pending-decision inventory, and report the uncertainty.
When non-visibility is conclusive, replace that attempt's occurrence-qualified `uncertain` evidence entry with an `absent` entry for the same locator before returning the state to `pending`, so settled history cannot block a later retry.
`absent` is an evidence-entry outcome, not a presentation state.
Do not manufacture certainty: reconcile the named output or artifact, then either correct the state with evidence or leave the item visibly unresolved.
Uncertainty is a state to reconcile, not proof of exactly-once delivery.

Presentation evidence is intentionally ordinary evidence such as a Resume/pass record or transcript path.
A `presented` state suppresses a due occurrence only when its evidence includes a non-empty entry qualified to that same occurrence; blank or older-occurrence evidence requires reconciliation instead of silent suppression.
Before scheduling a reminder or starting a fresh attempt for a due `pending` row, inspect current-occurrence presentation evidence.
A `pending` row with a non-conflicting current-occurrence `presented` entry is stale state evidence: surface explicit reconciliation attention, preserve the row in inventory, and do not emit another reminder or writer attempt.
A `pending` row with an unresolved current-occurrence `uncertain` entry likewise requires reconciliation, preserves inventory, and emits no duplicate reminder or writer attempt.
Only a `pending` row with no current-occurrence `presented` or unresolved `uncertain` evidence may receive a fresh reminder; settled `absent` evidence does not block a retry with a fresh locator.
`presented` and `absent` entries qualified to the same occurrence and locator are conflicting evidence.
When that conflict exists for a due open occurrence in `pending`, `uncertain`, or `presented` state, the evaluator checks it before ordinary reminder, uncertainty, duplicate-suppression, or missing-uncertain-evidence validation behavior.
It must not treat the `presented` entry as clean confirmation; it must surface a visible `conflicting-evidence` reconciliation item instead of an ordinary duplicate reminder and preserve both entries.
Entries for distinct locators or occurrences do not conflict with each other, and an ordinary `uncertain` attempt followed by `presented` for the same locator is the expected confirmation history.
No acknowledgement protocol is required or implied.

## Authority boundary

A revisit date is only a reconsideration cue.
Its arrival does not answer the question, apply an answer, clear a hold, authorize dispatch, change permissions, promote a PR, change board status, imply merge permission, close an issue, complete work, or start any new autonomous process.
Without an active qualified factory, documentation and agents may promise only Resume/manual reconsideration, never autonomous reminders.
A future catch-up view may consume these fields as data, but reminder policy remains owned by the ordinary Resume/factory procedures and must not reinterpret the prose instruction.
