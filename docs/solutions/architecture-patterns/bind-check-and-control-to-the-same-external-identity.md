---
title: Bind validation and control to the same external identity
date: 2026-12-11
last_updated: 2026-12-14
category: architecture-patterns
module: sum-host
problem_type: security_issue
component: service_layer
symptoms:
  - "A terminal control command could target a short address reused on another HC core even after core-bound launch readback"
  - "A hung HC terminal.get evidence read could hold the admission scope lock or wedge recovery"
  - "A post-start rejection, cancellation, verification failure, or recovery persistence failure could leave the started terminal running"
  - "A destructive terminal.kill could be accepted without proof of finished identity or current ownership, or a writer-ownership reload failure could be silently ignored"
  - "A terminal read without positive completeness evidence could be mistaken for an idle screen"
root_cause: missing_validation
resolution_type: code_fix
severity: high
tags: [hc, terminal-control, identity-binding, check-then-act, security, containment, timeouts, concurrency, ownership, read-completeness]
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
- Bounding only the explicit control operations left admission, publication, launch recovery, and authority-qualification evidence reads able to wait indefinitely.
- Containing only the first post-readback mismatch left later revocation, reservation-loss, reconciliation, and publication branches able to record failure while the untrusted process continued.
- Applying post-start command verification containment only when the selection named a template left fixed commands fail-open even though the same bind operation verifies their helper argv, digest, and current permission facts.
- Continuing with the pre-lock launch intent when the writer-ownership reload failed hid the uncertainty and made that defense ineffective exactly when its evidence was unavailable.
- Treating any successful `terminal.kill` RPC as proof of containment ignored the terminal record HC returned when bounded escalation could time out.
- Revalidating only the terminal's durable identity before containment could not distinguish an abandoned losing worker from the same terminal after another publisher claimed it as the writer.
- Reusing the caller or shutdown context for containment allowed cancellation to abandon an already started process.
- Decoding already plain screen text as JSON in downstream consumers could turn harmless literal output into an unintended dialog decision.
- Treating the mere presence of decoded terminal text as sufficient discarded HC's completeness signal, so an inexact restored screen could be mistaken for a complete idle or trust prompt screen.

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

Issue #432 round 3 extended the same boundary from mutation routing to the whole check-act-cleanup transaction.
Every HC evidence readback and authority qualification now receives a server-side bounded context, including admission evidence taken under the scope mutex, reconciliation, publication, and launch recovery.
The verified connection stays alive until its terminal operation finishes because cancelling the bounded context closes that connection.
Regression coverage proves that a hanging `terminal.get` times out promptly without keeping `scopeMu` locked and does not wedge publication recovery.
Host-level reads decode the HC read envelope before exposing screen text, while malformed or textless responses fail closed.

Post-start rejection now attempts verified containment across initial validation, reservation or custody loss, active-hold loss, reconciliation, and publication failure paths.
Containment re-reads the terminal through the original core binding and kills it only after the address, generated name, task label, attempt label, live state, and unfinished state all match the launch intent.
A wrong label, wrong generated name, foreign core, missing address, or unreadable identity is a deliberate no-kill boundary because killing there could hit an unrelated terminal, and that boundary is surfaced as unavailable containment rather than mistaken for clean containment.
A matching finished terminal is a proven safe no-op.
A failed kill is surfaced separately from the original refusal instead of being hidden by it.
Regression coverage proves containment for command mismatch, grant or account loss, reservation loss, custody loss, reconciliation mismatch, and publication rejection, including one isolated real-HC containment smoke test.

Issue #432 round 4 completed that containment contract.
`terminal.kill` is no longer accepted merely because the RPC succeeds.
Its returned terminal record is decoded, bound to the same original core, address, generated name, task label, and attempt identity, and must report `state == "finished"`.
A malformed result, a mismatched terminal, or a successful result that remains live is surfaced as verified containment failure.
Inspection failures in pending publication and both started-live recovery paths, `RecordLaunch` abandonment, immediate post-record cancellation, and matched-live commit failure now use the same containment path.
Containment receives a cancellation-independent bounded context, so host shutdown can cancel admission evidence without making the already started worker impossible to clean up.
Round-4 regression coverage includes record commit failure, post-record cancellation, host-close cancellation, inspection errors across publication and recovery, a live `terminal.kill` result, kill failure, and wrong-name or wrong-label no-kill boundaries.

