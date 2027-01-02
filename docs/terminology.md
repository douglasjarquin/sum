# Terminology

- Lead: the current conversation responsible for approved work and final results.
- Helper: a bounded builder or reviewer with an explicit immediate parent and report destination.
- Candidate: the exact source inputs inspected or checked, including dirty/untracked content when relevant.
- Assignment state: where one helper or command stands, by a name from [Work](../skills/sum-work/SKILL.md#assignment-lifecycle).
- Candidate state: where a candidate stands and which of the `checked`, `reviewed`, and `published` marks it holds, by a name from [Finish](../skills/sum-finish/SKILL.md#candidate-lifecycle).
- Task note: the lead-owned ordinary Markdown checkpoint outside disposable worktrees.
- Report: one interactive helper's substantive findings, questions, results, and limitations.
- Native address: an HC terminal address observed in the current matching core, not a permanent conversation identifier.
- Registered project: one line in the operator's optional private registry, `~/.config/sum/projects.md`, that names a repository checkout; see [Projects](../skills/sum-projects/SKILL.md).
  It is separate from the GitHub Projects factory's board, routing's `owner/repo` project value, and the optional application's projects.

Historical runtime terms such as coordinator claims, receipts, collectors, and staged releases are not part of the new default.
