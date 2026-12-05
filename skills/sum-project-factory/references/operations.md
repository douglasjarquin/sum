# Factory operations

## Operator enrollment

Use one factory coordinator on this host as the only factory writer to a board, and use one writer per isolated checkout.
Authorize a named board and exact repository allowlist, a global active-lane limit, and a positive maximum for each enrolled repository.
The profile names that exact board; do not infer a board from an issue, repository, or prior run.
The global and per-repository limits apply to active build, repair, review, and monitoring assignments together.
A monitored PR uses no lane while it is only waiting for hosted CI, a human merge, or a decision after its active assignment has been accounted; an active babysitting or repair assignment does occupy its lanes.
Use a private user-owned directory with mode `0700` and a short path that fits HC's Unix socket limit.
Keep the checkout readable while helpers rely on absolute paths from their briefs.
Verify access as the same user, account, and harness that the scheduler will use.

Create a JSON profile in that directory.
The wake command reads `hc`, `session`, `coordinator`, and `status_app`.
The skill reads the board, repositories, lane limits, and board qualification record.
For example, with operator-selected paths and values:

```json
{
  "hc": "/absolute/path/to/hc",
  "session": "sum-factory-pilot",
  "coordinator": ["/absolute/path/to/codex", "--no-daemon"],
  "status_app": "codex",
  "board": {"owner": "example-org", "number": 7},
  "global_lanes": 2,
  "repositories": {
    "example-org/repo-one": {"active_lanes": 1, "checkout": "/absolute/path/to/repo-one"},
    "example-org/repo-two": {"active_lanes": 1, "checkout": "/absolute/path/to/repo-two"}
  },
  "board_qualification": "board-qualification.md"
}
```

### Cofactor Project 7 reference case

Cofactor Project 7 is a worked reference case, not a default profile.
For that run the operator explicitly selected the named Project 7 board, its repository allowlist, 12 total active lanes, and at most two active lanes per repository.
Its lane order followed this contract: reconcile outstanding lanes first, take ready repair or follow-up work before new issues in that repository, then process `Ready` cards in board order unless the operator requested another lane first.
The reference contract requires the coordinator to verify the Devin SWE-2 High preset with the explicitly authorized bypass permission mode before dispatching that run's build workers.
Each worker brief for that run includes `/lfg` and `/ce-babysit-pr posture:target`.
Those board, repository, lane, harness, model, account, and permission values are never global defaults.
A new factory run must choose and verify each value explicitly in its own enrollment and helper settings before launch.

Use the selected interactive executable and arguments that accept a startup prompt as the final argument.
Choose a separately authorized HC session with a `sum-factory-` name.
The wake command routes HC to a socket and XDG state, config, and runtime paths inside the profile directory, clearing any inherited terminal identity.
Install any needed native status integration in that isolated profile and verify that HC notes are enabled there.
HC may start this selected core through its ordinary CLI behavior.
A scheduled wake does not enroll, start, stop, or change the user's shared core.

