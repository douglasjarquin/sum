---
title: Registered projects - Plan
type: feat
date: 2027-01-01
artifact_contract: ce-unified-plan/v1
product_contract_source: user-request
execution: code
---
# Registered projects - Plan

## Goal Capsule

- Objective: Sum gives the operator what firstmate's projects give its captain: a private list of the repositories they work in, standing defaults per repository, one procedure for adding and removing them, and the firstmate rules for project instructions.
- Means: Instructions, one optional private registry file, one optional private brief-include file, and one default delivery flow in Finish; no script, service, or setup step.
- Authority: The user's request ("inspired by https://github.com/kunchenguid/firstmate/tree/main, i want to implement projects for the same reasons that firstmate does (custom instructions per project, etc)"), their scope choice of full firstmate parity, their corrections: "no, just what firstmate does. dont step on my herdr worktree features" and "sum is herdr app only now", and their answers to D1 to D6 recorded in "Decisions" below.
- Execution profile: This document is research and a plan; each layer below is one separately reviewable PR.
  D1 to D6 are answered, so every layer may be built in order.
- Stop conditions: A layer that changes Sum's merge or delivery authority without independent root review, or any step that would move, rename, remove, or reconfigure a worktree, space, or setting the Herdr app made.
- Completion owner: The user approves the plan, merges each PR, and decides adoption.

---

## Product Contract

### Summary

A *registered project* is one line in a private Markdown file that names a repository checkout, describes it, and carries the user's standing defaults for work in it.
The lead resolves every request to a registered project (or to none) and passes that project's defaults explicitly into each brief and into Finish.
An unregistered repository gets no project defaults and is otherwise handled like any other task.
A new `sum-projects` procedure owns the registry format and the add, clone, create, and remove lifecycle.
Project instructions follow firstmate exactly: committed project knowledge lives in the target repository's own `AGENTS.md`, helpers may correct it but never extend it, and one private home-wide include is appended to every helper brief.
Delivery is not a per-project setting: Sum gains one default flow for approved change work, draft PR, independent review, then ready (D3).
Read-only investigation and review deliver nothing, and stricter delivery rules in a target repository's own instructions still apply.

### Problem Frame: why firstmate has projects, and what Sum already covers

Firstmate's project concept was read from its public repository at commit `6f4b9eea` (2027-01-01): `.agents/skills/project-management/SKILL.md`, `.agents/skills/operational-home-layout/SKILL.md`, `AGENTS.md` sections 1, 6, 7 and 11, the headers of `bin/fm-project-mode.sh`, `bin/fm-project-capacity-lib.sh`, `bin/fm-brief.sh` and `bin/fm-ensure-agents-md.sh`, and `docs/configuration.md`, `docs/architecture.md` and `docs/hc-backend.md`.
The first plan's F1 to F11 summary (kept in the operator's private notes) matches that source; the corrections are noted inline below.

| Problem firstmate's projects solve | Firstmate's mechanism | Does Sum solve it today? |
| --- | --- | --- |
| P1. The agent must know which repositories exist and where their checkouts are, so "fix the login bug in billing" needs no path. | F1 registry `data/projects.md`, one line per project; F2 clones flat under `projects/`; F10 intake resolution. | No. Work says to read "the target repository instructions" but never says how a request picks its repository; the user or the working directory supplies the path. |
| P2. Each repository has a standing delivery posture, so the captain does not restate "open a PR" or "keep it local" for every task. | F3 mode token (`no-mistakes`, `direct-PR`, `local-only`, `no-mistakes-prod-only`), resolved at intake and passed explicitly to brief and spawn; a current instruction wins. | No. Finish: "Perform only delivery the user authorized: commit, push, PR creation, publication, merge, and deployment are separate actions." Authority is per task. |
| P3. Some repositories may be merged by the agent when work is green and in scope. | F4 `+yolo`, off by default, set only on the captain's word; never a red merge; destructive, irreversible and security-sensitive merges still escalate. | No, by design. Finish: "Only the user merges unless they explicitly granted merge authority for this task." |
| P4. Branches in third-party repositories should not read as agent-authored. | F5 `branch=<prefix>` overriding the default `fm/`. | Not a problem in Sum: Sum imposes no branch prefix. |
| P5. Non-GitHub forges and human-written PR text. | F6 `forge=` and `pr=manual` tokens, consumed by firstmate's forge adapters and its no-mistakes pipeline. | Not a problem in Sum: Sum has no forge adapters and no pipeline that rewrites PR text; Finish already defines PR body rules. |
| P6. A repository whose machine-local resource (a heavy suite, a device) serves only a few workers at once. | F7 per-machine `config/project-capacity`; a spawn at the cap is deferred, not launched. | Partly. Optional routing reservations take `--repository owner/repo --repository-limit N`, and the factory has per-repository lane limits, but plain Work with no routing has no cap. |
| P7. Standing private instructions for every worker. | F8 `config/brief-include.md`, appended verbatim as the last section of every ship and scout brief; home-wide, not per project. | No equivalent file. |
| P8. Project knowledge for every contributor stays with the project and stays lean. | F9 committed project `AGENTS.md` (with a `CLAUDE.md` pointer), which workers load because they run in a worktree of the project; workers only correct it, humans extend it; posture and private strategy stay out. | Half. Work reads target instructions and helper harnesses load them, but Sum states no rule for writing them. |
| P9. Adding, cloning, creating, initializing and removing a repository are done one consistent, consent-bound way. | F11 `project-management` skill, with consent to exact owner, name and visibility for a new remote, and a removal preflight. | No. Cloning and repository creation are ordinary actions under Sum's general authority rules, with no procedure or preflight. |

F1 correction: firstmate's registry also "rebuild[s] an absent or stale project registry from the clones", because the clone directory and the registry are kept one to one.
F8 correction: the include applies to ship and scout briefs; secondmate charters never take it.
F11 addition: before adding a project firstmate checks its secondmate routing table; Sum has no secondmates, so that step has no counterpart.

D3 answers P2 differently from firstmate: the user wants one delivery flow that is Sum's default for approved change work, not a per-project posture.

### Requirements

- R1. With no registry file and no include file, every Sum procedure behaves exactly as today, except the project-instruction rule in R5 and the default delivery flow in R9.
- R2. The registry is one private Markdown file outside every repository; the lead reads it with ordinary file tools and edits it only on the user's explicit instruction in the moment.
- R3. For every request the lead resolves the project independently: an explicit project wins, a clear follow-up inherits its referent, otherwise match the registry, work under way, and repository code; proceed on one confident match and name it; ask one question when several or none plausibly match.
- R4. The lead passes each resolved default explicitly into the helper brief and the task note; helpers never read the registry, and a current explicit user instruction wins over every default.
- R5. Every helper brief says a target repository's `AGENTS.md` and `CLAUDE.md` may be edited only to correct factually wrong text, never to add knowledge, and that Sum never writes registry defaults, private instructions, or fleet posture into them.
- R6. When the private include file exists, its text is appended verbatim as the last section of every interactive helper brief and defers to every other section.
- R7. Creating a remote repository and removing a clone are one-way doors that need the user's explicit consent to exact values; removal first passes a preflight and stops on any finding.
- R8. Sum never moves, renames, removes, or reconfigures a worktree, space, or setting the Herdr app made, and never changes the app's `worktrees.directory`.
- R9. Sum's default delivery for approved change work is a draft PR, then independent review, then marking the PR ready once the candidate is complete; no per-task ask is needed for those steps, read-only investigation and review deliver nothing, a current user instruction or a stricter rule in the target repository's own instructions that narrows delivery wins, and merge stays with the user unless a project carries merge authority (D4).