Issue #432 round 5 made publication ownership part of the containment decision, round 6 narrowed that decision to the branches where it is valid, round 7 completed the locked ownership reload, and round 8 made initial-launch reload failure explicit.
Post-record validation, publication, and started-worker containment are serialized per launch intent across initial launch, matched-live recovery, and pending publication, so overlapping host clients cannot interleave competing publish and cleanup steps.
Each locked publication path reloads the current intent row and writer ownership row before acting on a pre-lock snapshot.
Exact winner proof requires the same intent, started state and outcome, a claimed writer row, a non-empty attempted address, a non-empty intent-row address, and a non-empty writer-row address, with all three addresses identical.
When ownership meets that exact proof, the already-published path returns without `RecordLaunch` or `terminal.kill`, and a publication-conflict path returns the original non-destructive error.
Publication-conflict ownership checks apply to direct `PublishWriter` failures and unresolved `RecordLaunch` conflicts; inspection, readback, authority, grant, custody, reservation, and post-publication validation failures remain validation containment and still enter verified containment for the bound worker.
A failed ownership lookup in any locked publication path, including the initial launch path, or inconsistent claimed ownership, including empty or divergent intent-row and writer-row addresses, is explicit containment uncertainty and is not treated as permission either to skip silently or to kill a possible winner.
An empty containment address or empty generated intent name is also explicit unavailable containment rather than a clean no-op.
Regression coverage overlaps launch with reconcile, runs eight concurrent reconcile publishers against the same intent, and coordinates two matched-live reconcilers so the loser enters the publication lock only after the winner is published.
Those races prove zero kill calls for confirmed publication winners.
Boundary coverage proves that divergent intent-row and writer-row addresses and missing containment identity report uncertainty without a kill.
It also publishes a writer first, then revokes its grant or corrupts its readback evidence and proves that reconciliation performs exactly one verified kill.

Issue #432 round 8 removed the remaining fixed-command exemption after process start.
Every post-start `bindPrivateCommand` failure now enters verified containment before reservation claim or publication, whether the verified command came from a named template or a fixed helpers argv.
The regression proves that two pre-start fixed-command verification calls can succeed, a changed permission posture on the post-start verification call after `terminal.run` still rejects the worker, exactly one verified `terminal.kill` occurs, and no writer is published.
The initial launch path now mirrors matched-live and pending publication when the locked writer-ownership reload itself fails: it returns explicit writer-ownership uncertainty before any publication decision and performs zero kills because ownership is uncertain.
The record-commit containment regression therefore uses a held external SQLite write lock after the ownership reload, so it measures a later record-write failure rather than confusing that failure with ownership-reload uncertainty.
The launch/reconcile overlap regression now requires the reconciler to reach the per-intent publication lock before the launch path is released, so the race proof cannot pass merely because the goroutine was never scheduled into the overlap.

Round 7 also closed the downstream launch-validation gap for verified hyphen-leading template names.
A verified template-shaped argv is classified before the generic fixed-argv hyphen rejection, but only when the verified harness matches, verified command evidence is present, and the argv names the selected template in the bounded template shape.
Unverified hyphen-leading fixed argv remains refused.
The CLI command construction keeps an explicit end-of-options marker before positional argv, and the verified socket launch passes the same argv array directly to `terminal.run`.

Round 6 also made pre-kill state certainty explicit.
A proven finished terminal with matching durable identity remains a clean no-op, and a live matching terminal is killed and verified finished.
A missing, empty, or unrecognized state with matching durable identity is an explicit containment failure, not clean containment and not an identity-mismatch unavailability, so regression coverage proves zero kill calls while the original validation error and `verified containment failed` both remain visible.

Screen text now crosses one decoding boundary only.
`realLauncher.Read` decodes the HC terminal.read envelope into plain terminal text.
Directory-trust and settled-output polling consume that plain text literally and never decode it again, so a literal JSON-shaped terminal line cannot synthesize a hidden trust prompt.
Protocol v2 read-worker responses carry an explicit screen field even when the screen is empty, and `protocol.Call` refuses a successful read-worker response whose screen field is absent.
Issue #432 round 5 added a second read boundary rule: terminal text is usable only when the HC response carries positive completeness evidence.
A missing `complete` field or `complete: false` fails closed, with HC's `why` detail preserved in the error when present, before read-worker output, first-send readiness, or directory-trust key injection can consume partial text.
Regression coverage exercises missing and false completeness in the envelope decoder, CLI and verified-socket read paths, screen polling, directory-trust confirmation, and first send.

## Why This Works

The terminal address is only a local lookup key, not a durable identity.
The durable identity is the original core identity plus the generated terminal identity and labels recorded for the launch intent.
Performing the readback and control operation through the same verified connection keeps both halves addressed to that identity instead of to whatever a later CLI environment resolves.

## Prevention

- Never mutate or trust a mutable external object by a reusable short name after validating a different binding.
- Validate the object's durable identity immediately before the operation, and execute the operation through that same verified binding.
- When two backends can reuse the same identifier, regression coverage needs both backends live with that identifier and must prove that the wrong one receives no mutation.
- Extend the verified control wrapper when adding another HC control operation; do not add a bare-address CLI path beside it.
- Build command-line invocations with every option before an explicit end-of-options marker when a positional value may legitimately begin with a hyphen, and classify a verified template-shaped argv before applying generic fixed-argv option rejection.
- Apply the security invariant to exceptional and recovery branches as well as the happy path; a branch audit is part of the fix, not follow-up polish.
- Apply post-start verification failure handling identically to every command form the verifier covers; a fixed-command exemption is a fail-open branch, not a harmless specialization.
- When a locked ownership reload cannot be read, return visible uncertainty and do not silently act on the pre-lock snapshot; uncertain ownership is neither permission to publish nor proof that a kill is safe.
- A race regression must observe the contending participant inside the lock or critical section before releasing the first participant; wall-clock overlap alone is not proof of contention.
- Bound server-side waits on external evidence even when the caller usually supplies cancellation, especially while a mutex or recovery lifecycle depends on them.
- Keep the verified connection alive through the operation when context cancellation is also the connection-close mechanism.
- Cleanup after a rejected start must revalidate durable identity immediately before killing; when identity cannot be proven, fail closed, do not kill, and report containment as unavailable rather than clean.
- Durable identity proves which external object is present, not whether that object has since been adopted; ownership may skip destructive cleanup only inside the serialized publication boundary and only after exact current evidence proves the same intent and address own the claimed writer.
- Require the intent-row address and writer-row address to be non-empty and identical before treating ownership as a proven winner; divergent or missing address evidence is uncertainty, never winner proof.
- Treat uncertain ownership as uncertainty rather than as proof either that cleanup is unnecessary or that killing is safe.
- When terminal state evidence is missing or outside the recognized live/finished vocabulary, preserve the original failure and surface containment failure without killing; do not confuse that case with either a proven-finished no-op or an identity mismatch.
- Treat a destructive or mutating control operation as unproven until its returned object or independent readback proves the required final state, not merely until the RPC transport succeeds.
- Run cleanup for an externally started process with a bounded context independent of caller or shutdown cancellation; cancellation may explain the original failure, but it must not erase the cleanup obligation.
- Decode a transport envelope exactly once at its boundary and pass the decoded value as plain data; downstream policy consumers must not reinterpret it as the same envelope.
- When an external read API distinguishes complete from incomplete results, require positive completeness evidence before using the value for automation decisions; absent metadata is incomplete evidence and must fail closed.
- When an empty string is meaningful protocol state, represent presence explicitly on the wire and fail closed when a successful response omits it.
- Treat an external interactive handoff as best-effort unless the handoff API can carry and enforce the same durable identity contract, and document that boundary instead of calling it verified.

## Related Issues

- PR #441 round 2 finding R2-F1.
- Issue #432 round 3 findings P1-1, P1-2, and P2-1.
- Issue #432 round 4 findings R4-P1-1 through R4-P1-4, R4-P2-1, and R4-P2-2.
- Issue #432 round 5 findings R5-P1-1 and R5-P2-1.
- Issue #432 round 6 findings R6-P1-1, R6-P2-1, and R6-P3-1.
- Issue #432 round 8 findings R8-P1-1, R8-P3-2, and R8-P3-3.
- `apps/sum/internal/host/hc_control.go`, `apps/sum/internal/host/hc_verified.go`, `apps/sum/internal/host/work.go`, `apps/sum/internal/host/selection.go`, and `apps/sum/internal/host/hc_control_test.go`.
