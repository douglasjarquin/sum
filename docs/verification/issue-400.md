# Worker recovery routing evidence

## Scope and baseline

Issue [#400](https://github.com/douglasjarquin/sum/issues/400) adds bounded deterministic recovery for failed or exhausted helper launches onto an eligible HC template.
The merge base is `a5a1926323f393938293f6d67d15c2456d5c1c7f`; the final candidate identity is recorded in the implementation report.
The change extends the existing Work, Resume, factory-operations, routing, and admission owners.
It does not add a second lifecycle engine, receipt protocol, task database, provider credential reader, quota daemon, or automatic lead replacement.

## Deterministic automated evidence

When Cargo is available, `cargo test --manifest-path tools/route/Cargo.toml --locked` executes `tools/route/tests/recovery.rs` together with the existing routing suites.
The recovery regressions use the public `sum-route recover` executable with synthetic installed HC templates, real routing-policy inspection, disposable input files, and private admission directories unless a test is explicitly described otherwise.
They are not live native/provider qualification.

The public recovery CLI coverage includes these facts:

- `recover_uses_real_inspected_selector_and_reselects_after_failure` excludes the failed first preference inside the inspected selector, selects the second approved template, and embeds a non-null launch decision with policy revision, launch digest, executable facts, candidate reasons, and allowance/spend shape.
- `recover_fail_closed_when_replacement_template_or_authorization_changed` proves that an operative-body change makes the replacement ineligible through `launch-changed`.
- `cli_prints_structured_json_and_precise_exit_codes` proves that an invocation without inspected selector authority exits 2 rather than selecting a self-attested flattened route.
- `public_recovery_rejects_post_launch_classification_counterexamples` covers settled failure with missing evidence and false receipt, quota refusal with contradictory started/first-message state, and quota refusal with an omitted receipt.
- `public_recovery_fails_closed_on_history_and_checkpoint_counterexamples` covers unresolved downgrade, assignment template mutation, and whitespace-only checkpoint references.
- `public_recovery_requires_matching_role_and_never_retries_rejected_fixed_named_pin` covers exact role binding and rejected fixed named-helper blocking.
- `public_recovery_respects_json_pin_and_runs_explicit_fallback_through_policy` covers JSON-only pins and fallback `launch-changed` filtering through the real policy pipeline.
- `repeated_assignment_observations_fold_into_one_retry_budget_entry` proves repeated evidence for one assignment cannot consume the finite retry budget twice.
- `dispatchable_quota_label_contradicted_by_native_receipt_requires_reconciliation` proves a quota label cannot override contradictory native delivery evidence.
- `recovery_input_requires_attempts_rejects_fifo_and_oversize` proves required schema arrays, nonblocking regular-file validation, and the documented 1 MiB input cap.

Existing `tools/route/tests/admission.rs` independently proves reservation persistence, revision-checked commit, explicit reconcile, atomic expected-state release, canonical checkout collision exclusion, and restart-shaped rereading.
The release command now also accepts assignment, role, template, and task identity assertions under the same admission lock.
Recovery lookup of `--coordination-dir` is read-only and never initializes a missing store.

Some legacy pure-evaluator contract tests remain in `tools/route/tests/recovery.rs` while the public command never dispatches from flattened route attestations.
They test internal conservation rules only and are not evidence that the public CLI accepts self-attested routes.
One older admission composition test is temporarily marked ignored pending conversion to the inspected CLI path; no passing live or public recovery claim rests on it.

## CLI contract evidence

A representative synthetic inspected input with `first` definitively failing before launch produces `action: "select"`, `selected_template: "second"`, a complete embedded `launch_decision`, and `route-rejected-in-attempt-chain` on the failed candidate.
Authority account comparisons use redacted supported account identity rather than the binding-status word.
A selection with a boundary violation is filtered before ranking rather than reported after authorization.
This is deterministic policy evidence only; it does not prove a native provider refused quota or that a real worker launched.

## Native and provider evidence

No live provider quota exhaustion was induced and no subscription quota was deliberately burned.
No authenticated Codex, Grok, Devin, or Claude worker fallback was launched in this implementation conversation.
All quota-refusal, partial-work, crash/restart, first-message-uncertainty, checkpoint, and receipt scenarios exercised by the Rust tests are simulated structured outcomes or local admission fixtures.
They prove deterministic policy and local admission composition only.

The following acceptance rows remain unrun live scenarios:

- Real unpinned native build, repair, and review assignments recovering through `hc run --bg` with parentage and `first_message.sent` evidence.
- Real or operator-injected native pre-launch refusal followed by a replacement launch.
- Real lost launch response or uncertain first-message delivery reconciled through HC before any second launch.
- Real worker file changes before quota refusal handed off through a compact checkpoint or durable task note with no duplicate writer and no repeated external action.
- Real provider-shared-pool exhaustion, backoff expiry, all-routes-unavailable behavior, and paid-route restriction behavior.
- Real crash/restart around reservation, launch, checkpoint, and receipt.
- Harness-specific support claims for Codex, Grok, Devin, or Claude live launch/status/permission behavior.
- End-to-end independent review of a replacement candidate and user merge/adoption behavior in an authenticated native conversation.

Those rows must record exact native addresses, parentage, harness versions, redacted evidence, timestamps, checkout identity, admission transitions, checkpoint/report paths, and limitations before live support is claimed.
Unavailable native evidence must remain explicitly unrun or unavailable rather than inferred from fixtures.

## Boundary notes

Recovery input outcomes are evidence classifications supplied by the owning workflow.
The helper does not parse arbitrary terminal prose into provider events.
Remainder unavailability remains `unavailable-meter` and is not native exhaustion or authentication truth.
The ordinary worker fallback contract does not qualify scheduled factory behavior owned by issue `#378`.
Issue `#399` owns the parallel permission-reuse contract; this candidate keeps recovery modular and carries explicit permission-boundary metadata so the merge can reconcile those interfaces without hiding authority changes.

Live native/provider recovery rows remain unrun in this repair and are not claimed as qualified.