### Key Decisions

- KD1. **Instructions, not a parser.**
  Firstmate needs `bin/fm-project-mode.sh` because its bash scripts consume registry values mechanically (spawn refusal, fleet sync, home seeding).
  Sum has no mechanical consumer, so the lead reads the Markdown line itself.
  Parity needs no script or helper.
- KD2. **Unregistered means no project defaults.**
  Firstmate resolves an unregistered project to its strictest posture and reports the gap.
  An unregistered repository in Sum gets no merge authority and no capacity cap, and its approved change work gets the same default delivery flow as any other (R9); the lead mentions the registration gap once.
- KD3. **Private files live beside the routing policy.**
  `docs/routing.md` already places the operator's private routing policy at `~/.config/sum/routing.json`, mode `0600`.
  The registry is `~/.config/sum/projects.md` and the include is `~/.config/sum/brief-include.md`, same mode, never committed.
- KD4. **Registered paths are never moved.**
  A linked worktree's `.git` file, including one the Herdr app made, records its main checkout's absolute path, so moving a main checkout breaks its worktrees.
  Only repositories Sum clones go to `projects/<name>` inside the Sum checkout (D2); an existing checkout is registered where it is and never moved into `projects/`.
- KD5. **Each authority change is a separate layer.**
  The default delivery flow and standing merge authority change Finish's policy and need independent root review; each ships as its own PR.

### Scope Boundaries

- Out: anything firstmate's project concept lacks; D1 chose parity only.
- Out: per-project delivery modes of any kind (D3).
- Out: changes to the Herdr app, its mods, its settings, its spaces, or worktrees it made.
- Out: the GitHub Projects factory, the optional Go application under `apps/sum/`, and `tools/route/`; none changes.
- Out: the items in "What to leave out" below.

---

## Planning Contract

### The model

A registered project is a repository checkout the user chose to name.
The registry is `~/.config/sum/projects.md`:

```text
# Sum projects (private; do not commit)

- billing [max=2 +merge=github.com/acme/billing] - invoicing service and its admin UI (added 2027-01-01)
- notes - personal scripts with no remote (added 2027-01-01) ~/src/notes
```

Each line carries the name, optional bracket tokens, a description, the date added, and, for a checkout registered in place, its absolute or `~/` path.
A line without a path names a clone Sum made at `projects/<name>` inside the Sum checkout, as firstmate derives the path from the name (D2).
A line with a path names an existing checkout registered where it is (KD4).
So the registry keeps a path column, but only for in-place registrations; recording an absolute path for a `projects/` clone would go stale whenever the Sum checkout moves.
Neither the name nor the path identifies the repository for authority: a `projects/<name>` path resolves against whichever Sum checkout is current, and a checkout's `origin` can change.
So a merge grant names the forge repository the user confirmed, and Finish checks that identity against the live PR (see the Fields table).
The registry is not documentation: the description only helps intake matching, and project knowledge stays in the repository.

What is private to the operator: the registry, the include file, the resolved defaults recorded in task notes, and routing policy.
None of it enters a target repository, a commit, or PR text.
What is committed in a target repository: that repository's own `AGENTS.md`, `CLAUDE.md`, and other instructions, which Sum reads and, through helpers, only corrects.

This keeps "There is no Sum build, setup, initialization, or service": both files are optional ordinary files the user may never create, no procedure requires them, and nothing runs in the background.
`docs/architecture.md` says "There is no required Sum executable, registry, task database..."; the word "required" stays true, and the sentence gains a pointer to the optional registry.
No script or helper is needed for parity (KD1).
The removal preflight and capacity count are a handful of read-only `git` and `hc ls` calls the lead already knows how to make.

### Fields

| Field | Form | Default | Who may change it | How the lead applies it | Sum rule it touches |
| --- | --- | --- | --- | --- | --- |
| Name | First text on the line; unique; equals the directory name under `projects/` for clones Sum makes | None; required | The user, at add | Intake matching (R3); task note `Project` row; never used as routing identity | Work "Read the approved goal ... and target repository instructions" |
| Description | Text after ` - ` | None; the lead proposes one at add, the user confirms | The user | Intake matching only | None |
| Added | `(added YYYY-MM-DD)` | The add date | Set once at add | None | None |
| Path | Absolute or `~/` path at line end, only for a checkout registered in place | Omitted: `projects/<name>` inside the Sum checkout, for a clone Sum made | The user, at add; never rewritten to move a checkout | Source checkout for helper worktrees; removal target; `--project owner/repo` for routing is read from this checkout's `origin`, as today | Work's worktree rule; routing's `--project` |
| Merge authority | `+merge=<host>/<owner>/<repo>`, the forge repository identity the user confirmed when granting it | Off | Only the user, explicitly; the lead never proposes it | Finish may merge a PR that is green, fully checked and reviewed, and in scope; before merging it re-reads the live PR and merges only when the PR's base repository equals the granted identity and its target branch and head equal the reviewed ones, otherwise it withholds the merge and reports the mismatch; never red or with a required check unreported; never destructive, irreversible, security-sensitive, or a production deployment; reports the merged URL | AGENTS.md "Only the user merges or authorizes production changes unless they explicitly delegated that action"; Finish's "for this task" wording widens to a standing project grant (D4) |
| Capacity | `max=N`, a positive integer | None: uncapped | The user | Before launching a builder for the project, count that project's live builders from task notes and `hc ls` working directories; at the cap, record the work as queued and launch nothing; when routing reservations are in use, pass `--repository owner/repo --repository-limit N` | Routing's per-repository reservation limit; factory lane limits are unaffected |

Delivery is not a field (D3): approved change work, registered or not, uses the default flow in "Default delivery flow" below, and read-only investigation delivers nothing.
Review is not a field either.
Work's "After collecting the builder's final report, the lead launches a separate reviewer" applies to every builder's candidate, and in the default flow that review is the gate for marking the PR ready.
The include file is not a field: it is home-wide, as in firstmate.

### Custom instructions per project

Firstmate delivers per-project instructions in exactly one way: the project's committed `AGENTS.md` (with `CLAUDE.md` as a real two-line `@AGENTS.md` pointer), which a worker's harness loads because the worker runs in an isolated worktree of that project.
Firstmate never writes that file; a worker may edit it only to correct factually wrong text, never to add missing knowledge, because "every entry taxes every agent session of that project"; additions are deliberate human edits.
Fleet posture and private strategy stay out of it.
A manual utility, `bin/fm-ensure-agents-md.sh`, can create the skeleton and pointer, but no brief runs it.
Separately, `config/brief-include.md` gives private standing instructions to every worker, home-wide, not per project.
The registry holds only posture tokens, and firstmate's project-management skill says not to turn it into documentation.

