# Template routing evidence

## Scope and baseline

Issue [#397](https://github.com/douglasjarquin/sum/issues/397) adds the optional `sum-route` helper described in [template routing](../routing.md).
The merge base is `13e78f93506edc8cda44bc1ce594688f737a524e`; the final PR head identifies the committed candidate.
At that base Sum had no selector: `command -v sum-route` exits 1, and Work and factory launches chose templates by hand or from fixed `helpers.json` entries.

## Automated policy evidence

`cargo test --locked` in `tools/route/` runs unit tests and the `selection` integration suite against synthetic templates and fake executables in disposable directories.
It covers precedence, fixed-pin preservation, HC template rejection parity, executable and wrapper resolution, canonical symlink identity and retarget approval, strict interactive argv forms, bounded permission scanning, automatic refusal of inherited, partial, secondary-only, externally resolved, or ambient-widenable permission postures, library enforcement of helper automatic opt-in, accurate refused-pin comparisons, failed-pin records, readiness-equivalent digests, eligibility filtering, deterministic ordering, unknown quota, changed templates, preview/select agreement with no writes, and no-eligible-route results.
These are fixture results, not live native qualification.

## Synthetic CLI transcript

The lab mirrors the issue's initial inventory with fake programs under `$LAB/bin`; `$LAB` is redacted.
The transcript was regenerated with the current launch-digest schema, so its digests are authentic fixture values even though the redacted paths make them externally irreproducible.
`routing.json` has no occupancy limit for the first decision.
`routing-limited.json` is the same policy plus `max_concurrent: 1` for `devin-swe21-high`, and `facts.json` marks that template as at its limit while marking `grok-4-7-high` as having available quota.
The verified local hostname in this transcript is `main`.

```text
$ sum-route explain --role build --machine main --project example/app --context work --templates-dir $LAB/templates --policy $LAB/routing.json
role build: selected devin-swe21-high
  reasons: policy, preference-1, quota-unknown
  observed: policy@cef628702c0b, template:devin-swe21-high@9c2faa450ff1
  launch: devin via $LAB/bin/devin (absolute), permission permission-mode=dangerous, submit enter
  1. devin-swe21-high [quota unknown]: eligible
  2. grok-4-7-high-worker [quota unknown]: eligible
  3. devin-swe2-high [quota unknown]: eligible
[exit 0]
$ sum-route explain --role build --machine main --project example/app --context work --templates-dir $LAB/templates --policy $LAB/routing-limited.json --facts $LAB/facts.json
role build: selected grok-4-7-high-worker
  reasons: policy, preference-2, fallback, quota-unknown
  observed: policy@24c5a2f96e6e, facts@bf84a647c75a, facts:devin-swe21-high:obs-1, template:grok-4-7-high-worker@f69d7014d621
  launch: grok via $LAB/bin/grok (absolute), permission permission-mode=bypassPermissions, submit enter
  1. devin-swe21-high [quota unknown]: concurrency-full
  2. grok-4-7-high-worker [quota unknown]: eligible
  3. devin-swe2-high [quota unknown]: eligible
[exit 0]
$ sum-route explain --role review --machine main --project example/app --context work --templates-dir $LAB/templates --policy $LAB/routing.json
role review: no eligible route
  reasons: no-eligible-candidate
  observed: policy@cef628702c0b
  1. codex-astra-62-med-fast [quota unknown]: quota-unknown-denied
  2. grok-4-7-high [quota unknown]: quota-unknown-denied
[exit 3]
$ sum-route explain --role review --machine main --project example/app --context work --templates-dir $LAB/templates --policy $LAB/routing.json --facts $LAB/facts.json
role review: selected grok-4-7-high
  reasons: policy, preference-2, fallback, quota-available
  observed: policy@cef628702c0b, facts@bf84a647c75a, facts:grok-4-7-high:obs-2, template:grok-4-7-high@7c7fbf88325f
  launch: grok via $LAB/bin/grok (absolute), permission permission-mode=bypassPermissions, submit enter
  1. codex-astra-62-med-fast [quota unknown]: quota-unknown-denied
  2. grok-4-7-high [quota available]: eligible
[exit 0]
$ sum-route explain --role build --machine main --project example/app --context work --templates-dir $LAB/templates --policy $LAB/routing.json --pin devin-swe2-high
role build: selected devin-swe2-high
  reasons: user-pin
  observed: template:devin-swe2-high@dc91e853e235
  launch: devin via $LAB/bin/devin (absolute), permission permission-mode=dangerous, submit enter
[exit 0]
$ rm $LAB/bin/devin
[exit 0]
$ sum-route explain --role build --machine main --project example/app --context work --templates-dir $LAB/templates --policy $LAB/routing.json
role build: selected grok-4-7-high-worker
  reasons: policy, preference-2, fallback, quota-unknown
  observed: policy@cef628702c0b, template:grok-4-7-high-worker@f69d7014d621
  launch: grok via $LAB/bin/grok (absolute), permission permission-mode=bypassPermissions, submit enter
  1. devin-swe21-high [quota unknown]: executable-missing
  2. grok-4-7-high-worker [quota unknown]: eligible
  3. devin-swe2-high [quota unknown]: executable-missing
[exit 0]
$ sum-route select --role build --policy $LAB/routing.json --machine main --project example/app --context work --templates-dir $LAB/templates --previous prev.json | jq '{outcome,source,template,reasons,changes}'
{
  "outcome": "selected",
  "source": "policy",
  "template": "grok-4-7-high-worker",
  "reasons": [
    "policy",
    "preference-2",
    "fallback",
    "quota-unknown"
  ],
  "changes": [
    "selection-changed:devin-swe21-high->grok-4-7-high-worker"
  ]
}
[exit 0]
$ sum-route inspect grok-4-7-high-worker --templates-dir $LAB/templates
{
  "template": "grok-4-7-high-worker",
  "template_revision": "sha256:f69d7014d621268333d932430b2bd27169e750c2b2b06c0a55ebf4aec4b9029a",
  "launch_digest": "sha256:22e5332670082ad639b57bbc23f29d0e8e947ba4ae14b1097c70638030b410aa",
  "executable_spec": "$LAB/bin/grok",
  "executable": "$LAB/bin/grok",
  "launch_executable": "$LAB/bin/grok",
  "executable_source": "absolute",
  "env_wrapper": "/usr/bin/env",
  "harness": "grok",
  "env_keys": [
    "GROK_HOME"
  ],
  "permission": "permission-mode=bypassPermissions",
  "no_daemon": false,
  "submit": "enter"
}
[exit 0]
```


## Offline ambient-config audit

Codex CLI 0.172.0 was audited without a live model turn by running `codex debug prompt-input` and app-server `config/read` in disposable `$CODEX_HOME` directories.
The stable shell fingerprint was the model-visible sandbox instruction, automatic-review instruction, and filesystem permission profile.
A hostile ambient `config.toml` simultaneously set `web_search = "live"`, `approvals_reviewer = "auto_review"`, `sandbox_workspace_write.network_access = true`, `sandbox_workspace_write.writable_roots = ["/"]`, `sandbox_workspace_write.exclude_tmpdir_env_var = true`, and `sandbox_workspace_write.exclude_slash_tmp = true`.
Unbound `--approve-for-me` and both flag and `-c` forms of `--sandbox workspace-write` plus explicit approval changed that fingerprint, while the same forms with the four workspace-write grant keys explicitly bound were invariant.
Read-only and danger-full-access forms kept their shell sandbox and filesystem grant fingerprint invariant, but automatic selection still requires explicit hosted-search and approval-reviewer bindings because hosted search is outside the filesystem fingerprint and reviewer configuration can widen request-based approval.
`--dangerously-bypass-approvals-and-sandbox` and `--yolo` already request the maximum shell posture, so ambient workspace-write keys cannot widen that posture.
Those maximum-shell forms still do not bind hosted search by themselves: with no launch binding, the hostile home's effective `web_search` was `live`, while launch-bound `-c 'web_search="disabled"'` kept the effective value `disabled` under the same home.
The accepted `-c web_search` values `disabled`, `cached`, `indexed`, and `live`, and the accepted `-c approvals_reviewer` values `user`, `auto_review`, and `guardian_subagent`, were validated offline against the installed parser.
Grok 1.0.92 `grok inspect` reports ambient user and project permission sources, Devin 3000.16.11 help documents ambient `permission_mode` and sandbox `Write(...)` scopes, and Claude 2.1.334 help documents ambient settings sources and permission modes.
Consequently only their maximum launch-bound permission postures are treated as automatically verifiable.

## Live native qualification

Not run in this change.
The builder ran without launching agents, and fixture tests alone are not qualification.
For each harness claimed as supported (Devin, Grok, Codex with `--no-daemon`, Claude), an authenticated lead must record the `sum-route select` decision, the resulting `hc run --bg` address and `first_message.sent`, the helper's saved report and `hc send` delivery, and independent review of the same candidate.
