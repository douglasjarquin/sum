# Permission and profile reuse evidence

## Scope and baseline

Issue [#399](https://github.com/douglasjarquin/sum/issues/399) extends the optional `sum-route` helper described in [template routing](../routing.md).
The merge base is `a5a1926323f393938293f6d67d15c2456d5c1c7f`.
At that base the selector approved only launch-bound permission facts, had no exact task-grant representation, treated Codex profiles and inherited settings as unverifiable in every case, and had no technical-boundary request input.
The stable scenario IDs are `routing.permission-reuse` for automated offline evidence and `routing.permission-live` for authenticated native behavior.

## Automated evidence

`cargo test --locked` in `tools/route/` runs the existing `selection`, Remainder, and admission suites plus the focused `permission_reuse` integration suite.
The focused suite uses synthetic templates, fake executables, disposable credential-home directories, disposable launch directories, and no provider credentials or model turns.
It covers fixed-pin and user-pin precedence, complete Devin/Grok unattended standing profiles, exact task-grant reuse, canonical executable and wrapper binding, machine/context/project/operation scope, redacted account evidence, revocation, expiry at the sampled second, missing expiry, wrong repository, broader operation, unrelated tasks, template command drift, inherited configuration drift, fixed-helper task restrictions, and CLI exit status.
It also covers Codex wrapper `HOME` and `CODEX_HOME` resolution, user config, v2 and legacy profile behavior, trusted project `.codex/config.toml` layers, runtime `-c` precedence, strict TOML typing, strings containing `#`, nonregular config files, missing launch directories, missing evidence classification, partial workspace-write inheritance, and non-escalating read-only filesystem boundaries.
The pre-existing `selection` suite continues to cover helper pin preservation, malformed input isolation, launch drift, ranking order, quota behavior, and preview/select agreement.

## Offline before/after CLI evidence

These commands used only synthetic files under `/tmp/sum399-offline-fixture` and fake executables.
The base binary was built with pinned Rust 1.100.0 from `git archive a5a1926323f393938293f6d67d15c2456d5c1c7f tools/route`.
The candidate binary was the repaired debug build in this worktree.

```sh
/tmp/sum399-base-build/tools/route/target/debug/sum-route \
  select --role build --policy /tmp/sum399-offline-fixture/base-policy.json \
  --templates-dir /tmp/sum399-offline-fixture/templates --machine "$(/bin/hostname)"
```

Observed base result: exit 3, `outcome = "no-eligible-route"`, candidate reason `permission-unverifiable`.

```sh
tools/route/target/debug/sum-route \
  inspect codex-inherited --templates-dir /tmp/sum399-offline-fixture/templates \
  --launch-cwd /tmp/sum399-offline-fixture/cwd
```

Observed candidate inspection: `permission = "inherited"`, `permission_posture = "observed"`, effective read-only/never/user/disabled settings, and a non-null `permission_config_digest`.

```sh
tools/route/target/debug/sum-route \
  select --role build --policy /tmp/sum399-offline-fixture/new-policy.json \
  --templates-dir /tmp/sum399-offline-fixture/templates --machine "$(/bin/hostname)" \
  --launch-cwd /tmp/sum399-offline-fixture/cwd
```

Observed candidate result: exit 0, `outcome = "selected"`, `template = "codex-inherited"`, candidate `eligibility = "eligible"`, and authorization posture `observed`.
This comparison is limited to the synthetic offline contract; it is not authenticated provider evidence.

## Contract evidence highlights

An unpinned request covered by the standing policy selects an approved complete profile with `authorization.source = "standing-policy"`.
An exact grant for the current task selects only the granted profile with `authorization.source = "task-grant"` and echoes the non-secret task scope.
A grant for another task is not reused, although independently applicable standing policy may still authorize ordinary work.
Revoked, expired, scope-mismatched, account-unverified, executable-retargeted, and revision-mismatched grants fail closed and exit 3 when no eligible route remains.
Decision JSON records only `account_context_redacted`; local account references and environment values are not copied into output.

Codex inspection distinguishes three states.
A fully explicit launch is `requested`.
A readable valid configuration in the trusted launch context, including a selected v2 profile file, is `observed` and bound by `permission_config_digest`; legacy profile tables fail closed whenever they conflict with or cannot be selected unambiguously for that launch.
A missing, unreadable, invalid, incomplete, or unscoped inherited posture is `unknown`, yields `missing_evidence` when that is the only blocker, and is never treated as enforcement.
A read-only filesystem boundary requires both `sandbox_mode=read-only` and `approval_policy=never` with user review and no bypass or unmodeled execution-policy path.

## Live native qualification

No authenticated native Devin, Grok, Codex, or Claude launch was performed in this bounded build environment.
`routing.permission-live` remains unrun and open.
The issue's per-harness native launch qualification also remains open under the existing `routing.native-launch` acceptance row.
These offline results do not claim a native permission hook, permission-dialog automation, global harness reconfiguration, an extra provider hop, or semantic per-operation judgment.