So firstmate has **no private per-project instruction text**.
Its per-project custom instructions are committed, shared with every contributor, and written by humans.
Sum already has that mechanism: helpers run in worktrees of the target repository and load its instructions, and Work reads them into the brief.
What Sum adds for parity is R5 (corrections only) and R6 (the home-wide include); D1 chose exactly that.

### Default delivery flow

What Finish said before L2 about draft PRs, review, and promotion:

- "Perform only delivery the user authorized: commit, push, PR creation, publication, merge, and deployment are separate actions."
  Every push and every PR needed the user's authorization for that task.
- "Only the user merges unless they explicitly granted merge authority for this task."
- "For a requested PR, use the [PR template]..."
- "An authorized draft PR may hold `published` before the other marks; it stays a draft and claims no completion."
- The candidate table's `complete` row: "Report completion; the user decides merge."
  Finish named no step that marks a draft ready.
- For an enrolled factory only, Finish defers to the factory's draft PR review gate (`skills/sum-project-factory/references/operations.md#review-and-promotion`), which already keeps a PR draft while review or checks are outstanding and marks it ready after re-reading the live head.
  That gate matches the flow the user described ("I think this is managed by a some skill today"); this plan does not assume it is the skill the user had in mind.
  Outside the factory nothing made that order the default.

Work's brief list added the PR body rule only "For a helper authorized to create or rewrite a PR body", so a builder opened a PR only when the user authorized one for that task.

What L2 changed so the flow is the default without a per-task ask:

- Finish's first delivery sentence became two:
  "Deliver approved change work through the default delivery flow below."
  "Beyond that flow, perform only delivery the user authorized: merge, deployment, publication beyond the PR, production changes, and force-pushing a shared branch are separate actions."
- A new "Default delivery flow" subsection in Finish says:
  - The default for approved change work is a draft PR, then independent review, then ready, with no per-task ask.
  - Read-only investigation, review, catch-up, and status requests deliver nothing.
  - A current user instruction for the task or repository ("don't push", "keep it local", "no PR") overrides the default, and so does a stricter delivery rule in the target repository's own instructions; the narrowest rule is followed.
  - The builder, or a maintainer working directly, commits the owned paths, pushes the task branch (never the default branch), and opens a draft PR.
    Because a PR is visible to others, it first confirms the remote is the target repository, the branch is the task branch, the commits and body hold no secrets or private operator text, and the body follows the PR template and PR body rules.
  - The lead, or the maintainer, has a separate reviewer inspect the frozen candidate under Work while the required checks run; a blocking finding keeps the PR a draft and supersedes the candidate.
  - When the candidate is `complete`, the lead, or the maintainer, re-reads the live PR, confirms its head equals the reviewed and checked identity, marks it ready, and reads back the non-draft state.
    Builders and reviewers never mark a PR ready.
  - A draft is never marked ready merely to start a check; a required check that cannot run on a draft stays a recorded blocker.
  - With no remote, or when the account cannot push or open the PR, delivery stops at a clean local branch ready to push and says so; Sum never creates a remote or a fork to satisfy the default.
  - An uncertain push or PR creation is reconciled under Resume before it is repeated.
  - For an enrolled factory, the factory's gate adds its registration, linkage, and promotion checks.
- "For a requested PR" became "For every PR".
- The draft sentence became "A draft PR may hold `published` before the other marks; it stays a draft and claims no completion until it is marked ready."
- The `complete` row became "When a draft PR carries this identity, mark it ready under the default delivery flow and read back the non-draft state; report completion; the user decides merge".
- Work's brief list gained an item that states a builder's delivery: by default push and open a draft under Finish's flow, with its pre-push confirmations, never marking it ready, or the narrower delivery a current user instruction or the target's own rules require.
  The PR body item now covers "a builder that opens a PR, or any helper that creates or rewrites a PR body".
- The merge sentence is unchanged here; D4 changes it in its own layer.

"Perform only delivery the user authorized" is a policy sentence in `skills/`, a declared policy path in `VERIFY.md`, so this layer needs independent root review.
The AGENTS.md sentence "Only the user merges or authorizes production changes unless they explicitly delegated that action" does not change.
The factory's gate does not change; it already implements the same order for factory work.
The `published` mark is unchanged: a delivery that stops at a local branch, by instruction or for lack of a remote, holds no `published` mark and claims no completion, as before.

Settled in L2 (these were open in the plan; each choice is the more conservative one):

- A repository without a remote, or where the user's account cannot push or open a PR, cannot reach a draft PR.
  Delivery stops at a clean local branch ready to push and reports it; Sum never creates a remote or a fork.
- Who marks ready: the lead in the native workflow, or the maintainer working directly, after the passing review and check results are recorded; builders and reviewers never do.
  Finish already gives the lead the delivery accounting, and the factory's coordinator plays the same part.
- A required check that runs only on a ready PR keeps the PR a draft as a recorded blocker, as in the factory gate, rather than being a reason to promote.

### Settled in L3

L3 built the registry format and add in `skills/sum-projects/SKILL.md`, intake resolution in Work's "Resolve the registered project", the registry template, and the task note's `Project` row.
These choices were open or unstated in the plan; each is the more conservative one.

- With no registry file, Work skips resolution and never mentions registration, so R1 holds exactly; with a registry, an unregistered repository is mentioned at most once (KD2).
- Bracket tokens are reserved, and L3 defines and applies none; the lead tells the user once that a token has no effect, so no line carries authority before L5 and L6 define their fields.
- Add also refuses a checkout already registered under another name, because two lines for one checkout would make resolution ambiguous; names are compared ignoring case.
- A name is one word of letters, digits, `.`, `-`, or `_`, so a line parses without guessing and the name can later be a directory under `projects/`.
- An unreadable registry stops resolution with a private report and one question instead of falling back to the working directory.
- L3's registry records no repository identity, so "no longer that repository" is checked structurally: the path exists, is its Git checkout's top level, and is a main checkout.
  Binding authority to a forge repository identity stays with L5's merge grant.
- The task's resolved project holds for the rest of the task, including after Resume; only a new explicit user instruction changes it.
- The `Project` row records name, checkout path, and resolution source; L5 and L6 add the merge grant and capacity.
- Add's warning and never-move rule say that moving a main checkout *can* break its linked worktrees, following L1's review 3 on KD4, whose correction belongs to L1's branch.
- The website skills page names `sum-projects` in a paragraph, as it does the factory, because its browser test fixes the four-procedure row list; `templates/README.md` gained one index line.

### Settled in L4

L4 built clone, create, unregister, and delete with its preflight in `skills/sum-projects/SKILL.md`, the `.gitignore` comment, and the house-rules scan exclusion with its test.
It follows the removal preflight, scan exclusion, and worktree-link wording of the newest plan on L1's branch, which this copy predates.
These choices were open, differed from the plan, or were narrowed by the lead's brief; each is the more conservative one.

