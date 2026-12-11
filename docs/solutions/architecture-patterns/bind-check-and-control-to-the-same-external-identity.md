---
title: Bind validation and control to the same external identity
date: 2026-12-11
category: architecture-patterns
module: sum-host
problem_type: security_issue
component: service_layer
symptoms:
  - "A terminal control command could target a short address reused on another HC core"
  - "Launch readback was core-bound while send, keys, interrupt, and read used a bare CLI address"
root_cause: missing_validation
resolution_type: code_fix
severity: high
tags: [hc, terminal-control, identity-binding, check-then-act, security]
---

# Bind validation and control to the same external identity

## Problem

PR #441 bound launch and initial readback to the original HC core, but its first post-launch control path still sent text, keys, interrupts, and reads through the CLI with only a short terminal address.
A short address is meaningful only inside one core, so a service environment that resolves a different core, or a fresh core whose address allocation restarted, could reuse the same address for an unrelated terminal.

## Symptoms

- `writerStillHeld` proved only that the resolver receipt still belonged to the task.
- A matching idle terminal at the reused address could receive task text, a trust-confirmation key, or an interrupt.
- The initial launch binding did not protect later control operations once the host process environment changed.

## What Didn't Work

- Checking the resolver receipt did not identify the HC core, generated terminal name, or `sum_task` and `sum_attempt` labels.
- Verifying the core only during launch left a check-then-act gap for every later mutation.
- Running the CLI by bare address made the action depend on whichever core that CLI invocation resolved.

## Solution

The PR #441 repair performs a core-bound readback immediately before each post-launch mutation and before reporting a read.
Mutation requires the original core id and generation, terminal address and generated name, task and attempt labels, live state, unfinished state, and current host and account authority.
Read-only access uses the same durable core, address, name, and label binding, and a correctly bound finished terminal remains readable because isolated real HC 0.1.23 returned its preserved screen content after restart.
The control operation then invokes `terminal.send`, `terminal.keys`, `terminal.interrupt`, or `terminal.read` over the same verified HC connection rather than resolving the address again through the CLI.
Attach prevalidates that same live binding, bounds the readback, returns the verified generated terminal name as the selector, and returns only the canonical absolute socket used by the verified connection.
The TUI refuses to start `hc attach` unless that socket is present and absolute, exports it for the attach process, and clears inherited terminal scope.
That interactive handoff is best-effort rather than a verified transaction: HC 0.1.23 `hc attach` accepts only the terminal selector plus display options, so Sum cannot pass the expected core id, generation, or labels into the separate attach process.
Using the verified generated terminal name rather than the reusable short address narrows accidental collisions, and pinning the exact verified endpoint narrows endpoint selection, but neither can close the time-of-check/time-of-use gap inside the external interactive CLI.

The regression fixture uses two Unix-socket mock cores that reuse address `t3`.
It proves that a foreign core, wrong task or attempt label, wrong generated name, or finished terminal receives no mutation, while the matching original core succeeds.
A finished terminal on the correct core remains readable only when its durable identity matches.
Removing the verified control wrapper in a throwaway copy makes those tests fail, and the current tree passes them.

## Why This Works

The terminal address is only a local lookup key, not a durable identity.
The durable identity is the original core identity plus the generated terminal identity and labels recorded for the launch intent.
Performing the readback and control operation through the same verified connection keeps both halves addressed to that identity instead of to whatever a later CLI environment resolves.

## Prevention

- Never mutate or trust a mutable external object by a reusable short name after validating a different binding.
- Validate the object's durable identity immediately before the operation, and execute the operation through that same verified binding.
- When two backends can reuse the same identifier, regression coverage needs both backends live with that identifier and must prove that the wrong one receives no mutation.
- Extend the verified control wrapper when adding another HC control operation; do not add a bare-address CLI path beside it.
- Treat an external interactive handoff as best-effort unless the handoff API can carry and enforce the same durable identity contract, and document that boundary instead of calling it verified.

## Related Issues

- PR #441 round 2 finding R2-F1.
- `apps/sum/internal/host/hc_control.go` and `apps/sum/internal/host/hc_control_test.go`.
