---
name: sum-finish
description: Resolve required results against the final candidate and deliver only within the user's authority.
---
# Finish

Recover the approved role before finishing.
Maintainers follow [Develop](../sum-develop/SKILL.md) and apply the shared candidate, review, evidence, check-accounting, and delivery requirements below with current supported tools.
They may perform fixes/checks and monitor CI directly or use supported independent helpers; no native HC dispatch or report destination is required merely to finish maintenance.
Explicit bounded helpers retain their assignment and immediate parent.

Read the task note, approved goal, target repository requirements, and actual final diff.
Keep worker claims, independently inspected findings, your own executed checks, and hosted CI observations distinct.
The optional [engineering rubric](../../.agents/skills/verify/references/engineering-principles.md) supports review; it does not replace project rules.

In the native operational workflow, the lead accounts for reports and delivery state; workers perform fixes, substantive review, evidence capture, checks, and CI monitoring.
If any of that work remains, brief the appropriate worker under [Work](../sum-work/SKILL.md) and return to messages.
Invoking a finishing or shipping skill does not transfer operational worker work into the lead session or reclassify a maintainer as an operator.
When delivery belongs to an enrolled factory, apply [the draft PR review gate](../sum-project-factory/references/operations.md#review-and-promotion) for exact PR registration, closing or non-closing linkage, draft checks, and ready handoff, plus [terminal events and refill](../sum-project-factory/references/operations.md#terminal-events-and-refill) for terminal reconciliation; this procedure still owns candidate marks, delivery authority, and cleanup.

## Candidate lifecycle

A candidate is the exact inputs under review and check.
Record its state in the task note.

| State | Entry evidence | Legal next move |
| --- | --- | --- |
| `editing` | A writer is changing the inputs | Freeze: record what identifies the snapshot; a commit SHA alone does not identify dirty or untracked content |
| `frozen` | The snapshot identity is recorded and the inputs are held stable | Collect the missing marks |
| `complete` | All three marks hold for this identity | When a draft PR carries this identity, mark it ready under [the default delivery flow](#default-delivery-flow) and read back the non-draft state; report completion; the user decides merge |
| `superseded` | The inputs or the published head differ from the identity, or a blocking finding requires a change | Start a new candidate: a fresh worker makes any change and a fresh reviewer inspects the result, each given the saved reports and the intervening changes; earlier marks do not carry over |

A frozen candidate collects three marks in any order.

| Mark | Holds when |
| --- | --- |
| `checked` | Every required check has an actual passing result for this identity |
| `reviewed` | A separate reviewer's saved report under [Review](../sum-review/SKILL.md) covers this identity with no blocking finding outstanding |
| `published` | The authorized destination carries this identity and was read back |

Claim completion only for a `complete` candidate:

- Account for every required helper report, question/actual answer/application, check command, exit status, and review finding.
- Require actual results for the repository's required checks and configured CI as applicable; native operator leads collect worker results, while maintainers use their supported execution route.
  Do not require a second full local run merely because of another role.
- Record failures, cancellations, missing results, limitations, and unrun paths truthfully.

A required result that failed, is missing, or was cancelled withholds its mark unless the user explicitly changes that requirement.


### Optional bounded judgment feedback

When `TYPESAFE_API_KEY` is non-empty, the optional `sum-judge` helper described in [Bounded judgments](../../docs/judgments.md) is installed, and Jev is not explicitly disabled, Finish automatically uses only the eligible correction-retention and output-readability consumers below as bounded advice.
No separate task-policy enablement ceremony is required.
Its absence, incompatibility, disablement, abstention, failure, cancellation, staleness, or revocation never blocks or changes the ordinary finish procedure.
Before applying any positive continuation, recheck current revisions, eligibility, revocation, cancellation, and deadline through `sum-judge consumer-apply` or the equivalent `apply_consumer_report` library gate.

For a repeated correction that appears to encode a standing working preference, keep full current instructions and existing repair lessons local for comparison and supply only the bounded policy-permitted correction facts, summaries, counts, destination, scope, and revision needed by the consumer.
Treat its result as a scoped proposal unless existing explicit user write authority already covers the particular standing direction, destination, and scope, or the applicable persistence policy already covers that write.
The current-file revision is caller-verified state rather than separate user approval; the native caller must bind and verify it before writing, fail closed when it is stale, perform the write itself, and read back the result.
Missing destination, scope, or revision invalidates authorized persistence; a proposal must still carry its explicit scope and concrete destination.
Ambiguous, one-off, task-specific, product-behavior, duplicate, uncertain, or failed outcomes persist nothing silently.
This does not replace or duplicate the required review-repair lesson capture below.

Use output-readability feedback only when explicitly requested or when a demonstrated readability gap makes it useful; it is not a default pass over every message.
Accept at most one bounded revision suggestion for the same draft.
Never let it alter technical findings, hide limitations or unrun checks, change completion or approval state, delay required reporting, or substitute for independent review.
Uncertainty or failure keeps the original draft.

### Capture lessons from review repairs

The worker assigned to repair an independent finding proves the fix against an identified stable snapshot while the replacement worktree remains in editing.
Use the [Work snapshot procedure](../sum-work/SKILL.md#prepare-the-work) and retain the targeted fix proof in the repair report.

Evaluate what the verified correction teaches about an assumption that could recur.
Group findings that teach the same lesson.
Before choosing new capture, look for that lesson in the target's relevant tests, lint rules, standards, solution notes, and any prior capture reports available to the assignment.
Reuse prior capture only when it covers that lesson and the artifact or verified guard still applies to the replacement.
For a qualifying lesson that still needs capture, check the brief and target rules for possible writes, including standards or terminology files, before invoking a skill.
Before invoking capture, save an in-progress checkpoint at the assigned repair report path.
Record the assignment and parent, starting candidate, worktree and repair diff identity, targeted proof, and the next unfinished step.
Keep that evidence in the final report so a later turn can continue from the last confirmed effect.
If the assignment already uses `lfg` and authorizes its capture step and delegation, give it the original finding and fix proof for its existing pre-shipping decision.
Otherwise invoke the installed `ce-compound mode:non-interactive depth:lightweight` with the finding, corrected assumption, fix, and proof.
Give either capture path the checkpoint's next step and ask it to return the capture result to this repair assignment so work can continue.
If the skill or write authority is unavailable, record the limitation and continue the authorized repair.

Treat `Documentation complete` and `Documentation skipped` as results of lesson capture.
Inspect the result and actual diff because a skip message can also report an error.
After interruption or failure, inspect the existing report and diff before repeating capture.
Keep authorized, validated output and undo only identifiable, unfinished edits from this attempt.
Use the existing blocker rules for uncertain ownership or failed required checks.

In the existing repair report, record the captured artifact or verified guard, the prior outcome and current proof if reused, or the specific reason capture was skipped or unavailable.
Freeze the replacement with any retained capture edits and continue through the authorized repair handoff.
Save and send the final repair report with its candidate, actual checks, and any missing result under [Work](../sum-work/SKILL.md#receive-reports-and-steer).
If the repair cannot continue, save and send the specific blocker and the last confirmed worktree and PR state.
The replacement needs its required checks and fresh independent review before it is complete.

## Deliver and clean up

Deliver approved change work through [the default delivery flow](#default-delivery-flow) below.
Beyond that flow, perform only delivery the user authorized: merge, deployment, publication beyond the PR, production changes, and force-pushing a shared branch are separate actions.
Preserve unrelated WIP and stage only owned paths.
Only the user merges unless they explicitly granted merge authority for this task.
A registered project's standing merge grant is also the user's explicit grant, but only for the PRs and under the conditions in [Standing merge authority](#standing-merge-authority).
For every PR, use the [PR template](../../templates/pull-request.md), preserving any additional target-repository requirements.
Keep every prescribed check and scenario, including setup, readiness, and teardown, accounted for with its source, status, evidence, and limitations in the verification report or task artifacts.
The PR body contains a compact Pipeline table with Stage, Status, and Result columns: one row per category, never per test or execution instance.
Summarize each category using the template's status rules, retain non-pass categories with short reasons, and link to detailed results when published instead of copying the inventory into the PR.
Label aggregate-derived results as aggregate coverage, never independently observed per-step passes.
Include the reviewed candidate, independent review outcome, findings and their disposition, before/after evidence, and actual CI state.
Publish comparable before/after evidence for changed behavior using the [Evidence procedure](../../.agents/skills/evidence/SKILL.md) or equivalent target tools.
Visual changes need screenshots; CLI/API changes need transcripts or request/response evidence, with provenance and safe redaction.
Use an explicit reason for unavailable baselines or not-applicable visual evidence, never an invented before result.
A local artifact path is not a published artifact; retain local originals and expose the evidence on the PR.
The authorized delivery role publishes; capture and review do not confer write authority.
Read back the PR body and current head after publication; verify the table, review summary, and accessible evidence match the final candidate.
A draft PR may hold `published` before the other marks; it stays a draft and claims no completion until it is marked ready.
Never claim local/static proof establishes authenticated native acceptance or production adoption.

### Default delivery flow

Sum's default delivery for approved change work is a draft PR, then independent review, then ready; these steps need no per-task ask.
Read-only investigation, review, catch-up, and status requests deliver nothing.
A current user instruction for the task or repository, such as "don't push", "keep it local", or "no PR", overrides the default, and so does a stricter delivery rule in the target repository's own instructions; follow the narrowest.

1. The builder, or a maintainer working directly, commits the owned paths, pushes the task branch, and opens a draft PR; it never pushes to the target's default branch.
   Opening a PR is visible to others, so before pushing it confirms that the remote is the target repository and the branch is the task branch, that the commits and PR body hold no secrets or private operator text, and that the body follows the PR template and [PR body rules](#pull-request-bodies).
2. The lead, or the maintainer, has a separate reviewer inspect the frozen candidate under [Work](../sum-work/SKILL.md#review-the-completed-candidate) while the required checks run.
   A blocking finding keeps the PR a draft and makes the candidate `superseded`.
3. When the candidate is `complete`, the lead, or the maintainer, re-reads the live PR, confirms that its head equals the reviewed and checked identity, marks it ready, and reads back the non-draft state.
   Builders and reviewers never mark a PR ready.

Never mark a draft ready merely to start a check; a required check that cannot run on a draft stays a recorded blocker, and the PR stays a draft.
With no remote, or when the account cannot push or open the PR, stop at a clean local branch ready to push and report that; never create a remote or a fork to satisfy the default.
An uncertain push or PR creation may have succeeded: look up the exact branch and PR under [Resume](../sum-resume/SKILL.md) before repeating it.
For an enrolled factory, the draft PR review gate named above adds its registration, linkage, and promotion checks to these steps.

### Pull request bodies

Omit the “Built with Compound Engineering” badge from every Sum-created PR, including early drafts.
When invoking `ce-commit-push-pr`, pass `branding:off` as the sole branding argument, replacing any branding argument supplied by `lfg` or `ce-work`.
For an authorized rewrite of a Sum-created PR description, explicitly request removal of any existing Compound Engineering badge and preserve content outside the scope of the rewrite.
Check the body before submitting it and confirm on readback that the badge is absent.

### Standing merge authority

A registered project whose registry line carries `+merge=<host>/<owner>/<repo>` holds the user's standing merge grant for that one forge repository, given and revoked as [Projects](../sum-projects/SKILL.md#merge-authority) describes.
It is off by default, and it changes nothing else about merging: the user merges every PR the grant does not cover, and AGENTS.md's "Only the user merges or authorizes production changes unless they explicitly delegated that action" still governs.
The default delivery flow authorizes no merge; only a grant does, and only as this subsection says.
When every step below passes, the grant is the user's merge decision for that one PR, in place of "the user decides merge" in the candidate table.

A grant permits one action: merging a PR that Sum itself opened under the default delivery flow for approved change work in that project, into the granted repository.
It permits nothing else: no deployment, release, or tag, no branch deletion beyond what the repository's own setting does on merge, no force-push, closing, retargeting, administrator override, bypass of branch protection or required checks, or auto-merge, and no merge of a PR that anyone else opened.
Only the lead, or a maintainer working directly, merges under a grant.
Builders and reviewers never merge, and a brief never passes a grant to a helper.
A current user instruction wins: "don't merge this one" withholds that merge, and a revoked grant stops every merge at once.
A PR registered to an enrolled GitHub Projects factory is outside every grant; the factory's rule governs it: "A human operator or separately authorized process merges."
The token and the identity it names are private operator data: never write them into a repository, a commit, a branch name, a PR, an issue, or a public report.
The task note's standing merge grant line records the grant as read at intake and the result of the steps below.

Before merging, the lead confirms each step in the moment, in this order, and at the first that fails or cannot be read withholds the merge, leaves the PR as it is, and reports why:

1. The candidate is `complete`, the PR was marked ready and read back under [the default delivery flow](#default-delivery-flow), and no assignment can still push to its branch.
2. The task note records that this task created the PR, with the PR URL, repository, base branch, and head branch recorded when it was created.
3. The registry, read again now, still carries the same token on the task's project line; that line's checkout passes [the checkout check](../sum-projects/SKILL.md#check-a-checkout); the token's identity equals the line's recorded identity; and [the identity command](../sum-projects/SKILL.md#read-the-identity) on that checkout prints exactly that identity, so the grant equals both the recorded and the live identity.
   A recorded identity of `no-remote`, an `unverifiable` result, a failed command, or any other output is a difference.
   Any difference voids the grant until the user confirms it again under Projects.
4. One read of the PR by its recorded URL, `gh pr view <url> --json url,state,isDraft,isCrossRepository,autoMergeRequest,baseRefName,headRefName,headRefOid,mergeable,mergeStateStatus,reviewDecision,statusCheckRollup`, shows all of these together:
   - the host, owner, and repository in `url` equal the granted identity;
   - `state` is `OPEN`, `isDraft` is false, `isCrossRepository` is false, and `autoMergeRequest` is empty;
   - `baseRefName` and `headRefName` equal the recorded base and head branches, and `headRefOid` equals the reviewed and checked identity;
   - `mergeable` is `MERGEABLE`, `mergeStateStatus` is `CLEAN`, and `reviewDecision` is neither `REVIEW_REQUIRED` nor `CHANGES_REQUESTED`;
   - every check run in `statusCheckRollup` concluded `SUCCESS`, `NEUTRAL`, or `SKIPPED`, and every status context is `SUCCESS`.
5. The base branch requires no merge queue, as the forge reports it: with a merge queue, `gh pr merge` enables auto-merge or enqueues the PR instead of merging, and whether the head condition carries into either path is not known.
6. The repository allows exactly one merge method, read with `gh repo view <host>/<owner>/<repo> --json mergeCommitAllowed,squashMergeAllowed,rebaseMergeAllowed`, and that method is the one used.
   When more than one is allowed, ask the user which method to use for this PR; never choose for them.
7. The change is not destructive, irreversible, security-sensitive, or a production change, judged from the reviewed diff and the reviewer's report: it deletes or migrates no data; it changes no authentication, authorization, secret, credential, permission, CI, workflow, release, or deployment definition; and nothing the lead can see shows that the merge would start a deployment or release, such as a workflow at the reviewed head that runs on a push to the base branch and deploys.
   When in doubt, withhold.
8. The forge makes the merge conditional on the reviewed head: on GitHub, GitHub CLI's `--match-head-commit`; on any other forge, or when that cannot be confirmed, withhold.

Then merge with exactly `gh pr merge <url> --match-head-commit <reviewed-sha>` and the one flag for the method from step 6: `--merge`, `--squash`, or `--rebase`.
Never pass `--auto`, `--admin`, `--delete-branch`, `--disable-auto`, `--repo`, a subject, or a body, and never name the PR by number or branch: without an argument, `gh` selects the current branch's PR.
`--match-head-commit` names the "Commit SHA that the pull request head must match to allow merge", so a push after step 4 makes the forge refuse the merge instead of merging an unreviewed head.

Afterwards, read the PR by its URL with `gh pr view <url> --json state,mergedAt,mergeCommit,headRefOid`, confirm that `state` is `MERGED` and that `headRefOid` equals the reviewed identity, record the merge commit in the task note, and report the merged PR's URL and merge commit to the user.
If the forge refused the merge, report its reason and leave the PR ready; never retry with other flags.
If the readback shows the PR open with auto-merge enabled or in a merge queue, or anything else unexpected, tell the user at once and change nothing.
A merge whose outcome is uncertain may have happened: read the PR by its URL under [Resume](../sum-resume/SKILL.md) before anything is repeated, and repeat only after every step above passes again.

### Cleanup

For native HC resources, the immediate parent closes each assignment that is [`collected` or `cancelled`](../sum-work/SKILL.md#assignment-lifecycle) and records `closed` in the task note.
Before ending a parent-linked terminal, account for required child work and preserve its results.
Reinspect exact task-owned terminal identities/programs using installed HC help; stop no foreign/shared terminal or core.
Use `hc kill <exact-owned-address>`, confirm the terminal finished, then `hc rm <exact-owned-address>` to remove it.
If identity or cleanup is uncertain, preserve the evidence and reconcile actual state under [Resume](../sum-resume/SKILL.md); do not blindly retry.
Cancellation does not satisfy a required check.
An agent returning to a shell may leave its terminal and children alive.
Retain unfinished branches/worktrees and unresolved evidence; never force-reset or delete them to make the task look clean.
Maintainers clean up only their proven-owned resources through the current environment's supported tools; native HC commands apply only to actual HC terminals.
Use ordinary Git cleanup only after delivery/preservation requirements and user authority are satisfied.

Update the task note with final candidate, results, unresolved decisions, and next action.
Before an intentional reset or handoff under the agent's control, apply [Work's controlled checkpoint](../sum-work/SKILL.md#checkpoint-before-a-controlled-handoff) and disclose any information that could not be saved.
Only the task-note owner replaces the task note.
A bounded helper never edits or replaces the parent's task note.
It writes confirmed effects, each uncertain external attempt together with the exact target, recipient, or receipt to check before repeating it, the unfinished next step, and any unsaved-information disclosure to its assigned report, then sends that report pointer to its immediate parent.
Report what changed, how it was checked, what shipped, and what remains; no unattended completion is promised after this conversation ends.

### Sum-made worktrees

Sum removes only a worktree it created for a task under [Work's task worktree rule](../sum-work/SKILL.md#task-worktree-for-a-registered-project), and only as this subsection says.
The Herdr app's worktrees live in the same directory, so a location is never evidence that Sum made a worktree.
Every other worktree, including each one the app made, is the user's, who removes it through the app's Remove worktree.
Sum never runs `git worktree prune`, `move`, `repair`, `lock`, or `unlock`, and never deletes a worktree's directory any other way.

The lead may remove a Sum-made worktree once its task's PR, read by its recorded URL with `gh pr view <url> --json state`, is `MERGED` or `CLOSED`, or when the user says to remove it; a task delivered without a PR keeps its worktree until the user says so.
It first confirms each of these in the same moment, changing nothing, and at the first that fails or cannot be read it leaves the worktree and reports why:

1. The task note records that Sum created this worktree, with its path, branch, checkout, and token, and no later record says it was removed.
2. The file `sum-worktree` in the directory `git -C <path> rev-parse --absolute-git-dir` prints holds exactly the recorded token.
3. `git -C <checkout> worktree list --porcelain` lists the recorded path, compared after resolving symlinks, with `branch refs/heads/<branch>` and without `locked` or `prunable`.
4. No task note records an unfinished or queued assignment in the worktree, and `hc ls` shows no live terminal whose working directory is inside it.
   `hc ls` lists only HC terminals, so a program outside HC, such as an editor, is not checked, and the report of the removal says so.
5. It passes the Working tree step of the [removal preflight](../sum-projects/SKILL.md#removal-preflight), run on `<path>`, for the reasons that step gives: `git -C <path> --no-optional-locks -c core.fsmonitor=false status --porcelain --ignored --untracked-files=all --ignore-submodules=none` exits zero and prints nothing, and every line `git -C <path> ls-files -v` prints starts with `H `.
6. `git -C <path> symbolic-ref -q HEAD` prints `refs/heads/<branch>`, and `MERGE_HEAD`, `CHERRY_PICK_HEAD`, `REVERT_HEAD`, `BISECT_LOG`, `rebase-merge`, and `rebase-apply` do not exist at the paths `git -C <path> rev-parse --git-path <name>` prints.
7. `git -C <path> submodule status --recursive` prints no line that starts with anything but `-`.
8. Nothing lives only in the worktree: `git -C <path> for-each-ref refs/worktree refs/bisect` prints nothing, and `git -C <path> log -g --format=%H HEAD | git -C <path> rev-list --stdin --not --branches --tags --remotes` prints nothing.
9. The worktree's own Git directory, the one check 2 reads, holds only what `git worktree add` and ordinary commits, fetches, and rebases write there: run in it, `find . -mindepth 1` prints no entry but `./HEAD`, `./ORIG_HEAD`, `./FETCH_HEAD`, `./COMMIT_EDITMSG`, `./commondir`, `./gitdir`, `./index`, `./logs`, `./logs/HEAD`, `./refs`, and `./sum-worktree`.
   Anything else there, such as a `config.worktree` or an `info/sparse-checkout` the user set for this worktree, is the user's, and removal would delete it.

Then run `git -C <checkout> -c core.fsmonitor=false worktree remove <path>`, never with `--force`, so a file-system monitor cannot answer Git's own check before it deletes.
If Git refuses, report its error and leave the worktree.
Read back that `git -C <checkout> worktree list --porcelain` no longer lists the path and that nothing exists there, record the removal in the task note, and report it.
The branch stays; deleting a branch is a separate action the user authorizes.
