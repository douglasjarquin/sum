# Issue #378 factory workflow contract evidence

Issue [#378](https://github.com/douglasjarquin/sum/issues/378) asks the native Sum Pack 3 instructions to document the GitHub Projects factory workflow and draft PR review gate.
The controlling instructions are [the factory skill](../../skills/sum-project-factory/SKILL.md), [factory operations](../../skills/sum-project-factory/references/operations.md), and the linked native Work, Review, Finish, and Resume procedures.
This file records offline contract walkthroughs for that documentation.
They are procedure evidence only; they do not prove live factory behavior, authenticated HC operation, GitHub writes, or production adoption.
Live factory scenarios remain in [the project factory acceptance matrix](project-factory.md).

## Contract walkthrough: draft correction and owner merge

This walkthrough uses a hypothetical issue `example-org/repo#1`, draft PR `https://github.com/example-org/repo/pull/2`, first head `H1`, and replacement head `H2`.
It shows the documented control flow, not an observed live run.

| Step | Required factory behavior | Controlling instruction |
| --- | --- | --- |
| Open the draft | The builder freezes `H1`, opens the draft within its delivery authority, registers the exact PR URL in the task note, and records whether the linkage is closing or non-closing. | Factory operations review and promotion; Finish candidate lifecycle |
| Choose linkage | `Closes #1` is allowed only when all issue acceptance is met. If deployment, provider evidence, or an owner decision remains, the body uses `Refs #1` and names that remaining acceptance. | Factory operations review and promotion |
| Babysit checks | The assigned worker or coordinator pass accounts for applicable checks on `H1`, including checks outside GitHub Actions and required tests omitted from the default CI lane. A check that cannot run in draft is a concrete blocker, never a reason to promote merely for CI. | Factory operations review and promotion |
| Report and review | The builder reports frozen head `H1`, check evidence, and remaining acceptance to the coordinator. The coordinator dispatches independent review on a separate native thread, and the reviewer returns its verdict and findings to that coordinator. | Work, Review, and factory operations |
| Hold on a finding | A blocking review finding keeps the PR in draft. The coordinator routes the finding to a repair worker and does not reuse the `H1` review as evidence for a changed head. | Review, Finish repair procedure, and factory operations |
| Correct the head | The repair worker publishes `H2`. The factory treats `H1` as superseded, rechecks affected local and hosted checks for `H2`, and dispatches fresh independent review of `H2`. | Finish candidate lifecycle and factory operations |
| Green re-review | The fresh reviewer reports no blocking findings for `H2`. After every required check has a current passing result for `H2`, the coordinator verifies GitHub's live PR head is still `H2`, verifies that the recorded check results belong to `H2`, marks the PR ready, and reads back the non-draft state. | Factory operations review and promotion |
| Owner merge | A human or separately authorized process merges the PR. The factory does not merge merely because the PR is ready. | Factory operations merge boundary |

## Contract walkthrough: duplicate merge event

The factory receives two signals for the same registered PR merge.
Before either signal has an effect, the pass reads live GitHub state and verifies the exact PR URL, merged state, head SHA, merge commit SHA, linked issue, closing linkage, and board item status.
The first confirmed merge applies its board, issue-accounting, cleanup, and refill or cap-delay effects idempotently, reads those effects back, and only then records a durable receipt keyed by that registered PR identity and merge commit.
The second signal causes no second board update, issue accounting, cleanup, or refill only when the live PR and board state still match the effects recorded in that receipt.
If the first pass was interrupted before the receipt, recovery compares live state with the intended effects and completes missing effects idempotently before writing it.
If receipt persistence was uncertain, Resume reconciliation inspects the exact prior effects before any repeat.

## Contract walkthrough: closure without merge

A registered PR is closed without merging.
The factory verifies that closed-unmerged state from live GitHub rather than trusting a message.
It preserves the branch, checkout, reports, review, CI evidence, and closing evidence.
It reconciles the issue card outside `Done` with the blocker visible.
It neither reopens the PR nor claims a replacement without operator direction.

## Contract walkthrough: refill delayed by the cap

A confirmed merge is processed once and its dependent accounting is complete.
The factory then considers at most one eligible `Ready` card after existing repair and follow-up precedence and the normal ownership, dependency, delivery, and overlap checks.
If either the global or repository lane cap is full, no card is admitted.
The delayed refill and its cap reason are recorded in the owning task note or another persistent factory record, not only in `last-pass.md`, then reconsidered on a later pass when capacity exists.
A duplicate merge signal cannot create another refill.

## Boundary checks

- The authorized merge boundary remains explicit: factory readiness is not merge authority, and only a human or separately authorized process merges.
- A partial merge keeps genuine remaining acceptance open and recorded rather than converting the parent issue into a completed delivery.
- Reports, checkouts, pending receipts, and uncertain effects survive pass interruption for Resume reconciliation.
- Completed one-time workers are collected only after their reports and terminal effects are reconciled.
- The legacy Grok Bot factory contract remains separate under `grok-bots/` and [the legacy documentation](../legacy.md); this native contract neither imports nor edits it.

## Automated coverage

`tests/test_project_factory_docs.py` statically verifies the documented contract anchors, walkthrough coverage, native skill links, reference-case non-default boundary, merge boundary, terminal-event idempotence, and legacy separation.
`tests/test_instruction_package.py` verifies that local documentation links resolve.
These checks protect the text contract only.
They are not substitutes for authenticated factory operation.

## Remaining live acceptance

A live qualification still needs a disposable or operator-approved board and repositories, authenticated native HC harnesses, a draft with a real review finding and corrected head, green re-review, owner merge, duplicate terminal signal, closure without merge, and cap-delayed refill.
That evidence belongs in [the project factory acceptance matrix](project-factory.md) with exact SHAs, URLs, timestamps, and redacted transcripts.
