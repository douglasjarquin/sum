# Native acceptance

The [issue #348 evidence](verification/issue-348.md) separates package/tooling proof from authenticated native acceptance.
Static instruction checks, CLI help, and offline fixtures cannot substitute for an authenticated conversation.

Run each scenario below from the actual candidate in a supported HC-backed Herdr terminal.
Record app/HC/harness versions and artifact identity, launch commands, exact addresses/parentage, candidate inputs, observed incoming messages, reports/output, and limitations.
Use a disposable project for the deliberate finding and independent scratch sessions/XDG paths for lifecycle cases.
Do not restart the user's shared core or mutate foreign terminals.

| Scenario | Observable result |
| --- | --- |
| Ordinary entry | Existing native terminal, same usual agent/conversation, task requested without Sum build/init/setup |
| Direct start: Codex | Open Herdr, `cd` into the Sum checkout, start Codex directly with `--no-daemon`, converse, request delegated work, and receive the helper report; no Sum build, install, startup command, global registration, or harness/account switch appears |
| Direct start: Grok | Open Herdr, `cd` into the Sum checkout, start Grok directly, converse, request delegated work, and receive the helper report; no Sum build, install, startup command, global registration, or harness/account switch appears |
| Direct start: Devin | Open Herdr, `cd` into the Sum checkout, start Devin directly, converse, request delegated work, and receive the helper report; no Sum build, install, startup command, global registration, or harness/account switch appears |
| Optional routing fallback | With the routing artifact absent or disabled, the same direct-start conversation can still use manual or fixed launches; stale, incompatible, failed, timed-out, malformed, or reservation-inaccessible helper results produce the documented limitation/fallback without relaxing pins, permissions, spending, or concurrency and without treating the result as proof that no worker exists |
| Native parentage | Actual lead child, notifications enabled, parent-linked lifetime |
| Background work | Real project command and interactive reviewer run while lead remains available for messages |
| Success and failure | Native test exit notifications plus inspected actual output/status for both zero and nonzero exits |
| Reviewer return | Report saved, then explicitly sent to actual parent input without collection or copy/paste |
| Follow-up | Lead closes the completed reviewer after collecting the report and briefs a fresh repair worker with the finding, reviewed identity, and authorized paths and checks. The repair report records the lesson capture decision and a fresh reviewer checks the exact replacement. |
| Helper question | Question or blocker leaves worker unfinished; actual answer saved, sent, and visibly applied without invented approval |
| Roles and isolation | Helper remains bounded after reading entry; separate writer worktrees and stable validation inputs |
| Startup uncertainty | Live terminal with undelivered assignment distinguished; inspect before recovery, no blind duplicate |
| Busy/blocked/timeout | Native wait/send semantics, no forced dialog input, timeout treated as check-in; idle/done without a usable report does not trigger completion cleanup |
| Workspace trust handoff | With `first_message.sent: false`, a prompt strictly for the exact approved checkout is inspected, confirmed only through bounded keys, and followed by one idle-guarded brief delivery; authentication, account, billing, unrelated permission, broad trust, and ambiguous states remain operator blockers |
| Missing prerequisite | Missing HC/connection/identity/status, old TUI, and unsupported harness receive truthful launch guidance |
| Resume and shell lifetime | Actual program/conversation inspected after interruption or shell recovery; recovery starts from the compact checkpoint and opens only the records needed for the next action; lead delegates further investigation and fixes while bounded workers resume only their own assignments |
| Dated decision deferrals | A future deferral stays out of immediate attention; on the first ordinary Resume/factory pass on or after its recorded local calendar date the underlying open question and context become visible, a confirmed occurrence is not repeated across restart, uncertain presentation remains explicit, answered/terminal decisions stay down, and no authority or completion effect follows |
| [Saved catch-up recap](verification/issue-393.md#saved-recap-walkthrough-fixture) | A natural-language recap uses existing records and supported conversation without silent polling, labels observation times, preserves older unanswered decisions exactly once, separates future deferrals from due unresolved decisions, distinguishes ready PRs from merged outcomes, and reports missing or compacted coverage as uncertain |
| [Current-status refresh](verification/issue-393.md#current-status-walkthrough-fixture) | A requested current-status view refreshes only relevant authorized sources, names those refreshed sources, marks unavailable or unverified sources, performs no unrelated mutation or dispatch, and does not block already-authorized independent work |
| [Optional decision clearing](verification/issue-393.md#optional-decision-clearing-walkthrough) | Only an explicit clearing request starts a one-at-a-time decision walkthrough; the recorded actual answer and source do not become application evidence or authorization to mutate unrelated state |
| `routing.allowance-live` | Live native Remainder-backed routing evidence for the [routing feature](features/routing.md) under the [issue #398 qualification](verification/issue-398.md); unavailable live scenarios remain unrun/open rather than inferred from fixtures |
| `routing.native-launch` | Live native launch evidence for the [routing feature](features/routing.md) under the [issue #397 qualification](verification/issue-397.md) and the [direct-start/helper qualification](verification/issue-403.md); the already-running lead must invoke the compatible helper at the delegation seam when routing is enabled and then launch exactly one selected HC worker, with per-harness qualification for Devin, Grok, Codex, and Claude remaining unrun/open for lead/operator evidence |
| `routing.worker-recovery-live` | Live native failed/exhausted helper recovery for the [routing feature](features/routing.md) under the [issue #400 evidence](verification/issue-400.md); deterministic tests are simulated fixtures and do not qualify Codex, Grok, Devin, or Claude live behavior |
| `routing.permission-reuse` | Offline exact profile/task-authority reuse evidence for the [routing feature](features/routing.md) under the [issue #399 qualification](verification/issue-399.md) |
| `routing.permission-live` | Authenticated native permission behavior for exact profile and task-authority reuse; unrun/open until live evidence exists |
| Completion | Every required result resolved against final stable candidate, within publication authority |
| Cleanup | Completed builder closes after report collection while PR remains open; exact owned terminals removed, required child results accounted for, reports/output/branches/worktrees and unrelated terminals preserved |
| Legacy adoption | Separate checkout leaves legacy callbacks, tasks, records, and worktrees intact |
| Scope preservation | Excluded Bot/shared contracts unchanged; readable legacy lane guides; independent tooling/site works |

All authenticated native rows remain unrun in the API development conversation because it has no HC_TERMINAL_ID.
This gap does not authorize a custom transport; issue Phase 1 permits implementation with the limitation explicit.

## Bounded judgment helper

The optional helper documented in [Bounded judgments](judgments.md) is not required by any native acceptance row above.
A row must never require Rust, Cargo, Jev, or `TYPESAFE_API_KEY` to demonstrate ordinary native Work, Review, Finish, or Resume.
The offline instructions now wire eligible consumers into Work, Project Factory, and Finish, but authenticated native adoption still requires real-caller qualification of disabled, unapproved, key-absent, abstained, fallback, revoked, stale, cancelled, and deadline-expired behavior before that integration can be claimed.
Loopback fixtures prove the helper, strict input boundary, exact report/deadline binding, selector preference handoff, and workflow fallback boundary; they do not prove live TypeSafe behavior, authenticated adoption, or production latency/cost.

Issue #402 adds offline consumer-helper acceptance for the nine native workflow consumers in [Bounded judgments](judgments.md).
The observable offline result is the typed consumer continuation: work-kind routes stay caller-approved, missing tag vocabularies and single execution contexts make zero calls, correction output remains a proposal or caller-executed authorized persistence plan, required routine obligations pass through, readability remains advisory, reviewer/computer output remains a preference, and capability-gated reset/job uses stay unavailable without qualified hooks.
Authenticated native adoption, live TypeSafe service behavior, real provider reset inventory/redemption, and real permission-hook qualification remain separate unrun scenarios until explicitly exercised.

## Review and PR evidence acceptance

Use the final candidate in at least two available harness/skill-stack combinations, recording which combinations actually ran.
Use a disposable target with a known inventory of setup, readiness, checks, mapped scenarios, and teardown so missing report entries and misleading category summaries are observable.
Include visual and CLI/API changes across the runs.

| Scenario | Observable result |
| --- | --- |
| Review handoff | Builder report is followed by a distinct reviewer launch; substantive saved review reaches the actual lead |
| Review correction | A seeded independent finding reaches a fresh repair worker. The worker proves the fix, records the capture decision, and includes retained edits in the replacement for required checks and follow-up review. |
| Compact PR accounting | The PR uses one Pipeline row per category with Stage, Status, and Result columns; the detailed report accounts for every prescribed target step, with aggregate coverage identified and unrun manual acceptance explicit in the summary |
| Published behavior evidence | Real before/after screenshots or redacted command/request-response text is accessible on the PR and names the actual base/candidate |
| Baseline unavailable | Available after evidence is clearly labeled with the real reason the base could not run |
| Publication failure | Draft retains the gap and available proof without claiming completion |
| Candidate changed | Old evidence is retained with its identity but cannot close the new candidate's review or verification obligations |

Record observed outcomes and limitations in [review and PR evidence](verification/review-pr-evidence.md).

For the PR body check, read back a ready PR created through a Compound Engineering shipping handoff and an early factory draft opened directly.
Confirm the Compound Engineering badge is absent from both bodies.

For Follow-up and Review correction, exercise these cases in a disposable target:

- Seed a finding that overturns an assumption about supported behavior.
  Observe the targeted fix proof, the retained capture artifact or guard, and the required checks and fresh review against the replacement that includes it.
- Seed an applicable earlier solution note under a different filename from the one the repair would use, and route a current independent finding about the same lesson without naming the note in the brief.
  Check that the repair report cites the existing note and shows it still applies, and that the replacement contains no duplicate note.
- Exercise a justified `Documentation skipped` result or unavailable capture.
  Verify that the worker records the actual reason, continues the repair, and the parent receives the final handoff for the replacement.
- Interrupt a repair after it saves the pre-capture checkpoint and before it hands off.
  Verify that the checkpoint identifies the proved repair and the next unfinished step, and that Resume preserves scoped changes and reconciles any PR effect before continuing.
  Exercise a capture that writes an authorized lesson and verify the retained edit is included in the candidate that receives required checks and fresh review.

Invoked implementation, verification, and shipping workflows in operational mode must preserve the same role boundary: the lead launches the worker and returns to messages while that workflow runs.
Repository maintenance follows [Develop](../skills/sum-develop/SKILL.md) through verification, independent review, finish, and resume using the current environment's supported tools.
The maintainer role-routing walkthrough is separate from these authenticated native scenarios; it cannot qualify native HC or Grok behavior.

## GitHub Projects factory

Use the [factory acceptance matrix](verification/project-factory.md) for the optional enrolled factory.
Keep the scheduler and live board mutations disabled until the relevant profile and board are qualified.
Model-free HC proof covers native wake mechanics. It does not qualify authenticated model recovery or GitHub delivery.
