---
title: Prove ownership and read every local-only store before deleting a Git repository
date: 2027-01-02
category: architecture-patterns
module: sum-projects
problem_type: architecture_pattern
component: data_model
severity: high
applies_when:
  - "A procedure or tool deletes a Git checkout, clone, or worktree it believes it made"
  - "A shared record (a registry, a config file, a task list) names where the thing to delete lives"
  - "A removal preflight decides that a repository holds nothing that a remote does not also hold"
tags: [deletion, data-loss, provenance, git, preflight, reflog, skip-worktree, remote-evidence]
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

## Guidance

Before an irreversible delete, require positive provenance, not a locator.
Write it when the thing is made, store it with the thing in a place a copy cannot carry, bind it to the thing's current real path, and check it together with the recorded identity.
For a Git repository, a file in its Git directory works: Git never copies a Git directory's own files in a clone.
`sum-projects` writes `sum-projects-made` holding the repository's real path, and deletes only when that file names the target's current real path, the registry entry has no path, and the live identity matches; otherwise it only offers to unregister.
A moved checkout or a copied directory then fails safe.

Then read every store of local-only state with a command configuration cannot hide, and accept remote evidence only from a remote that is not local:

- Git directory: allow only the entries a clone makes, hooks ending in `.sample`, an `info/exclude` with only comments, and the local configuration keys a clone writes.
  Check this first and stop on a finding, so later commands never run repository-local configuration such as filters or a file-system monitor.
- Working tree: explicit-flag status with `-c core.fsmonitor=false`, and every `git ls-files -v` line tagged `H ` (`S` is skip-worktree, a lowercase tag is assume-unchanged).
- Commits: `git rev-list --all --reflog --not <every advertised commit>` prints nothing, which also covers stale remote-tracking refs and stashes, and `git fsck --unreachable --no-progress` prints no `unreachable commit` line.
- Remotes: read fetch and push URLs with `git remote get-url --all` and `--push --all`, which expand `insteadOf`, and accept only `https://`, `ssh://`, or `host:path` addresses that do not point at the clone.

## Why This Matters

Each gap was a silent, unrecoverable loss: the deleted repository was either someone else's or held the only copy of the user's work.
A stop rule such as "stop on anything uncertain" cannot fire on state no step reads, so the enumeration itself is the safety property.

## When to Apply

- Any Sum procedure that removes a checkout, clone, or worktree, including future cleanup paths.
- Any record shared across checkouts, machines, or users that names a per-location object.

## Examples

The scratch demonstration for the repair used two fake Sum checkouts sharing one stand-in registry and a local bare remote.
The other checkout's hand-made clone, whose preflight passed, stopped at "made-here marker missing"; a copied clone stopped at "marker names another path"; a created repository with no remote and a clone whose origin changed stopped at the identity match.
The hidden-flag clone, where the old status command printed nothing, stopped on `S a` and `h b`; the reflog, dropped-stash, expired-reflog, hook and config, self-remote, `insteadOf`-to-self, and stale remote-tracking cases each stopped in the preflight.

## Related

- `skills/sum-projects/SKILL.md`, sections "Repositories under `projects/`", "Remove: unregister, or delete a clone", and "Removal preflight".
- `tests/test_instruction_package.py`, whose test `test_registered_projects_clone_create_and_remove_rules` compares those sections whole.
- [Bind validation and control to the same external identity](bind-check-and-control-to-the-same-external-identity.md): a locator meaningful only in one scope is not identity.
