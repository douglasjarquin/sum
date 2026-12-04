---
name: sum-update
description: Fast-forward a clean Sum instruction checkout between sessions and refresh only optional sum-judge and sum-route binaries that are already installed or explicitly requested. Ordinary native Sum needs no Rust or Cargo.
---

# Update

Use this procedure between sessions to fast-forward a Sum instruction checkout and refresh optional helpers that are already installed or explicitly requested.
Ordinary native Sum needs no build, setup, initialization, service, Rust, Cargo, Jev, or `TYPESAFE_API_KEY`.
This procedure leaves a serving legacy installation, its accounts, Herdr core, and running sessions alone.
Read [Independent adoption and updates](../../docs/update.md) and the [legacy boundary](../../docs/legacy.md) before changing a checkout.

## Guard the checkout

When `hc` is on `PATH`, run `hc ls --json`.
That listing is the live set, without `--all`.
Canonicalize this checkout's path, and each listed terminal `cwd`, before comparing them.
A listed terminal is active when its `cwd` is this checkout or a subdirectory inside it.
Stop when any listed terminal is active.
Stop when an active helper brief is known to reference this checkout's absolute paths.
Finish or settle that helper before changing the instructions it is using.
If `hc ls --json` fails, stop and report that failure.
When `hc` is absent, there is no live helper listing to inspect, and the Git checks below still apply.

Inspect `git status`, the current branch, and its upstream.
Record the current commit SHA.
Stop when the worktree is dirty, the current branch has unfinished work, or the branch has no upstream that can fast-forward.
Preserve local work and unfinished branches.
Do not force-reset, discard uncommitted work, or switch away from active work.
Leave preserved legacy checkouts, running services, accounts, and Herdr core untouched.

## Fast-forward the instructions

On the clean tracking branch, run `git pull --ff-only`.
If the pull is not a fast-forward, or the tree is dirty, stop and report the Git error.
Do not merge, rebase, or reset to make the update succeed.
A successful fast-forward stands even when a later helper refresh cannot run.

## Refresh opted-in helpers

The optional helpers are `sum-judge` and `sum-route`.
A helper is opted in when `command -v` finds it on `PATH`, or when the user explicitly asked to install that helper in this update request.
If neither helper is opted in, do no Cargo or Rust work.
Report that ordinary native Sum needs no helper build.

For each opted-in helper, rebuild and reinstall only that helper.
`SUM_BIN_DIR` is the directory that receives the binary.
Use the directory that already holds the installed binary, or the directory the user named for this update.
When `SUM_BIN_DIR` is unset, the install task uses `$HOME/.local/bin`.
A custom `SUM_BIN_DIR` must be an absolute path.
A custom `CARGO_TARGET_DIR` must be an absolute path.
A relative value exits before Cargo runs and creates no directories.

- `sum-judge`: `SUM_BIN_DIR=<directory> mise run judge:install`
- `sum-route`: `SUM_BIN_DIR=<directory> mise run route:install`

`mise run judge:build` and `mise run route:build` build a locked release inside the checkout and do not install it.
See [Bounded judgments](../../docs/judgments.md) and [Template routing](../../docs/routing.md) for what each helper does.
The install tasks run `cargo build --release --locked` and copy the release binary into the destination.
If Cargo is missing, the task exits 127 and names that missing prerequisite.
The instruction checkout stays at the fast-forwarded commit.
Report the missing tool and leave the helper unrestored.
Do not claim the helper is current.

## Verify and report

Confirm these skill discovery links resolve to `skills/sum-update`:

- `.agents/skills/sum-update`
- `.claude/skills/sum-update`

Confirm `git status` is clean after the fast-forward.
Report the commit SHA before the pull, the commit SHA after the pull, and whether the checkout moved.
Report each optional helper as refreshed, skipped because it was absent, or blocked on a missing prerequisite.
Name any follow-up the user still has to take.
Merging a pull request does not authorize this update.
