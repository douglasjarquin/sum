---
title: Pin the whole vendor file a copied rule depends on
date: 2027-01-02
last_updated: 2027-01-02
category: architecture-patterns
module: sum-projects
problem_type: architecture_pattern
component: data_model
severity: high
applies_when:
  - "Instructions or code restate a rule that lives in another product's installed source"
  - "A digest or version check decides whether that restatement still holds"
  - "A wrong result from the restated rule would step on the other product's own data or features"
tags: [vendor-source, digest, drift, herdr, worktree, pinning, fail-closed, heuristic]
---

# Pin the whole vendor file a copied rule depends on

## Context

Sum's Work skill computes where the Herdr app would put a worktree, so a worktree Sum creates sits at one of the app's own locations.
The app does not expose that rule as a command, so the skill states it in prose, read from the installed worktree mod, `main.js` in the `mods/worktree` folder of the app's home folder (outside this repository), and must stop rather than guess when the app's rule changes.

The first build of layer L6 (PR 482) pinned the SHA-256 of the whole mod file.
Independent review 1 found that the app's release notes record worktree-dialog changes in most recent versions, mostly to Remove worktree, Open worktree, or Windows behaviour rather than the path, so each such update would stop Sum-made worktrees until Sum was updated.
Repair 1 replaced it with a fragment pin: five `sed` ranges over the functions that build the path (`root`, `slug`, `git`, `repoOf`, and the method `create`) plus one `grep` of the lines that define, call, or assign their inputs.
A note in this folder then taught "pin only the vendor text a rule depends on".

Independent review 2 disproved that.
It made seven one-line edits to a copy of the mod, each outside the pinned text and each moving the app's worktree, and all six fragment digests still matched:

- member assignment: `this.repo.name = this.repo.name.toLowerCase();`, or `repo.name = repo.name.replace(/\.git$/, "");`;
- compound assignment: `if (!this.on) this.root += "/local";`;
- the branch text: `this.text = this.input.value().toLowerCase();` in the input's change handler, or a prefixed `branch` prop;
- `Object.assign(this, { root: this.root + "/v2" });`;
- rebinding the import: `appHome as hostHome` plus a module-level `const appHome = ...`.

Each one would have made Sum create a worktree and branch where the app would not, the one outcome the user's standing constraint ("dont step on my herdr worktree features") forbids.

## Guidance

A pin over parts of another program's source is a text heuristic: it catches the edits its author thought of, and it cannot be made a proof, because a language offers unbounded ways to change a value from outside the pinned lines (member writes, compound operators, reflection, import aliasing, shadowing, the inputs a UI feeds in).
Widening the pattern only moves the gap.
When a wrong answer is worse than no answer, pin the whole file:

```sh
shasum -a 256 main.js
```

That is sound for that file, since any change to it stops, and brittle, since any unrelated update stops too.
Say the cost plainly and design the stop as a question, not a dead end:

1. On a mismatch, do nothing the restated rule would do.
2. Tell the user, in plain words, that the vendor file has changed since the rule was read.
3. Offer the safe alternatives for this one task (here: work in the registered checkout, or wait until Sum's maintenance reads the rule again), and ask once.
4. Infer nothing else from the mismatch, and never read the changed file and apply its rule on the fly; re-reading belongs in maintenance, with review.

Also confirm that the inputs the vendor code reads at run time come from the same place the restated rule reads them.
Here the app reads its home folder and `$HOME` from its own process, so Work reads them from the running app's environment (only those two entries) rather than trusting the lead's environment.
No pin sees a change outside the pinned file, such as in the vendor's runtime, what `appHome()` or `home()` return, or which mod and props the menu entry that opens the dialog uses; state that limit rather than claim more.

## Why This Matters

The fragment pin looked like a strict improvement: fewer false stops, same safety.
It was fewer false stops and less safety, and its documentation claimed the opposite ("a change to the path rule still stops creation").
A check whose guarantee is false is worse than a brittle one, because the brittle one fails visibly and the false one fails silently, in the direction the check exists to prevent.
Usability pressure on a safety check is real, but the answer is a cheap, honest stop (one question per task), not a narrower check.

## When to Apply

- A restated third-party rule must fail closed when the rule changes, and a wrong result would damage the other product's data or features.
- Before narrowing any integrity check over foreign source, try to break it from outside the pinned region; if one edit gets through, the narrower check is a heuristic.
- Where a wrong result is merely inconvenient, a documented heuristic can be acceptable, but call it one.

## Examples

Proof from L6 repair 2, run on copies of the installed Herdr.app 0.1.21 mod in disposable scratch, never the installed file:

- Review 2's seven edits: the old fragment check passed each one; the whole-file digest differed for each.
- Three unrelated edits (a header comment, a trailing blank line, the Remove dialog's title): the whole-file digest differed for each, which is the accepted cost.

## Related

- `skills/sum-work/SKILL.md`, "Task worktree for a registered project", step 2, holds the digest and what the lead tells the user on a mismatch.
- `tests/test_instruction_package.py`, `test_capacity_and_task_worktree_rules`, compares those lines whole.
- The plan's "Settled in L6" records the choice and its cost for the user to confirm.
