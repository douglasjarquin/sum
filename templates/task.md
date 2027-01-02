# Task

## Recovery checkpoint

Use this compact section as the current-state index before opening detailed history.
Keep detail in its owning section or linked durable artifact; this index is not proof of success or authority.
Refresh it whenever the note is updated.

- Approved goal, role, scope, and authority: <concise current statement; details in Goal and authority>
- Current candidate and state: <identity and state; details in Source and candidate>
- Unresolved decisions: <open items or none; details in Decisions>
- Active or unresolved assignments: <roles, exact native addresses, immediate parents, assignment states, or none; details in Helpers and checks>
- Last confirmed effects: <launch, send, push, publication, or other externally visible effects confirmed, or none>
- Uncertain effects: <launch, send, push, publication, or other effects requiring reconciliation before repetition, or none>
- Exact next action: <one action>
- Durable evidence and reports: <paths outside disposable worktrees>
- Checkpoint updated: <UTC timestamp, or the information that could not be saved>

## Goal and authority

Approved goal, scope, user-selected harness/model/permissions, and standing decisions:
Launch route per helper role (authorization source, requested pin when present, template, template revision, policy revision, exact operation scope, machine/project/context and capability/quality filters, requested/observed/unknown permission posture, permission-config revision, technical boundaries, blocker when refused, reason codes), when routing is used:
Optional bounded work-kind outcome and route evidence, when used: <fixed kind, caller-approved route, ordinary fallback, or none>
Optional approved project tag outcome and vocabulary revision, when used: <tag, no_tag, or none>
Optional reviewer/computer preference evidence, when used: <eligible option preference or ordinary selection/placement>
Standing merge grant, when the project's line carries `+merge` (the granted identity, whether its grant record matched and the grant held or was void at intake, then each merge step's result, with the base branch's tip commit that steps 5 and 6 read, the merge method and whether the repository allowed only it or the user chose it, and the merge commit or the reason the merge was withheld; private, never published), or none:

## Source and candidate

Project, when the private registry of registered projects exists (registered name or not registered, with checkout path and resolution source in either case; an identity the user accepted for this task, with the recorded and live identities and the answer):
Repository, worktree, branch, and candidate/snapshot identity:
Candidate state:
Relevant dirty/untracked inputs and how they remain frozen for review/checks:
Task record location outside disposable worktrees:
Capacity, when the project's line carries `max=N` (N as read at intake, then for each writer launch N as read again, the count, the tasks counted, and whether the launch went ahead, was queued, or went ahead on the user's instruction for this task), or none:
Sum-made worktree, when the lead created one (path, branch, checkout, base commit, root and the setting it came from, and token, or no token when a Herdr worktree command made it; each writer that worked in it; then created, uncertain, removed, or left for the user, with the reason; private, never published), or none:

## Helpers and checks

| Role or command | Exact native address and immediate parent | Candidate | Report/output and exit status | Assignment state |
| --- | --- | --- | --- | --- |

Prescribed-check inventory / PR draft reference:
Independent reviewer report and reviewed candidate:
PR URL, published candidate, and evidence reference:

Decision-table guidance: use the optional dated deferral fields according to [the decision-deferral contract](../docs/decision-deferrals.md).
The deferral columns are presentation metadata only; they never replace the question, answer/source, disposition, or application evidence.
When converting a legacy four-column table, atomically upgrade the whole table rather than mixing row widths.

## Decisions

| Decision ID | Question | Actual answer and source | Disposition | Application evidence | Deferral instruction and source | Revisit date | Timezone | Deferral reason | Deferral occurrence | Presentation state | Presentation evidence |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |

## Remaining work

Required results, unresolved findings, limitations, and next action:
