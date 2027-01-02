---
title: Prove ownership and read every local-only store before deleting a Git repository
date: 2027-01-02
last_updated: 2027-01-02
category: architecture-patterns
module: sum-projects
problem_type: architecture_pattern
component: data_model
severity: high
applies_when:
  - "A procedure or tool deletes a Git checkout, clone, or worktree it believes it made"
  - "A shared record (a registry, a config file, a task list) names where the thing to delete lives"
  - "A removal preflight decides that a repository holds nothing that a remote does not also hold"
tags: [deletion, data-loss, provenance, git, preflight, reflog, skip-worktree, remote-evidence, fsck, allowlist]
---

# Prove ownership and read every local-only store before deleting a Git repository

## Context

Independent review 1 of PR 479 (the `sum-projects` clone, create, and remove layer) found that remove could delete the wrong repository and could delete work that its preflight never read.
Both came from one assumption: that a record saying where a repository lives, plus an empty `git status` and pushed branches, proves that Sum made it and that nothing local would be lost.

Ownership: the registry is one file shared by every Sum checkout on the machine, while `projects/` belongs to each checkout.
A line without a path, written when one checkout cloned `example`, also matched a different repository the user had put at `projects/example` in another checkout, and a hand-written line matched a directory Sum never made.
Path checks, the checkout check, and a passing preflight all succeeded on that other repository.

Local-only state: on Git 2.54 these survived an empty `status --porcelain --ignored --untracked-files=all --ignore-submodules=none` and pushed refs, and would have been deleted:

- edits to tracked files marked `--skip-worktree` or `--assume-unchanged` (status does not compare them);
- a commit reachable only from a reflog, such as after `commit` then `reset --hard`;
- a commit no reflog holds, such as a dropped stash or an expired reflog entry;
- a remote-tracking ref holding the only copy after the remote deleted the branch;
- hand-written hooks, local configuration such as a signing key, `info/` files, and `rr-cache`;
- an unpushed branch "advertised" by a remote that is the clone itself (`git remote add self .`), or by an `https://` remote that a global `insteadOf` rewrites to a local path.

Independent review 2 found two more gaps in the repaired preflight.
A file staged with `git add` and then discarded with `git reset --hard` survives only as an unreachable blob, and a preflight that read only `unreachable commit` lines from `git fsck --unreachable` deleted it unread.
And an ordinary worked-in, fully pushed clone could never pass, because the Git-directory allowlist had been built from a fresh clone and called every other entry "the user's".
Git itself leaves files there during ordinary use; a probe of commit, amend, switch, clean and conflicted rebase, merge (clean, conflicted, squash), cherry-pick, revert, stash and drop, reset, fetch with and without pruning, push, pull, worktree add and remove, bisect, `gc --auto`, `gc`, and maintenance on Git 2.54 found three that persist:

- `AUTO_MERGE`, left by a conflict-free rebase, cherry-pick, or revert until the next switch or commit;
- `REBASE_HEAD`, left after a rebase that stopped on a conflict has finished, and kept through `gc`;
- `info/refs`, written by plain `git gc` through `update-server-info`.

Files such as `MERGE_HEAD`, `rebase-merge`, and `BISECT_*` exist only while an operation is in progress and vanish when it ends.

## Guidance

Before an irreversible delete, require positive provenance, not a locator.
Write it when the thing is made, store it with the thing in a place a copy cannot carry, bind it to the thing's current real path, and check it together with the recorded identity.
For a Git repository, a file in its Git directory works: Git never copies a Git directory's own files in a clone.
`sum-projects` writes `sum-projects-made` holding the repository's real path, and deletes only when that file names the target's current real path, the registry entry has no path, and the live identity matches; otherwise it only offers to unregister.
A moved checkout or a copied directory then fails safe.

Then read every store of local-only state with a command configuration cannot hide, and accept remote evidence only from a remote that is not local:

- Git directory: allow only the entries a clone makes plus the files Git writes during ordinary use (`AUTO_MERGE`, `REBASE_HEAD`, `info/refs`), hooks ending in `.sample`, an `info/exclude` with only comments, and the local configuration keys a clone writes.
  Build that list by probing ordinary use, not from a fresh clone, and say of any other entry that it *may* be the user's.
  Allowing a pseudoref is safe only because `fsck` does not count `ORIG_HEAD`, `REBASE_HEAD`, or `AUTO_MERGE` as a root, so an object only one of them names is still reported as unreachable; `rev-list --all` does not include them either, and `gc --prune=now` prunes such objects and leaves `fsck` clean.
  Check this first and stop on a finding, so later commands never run repository-local configuration such as filters or a file-system monitor.