- Create is local only: `git init` at `projects/<name>`, with no remote, forge call, or push.
  The plan's "Create with `gh`, then clone and add" is not built; creating a forge repository, adding a remote, or pushing stays a separate outward action that needs the user's explicit instruction naming the owner and visibility, and is never a default.
- Clone accepts only an `https://`, `ssh://`, or SSH `host:path` source, exactly as the user gave it, and refuses other transports, local paths, a leading `-`, credentials, and a query or fragment; it runs `git clone -- <source> <destination>` with no other option and runs none of the repository's code.
- A name that becomes a directory must also start with a letter or digit, so it is never `.`, `..`, or hidden, and an invalid default name leads to a question rather than a repaired name.
- Only a sanitized identity, host and repository path, is shown or recorded, never a remote URL.
  Clone and create record that identity in the new entry; the registry format that carries it arrives with L3's repair, so the two must be joined when the branches merge.
- A clone is registered only after it succeeds and passes the checkout check; a conflict found on re-reading the registry, or a failed registry write, leaves the clone unregistered and reported, never deleted.
- Delete resolves the target's real path, requires it to be a direct child of the Sum checkout's real `projects/` directory and the path the line names, refuses a symlinked target or `projects/`, and refuses a clone holding a symlink that leads outside it; it repeats those checks immediately before `rm -r`.
- The preflight reads only live branches and tags (`ls-remote --branches --tags`), so forge-only refs such as pull-request heads neither count as evidence nor make every clone fail on missing objects.
- Beyond the plan's seven steps, the preflight also stops on a merge, rebase, cherry-pick, revert, or bisect in progress, on an initialized submodule, and on a Git `modules` or `lfs` directory, because those hold state it does not compare with a remote.
- Step 1 of the preflight names terminals in spaces the Herdr app made, and no step creates, removes, or changes a worktree or space.
- The preflight does not read reflogs, local Git configuration, or hooks, so a commit reachable only from a reflog, or a customized hook, is not protected.
- The Herdr app's presentation of a clone is stated as read from its documentation and worktree mod, not exercised.
- `skills/README.md`'s index line now names clone, create, and remove; the website skills page still describes add only and was left unchanged.

### Settled in L5

L5 built standing merge authority: the `+merge=<host>/<owner>/<repo>` token and its grant, revocation, and voiding in `skills/sum-projects/SKILL.md`'s "Merge authority", and Finish's "Standing merge authority" subsection.
It follows the L5 unit, Fields row, and risks of the newest plan on L1's branch, which this copy predates, and builds on the default delivery flow as it stands on L2's branch, linked rather than edited.
`gh` behavior was taken from the installed gh 2.108.0 help only; no merge was run anywhere.
These choices were open, differed from the plan, or were narrowed by the lead's brief; each is the more conservative one.

- Chosen conservatively, for the user to confirm: Finish withholds a merge that it can see would start a deployment or release, following the plan's "never ... a production deployment", while Projects tells the user at grant that a grant on a repository whose default branch deploys on merge is a grant to deploy, because Sum cannot see every deployment trigger.
  The wider alternative is that a grant given after the user was told of a deploy-on-merge definition covers the deployment that the merge itself starts.
- Chosen conservatively, for the user to confirm: Sum merges only when the repository allows exactly one merge method; when it allows more than one, the lead asks the user which method to use for that PR, because GitHub exposes no repository default that Sum could follow without choosing.
- Chosen conservatively, for the user to confirm: a merge is withheld when the base branch has a merge queue or when the lead cannot rule one out from the forge; the installed help documents no read that rules one out, so on GitHub this step may withhold every merge until such a read is established.
- Chosen conservatively, for the user to confirm: only GitHub, through `gh pr merge --match-head-commit`, is known to make a merge conditional on the reviewed head, so a grant on another forge is recorded but every merge there is withheld.
- Before merging, the live PR must be open, not a draft, from the same repository, without auto-merge, at the recorded base and head branches and the reviewed head, `MERGEABLE` and `CLEAN`, with no review required or changes requested, and with every check succeeded, neutral, or skipped, so a failing or pending check that is not required still withholds the merge.
  The field names come from the installed help; their values follow GitHub's documented model and were not exercised.
- Finish's "Only the user merges unless they explicitly granted merge authority for this task" stays unchanged, with one sentence beside it naming the standing grant, instead of the plan's rewording of "for this task"; the substance is the same, and the sentence the AGENTS.md merge rule rests on is kept word for word.
- The grant is its own operation on the user's explicit instruction; add, clone, and create never propose or ask about it, narrowing the plan's "Confirm the name, path, description, merge authority, and capacity" at add.
- A PR registered to an enrolled GitHub Projects factory is outside every grant, and the factory's rule governs it: "A human operator or separately authorized process merges."
- "Don't merge this one" withholds that merge and leaves the token; the user's word to revoke removes the token; both take effect at once because Finish reads the registry again before every merge.
- The token sits in square brackets between the name and the description of the registry line as L3's repair defines it (name, description, added date, identity, path), and its identity is the line's recorded identity.
  Granting and merging both require the token's identity to equal the recorded identity and the live one that L3's identity command prints; a recorded `no-remote`, an `unverifiable` result, a failed command, or any other output refuses the grant or voids it.
  The links to that command's section resolve once this branch is joined with L3's repair; this branch's copy of Projects predates it.
- The token records no path, so a moved checkout voids the grant when the line's checkout fails the checkout check or its identity differs; a path the user edited to follow a move, with the same identity, is not distinguished.
- The merge names the PR by URL, passes `--match-head-commit` and exactly one method flag, and never `--auto`, `--admin`, `--delete-branch`, `--disable-auto`, `--repo`, a subject, or a body; a refused merge is reported and not retried with other flags, and an uncertain one is reconciled under Resume.
- L5 changes lines that lower layers own, because each stated that a registry line authorizes no merge or that no bracket token has an effect: the registry sentence and the reserved-token sentence in Projects, the registry sentence in Work's "Resolve the registered project", the template's authority sentence, the registry contract feature row, and the L3 test lines that compare them or forbid `+merge`.
  Those lines conflict with L3's repair when the branches are joined; the task note's new grant line sits in "Goal and authority" so that it does not.
- Projects' description and the skills index line are unchanged.

### Settled in L6

L6 built capacity and worktree placement: the `max=N` token in `skills/sum-projects/SKILL.md`'s "Capacity", Work's "Capacity of a registered project" and "Task worktree for a registered project", and Finish's "Sum-made worktrees".
It follows the L6 unit, the Fields table's capacity row, D5, and "Worktrees, clones, and the Herdr app" of the newest plan on L1's branch, which this copy predates.
As that section requires, the app's rule was read again from the installed source: Herdr.app 0.1.21, its `AGENTS.md`, and the shipped `mods/worktree/main.js` (functions `root`, `slug`, `git`, and `repoOf`, and method `create`); HC 0.1.23's `hc --help` and `hc schema` and the app's `herdr-app commands` list no worktree operation.
The stated rule was compared with the mod's own functions, loaded read-only with stubbed app imports and run against disposable repositories and scratch settings, never the app's settings or its worktree directory: every accepted case gave the same path, and every other case stops or refuses in Sum.
Nothing was exercised in the Herdr app.
These choices were open, differed from the plan, or were narrowed by the lead's brief; each is the more conservative one.

