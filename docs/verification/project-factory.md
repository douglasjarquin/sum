# GitHub Projects factory acceptance

Use a disposable GitHub Projects board, disposable repositories, a private HC profile, and the operator's authorized authenticated harnesses.
Gather the exact candidate, base and PR SHAs, board and issue IDs, verified terminal and parent identities, timestamps, and saved reports.
Keep credential values and private issue content out of transcripts.

| Scenario | Expected evidence | Observed delivery status |
| --- | --- | --- |
| Discovery | Both harness projections resolve to the optional factory skill and legacy files match their pinned baseline. | Covered by the package assertions. |
| Wake CLI | An absent slot is launched, uncertain launch is reconciled, and only the exact qualified idle terminal is sent input. | Automated command-boundary scenarios in `tests/test_project_factory_wake.py`. |
| Isolated native transport | Installed HC starts one root, recovers a missing address from its attempt label, delivers a guarded wake, and starts a different terminal after the old one exits. | Observed with HC 0.1.22 and a model-free foreground fixture in a scratch core. |
| Actual scheduled harness | An enabled disposable scheduler reaches the selected authenticated model, receives work that arrived while idle, and resumes from a confirmed coordinator exit. | Blocked for the tested Codex profile. It reports `done` after a turn, while HC 0.1.22 cannot condition a send on `done`. LaunchAgent cadence was not run. |
| Cross-model recovery | Reproduce interruption after claim and after draft PR creation, then resume with another supported model without duplicate work. | Not run. Requires authenticated harnesses and a writable disposable board and repo. |
| Repair checkpoint recovery | The worker's turn ends during lesson capture with an in-progress checkpoint and uncommitted edits. The next pass identifies the unfinished assignment, preserves the edits, and resumes or records who can act without starting a second writer. | Not run in isolated acceptance. |
| Missed repair notification | A worker pushes and saves a final report before losing its notification. The pass verifies the report and candidate, collects it once, and keeps cleanup with the immediate parent. A repeat pass launches no duplicate follow-up. | Not run in isolated acceptance. |
| Admission | Two eligible repos share a global limit of two with a local limit of one, and a waiting PR frees capacity. | Not run against actual agents. |
| Stale draft evidence | The same independently reviewed draft moves from pending to passing CI with no worker active. The next pass updates the Pipeline and promotes it once when eligible. A changed head, unknown check result, or explicit hold keeps the corresponding blocker visible. | Not run against a writable GitHub pilot. |
| Review and delivery | An independent reviewer reports on the actual head. A ready-only required check that cannot run while the PR is draft remains a recorded blocker and does not cause promotion. `Done` leaves the issue open until the operator's default-branch merge. | Not run against a writable GitHub pilot. |
| Draft correction cycle | A draft with a blocking review finding stays draft, the replacement head receives fresh checks and green independent re-review, live head/checks are verified before ready handoff, and only the owner or separately authorized process merges. | Offline contract walkthrough recorded in [issue #378 evidence](issue-378.md); live authenticated execution not run. |
| Terminal event reconciliation | A duplicate merge event is processed once, a closure without merge preserves evidence and reconciles its card, and a cap-delayed refill admits at most one eligible Ready card only when capacity exists. | Offline contract walkthrough recorded in [issue #378 evidence](issue-378.md); live authenticated execution not run. |
| Partial delivery | A reviewed slice with non-closing linkage becomes ready. The parent stays open outside `Done` after the operator merges. A draft narrowed from full delivery to a partial slice stays in draft until its old closing intent and actual linkage are reconciled. | Not run against a writable GitHub pilot. |
| Hidden closing keyword | A partial draft says `Refs` and has no closing issue listed in GitHub, but a candidate commit has a closing keyword. The pass detects the keyword and withholds promotion. | Not run against a writable GitHub pilot. |
| Regression and repair | Conflicts, required CI failures, or confirmed loss of closing intent send a factory issue from `Done` to `In review`. An incomplete read alone leaves the last confirmed state stale. A repaired head earns new evidence before the issue can return to `Done`. | Not run against a writable GitHub pilot. |
| Board workflow settings | Project status changes preserve the GitHub issue state, and archive or linkage rules allow upkeep. A disposable `Done` transition that closes its issue fails qualification. | Not run against the deployment board. A workflow's enabled flag does not establish its trigger or effect. |

## Model-free native wake evidence

The baseline checkout had no optional factory skill, wake command, or packaged factory link.
During implementation the first isolated HC run launched `t1` but could not recover its identity on the next pass.
The installed HC's `ls --all --json` summary omitted labels even though the exact terminal's `get --json` result included them.
The current wake command uses HC's server-side label filter when the address receipt is missing and verifies the exact result with `get`.

An isolated fixture with fresh socket, state, and config paths emitted native idle status and exited after reading a single wake.
The commands were driven through the wake module, using the real installed HC executable.

```text
Started t1; verify the coordinator's first turn.
Wait reason: status
Wake sent to t1; HC turn 0.
Started t2; verify the coordinator's first turn.
Model-free native HC proved launch, missing-address reconciliation, guarded wake and replacement.
```

This evidence covers the wake command and upstream HC transport.
A separate isolated Codex CLI 0.172.0 probe reached `working` with the factory startup prompt and no enrolled repositories.
A read-only Codex turn completed in a second isolated probe, and HC reported the live terminal as `done`.
HC 0.1.22 only accepts `idle` or `working` as send conditions.
[Upstream HC issue #154](https://github.com/herdrdev/herdr-core/issues/154) tracks conditional sends to a `done` recipient.
This profile cannot qualify for recurring guarded factory wakes with the tested HC version.
An interactive model session, LaunchAgent cadence, GitHub writes, and independent candidate delivery still require the acceptance rows above.
Activate only after the deployment board qualifies and the operator authorizes it.
