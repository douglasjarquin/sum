---
title: Write test executables in a child process so parallel forks cannot make them "Text file busy"
date: 2027-01-02
category: test-failures
module: sum-route
problem_type: test_failure
component: testing_framework
symptoms:
  - "A route-helper test that writes an executable fixture and then runs it fails once in hosted CI with `Os { code: 26, kind: ExecutableFileBusy, message: \"Text file busy\" }` and passes on rerun"
  - "The panic points at the `Command::new(...)` that runs a file the same test just wrote"
root_cause: race_condition
resolution_type: test_fix
severity: medium
tags: [rust, linux, etxtbsy, fork, parallel-tests, fixtures]
---

# Write test executables in a child process so parallel forks cannot make them "Text file busy"

## Problem

The `tools/route` integration tests write executable fixtures (copies of the real `sum-route` binary and small `#!/bin/sh` stubs) and then run them, either directly or through `discover.py` and `sum-route`.
Cargo runs the tests of one binary on parallel threads of one process, and many of those tests spawn processes.
Linux refuses to exec a file while any process holds it open for writing, and a fork inherits every open descriptor of the forking process until its own exec closes them.
So when one thread forks while another thread has a fixture open for writing, the half-started child keeps that write descriptor alive after the writing thread has closed its own.
If the writing thread execs the fixture in that window, the exec fails with `ETXTBSY`.
`O_CLOEXEC` does not close the gap, because the descriptor is only closed when the child reaches its exec.

## Symptoms

- `helpers_input_uses_the_helper_input_depth_boundary_for_unrelated_roles` failed in hosted Verify at `tests/discovery.rs:4389:75`, the direct run of the artifact that `install_real_binary` had just copied, with `Os { code: 26, kind: ExecutableFileBusy, message: "Text file busy" }`.
- 50 Linux runs of the `discovery` test binary at `--test-threads 64` before the fix had 5 runs with the same error, spread over 4 different tests.
- The same error raised inside `discover.py` or `sum-route` instead of the test thread shows up as a failed invocation, not as a panic that names `ETXTBSY`.
- macOS never shows the error, because it does not refuse to exec a file that is open for writing.

## What Didn't Work

- Writing to a temporary name, closing it, and renaming it into place does not fix `ETXTBSY` on its own: the inherited descriptor refers to the same inode, which the rename only gives a new name.
- Retrying the spawn on `ETXTBSY` would only cover spawns made by the test thread, not the ones made inside `discover.py` or `sum-route`.
- A lock around writes would have to be taken by every spawn in the test binary too, including spawns inside the code under test, so one missed call site would bring the race back.

## Solution

`tools/route/tests/common/executable.rs` provides `write_executable(path, contents)`, and every executable fixture in the crate's integration tests goes through it:

```rust
let mut writer = Command::new("tee")
    .arg(&partial)
    .stdin(Stdio::piped())
    .stdout(Stdio::null())
    .spawn()
    .unwrap();
writer.stdin.take().unwrap().write_all(contents.as_ref()).unwrap();
assert!(writer.wait().unwrap().success());
fs::set_permissions(&partial, fs::Permissions::from_mode(0o755)).unwrap();
fs::rename(&partial, path).unwrap();
```

A short-lived `tee` child opens the only writable descriptor, so the multithreaded test process never holds one for a file it will exec.
The file is written beside `path` and renamed over it, so each write makes a new inode.
That keeps reinstalling an executable that already ran working: Linux refuses to open a running executable for writing, and macOS kills a process started from a signed binary that was rewritten in place.
`fixture_root.rs` adds a guard that fails when a test file outside `tests/common/` sets mode `0o755` itself, and a Linux-only test that writes and runs 200 fixtures while four threads spawn processes.
With the old in-process write swapped into that helper, the test failed in 20 of 20 Linux runs; with `write_executable` it passed 20 of 20.

## Why This Works

`ETXTBSY` depends on write descriptors for the inode existing in any process, not only in the one running the exec.
The only descriptors a forking test thread can pass on are the ones its own process holds.
Once the write happens in a separate single-threaded child that exits before the exec, no process has the fixture open for writing when it runs.

## Prevention

- In a multithreaded Rust test binary, write any file you will exec in a child process, not in the test process: `write_executable` in `tools/route/tests/common/executable.rs`.
- Do not copy a binary you will exec with `fs::copy`, which opens the destination for writing in the test process.
- Reproduce suspected `ETXTBSY` flakes on Linux: macOS cannot show them.
- Stress a suspected flake by running the test binary in a loop at a high `--test-threads`, and record how often it fails before and after the change.

## Related Issues

- Issue #473 (`selected_codex_receipts_require_no_daemon_and_complete_launch_identity` reads a null launch harness) involves a test that reinstalls the real binary in place after it has run; it may share this cause, but that is not proven.