- Chosen by the lead after review 2, for the user to confirm: Work pins one SHA-256 digest of the whole installed worktree mod file.
  When it differs, the lead creates no worktree, tells the user that the Herdr app's worktree mod has changed since Sum's rule was read, and asks once for the task whether to work in the registered checkout or to wait until Sum's rule is read again in maintenance; it infers nothing else from the difference and never reads the changed file to apply its rule.
  Cost, plainly: any Herdr update that touches that file stops Sum-made worktrees until Sum is updated, even when the update has nothing to do with where worktrees go, and review 1 found that most recent app versions changed that file; until then each registered project's task needs the user's answer before a writer launches.
  Repair 1 had pinned only the parts of the file that build the path; review 2 made seven one-line edits outside those parts, through member or compound assignment, `Object.assign`, the import line, and the branch text, each of which moves the app's worktree while every one of those digests still matched.
  A text check over parts of another program's source is a heuristic and cannot be made a proof, and a wrong path would step on the app's worktree features, so repair 2 went back to the whole file, which has no such gap.
  Neither pin sees a change in the app's runtime behind an unchanged file, such as what `appHome()` or `home()` return.
  The wider alternative, letting the lead read the functions and apply them at run time, is what the plan's reviews showed is easy to get wrong.
- Chosen conservatively, for the user to confirm: Sum reads the app's home folder and the user's home folder from the running app's own environment, and stops when the app is not running, when its `HOME` differs from the lead's, or when `HERDR_APP_HOME` is set in one and not the other or differs.
  Cost: with the app's window closed, or a lead started with other folders, Sum creates no worktree and the registered project's writers wait for the user.
- Chosen conservatively, for the user to confirm: Sum creates a worktree only for a task branch whose name uses ASCII letters, digits, `.`, `_`, `-`, and `/` and starts and ends with a letter or digit, where the app's folder is the name with each `/` replaced by `-`; for any other name the lead chooses one in that form or asks the user.
  Cost: a task branch named with non-ASCII letters, spaces, or symbols is never used for a Sum-made worktree; the lead renames it or asks.
  The wider alternative is to state the app's whole folder rule, with Unicode normalization, Unicode letter, mark, and number classes, trimming, and a hash for names that leave nothing, which depends on the Unicode version of the app's JavaScript engine.
- Chosen conservatively, for the user to confirm: Sum stops on settings the app would quietly accept, such as `worktrees` that is not an object, a `settings.json` whose top level is not an object, or a directory of `/`, instead of following the app there.
  Cost: with such a setting, Sum creates no worktree until the user changes the setting or says to work in the registered checkout for a task.
- Chosen conservatively, for the user to confirm: when a Herdr worktree command appears, Sum uses it in place of plain Git, but asks the user first if it would also create, name, or close a space, because Sum otherwise creates no space.
  A worktree made that way gets no token, so Finish never removes it; cost: the user removes each one through the app.
- Chosen conservatively, for the user to confirm: Finish removes a Sum-made worktree only after its PR is merged or closed, or on the user's word, and only when it is clean by the removal preflight's standard plus the checks the first review of L4 asked for: an ignored file, an edit hidden by `--skip-worktree` or `--assume-unchanged`, a per-worktree ref, or a commit that only the worktree's own HEAD history holds, which includes one left behind by an amend or rebase, keeps the worktree for the user.
  Repair 2 added, after review 2, that the worktree's own Git directory holds only what `git worktree add` and ordinary commits, fetches, and rebases write there, because `git worktree remove` also deletes a per-worktree `config.worktree` or `info/sparse-checkout`, which is the user's.
  Cost: a worktree where a build left ignored output, or whose history was amended or rebased, is usually left for the user, so Sum-made worktrees will often accumulate until the user removes them in the app.
  Both the clean check and the non-forced remove run with `core.fsmonitor=false`, as the newest removal preflight does, because a stale file-system monitor otherwise lets `git worktree remove` delete an uncommitted edit, which repair 1 reproduced.
- Chosen conservatively, for the user to confirm: a writer for a registered project always works in a Sum-made worktree and never in the registered checkout, unless the user says so for the task.
  Each task gets one worktree before its first writer; later writers of the same task, such as a repair worker after review, reuse it one at a time on the same branch once the previous writer is `closed`, after the lead confirms the record, the token, and Git's listing, as repair 1 settled after review 1 found repairs read as forbidden.
  Repair 2 added, after review 2, that before such reuse `hc ls` shows no live terminal inside the worktree.
  Cost: whenever a step stops or refuses, the task's writer waits until the user says to work in the registered checkout for that task or the cause is fixed; a worktree found after an uncertain add is left for the user, never given a token.
  Cost, named after review 2: a task whose branch already exists, locally or on `origin`, such as a pushed PR branch the user asks to continue or one from work before L6, never gets a Sum-made worktree; the lead says the branch exists, that the app's own New worktree can open an existing local branch, and that the user can say to work in the registered checkout for this task, which puts the writer in the user's own checkout.
  The wider alternative, which review 2 describes and the app itself does, is to add a worktree for an existing local branch that no worktree has checked out, with `git -C <checkout> worktree add <path> <branch>` and the same path and token steps; it is left for the user to choose.
- Chosen conservatively, for the user to confirm: a line whose square brackets hold a token starting with `max`, in any letter case, but that is not an entry, such as one with `max=0`, `max=02`, `MAX=2`, or two `max` tokens, never means no ceiling: whether it was malformed at intake or became so later, the lead resolves nothing for the repository it names, launches no writer, and asks the user to correct it.
  Cost: a typo in the token stops writers for that project until the user fixes the line, and the project also loses its merge grant and worktree placement meanwhile.
  Repair 1 made this true at intake too, after review 1 found the first build let such a line fall through to an unregistered repository with no ceiling.
  Repair 2 made a case variant such as `MAX=2` a malformed `max` token rather than an unknown one, after review 2 found that `[MAX=0]` otherwise ran the project with no ceiling while `[max=0]` stopped it.
- Chosen conservatively, for the user to confirm: a writer counts toward N in every state but `closed`, including `uncertain` and a `cancelled` row not yet closed; cost: a stale row holds a slot until Resume settles it.
- The lead does not pass N to routing as `--repository-limit`, which the plan's Fields row suggested: routing persists one limit per reservation namespace and refuses an admission whose limits differ from live reservations, so a changed N or a one-task override would block unrelated launches.
  Both gates apply independently, so the smaller ceiling wins, and `tools/route` is unchanged.
