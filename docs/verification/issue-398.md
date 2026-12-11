# Issue 398 routing evidence

This page separates deterministic offline proof from authenticated native qualification.
The implementation consumes Remainder evidence; it does not read provider credentials, discover credential profiles, run a quota daemon, or infer spend authorization.
The offline evidence uses synthetic accounts, fake executables, disposable directories, and the unmodified tagged Remainder v0.6.0 fixtures copied under `tools/route/tests/fixtures/`.
No credentialed provider call or live model launch was used for this repair.

## Contract-level before and after

The before transcript is contract-level evidence from merge-base `c9f56571713cfb122207658d11370809e1122ddf`, before this branch added the options and subcommands.

```text
$ sum-route select --role build --policy routing.json --remainder-file evidence.json
sum-route: unexpected argument --remainder-file

$ sum-route reserve --coordination-dir private/reservations ...
sum-route: unknown command reserve
```

Current reserve syntax, outside that recorded transcript, is `sum-route reserve --coordination-dir DIR [--policy PATH] --task-id ID --assignment-id ID --role ROLE [--template TEMPLATE] [--fixed-command] --policy-revision REV --template-revision REV`.
The policy file digest must match `--policy-revision`.
A template cap is read from that policy, not from a flag alone.

The after behavior is exercised by executable tests rather than copied as success proof from a live provider.
A redacted offline CLI run with a fresh verified Devin observation for the ambient default profile and a template overriding `DEVIN_HOME` produced this real output shape:

```text
$ sum-route select --role build --policy policy.json --templates-dir templates \
    --remainder-file evidence.json
{
  "outcome": "no-eligible-route",
  "reasons": ["no-eligible-candidate"],
  "observations": [
    "policy@<redacted-digest>",
    "remainder:devin:complete:fresh:verified"
  ],
  "candidates": [
    {
      "template": "devin-custom",
      "eligible": false,
      "quota": "unknown",
      "reasons": ["allowance-unknown-denied"],
      "allowance": {
        "status": "unknown",
        "value": "unknown",
        "windows": [],
        "applicability": "none",
        "source_context": "unknown"
      },
      "spend": {
        "route": "none",
        "paid_authorization": "denied",
        "saved_reset_authorization": "denied"
      }
    }
  ]
}
```

The exact selected route depends on the operator-approved templates and policy.
The important contract is that fresh positive evidence for a different credential profile does not become launch evidence for the selected template, and `unknown-quota = deny` denies the resulting unknown effective quota when no standing spend route applies.

## Tagged Remainder v0.6.0 fixture coverage

`tools/route/tests/remainder_v2.rs` parses the six unmodified tagged fixtures:

- `tagged_v2_complete_and_legacy_metadata_parse_exactly` covers `json-v2-complete.json` and `json-v2-legacy-metadata.json`.
- `tagged_v2_source_context_preserves_established_binding_and_window_metadata` covers `json-v2-source-context.json`.
- `tagged_v2_partial_accepts_null_windows_and_preserves_all_diagnostics` covers `json-v2-partial-cache-warning.json`.
- `tagged_v2_unavailable_preserves_backoff_without_inventing_observations` covers `json-v2-unavailable-backoff.json` and asserts the producer `unavailable` collection status.
- `tagged_v2_forward_compatibility_preserves_additive_diagnostics` covers `json-v2-forward-compat.json`.
- `malformed_flat_v2_duplicate_keys_and_misaligned_metadata_are_unknown` rejects flat fake v2 objects, duplicate object keys, and misaligned metadata.
- `standalone_v1_cannot_attach_v2_metadata_and_producer_unavailable_is_preserved` rejects v2-only nested metadata on standalone v1 observations.

Unsupported schemas are unknown evidence with bounded non-secret diagnostics, never silently ranked allowance.

## Evidence semantics covered offline

Automated coverage in `tools/route/tests/remainder_v2.rs` covers:

