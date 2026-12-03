# Permission and profile reuse evidence

## Scope and baseline

Issue [#399](https://github.com/douglasjarquin/sum/issues/399) extends the optional `sum-route` helper described in [template routing](../routing.md).
The merge base is `a5a1926323f393938293f6d67d15c2456d5c1c7f`.
At that base the selector approved only launch-bound permission facts, had no exact task-grant representation, treated Codex profiles and inherited settings as unverifiable in every case, and had no technical-boundary request input.

## Automated evidence

`cargo test --locked` in `tools/route/` runs the existing `selection`, Remainder, and admission suites plus the focused `permission_reuse` integration suite.
The focused suite uses synthetic templates, fake executables, disposable credential-home directories, and no provider credentials or model turns.
It covers fixed-pin and user-pin precedence, complete Devin/Grok unattended standing profiles, exact task-grant reuse, narrowing of standing defaults, revocation, expiry, wrong repository, broader operation, changed account context, unrelated tasks, template command drift, inherited configuration drift, Codex requested/observed/unknown evidence, missing/unreadable/ambiguous inherited configuration, read-only filesystem boundaries, redacted account references, precise no-route output, and CLI exit status.
The pre-existing `selection` suite continues to cover helper pin preservation, malformed input isolation, launch drift, ranking order, quota behavior, and preview/select agreement.

## Contract evidence highlights

An unpinned request covered by the standing policy selects an approved complete profile with `authorization.source = "standing-policy"`.
An exact grant for the current task selects only the granted profile with `authorization.source = "task-grant"` and echoes the non-secret task scope.
A grant for another task is not reused, although independently applicable standing policy may still authorize ordinary work.
Revoked, expired, scope-mismatched, account-mismatched, and revision-mismatched grants produce concrete ineligibility reasons and exit 3 when no eligible route remains.
Decision JSON records only `account_context_redacted`; local account references and environment values are not copied into output.

Codex inspection distinguishes three states.
A fully explicit launch is `requested`.
A readable unambiguous `$CODEX_HOME/config.toml`, including a selected `[profiles.<name>]` table, is `observed` and bound by `permission_config_digest`.
A missing, unreadable, ambiguous, or incomplete inherited posture is `unknown`, yields `missing_evidence` when that is the only blocker, and is never treated as enforcement.
A requested or observed Codex `read-only` sandbox can satisfy an explicit `--require-technical-boundary read-only-fs`; Devin/Grok unattended modes cannot.

## Live native qualification

No authenticated native Devin, Grok, Codex, or Claude launch was performed in this bounded build environment.
The issue's per-harness native launch qualification therefore remains open under the existing `routing.native-launch` acceptance row.
These offline results do not claim a native permission hook, permission-dialog automation, global harness reconfiguration, an extra provider hop, or semantic per-operation judgment.
