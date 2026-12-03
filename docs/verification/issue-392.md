# Dated decision deferral evidence

## Scope and baseline

Issue [#392](https://github.com/douglasjarquin/sum/issues/392) adds durable dated decision deferrals to the existing task-note decision record.
The merge base is `c9f56571713cfb122207658d11370809e1122ddf`; the final candidate identity is recorded in the implementation report.
The change is instruction and contract work: it adds no runtime service, scheduler, notification queue, database, watcher, cron entry, timer, acknowledgement protocol, or separate decision registry.

## Automated contract evidence

`python3 -m unittest tests.test_dated_decision_deferrals` exercises a deterministic reference evaluation over synthetic decision rows, including row and whole-table render/parse round trips that simulate restart from the task note.
It covers stable decision identity, preservation of question/answer/disposition/application facts, timezone-controlled calendar eligibility, DST spring-forward and both `01:30` fall-back folds, future versus due visibility, occurrence re-dating, interruption-safe presentation reconciliation, settled absent-attempt evidence, stale-pending reconciliation against current-occurrence evidence before reminders or retries, current-occurrence presentation evidence, duplicate suppression after confirmed presentation, continued inventory visibility, independent decisions, answered application work, terminal dispositions, invalid or missing timezone/date data, malformed occurrence cells, corrupt presentation state, escaped pipes and multiline wording, Unicode line-separator and boundary-whitespace round trips, full-section current-schema validation, structural presentation-evidence settlement, semicolon-bearing, boundary-whitespace, Unicode-whitespace, control-character, embedded-newline, and literal escape-like evidence locators, attempt-specific locator uniqueness and reuse rejection, conflicting-evidence reconciliation attention across all due presentation states before missing-evidence validation, CRLF/LF/CR-only Markdown row scanning, atomic exact-span legacy-table migration with byte-for-byte outside-table preservation, legacy Markdown padding removal, pipe-only legacy escapes, legacy literal-backslash preservation, and the empty authority-effect set.
Static assertions bind that contract to `docs/decision-deferrals.md`, `templates/task.md`, Work, Resume, factory operations, the feature map, and this acceptance surface.
These are executable contract checks, not proof that an authenticated agent followed the instructions.

The canonical package suite also runs `tests/test_instruction_package.py`, including the immutable excluded-Bot comparison.
That comparison is the regression evidence that the deferral implementation did not use or alter the legacy lane.

## Walkthrough evidence

The deterministic fixture uses `America/New_York` and a decision due on `2026-03-09`.
At `2026-03-09T01:00:00Z`, the UTC date has arrived but the New York local date is still `2026-03-08`, so no reminder is produced.
At `2026-03-09T04:00:00Z`, the New York local date is `2026-03-09`, so the open question is eligible.
Before visible presentation, the fixture records an occurrence-keyed `O1 uncertain: pass-2026-03-09T050000Z` attempt in the decision row and serializes that row.
After a simulated crash, the row is parsed back from the persisted Markdown rather than reused in memory.
The reloaded row produces no duplicate reminder while it remains uncertain, and it remains in the pending-decision inventory.
When the named pass evidence is inconclusive, reconciliation preserves `uncertain` and still emits no repeated reminder.
When the named pass evidence confirms visibility, reconciliation records `O1 presented: pass-2026-03-09T050000Z` for the same occurrence; after another serialize/reload cycle, repeated evaluations produce no duplicate reminder while the open decision remains in the pending inventory.
When the named evidence conclusively establishes non-visibility, reconciliation replaces that attempt's uncertain evidence with an occurrence-qualified `absent` entry and returns the occurrence to `pending` so a later pass may present it as new work rather than as a duplicate.
A persisted two-attempt reload proves that the first settled locator can be unavailable while a second interrupted attempt is reconciled conclusively absent and cleanly returns to pending.
A shared append-only transcript scenario records `transcript.txt#attempt-1`, settles that interrupted attempt absent, rejects exact reuse of the same locator before changing state or emitting output, retries with `transcript.txt#attempt-2`, appends the visible question to the same transcript, confirms presentation, and evaluates later passes without conflict or duplicate reminders.
A variant with two spaces after the colon in the first accepted `uncertain` entry settles that entry structurally, persists the `absent` result, and permits a later interrupted retry to settle without exact string matching.
A locator containing a semicolon is escaped inside its evidence entry, survives a persisted round trip without truncation, and reconciles losslessly to either `presented` or `absent`.
Locators with meaningful leading or trailing spaces or tabs are encoded symmetrically, survive persisted reopening exactly, and confirm or reconcile at the identical locator.
A trailing non-breaking-space locator and locators containing an embedded newline or carriage return survive persisted reopening, direct confirmation, visible or absent reconciliation, and lossless re-serialization.
Literal backslash sequences resembling `\n`, `\r`, `\t`, `\s`, and `\u00a0` remain literal rather than being unescaped a second time.
A persisted row containing both `presented` and `absent` evidence for the same occurrence and locator produces explicit `conflicting-evidence` attention without erasing either entry in `pending`, `uncertain`, or `presented` state, including an uncertain row that also carries a separate uncertain attempt, while distinct locators and the ordinary uncertain-then-presented confirmation history do not false-positive.
An `uncertain` row carrying only that conflicting pair still emits `conflicting-evidence` rather than being reduced to missing uncertain evidence.
A persisted due row left in `pending` despite non-conflicting `O1 presented: original-output` evidence emits no reminder, surfaces explicit stale state/evidence reconciliation attention, remains in inventory, and the attempt writer refuses a duplicate attempt before output.
A persisted due row left in `pending` with unresolved `O1 uncertain: interrupted-output` evidence likewise emits no reminder or writer attempt and surfaces unresolved-evidence reconciliation while preserving inventory.
A persisted due `pending` row with only settled `O1 absent: pass-1` evidence remains eligible for a fresh retry using the distinct `pass-2` locator.
A due row marked `presented` with blank evidence or evidence qualified only to an older occurrence becomes attention-required reconciliation work instead of being silently suppressed.
Unicode line and paragraph separators inside a question cell survive write, persisted reopening, and due evaluation without being interpreted as Markdown row boundaries.
Re-dating that decision to `2026-03-12` increments its occurrence from `1` to `2`, resets presentation to pending, retains the occurrence-qualified `O1` evidence, and makes it newly eligible only on the later local calendar date.
A spring-forward evaluation at `2026-03-08T07:30:00Z`, a UTC fall-back evaluation at `2026-11-01T05:30:00Z`, and local `2026-11-01T01:30` evaluations with both `fold=0` and `fold=1` all use only the local calendar date and require no exact wall-clock interpretation.

The migration fixture starts with a legacy four-column decision table containing two rows: one open row and one answered row without application evidence.
The migrator validates the complete `## Decisions` section, constructs one replacement containing the twelve-column header, separator, and both expanded rows, assigns stable `D1` and `D2` IDs in row order, and atomically replaces the note.
The replacement splices only the exact table span, treating CRLF, LF, and CR as the only Markdown row boundaries and preserving every outside-table character and line ending byte-for-byte.
A mixed-line-ending fixture with Unicode line and paragraph separators in `## Remaining work` proves that migration leaves both the prefix before the table and the suffix after it exactly unchanged.
After reopening the migrated note, both rows preserve their exact question, answer/source, disposition, and application-evidence values; the answered row appears in application work while the open row remains in pending inventory.
A malformed legacy row, mixed-width table, blank-line-separated trailing row, unbordered row, or pipe-free malformed text before the table header raises a corruption error before replacement, leaving the original bytes unchanged.
The same full-section validation applies to current-schema reads: pipe-free malformed text before the header is flagged, and a valid row placed after a blank line fails closed rather than disappearing from the parsed inventory.
A legacy fixture containing literal text such as `cache\new` and `cache\release` preserves those bytes through migration, re-encodes them in the current table, and reopens them exactly.
Aligned legacy headers, separators, and rows strip ordinary leading and trailing spaces or tabs before interpretation, so an `answered` disposition remains valid and appears in application work.
A legacy cell containing two backslashes before an escaped pipe treats only the final backslash as the pipe escape, preserving one literal backslash and one literal pipe through migration and reload.
Escaped pipes, backslashes, newlines, carriage returns, tabs, and meaningful boundary whitespace are rendered with the current table encoding and canonical cell-padding rules and parsed back exactly, so user wording such as `choose alpha | beta`, multiline instructions, and an instruction equal to two leading spaces plus `revisit` plus a trailing tab survive persisted restart round trips verbatim.

Rows with `2026-02-30`, an empty timezone, an invalid IANA timezone, or an unknown presentation state are returned as attention-required records.
Their original fields are unchanged, none becomes due, and none is manufactured into an answered, applied, withdrawn, or resolved decision.
An `answered` row without application evidence appears in application work rather than answer reminders, including when malformed deferral metadata also produces an attention item.
A persisted answered row with malformed `Deferral occurrence` text preserves its raw occurrence value and application facts, produces a row-level malformed-occurrence attention item, and does not prevent evaluation of a valid sibling row.
`applied`, `withdrawn`, and `resolved` rows do not resurface merely because their dates are in the past.

## Authenticated live qualification

Not run in this change.
The development conversation has no `HC_TERMINAL_ID` and cannot exercise an authenticated Resume or an enrolled ordinary factory pass.
A later qualification must record the task note before restart, the exact local date/timezone interpretation, the pre-presentation occurrence-keyed uncertain write with its attempt-specific locator, the visible due-question presentation, the post-output presented write and pass or transcript evidence, repeated-pass duplicate suppression, unresolved inventory visibility after presentation, uncertainty reconciliation, and the absence of board, dispatch, PR, merge, issue-close, or completion effects.
Without that evidence, the live rows in [acceptance](../ACCEPTANCE.md) and [the native feature map](../features/native.md) remain unrun.