- `stale_replay_does_not_become_zero_or_unavailable_collection_truth` for aged captured evidence.
- `stale_source_at_and_any_passed_applicable_reset_make_collection_stale` for source timestamps and every applicable reset.
- `unknown_jointly_limiting_window_preserves_uncertainty` for unresolved jointly limiting restrictions.
- `grok_shared_credits_percentage_is_included_while_prepaid_balance_is_paid` for the documented Grok shared-percentage/prepaid separation.
- `operator_product_labels_do_not_change_verified_account_pool_key` for stable shared account-window pool identity.
- `reset_ranking_is_chronological_across_offsets_and_fractional_seconds` for UTC-normalized subsecond reset ordering.
- `malformed_timestamp_bytes_are_rejected_without_panicking` for malformed timestamp bytes.
- `exit_130_envelope_preserves_cancellation_and_unrelated_exit2_never_falls_back` for cancellation decoding and strict unsupported-format fallback.

Automated coverage in `tools/route/tests/selection.rs` covers:

- `fresh_non_default_profile_cannot_admit_default_template` for credential profile/context filtering.
- `fresh_unknown_effective_quota_is_denied_after_spend_evaluation` for `unknown-quota = deny` after spend authorization is evaluated.
- `usable_partial_included_route_outranks_fresh_zero_paid_fallback` for included-spend ranking ahead of a paid fallback from fresh zero.
- `cli_redacts_opaque_window_identity_and_malformed_time_fails_cleanly` for redacted opaque window identity in both JSON and human output and for panic-free CLI malformed timestamp handling.
- `live_collection_uses_the_selected_role_template_credential_context` and `changed_unapproved_home_never_reaches_live_remainder_and_env_unset_is_enforced` for approved pre-quota live collection, exact credential-home use, and explicit environment unsets.
- `custom_home_requires_exact_approved_collection_context_and_profile` for round-three custom-context profile and digest filtering.
- `remainder_zero_unknown_stale_unavailable_and_historical_binding_have_distinct_behavior`, `remainder_expiring_included_allowance_and_shared_pool_are_explained`, and `paid_and_saved_reset_are_separate_explicit_routes_never_inferred` for collection/value separation, shared pools, and explicit spend routes.

Additional automated coverage in `tools/route/tests/remainder_v2.rs` covers:

- `exact_source_reference_still_requires_exact_launch_profile` for exact-source profile matching with tagged collection provenance.
- `shared_account_pool_key_ignores_extra_product_window_mappings` for stable primary account-pool identity while complete pool-key sets retain demonstrated product constraints.
- `linked_constraint_set_preserves_zero_and_applies_linked_reset` for transitive linked windows.
- `unavailable_outcomes_stay_scoped_and_fractional_observed_at_orders_newest` for scoped outcomes and deterministic fractional timestamp ordering.
- `pace_reserve_requires_documented_uniform_percent_calculation` for documented pace-reserve decoding.

Automated CLI regression coverage in `tools/route/tests/remainder_repair.rs` covers:

