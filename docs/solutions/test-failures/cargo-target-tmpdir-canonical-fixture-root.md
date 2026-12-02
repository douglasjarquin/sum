---
title: Canonicalize test fixture roots before comparing canonical paths
date: 2026-12-02
category: test-failures
module: sum-route
problem_type: test_failure
component: testing_framework
symptoms:
  - "Selection tests pass with the default Cargo target directory but fail when CARGO_TARGET_DIR is under a symlinked path"
root_cause: test_isolation
resolution_type: test_fix
severity: medium
tags: [cargo, fixtures, canonical-paths, symlink-tests]
---

# Canonicalize test fixture roots before comparing canonical paths

## Problem

`tools/route/tests/selection.rs` builds a temporary fixture root under `CARGO_TARGET_TMPDIR` and compares paths beneath that root with canonical executable paths reported by template inspection.
When the target directory spelling contains a symlinked parent, the fixture root and the canonical inspection result differ even though they name the same directory.
On macOS, setting `CARGO_TARGET_DIR` beneath `/tmp` reproduces this because `/tmp` is a symlink to `/private/tmp`.

## Symptoms

- The routing selection tests pass with the default Cargo target directory.
- `CARGO_TARGET_DIR=/tmp/sum397-symlink-target cargo test --manifest-path tools/route/Cargo.toml --locked` failed 17 selection tests before the fixture fix.
- Typical failures reported `executable-changed` or no eligible route because the test-approved executable path did not match the canonical inspected path.

## What Didn't Work

- Treating the mismatched inspection result as a product bug would weaken the routing contract, because canonical executable identity is what the approval binds to.
- Changing every assertion to normalize both sides would duplicate the same correction across the fixture's callers and leave new callers able to repeat the mismatch.

## Solution

Canonicalize the fixture root once in `Lab::new()` after creating the fixture directories:

```rust
fs::create_dir_all(root.join("templates")).unwrap();
fs::create_dir_all(root.join("bin")).unwrap();
let root = fs::canonicalize(&root).unwrap();
let lab = Lab { root };
```

The same alternate-target command then passed all 56 selection tests.

## Why This Works

The fixture root is the base used to create helper programs and to derive approved executable paths.
Canonicalizing it once makes the fixture's expected paths use the same canonical spelling as template inspection.
Tests that intentionally create or retarget symlinks beneath the fixture root still exercise symlink behavior because canonicalizing the root does not resolve symlinks created later inside it.

## Prevention

- Canonicalize a temporary fixture root before using it in comparisons with canonical filesystem results.
- When a test suite intentionally covers symlink identity or retargeting, canonicalize only the fixture base and preserve the symlinks being tested beneath it.
- Keep a targeted run with `CARGO_TARGET_DIR` under a symlinked path when changing fixture path handling.

## Related Issues

- issue #397 repair round 15.
