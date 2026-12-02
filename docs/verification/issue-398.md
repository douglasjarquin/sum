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

The after behavior is exercised by executable tests rather than copied as success proof from a live provider.
Representative command shapes are:

```text
$ sum-route select --role build --policy policy.json --templates-dir templates \
    --machine <local-hostname> --project owner/repo --context work \
    --remainder-file json-v2-source-context.json
{
  "outcome": "no-eligible-route",
  "candidates": [
    {
      "allowance": {
        "status": "stale",
        "value": "defined",
        "windows": ["model_raw_metered_feature_window_3600"],
        "applicability": "credential-context-unmapped"
      }
    }
  ]
}
```

The exact selected route depends on the operator-approved templates and policy.
The important contract is that stale replay remains stale even when its embedded value is positive, and unmapped credential context does not become launch evidence.

## Tagged Remainder v0.6.0 fixture coverage

`tools/route/tests/remainder_v2.rs` parses the six unmodified tagged fixtures:

- `json-v2-complete.json`: one complete embedded v1 observation, index-aligned metadata, unknown source binding, and unknown availability controls.
- `json-v2-legacy-metadata.json`: the same metadata shape with historical embedded account binding preserved distinctly.
- `json-v2-source-context.json`: the exact established `sbv1_...` source reference, restriction category, unknown execution applicability, unknown pool status, provider identifiers, and source identifiers.
- `json-v2-partial-cache-warning.json`: a partial observation with Go `null` windows accepted as empty, plus both cache-warning and quota-collection diagnostics retained in typed form.
- `json-v2-unavailable-backoff.json`: zero invented observations, with the transient failure kind and exact retry deadline preserved.
- `json-v2-forward-compat.json`: an unknown future diagnostic category and additive fields preserved without parse failure.

The same tests reject flat fake v2 objects, duplicate object keys, and metadata whose provider, profile, or `observed_at` does not align with the embedded observation.
Unsupported schemas are unknown evidence with bounded non-secret diagnostics, never silently ranked allowance.

## Evidence semantics covered offline

Automated coverage in `tools/route/tests/selection.rs` and `tools/route/tests/remainder_v2.rs` covers:

- v2 envelope parsing and legacy embedded v1 observations.
- original observation timestamps, decision-time replay aging, reset-passed stale handling, and separation of collection state from zero/unlimited/defined value state.
- unavailable and partial outcomes without treating them as account sign-out or generation-quota proof.
- retry deadlines and forward-compatible diagnostic categories without exposing raw provider messages in routing decisions.
- strict source-context binding for templates that override credential-home environment variables, with explicit operator mappings required for custom contexts.
- conservative provider-included applicability, explicit manual window mappings, and exclusion of paid, prepaid, metered, and credit-family windows before either path.
- mixed-unit comparisons falling back to configured preference instead of numeric comparison.
- positive uniform-pace reserve ranking before negative reserve because it represents slower spending and more unused-at-risk allowance.
- missing reset ordering after demonstrable finite reset evidence rather than before it.
- `quota: "ignore"` preserving configured preference order even when evidence exists.
- redacted pool identity from verified/historical account identity or established `sbv1` source binding rather than template labels.
- explicit standing paid and saved-reset decisions remaining separate; saved-reset redemption is represented as a pending blocked action and is never dispatched as a launch route.

## Local admission coverage

`tools/route/tests/admission.rs` executes the real CLI in separate processes against disposable private coordination directories.
It covers:

- successful `reserve`, `commit`, `reconcile`, `reservations`, and `release` JSON stdout and exit 0.
- exit 2 error paths for unknown flags, malformed or missing reservations, invalid reconciliation evidence, duplicate live task/assignment admission, and non-finite estimates.
- exact persisted total, repository, pool, and checkout limits in reservation JSON.
- repository identity required whenever a repository cap is used.
- canonicalized checkout collision rejection through a symlink alias.
- an eight-process concurrent reserve race on one pool in which exactly the configured pool cap succeeds.
- restart-shaped rereading by later processes, with no time-based expiry.
- uncertain possibly-live work remaining counted until explicit settled evidence.

Reservation files are private owner-owned files written through unique temporary files, synced, atomically renamed, and protected by a process-failure-safe `flock` descriptor.
The coordination store remains local workspace/core coordination only, not distributed cross-machine locking or provider-side global capping.

## Live native qualification

Not run in this repair.
Qualified live evidence still needs one explicitly authorized native collection per available provider context, using the installed Remainder CLI and redacted transcripts.
Unavailable live providers must be recorded as unrun or unavailable collection evidence, not substituted with fixtures.
Any sensitive account identifiers, credential paths, raw stderr, and provider response details must be redacted before publication.
