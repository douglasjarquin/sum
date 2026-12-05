---
name: sum-resume
description: Inspect the task checkpoint, actual source, reports, and native recipients before continuing interrupted work, and give an observational catch-up or current-status view with pending decisions.
---
# Resume

Recover the approved role with the task, preserving explicit bounded helper assignments.
Sum maintainers resume through [Develop](../sum-develop/SKILL.md), using the current environment's supported tools and helper/reporting routes without initializing coordination or requiring HC identity.
An available HC installation does not change maintainer mode; an explicit new user task or role instruction can.
The source, report, evidence, and publication reconciliation below applies to every role; native-address inspection applies only to actual HC resources.

## Catch-up and status

Use this mode when the user asks "where are we?", "catch me up", "recap", "current status", or a similar question about existing work, including when they ask to "clear decisions".
It is a presentation of the existing recovery records, not a new command family, dashboard, service, task store, inbox, reminder ledger, action engine, automatic notification service, presentation framework, or authority path.
Keep the approved role exactly as recovered.

Choose the scope from the user's words:

- A saved or session recap is the default for "where are we?", "catch me up", and "recap".
  Use the compact recovery checkpoint, the relevant task-note details, factory `last-pass.md` when present, saved reports and evidence, and supported visible conversation.
  Label when each material fact was observed.
  Do not silently poll workers, terminals, GitHub, or other live sources for this scope.
  A note that recorded a worker as running earlier supports only "recorded as running at that time", never "is running now".
- A current-status request is a request to refresh status, using words such as "current", "live", "refresh", or "status" in context.
  Refresh only the relevant authorized sources through the existing role and HC rules, such as exact saved HC addresses with `hc get` or authorized PR and branch state when applicable.
  Maintainer mode uses the current environment without HC prerequisites; actual HC resources still use Work's native prerequisite before inspection or follow-up.
  Identify which sources were refreshed, and mark every unverified, missing, stale, or unavailable portion explicitly.
- Both scopes are strictly observational.
  They never authorize unrelated work, mutations, worker dispatches, factory enrollment, or expanded permissions, and they never block already-authorized independent work.
  Resume or a replacement worker inherits only still-valid authority for the same task, role, profile, account/context, repository, operation, and revisions; reselect or ask when that exact authority no longer applies.

A plain recap or status answer leaves every task note byte-for-byte unchanged, including every `Presentation state` and `Presentation evidence` field.
This read-only boundary holds even when the answer visibly includes a due, open, unpresented `pending` occurrence.
The answer may report that occurrence as data, but the report neither consumes nor confirms the ordinary reminder.
Occurrence-keyed `uncertain` and `presented` writes belong only to a separately authorized ordinary Resume or factory pass under [the decision-deferral contract](../../docs/decision-deferrals.md).
An explicit decision-clearing request authorizes only the decision-record update described below.

Keep the answer concise and bounded in four sections with these exact headings:

1. `Needs your decision`
2. `Finished`
3. `In progress`
4. `Next / deferred`

Under `Needs your decision`, include unresolved choices, approvals, due unresolved deferrals, and blockers that actually require the user.
Under `Finished`, include completed outcomes with relevant full PR URLs or report links and accurate delivery state.
Under `In progress`, include active work with its freshly checked state when available or its last-confirmed state and observation timestamp.
Under `Next / deferred`, include eligible next work and items waiting on a dependency or future revisit date.
Use a meaningful empty state such as "nothing needs your decision" only when the inspected coverage supports it.
Missing files, stale or unavailable sources, incomplete board coverage, and a compacted-away recap boundary produce explicit uncertainty instead of a false empty state.
Disclose omitted coverage with exact pointers rather than bulk-loading all history.

Preserve provenance in every section.
Distinguish a worker claim, a checked candidate, a ready PR, and a merged outcome.
Never describe a ready PR as merged, and never describe an incomplete review, incomplete check, or missing or lost report as completed work.
Include the relevant full PR URL when known.
Missing or stale files, incomplete board coverage, and unavailable live observations remain explicit unknowns.

