# Worker recovery routing evidence

## Scope and baseline

Issue [#400](https://github.com/douglasjarquin/sum/issues/400) adds bounded deterministic recovery for failed or exhausted helper launches onto an eligible HC template.
The merge base is `a5a1926323f393938293f6d67d15c2456d5c1c7f`; the final candidate identity is recorded in the implementation report.
The change extends the existing Work, Resume, factory-operations, routing, and admission owners.
It does not add a second lifecycle engine, receipt protocol, task database, provider credential reader, quota daemon, or automatic lead replacement.

## Deterministic automated evidence

When Cargo is available, `cargo test --manifest-path tools/route/Cargo.toml --locked` executes `tools/route/tests/recovery.rs` together with the existing routing suites.
These are frozen structured-input and CLI tests with synthetic routes, disposable Git checkouts, and private admission directories.
They are not live native/provider qualification.

The recovery suite covers these acceptance facts:

- `unpinned_build_repair_and_review_roles_use_same_bounded_alternative_rule` shows that unpinned build, repair, and review role records use the same bounded alternative-selection rule without a repeated selection question.
- `definitive_prelaunch_failure_selects_next_route_and_allows_only_confirmed_unused_release` shows that a definitive pre-launch failure excludes the rejected route, selects the next authorized route, copies exact replacement identity, and marks only a confirmed unused reservation as `release-allowed`.
- `recovery_release_decision_composes_with_explicit_admission_release_and_single_writer` executes real admission CLI transitions and proves that the old reservation blocks the same canonical checkout until an explicit release, after which exactly the replacement can reserve it.
- `unconfirmed_prelaunch_reservation_and_ambiguous_launch_require_reconciliation` shows that uncertain pre-launch reservation use, lost launch response shape, or uncertain startup state prevents a second launch and reservation release.
- `elapsed_time_never_settles_an_ambiguous_or_uncertain_attempt` shows that old unresolved evidence remains unresolved rather than becoming completion or non-start proof.
- `partial_work_requires_checkpoint_settled_writer_and_external_recheck_before_handoff` shows that partial work cannot be replaced until the writer is settled, the checkpoint or durable task note is saved, externally visible actions are rechecked, and the candidate head is preserved for the replacement handoff; the pool test also proves that post-launch replacement without partial work still requires the external-action recheck attestation.
- `unavailable_meter_and_auth_or_trust_never_trigger_replacement` shows that an unavailable meter is not quota/sign-out evidence and an authentication or trust problem does not silently switch account, trust, or profile.
- `quota_refusal_uses_pool_cooldown_without_inventing_unknown_identity` shows that known shared-pool evidence cooldowns another route on that pool, an unrelated pool remains available, and missing pool identity never fabricates shared exhaustion.
- `fractional_future_backoff_is_honored` shows that retry timing uses subsecond RFC 3339 ordering rather than whole-second truncation.
- `retry_budget_is_finite_and_prevents_cycling` shows that the attempt chain has a finite launch budget and rejected routes are excluded for the rest of that chain.
- `pins_and_authority_boundaries_do_not_expand_on_quota` shows that a pin without explicit fallback blocks substitution, explicit fallback is allowed, account changes are rejected, and a paid route remains denied without standing authorization.
- `cli_prints_structured_json_and_precise_exit_codes` shows JSON schema output, exit 0 for `select`, exit 5 for `reconcile-required`, and exit 2 for malformed input.
- `outcome_names_are_typed_kebab_case` pins the typed outcome spelling used by the structured contract.
- `missing_route_eligibility_attestation_is_invalid_and_multiple_waits_use_latest_unblock_time` shows that eligibility/constraint fit cannot default open and overlapping reset or retry constraints wait for the latest route unblock time before the earliest cross-route wait is chosen.

Existing `tools/route/tests/admission.rs` independently proves reservation persistence, revision-checked commit, explicit reconcile/release, canonical checkout collision exclusion, and restart-shaped rereading.
The recovery composition test intentionally uses those public mutating commands rather than letting `recover` mutate files.
`explain` and `select` remain read-only selection commands.

## CLI contract evidence

A representative synthetic input with `first` definitively failing before launch and `second` eligible on a different pool produces `action: "select"`, `selected_template: "second"`, `reservation_action: "release-allowed"`, exact selected account/profile/context/spend/pool metadata, and `route-rejected-in-attempt-chain` for the failed route.
The same output carries `permission_boundary` fields showing that account, permission profile, context, pin, and standing paid authorization were preserved and merge/deployment authority did not expand.
This is a deterministic policy transition only; it does not prove a native provider refused quota or that a real worker launched.

## Native and provider evidence

No live provider quota exhaustion was induced and no subscription quota was deliberately burned.
No authenticated Codex, Grok, Devin, or Claude worker fallback was launched in this implementation conversation.
All quota-refusal, partial-work, crash/restart, first-message-uncertainty, checkpoint, and receipt scenarios exercised by the Rust tests are simulated structured outcomes or local admission fixtures.
They prove the deterministic policy and local admission composition only.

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
