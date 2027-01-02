---
title: Write executables a Go test will run under syscall.ForkLock
date: 2027-01-02
category: test-failures
module: apps/sum
problem_type: test_failure
component: testing_framework
symptoms:
  - "A Go test that writes a stub executable and then runs it fails once in hosted CI with `fork/exec .../hc: text file busy` and passes on rerun"
root_cause: race_condition
resolution_type: test_fix
severity: medium
tags: [go, linux, etxtbsy, fork, parallel-tests, fixtures]
---

# Write executables a Go test will run under syscall.ForkLock

## Problem

`TestApprovedSendFollowsStatusAndConfirmsOnlyDirectoryTrust` in `apps/sum/internal/host` failed once in hosted Verify with `work_test.go:468: send error: fork/exec /tmp/.../hc: text file busy`.
The test writes a stub `hc` with `os.WriteFile(..., 0o755)` and runs it at once, while other `t.Parallel` tests in the same process start `hc`, Python, and Git children.
The mechanism is the one in the Rust note for PR 484 (`parallel-test-forks-make-fresh-executables-text-file-busy.md`): a fork copies the write descriptor another goroutine still holds, the child keeps it until its own exec, and Linux refuses to exec a file that any process holds open for writing.
This note covers what is different in Go.

## What is different in Go

- `os.OpenFile` and `os.WriteFile` open with `O_CLOEXEC` and do not take `syscall.ForkLock`, because close-on-exec is atomic on Linux.
  Close-on-exec only closes the copy when the child execs, so it does not close the window.
- Every fork in `syscall` and `os/exec` holds `syscall.ForkLock` for writing across the clone (`acquireForkLock` in `syscall/forkpipe2.go`, called from `forkExec`).
  On Linux the clone uses `CLONE_VFORK`, so the lock is held until the child has exec'd; without it the lock is still held at the moment the child copies the descriptor table, which is the moment that matters.
- So, unlike Rust, Go can fix this inside the test process: hold `syscall.ForkLock.RLock()` from the open through the close.
  No child copies the descriptor table while the file is open, so no child can carry the write descriptor.
  No helper process, rename, or retry is needed.

## Solution

`apps/sum/internal/exectest.WriteFile` has the signature of `os.WriteFile` and does the write under `syscall.ForkLock.RLock()`.
Every test in the `apps/sum` module that writes a file it may execute calls it instead of `os.WriteFile`.
`TestTestsWriteExecutablesThroughWriteFile` parses every `_test.go` file in the module and fails when `os.WriteFile` or `os.OpenFile` is called with an executable permission bit, or with a mode that is not an integer literal.
`TestWrittenExecutablesRunWhileOtherGoroutinesFork` writes and runs 200 fixtures while four goroutines fork; it is Linux-only because macOS does not show the error.

## Limits

- The lock only covers forks made through Go's `syscall` package, which is every fork in these tests.
  A fork from cgo or from a library that calls `clone` directly would not take it.
- The guard cannot see an executable made by `os.Create` or a write with a non-executable mode followed by `os.Chmod`, because it cannot tell a file from a directory there; every current `os.Chmod` with executable bits in the module's tests is on a directory.
- The `tools/verify` and `tests/portable` modules also write and run stub executables, but none of those tests run in parallel or fork from another goroutine while a fixture is open, so they are not exposed.
  A module cannot import `apps/sum/internal`; give such a module its own copy of the helper and guard if it starts running those tests in parallel.

## Prevention

- In Go tests, write any file you will exec with `exectest.WriteFile`, not `os.WriteFile`.
- Production code that copies a file and then runs it in a process that forks from other goroutines has the same race; hold `syscall.ForkLock.RLock()` across the copy there too.
- Reproduce suspected `ETXTBSY` flakes on Linux, for example in a `golang` container, and stress the package binary with `-test.parallel` in a loop, recording failures before and after.
