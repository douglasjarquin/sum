---
title: Pin only the vendor text a copied rule depends on
date: 2027-01-02
category: architecture-patterns
module: sum-projects
problem_type: architecture_pattern
component: data_model
severity: medium
applies_when:
  - "Instructions or code restate a rule that lives in another product's installed source"
  - "A digest or version check decides whether that restatement still holds"
  - "The other product updates the file often for reasons unrelated to the rule"
tags: [vendor-source, digest, drift, herdr, worktree, pinning, fail-closed]
---

# Pin only the vendor text a copied rule depends on

## Context

Sum's Work skill computes where the Herdr app would put a worktree, so a worktree Sum creates sits at one of the app's own locations.
The app does not expose that rule as a command, so the skill states it in prose, read from the installed worktree mod, `main.js` in the `mods/worktree` folder of the app's home folder (outside this repository), and must stop rather than guess when the app's rule changes.

The first build of layer L6 (PR 482) pinned the SHA-256 of the whole mod file.
Independent review 1 found that the app's release notes record worktree-dialog changes in most recent versions, mostly to Remove worktree, Open worktree, or Windows behaviour rather than to the path.
Each such update would have changed the digest, so Sum would have created no worktree and no writer for any registered project could launch until a Sum maintenance release re-pinned it.
The check was correct but over-pinned: it stopped the ordinary case after a routine update.

## Guidance

Pin the text the rule depends on, not the file that holds it, and make the pin fail closed on any change to that text.

1. List every piece of the vendor source the restated rule uses: each function that builds the result, the method that combines them, and every line that defines, calls, or assigns their inputs.
2. Pin each function as a contiguous range, from its exact first line to its closing line, so an inserted, deleted, or changed line inside it changes the digest:

   ```sh
   sed -n '/^async function root(userHome) {$/,/^}$/p' main.js | shasum -a 256
   ```

   A missing start line gives the empty digest and a duplicated one prints two ranges, so both change the result without a separate count.
3. Pin the set of reference lines with one pattern over the whole file, so a new call, a shadowing definition, or a reassignment anywhere else also changes a digest:

   ```sh
   grep -E '\b(root|slug|repoOf)\b *(=|\()|this\.(on|root|repo|userHome) *=[^=]' main.js | shasum -a 256
   ```

4. Stop when any digest differs, a command fails, or the file is missing, and say the rule must be read again; never adapt the restatement on the fly.
5. Run the exact commands from the instructions, as written, in each shell the reader may use; this repository checked `/bin/sh` and `/bin/zsh`, BSD `sed` and `grep`, and the user's `ugrep`.

Also confirm the inputs the vendor code reads at run time come from the same place the restated rule reads them.
Here the app reads its home folder and `$HOME` from its own process, so Work reads them from the running app's environment (only those two entries) rather than trusting the lead's environment.

## Why This Matters

A whole-file pin looks maximally safe but makes the feature stop working in the ordinary case, which pushes users to bypass it or pushes maintainers to re-pin without re-reading.
A fragment pin keeps the safety that matters, stopping whenever the depended-on rule changes, while letting unrelated vendor work through.
What neither catches is a change to the vendor's runtime behind an unchanged file, such as what `appHome()` returns; state that limit rather than claim more.

## When to Apply

- A restated third-party rule must track an installed file that changes for unrelated reasons.
- The restatement must fail closed, not approximate, when the rule changes.
- The depended-on text can be named by exact first lines and a small set of reference patterns.

## Examples

Proof from L6 repair 1, run on copies of the installed Herdr.app 0.1.21 mod in disposable scratch, never the installed file:

- Four unrelated edits (Remove worktree's message, the `ago` helper, a comment, and an inserted top-level line) kept all six fragment digests while the whole-file digest changed.
- Seven path-rule edits each changed at least one digest: the default directory, the `slug` character class, the `.bare` rule, lowercasing the branch in `create`, a line inserted inside `root`, a `this.root` reassignment elsewhere in the file, and renaming `slug`.

## Related

- `skills/sum-work/SKILL.md`, "Task worktree for a registered project", step 2, holds the commands and digests.
- `tests/test_instruction_package.py`, `test_capacity_and_task_worktree_rules`, compares those lines whole.
