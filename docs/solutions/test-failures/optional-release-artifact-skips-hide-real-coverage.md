---
title: Optional release-artifact skips can hide real integration coverage
date: 2026-12-11
last_updated: 2026-12-11
category: test-failures
module: sum-route
problem_type: test_failure
component: testing_framework
symptoms:
  - "Hosted verification passed while Go tests that needed the optional release resolver skipped"
  - "A feature map gave pass credit to tests whose optional Cargo or HC prerequisite was absent"
  - "Policy-free fixtures passed while the production-shaped governed reservation path was broken"
root_cause: missing_workflow_step
resolution_type: workflow_improvement
severity: high
tags: [cargo, conditional-tests, release-artifacts, integration-tests, verification-evidence]
---

# Optional release-artifact skips can hide real integration coverage

## Problem

PR #441 cited disposable real-resolver coverage, but hosted verification did not build `tools/route/target/release/sum-route` before running the Go application tests.
Tests that required that artifact skipped, so the passing aggregate did not exercise the evidence the documentation cited.
The fixtures also omitted the production-shaped `--policy` reservation path, which allowed the governed active-receipt defect to remain hidden.

## Symptoms

- The review found zero skips only after it built the release resolver manually in a scratch copy.
- Lost-reserve, lost-commit, policy-free recovery, late-refusal, shared-nonstart, and shared-namespace tests skipped when the release artifact was absent.
- A governed reservation committed successfully and then failed current-policy qualification because no real-resolver test had reserved with `--policy`.

## What Didn't Work

- Running the Cargo unit tests alone did not help the Go tests because those tests locate the release artifact, not Cargo's debug test binary.
- Recording the tests as automated evidence without recording whether their conditional lane executed made a skip look equivalent to a pass.
- Exercising only policy-free reservations did not prove the governed path because the governed receipt carries policy source, policy digest, template revision, and cap constraints.

## Solution

Build the release resolver before `mise run app:check` whenever Cargo is available in `mise-tasks/test` and `mise-tasks/verify`.
Those evidence builds ignore an inherited `CARGO_TARGET_DIR` and fail when the checkout-local release artifacts are absent, because the Go tests consume those exact paths rather than a redirected Cargo target.
Force the application evidence lane uncached with `go test -count=1` so removal of an external artifact or HC prerequisite cannot inherit a cached pass.
Keep the Cargo-free behavior conditional so ordinary native use still does not require Rust.
Record each conditional lane for `sum-verify`, and mark the affected feature-map rows with the exact verifier-recognized driver `automated when <command> is available:`.
Move tests that require an optional artifact or binary out of plain `automated` rows unless the canonical task records that prerequisite as executed.
Add real-resolver fixtures that reserve with `--policy`, commit through the governed path, reopen after lost replies, and prove that policy or capacity drift fails closed.

The packaging contract now also checks the aggregate ordering:

```python
self.assertIn(conditional, body, script)
self.assertLess(body.index("env -u CARGO_TARGET_DIR mise run route:build"), body.index("mise run app:check"), script)
```

The same contract now checks that the HC smoke row uses the exact `hc` conditional driver and that Cargo-dependent socket coverage is absent from plain automated rows.

## Why This Works

The release artifact exists before the Go application tests decide whether to run or skip.
The conditional-lane record lets the verification report distinguish an executed lane from an unrun one instead of treating both as green.
Governed fixtures reproduce the production-shaped input that creates the constraints being tested.

## Prevention

- When integration tests depend on an optional artifact or prerequisite binary, build or expose that prerequisite before the tests in every aggregate that claims their coverage.
- Do not let user build redirection or test-result caching turn a current skip into recorded pass evidence; pin the consumed artifact path or force the evidence run uncached.
- Treat a skip caused by a missing conditional prerequisite as an evidence gap, not as a pass.
- Use the exact conditional-driver syntax the verifier parses, and record `executed` or `skipped` in every canonical task that claims the lane.
- Include the production-shaped policy, identity, and authority inputs in at least one end-to-end fixture rather than testing only the simplest successful variant.
- Keep the static ordering assertion in `tests/test_instruction_package.py` when changing `mise-tasks/test` or `mise-tasks/verify`.

## Related Issues

- PR #441 repair round 1 findings F1 and F5, and round 2 finding R2-F2.
