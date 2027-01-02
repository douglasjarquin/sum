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
- Means: Instructions, one optional private registry file, and one optional private brief-include file; no script, service, or setup step.
- Authority: The user's request ("inspired by https://github.com/kunchenguid/firstmate/tree/main, i want to implement projects for the same reasons that firstmate does (custom instructions per project, etc)"), their scope choice of full firstmate parity, and their corrections: "no, just what firstmate does. dont step on my herdr worktree features" and "sum is herdr app only now".
- Execution profile: This document is research and a plan only; each layer below is one separately reviewable PR, built only after the user answers the open decisions it depends on.
- Stop conditions: A layer that would change Sum's merge or delivery authority without the user's answer to D3 or D4, or any step that would move, rename, remove, or reconfigure a worktree, space, or setting the Herdr app made.
- Completion owner: The user approves the plan and the open decisions, merges each PR, and decides adoption.

---

## Product Contract

### Summary

A *registered project* is one line in a private Markdown file that names a repository checkout, describes it, and carries the user's standing defaults for work in it.
The lead resolves every request to a registered project (or to none), passes that project's defaults explicitly into each brief and into Finish, and keeps today's behavior for anything unregistered.
A new `sum-projects` procedure owns the registry format and the add, clone, create, and remove lifecycle.
Project instructions follow firstmate exactly: committed project knowledge lives in the target repository's own `AGENTS.md`, helpers may correct it but never extend it, and one private home-wide include is appended to every helper brief.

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

### Requirements

- R1. With no registry file and no include file, every Sum procedure behaves exactly as today, except the project-instruction rule in R5.
- R2. The registry is one private Markdown file outside every repository; the lead reads it with ordinary file tools and edits it only on the user's explicit instruction in the moment.
- R3. For every request the lead resolves the project independently: an explicit project wins, a clear follow-up inherits its referent, otherwise match the registry, work under way, and repository code; proceed on one confident match and name it; ask one question when several or none plausibly match.
- R4. The lead passes each resolved default explicitly into the helper brief and the task note; helpers never read the registry, and a current explicit user instruction wins over every default.
- R5. Every helper brief says a target repository's `AGENTS.md` and `CLAUDE.md` may be edited only to correct factually wrong text, never to add knowledge, and that Sum never writes registry defaults, private instructions, or fleet posture into them.
- R6. When the private include file exists, its text is appended verbatim as the last section of every interactive helper brief and defers to every other section.
- R7. Creating a remote repository and removing a clone are one-way doors that need the user's explicit consent to exact values; removal first passes a preflight and stops on any finding.
- R8. Sum never moves, renames, removes, or reconfigures a worktree, space, or setting the Herdr app made, and never changes the app's `worktrees.directory`.

### Key Decisions

- KD1. **Instructions, not a parser.** Firstmate needs `bin/fm-project-mode.sh` because its bash scripts consume registry values mechanically (spawn refusal, fleet sync, home seeding). Sum has no mechanical consumer, so the lead reads the Markdown line itself. Parity needs no script or helper.
- KD2. **Unregistered means today.** Firstmate resolves an unregistered project to its strictest posture and reports the gap. Sum's equivalent of strictest is today's per-task authority, so an unregistered repository keeps today's behavior and the lead mentions the registration gap once.
- KD3. **Private files live beside the routing policy.** `docs/routing.md` already places the operator's private routing policy at `~/.config/sum/routing.json`, mode `0600`. The registry is `~/.config/sum/projects.md` and the include is `~/.config/sum/brief-include.md`, same mode, never committed.
- KD4. **Registered paths are never moved.** A linked worktree's `.git` file, including one the Herdr app made, records its main checkout's absolute path, so moving a main checkout breaks its worktrees. Sum registers existing checkouts where they are.
- KD5. **Each default is a separate layer.** Standing delivery and standing merge authority change Finish's policy and need root review; they ship separately from the registry and only after D3 and D4.

### Scope Boundaries

- Out: anything firstmate's project concept lacks, unless the user chooses it in D1.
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
root: ~/github