- The count comes from the lead's task notes only, not also from `hc ls` working directories as the Fields row suggested, because `hc ls` also lists the user's own terminals in the app's spaces, and an idle shell there would hold the ceiling.
- Positive evidence for removal is the task note's record plus a random token the lead writes to `sum-worktree` in the new worktree's own Git directory, so a worktree the app later makes at the same path after the first was removed is never taken for Sum's.
- The branch starts from the freshly fetched base commit with `--no-track`, so the new branch has no upstream; the app's own New worktree starts a new branch from the space's `HEAD`, which does not change the path.
- L6 covers only this computer: the registered checkout, the lead, and the Herdr app run on it; for work on another machine Sum creates no worktree.
- A `/.bare` layout's working checkouts are linked worktrees, which L3's checkout check refuses to register in place; the rule still names a main checkout whose own directory is `.bare` after its parent, as the app does.
- L6 adds two lines to `templates/task.md` and one to `templates/projects.md`, which the plan's file table did not list for L6, because the count and the removal evidence live in the task note and the template documents the registry's tokens.
- L6 changes lines that lower layers own: Projects' reserved-token sentence, which L5 made name one token, now names two, with a new sentence on separating tokens; and the L3 and L5 tests that compare that sentence, the headings, the template, Work's registry mentions, and the L3 guard that forbade `max=`.
  Those lines conflict with L3's and L5's repairs when the branches are joined.

### Lifecycle

`skills/sum-projects/SKILL.md` owns every step; the lead performs them itself, because each is a short, consent-bound project operation, the way firstmate's hard rule 1 carves them out.

- **Add (register an existing checkout).**
  Confirm the name, path, description, merge authority, and capacity, stating each resolved default rather than asking from scratch.
  As built in L3, add confirms the name, path, and description; merge authority and capacity join this step in L5 and L6.
  A merge grant names the forge repository identity read from the checkout's `origin`, and the user confirms that exact identity, not the name or path.
  Refuse a name already registered, a path that is not a Git checkout's top level, or a linked worktree as the path.
  Warn when another registered checkout has the same directory name, because the Herdr app would put both repositories' worktrees in one `<worktrees.directory>/<repo>/` folder.
  Append the line with its path.
  Two-way door: a private file edit on the user's instruction.
- **Clone.**
  Add intake with a URL.
  Confirm the same values; the destination is `projects/<name>` inside the Sum checkout; refuse an existing destination.
  Run `git clone`, then append the line (with no path) only after the clone succeeds; if the registry write fails, report the clone rather than deleting it.
  Two-way door.
- **Create.**
  A new remote repository is outward-facing and a one-way door.
  Propose owner or organization, name, and visibility (default private), and obtain explicit consent to those exact values; a stated default never replaces consent.
  Create with `gh`, then clone and add.
  A repository the user wants with no remote instead gets `git init` at an unused `projects/<name>` and no remote call; the request to create it authorizes that local initialization but no remote.
  A new repository has no commit, so tell the user it needs a first commit before work can start.
- **Initialize.**
  Firstmate's initialize runs `no-mistakes init` and `doctor` for pipeline projects.
  Sum has no pipeline and no setup, so there is no initialize step (see "What to leave out").
- **Remove.**
  Two levels.
  *Unregister* removes the line only, a two-way door on the user's instruction.
  *Remove the clone* is destructive: obtain an explicit decision naming the project, then run the preflight and stop on any finding before changing anything.
  Sum removes only clones under `projects/`; a checkout registered in place is only ever unregistered.

Removal preflight, all read-only:

1. Task notes and `hc ls`: no unfinished assignment, queued work, or live terminal whose working directory is in the checkout or any of its worktrees.
2. `git worktree list`: no linked worktree at all, including ones the Herdr app made; the user removes those through the app's Remove worktree, and Sum never does.
3. `git status --porcelain --ignored` in the checkout: clean, with no untracked and no ignored files.
   Ignored files can hold local configuration, data, or build output the user wants, so any entry is a finding.
4. Detached HEAD: if `HEAD` is detached, its commit is reachable from a remote-tracking ref.
5. Local-only refs: no local branch ahead of its upstream or without one, no tag, note, or other ref outside `refs/remotes/` whose commit no remote-tracking ref reaches, and no stash entries.

Any finding, and any result the lead cannot interpret with certainty, stops removal: the lead reports it and preserves the clone until the user decides.
Only after a clean preflight does the lead delete the checkout directory and its line.
A registry line whose path no longer exists is removed on the user's word so the registry matches reality.

### Clones inside the Sum checkout

D2 puts clones at `projects/<name>` inside the Sum checkout.
What that means:

