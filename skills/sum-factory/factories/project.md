# Project factory

runner: native HC

The floor is an operator-enrolled GitHub Projects board.
Use the [GitHub Projects factory skill](../../sum-project-factory/SKILL.md) from the native HC coordinator.
Its [operations guide](../../sum-project-factory/references/operations.md) defines the private profile, wake command, and acceptance requirements.

The operator can keep build, repair, and review presets in [private helper settings](../../sum-project-factory/references/operations.md#helper-launch).

The factory picks up open `Ready` issues within the global and per-repository lane limits.
It moves them through `In progress` and independent review in `In review`.
An issue moves to `Done` when its acceptance is complete and its PR is ready to merge.
It watches open factory PRs and returns an issue to `In review` when its PR loses merge readiness.
The operator merges.
Complete delivery uses a GitHub closing reference.
Partial delivery uses a non-closing reference and leaves the parent issue open outside `Done`.

Run this factory from native HC. The Grok Bot factory runner supports the software and directive workflows.