- billing [pr max=2] - invoicing service and its admin UI (added 2027-01-01) ~/github/billing
- notes [local] - personal scripts with no remote (added 2027-01-01) ~/src/notes
```

Each line carries the name, optional bracket tokens, a description, the date added, and the absolute (or `~/`) checkout path.
`root:` is the one directory Sum clones into (D2).
Firstmate derives the path from the name because every clone lives in `projects/`; Sum records it because KD4 forbids moving existing checkouts into a root.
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
| Name | First text on the line; unique; equals the clone directory's basename for clones Sum makes | None; required | The user, at add | Intake matching (R3); task note `Project` row; never used as routing identity | Work "Read the approved goal ... and target repository instructions" |
| Description | Text after ` - ` | None; the lead proposes one at add, the user confirms | The user | Intake matching only | None |
| Added | `(added YYYY-MM-DD)` | The add date | Set once at add | None | None |
| Path | Absolute or `~/` path at line end | `<root>/<name>` for a clone Sum makes | The user, at add; never rewritten to move a checkout | Source checkout for helper worktrees; removal target; `--project owner/repo` for routing is read from this checkout's `origin`, as today | Work's worktree rule; routing's `--project` |
| Delivery mode | `pr` or `local` (D3 may add `direct-pr` and `pr-prod-only`) | `pr` for a checkout with an `origin` remote, `local` without one | Only the user, explicitly | Brief states the mode; under `pr` Finish may commit, push the task branch, and open a draft PR without a per-task ask, then promote it after the checked and reviewed marks as today; under `local` the helper stops with a clean ready branch and the user lands it | Finish "Perform only delivery the user authorized"; the registry line the user dictated is that authorization, and a current instruction wins |
| Merge authority | `+merge` | Off | Only the user, explicitly; the lead never proposes it | Finish may merge a PR that is green, fully checked and reviewed, and in scope; never red or with a required check unreported; never destructive, irreversible, security-sensitive, or a production deployment; reports the merged URL | AGENTS.md "Only the user merges or authorizes production changes unless they explicitly delegated that action"; Finish's "for this task" wording widens to a standing project grant (D4) |
| Capacity | `max=N`, a positive integer | None: uncapped | The user | Before launching a builder for the project, count that project's live builders from task notes and `hc ls` working directories; at the cap, record the work as queued and launch nothing; when routing reservations are in use, pass `--repository owner/repo --repository-limit N` | Routing's per-repository reservation limit; factory lane limits are unaffected |

Review is not a field.
Work's "After collecting the builder's final report, the lead launches a separate reviewer" applies in every mode unless the user chooses otherwise in D3.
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
What Sum adds for parity is R5 (corrections only) and R6 (the home-wide include).
If the user's "custom instructions per project" meant private, uncommitted text per repository, firstmate does not provide it; that is D1.

### Lifecycle

`skills/sum-projects/SKILL.md` owns every step; the lead performs them itself, because each is a short, consent-bound project operation, the way firstmate's hard rule 1 carves them out.

- **Add (register an existing checkout).** Confirm the name, path, description, delivery mode, and merge authority, stating each resolved default rather than asking from scratch. Refuse a name already registered, a path that is not a Git checkout's top level, or a linked worktree as the path. Append the line. Two-way door: a private file edit on the user's instruction.
- **Clone.** Add intake with a URL. Confirm the same values plus the destination `<root>/<name>`; refuse an existing destination. Run `git clone`, then append the line only after the clone succeeds; if the registry write fails, report the clone rather than deleting it. Two-way door.
- **Create.** A new remote repository is outward-facing and a one-way door. Propose owner or organization, name, visibility (default private), and delivery mode, and obtain explicit consent to those exact values; a stated default never replaces consent. Create with `gh`, then clone and add. A `local` project instead gets `git init` under its unused `<root>/<name>` and no remote call; the request to create it authorizes that local initialization but no remote. A new repository has no commit, so tell the user it needs a first commit before work can start.
- **Initialize.** Firstmate's initialize runs `no-mistakes init` and `doctor` for pipeline projects. Sum has no pipeline and no setup, so there is no initialize step (see "What to leave out").
- **Remove.** Two levels. *Unregister* removes the line only, a two-way door on the user's instruction. *Remove the clone* is destructive: obtain an explicit decision naming the project, then run the preflight and stop on any finding before changing anything.

Removal preflight, all read-only:

1. Task notes and `hc ls`: no unfinished assignment, queued work, or live terminal whose working directory is in the checkout or any of its worktrees.
2. `git worktree list`: no linked worktree at all, including ones the Herdr app made; the user removes those through the app's Remove worktree, and Sum never does.
3. `git status --porcelain` in the checkout: clean, including untracked files.
4. Unpushed work: no local branch ahead of its upstream or without one, and no stash entries.

Only after a clean preflight does the lead delete the checkout directory and its line.
A registry line whose path no longer exists is removed on the user's word so the registry matches reality.

### Worktrees, clones, and the Herdr app

Read-only inspection of the installed app (Herdr.app 0.1.21, HC 0.1.23): the app's `settings.json` documents only one placement setting, `worktrees.directory` (default `~/.herdr/worktrees`), used by its shipped `worktree` mod.
That mod names a repository after its main checkout's basename, creates `<directory>/<repo>/<slug(branch)>` with plain `git worktree add` from the current `HEAD`, lists with `git worktree list --porcelain`, removes with `git worktree remove` (adding `--force` after confirming a dirty tree or submodules), and opens an unnamed space that nests under its repository's main checkout.
The app has no project list, no clone directory, and no clone command.
A terminal appears in the app only when it carries `herdr.space` and `herdr.tab` labels; the lead terminal here carries them, and its HC-launched helper (this terminal) does not.

| Where firstmate decides placement or presentation | Firstmate | What Sum does |
| --- | --- | --- |
| Clone location | Flat under the home's `projects/` | One `root:` for clones Sum makes (D2); existing checkouts stay where they are (KD4). The app has no competing clone convention. |
| Worktree location | Treehouse pools, a separate tool, lease and return slots; spawn asserts the worker is not in the primary checkout | No pool and no Treehouse. Work's "Use Git worktrees and separate branches for concurrent writers" stays. New Sum-made worktrees of a registered project go to `<worktrees.directory>/<repo>/<slug(branch)>`, reading the app's setting read-only (D5), so Sum adds no second convention. |
| Worktree cleanup | Teardown returns or destroys its own pool slot after a landed-work proof | Finish removes only worktrees Sum recorded creating in the task note, never with `--force` on dirty or unpushed work; anything unrecorded, including every app-made worktree, is not Sum's. |
| Presentation in Herdr.app | `config/hc-spaces`: label task terminals with `herdr.space` per home or per project; never name a space | Leave out: Sum helpers stay parent-linked, unlabeled children, and Sum creates, names, labels, or closes no space. |
| Clone freshness | Fast-forward clean default-branch clones at session start and after merges | Leave out: it writes to checkouts the app shows, and Sum has no session start. |
| Removal | Refuse while linked worktrees exist | Same, and app-made worktrees count; Sum never removes them. |

Known conflict: if Sum and the app's New worktree pick the same branch, Git refuses the second checkout and the app shows its error; nothing is lost.

### Names

"Project" already means five things in Sum: the GitHub Projects board in the factory (`skills/sum-project-factory/`); a repository identity `owner/repo` in routing (`--project`, the policy's `projects` restriction); the fact source for an approved tag vocabulary in `docs/judgments.md`; a space-scoped `{name, root}` record in the optional Go application (`apps/sum/internal/store/projects.go`); and "an approved project root" for workspace trust in `VISION.md`.
`.gitignore` also keeps a stale `/projects/` entry from the retired `sumctl project enroll` clones, removed with the runtime in #349.

The new concept is the *registered project*.
Its routing value is the `owner/repo` of its checkout's `origin`, not its registered name, so routing is unchanged.
The factory keeps its own repository allowlist and does not read the registry.
The Go application's projects are separate and unsynchronized.
Nothing is renamed.
New text says "registered project" on first use in each page and "GitHub Projects factory" for the factory, and the procedure is `sum-projects` (D6).

### Affected files

| File | Change | Layer |
| --- | --- | --- |
| `skills/sum-work/SKILL.md` | Project-instruction rule and include in the brief list; intake resolution; passing defaults; capacity check; worktree placement | L1, L2, L4, L5, L6 |
| `skills/sum-projects/SKILL.md` (new), `.agents/skills/sum-projects`, `.claude/skills/sum-projects` (symlinks) | Registry format, fields, add, clone, create, remove, preflight | L2, L3 |
| `templates/projects.md` (new) | Registry template with the format and the private-file rule | L2 |
| `templates/task.md` | `Project` row: name, resolution source, mode, merge grant, capacity | L2 |
| `skills/sum-finish/SKILL.md` | Standing delivery mode; standing merge grant; Sum-made worktree cleanup only | L4, L5, L6 |
| `skills/sum-review/SKILL.md` | None expected: reviewer briefs take the include through Work | - |
| `AGENTS.md` (and its `CLAUDE.md` pointer) | List `sum-projects`; merge sentence already allows explicit delegation | L2 |
| `skills/README.md`, `docs/architecture.md`, `docs/terminology.md`, `docs/routing.md` | Procedure list; optional-registry sentence; "Registered project" term; where `--project` and `--repository-limit` come from | L2, L4 |
| `docs/features/native.md` | New rows, manual driver, evidence "not-run here" until an authenticated transcript exists | each layer |
| `tests/test_instruction_package.py` | `SKILLS` gains `sum-projects`; assertions that briefs name the corrections-only rule and the include placement | L1, L2 |
| `web/src/pages/skills/index.astro`, `web/src/pages/architecture/index.astro`, `web/src/components/Side.astro` | Procedure list and architecture wording | L2 |
| `.gitignore` | Remove the stale `/projects/` line, or keep it if D2 chooses option (a) | L3 |
| `VERIFY.md` | No change: `skills/` is already a policy file, so every layer needs independent root review | - |
| `apps/sum/`, `tools/route/` | No change | - |

### Assumptions

- The app's behavior is as its installed `AGENTS.md` and `mods/worktree/main.js` describe; nothing was created, opened, or removed to confirm it.
- Helpers load the target repository's `AGENTS.md` or `CLAUDE.md` when launched in its worktree; this holds for the harnesses Sum names but is harness behavior, not Sum's.
- Firstmate's text was read at one commit; later changes are not tracked.

### Risks

- A standing grant in a private file is easy to forget; the task note records the resolved mode and merge grant for every task so each effect has a visible source.
- Intake matching can pick the wrong project; R3's one-question rule and the named match in the lead's reply are the guard.
- The registry path can go stale when the user moves a checkout; the lead reports a missing path instead of guessing.

---

## Implementation Units (layers)

Each layer is one PR from `main`, reviewed independently, with root review because it edits `skills/`.
Each is verified with `mise run verify` and its feature-map row; native behavior stays "not-run here" until an authenticated transcript exists.

### L1. Project instructions (smallest end to end)

Delivers R5 and R6 with no registry: Work's brief list gains the corrections-only rule for `AGENTS.md` and `CLAUDE.md` and the optional `~/.config/sum/brief-include.md`, appended last, static, never executed; an unreadable include path is reported and the brief is not sent.
Verified by tests asserting both brief requirements exist in Work and by a manual transcript where a helper brief ends with the include.
Depends on D1 only if the user chooses a per-project include.

### L2. Registry, intake, and add

Delivers R1 to R4: `sum-projects` with the format and add-in-place, `templates/projects.md`, Work's intake resolution, the task note's `Project` row, and the documentation and website list.
Verified by the package test and a manual transcript: register a checkout, then ask for work by project name and see the resolved path, source, and defaults in the brief and note.
Depends on D2 (path and root) and D6 (name).

### L3. Clone, create, and remove

Delivers R7 and the lifecycle above, including the preflight and the `.gitignore` decision.
Verified by a disposable local repository in a scratch root: clone, add, refuse a duplicate, refuse removal with a dirty file, a linked worktree, an unpushed branch, and a stash, then remove cleanly; `create` is exercised only in the user's presence because it is a one-way door.

### L4. Standing delivery mode

Delivers the delivery-mode field in Work and Finish and the routing documentation of where `--project` comes from.
Verified by text tests and a manual transcript where a `pr` project reaches a draft PR without a per-task push question and a `local` project stops at a ready branch.
Depends on D3.

### L5. Standing merge authority

Delivers `+merge` in Finish, with the red, unreported-check, destructive, irreversible, security-sensitive, and production exclusions.
Verified by text tests and a manual transcript on a disposable repository; never exercised on a real project to manufacture evidence.
Built only if D4 is yes.

### L6. Capacity and worktree placement

Delivers `max=N` with the deferral rule and, if D5 is yes, Sum-made worktrees under the app's `worktrees.directory`, plus Finish's "only Sum-recorded worktrees" cleanup rule.
Verified by a transcript with `max=1` deferring a second builder, and by reading the created path against the app setting without editing it.

---

## What to leave out

- **Branch prefix (F5).** Sum names no branches with an agent prefix, so the problem it solves is absent.
- **Forge and PR-text tokens (F6).** They configure firstmate's Gerrit, Forgejo, and external-review adapters and its no-mistakes `pr` step; Sum has neither, and Finish already owns PR text.
- **The conditional `no-mistakes-prod-only` policy and `direct-PR` without review**, unless D3 chooses them: both exist to choose between firstmate's pipeline and a faster path that drops the independent reviewer, and Sum's review is not a pipeline step to skip.
- **Initialize.** It runs firstmate's no-mistakes gate setup; Sum has no setup by design.
- **`fm-ensure-agents-md.sh`.** A manual utility whose inserted sections are additions; L1's rule forbids helpers from making them, and users can write their own `AGENTS.md`.
- **Secondmate routing before add.** Sum has no secondmates.
- **Herdr.app space placement (`config/hc-spaces`).** It would put Sum-chosen labels into the app's window; the user asked Sum not to step on the app, and parent-linked helpers work without it.
- **Clone freshness sync.** It writes to checkouts at session start, and Sum has no session start.
- **Registry rebuild from clones.** It depends on firstmate's one-to-one clone directory; Sum's registry records existing checkouts elsewhere, so a rebuild would guess.

---

## Open decisions for the user

Ordered by how much depends on them.

### D1. What "custom instructions per project" should mean

Firstmate's per-project instructions are the repository's committed `AGENTS.md`, plus one private home-wide include; it has no private per-project text.

- (a) Parity only: L1 as planned. Per-repository instructions are committed and shared with every contributor; private instructions apply to every project.
- (b) Add a private per-project include, for example `~/.config/sum/projects/<name>.md` appended after the home include. This goes beyond firstmate and makes L1 depend on L2.
- (c) Keep one include file, with a heading per project that the lead selects. Also beyond firstmate, and harder to keep correct than (b).

Recommendation: (a), because the user asked for "just what firstmate does"; choose (b) if the reason for wanting projects was private per-repository text.

### D2. Where clones live, and what happens to existing checkouts

- (a) Firstmate-literal: `projects/<name>` inside the Sum instruction checkout (already ignored by `.gitignore`). Clones follow the checkout, which Update fast-forwards and which was replaced once at the HC cutover; Sum removed exactly this layout in #349.
- (b) One root the user names once (`root:` in the registry, for example `~/github`); clones go to `<root>/<name>`; existing checkouts are registered where they are, so no worktree link breaks.
- (c) No root: register any path and clone wherever the user says each time. Loses "Sum managing clones under one directory", which the user chose.

Recommendation: (b).

### D3. Which delivery modes, and whether any skips independent review

- (a) `pr` and `local`, with independent review in both: smallest change, review unchanged.
- (b) Firstmate's four, where `direct-pr` and the conditional policy's internal-only leg skip Work's independent reviewer: full parity, but it removes a review Sum requires today for those projects.
- (c) Firstmate's four names, with review kept everywhere: `direct-pr` then equals `pr`, so the extra names carry no meaning.

Recommendation: (a). Either way, a registry mode is a standing authorization to commit, push a task branch, and open a PR for that project, which changes Finish's per-task wording and needs root review.

### D4. Standing merge authority (`+merge`)

- (a) Include it, off by default, set only when the user dictates it, with the exclusions in the Fields table.
- (b) Leave it out: merges stay per task, as Finish says today.

Consequence of (a): the agent merges to a shared default branch without asking, which is a one-way door per merge; AGENTS.md already allows explicit delegation, and Finish's "for this task" becomes "for this task or by the user's standing grant for this project".
Recommendation: (a) for parity, because firstmate's `+yolo` is part of what the user asked for; only the user can make this call.

### D5. Where Sum-made worktrees go

- (a) Under the app's `worktrees.directory`, read without writing, so one convention exists.
- (b) Wherever each task chooses, as today (for example inside the Sum checkout's `.sum/dev/`).

Recommendation: (a), per "should not introduce a competing convention".

### D6. The procedure's name

- (a) `sum-projects`, next to `sum-project-factory`.
- (b) `sum-repos`, avoiding a sixth meaning of "project" at the cost of the user's own word.

Recommendation: (a).

---

## Verification Contract

- `mise run verify` passes for each layer, with the untracked-file and tool-set rules in `VERIFY.md`.
- Each layer adds or updates rows in `docs/features/native.md`; manual native rows stay "not-run here" until an authenticated transcript exists.
- Independent root review for every layer, because `skills/` is a policy path.
- L3 and L6 evidence uses disposable repositories in a scratch root and never touches `~/.herdr/worktrees` or a real registered project.

## Definition of Done

- The user has answered D1 to D6 or deferred them with recorded dates.
- Each built layer is merged by the user, with its feature rows and evidence.
- No Herdr app setting, mod, space, or app-made worktree changed during any layer.