- `.gitignore` already ignores `/projects/`, under a stale comment naming the retired `sumctl project enroll` clones (#349).
  The line stays; only its comment changes, to say the directory holds repositories `sum-projects` cloned.
  This is the clone layer's only `.gitignore` edit.
- An ignored directory does not make the checkout dirty: `git status` omits ignored files, so Update's "Confirm `git status` is clean" and `git pull --ff-only` leave `projects/` alone.
  Nothing in Sum runs `git clean -x`.
- One check does read ignored files.
  `tests/test_house_rules.py` walks the whole Sum checkout for hand-written `.mjs` files and fails on any outside its grandfathered set, so a clone under `projects/` holding its own `.mjs` file fails Sum's suite even though Git ignores it.
  The clone layer excludes only the root `projects/` directory from that scan, not every directory named `projects`, and adds coverage with a clone under `projects/` that contains such a file.
- The clones follow the Sum checkout.
  If the user replaces or moves the Sum checkout, as happened once at the HC cutover, the clones move or are left behind with it, and every linked worktree of a moved clone (app-made ones included) breaks (KD4).
  Sum never moves the Sum checkout; the lead says this once when the first clone is made.
- KD4 and in-place registration are unchanged: existing checkouts stay where they are, and only new clones go to `projects/`.
- The registry keeps a path column only for in-place registrations (see "The model").
- The Herdr app's worktree mod names a repository after its main checkout's basename, so `projects/billing` is the app's repository `billing`, and its worktrees go to `<worktrees.directory>/billing/<slug(branch)>`, outside the Sum checkout.
- The clone's path sits inside the Sum checkout, but the app does not group by path.
  Its `AGENTS.md` says an unnamed space is called after its first terminal's repository and the default sidebar nests worktree spaces under their repository's space, and the mod finds the repository with `git rev-parse --show-toplevel` and `--git-common-dir` in the folder.
  A space in `projects/billing` therefore resolves to the clone's own repository `billing`, not to Sum.
  This was read from the docs and mod source, not exercised in the app; the clone layer confirms it in the app before it ships.

### Worktrees, clones, and the Herdr app

Read-only inspection of the installed app (Herdr.app 0.1.21, HC 0.1.23): the app's `settings.json` documents only one placement setting, `worktrees.directory` (default `~/.herdr/worktrees`), used by its shipped `worktree` mod.
That mod names a repository after its main checkout's basename, creates `<directory>/<repo>/<slug(branch)>` with plain `git worktree add` from the current `HEAD`, lists with `git worktree list --porcelain`, removes with `git worktree remove` (adding `--force` after confirming a dirty tree or submodules), and opens an unnamed space that nests under its repository's main checkout.
The app has no project list, no clone directory, and no clone command.
HC 0.1.23 (`hc --help`, `hc schema`) exposes no worktree operation, and the app's New worktree is a user-interface action, so Sum cannot ask Herdr to create a worktree today.
A terminal appears in the app only when it carries `herdr.space` and `herdr.tab` labels; the lead terminal here carries them, and its HC-launched helper does not.

| Where firstmate decides placement or presentation | Firstmate | What Sum does |
| --- | --- | --- |
| Clone location | Flat under the home's `projects/` | Flat under `projects/` inside the Sum checkout (D2); existing checkouts stay where they are (KD4). The app has no competing clone convention. |
| Worktree location | Treehouse pools, a separate tool, lease and return slots; spawn asserts the worker is not in the primary checkout | No pool and no Treehouse. Work's "Use Git worktrees and separate branches for concurrent writers" stays. Sum-made worktrees of a registered project use the same plain `git worktree add` at the app's own location, `<worktrees.directory>/<repo>/<slug(branch)>`, reading the setting and never changing it (D5). If Herdr gains a worktree command, Sum switches to it. |
| Worktree cleanup | Teardown returns or destroys its own pool slot after a landed-work proof | Finish removes only worktrees Sum recorded creating in the task note, never with `--force` on dirty or unpushed work; anything unrecorded, including every app-made worktree, is not Sum's. |
| Presentation in Herdr.app | `config/hc-spaces`: label task terminals with `herdr.space` per home or per project; never name a space | Leave out: Sum helpers stay parent-linked, unlabeled children, and Sum creates, names, labels, or closes no space. |
| Clone freshness | Fast-forward clean default-branch clones at session start and after merges | Leave out: it writes to checkouts the app shows, and Sum has no session start. |
| Removal | Refuse while linked worktrees exist | Same, and app-made worktrees count; Sum never removes them. |

Known conflict: if Sum and the app's New worktree pick the same branch, Git refuses the second checkout and the app shows its error; nothing is lost.

### Names

"Project" already means five things in Sum: the GitHub Projects board in the factory (`skills/sum-project-factory/`); a repository identity `owner/repo` in routing (`--project`, the policy's `projects` restriction); the fact source for an approved tag vocabulary in `docs/judgments.md`; a space-scoped `{name, root}` record in the optional Go application (`apps/sum/internal/store/projects.go`); and "an approved project root" for workspace trust in `VISION.md`.
`.gitignore` also keeps the `/projects/` entry from the retired `sumctl project enroll` clones, removed with the runtime in #349; D2 reuses that directory.

The new concept is the *registered project*.
Its routing value is the `owner/repo` of its checkout's `origin`, not its registered name, so routing is unchanged.
The factory keeps its own repository allowlist and does not read the registry.
The Go application's projects are separate and unsynchronized.
Nothing is renamed.
New text says "registered project" on first use in each page and "GitHub Projects factory" for the factory, and the procedure is `sum-projects` (D6).

### Affected files

| File | Change | Layer |
| --- | --- | --- |
| `skills/sum-work/SKILL.md` | Project-instruction rule and include in the brief list; default-flow brief item; intake resolution; passing defaults; capacity check; worktree placement | L1, L2, L3, L6 |
| `skills/sum-finish/SKILL.md` | Default delivery flow; standing merge grant; Sum-made worktree cleanup only | L2, L5, L6 |
| `skills/sum-projects/SKILL.md` (new), `.agents/skills/sum-projects`, `.claude/skills/sum-projects` (symlinks) | Registry format, fields, add, clone, create, remove, preflight | L3, L4 |
| `templates/projects.md` (new) | Registry template with the format and the private-file rule | L3 |
| `templates/task.md` | `Project` row: name, checkout path, and resolution source (L3); merge grant (L5) and capacity (L6) | L3, L5, L6 |
| `skills/sum-review/SKILL.md` | None expected: reviewer briefs take the include through Work | - |
| `AGENTS.md` (and its `CLAUDE.md` pointer) | List `sum-projects`; merge sentence already allows explicit delegation | L3 |
| `skills/README.md`, `docs/architecture.md`, `docs/terminology.md`, `docs/routing.md` | Procedure list; optional-registry sentence; "Registered project" term; where `--project` and `--repository-limit` come from | L3, L6 |
| `docs/features/native.md` | New rows, manual driver, evidence "not-run here" until an authenticated transcript exists | each layer |
| `tests/test_instruction_package.py` | Assertions that briefs name the corrections-only rule and the include placement; default-flow sentences in Finish and Work's delivery brief item; `SKILLS` gains `sum-projects` | L1, L2, L3 |
| `web/src/pages/skills/index.astro`, `web/src/pages/architecture/index.astro`, `web/src/components/Side.astro` | Procedure list and architecture wording | L3 |
| `.gitignore` | Keep `/projects/`; replace its stale comment | L4 |
| `tests/test_house_rules.py` | Exclude only the root `projects/` directory from the hand-written `.mjs` scan; cover a clone there that contains an `.mjs` file | L4 |
| `VERIFY.md` | No change: `skills/` is already a policy file, so every layer needs independent root review | - |
| `apps/sum/`, `tools/route/` | No change | - |

### Assumptions

- The app's behavior is as its installed `AGENTS.md` and `mods/worktree/main.js` describe; nothing was created, opened, or removed to confirm it.
- Helpers load the target repository's `AGENTS.md` or `CLAUDE.md` when launched in its worktree; this holds for the harnesses Sum names but is harness behavior, not Sum's.
- Firstmate's text was read at one commit; later changes are not tracked.

### Risks

- A standing grant in a private file is easy to forget; the task note records the resolved merge grant and capacity for every task so each effect has a visible source.
- Intake matching can pick the wrong project; R3's one-question rule and the named match in the lead's reply are the guard.
- An in-place registry path can go stale when the user moves a checkout; the lead reports a missing path instead of guessing.
- Clones inside the Sum checkout share its fate: replacing the Sum checkout strands or moves them and breaks their linked worktrees.
- The default flow pushes and opens draft PRs for approved change work without a per-task ask; a user who wanted a task kept local must say so in that task.
- A standing merge grant could follow a name or path to a different repository after an `origin` change or a switch of Sum checkout; binding it to the confirmed forge repository identity and rechecking the live PR before merging is the guard.

---

## Implementation Units (layers)

Each layer is one PR from `main`, reviewed independently, with root review because it edits `skills/`.
Each is verified with `mise run verify` and its feature-map row; native behavior stays "not-run here" until an authenticated transcript exists.

### L1. Project instructions (smallest end to end)

Delivers R5 and R6 with no registry: Work's brief list gains the corrections-only rule for `AGENTS.md` and `CLAUDE.md` and the optional `~/.config/sum/brief-include.md`, appended last, static, never executed, delivered as a private brief file behind a short pointer; an unreadable include path is reported privately and the brief is not sent.
Verified by tests asserting both brief requirements exist in Work and by a manual transcript where a helper brief ends with the include.

### L2. Default delivery flow

Delivers R9 as the Finish and Work sentence changes in "Default delivery flow", for approved change work, with no registry.
Verified by text tests on the changed Finish sentences and Work's delivery brief item, feature rows for the static contract and the live flow, and a manual transcript where a task reaches a draft PR without a per-task push question, passes independent review, and is marked ready with the head read back.
Needs independent root review because it changes "Perform only delivery the user authorized".

### L3. Registry, intake, and add

Delivers R1 to R4: `sum-projects` with the format and add-in-place, `templates/projects.md`, Work's intake resolution, the task note's `Project` row, and the documentation and website list.
Verified by the package test and a manual transcript: register a checkout, then ask for work by project name and see the resolved path, source, and defaults in the brief and note.

### L4. Clone, create, and remove

Delivers R7 and the lifecycle above, including clones under `projects/`, the preflight, and the `.gitignore` comment.
Verified by a disposable local repository: clone into a scratch Sum checkout's `projects/`, add, refuse a duplicate, refuse removal with a dirty file, an ignored file, a linked worktree, a detached commit no remote reaches, an unpushed branch, a local-only tag, and a stash, then remove cleanly; `create` is exercised only in the user's presence because it is a one-way door.
It also changes `tests/test_house_rules.py` as "Clones inside the Sum checkout" describes.
Before it ships, confirm in the Herdr app that a space opened in `projects/<name>` shows as that clone's own repository, as the app's docs and mod source indicate.

### L5. Standing merge authority

Delivers `+merge=<host>/<owner>/<repo>` in Finish, with the red, unreported-check, destructive, irreversible, security-sensitive, and production exclusions.
The grant is bound to the forge repository identity the user confirmed, not to the project's name or path.
Before merging, Finish re-reads the live PR and withholds the merge and reports when its base repository, target branch, or head differs from the granted identity and the reviewed candidate.
Verified by text tests and a manual transcript on a disposable repository; never exercised on a real project to manufacture evidence.

### L6. Capacity and worktree placement

Delivers `max=N` with the deferral rule, Sum-made worktrees under the app's `worktrees.directory` (D5), and Finish's "only Sum-recorded worktrees" cleanup rule.
Verified by a transcript with `max=1` deferring a second builder, and by reading the created path against the app setting without editing it.

---

## What to leave out

- **Per-project delivery modes (F3).**
  D3 chose one default flow for approved change work instead of firstmate's per-project modes, including the conditional `no-mistakes-prod-only` policy, `direct-PR` without review, and `local-only`.
- **Branch prefix (F5).**
  Sum names no branches with an agent prefix, so the problem it solves is absent.
- **Forge and PR-text tokens (F6).**
  They configure firstmate's Gerrit, Forgejo, and external-review adapters and its no-mistakes `pr` step; Sum has neither, and Finish already owns PR text.
- **Initialize.**
  It runs firstmate's no-mistakes gate setup; Sum has no setup by design.
- **`fm-ensure-agents-md.sh`.**
  A manual utility whose inserted sections are additions; L1's rule forbids helpers from making them, and users can write their own `AGENTS.md`.
- **Secondmate routing before add.**
  Sum has no secondmates.
- **Herdr.app space placement (`config/hc-spaces`).**
  It would put Sum-chosen labels into the app's window; the user asked Sum not to step on the app, and parent-linked helpers work without it.
- **Clone freshness sync.**
  It writes to checkouts at session start, and Sum has no session start.
- **Registry rebuild from clones.**
  `projects/` is now one to one with the clones Sum made, so those lines could be rebuilt, but in-place registrations could not; a partial rebuild would guess, so it stays out.

---

## Decisions

The user answered D1 to D6 on 2027-01-01, by dictation to the lead.
In the quotes, "some" is Sum, "Herder" is Herdr, and "First Mate" is firstmate.

### D1. What "custom instructions per project" should mean

Answer: firstmate parity.
The user: "for number one, First Mate Parity."
Per-repository instructions are the committed `AGENTS.md`, plus one private home-wide include; there is no private per-project file.
L1 is as planned and depends on nothing else.

### D2. Where clones live, and what happens to existing checkouts

Answer: `projects/<name>` inside the Sum checkout.
The user: "First Mate Parity as well. I think First Mate does a .projects directory inside of Sums clone. So we could do something like that."
Firstmate's directory is `projects/`; the lead told the user Sum would use `projects/` inside the Sum checkout, already ignored by `.gitignore`, unless they preferred a dotted name, and they did not.
This replaces the earlier `root:` line and its recommendation; "Clones inside the Sum checkout" works through the consequences.

### D3. Delivery modes

Answer: no modes; one default delivery flow for Sum.
The user: "No, I want to bake in the default ... delivery mode, which is draft PR, review, and once the review is passed, then mark the PR as ready. ... I think this is managed by a some skill today, but that's basically the delivery mode I want. I don't want separate ones, and I want it to be the default."
There is no delivery-mode field, no `pr` or `local` token, and no per-project mode.
The flow is a Finish change for approved change work (L2, "Default delivery flow"); the user still merges unless a project has merge authority.

### D4. Standing merge authority (`+merge`)

Answer: include it.
The user: "standing merge authority. Yep, we should do that."
It is opt-in per project, off by default, set only when the user dictates it, bound to the forge repository identity the user confirms, with the exclusions and the live-PR recheck in the Fields table.
Finish's "for this task" becomes "for this task or by the user's standing grant for this project" (L5).

### D5. Where Sum-made worktrees go

Answer: at the Herdr app's own worktree location, created the way the app creates them.
The user first: "if it's about work trees, it should be managed by Herder. ... we just ask Herder to create a work tree, and the work tree goes wherever Herder puts it."
The lead then checked that HC 0.1.23 (`hc --help`, `hc schema`) exposes no worktree operation and that the app's New worktree is a user-interface action, and told the user that Sum would run the same plain `git worktree add` at the app's own location, `<worktrees.directory>/<repo>/<slug(branch)>`, reading the setting and never changing it, remove only worktrees it created, and switch to a Herdr command if one appears.
The user confirmed: "that worktree approach is fine, continue".
L6 builds it.

### D6. The procedure's name

Answer: `sum-projects`.
The user: "I like projects, whatever First Mate calls it."

---

## Verification Contract

- `mise run verify` passes for each layer, with the untracked-file and tool-set rules in `VERIFY.md`.
- Each layer adds or updates rows in `docs/features/native.md`; manual native rows stay "not-run here" until an authenticated transcript exists.
- Independent root review for every layer, because `skills/` is a policy path.
- L4 and L6 evidence uses disposable repositories in a scratch Sum checkout and never touches `~/.herdr/worktrees` or a real registered project.

## Definition of Done

- D1 to D6 are answered (2027-01-01) and recorded above.
- Each built layer is merged by the user, with its feature rows and evidence.
- No Herdr app setting, mod, space, or app-made worktree changed during any layer.