- `cli_custom_and_ambient_collection_contexts_never_mix_and_fallback_none_freezes_set` for custom/ambient provenance and the frozen `fallback: none` collection boundary.
- `cli_custom_devin_file_evidence_and_exact_reference_provenance_fail_closed` for `XDG_DATA_HOME`, `DEVIN_CREDENTIALS`, exact-source, untagged-file, and wrong-context rejection.
- `cli_linked_missing_constraint_is_unknown_and_paid_link_stays_out_of_included_allowance` for missing linked constraints and paid-link separation.
- `cli_scoped_unavailable_outcomes_survive_file_live_and_mixed_merges` and `cli_scoped_outcomes_survive_repeated_file_merge` for unavailable outcome scoping.
- `cli_only_exact_json_v2_unsupported_format_retries_legacy_json` and `cli_exact_json_v2_usage_error_retries_legacy_json_once` for exact fallback-token behavior.
- `cli_foreign_provider_mapping_and_every_unit_reserve_fail_closed` for foreign provider mappings and every-unit reserve enforcement.
- `cli_overlapping_product_pool_keys_reserve_atomically` for overlapping product-pool reservation exclusion.
- `cli_producer_collection_context_field_is_never_live_provenance` for spoofed producer provenance and `GROK_AUTH`-sensitive collection digests.
- `cli_reserve_missing_readings_and_spend_links_fail_closed_independently` for reserves before aggregation, missing linked readings, and percentage-shaped spend links.
- `cli_unestablished_legacy_identity_has_no_pool_key_and_partial_known_outranks_unknown` for unresolved legacy pool identity and usable-known headroom ranking.
- `cli_unrelated_rejected_format_never_retries_legacy_json` for exact `json-v2` fallback-operand matching.
- `cli_producer_reset_zero_empty_reserve_metered_ambiguous_and_contradictions_fail_closed` for producer-shaped resets, current zero with an empty or reset-expired linked sibling, reset-expired sibling reserve enforcement, and order-independent contradictory remaining readings.
- `cli_spend_and_ambiguous_linked_windows_are_not_included_exhaustion` for metered spend-link exclusion and ambiguous linked-window uncertainty.
- `cli_stale_defined_does_not_outrank_fresh_unknown_and_relative_inherited_selector_fails_closed` for usable-only headroom priority and ambient file-evidence selector validation.
- `cli_v1_and_v2_product_pool_keys_collide_across_reservation_transition` for canonical-plus-explicit pool-key collision across v1/v2 admission transitions.

## Local admission coverage

`tools/route/tests/admission.rs` executes the real CLI in separate processes against disposable private coordination directories.
It covers:

- `lifecycle_json_errors_limits_and_restart_recovery_work` for successful `reserve`, `commit`, `reconcile`, `reservations`, and `release` JSON stdout, exit 0, unknown flags, malformed or missing reservations, duplicate live task/assignment admission, non-finite estimates, restart-shaped rereading, and explicit reconciliation.
- `separate_process_reserve_race_and_canonical_checkout_collision_are_excluded` for symlink checkout aliases and an eight-process race in which exactly the configured pool cap succeeds.
- `checkout_subdirectory_collides_with_enclosing_worktree_root_and_zero_limit_requires_identity` for resolving a checkout subdirectory to its enclosing Git worktree root and for requiring checkout identity whenever a checkout cap is used.
- `stray_git_directory_does_not_shadow_real_worktree_and_fifo_never_blocks` for real worktree identity, simultaneously held primary and linked worktree reservations, and bounded regular-file validation.
- `trailing_space_checkout_identity_is_preserved_and_distinct` for side-by-side `repo` and `repo ` checkout identities.
- `non_pool_limits_do_not_fabricate_pool_identity_and_pool_cap_requires_a_key` for pool-free total/checkout reservations and fail-closed pool caps.
- `commit_revision_guards_fail_closed_and_persist_reserved_state` for independent policy/template revision mismatches, persisted `reserved` state after each failed guard, and successful commit only with matching revisions.
- `multi_key_pool_occupancy_is_counted_independently_per_key` for per-key multi-pool occupancy without union overcounting or same-key double counting.

Reservation files are private owner-owned descriptor-validated files written through unique temporary files, synced, atomically renamed, directory-synced with explicit durability errors, and protected by a process-failure-safe `flock` descriptor.
The coordination store remains local workspace/core coordination only, not distributed cross-machine locking or provider-side global capping.

## Live native qualification

Not run in this repair.
Qualified live evidence still needs one explicitly authorized native collection per available provider context, using the installed Remainder CLI and redacted transcripts.
Unavailable live providers must be recorded as unrun or unavailable collection evidence, not substituted with fixtures.
Any sensitive account identifiers, credential paths, raw stderr, and provider response details must be redacted before publication.