Build the decision inventory from existing explicit task-note and factory records plus supported visible conversation.
An unrelated later user message or a completed investigation never silently settles an older unanswered question.
Deduplicate repeated references to the same decision by `Decision ID` and task identity when available so one unanswered decision appears exactly once, while distinct questions remain distinct.
Never invent missing answers or resolve contradictions by presentation; surface contradictions honestly.
Keep an answered-but-unapplied decision in remaining application work under `In progress` or `Next / deferred`, never as a repeated question under `Needs your decision`.
If context compaction or loss removed the exact recap boundary, state that uncertainty and summarize only supported facts.

Consume dated deferral fields as data owned by [the decision-deferral contract](../../docs/decision-deferrals.md); do not implement another date parser or reminder policy here.
Future-deferred decisions belong under `Next / deferred`.
Due unresolved decisions belong under `Needs your decision` with their context, original deferral details, and options.
A due occurrence still in `pending` is included there as recorded while its note bytes and presentation state remain unchanged in a plain catch-up/status answer.
Already-presented unanswered decisions remain discoverable without claiming they were answered, while following the contract's duplicate-suppression and `uncertain` or corrupt reconciliation rules.
Uncertain or corrupt presentation state remains visible for reconciliation rather than being silently dropped.
A legacy four-column task note without deferral columns remains fully usable.

A plain catch-up or status request stays a concise answer and never becomes a mandatory blocking interview.
Only when the user explicitly asks for help clearing decisions, such as "let's clear pending decisions" or "walk me through open decisions", present one eligible unresolved choice at a time with its context, options, and recommendation, then wait for the user's answer before moving to the next.
Future deferrals stay deferred during that clearing session.
Offer `uncertain` presentations for reconciliation through [the decision-deferral contract](../../docs/decision-deferrals.md) before deciding whether the underlying question is eligible for a fresh presentation.
Only the task-note owner may record an actual answer under the ownership rule below: update `Actual answer and source`, set `Disposition: answered`, and leave `Application evidence` empty until real application is confirmed.
Never equate a recorded answer with proof of application, and never perform an unauthorized action merely because an answer was recorded.

## Bounded initial read

Read in this order before taking action:

1. The note's compact recovery checkpoint, when present.
2. The current task, candidate, and decision details it identifies as relevant.
3. Only the specific saved reports, evidence, and live checks needed for the exact next action.

A legacy note without the compact recovery checkpoint remains fully usable.
Apply the same order to its existing goal, source, decision, and remaining-work details instead of treating the note as invalid.
Reconcile it through this procedure and add the checkpoint when next updating the note.
The checkpoint is an index to current claims and evidence, not proof of success or authority.
Never bulk-load all history, reports, or factory records merely because work resumed.
Preserving long decision and attempt history does not require reading it all; open only the entries needed to reconcile the next action.
When active work is too large for one view, disclose the extent and page into the relevant records rather than silently omitting an unresolved effect or human decision.
There is no token-budget engine.

Recover the approved scope through that bounded read before taking action.
Inspect actual Git branch/worktree/status and candidate content, saved reports, required command output, open questions, actual answers, and whether each answer was applied.
Evaluate dated decision deferrals in the decision rows using [the decision-deferral contract](../../docs/decision-deferrals.md) during ordinary Resume recovery rather than a plain catch-up/status answer.
Keep future deferrals out of immediate attention, surface eligible open decisions with their underlying question, context, original deferral details, and options, suppress only confirmed duplicate presentation of the same occurrence, treat a due `pending` row with current-occurrence `presented` or unresolved `uncertain` evidence as reconciliation rather than a fresh reminder, and preserve uncertain or corrupt presentation state for reconciliation.
Before surfacing an eligible open decision with no such current-occurrence evidence in that ordinary recovery, atomically record an occurrence-keyed `uncertain` attempt and evidence locator in the task note, with the locator unique to that attempt within the occurrence (for example an attempt fragment in a shared transcript); after confirmed visible output, atomically update that occurrence to `presented` with the same locator.
When resuming into an `uncertain` occurrence, reconcile that locator before retrying: confirmed visibility upgrades to `presented`, conclusive non-visibility settles that attempt as occurrence-qualified `absent` evidence and returns the occurrence to `pending`, and inconclusive evidence remains visibly uncertain without a repeated reminder.
A deferral never supplies an answer, application evidence, authority, or completion.
Preserve all unfinished work.
A remembered address, terminal name, report, or old commit is a clue, not current authority or proof of completion.
A missing or stale checkpoint, report, address, or evidence pointer is a visible recovery gap.
Reconcile the targeted actual state before dependent action rather than guessing completion.

For actual HC operations, use the installed `hc --skill` and relevant help.
Before native HC delegation or follow-up, apply [Work's native prerequisite](../sum-work/SKILL.md#native-prerequisite).
Do not address an empty target, fabricate HC identity, map an old TUI pane to HC, or import an arbitrary foreign PTY.
Inspect exact saved native addresses with `hc get` and relevant output/status to establish the current program, parent relationship, task, and eligible recipient.
The same address may now run a shell or a different conversation.
HC keep recovery restores a shell, not an agent session; exiting an agent to a shell need not end its children.

Reconcile what actually exists before launching or sending anything:

- Reconcile active, possibly live, uncertain, and action-relevant helper attempts through their [assignment state](../sum-work/SKILL.md#assignment-lifecycle) and the [candidate state](../sum-finish/SKILL.md#candidate-lifecycle), and take the legal next move.
- Expand into historical helper rows only when identifying those attempts or resolving stale or missing evidence requires it.
- Compare the recorded candidate identity with the actual inputs and published head; a difference makes it `superseded`.
- Inspect the actual PR head/body and publication receipts before resuming delivery; an uncertain edit must be reconciled before republishing.
  For a factory-registered PR, apply [terminal-event reconciliation](../sum-project-factory/references/operations.md#terminal-events-and-refill) before repeating merge accounting, refill, cleanup, or closure recovery.
- A completed report is a claim to inspect against the actual attempt, candidate, and required checks.
  If the report is valid and its notice was missed, record that under Work's `reported` transition and collect it once.
- If the turn ended without a final report, preserve the checkpoint and reconcile the worktree, saved proof, and any pushed head before resuming.
  If the original assignment can receive follow-up, resume from its last confirmed effect.
  Otherwise, settle that attempt and confirm that no writer remains before assigning a replacement on the preserved worktree.
  If ownership, quiescence, or a remote effect remains uncertain, keep the attempt unresolved and record the blocker.
- An uncertain launch, push, publication, or send may have succeeded; inspect native state, Git refs, publication receipts, output, and reports instead of blind duplication.
- An absent, incompatible, failed, timed-out, malformed, or inaccessible `sum-route` response is helper unavailability under [the routing fallback contract](../../docs/routing.md#helper-states-and-usable-fallback), never evidence that no worker exists or that an admission can be released.
- When a compatible helper is needed to inspect routing or admission state during resume, use the same bounded canonical invocation contract in [template routing](../../docs/routing.md#bounded-helper-invocation); never resolve or invoke another `sum-route` path.
  Query one exact attempt with `reservations --reservation-id`, or use deterministic `--after`/`--limit` paging for a larger store, rather than depending on an unbounded aggregate response.
  Reconcile the actual reservation files, terminal, report, and remote effects before capacity accounting or retry.
- A message wake may precede actual incoming input; wait for the input rather than scraping it from the wait result.
- A timeout, busy/blocked status, or returned shell is not success or a reason to force input through a dialog.
  Before first-message delivery, workspace trust may be confirmed only through [Work's bounded procedure](../sum-work/SKILL.md#workspace-trust-at-launch).

### Failed or exhausted helper handoff

Use the typed outcomes in [template routing](../../docs/routing.md#worker-recovery-evaluation) rather than inventing another lifecycle engine.
`sum-route recover` only evaluates frozen structured evidence; Resume remains responsible for establishing that evidence from real state.
Automatic recovery applies only to future helper launches and recoverable helper handoffs.
Recovery of an exhausted live lead remains an explicit native Resume operation and is not automatic lead replacement.

For `ambiguous-launch`, inspect the exact saved native address with `hc get`, relevant status/output, the expected report path, and the actual worktree before any retry, replacement, reservation release, or repeated external action.
A native address is a current observation, never a permanent Thread ID.
Bind the observation to the expected program, immediate parent, assignment identity, worktree, and report/candidate evidence before relying on it.
Never adopt an unrelated terminal or infer non-start or completion from elapsed time or an absent notification.

For `confirmed-native-quota-refusal` or `settled-worker-failure`, first establish whether the previous worker still writes the checkout.
When partial work exists, save the compact recovery checkpoint, or the existing durable task-note equivalent until that checkpoint contract is available, before replacement.
Preserve scope, decisions, branch/worktree, candidate head, evidence, unfinished effects, externally visible actions, and next action.
Confirm quiescence and reconcile or release the admission reservation explicitly before a replacement uses the preserved worktree.
If those facts cannot be established, keep the dependent step blocked and continue unrelated authorized work.

Launch a replacement only from a fresh bounded brief grounded in the checkpoint and actual repository state.
Preserve the immediate parent, independent reviewer boundary, permission boundary, authorized account/context constraints, report route, and user merge/adoption authority.
Record planned route/account/context from the embedded real selector decision separately from observed replacement launch or runtime identity.
Never copy planned selector values into observed facts; unknown observed account/context identity remains unknown rather than invented.
Recheck prior pushes, PR edits, comments, deployments, or other externally visible actions before replaying any of them.
Record why the route changed and exactly which remaining work was assigned.

`unavailable-meter` and `auth-or-trust-problem` do not justify replacement by themselves.
A meter outage is missing evidence, not exhaustion or sign-out.
An authentication problem or a trust gate outside the bounded approved-workspace confirmation returns to the operator without bypassing the gate.
In the observational catch-up view, present the selected route, latest supported state, unresolved handoff, and blockers as ordinary task evidence; the view itself performs no recovery mutation.

If the parent/report destination no longer hosts the intended active eligible agent, keep the report and deliberately reestablish the recipient before sending.
Recovering an existing report does not transfer a live helper's parentage or cleanup authority.
Do not type task instructions into a remembered shell or automatically restore an agent session.
Ask the user only for essential missing authority or information; record the question and actual answer in the note.
For a deferred question, include the unresolved decision in the pending-decision inventory even when its confirmed presentation suppresses a duplicate reminder.
Restart no shared core, seize no foreign terminal, and implement no collector, replay loop, mailbox, or return service.

In the operational workflow, the lead resumes coordination: brief a native worker, steer an unfinished verified helper, deliberately relaunch after conclusive resolution, inspect saved results, or report a prerequisite/blocker.
Investigation, implementation, verification, and CI remain operational worker assignments after recovery.
Maintainers may resume that work directly or use supported helpers without an HC detour.
A bounded worker may resume its own unfinished assignment; reading this procedure does not promote it to lead.
Record the actual result and next action in the note.
Before an intentional reset or handoff under the agent's control, use [Work's controlled checkpoint](../sum-work/SKILL.md#checkpoint-before-a-controlled-handoff).
Only the task-note owner replaces the task note.
A bounded helper never edits or replaces the parent's task note.
It writes confirmed effects, each uncertain external attempt together with the exact target, recipient, or receipt to check before repeating it, the unfinished next step, and any unsaved-information disclosure to its assigned report, then sends that report pointer to its immediate parent.
If a controlled checkpoint is missing or incomplete, treat the gap as a recovery limitation and reconcile actual state rather than assuming a crash ran it.
Use [Finish](../sum-finish/SKILL.md) for final delivery.
