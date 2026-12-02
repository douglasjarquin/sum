# Issue 398 routing evidence

This page separates deterministic offline proof from authenticated native qualification.
The implementation consumes Remainder evidence; it does not read provider credentials, discover credential profiles, run a quota daemon, or infer spend authorization.
The command transcripts below use synthetic accounts, fake executables, disposable directories, and captured-shape JSON only.
They are normalized excerpts so machine-local paths and unstable digests do not appear here.

## Synthetic before and after

The before transcript is contract-level evidence from merge-base `c9f56571713cfb122207658d11370809e1122ddf`, before this branch added the options and subcommands.
It is synthetic because no provider account or live allowance was used.

```text
$ sum-route select --role build --policy routing.json --remainder-file evidence.json
sum-route: unexpected argument --remainder-file

$ sum-route reserve --coordination-dir private/reservations ...
sum-route: unknown command reserve
```

The after transcripts exercise the candidate CLI contract with the same kind of disposable fixture used by the automated tests.
No credential, network, provider, or live model access occurred.

### v1 included-allowance ranking

The v1 envelope has a fresh verified Devin account, a `daily` account-scope percentage window with 7 percent remaining, and a reset before the alternative's reset.

```text
$ sum-route select --role build --policy policy.json --templates-dir templates \
    --machine <local-hostname> --project owner/repo --context work \
    --remainder-file devin-v1.json
{
  "outcome": "selected",
  "template": "devin-a",
  "reasons": [
    "policy",
    "preference-1",
    "quota-available",
    "allowance-fresh"
  ],
  "candidates": [
    {
      "template": "devin-a",
      "allowance": {
        "status": "fresh",
        "account_binding": "verified",
        "windows": ["daily"],
        "unit": "percent",
        "remaining": 7.0,
        "applicability": "conservative-provider"
      },
      "spend": {
        "route": "included-allowance",
        "paid_authorization": "denied",
        "paid_enforcement": "none",
        "saved_reset_capability": "unsupported",
        "saved_reset_authorization": "denied"
      }
    }
  ]
}
```

Earlier-expiring finite included allowance ranks before later finite, unlimited, stale, or unknown allowance when the candidates are otherwise eligible.
Remaining amount, reset time, configured reserve, and Remainder's uniform-time pace reserve are inputs to that ordering.
The uniform-time pace value remains a heuristic label, never measured burn-rate forecasting.

### v2 metadata, shared pool, and conservative applicability

The v2-shaped envelope carries `observation_metadata.sbv1_source_binding`, per-window `pool`, `applicability`, and `raw_identifier` metadata, typed failure retry detail, and Codex `availability_controls`.
Metadata values are preserved in the adapter, while the decision exposes only non-secret keys and redacted pool digests.

```text
$ sum-route explain --role build --policy policy.json --templates-dir templates \
    --machine <local-hostname> --remainder-file codex-v2.json
role build: selected codex-a
  reasons: policy, preference-1, quota-available, allowance-fresh-historical-binding
  observed: policy@<revision>, remainder:codex:complete:fresh:historical, template:codex-a@<revision>
  1. codex-a [quota available]: eligible
     allowance fresh-historical-binding (historical) windows five_hour pool pool:<redacted> applicability conservative-provider
     spend included-allowance: paid=denied/none saved-reset=denied/unsupported
```

Two same-provider templates bound to the same verified account or local `sbv1` context and product meaning produce the same redacted `pool` value.
That key is the input a launcher uses for `--pool-key`; template names are not pool identity.
A Grok `credits` percentage window is the shared included-allowance window, while `prepaid` credits stay separate.
A Devin `acu` or credit family is not folded into the daily/weekly percentage windows without explicit v2 or operator applicability.
A Codex `code_review` meter is ignored for a build role and is eligible evidence only for review applicability.
Unlike units are never numerically compared, and unknown applicability remains unknown or requires an explicit manual window mapping.

```text
# Synthetic malformed or contradictory input
$ sum-route select ... --remainder-file malformed.json
...
"observations": ["remainder-diagnostics:1"]
...
"allowance": {"status": "unknown", "windows": [], "applicability": "none"}
```

Malformed, oversized, duplicate, or contradictory input does not panic and does not fabricate capacity.
HTTP 403 and 429 failures remain collection failures; they are not sign-out proof and not generation-quota proof.

### Paid spend and saved-reset separation

A positive credit balance or Codex Fast availability control never creates spend authorization.
This synthetic candidate has zero included allowance, explicit standing paid authorization, and an estimate-only enforcement classification.

