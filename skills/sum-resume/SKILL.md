---
name: sum-resume
description: Inspect the task checkpoint, actual source, reports, and native recipients before continuing interrupted work.
---
# Resume

Recover the approved role with the task, preserving explicit bounded helper assignments.
Sum maintainers resume through [Develop](../sum-develop/SKILL.md), using the current environment's supported tools and helper/reporting routes without initializing coordination or requiring HC identity.
An available HC installation does not change maintainer mode; an explicit new user task or role instruction can.
The source, report, evidence, and publication reconciliation below applies to every role; native-address inspection applies only to actual HC resources.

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
Evaluate dated decision deferrals in the decision rows using [the decision-deferral contract](../../docs/decision-deferrals.md).
Keep future deferrals out of immediate attention, surface eligible open decisions with their underlying question, context, original deferral details, and options, suppress only confirmed duplicate presentation of the same occurrence, treat a due `pending` row with current-occurrence `presented` or unresolved `uncertain` evidence as reconciliation rather than a fresh reminder, and preserve uncertain or corrupt presentation state for reconciliation.
Before surfacing an eligible open decision with no such current-occurrence evidence, atomically record an occurrence-keyed `uncertain` attempt and evidence locator in the task note, with the locator unique to that attempt within the occurrence (for example an attempt fragment in a shared transcript); after confirmed visible output, atomically update that occurrence to `presented` with the same locator.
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
- A completed report is a claim to inspect against the actual attempt, candidate, and required checks.
  If the report is valid and its notice was missed, record that under Work's `reported` transition and collect it once.
- If the turn ended without a final report, preserve the checkpoint and reconcile the worktree, saved proof, and any pushed head before resuming.
  If the original assignment can receive follow-up, resume from its last confirmed effect.
  Otherwise, settle that attempt and confirm that no writer remains before assigning a replacement on the preserved worktree.
  If ownership, quiescence, or a remote effect remains uncertain, keep the attempt unresolved and record the blocker.
- An uncertain launch, push, publication, or send may have succeeded; inspect native state, Git refs, publication receipts, output, and reports instead of blind duplication.
- A message wake may precede actual incoming input; wait for the input rather than scraping it from the wait result.
- A timeout, busy/blocked status, or returned shell is not success or a reason to force input through a dialog.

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
