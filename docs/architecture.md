# Architecture

Sum owns working instructions; HC owns live terminals and native communication, Git owns source isolation, and the target project owns verification.
There is no required Sum executable, registry, task database, receipt protocol, lifecycle engine, release staging, collector, or background service.
The optional private registry of [registered projects](../skills/sum-projects/SKILL.md) is an ordinary file outside every repository that the user may never create; only the lead reads it, and no procedure requires it.
The `sum-verify` binary under `tools/verify/` is a separate, optional developer tool for the [verification contract](../VERIFY.md); ordinary instruction use never builds, installs, or runs it.
The `sum-judge` helper under `tools/judge/` is likewise an optional bounded-judgment tool documented in [Bounded judgments](judgments.md); ordinary instruction use never builds, installs, or runs it.
The optional `sum-route` helper under `tools/route/` is a short-lived command that can select an approved HC template before a native launch; see [template routing](routing.md).
Its `contract` and `inspect` commands are read-only and side-effect-free; `explain`, `select`, and `recover` write nothing and never maintain admission state, although an explicit `--remainder-live` request may refresh Remainder's own cache.
Explicit local admission reservation commands maintain caller-owned local admission files only when explicitly used.
It runs no service, daemon, startup wrapper, worker transport, task registry, or background coordinator, and Work and factory launches without it keep their manual or fixed choices.
The already-running native agent remains the caller: it reads the task and standing policy, supplies facts through the established owners, optionally invokes the compatible helper, receives a structured decision or unavailability result, performs the existing HC launch itself, and records the assignment evidence.
Selecting a worker never switches the harness or account of the Thread the user already started.

The approved task selects the role: an explicit bounded helper stays bounded, maintenance of Sum itself uses [Develop](../skills/sum-develop/SKILL.md), and operational coordination uses the native HC lead workflow.
Role selection precedes HC prerequisites and survives verification, review, finish, and resume.
Maintainers can work directly and use supported helpers in their current environment; actual HC operations retain native identity and lifecycle requirements.
In the operational workflow, the lead session stays free for messages.
It launches a native HC worker for implementation, investigation, builds, and CI, and steers that worker when a report arrives.
See [Work](../skills/sum-work/SKILL.md), [Review](../skills/sum-review/SKILL.md), [Finish](../skills/sum-finish/SKILL.md), and [Resume](../skills/sum-resume/SKILL.md).

```mermaid
flowchart TB
  Lead[Current native lead] -->|run --bg| Check[Project check]
  Lead -->|run --bg| Helper[Interactive helper]
  Check -->|Native exit notification| Lead
  Helper -->|Saved report and hc send| Lead
  Lead -->|hc send correction| Helper
  Lead --> Note[Ordinary task note]
```

The note and per-helper reports live outside disposable worktrees.
The factory pass index and those records also feed the observational catch-up/status presentation in [Resume](../skills/sum-resume/SKILL.md#catch-up-and-status); that view adds no service or second task ledger.
Native addresses are current observations, not durable conversation identity.
One lead per workspace and one writer per checkout are instructions, not hard locking.
Keep source stable for checks/review and use separate worktrees for concurrent writers.
[Native prerequisites](native-hc.md), [independent adoption](update.md), and [legacy boundaries](legacy.md) define operational limits.

## Delivery artifacts

Every role takes a candidate through the [candidate lifecycle](../skills/sum-finish/SKILL.md#candidate-lifecycle); operational helpers follow the [assignment lifecycle](../skills/sum-work/SKILL.md#assignment-lifecycle).
Maintainer delivery uses the current environment's supported tools and reporting route, without mandatory HC dispatch or `hc send`.
The [PR template](../templates/pull-request.md) standardizes review summaries, prescribed-check status tables, and before/after evidence across harnesses.
Screenshots show visual changes; validated transcripts or HTTP responses show CLI/API changes.
The authorized delivery role publishes and reads back the PR artifacts against its current head.
These are delivery requirements implemented by the existing procedures, not a Sum runtime or a second task ledger.
