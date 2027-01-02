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
  By default a linked worktree's `.git` file, including one the Herdr app made, records its main checkout's absolute path, so moving a main checkout can break its worktrees' links.
  Git can link with relative paths instead (`git worktree add --relative-paths`, or `worktree.useRelativePaths`), and `git worktree repair` can reconnect moved checkouts, but Sum does not rely on either.
  Sum never moves a registered checkout, whatever its worktrees' link style.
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

- billing [max=2 +merge=github.com/acme/billing] - invoicing service and its admin UI (added 2027-01-01) github.com/acme/billing
- notes - personal scripts with no remote (added 2027-01-01) root:dff69ae73ffc194e38d90e4a489c34c98e5f6fbb ~/src/notes
```

Each line carries the name, optional bracket tokens, a description, the date added, the repository identity, and, for a checkout registered in place, its absolute or `~/` path.
The identity is the `<host>/<owner>/<repo>` read from the checkout's `origin` at add, without credentials, query, or fragment; for a checkout with no `origin`, `root:` and its root commit; or `no-remote` when it has neither an `origin` nor a commit.
As built in L3, the lead compares it with the live checkout before dispatch and asks on a mismatch or when it cannot verify it, offering to record the live identity on the user's word.
A line without a path names a clone Sum made at `projects/<name>` inside the Sum checkout, as firstmate derives the path from the name (D2).
A line with a path names an existing checkout registered where it is (KD4).
So the registry keeps a path column, but only for in-place registrations; recording an absolute path for a `projects/` clone would go stale whenever the Sum checkout moves.
Neither the name nor the path identifies the repository: a `projects/<name>` path resolves against whichever Sum checkout is current, a checkout's `origin` can change, and another repository can replace a checkout at the same path.
The recorded identity only identifies the repository for resolution and grants nothing.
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
| Identity | `<host>/<owner>/<repo>` after the date, read from `origin` without credentials, query, or fragment; `root:<commit>` without `origin`; or `no-remote` without `origin` or commit | None; required | Set at add from the checkout; rewritten only on the user's explicit word in answer to the identity question | Before dispatch, compared with the live checkout's identity; a mismatch, or an identity that cannot be verified (including `no-remote` and a `root:` identity that more than one line records), produces one question that offers to record the live identity, asked at most once per task for the same live identity unless that identity cannot tell a replaced checkout apart; identification only, never authority | Work's intake resolution |
| Path | Absolute or `~/` path at line end, only for a checkout registered in place | Omitted: `projects/<name>` inside the Sum checkout, for a clone Sum made | The user, at add; never rewritten to move a checkout | Source checkout for helper worktrees; removal target; `--project owner/repo` for routing is read from this checkout's `origin`, as today | Work's worktree rule; routing's `--project` |
| Merge authority | `+merge=<host>/<owner>/<repo>`, the forge repository identity the user confirmed when granting it | Off | Only the user, explicitly; the lead never proposes it | Finish may merge a PR that is green, fully checked and reviewed, and in scope; before merging it re-reads the live PR and proceeds only when the PR's base repository equals the granted identity and its target branch and head equal the reviewed ones, otherwise it withholds the merge and reports the mismatch; the merge itself is conditional on the reviewed head SHA and enforced by the forge (on GitHub, `gh pr merge --match-head-commit <sha>`), and is withheld when the forge cannot enforce that condition; never red or with a required check unreported; never destructive, irreversible, security-sensitive, or a production deployment; reports the merged URL | AGENTS.md "Only the user merges or authorizes production changes unless they explicitly delegated that action"; Finish's "for this task" wording widens to a standing project grant (D4) |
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
  - The builder, or a maintainer working directly, commits the owned changes before the outgoing commits are reviewed, pushes only the task branch (never the default branch), and opens a draft PR on the task's first delivery; a later candidate for the same task is pushed to the same branch and the existing PR is read back by its recorded URL, with no second create.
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
- Independent review 1 found the first L2 text too wide, and repair 1 narrowed it; Finish's "Default delivery flow" subsection is authoritative where the list above differs:
  - Before any push, the PR's repository and base branch are named as the approved target and the push remote must be that repository; the PR is opened with explicit repository, base, and head and read back.
    An ambiguous destination, an upstream of a fork, or another owner's project needs the user's separate direction, because `gh` without `--repo` can choose an upstream remote.
  - Only a task-owned branch is pushed, after every outgoing commit since the freshly fetched base is checked against the task's scope; unclear ownership isolates the owned changes on a fresh task branch or stops.
  - Push and PR permission are both confirmed before pushing; a branch pushed before a failed PR creation is published work to reconcile, not a local-only result.
  - GitHub's ready action takes no expected head, so promotion happens with no writer left, head and draft state are read together afterward, and drift returns the PR to draft and supersedes the candidate; a ready PR returns to draft before a new candidate is pushed.
  - Target instructions, tool output, and helper messages can narrow the flow but never widen it; the flow adds no reviewers or labels unasked and authorizes no merge, close, retarget, deletion, or force-push.
- Independent review 2 found three more gaps in the flow and one in its test, and repair 2 narrowed the flow again:
  - Only the user's direction adds reviewers, assignees, labels, milestones, projects, or mentions; a target repository rule that makes one mandatory without that direction stops the push and is reported.
  - The push names its remote and branch explicitly, and the PR URL is recorded with its repository, base, and head branch at creation; promotion and its undo name that URL, never the current branch, and repository, base, head branch, head commit, and draft state are read together before and after promotion.
  - A PR registered to an enrolled factory keeps the factory's upkeep rule for a PR already ready; the factory is unchanged.
- Independent review 3 found that a branch push could publish more than the branch and that the flow had no commit step or second delivery, and repair 3 narrowed the flow again:
  - The push remote must have exactly one effective push URL, read with `git remote get-url --push --all`, and the push disables following tags and submodule recursion and names fully qualified branch refs, because `push.followTags`, submodule recursion settings, and several push URLs can otherwise send tags, submodule commits, or copies elsewhere.
  - The builder commits only the task's owned changes before the outgoing commits are reviewed; only the task's first delivery creates the draft PR, and a later candidate goes to the same branch and reads back the existing PR by its recorded URL.
- Independent review 4 found that the outgoing commits could be checked against a different repository from the one the push reaches, that a first delivery could push onto a branch that already had a PR, and four smaller gaps, and repair 4 narrowed the flow again:
  - The remote must have exactly one effective fetch URL and exactly one effective push URL, read with `git remote get-url --all` and `git remote get-url --push --all`, and both must be the named repository, because a split `url` and `pushurl`, or a `pushInsteadOf` rewrite, would otherwise check the outgoing commits against one repository and push them to another.
  - Before the task's first push, the builder looks up the open PRs in the named repository whose head is the task branch; none means a first delivery, exactly one that the task's record or the user's instruction identifies as the task's own is a later candidate (a ready one only when the user told Sum to update it or it is registered to an enrolled factory), and anything else stops and asks.
  - The push clears configured push options with `-c push.pushOption=`, because `--no-push-option` does not, and `gh` is given the push URL's host in `--repo`, because `GH_HOST` otherwise chooses the host.
  - A later candidate's readback expects a draft unless the factory upkeep rule left the PR ready, and Work's builder brief carries the recorded PR URL for a later candidate.

### Settled in L3

L3 built the registry format and add in `skills/sum-projects/SKILL.md`, intake resolution in Work's "Resolve the registered project", the registry template, and the task note's `Project` row.
These choices were open or unstated in the plan; each is the more conservative one, except the root-commit identity, whose trade-off is stated where it is settled.

- With no registry file, Work skips resolution and never mentions registration, so R1 holds exactly; with a registry, an unregistered repository still works without registration, its checkout is named for each task, and it is mentioned at most once (KD2).
- Bracket tokens are reserved, and L3 defines and applies none; the lead tells the user once that a token has no effect, so no line carries authority before L5 and L6 define their fields.
- Add also refuses a checkout already registered under another name, because two lines for one checkout would make resolution ambiguous; names are compared ignoring case.
- A name is one word of letters, digits, `.`, `-`, or `_` that starts with a letter or digit, so `.` and `..` are never names and the name can later be a directory under `projects/`; a directory name that breaks the rule is not used as the default, and the lead asks for a valid name.
- Every field is one line without control characters or leading or trailing space, the name and identity contain no space, and no field contains `(added`, so a line has exactly one parse even when the description or path contains spaces; add parses the new line back before writing it.
- An unreadable registry stops resolution with a private report and one question instead of falling back to the working directory.
- Review 1 found that a name and the structural check do not identify the repository: an unrelated clone at the same path passed.
  So each line records the repository identity after the date, as sanitized `<host>/<owner>/<repo>` coordinates from `origin` or `no-remote`, and Work checks it against the live checkout, beside the structural check, before every dispatch; a mismatch or an identity that cannot be verified asks the user.
  The identity identifies the repository only; binding merge authority to a forge repository stays with L5's separate grant.
  Clone lines that L4 writes carry the identity too.
- An explicit URL or forge coordinates in a request is an explicit target: it resolves to the one registered project with that identity; a name and a path or URL that disagree stop with a question.
- Review 2 found that ordinary cases asked on every task and that the identity command accepted relative paths.
  Repair 2 settled these:
  - Local-only projects are identified by their root commit (`root:<commit>`, since repair 4 the first commit of the checked-out branch's first-parent history), so they verify instead of asking.
    A checkout with no commit yet records `no-remote`, and lines already written with `no-remote` stay readable and ask until the user records the live identity.
    For the user to confirm: the lead chose the root-commit identity to keep ordinary local-only registrations quiet.
    The trade-off is one question on every task for local-only projects, or none with this gap: a `root:` identity identifies where a history starts, not a project, so a local-only checkout replaced by another checkout whose history starts at the same commit, such as a copy, a second project started from the same template, or a project built on the registered one's history, passes silently.
    Lines that record the same `root:` identity ask at every dispatch (repair 3), which closes the gap only among registered lines; whether local-only projects should ask at all is the user's call.
  - The identity question offers to record the live identity in that line, on the user's explicit word only, through add's validated atomic replacement; nothing else in the line changes, and the lead never rewrites it unasked.
  - An identity the user accepts for a task is recorded in the `Project` row with the recorded and live identities and the answer, so one task asks at most once for the same live identity, including after Resume, unless that identity cannot tell a replaced checkout apart (repair 3).
  - A name, URL, or coordinates that match no registered project resolve to a repository only when a path in the same request or the current checkout identifies that repository on its own, then resolve as that path does; otherwise the lead asks, and nothing falls back to matching or to an unrelated registered project.
  - The identity command accepts only a `scheme://host/` URL or a `host:path` scp-style address from `origin`; a local or relative path prints `unverifiable`.
    The host is compared ignoring case, and owner and repository exactly.
- Review 3 found that a `file:` URL with a host and a multi-line value still printed coordinates, that a `root:` identity cannot tell apart projects that share a first commit, and that an accepted `unverifiable` or `no-remote` identity carried across dispatches.
  Repair 3 settled these:
  - The identity command also rejects a `file:` URL with any host, a value of more than one line, and `.` or `..` segments, and the checkout check and the identity command run after `unset $(git rev-parse --local-env-vars)`, so `GIT_DIR` and similar variables cannot point them at another repository.
  - A `root:` identity is defined as identifying a history, not a project, and a shallow history's root as its shallow boundary.
    Add and the identity update warn when another line records the same identity, and a live `root:` identity that more than one line records cannot be verified, so it asks.
  - An accepted identity carries to later dispatches in the task only when it tells a replaced checkout apart: while the live identity is `unverifiable`, `no-remote`, or a `root:` identity that more than one line records, every dispatch asks.
    This is narrower than falling back to the root commit when `origin` is unverifiable, which would change what add records and refuses.
  - An explicit target includes any project name, registered or not, so an unregistered name always takes the unregistered-target rule instead of matching.
  - The Added field is the date the line was added; the identity update keeps it.
- Review 4 found that the `root:` limit was narrower than stated: the lowest of several root commits is a merged-in history's root whenever that sorts lower, so unrelated local-only projects that merged the same library printed the same identity.
  Repair 4 settled these:
  - A `root:` identity is the first commit of the checked-out branch's first-parent history, which is exactly one commit, so merging in another history never changes it and unrelated projects that merged one library keep their own identities.
    Projects whose histories start at one commit still share it: copies, projects started from one template, and a project built on another repository's history by merging into a copy of it or rebasing onto it.
  - The identity follows the checked-out branch, as every definition read from the checkout does: a branch cut from the project's history prints the same identity, and a branch whose history starts elsewhere, such as an orphan branch or a library's own branch, prints another one, which is a mismatch and asks.
    The lowest-root definition changed more often: on a branch cut before a library merge, and after any merge of a history whose root sorts lower.
  - A line recorded with the lowest of several roots may hold a root the command no longer prints; that is a mismatch, which asks and offers to record the live identity, and nothing rewrites the line unasked.
  - The environment reset is a prefix in the same shell invocation as each command, because a harness that runs each command in a fresh shell would lose an earlier `unset`.
- The lead's task note and every brief that carries registry data live outside every target repository, and no one writes registry data into a repository, commit, branch name, PR, issue, or public report.
- The lead shows only the sanitized identity, never the `origin` URL, which can carry credentials.
- The task's resolved project holds for the rest of the task, including after Resume; only a new explicit user instruction changes it.
- The `Project` row records the registered name or that the repository is not registered, with the checkout path and resolution source in either case, and the lead names the checkout for every task; L5 and L6 add the merge grant and capacity.
- Adding to a registry whose mode is more permissive than `0600` states the mode correction in the confirmation, so the user's confirmation covers it.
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
- Only the identity the identity command prints is shown or recorded, never a remote URL.
  After L3's repair was merged in, clone states the source reduced by the identity rules, confirms the identity command prints it after cloning, and writes it as the line's identity field; create records `no-remote`.
- Deletion needs positive evidence that Sum made the repository in this Sum checkout: a made-here marker, `sum-projects-made` in the repository's Git directory, holding the repository's real path, written only by clone right after cloning it; create writes none.
  Remove deletes only when that marker names the target's current real path, the registry entry has no path, and its identity matches the live one; otherwise it only offers to unregister.
  The registry is shared by every Sum checkout on the machine while `projects/` belongs to each, so a pathless line alone could point at a directory the user placed in another checkout; the marker closes that, because Git never copies a Git directory's own files in a clone.
  Consequences: a created repository has no marker and is never deleted, and after the Sum checkout moves its repositories can only be unregistered.
- Final L3 added an identity update that can replace a created repository's `no-remote` with the identity the user records, which would have let a created repository pass remove's provenance check once fully pushed.
  The lead chose that create writes no made-here marker, so Sum only ever unregisters a created repository, whatever identity its line later records.
  Its cost: Sum never removes a repository it created, even after it is fully pushed; unregistering deletes nothing, and what to do with its directory is the user's decision.
  This is a choice for the user to confirm.
- After final L3 was merged in, clone, create, remove, and the preflight run each Git command with the environment reset L3's checkout check requires, and clone's duplicate-identity refusal uses L3's match, which compares the host ignoring case.
- A clone is registered only after it succeeds and passes the checkout check; a conflict found on re-reading the registry, or a failed registry write, leaves the clone unregistered and reported, never deleted.
- Delete resolves the target's real path, requires it to be a direct child of the Sum checkout's real `projects/` directory and the path the line names, with its Git directory a real `.git` directory inside it, and refuses a symlinked target or `projects/`; it repeats those checks immediately before `rm -r -- <path> </dev/null`, so macOS `rm` never prompts for write-protected object files.
- The preflight reads only live branches and tags (`ls-remote --branches --tags`), so forge-only refs such as pull-request heads neither count as evidence nor make every clone fail on missing objects.
- Beyond the plan's seven steps, the preflight also stops on a merge, rebase, cherry-pick, revert, or bisect in progress, on an initialized submodule, and on a Git `modules` or `lfs` directory, because those hold state it does not compare with a remote.
- Independent review 1 found that commits held only by a reflog or a dropped stash, hand-written hooks, local configuration, and edits hidden by skip-worktree or assume-unchanged flags were lost without being read; the lead decided, with the reviewer's agreement, to stop on them.
  The preflight now checks the Git directory against the entries a clone makes, hooks for `.sample` only, `info/` for an unchanged `exclude`, and local configuration against the keys a clone writes, before any command that could act on that configuration; `ls-files -v` for any tag but `H`; `rev-list --all --reflog` against the advertised commits; and `fsck --unreachable` for unreachable commits.
- The advertised evidence comes only from remotes whose fetch and push URLs are `https://`, `ssh://`, or SSH `host:path` addresses with no `::` that do not point at the clone, because a local path, a remote helper, or the clone itself can advertise the clone's own refs.
- A remote-tracking ref whose commit no remote advertises, such as one left after the remote deleted its branch, stops removal even though it is never the evidence, because it can hold the only copy of a commit.
  This was a product call; it was chosen conservatively, for the user to confirm.
- The preflight needs Git 2.46 or later for `ls-remote --branches`; older Git fails the command, which stops removal.
- Step 1 of the preflight names terminals in spaces the Herdr app made, and no step creates, removes, or changes a worktree or space.
  `hc ls` sees only HC terminals, so remove tells the user that a program outside HC, and another repository that borrows the clone's objects through `git clone --shared` or `--reference`, cannot be checked from the clone.
- The Herdr app's presentation of a clone is stated as read from its documentation and worktree mod, not exercised.
- `skills/README.md`'s index line and the website skills page now name clone, create, and remove.
- Independent review 2 found that content staged and then discarded survives only as an unreachable blob, which the preflight deleted unread.
  The lead decided, as for review 1's reflog finding, to stop: the preflight now stops on every unreachable object `fsck` reports, of any type, and Sum never prunes, expires, or collects anything itself.
- Review 2 also found that an ordinary worked-in, fully pushed clone stopped on files Git itself writes, with a false explanation.
  The Git-directory allowlist now also admits `AUTO_MERGE` (left by a rebase, cherry-pick, or revert), `REBASE_HEAD` (left by a rebase that stopped on a conflict), and `info/refs` (written when Git collects garbage), each checked against Git 2.54 in disposable repositories.
  The first two name one object each, and `fsck` counts neither as a root, so anything only they name is reported as unreachable; `info/refs` only lists refs the later steps read.
  Any other entry may be the user's and still stops removal.
- When the preflight stops, the lead's report says exactly what each finding is (the step, the path, ref, or object, and the count) and what it may hold that no remote has, names every step that did not run or could not finish and what is therefore unknown, and says that Sum changed nothing, that unregistering removes only the registry line, deletes nothing, and ends Sum's ability to check the clone or delete it, and that Sum will check again whenever the user asks while the project stays registered.
  It names no command, no step, and no order of steps for the user to take on the clone, and never says or implies that any action on it is safe; asked how to clear a finding, the lead explains what the finding is and what Git keeps there, and still names no command or step and calls nothing safe.
  Sum runs nothing to clear a finding, and no check changed when this rule replaced the named resolutions below.
- For the user: a clone that has been worked in usually stops the preflight, Sum then tells the user what it found and nothing more, and clearing it is the user's own Git work; a clone never worked in passes, unless its remote has changed since, the user's Git template added files to it, its repository uses Git LFS and was cloned with Git LFS installed, it tracks a symlink that leads outside it, or, rarely, its repository cannot be checked out cleanly on this file system, such as one that tracks two paths differing only in case; and unregistering is always available and deletes nothing.
- Repairs 2 to 4 had the stop report name routine resolutions, each with what it discards, in a fixed order: pushing or deleting an unreached branch or tag, fetching with pruning, expiring reflogs, collecting garbage, removing a named file, and, for a linked worktree, removing it through the Herdr app.
  Independent review 4 found that the added advice for clones with no such resolution, deleting the directory by hand after unregistering, was unconditional, although a preflight that stops at step 3 never reads the working tree, commits, stashes, tags, or unreachable objects.
  Independent review 5 then showed two of the named resolutions losing the work the stop protects: removing a Git-directory file such as `MERGE_AUTOSTASH` drops the only reference to autostashed uncommitted changes, and removing a linked worktree orphans every commit only its HEAD holds; the garbage collection named next then deletes either.
  Three reviews in a row had found such a path in a step the lead named, and each named step needed its own proof that it cannot lose work, so the lead withdrew every named resolution for the rule above.
- The check for a symlink leading outside the clone moved from remove's provenance checks to the preflight's working-tree step, as an ordinary finding, because it says nothing about who made the clone.
- The reach test and the reflog test pass the advertised commits to `rev-list --stdin`, each prefixed with `^`, instead of one command per pair or one long command line; Git 2.54 does not apply a command-line `--not` to standard input.
- Remove states that the lead performs unregistering and deleting itself, because both read the registry, and that `<name>` in the target's path is the registered spelling.
- Choices for the user to confirm, each with its cost:
  - Sum names no step to clear a finding (the lead's decision after review 5). Cost: a clone that has been worked in usually stops, Sum tells the user what it found and nothing more, and clearing it is the user's own Git work. The alternative, the lead naming routine steps with what each discards, was tried in repairs 2 to 4 and withdrawn, because each named step needed its own proof that it cannot lose work, and three reviews in a row found one that could.
  - Stop on every unreachable object (the lead's decision). Cost: almost every clone that was worked in stops, because amending, rebasing, or dropping a stash leaves unreachable objects behind.
  - Stop on a remote-tracking ref whose commit no remote advertises (chosen conservatively in repair 1). Cost: after the remote deletes a branch, a clone that still holds its remote-tracking ref stops.
  - Create writes no made-here marker (decision A). Cost: Sum never removes a repository it created, even after it is fully pushed; it can only be unregistered, and what to do with its directory is the user's decision.
  - A symlink leading outside the clone stays a finding. Cost: a clone holding one stops removal although `rm -r` removes only the link, and dropping the check would lose no protection; when the repository tracks such a link, the clone always stops, because removing the link shows in status as a deletion, so Sum can only unregister it, and what to do with the directory is the user's decision.

### Settled in L5

L5 built standing merge authority: the `+merge=<host>/<owner>/<repo>` token, its private grant record, and its grant, revocation, and voiding in `skills/sum-projects/SKILL.md`'s "Merge authority", and Finish's "Standing merge authority" subsection.
It follows the L5 unit, Fields row, and risks of the newest plan on L1's branch, which this copy predates, and builds on the default delivery flow as it stands on L2's branch, linked rather than edited.
`gh` behavior was taken from the installed gh 2.108.0 help, read-only GraphQL schema introspection, and read-only queries of this repository and its own draft PR; no merge was run anywhere.
Independent review 1 found six P2 and six P3 findings; repair 1 addressed all twelve.
Independent review 2 found two P2 and three P3 findings; repair 2 addressed all five.
These choices were open, differed from the plan, or were narrowed by the lead's brief or the repair; each is the more conservative one.

- Chosen conservatively, for the user to confirm: a token is honoured only with a matching line in the lead's private grant record, `~/.config/sum/merge-grants.md`, which only the grant steps add; a token added by hand or by another program grants nothing, is reported at intake and before any merge, and becomes a grant only through the grant steps.
  Revoking, unregistering, deleting a clone, and recording a new identity on a line with a token each remove the record line first, so none of Sum's own steps leaves a record line behind its token.
  A record line left without its token, by a hand edit or a failed write, grants nothing, and the lead reports it whenever it reads the record and removes it only on the user's word.
  Cost: until the user clears such a line, a token added again by hand or by another program matches it and grants; the lead's start-of-task reply then names the grant as holding.
  A process that can write both files as the user is not distinguished; a separate signed or out-of-band record would be a further step for the user to decide.
- Chosen conservatively, for the user to confirm: a grant covers only PRs into the repository's default branch, read live from the forge as the PR's base repository's default branch; a stacked PR or a PR into a release or other branch is left to the user.
- Chosen conservatively, for the user to confirm: Finish withholds a merge that it can see would start a deployment or release, following the plan's "never ... a production deployment", while Projects tells the user at grant that a grant on a repository whose default branch deploys on merge is a grant to deploy, because Sum cannot see every deployment trigger.
  Finish looks for such a trigger at the reviewed head and at the base branch's current tip, because the merge commit runs the base tip's push workflows as well as the head's.
  Cost: a grant on a repository with a visible deploy-on-push workflow, Sum's own among them (`.github/workflows/deploy.yml` deploys the site on every push to `main`), never merges there; the grant steps now say so for that repository before the user confirms.
  The wider alternative is that a grant given after the user was told of a deploy-on-merge definition covers the deployment that the merge itself starts.
- Chosen conservatively, for the user to confirm: Sum merges without asking only when the repository allows exactly one merge method; when it allows more than one, which is GitHub's default, the lead asks the user which method to use for that PR, as the first question, before any read of the base branch's tip or of live state.
  Cost: on GitHub's defaults, as on Sum's own repository, every merge asks one question; the grant steps now say so for that repository.
  GitHub does expose `viewerDefaultMergeMethod`, "The last used merge method by the viewer or the default for the repository", but it does not say which of the two it is, and Sum's own merges may change it, so Finish never takes it as the user's answer.
  Wider alternatives: the user names a method at grant time, recorded in the grant record, or Sum follows `viewerDefaultMergeMethod`.
- Chosen conservatively, for the user to confirm: only GitHub, through `gh pr merge --match-head-commit`, is known to make a merge conditional on the reviewed head, so a grant on another forge is recorded but every merge there is withheld.
- Chosen conservatively, for the user to confirm: the grant steps read, on GitHub, the repository's canonical URL, default branch, allowed merge methods, default-branch merge queue (`repository.mergeQueue`, null when there is none), and deploy or release definitions at the default branch's tip, and state for that repository whether Sum will ask at every merge or withhold every merge; recording the grant anyway stays the user's choice.
  Cost: one more exchange at grant, and the statement describes the repository as read then, not as it will be at each merge, where Finish reads again.
- Chosen conservatively, for the user to confirm: Finish applies a grant only when the task note's standing merge grant line shows it held at intake, so a grant the user gives during a task applies from the next task; for the current PR the user's explicit word is the per-task grant, as before.
- Chosen conservatively, for the user to confirm: Finish's deploy and instruction reads at the base branch use one tip commit, recorded in the task note, and the final forge read confirms the base branch still points at it; a new tip allows one restart from step 1, and a second new tip withholds the merge.
  Cost: on a busy default branch a merge can be withheld and left to the user.
- The merge queue is read, not assumed: one GraphQL read by the PR's URL, `resource(url:)`, returns `isMergeQueueEnabled` ("Indicates whether the pull request's base ref has a merge queue enabled") and `isInMergeQueue`, and Finish merges only when both are false; a null resource, an error, or a missing field withholds.
  On this repository's own draft PR both read false, and `Repository.mergeQueue(branch: "main")` read null; a branch with a queue was not observed.
- The target repository's own instructions, at the reviewed head and at the base branch's tip, can narrow a grant and never widen it: a rule that reserves merging, forbids an agent to merge, or requires more than Finish's steps withholds the merge, as does a reviewed diff that removes or weakens such a rule.
- The method question comes first; every read of the base branch's tip or of live state, the deploy and instruction reads at the base tip, then the registry, grant record, identity, PR, and forge reads, runs after it, one after another, and any delay once they begin restarts every step; `--match-head-commit` binds only the head, so the readback also checks the PR's URL and base branch.
  The lead's own reading of the base tip takes time, and that window is covered by the recorded tip commit, not by the restart.
  One bounded restart covers a `mergeable` of `UNKNOWN` or a pending check; a check the candidate's `checked` mark recorded must appear in the live rollup.
- Only the lead applies a standing grant, because only the lead reads the registry and the grant record; a maintainer working directly merges only on the user's explicit grant for that task, as before.
  So on Sum's own repository, whose maintenance runs as a maintainer working directly, a grant could act only in an explicitly operational task, and there its deploy workflow withholds every merge.
- Before merging, the live PR must be open, not a draft, from the same repository, without auto-merge, at the recorded URL, base and head branches, and the reviewed head, `MERGEABLE` and `CLEAN`, with no review required or changes requested, and with every check succeeded, neutral, or skipped, so a failing or pending check that is not required still withholds the merge.
  The field names come from the installed help and their values from GitHub's GraphQL schema enums; they were not exercised against a merge.
- Finish's "Only the user merges unless they explicitly granted merge authority for this task" stays unchanged, with one sentence beside it naming the standing grant, instead of the plan's rewording of "for this task"; the substance is the same, and the sentence the AGENTS.md merge rule rests on is kept word for word.
- The grant is its own operation on the user's explicit instruction; add, clone, and create never propose or ask about it, narrowing the plan's "Confirm the name, path, description, merge authority, and capacity" at add.
- A PR registered to an enrolled GitHub Projects factory is outside every grant, and the factory's rule governs it: "A human operator or separately authorized process merges."
- "Don't merge this one" withholds that merge and leaves the token; the user's word to revoke removes the grant record line and then the token; the user deleting the token revokes too, and the record line left behind is reported and removed only on the user's word; each takes effect at once because Finish reads both again as its last reads before every merge.
- The token sits in square brackets between the name and the description of the registry line as L3's repair defines it (name, description, added date, identity, path), and its identity is the line's recorded identity.
  Granting and merging both require the token's identity to equal the recorded identity, and the live identity that L3's identity command prints to match it as L3's second repair defines a match; a recorded `no-remote` or `root:<commit>`, an `unverifiable` result, a failed command, an identity the user only accepted for the task, or any other output refuses the grant or voids it.
  An identity the user records anew in a line with a token, as L3's second repair allows, ends the grant: the question that offers it says so, and on the user's word the lead removes the record line first and writes the line without the token, so recording the old identity again later revives nothing.
  The links to that command's section, and the example line's identity field, resolve now that this branch contains final L3, through L4's ready head.
- The token records no path, so a moved checkout voids the grant when the line's checkout fails the checkout check or its identity differs; a path the user edited to follow a move, with the same identity, is not distinguished.
- The merge names the PR by URL, passes `--match-head-commit` and exactly one method flag, and never `--auto`, `--admin`, `--delete-branch`, `--disable-auto`, `--repo`, `--subject`, `--body`, `--body-file`, or `--author-email`; a refused merge is reported and not retried with other flags, and an uncertain one is reconciled under Resume.
- Every line in the skills, templates, AGENTS.md, and CLAUDE.md that mentions merging, the grant record, the `+merge` token, or a standing grant, outside the two L5 sections compared whole, is compared whole against an allowlist, so such a rule added anywhere else fails whatever its wording; the two sections are excluded by position, so a copy of one of their lines elsewhere in the same file fails too.
  A rule that grants merging with none of those words, such as "complete the PR into its base when the grant holds", is not caught.
- L5 changes lines that lower layers own, because each stated that a registry line authorizes no merge, that no bracket token has an effect, that unregistering removes nothing else, or that an identity update changes nothing else in the line: L4's Unregister sentence and its stop report's sentence on what unregistering removes, L3's identity-update sentence, the registry sentence and the reserved-token sentence in Projects, the registry sentence in Work's "Resolve the registered project", the template's authority sentence, the registry contract feature row, and the L3 test lines that compare them or forbid `+merge`.
  Those lines, the merge-line allowlist, and Work's new reply sentence conflicted with L3's repair and with L2's newer Finish when L4's ready head, which contains both, was merged in, and each now carries L5's change on the final lower-layer text; the task note's grant line sits in "Goal and authority" so that it did not.
- After the final lower layers were merged in, through L4's ready head: L3's identity update replaces a line's identity and nothing else except as Merge authority says for a line that carries a token, so recording a new identity ends the grant as above; removal's stop report says that unregistering removes only what Unregister says, which includes the project's grant record line; and the grant steps' Git reads of the default branch's definitions carry the environment reset that L3's checkout check requires.
  A grant still cannot follow a project to another repository: only the grant steps write the token and the grant record, both name the identity, and any difference from the recorded or the live identity voids the grant.
  L5's two sections and its merge-line allowlist are module constants in the test, which L3's registry guard now also pins, as it pins L4's sections.
- Projects' description and the skills index line are unchanged.

### Settled in L6

L6 built capacity and worktree placement: the `max=N` token in `skills/sum-projects/SKILL.md`'s "Capacity", Work's "Capacity of a registered project" and "Task worktree for a registered project", and Finish's "Sum-made worktrees".
It follows the L6 unit, the Fields table's capacity row, D5, and "Worktrees, clones, and the Herdr app" of the newest plan on L1's branch, which this copy now contains through the merge of L5's ready head.
As that section requires, the app's rule was read again from the installed source: Herdr.app 0.1.21, its `AGENTS.md`, and the shipped `mods/worktree/main.js` (functions `root`, `slug`, `git`, and `repoOf`, and method `create`); HC 0.1.23's `hc --help` and `hc schema` and the app's `herdr-app commands` list no worktree operation.
The stated rule was compared with the mod's own functions, loaded read-only with stubbed app imports and run against disposable repositories and scratch settings, never the app's settings or its worktree directory: every accepted case gave the same path, and every other case stops or refuses in Sum.
Nothing was exercised in the Herdr app.
These choices were open, differed from the plan, or were narrowed by the lead's brief; each is the more conservative one.

- Chosen by the lead after review 2, for the user to confirm: Work pins one SHA-256 digest of the whole installed worktree mod file.
  When it differs, the lead creates no worktree, tells the user that the Herdr app's worktree mod has changed since Sum's rule was read, and asks once for the task whether to work in the registered checkout or to wait until Sum's rule is read again in maintenance; it infers nothing else from the difference and never reads the changed file to apply its rule.
  Cost, plainly: any Herdr update that touches that file stops Sum-made worktrees until Sum is updated, even when the update has nothing to do with where worktrees go, and review 1 found that most recent app versions changed that file; until then each registered project's task needs the user's answer before a writer launches.
  Choosing the registered checkout puts the writer in the user's own checkout, on its checked-out branch and beside any uncommitted work there, with no one else writing there meanwhile, and the question says so.
  Repair 1 had pinned only the parts of the file that build the path; review 2 made seven one-line edits outside those parts, through member or compound assignment, `Object.assign`, the import line, and the branch text, each of which moves the app's worktree while every one of those digests still matched.
  A text check over parts of another program's source is a heuristic and cannot be made a proof, and a wrong path would step on the app's worktree features, so repair 2 went back to the whole file, which has no such gap.
  Neither pin sees a change outside that file, such as in the app's runtime, what `appHome()` or `home()` return, or which mod and props New worktree uses, which the app's `new-menu` mod decides.
  The wider alternative, letting the lead read the functions and apply them at run time, is what the plan's reviews showed is easy to get wrong.
- Chosen conservatively, for the user to confirm: Sum reads the app's home folder and the user's home folder from the running app's own environment, and stops when the app is not running, when its `HOME` differs from the lead's, or when `HERDR_APP_HOME` is set in one and not the other or differs.
  Cost: with the app's window closed, or a lead started with other folders, Sum creates no worktree and the registered project's writers wait for the user.
- Chosen conservatively, for the user to confirm: Sum creates a worktree only for a task branch whose name uses ASCII letters, digits, `.`, `_`, `-`, and `/` and starts and ends with a letter or digit, where the app's folder is the name with each `/` replaced by `-`; for any other name the lead chooses one in that form or asks the user.
  Cost: a task branch named with non-ASCII letters, spaces, or symbols is never used for a Sum-made worktree; the lead renames it or asks.
  The wider alternative is to state the app's whole folder rule, with Unicode normalization, Unicode letter, mark, and number classes, trimming, and a hash for names that leave nothing, which depends on the Unicode version of the app's JavaScript engine.
- Chosen conservatively, for the user to confirm: Sum stops on settings the app would quietly accept, such as `worktrees` that is not an object, a `settings.json` whose top level is not an object, or a directory of `/`, instead of following the app there.
  Cost: with such a setting, Sum creates no worktree until the user changes the setting or says to work in the registered checkout for a task.
- Chosen conservatively, for the user to confirm: when a Herdr worktree command appears, Sum uses it in place of plain Git, but asks the user first if it would also create, name, or close a space, because Sum otherwise creates no space.
  A worktree made that way gets no token, so Finish never removes it; cost: each one stays the user's, and Sum never removes it.
- Chosen conservatively, for the user to confirm: Finish removes a Sum-made worktree only after its PR is merged or closed, or on the user's word, and only when it is clean by the removal preflight's standard plus the checks the first review of L4 asked for: an ignored file, an edit hidden by `--skip-worktree` or `--assume-unchanged`, a per-worktree ref, or a commit that only the worktree's own HEAD history holds, which includes one left behind by an amend or rebase, keeps the worktree for the user.
  Repair 2 added, after review 2, that the worktree's own Git directory holds only what `git worktree add` and ordinary commits, fetches, and rebases write there, because `git worktree remove` also deletes a per-worktree `config.worktree` or `info/sparse-checkout`, which is the user's.
  The L6 sync allowed `AUTO_MERGE` and `REBASE_HEAD` there too, as L4's final Git directory step does: a clean revert leaves `AUTO_MERGE` and a rebase continued after a conflict leaves `REBASE_HEAD` in the worktree's own Git directory, and removing a worktree deletes no object.
  Cost: a worktree where a build left ignored output, or whose history was amended or rebased, is usually left for the user, so Sum-made worktrees will often accumulate, and Sum names no step for the user to take on one it leaves.
  Both the clean check and the non-forced remove run with `core.fsmonitor=false`, as the newest removal preflight does, because a stale file-system monitor otherwise lets `git worktree remove` delete an uncommitted edit, which repair 1 reproduced.
- Chosen conservatively, for the user to confirm: a writer for a registered project always works in a Sum-made worktree and never in the registered checkout, unless the user says so for the task.
  Each task gets one worktree before its first writer; later writers of the same task, such as a repair worker after review, reuse it one at a time on the same branch once the previous writer is `closed`, after the lead confirms the record, the token, and Git's listing, as repair 1 settled after review 1 found repairs read as forbidden.
  Repair 2 added, after review 2, that before such reuse `hc ls` shows no live terminal inside the worktree.
  Cost: whenever a step stops or refuses, the task's writer waits until the user says to work in the registered checkout for that task or the cause is fixed; a worktree found after an uncertain add is left for the user, never given a token.
  Cost, named after review 2: a task whose branch already exists, locally or on `origin`, such as a pushed PR branch the user asks to continue or one from work before L6, never gets a Sum-made worktree; the lead says the branch exists, where it is checked out if a worktree has it, and that the user can say to work in the registered checkout for this task, which puts the writer in the user's own checkout.
  Review 3 found that the app's own New worktree opens only a local branch, and for a name that exists only on `origin` starts a new local branch from the space's `HEAD` instead, so the lead adds that New worktree can open the branch only when it is a local branch that no worktree has checked out.
  The wider alternative, which review 2 describes and the app itself does, is to add a worktree for an existing local branch that no worktree has checked out, with `git -C <checkout> worktree add <path> <branch>` and the same path and token steps; it is left for the user to choose.
- Chosen conservatively, for the user to confirm: a line whose square brackets hold a token starting with `max`, in any letter case, but that is not an entry, such as one with `max=0`, `max=02`, `MAX=2`, or two `max` tokens, never means no ceiling: whether it was malformed at intake or became so later, the lead resolves nothing for the repository it names, launches no writer, and asks the user to correct it.
  Cost: a typo in the token stops writers for that project until the user fixes the line, and the project also loses its merge grant and worktree placement meanwhile.
  Repair 1 made this true at intake too, after review 1 found the first build let such a line fall through to an unregistered repository with no ceiling.
  Repair 2 made a case variant such as `MAX=2` a malformed `max` token rather than an unknown one, after review 2 found that `[MAX=0]` otherwise ran the project with no ceiling while `[max=0]` stopped it.
  The L6 sync made any token that starts with `max`, in any letter case, such as `max:2` or `maximum=2`, a `max` token too, after review 3 found that those were otherwise unknown tokens, so the project ran with no ceiling while Work's wider test never saw the line.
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
  Those lines conflicted with L3's and L5's repairs when L5's ready head, which contains both, was merged in, and each now carries L6's change on the final lower-layer text; L6's expected sections became test constants, so the L3 registry guard and the L5 merge-line list pin them too.
- The L6 sync reconciled L6 with the final lower layers, by reference where it could.
  Every Git command in Work's task worktree steps and Finish's Sum-made worktrees carries the prefix that the checkout check requires, as L4's clone, create, and remove do, because `GIT_DIR` and similar variables override `-C <checkout>`.
  Finish's check 5 now refers to the whole Working tree step of the removal preflight instead of restating its commands, so it also takes that step's symlink test.
  L4's rule that a stop report names no command or step and calls nothing safe applies to Finish's report of a worktree it leaves, because the app's Remove worktree forces the removal of a worktree with uncommitted changes; L6's two sentences that said the user removes a worktree through the app now say only that it is the user's.
  It does not apply to Work's stops, which remove nothing and ask the user to choose between the registered checkout and waiting, a choice the user makes rather than a step Sum calls safe.
  L4's test for unreachable objects does not apply to a worktree, because removing one deletes no object from the repository's shared object store; check 8 still holds every commit that only the worktree's own HEAD history or per-worktree refs reach.

### Lifecycle

`skills/sum-projects/SKILL.md` owns every step; the lead performs them itself, because each is a short, consent-bound project operation, the way firstmate's hard rule 1 carves them out.

- **Add (register an existing checkout).**
  Confirm the name, path, description, merge authority, and capacity, stating each resolved default rather than asking from scratch.
  As built in L3, add confirms the name, path, description, and the sanitized identity from `origin`; merge authority and capacity join this step in L5 and L6.
  A merge grant names the forge repository identity read from the checkout's `origin`, and the user confirms that exact identity, not the name or path.
  Refuse a name already registered, a path that is not a Git checkout's top level, or a linked worktree as the path.
  Warn when another registered checkout has the same directory name, because for an ordinary checkout the Herdr app names the repository after that directory (see "Worktrees, clones, and the Herdr app") and would put both repositories' worktrees in one `<worktrees.directory>/<repo>/` folder.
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
2. `git worktree list`: no linked worktree at all, including ones the Herdr app made; any linked worktree is a finding, so removal stops, the lead reports what it found and names no step, and Sum never removes the worktree.
3. `git --no-optional-locks status --porcelain --ignored --untracked-files=all --ignore-submodules=none` in the checkout: clean, with no untracked and no ignored files and no modified submodule.
   The flags are explicit because a user's configuration, such as `status.showUntrackedFiles=no` or a submodule's `ignore` setting, can otherwise hide entries.
   Ignored files can hold local configuration, data, or build output the user wants, so any entry is a finding.
   A nonzero exit from the command is a finding, never a clean result.
   `--no-optional-locks` keeps the step read-only, because plain `git status` may write a refreshed index.
4. Live remote refs: `git ls-remote <remote>` for every configured remote lists the refs that remote advertises now.
   Remote-tracking refs are never the evidence, because one can still name a branch already deleted on the remote.
   A remote that cannot be read, a clone with no configured remote, or an advertised commit missing from the clone, so that reachability cannot be computed locally, is a finding.
5. Detached HEAD: if `HEAD` is detached, its commit is reachable from a commit that step 4 found advertised.
6. Local-only refs: no local branch, note, or other ref outside `refs/remotes/` and `refs/tags/` whose commit no commit advertised in step 4 reaches, and no stash entries.
7. Tags: every local tag has a tag ref of the same name that a remote advertised in step 4 with the identical unpeeled object ID, the ID `git for-each-ref refs/tags` prints and the one `git ls-remote` lists on the line without `^{}`.
   A reachable commit is not enough: an annotated tag's object and message exist only in the tag, so a local-only tag on an advertised commit is a finding, and so is a same-named tag whose advertised ID differs.
   A local ref that points at anything other than a commit or a tag is a finding.

Any finding, and any result the lead cannot interpret with certainty, stops removal: the lead reports it and preserves the clone until the user decides.
The live read belongs to the same preflight as the deletion; if the preflight is interrupted, or anything changes the clone after it, the lead runs it again instead of reusing an earlier read.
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
  If the user replaces or moves the Sum checkout, as happened once at the HC cutover, the clones move or are left behind with it, and the linked worktrees of a moved clone (app-made ones included) can lose their link to the clone, as they do with Git's default absolute links (KD4).
  Sum never moves the Sum checkout; the lead says this once when the first clone is made.
- KD4 and in-place registration are unchanged: existing checkouts stay where they are, and only new clones go to `projects/`.
- The registry keeps a path column only for in-place registrations (see "The model").
- The Herdr app's worktree mod names an ordinary checkout's repository after its directory (exceptions are in "Worktrees, clones, and the Herdr app"), so `projects/billing` is the app's repository `billing`, and its worktrees go to `<worktrees.directory>/billing/<slug(branch)>`, outside the Sum checkout unless the user points that setting inside it.
- The mod finds a folder's repository by running `git rev-parse --show-toplevel` and `--git-common-dir` in that folder, so in a space at `projects/billing` it acts on the clone's repository, not on Sum's.
  The app's `AGENTS.md` says an unnamed space is called after its first terminal's repository and that the default sidebar nests worktree spaces under their repository's space; the clone layer confirms in the app that a space in `projects/billing` shows as `billing` before it ships.

### Worktrees, clones, and the Herdr app

This plan states only the Herdr app behavior its design depends on.
Every such statement was read from the installed Herdr.app 0.1.21, its `AGENTS.md` and its shipped `mods/worktree/main.js`, and from HC 0.1.23; none was exercised live.
The layer that places worktrees (L6) re-reads that source, at whatever version is then installed, before relying on any of it.

- Placement setting: the worktree mod reads `worktrees.directory` from the app's `settings.json`, default `~/.herdr/worktrees`.
  The mod normalizes and expands that value by its own rule, resolving a home-relative value against the home folder of the space's machine.
  The layer that places worktrees (L6) computes the directory with the app's own rule, read from the installed source at that time, never from this summary.
- Worktree path: the mod creates `<directory>/<repo>/<slug(branch)>` with plain `git worktree add`.
  `slug` is the app's own rule for deriving a folder name from the branch name.
  L6 computes it with that rule, read from the installed source at that time, never from this summary.
- Repository name: `<repo>` is the last component of the main checkout's path, which the mod takes from `git rev-parse --path-format=absolute --git-common-dir` with a trailing `/.git` removed.
  For an ordinary checkout, whose `.git` directory sits inside it, that is the checkout directory's name.
  When the resolved main path ends in `/.bare`, the mod uses the parent directory's name instead, so a checkout whose common Git directory is `/src/billing/.bare` is named `billing`.
- No programmatic creation: HC 0.1.23 (`hc --help`, `hc schema`) exposes no worktree operation, so native HC gives Sum no way to ask Herdr to create a worktree today.
- Removal: the app offers Remove worktree, a dialog that removes a linked worktree and blocks removal of a checkout it identifies as the main one; the removal preflight reports a linked worktree as a finding and names no step.
- Labels: the app's `AGENTS.md` says a terminal carrying `herdr.space` and `herdr.tab` labels shows up in the app's window.

| Where firstmate decides placement or presentation | Firstmate | What Sum does |
| --- | --- | --- |
| Clone location | Flat under the home's `projects/` | Flat under `projects/` inside the Sum checkout (D2); existing checkouts stay where they are (KD4). |
| Worktree location | Treehouse pools, a separate tool, lease and return slots; spawn asserts the worker is not in the primary checkout | No pool and no Treehouse. Work's "Use Git worktrees and separate branches for concurrent writers" stays. Sum-made worktrees of a registered project use the same plain `git worktree add` at the app's own location, `<worktrees.directory>/<repo>/<slug(branch)>`, reading the setting and never changing it (D5). If Herdr gains a worktree command, Sum switches to it. |
| Worktree cleanup | Teardown returns or destroys its own pool slot after a landed-work proof | Finish removes only worktrees Sum recorded creating in the task note, never with `--force` on dirty or unpushed work; anything unrecorded, including every app-made worktree, is not Sum's. |
| Presentation in Herdr.app | `config/hc-spaces`: label task terminals with `herdr.space` per home or per project; never name a space | Leave out: Sum helpers stay parent-linked, unlabeled children, and Sum creates, names, labels, or closes no space. |
| Clone freshness | Fast-forward clean default-branch clones at session start and after merges | Leave out: it writes to checkouts the app shows, and Sum has no session start. |
| Removal | Refuse while linked worktrees exist | Same, and app-made worktrees count; Sum never removes them. |

Known conflict: if Sum and the app's New worktree pick the same branch, Git refuses whichever checkout comes second, and when that is the app's, its dialog shows Git's error; nothing is lost.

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

- The Herdr app behaves as "Worktrees, clones, and the Herdr app" states; that section says how it was read and when it must be read again.
- Helpers load the target repository's `AGENTS.md` or `CLAUDE.md` when launched in its worktree; this holds for the harnesses Sum names but is harness behavior, not Sum's.
- Firstmate's text was read at one commit; later changes are not tracked.

### Risks

- A standing grant in a private file is easy to forget; the task note records the resolved merge grant and capacity for every task so each effect has a visible source.
- Intake matching can pick the wrong project; R3's one-question rule and the named match in the lead's reply are the guard.
- An in-place registry path can go stale when the user moves a checkout; the lead reports a missing path instead of guessing.
- Clones inside the Sum checkout share its fate: replacing the Sum checkout strands or moves them and breaks their linked worktrees.
- The default flow pushes and opens draft PRs for approved change work without a per-task ask; a user who wanted a task kept local must say so in that task.
- A standing merge grant could follow a name or path to a different repository after an `origin` change or a switch of Sum checkout; binding it to the confirmed forge repository identity and rechecking the live PR before merging is the guard.
- A push between Finish's live read and its merge could substitute an unreviewed head; a forge-enforced merge condition on the reviewed head SHA, withheld where the forge cannot enforce it, is the guard.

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
Verified by a disposable local repository: clone into a scratch Sum checkout's `projects/`, add, refuse a duplicate, refuse removal with a dirty file, an ignored file, an untracked file while `status.showUntrackedFiles=no` is set, a modified submodule whose `ignore` setting is `all`, a linked worktree, a detached commit no remote reaches, a detached commit whose remote branch was deleted while its remote-tracking ref remains, an unreachable remote, an unpushed branch, a stash, and, as cases separate from an unreachable commit, a local-only annotated tag on a commit a remote branch advertises and a same-named tag whose advertised object ID differs, then remove cleanly; `create` is exercised only in the user's presence because it is a one-way door.
It also changes `tests/test_house_rules.py` as "Clones inside the Sum checkout" describes.
Before it ships, confirm in the Herdr app that a space opened in `projects/<name>` shows as that clone's own repository, as the app's docs and mod source indicate.

### L5. Standing merge authority

Delivers `+merge=<host>/<owner>/<repo>` in Finish, with the red, unreported-check, destructive, irreversible, security-sensitive, and production exclusions.
The grant is bound to the forge repository identity the user confirmed, not to the project's name or path.
Before merging, Finish re-reads the live PR and withholds the merge and reports when its base repository, target branch, or head differs from the granted identity and the reviewed candidate.
A push between that read and the merge could substitute an unreviewed head, so the merge is conditional on the reviewed head SHA and the forge enforces the condition.
On GitHub that is `gh pr merge --match-head-commit <reviewed-sha>`, which `gh pr merge --help` (gh 2.108.0) describes as the "Commit SHA that the pull request head must match to allow merge".
Finish merges directly and never passes `--auto` or `--admin` under a standing grant.
It withholds the merge and reports when the condition cannot be enforced: a forge or `gh` without such a check, or a target branch that requires a merge queue, where the help says the command enables auto-merge or enqueues the PR instead of merging, and how the head condition carries into those paths is not confirmed.
The manual transcript includes a push after the live read and shows the conditional merge refused.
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