- Working tree: explicit-flag status with `-c core.fsmonitor=false`, and every `git ls-files -v` line tagged `H ` (`S` is skip-worktree, a lowercase tag is assume-unchanged).
- Commits: `git rev-list --all --reflog --stdin`, given `^<id>` on standard input for every advertised commit, prints nothing, which also covers stale remote-tracking refs and stashes.
  Pass the IDs on standard input with their own `^`: a command-line `--not` does not apply to standard input, so `rev-list <ref> --not --stdin` lists commits the remote has (on Git 2.54 it listed 3 where the `^` form listed 1).
- Objects: `git fsck --connectivity-only --unreachable --no-progress` prints no `unreachable` line of any type, and any other line is a finding; an unreachable blob, tree, or tag can hold the only copy of work, such as content staged and then discarded.
- Remotes: read fetch and push URLs with `git remote get-url --all` and `--push --all`, which expand `insteadOf`, and accept only `https://`, `ssh://`, or `host:path` addresses that do not point at the clone.

When the preflight stops, report what it found and nothing more.
Give each finding exactly as read (the step, the path, ref, or object, and the count) and what it may hold that no remote has; name every step that did not run or could not finish and what is therefore unknown; and say that nothing changed, that unregistering removes only the registry line, deletes nothing, and ends Sum's ability to check the clone or delete it, and that the check runs again whenever the user asks while the project stays registered.
Name no command, no step, and no order of steps for the user to take in the clone, and never say or imply that any action there is safe.
A clone that was worked in usually stops, and clearing it is the user's own Git work; one never worked in passes, unless its remote has changed since, a Git template added files to it, its repository uses Git LFS and was cloned with Git LFS installed, it tracks a symlink that leads outside it, or, rarely, its repository cannot be checked out cleanly on this file system, such as one that tracks two paths differing only in case; and unregistering stays available.

## Why This Matters

Each gap was a silent, unrecoverable loss: the deleted repository was either someone else's or held the only copy of the user's work.
A stop rule such as "stop on anything uncertain" cannot fire on state no step reads, so the enumeration itself is the safety property.

A stop is also only as safe as what it tells the user to do next.
A step that reads as routine can lose exactly the work the stop protects, and each one needs its own proof that it cannot; repairs 2 to 4 of PR 479 named such steps, and three reviews in a row found a way to lose work through one:

- deleting the directory after unregistering, where a preflight that stopped at the Git-directory step had read none of the later stores, so the directory could hold the only copy of unpushed commits, stashes, or uncommitted work (review 4, a Git LFS clone);
- removing an unexpected Git-directory file, where `MERGE_AUTOSTASH`, left by `git merge --autostash` stopping on a conflict, held the only reference to the uncommitted changes, which the garbage collection named next deleted (review 5);
- removing a linked worktree, which orphans every commit only its HEAD holds, so the same garbage collection deletes them (review 5);
- expiring every reflog's unreachable entries, which also empties the stash list, because `refs/stash` keeps only the newest stash (on Git 2.54, three stashes became an empty stash list, and only the newest survived under `refs/stash`).

So the stop report names no step at all: it says exactly what was found and what did not run, and clearing a finding stays the user's own Git work.
The cost is convenience, not data: a worked-in clone usually stops, and Sum does not say how to clear it.

## When to Apply

- Any Sum procedure that removes a checkout, clone, or worktree, including future cleanup paths.
- Any record shared across checkouts, machines, or users that names a per-location object.

## Examples

The scratch demonstration for the repair used two fake Sum checkouts sharing one stand-in registry and a local bare remote.
The other checkout's hand-made clone, whose preflight passed, stopped at "made-here marker missing"; a copied clone stopped at "marker names another path"; a created repository with no remote and a clone whose origin changed stopped at the identity match.
The hidden-flag clone, where the old status command printed nothing, stopped on `S a` and `h b`; the reflog, dropped-stash, expired-reflog, hook and config, self-remote, `insteadOf`-to-self, and stale remote-tracking cases each stopped in the preflight.

Repair 2's demonstration used one fake Sum checkout and local bare remotes.
A staged-then-reset file, a deleted annotated tag, and a commit named only by `REBASE_HEAD` after the reflogs expired each stopped on `fsck` unreachable objects.
A clone that was branched, committed, amended, pushed, squash-merged on the forge, and pulled stopped; once the scratch run had cleared its branch, remote-tracking ref, reflogs, and unreachable objects, it passed with `info/refs` present and no other Git-directory entry touched.
Clones left with `AUTO_MERGE` or `REBASE_HEAD` passed after the same clearing, a clone never worked in passed, and every data-bearing case from repair 1 still stopped.

## Related

- `skills/sum-projects/SKILL.md`, sections "Repositories under `projects/`", "Remove: unregister, or delete a clone", and "Removal preflight".
- `tests/test_instruction_package.py`, whose test `test_registered_projects_clone_create_and_remove_rules` compares those sections whole.
- [Bind validation and control to the same external identity](bind-check-and-control-to-the-same-external-identity.md): a locator meaningful only in one scope is not identity.
