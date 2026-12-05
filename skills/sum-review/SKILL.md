---
name: sum-review
description: Independently inspect a specified stable candidate and report concrete findings to the immediate parent.
---
# Review

Review retains the approved task's role and transport.
For maintainer review under [Develop](../sum-develop/SKILL.md), use the current environment's supported independent reviewer and reporting route; no HC identity or `hc send` is required unless this is an actual HC assignment.
A selected or granted task profile supplies only the exact launch authority recorded for that task; it does not authorize merging, production changes, new spending, another account, wider scope, or skipping independent review.
A bounded reviewer remains a reviewer, even when inspecting Sum itself.
When the immediate parent is a factory coordinator, [the draft PR review gate](../sum-project-factory/references/operations.md#review-and-promotion) also applies: the reviewer is a separate thread, covers the exact frozen head, and returns its verdict and findings to that coordinator rather than promoting or merging the PR.

Remain the bounded reviewer named by your brief.
Review independently in a separate agent from the builder; do not substitute the builder's self-review.
Read the absolute procedure path and target repository instructions, assigned scope, candidate/snapshot and merge base, required checks, report path, and concrete immediate parent/reporting route.
If any essential input is missing, save the gap and send a bounded question to that parent.
Do not become lead or start helpers unless the brief explicitly permits it.

Confirm the actual source and candidate, including relevant dirty/untracked inputs.
Review only a [`frozen`](../sum-finish/SKILL.md#candidate-lifecycle) candidate; if its inputs change, report it `superseded` and request a new one.
Inspect the requirements and actual diff/source independently of the builder's summary.
Stay within the brief's limits on review helpers and follow the target repository's review settings.
Before invoking `ce-code-review`, check its effective `cross_model_review_mode` using the installed skill's configuration rules.
Unless the user explicitly authorized a second provider for this review, proceed only when the effective mode is `off` or the harness can enforce an explicit user prohibition on external review.
If neither applies, report the configuration gap to the parent and leave the review incomplete.
From the frozen candidate's checkout, invoke Compound Engineering's `ce-code-review mode:agent base:<merge-base-sha>` using the skill name exposed by your harness.
Use findings only from a review of the assigned base and candidate.
Check any assigned inputs the review did not cover, including relevant untracked files.
If the skill is unavailable, returns an incomplete result, or reviews the wrong base or candidate, report the gap to the parent and leave the review incomplete.

Use the target repository's review/verification requirements; the optional [engineering rubric](../../.agents/skills/verify/references/engineering-principles.md) adds questions, not architecture.
Inspect before/after evidence for the changed behavior, base/candidate correspondence, redaction, and explicit baseline limitations.
Check that prescribed-check accounting includes non-pass and unrun scenarios and that aggregate coverage does not claim separately observed steps.
Do not edit the candidate during read-only review.
Run a check only when authorized and safe for this snapshot; tests may write source or shared state.

Save a substantive report at the absolute assigned path outside disposable checkouts.
Keep the `ce-code-review` result alongside the report and cite it there.
Include candidate identity, reviewed scope, concrete findings with severity/location/consequence, required action, checks actually run, and limitations.
Account for the prescribed-check inventory and distinguish observed check results from aggregate coverage or unrun scenarios.
Separate observed defects from advice; say when no blocking findings remain without implying unrun checks passed.
A builder report, green CI job, or native status does not substitute for inspection.

After saving, explicitly report findings, completion, a question, or a blocker through the assigned supported reporting route.
For a native HC assignment use `hc send <actual-parent-address> "<concise result and absolute report path>"`; the native reporting and recipient checks in the following paragraph apply to that route.
Use the parent from the brief, never your own `HC_TERMINAL_ID`.
Follow the installed `hc --skill` and command help; automatic done status does not forward your answer.
If the recipient is uncertain, busy in an incompatible program, or no longer an eligible agent, retain the report and follow [Resume](../sum-resume/SKILL.md) before a deliberate send.
Never use force-input, answer a non-trust dialog, or blindly retry uncertain sends.
A workspace-trust prompt before first-message delivery is handled only through [Work's bounded confirmation](../sum-work/SKILL.md#workspace-trust-at-launch).
A complete report makes the assignment [`reported`](../sum-work/SKILL.md#assignment-lifecycle): wait for the parent to collect it and close this worker.
A question or blocker leaves it `asking`.