```text
$ sum-route select --role build --policy paid-policy.json --templates-dir templates \
    --machine <local-hostname> --remainder-file zero-devin-v1.json
{
  "outcome": "selected",
  "template": "devin-a",
  "reasons": ["policy", "preference-1", "quota-exhausted", "allowance-zero", "spend-paid"],
  "candidates": [
    {
      "template": "devin-a",
      "spend": {
        "route": "paid",
        "included_preferred": true,
        "paid_authorization": "standing",
        "paid_enforcement": "estimate-only",
        "paid_estimate": {"amount": 2.0, "unit": "credits"},
        "saved_reset_capability": "supported",
        "saved_reset_authorization": "denied"
      }
    }
  ]
}
```

`included-allowance`, `paid`, and `saved-reset` are separate routes in the decision.
`estimate-only` is not a hard dollar cap, and Sum does not claim provider-side enforcement over an autonomous hookless native client.
An unsupported or denied saved-reset capability is never conflated with included allowance.

### Concurrent reservation and uncertain-launch reconciliation

This transcript was run against the candidate with a fake template revision and a disposable private coordination directory.
The second reservation overlapped the first reservation's uncertain possibly-live attempt.

```text
$ sum-route reserve --coordination-dir private --task-id issue-398 \
    --assignment-id synthetic-1 --role build --template devin-a \
    --pool-key pool:synthetic --policy-revision policy:synthetic \
    --template-revision <revision> --pool-limit 1 \
    --repository owner/repo --checkout <worktree> \
    --estimate-amount 1 --estimate-unit acu
rsv_<id> reserved

$ sum-route commit --coordination-dir private --reservation-id rsv_<id> \
    --policy-revision policy:synthetic --template-revision <revision>
commit active

$ sum-route reconcile --coordination-dir private --reservation-id rsv_<id> --evidence uncertain
reconcile uncertain

$ sum-route reserve --coordination-dir private --task-id issue-398 \
    --assignment-id synthetic-2 --role build --template devin-b \
    --pool-key pool:synthetic --policy-revision policy:synthetic \
    --template-revision <revision> --pool-limit 1
sum-route: pool-limit-full

$ sum-route reconcile --coordination-dir private --reservation-id rsv_<id> --evidence settled
settled released

$ stat -f 'mode %Lp' private/reservations/rsv_<id>.json
mode 600
```

The uncertain reservation still counted against the pool, so the second synthetic admission failed closed.
Only explicit `settled` evidence released it; elapsed time was not an expiry mechanism.
Commit rechecks the policy revision, template revision, limits, pool, and checkout writer before activation.
The lock and files are local workspace/core coordination only, not distributed cross-machine locking or provider-side global capping.

## Automated offline coverage

`tools/route/tests/selection.rs` and unit tests in `tools/route/src/remainder.rs` and `tools/route/src/admission.rs` cover:

- Codex, Grok, and Devin Remainder-shaped evidence consumed through the adapter.
- v1 observations and forward-compatible v2 schema/metadata fields without requiring the proposed Remainder enhancement to exist.
- exact bounded provider invocation arguments, JSON v2 first, and graceful fallback to current JSON v1.
- zero, unknown, unlimited, partial, stale, unavailable, fresh, and fresh-with-historical-binding as distinct states.
- malformed, oversized, invalid-time, duplicate, and contradictory input becoming unknown rather than a panic or fabricated capacity.
- typed v2 failure retry detail and `availability_controls` preservation without inferring spend or Fast behavior.
- Codex `code_review` meters excluded from build applicability while remaining usable for review applicability.
- unlike units remaining non-comparable and paid credit windows remaining separate from included allowance.
- Grok unknown provider account identity retaining distinct local source-context or `sbv1` binding.
- shared account/context/product pools producing the same redacted pool key for same-provider templates.
- finite expiring included allowance ranking with remaining amount, reset time, reserve, and uniform-time pace evidence.
- explicit standing paid and saved-reset decisions remaining separate, with enforcement classified as provider-enforced, estimate-only, or none.
- atomic concurrent reserve attempts, total/repository/pool limits, one live writer per checkout, revision-checked commit, release, restart-shaped reread, and explicit uncertain reconciliation.

## Live native qualification

Not run in this build.
Qualified live evidence still needs one explicitly authorized native collection per available provider context, using the installed Remainder CLI and redacted transcripts.
Unavailable live providers must be recorded as unrun or unavailable collection evidence, not substituted with fixtures.
Any sensitive account identifiers, credential paths, raw stderr, and provider response details must be redacted before publication.