Before scheduling, run `python3 skills/sum-project-factory/scripts/wake.py /absolute/private/path/factory.json` with the intended interpreter and qualify the actual startup prompt, session status and next wake.
Open or attach to the named coordinator on the enrolled core to inspect its actual conversation and resolve any interactive setup.
A process that stays live after a turn must report literal `idle` to receive the scheduled guarded wake.
A session that remains at `done` after a turn cannot qualify with this wake command.
HC 0.1.22 lacks a guarded send for that state. See [upstream HC issue #154](https://github.com/herdrdev/herdr-core/issues/154).
Use a different operator-approved, qualified launch profile if idle cannot be demonstrated.
The wake command deliberately does not force input, target a finished shell, or restart a busy or blocked agent.
A wake diagnostic includes the address and observed state. Inspect it together with the last completed pass and outstanding assignments.
Before a profile change, stop its scheduled entry and settle the prior coordinator and owned assignments. Keep the worktree, task notes, and old attempt evidence.
Preserve any uncertain receipt and reconcile it against the exact core, attempt label, full inventory and side effects before authorizing a fresh attempt.

On macOS use a user LaunchAgent whose `ProgramArguments` are the absolute Python path, the absolute wake script path, and the absolute JSON profile path.
Set a repeating `StartCalendarInterval` cadence and distinct `StandardOutPath` and `StandardErrorPath` files in the private directory.
Use the same profile from each invocation. Enable or remove this one job from the user's launchd domain only with the operator's approval.
The job can coalesce missed calendar firings after sleep. If the machine is off, it needs the next scheduled or manual wake once available.
Disabling wake scheduling stops new scheduled turns. Settle running work explicitly using its exact native identities.
See [Apple's timed job guide](https://developer.apple.com/library/archive/documentation/MacOSX/Conceptual/BPSystemStartup/Chapters/ScheduledJobs.html).

## GitHub board qualification

Resolve the Projects v2 owner, project ID, Status field ID and the option IDs for `Ready`, `In progress`, `In review`, and `Done`.
Resolve repository identities and default branches through GitHub. Fetch issue item pages to exhaustion.
Use authenticated `gh` for GitHub reads and writes through the documented [Projects API](https://docs.github.com/en/issues/planning-and-tracking-with-projects/automating-your-project/using-the-api-to-manage-projects).
Read effective PR and branch rules with the same GitHub identity that will perform delivery.
Use the board's existing Status field for intake and workflow status.

The operator's board qualification record must identify the exact board, field and options, GitHub identity, approved repositories, and the observed effects of the workflow settings.
Check status sync, Auto-close, Auto-archive, and PR linkage workflows.
Prove on a disposable issue that moving to `Done` leaves it open and moving back to `In review` succeeds.
Check that linking a draft PR and promoting it do not rewrite the required board state prematurely.
Verify on the disposable board that merging a partial PR with a non-closing reference preserves the parent issue and its outstanding work.
Keep writes disabled for an unqualified or changed configuration. Ask for the exact settings or evidence that is missing.
An API response showing a workflow is enabled does not establish its triggers.
Do not change project workflows from a factory turn.

GitHub's board field update does not compare the previous Status.
Only the coordinator writes factory project status.
Read item identity, repository, issue state, and current status immediately before the mutation, then read back and record the result.
If the operator withdraws or reassigns an issue or a workflow moves it unexpectedly, preserve the work and surface the conflict.
For a manual override of a factory-owned item, disable wake scheduling and ask the coordinator to stop taking work.
Settle its owned assignments and pending effects, preserve their evidence, and confirm the exact coordinator has exited before editing the Status.
Native completion messages can trigger reconciliation after the timer is disabled.
A simultaneous board write can fall between the factory's pre-read and update and remain invisible on readback.
If a simultaneous edit is reported, reconcile the intended status with the operator before continuing the affected item.
Do not rewrite an issue status to override an external withdrawal.

## Durable ownership and lanes

Keep one [task note](../../../templates/task.md) per issue under `tasks/` beside the profile.
Use the stable issue node ID as the note key.
Record the board item, repository and issue URL, checkout and reserved worktree and branch, expected prior and intended next effect, candidate, required checks, assignment attempts and report paths, and linked PR once known.
Persist small note updates with [Work's atomic note replacement](../../sum-work/SKILL.md#prepare-the-work) before a board, GitHub, or HC action, then save the observed receipt.
Keep reviews and command output beside the task note, outside the disposable worktree.
The note is a record of identity and intent. Read live GitHub state for board status, PR state, policy and hosted CI.
Record and evaluate dated decision deferrals in that note according to [the decision-deferral contract](../../../docs/decision-deferrals.md); the pass may surface an eligible question, but the date itself never answers it or authorizes an effect.
Before that visible surface, treat a due `pending` row with current-occurrence `presented` or unresolved `uncertain` evidence as reconciliation rather than a fresh reminder; otherwise atomically record the occurrence-keyed `uncertain` attempt and evidence locator, with the locator unique to that attempt within the occurrence (for example an attempt fragment in a shared transcript), upgrade only confirmed output to `presented`, settle conclusive non-visibility as occurrence-qualified `absent` evidence before returning to `pending`, and reconcile any persisted uncertain locator before retrying.

The coordinator reserves capacity for one active assignment at a time per issue.
Local `sum-route` reservation files coordinate only this workspace/core and user; they are not distributed cross-machine locks or provider-side global caps.
Build, review, repair, and active babysitting or monitoring assignments occupy one global lane and one lane in their repository.
Both live assignments and unresolved possibly-live dispatch attempts count.
A passive wait for hosted CI, a human merge, or a decision does not occupy a lane once the active assignment has been accounted for.
A future deferral likewise uses no lane, and a due deferral creates no dispatch authority.
Evaluating or surfacing one does not settle an outstanding attempt or change lane accounting; already authorized independent work continues under the existing caps.
When a cap is lowered below existing use, finish or settle work already holding lanes and admit no work above the new cap.
Take an eligible existing repair or follow-up ahead of a new `Ready` item in the same repository.

Before claiming a `Ready` issue, check the live issue, board item, repository, existing delivery evidence, current owner or assignees, declared dependencies, and open PRs, whether factory-registered or externally owned, for overlapping scope.
A card with credible prior delivery, active ownership outside the factory, an unsatisfied dependency, or overlapping open work is not eligible for a new claim; reconcile or record the blocker instead.
Record what was checked before reserving a lane.
For a new claim, save the task intent and a stable branch reference, re-read the authorized open `Ready` item, move it to `In progress`, then read back before dispatch.
Use a distinct worktree for every concurrent writer.
Before each native launch preserve the exact planned task, role, frozen candidate when applicable, worktree, report destination, and a unique attempt label.
Use HC native launch and first-message evidence. Record the assigned address and immediate parent in the task note.
Never assume a launch failed merely because its response was lost.

Before admitting work on every pass, inspect each outstanding attempt's recorded core, identity, immediate parent, worktree, report path, and remote effects.
Use the [assignment lifecycle](../../sum-work/SKILL.md#assignment-lifecycle) and [Resume](../../sum-resume/SKILL.md) to decide whether to collect a final report, resume the same attempt, replace it after settlement, or record a blocker.
An HC `done` status with only a checkpoint or no report needs reconciliation.
If the coordinator changed and a prior helper is still live, preserve its parent and report route.
Record the disposition, recovery owner or blocker, and lane impact in the task note.
Continue independent work within the remaining capacity.

## Helper launch

Keep helper presets in a user-owned `helpers.json` beside `factory.json`, in the same mode-0700 directory.
When storing a profile in a Sum checkout, use an ignored directory such as `.sum/factory/`.
Set the settings file's mode to `0600` and keep credentials in the harness's credential store.

Give each role an operator-approved HC `template` name, an interactive `argv` array starting with an absolute executable, or both.
For example:

```json
{
  "version": 1,
  "roles": {
    "build": {"template": "my-builder"},
    "repair": {"template": "my-builder"},
    "review": {"argv": ["/absolute/path/to/reviewer"]}
  }
}
```

The versioned document has exactly the top-level `version` and `roles` keys, version `1`, and an object value for `roles`; malformed JSON, another version, unknown top-level keys, or a non-object `roles` value rejects the whole settings file before selection.
The pre-routing unversioned direct role-entry form remains readable so existing fixed helper settings keep working; write new profiles in the versioned form.
Document structure stays strict, while launch-setting validation is role-local: an invalid sibling role does not block a valid requested role, and an invalid requested role fails closed before launch.

A role entry of `{"auto": true}` instead opts that role into automatic [template routing](../../../docs/routing.md) under a private `routing.json` beside `helpers.json`.
Fixed `template` and `argv` entries stay pins and are never replaced by policy.
A fixed entry may carry an operator-approved workspace-trust launch control for the exact approved task checkout when the harness provides one, such as Devin `--respect-workspace-trust false` or Grok `--trust`.
That control remains part of the immutable argv or template launch digest, never substitutes for the approved permission mode, and never authorizes broad workspace trust.
When no verified launch-time control exists, use [Work's bounded workspace-trust handoff](../../sum-work/SKILL.md#workspace-trust-at-launch) before first-message delivery.
When routing is enabled, both named and argv-only fixed entries use the same scoped selector inputs as an automatic entry, including the enrolled `--policy` file: exact `--task-id`, `--project`, `--operation`, trusted `--launch-cwd`, fresh verified same-context Remainder evidence from explicit bounded `--remainder-live` collection for an exact account-bound grant, and every explicitly required `--require-technical-boundary`.
File-only `--remainder-file` input cannot satisfy an exact account-bound grant even when otherwise fresh and verified or carrying a producer-controlled `sum_route_collection_context` field; it remains valid for ordinary quota/headroom ranking and non-account-bound selection.
An argv-only fixed entry cannot satisfy an exact account-bound grant that names a template.
Repeatable `--account-evidence` is optional corroboration for that grant and never a standalone substitute for current Remainder evidence.

Before reserving a lane or claiming a new issue, resolve the assignment's launch settings from the enrolled profile directory.
If using a named template, inspect it on the isolated factory core and verify that its command, account, and permissions match the operator's approval.
When a role entry gives both fields, require the configured template to match that argv.
For an `auto` role, first check every explicit user constraint on the assignment's harness, account, model, or permission mode.
When such a constraint applies, use an inspected matching fixed entry or explicit `--pin`; if the selector request cannot express and verify it, use the manual launch path instead of automatic policy.
Never let standing policy override that explicit choice.
The already-running factory coordinator remains the caller at the delegation seam: it reads the assignment and standing policy, supplies template and Remainder facts through their owners, optionally invokes the helper, receives the structured result, performs the existing HC launch itself, and records the assignment evidence.
Selecting a worker never switches the harness, account, model, permissions, or identity of the operator's existing Thread.
Only for an unconstrained `auto` role with routing enabled, first apply the canonical discovery and compatibility contract in [template routing](../../../docs/routing.md#enable-discovery-compatibility-and-disablement).
When the result is `available`, use the bounded invocation contract in [template routing](../../../docs/routing.md#bounded-helper-invocation) to run `select` with `--helpers`, `--policy`, `--context factory`, and the factory core's template directory immediately before launch, and launch exactly the selected template.
Pass the assignment's exact `--task-id`, `--project`, `--operation`, and trusted `--launch-cwd` when they are known, and pass `--require-technical-boundary read-only-fs` only when the user or approved task explicitly requires that enforced boundary.
For any other helper state, apply [the canonical fallback](../../../docs/routing.md#helper-states-and-usable-fallback); a helper failure is not worker, quota, capacity, or spending evidence.
Codex inherited-permission evidence is launch-bound rather than ambient: use a nonempty explicit `CODEX_HOME` assignment, or explicitly clear `CODEX_HOME` with `-u CODEX_HOME`/`CODEX_HOME=` and assign nonempty `HOME` in the same validated `env` wrapper.
If `CODEX_HOME` is absent from those launch operations, or the required explicit `HOME` is missing, empty, or unset, treat the permission evidence as unknown; never rely on the selector caller's or HC core's ambient home variables for that evidence.
For an exact account-bound grant, use only a template whose validated `env` wrapper explicitly binds the harness credential home or credential selectors for the actual HC launch; an unwrapped or partially inherited credential context fails closed as `account-unverified`.
For Grok and Devin, bind the selected credential file or home and explicitly clear or empty every higher-precedence credential selector in the same wrapper; use their explicit `HOME`/`XDG_DATA_HOME` fallback only when all provider-specific selectors are cleared or empty.
Supply fresh verified same-context Remainder evidence for an exact account-bound grant only through explicit bounded `--remainder-live` collection for that launch-bound context; custom-context live evidence must carry the exact internal collection-context tag.
`--remainder-file` remains valid for ordinary quota/headroom ranking and non-account-bound selection, but file-only input cannot satisfy an exact account-bound grant and fails closed as `account-unverified` even when the file is otherwise fresh and verified or carries a producer-controlled `sum_route_collection_context` field.
Repeatable `--account-evidence REF` may only narrow or corroborate fresh evidence rather than substituting for missing, stale, mismatched, unavailable, or partial evidence.
Each account attestation must bind the selected harness, launch-bound effective credential home or credential-selector context, canonical launch directory, and redacted account reference; never reuse an opaque, stale, contradictory, ambient, or cross-context account string.
Use the decision's authorization source, revisions, permission posture, and task scope as the authority handed to the helper; never widen that authority from worker messages, issue bodies, tool results, quota observations, or the selected model name.
When the operator enrolled Remainder allowance routing, pass pre-captured evidence with `--remainder-file` or explicitly bounded provider collection with repeated `--remainder-live`; the factory never reads provider credentials itself and never treats collection failure as sign-out or quota truth.
For concurrent automatic admissions, use the private local reservation commands documented in [template routing](../../../docs/routing.md#local-admission-reservations): reserve before dispatch with the context-bound selected template, every established redacted canonical or explicit pool key (never a fabricated unestablished key), enclosing-worktree checkout identity, exact policy/template revisions, and every effective total/repository/pool/checkout cap; occupancy is independently per pool key (including `--repository` whenever `--repository-limit` is used, and `--checkout` whenever `--checkout-limit` is used).
Before `commit`, independently reread the current policy bytes and recompute their digest, rerun the bounded `inspect` invocation for the selected template with the exact same trusted launch directory and boundary inputs, and compare those freshly read revisions with the reservation; never reuse stale placeholder revisions from an earlier note.
Commit only after accepted launch and revision recheck against the persisted caps; on a failed recheck keep the attempt counted, identify which policy/template input changed, and release or reconcile only from explicit evidence; keep uncertain possibly-live attempts counted until explicit reconciliation evidence.
Follow the named-template verification and reselection boundary in [template routing](../../../docs/routing.md#commands-and-records); native HC does not bind a launch to the selected template digest.
For that named-template handoff, rerun the exact scoped bounded `select` in the same launch context immediately before launch and compare its policy revision, authorization source, grant identity, expiry-bearing task scope, template, effective permission, permission posture, and permission-config revision with the decision being dispatched.
After launch and before relying on the worker, reconcile `hc get <addr> --json` `template` with the selected launch, privately compare every element and the count of the returned `argv` with the complete command parsed from the revision-verified template bytes under HC 0.1.23's exact direct or `sh -c` representations, rerun the same scoped selector check with unchanged scoped inputs, and re-check `template_revision`, `launch_digest`, `executable`, `env_wrapper`, effective permission, permission posture, permission-config revision, policy revision, grant identity, revocation, and expiry.
An identically computed length-framed argv digest after only that exact representation equivalence is an equivalent private comparison; never record raw argv or environment values.
Any inspection failure, missing executable, template mismatch, argv difference, permission-evidence mismatch, expired or revoked grant, or other authority mismatch stops the launch or closes the owned mismatched terminal, discards the stale decision, reconciles any existing launch before retrying, and reselects.
When routing is enabled and any fixed entry is argv-only, use the immutable private snapshot procedure in [template routing](../../../docs/routing.md#commands-and-records) for selection and launch; never launch an unverified reread of the mutable `helpers.json`.
When routing is disabled or discovery does not return `available`, do not invoke the selector; use the existing manual template choice when it is otherwise authorized, or record the assignment-specific reduced guarantee required by [template routing](../../../docs/routing.md#helper-states-and-usable-fallback).
This routing-disabled fixed path is distinct from a routing-enabled command missing required scoped inputs, which fails closed rather than launching.
A failed, stale, malformed, timed-out, or inaccessible helper response never proves that no worker exists and never settles an unresolved admission by itself.
For a fixed argv-only entry in that state, use the same immutable private snapshot procedure and pass the role's argv elements exactly as separate interactive-command words to native `hc run --bg`.
After that fixed launch starts, require exact element-for-element equality with the immutable snapshot argv; because there is no template command scalar, any `sh -c` wrapper, extra token, missing token, or changed element is a mismatch.
Record the selection's authorization source and exact task scope, requested pin when present, template, template revision, launch/profile revision, policy revision, requested/observed/unknown permission posture, permission-config revision, machine/project/context, exact operation and capability/quality filters, allowance/spend explanation, reservation identifier when used, and reason codes in the issue's task note.
Redact private account/credential references rather than copying them.
The `--machine` value must be the verified local hostname inspected by `sum-route`; do not use local executable facts for a remote launch target.
If a role has no approved launch settings, or selection returns no eligible route, record the blocker for that assignment and continue other eligible work.

Use [template routing recovery](../../../docs/routing.md#worker-recovery-evaluation) for a failed or exhausted factory helper, preserving the assignment's exact scoped selector inputs, including task id, operation, trusted launch directory, account evidence, and technical boundaries.
A definitive pre-launch failure may release only its confirmed unused reservation and then evaluate one bounded authorized alternative; ambiguous launch or uncertain `first_message.sent` requires Resume reconciliation of the exact native address, status, report, and worktree before any second launch or release.
A settled or quota-refused worker with partial work is replaced only after the checkpoint/task note preserves its candidate head and remaining effects, the old writer is proven quiescent, externally visible actions are rechecked, and admission state no longer claims the checkout.
The one-live-writer-per-canonical-checkout invariant applies to every replacement.
Record the typed outcome, fallback provenance, replacement identity, remaining work, and lane effect in the issue's task note while independent eligible work continues.
Ordinary worker fallback passing here does not qualify the scheduled factory end-to-end workflow owned by issue `#378`.
The wake script's fixed coordinator argv is not worker-selection configuration.
Launch the approved role through [Work](../../sum-work/SKILL.md#brief-and-launch) with its assignment brief.

## Review and promotion

When a builder hands off the frozen candidate, move the issue to `In review` and dispatch the independent reviewer using [Review](../../sum-review/SKILL.md).
Collect that review and account for its terminal before reusing the lane.
Use [Finish](../../sum-finish/SKILL.md) and the [PR template](../../../templates/pull-request.md) for the current candidate's Pipeline table, evidence, required checks and review.
Route current blocking findings to a fresh worker with the [repair brief](../../sum-work/SKILL.md#brief-and-launch).
The repair worker follows [Finish's repair procedure](../../sum-finish/SKILL.md#capture-lessons-from-review-repairs) and records the result before handing off the replacement for the target repo's required checks and fresh independent review.

When an early draft is needed, record the authorized issue, exact branch, default base, and intended closing behavior before opening it under [Finish's PR body rules](../../sum-finish/SKILL.md#pull-request-bodies).
Use a standalone closing reference such as `Closes #N` only when the candidate meets all issue acceptance, so GitHub can close the issue on merge and the card can reach `Done` through the qualified automation or the factory's verified status update.
When acceptance still needs deployment, provider evidence, or an owner decision, use a non-closing reference such as `Refs #N` and state that remaining acceptance explicitly in the PR body.
After creation or an ambiguous result, look up the exact branch and base, register the exact PR URL in the task note, and confirm task ownership and actual GitHub closing linkage against the saved intent.
Check GitHub's closing issue references, the PR body, and closing keywords in the candidate's commits.
A commit can close an issue on the default branch without a linked PR. See [GitHub's closing-keyword rules](https://docs.github.com/en/issues/tracking-your-work-with-issues/using-issues/linking-a-pull-request-to-an-issue#linking-a-pull-request-to-an-issue-using-a-keyword).
Before promoting a PR or moving its issue to `Done`, recheck the current PR scope against the issue's acceptance, the recorded closing intent, and GitHub's actual linkage.
If the intent is missing, stale, or conflicts with the current scope or linkage, hold promotion and entry to `Done` until the authorized intent and linkage are confirmed.
Keep the PR ID for later reconciliation even if the issue disappears from visible project items.

The builder reports the frozen head, applicable check evidence, and remaining acceptance to the coordinator.
A babysitting worker or coordinator pass accounts for every applicable check, including checks outside GitHub Actions and any required test omitted by the default CI lane.
Do not promote a draft merely to make a check run.
If a required check cannot run while the PR is draft, record the exact check, provider, evidence, and concrete blocker and keep the PR in draft while continuing every draft-capable required check.
The independent review runs on a separate native thread and returns its verdict and findings to the coordinator.
Record that verdict, report path, and exact reviewed head in the task note before promotion.
Keep the PR draft while independent review, required checks, or blocking findings remain outstanding, including a ready-only required check that cannot run while the PR is draft.
A push that changes the head supersedes the prior candidate; recheck affected CI and dispatch fresh independent review before relying on the new head.

| Observed result | Factory action |
| --- | --- |
| Pre-promotion checks, evidence, or independent review are incomplete, any required check remains outstanding, or an explicit hold applies to an early draft | Keep the early PR in draft and record the reason. For a ready-only required check that cannot run while the PR is draft, record the exact check, provider, evidence, and concrete blocker; never mark the PR ready merely to start it. |
| The draft passed current independent review and applicable pre-promotion checks, every required check has a current passing result for the reviewed frozen head, the evidence is published, and any explicit hold is cleared | Re-read GitHub's live PR immediately before promotion, verify that its head still equals the reviewed frozen head and that the recorded check results belong to that head, then mark the PR ready and read back the non-draft state. |
| A ready PR is a partial delivery | Keep the parent issue open outside `Done` and show its remaining acceptance. |
| A ready PR completes the issue's acceptance, its current review and merge gates pass, and no explicit hold prevents board completion | Recheck the live PR and issue, confirm board qualification, and move the open issue to `Done`. Read back its status and that it remains open. |
| A required read is incomplete or GitHub reports an unknown merge state | Record the gap and retry on a later pass. Keep the last confirmed result visible as stale. |
| An open factory PR in `Done` has lost merge readiness, no longer completes the issue, or shows a confirmed closing-link mismatch | Move the issue back to `In review` under the qualified board workflow and record the failure. |
| PR merged by the human operator or separately authorized process | End upkeep for that PR. Verify closure for a complete delivery, or verify that the parent of a partial delivery stays open outside `Done` with remaining work visible. Report any unexpected effect. |
| PR closed unmerged | Show the blocker on the issue and keep it outside `Done`. Do not reopen it or create a replacement without direction. |

Use repository rules and GitHub's required checks for the live PR head or applicable test merge commit.
Read back PR identity, draft state, base, head, closing linkage, and effective gates before and after publication, promotion, and any board update.
A GitHub mergeability flag by itself cannot establish passing required checks or approval.
A pending check is different from a confirmed failed check.
When a new PR head supersedes prior review evidence, the current candidate has lost the corresponding verified gate.
For every new head, repeat the affected local checks, independent review and required hosted checks. Update the Pipeline before the issue returns to `Done`.
A human operator or separately authorized process merges.
The factory keeps the linked issue open while its card is in `Done` before merge and performs no merge or issue close itself.
For partial delivery, remind the operator to preserve the non-closing intent in the final merge or squash message.

## Terminal events and refill

Monitor terminal events only for PR URLs registered in factory task notes.
A native message, board status, cached event, or worker claim is only a hint.
Before acting, read the live PR and verify its exact open/merged/closed state, base, head SHA, merge commit SHA when merged, linked issue, closing linkage, and current board item status.
Tie that read to the registered PR URL and repository so an unrelated or replaced PR cannot consume the receipt.

Process each confirmed merge once.
Apply the dependent board update, issue accounting, worker cleanup, and refill or cap-delay record as idempotent effects keyed by the registered PR identity and exact merge commit.
Read back those effects before relying on them.
Only after the applicable effects read back as complete, record a durable terminal receipt keyed by the registered PR identity and exact merge commit, with the effects it covers.
If the receipt already exists, treat a duplicate merge event as already processed only when the live PR and board state still match the effects recorded in that receipt; otherwise reconcile the mismatch before repeating or skipping any effect.
If processing is interrupted before the receipt exists, recover by comparing the live PR and board state with the intended effects, complete any missing effects idempotently, and then write the receipt.
If receipt persistence is uncertain, reconcile the exact prior effects before repeating any of them.
For a complete delivery, verify the linked issue closure and board status required by the qualified board workflow and recorded closing intent.
For partial delivery, verify that the linked issue remains open outside `Done` and record the genuine remaining acceptance instead of treating the merge as completion.

After a confirmed merge is accounted, refill at most one eligible `Ready` card when both lane caps permit it, after ready repair or follow-up precedence and the normal pre-claim checks.
When the global or repository cap prevents admission, record the delayed refill and its reason in the owning task note or another persistent factory record, not only in `last-pass.md`, and try it on a later pass without exceeding the cap.
For a PR closed without merge, preserve the branch, checkout, reports, review, CI, and closing evidence; reconcile its card outside `Done` and do not open or claim a replacement without direction.
Preserve reports and checkouts through terminal reconciliation, collect completed one-time workers under [Finish](../../sum-finish/SKILL.md#cleanup), and keep pending receipts and uncertain effects available to [Resume](../../sum-resume/SKILL.md).

## Maintain the open PRs

For every open PR registered in factory task notes, read its current base, head, effective checks, and independent review on every pass, including when no worker is dispatched or the issue is archived.
Refresh the authorized Pipeline and review summary if that evidence changed.
Tie each result to the candidate it covers and record unresolved checks, holds, or publication gaps with the next action.
Read back any recorded effect before retrying it and skip writes whose intended result already holds.
If a strict repository rule requires updating a clean branch, prefer GitHub's [expected-head branch update](https://docs.github.com/en/rest/pulls/pulls#update-a-pull-request-branch), then re-read the resulting head.
For conflicts or test failures, use a repair worker in the owned worktree and revalidate review and checks for the current PR head.
If the operator or another writer changes the head unexpectedly, preserve that update and reconcile before pushing.
Follow the repository's branch rules. A history rewrite needs separate authorization and a verified expected head.
Leave a previously ready PR out of draft during upkeep unless repository policy calls for draft. The issue's status shows the repair state.
Keep a bounded repair budget and backoff with the observed failure and candidate in the task note. Stop repeating the same failure on unchanged inputs and make the specific blocker visible.
Use the existing `Blocked` option when the operator authorized that transition for the work; otherwise keep `In review` and record the reason on the issue.
Handle unrelated repositories and PRs only when separately enrolled.

For wake, claim or delivery uncertainty use [Resume](../../sum-resume/SKILL.md) against actual observations.
Save `last-pass.md` beside the profile as a concise pass index: completion time, lane accounting, action summary, PR dispositions with blockers and next actions, and direct pointers to the owning task notes, terminal receipts, and delayed refill records.
Keep per-issue history, attempt detail, and evidence in those task notes and reports rather than expanding `last-pass.md` into a second task ledger.
For an operator catch-up or status request, consume that index through [Resume's catch-up and status mode](../../sum-resume/SKILL.md#catch-up-and-status), distinguish its recorded completion time from freshly refreshed sources, leave task-note bytes and `Presentation state` unchanged, and disclose any board, PR, lane, or task-note coverage that was not inspected.
