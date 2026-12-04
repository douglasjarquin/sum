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
- `recovery_release_decision_composes_with_explicit_admission_release_and_single_writer` composes inspected recovery, read-only store verification, identity-asserted locked release, duplicate-checkout rejection, and replacement admission.
- `public_recovery_account_allowlist_requires_verified_fresh_binding` covers verified-fresh acceptance plus unknown, historical, and stale account evidence failing closed.
- `public_recovery_carries_valid_partial_handoff_across_intervening_prelaunch_failure` and `public_recovery_partial_work_erasure_requires_reconciliation_and_blank_checkpoint_is_null` cover partial-work handoff preservation, erasure reconciliation, exact assignment pointers, and blank checkpoint suppression.
- `public_recovery_fallback_none_does_not_wait_on_prohibited_cooldown_candidates` covers policy-prohibited fallback candidates excluded from wait.
- `public_recovery_fixed_named_pin_respects_shared_pool_cooldown` covers allowance-aware cooldown enforcement for a fixed named pin.
- `public_recovery_without_coordination_store_never_allows_reserved_release`, `released_claim_without_coordination_store_is_reconciliation_with_assignment_ids`, `active_reservation_claimed_released_requires_store_and_verified_release_proceeds`, and `reserved_release_requires_complete_identity_assertions` cover store-verified release recommendations, active reservations misclaimed as released, verified released reservations proceeding, JSON-only release claims, assignment pointers, and required release identity.
- `recovery_sorts_same_assignment_observations_before_reconciled_folding` covers timestamp-ordered same-assignment folding and reverse-input determinism.
- `unknown_worktree_and_receipt_shaped_extensions_never_resolve_silently` covers cross-assignment unknown worktree reconciliation and the opacity of receipt-shaped unknown extension keys.
- `fixed_recovery_argv_rejection_never_retries_argv_and_never_rejects_named_argv` and `rejected_argv_only_uses_only_explicit_authorized_fallbacks` cover rejected argv-only fixed pins, explicit authorized fallback selection, helper-pin provenance, and a real named template called `argv` distinct from the argv-only fixed label.
- `fixed_product_pool_cooldown_and_mixed_untimed_exhaustion_block_or_wait_correctly` covers demonstrated product-pool timed waits, untimed blocking, and mixed timed/untimed exhaustion remaining blocked on fixed recovery pins.
- `fixed_wait_uses_only_applicable_pools_and_permanent_blockers_block` covers fixed-pin wait isolation from unrelated pools and permanent helper-argv mismatches blocking rather than waiting.
- `finding1_public_cli_regressions_cover_unknown_delivery_writer_and_ids` covers unknown worktrees, started-but-undelivered trust attempts, missing quota receipts, and non-empty affected assignment pointers.
- `contradictory_prelaunch_evidence_cannot_be_folded_away` covers standalone, forward-folded, and reverse-folded contradictory pre-launch evidence all requiring reconciliation for the exact assignment.
- `earlier_reserved_checkout_remains_in_recovery_gate` covers an earlier still-reserved checkout remaining in the recovery gate after a newer independent pre-launch failure.
- `opaque_extensions_do_not_change_duplicate_observation_equality` covers additive unknown attempt and nested receipt extensions preserving the same reconciliation decision.
- `opaque_extensions_never_change_equal_time_partial_handoff_tie_breaks` and `opaque_extensions_never_change_equal_time_clean_partial_reconciliation` cover equal-time partial-work handoff selection and clean/partial reconciliation invariance across opaque attempt and launch-receipt extensions in both input orders.
- `fixed_recovery_collects_live_allowance_for_fixed_context` covers nonzero bounded live collection for a fixed recovery launch context, while `fixed_recovery_rejects_foreign_allowance_provider_mapping` covers provider-mapping validation.
- `rejected_argv_only_explicit_fallback_does_not_require_helper_file` covers argv-only rejection recovering only through explicit authorized fallback without requiring the rejected helper file.
- `fixed_recovery_pin_unknown_or_partial_freshness_never_preserves_account_boundary` covers complete and partial unknown-freshness evidence failing closed for fixed replacement account boundaries.
- `ordinary_pin_never_reads_lower_precedence_helpers` covers missing, malformed, and same-name mismatched helper files having no effect on ordinary explicit selection.
- `recovery_reuses_exact_devin_task_grant_with_launch_bound_account_evidence`, `recovery_applies_exact_grant_scope_and_technical_boundaries`, and `recovery_reuses_observed_inherited_codex_permission_grant` in `tools/route/tests/permission_reuse.rs` cover exact task-grant reuse through the recovery command for automatic, named-fixed, and explicit-pin selection, task-id inheritance from recovery input, automatic negative operation and trusted-launch-directory scoping, redacted launch-bound account evidence, explicit technical boundaries, and observed inherited Codex permission posture with its configuration revision.
- `recovery_named_pins_fail_closed_on_exact_grant_and_operation_scope` covers explicit `--pin`, non-helper recovery-input named-pin, and helpers-only named-pin recovery refusing omitted or exceeding operations, launch-directory/account-attestation mismatch, expired or missing-expiry grants, template identity or revision mismatch, launch/profile digest mismatch, executable or wrapper retargeting, effective-permission or posture mismatch, permission-configuration digest mismatch, and unsupported technical boundaries.
- `recovery_named_pins_fail_closed_on_inherited_codex_config_digest` covers the same three pinned recovery modes refusing inherited Codex configuration digest drift.
- `argv_only_recovery_snapshot_includes_boundary_refusal_before_wait_classification` covers final argv-only candidate reasons including both a timed shared-pool cooldown and an unsupported technical boundary so recovery blocks instead of misclassifying the refusal as wait.
- `recovery_rejects_caller_task_id_conflicting_with_frozen_input` covers rejection of a caller `--task-id` that differs from the frozen recovery input identity.
- `recovery_explicit_pin_rejects_malformed_policy_instead_of_dropping_scope` covers malformed enrolled policy remaining invalid input rather than being ignored by explicit pinned recovery.

Existing `tools/route/tests/admission.rs` independently proves reservation persistence, revision-checked commit, explicit reconcile, atomic expected-state release, canonical checkout collision exclusion, and restart-shaped rereading.
The release command accepts assignment, role, template, and task identity assertions under the same admission lock, and the locked `reserved` recovery release requires assignment, role, and template identity.
Recovery lookup of `--coordination-dir` is read-only and never initializes a missing store.

Some legacy pure-evaluator contract tests remain in `tools/route/tests/recovery.rs` while the public command never dispatches from flattened route attestations.
They test internal conservation rules only and are not evidence that the public CLI accepts self-attested routes.
The recovery/admission composition test runs by default through the inspected CLI, read-only coordination lookup, identity-asserted locked release, duplicate-checkout rejection, and replacement reservation.
No `tools/route` test is ignored.

## CLI contract evidence

A representative synthetic inspected input with `first` definitively failing before launch produces `action: "select"`, `selected_template: "second"`, a complete embedded `launch_decision`, and `route-rejected-in-attempt-chain` on the failed candidate.
Authority account comparisons require a verified fresh effective account binding whose redacted supported account identity matches the allowlist.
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
The merged candidate applies the issue `#399` permission-reuse contract inside recovery rather than treating it as a parallel exception.
Exact task grants, launch-bound account evidence, effective permission posture, inherited Codex configuration revisions, machine/project/context/operation scope, and explicit technical boundaries constrain automatic, fixed, pinned, and authorized fallback replacement selection through the same inspected selector rules as ordinary selection.

Live native/provider recovery rows remain unrun in this repair and are not claimed as qualified.
