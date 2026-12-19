# sum

<img width="2560" height="1280" alt="Classic layout@2x" src="https://github.com/user-attachments/assets/447b7908-7afd-4766-8681-9333f1586ee4" />

Sum is a small distribution of agent instructions and skills for software work in an existing HC-backed Herdr terminal.
Give the usual coding agent a task in the same conversation.
In the operational workflow, the lead session stays free for messages.
It launches a native HC worker for implementation, investigation, builds, and CI, asks an independent reviewer, receives native reports, and steers follow-up.

## Start

1. Start the supported Herdr app independently and open one of its HC-backed terminals.
2. Clone this repository into a separate path, enter it, and launch your chosen interactive agent there.
3. For Codex use `codex --no-daemon`; preserve your usual account, model, and permissions.
4. Give the agent the task; [AGENTS.md](AGENTS.md) is the shared entry contract.

Ordinary native startup requires no Sum executable, build, setup, initialization, or service.
The separate [optional Go application](apps/sum/README.md) is in development; its engine and service acceptance are not yet established.
Its experimental Pi SDK sidecar requires the repository-pinned Node runtime and dependencies installed by `mise run app:deps`; native startup does not use them.
The optional `sum-verify` developer tool for the [verification contract](VERIFY.md) is separate and is never needed to use the instructions.
The optional `sum-route` helper likewise has a checkout-scoped compatibility contract in [template routing](docs/routing.md); reading instructions never builds it, and direct startup plus manual or fixed launches work without it.
Read [native prerequisites and qualification limits](docs/native-hc.md) before delegation.
The currently inspected local artifacts are documented, but authenticated native acceptance remains unrun; do not read their version strings as a support guarantee.

## Try the development TUI

Run `./tui` from this checkout with mise installed.
It builds the app and opens the `dev` space with a private host in the same terminal.
Outside the command palette, press F5 to rebuild and reconnect after edits, or Esc to exit the TUI and its host.
F5 only shows a notice instead while the composer holds a draft, a host request is in flight, or a typed read is pending.
With the palette open, F5 does nothing and Esc only closes the palette.
Ctrl+C always exits the TUI and its host, even with the palette open or a draft in the composer.
Exiting does not keep a draft, and reloading or exiting stops the development host, so finish active work first.
The reopened TUI starts like a fresh launch: it reads a new snapshot and forgets the open saved view and the connection you were inspecting.

Development state lives under `~/.sum/tui-dev`, or under `SUM_TUI_STATE_DIR` when it is set.
The `sum dev` command chooses that directory itself, not from `SUM_STATE_DIR`.
With symlinks resolved, it refuses a directory that is, contains or lies inside the regular state directory other `sum` commands would use, before it creates anything and before `./tui` checks or signs in to it.
Links placed inside the development directory are not followed by that check.
Use `./tui login` once for AI replies.
It installs the pinned engine dependencies, signs in to the development state and opens the TUI.

## Operate or maintain

An operator uses Sum's native HC workflow, for example: “Use Sum to coordinate the login fix in my application.”
That path requires a qualified HC-backed terminal and the native procedures below.
A maintainer changes Sum itself, for example: “Audit Sum's open issues, close the completed ones, and fix the rest.”
Maintenance uses [Develop](skills/sum-develop/SKILL.md) and the current coding environment's Git, GitHub, shell, and supported helpers, without requiring HC for ordinary repository work.
The approved task selects the role before native prerequisites; neither the checkout location nor HC availability selects it.
An explicit bounded helper keeps its assignment and immediate parent in either mode.

If an existing conversation is stuck in operator routing, say: “Maintain Sum itself in this coding session; use sum-develop and apply HC prerequisites only to actual HC operations.”
No restart, extra role confirmation, memory wipe, or global harness change is needed.
Preserve unfinished work and existing helper relationships when changing tasks or modes.

## Skills

Browse the [skill index](skills/README.md) to find native HC operations, maintenance procedures, verification tools, and factory settings.
`CLAUDE.md`, `GEMINI.md`, and `GROK.md` point to the same entry contract; a pointer is not harness qualification.
Helpers in other repositories receive the absolute procedure path in their briefs.

Keep a [small task note](templates/task.md) and separate helper reports outside disposable worktrees.
One lead per workspace and one writer per checkout are working conventions, not enforced locks.
Use separate Git worktrees for concurrent writers and freeze candidate inputs for checks/review.

## Adoption and development

Use [independent adoption](docs/update.md) between sessions; preserve any serving legacy installation and its callbacks.
[Update](skills/sum-update/SKILL.md) fast-forwards a clean instruction checkout between sessions and refreshes optional helpers that are already installed or explicitly requested.
The excluded [Grok Bot packs and legacy software factory](docs/legacy.md) keep their existing contracts and a separate legacy target.

Every implementation candidate receives independent review.
Requested PRs use the [shared delivery template](templates/pull-request.md), with every prescribed verification step accounted for and comparable evidence of changed behavior.
Missing required review, checks, or published evidence leaves delivery incomplete; an authorized draft can expose the gaps.
Optional tools under `.agents/skills/` provide portable verification and evidence capture; the artifact standard also works with the target repository's own tools.
They do not run at ordinary startup.
See [CONTRIBUTING.md](CONTRIBUTING.md), [VERIFY.md](VERIFY.md), and [acceptance evidence](docs/verification/issue-348.md).
Credits and retained notices are in [ATTRIBUTIONS.md](ATTRIBUTIONS.md).
