# Template routing

`sum-route` is an optional, short-lived helper that chooses an approved HC template for a native assignment and explains the choice.
It lives in `tools/route/` as a small Rust library with a command interface.
HC still owns terminals, launches, and messages; [Work](../skills/sum-work/SKILL.md) and the [factory helper launch](../skills/sum-project-factory/references/operations.md#helper-launch) still own the assignment lifecycle.
The helper never launches, consumes a model turn, or reads provider credentials.
Its reservation subcommands only maintain local admission records when the caller explicitly uses them.
Without it, or with no policy configured, the existing manual and fixed-template launches work unchanged.

## Enable and disable

Build it with the pinned toolchain: `mise run route:build`.
The binary is `tools/route/target/release/sum-route` in that checkout; call it by absolute path or put it on your own PATH.
Write the private policy described below and keep it outside any repository, with mode `0600`.
A factory keeps it as `routing.json` beside `helpers.json`; a lead's Work policy can live anywhere private, such as `~/.config/sum/routing.json`.

To disable selection, stop passing the policy, or remove the binary.
Work then falls back to its manual template choice, and the factory treats a role without a fixed setting as not configured.
There is no service, startup hook, reset, or task-store migration to undo.

## Precedence

1. A current explicit user choice wins and is never substituted.
   A named template is passed as `--pin TEMPLATE`; a constraint on harness, account, model, or permission mode without a template name needs an inspected matching pin or the manual launch path because the selector request cannot express it.
2. A fixed legacy `helpers.json` entry (`template`, `argv`, or both) stays a pin.
   An argv-only entry may carry an optional `allowance` object using the same schema and validation as a policy template allowance; `allowance` is invalid on `auto` entries and named-template entries.
3. A `helpers.json` entry of `{"auto": true}`, or a Work launch with no helpers file, uses the standing policy only when no explicit user constraint applies.

A pin is still inspected: a missing template, missing executable, or a Codex command without `--no-daemon` refuses the launch instead of falling back.
During recovery-filtered fixed selection, a named template that no longer matches its same-name `helpers.json` argv also refuses the launch.
Ordinary explicit user selection keeps explicit-pin precedence over lower-precedence helper data.
Recovery determines the authoritative launch pin with the same precedence: when `--pin` is present it is authoritative and `--helpers` is ignored completely, while helper data is consulted only when no explicit pin was supplied.
Because the lower-precedence policy is not used for those launches, a malformed automatic policy or facts file does not disable a valid explicit pin or fixed helper.
A factory role absent from `helpers.json` remains `role-not-configured`, as before.
Malformed `helpers.json` document structure rejects the input before selection, but semantic validation is role-local: an invalid sibling role does not block a valid requested role, while an invalid requested role still exits 2.

## Policy

The policy is strict, versioned JSON; unknown fields are errors.

```json
{
  "version": 1,
  "templates": {
    "devin-swe21-high": {
      "capabilities": ["code"],
      "quality": 3,
      "machines": ["studio"],
      "projects": ["owner/repo"],
      "contexts": ["work", "factory"],
      "max_concurrent": 2,
      "allowance": {
        "provider": "devin",
        "windows": ["acu"],
        "reserve_amount": 1
      },
      "spend": {
        "prefer_included": true,
        "paid": {"authorization": "denied", "enforcement": "none"},
        "saved_reset": {"capability": "unsupported", "authorization": "denied"}
      },
      "approved": {
        "executable": "/absolute/path/to/devin",
        "permission": "permission-mode=dangerous",
        "launch_digest": "sha256:0000000000000000000000000000000000000000000000000000000000000000"
      }
    },
    "devin-swe2-high": {
      "capabilities": ["code"],
      "quality": 2,
      "approved": {
        "executable": "/absolute/path/to/devin",
        "permission": "permission-mode=dangerous",
        "launch_digest": "sha256:0000000000000000000000000000000000000000000000000000000000000000"
      }
    }
  },
  "roles": {
    "build": {
      "preference": ["devin-swe21-high", "devin-swe2-high"],
      "min_quality": 2,
      "require": ["code"],
      "fallback": "next",
      "unknown_quota": "allow",
      "quota": "ignore"
    }
  }
}
```

Each `templates` key names an existing HC template; the role's `preference` list is both the allowed set and the order.
`machines`, `projects`, and `contexts` restrict eligibility when present; a candidate with a restriction is ineligible when the request omits that value.
The selector inspects only the machine where it runs.
Pass the exact local hostname as `--machine`; omit it only for a local launch, in which case the helper resolves and records the inspected hostname.
That effective machine is resolved once and shared by fixed or automatic live-evidence collection and final selection.
Any other machine name returns `machine-unverified` because local template and executable facts must never stand in for an uninspected remote machine.
If no local hostname can be established, selection also returns `machine-unverified`.
`fallback` is `next` (any later eligible preference) or `none` (only the first preference).
`unknown_quota` is `allow` or `deny`, and `quota` is `ignore` (skip quota ranking) or `prefer-headroom` (available, then unknown, then low, with preference breaking ties).
Under `ignore`, eligibility-preserving caller hints still apply before configured preference order.
`allowance` optionally binds a template to one Remainder provider and, when exact applicability is operator-known, exact window IDs and reserve amounts.
A configured provider must be the template's inspected harness provider; a foreign mapping is ineligible and is never collected or applied as allowance evidence.
Without exact windows the adapter uses only conservative provider-included windows for that harness; it never treats a Codex `code_review` meter as build capacity, never compares unrelated units, and never infers applicability from a template name.
`spend` records separate operator decisions for included allowance, existing paid credits or metered execution, and saved-reset redemption.
A paid route is usable only with `authorization: "standing"`; its `enforcement` is exactly one of `provider-enforced`, `estimate-only`, or `none`, and an estimate is never presented as a hard cap.
No spend state is inferred from balances, Codex Fast, model names, or template names.

Fill `approved` from `sum-route inspect --templates-dir <dir> -- <template>`, which reports the canonical resolved executable target, the operator launch path before symlink canonicalization, the resolved `env` wrapper when present, canonical permission profile (`inherited` when the command sets none), launch digest, template revision, and only the names of any `env` assignments.
Automatic standing-policy selection never treats `inherited` as a verifiable permission approval, even when the policy repeats that value; the candidate is ineligible as `permission-unverifiable`.
The launch-bound argv must establish the harness's complete primary permission posture and bind every ambient-configurable grant that can widen that posture, not merely set one permission-related option.
For Codex, that means no `--profile`/`-p` and either an all-in-one launch switch such as `--approve-for-me` or `--dangerously-bypass-approvals-and-sandbox`/`--yolo`, or both an explicit sandbox (`--sandbox` or `-c 'sandbox_mode="workspace-write"'`) and explicit approval (`--ask-for-approval` or `-c 'approval_policy="never"'`).
Every automatically selectable Codex form must bind hosted search in the launch argv.
`--search` is the live-search binding, while `-c 'web_search="disabled"'`, `-c 'web_search="cached"'`, `-c 'web_search="indexed"'`, or `-c 'web_search="live"'` binds that setting explicitly.
A separated Codex sandbox-and-approval form must also bind `approvals_reviewer` in the launch argv.
`--approve-for-me` requires that hosted-search binding plus explicit bindings for `sandbox_workspace_write.network_access`, `sandbox_workspace_write.writable_roots`, `sandbox_workspace_write.exclude_tmpdir_env_var`, and `sandbox_workspace_write.exclude_slash_tmp`.
`--dangerously-bypass-approvals-and-sandbox` and `--yolo` already establish the maximum shell posture, but they still require that hosted-search binding because ambient `web_search` otherwise changes the hosted tool surface without changing the approved template, permission profile, or launch digest.
A separated Codex `workspace-write` form must bind the same four `sandbox_workspace_write` keys as `--approve-for-me`.
Those `-c` values are TOML values inside one shell word.
Quote the whole key=value argument for TOML strings and arrays as in `-c 'approvals_reviewer="user"'`, `-c 'web_search="disabled"'`, and `-c 'sandbox_workspace_write.writable_roots=[]'`; booleans can remain unquoted as in `-c sandbox_workspace_write.network_access=false`.
An unbound Codex `workspace-write` form is unverifiable because `$CODEX_HOME/config.toml` can otherwise widen network access, writable roots, temporary-directory write access, the escalation reviewer, or hosted search without changing the approved template, permission profile, or launch digest.
Codex sandbox-only, approval-only, `--search`-only, `web_search`-only, or hook-trust-only settings are therefore unverifiable for automatic selection.
For Claude, automatic selection requires `--dangerously-skip-permissions` or `--permission-mode bypassPermissions`.
Other modes can be widened by ambient permission rules, and `--allow-dangerously-skip-permissions` alone only enables an option and is unverifiable.
For Grok, automatic selection requires `--always-approve` or `--permission-mode bypassPermissions` for the same reason.
For Devin, automatic selection requires `--permission-mode dangerous` without `--sandbox`.
Lesser modes and sandboxed forms can be widened by ambient permission scopes, while `--sandbox` alone is unverifiable.
Any Codex `--profile` is likewise unverifiable for automatic selection because it layers an external config file whose other permission-relevant settings are not bound into the template launch digest.
Explicit user pins, fixed helper pins, and manual launches may still use partially specified templates after inspection.
The approved `executable` is the canonical target, so retargeting an operator-approved symlink invalidates approval while the decision still records the launch path used by the template.
`env_wrapper` may be omitted only when the launch uses no wrapper; a wrapped launch must approve the resolved wrapper path as well as the program.
`launch_digest` is required; binary, wrapper and permission approval alone never approves the operative launch.
Do not infer model quality, price, billing route, or quota pools from template names; `capabilities` and `quality` are the operator's own labels.

## Selection and change detection

Selection reads the complete installed template from HC's template directory, including its body and its `submit` and readiness keys.
It splits the quoted command without a shell and rejects shell syntax; task content never reaches the selector.
Because HC launches in the core's environment rather than the caller's, a bare program name is accepted only when an absolute `env` wrapper explicitly assigns a usable `PATH` before the program; otherwise use an absolute executable path.
The wrapper parser accepts only the portable assignment form and bounded `-u` use, rejects platform-specific long options and options after assignments, and refuses any wrapper that clears or unsets the HC identity variables required of a Sum helper.
Execute access is checked as the local user for both wrapper and program.
Candidates are filtered before ranking by role preference, capability, quality floor, native availability, machine, project, context, approved executable, wrapper, launch-bound permission, permission verifiability, Codex `--no-daemon`, concurrency, exhausted quota, and the unknown-quota rule.
Ranking then uses configured preference, or headroom first when the role opts in, so allowance never rescues a disallowed candidate.
Optional `--prefer-template` and `--prefer-machine` hints are caller-supplied tie-breakers within the already eligible candidates at the same ranking tier only.
With `quota: "ignore"`, quota ranking is skipped, so those hints still order otherwise tied eligible candidates before configured preference order.
With `quota: "prefer-headroom"` and Remainder evidence present, allowance value state and collection quality rank before caller hints; within that same allowance tier, hints win before reset, pace, amount, quota tier, and configured preference.
A template hint matches the candidate name exactly.
A machine hint is local template affinity only: when it exactly names the inspected local machine, it prefers an already eligible candidate explicitly restricted to that machine over an unrestricted or differently restricted peer.
A machine hint naming any other machine leaves local candidate order unchanged; it never uses local template facts to infer remote eligibility.
An already-authorized remote or alternate-computer placement decision must be applied before invoking `sum-route` in that target context, and without that placement authority the caller keeps ordinary placement rather than passing a foreign machine name as a local hint.
These hints never select or rescue a pinned-out, missing, disallowed, capability-poor, low-quality, machine/project/context-restricted, concurrency-full, quota-denied, or otherwise ineligible candidate.

A renamed or moved binary (`executable-changed`), wrapper (`env-wrapper-changed`), or a changed permission mode (`permission-changed`) makes a candidate ineligible until the policy approves the new facts.
The required `launch_digest` also rejects any other launch-relevant edit (`launch-changed`), including a new model or account flag, a submit or readiness key, a paste-gap edit, or an edit to the delivered body.
Only frontmatter metadata HC ignores (`description`, the ignored `name` label, and unknown extension keys) can change without new approval; every edit still changes the reported template revision.
The parser follows HC 0.1.23's effective template semantics, including CRLF normalization, last duplicate key winning, validation of every `paste_gap_ms` occurrence, hidden leading-dot names, ignored frontmatter `name`, delivery-time body trimming, and effective readiness (`quiet` only for literal `quiet`, otherwise `report`, whether the header is present or omitted).
Only the supported interactive Claude, Codex, Devin, and Grok harness forms are eligible.
Harness identity is checked from both the operator's launch basename and the canonical executable target; aliases that resolve to a supported target are identified by it, while unknown or conflicting identities fail closed.
The interactive argv grammar is a conservative recognized-option allowlist with checked arity.
Positional prompts and subcommands, literals after an explicit `--`, help/version flags, print or single-turn forms, missing option values, unsupported permission values, and unknown options all make the launch malformed with a fixed redacted diagnostic rather than being ignored.
The permission scanner serializes only canonical recognized modes across that validated argv.

## Allowance evidence and capacity facts

`--remainder-file FILE` accepts pre-captured Remainder output and may be repeated.
The supported v2 form is exactly the tagged Remainder `schema_version: "v2"` envelope: embedded v1 observations, index-aligned `observation_metadata`, and typed `diagnostics`.
Legacy standalone or multi-observation v1 input remains readable for existing callers.
A flat object merely calling itself v2, an unknown schema version, duplicate JSON object keys, mismatched metadata, invalid timestamps, contradictory values, or oversized input becomes unknown evidence with a bounded non-secret diagnostic.
Go's `null` slice forms for observations, windows, failures, metadata, and diagnostics are accepted as empty lists.

`--remainder-live codex|grok|devin` invokes bounded one-shot `remainder --provider PROVIDER --profile PROFILE --format FORMAT --cache auto --max-age 5s --freshness fresh` subprocesses for each repetition.
Automatic selection collects only from frozen pre-quota-approved launch contexts; fixed recovery selection collects from the exact inspected fixed launch context when its harness matches the requested provider.
Unlike file/offline selection, this live mode may refresh Remainder’s own cache under Remainder’s cache contract.
Collection contexts come only from one frozen approved template inspection set that passes approval, machine, role, capability, quality, and other non-quota eligibility checks.
The same frozen inspection set is used for live collection and the final decision; `fallback: "none"` never collects a later preference's account.
Validated `env` assignments and explicit unsets are applied to the child without exposing values in decisions.
`PROFILE` and the provider credential context are derived independently from the current approved templates for the selected role; the ambient default profile is used only when that role's template uses the default context.
The credential context digest covers the supported Remainder selectors `CODEX_HOME`, `GROK_HOME`, `GROK_AUTH`, `GROK_AUTH_JSON`, `GROK_AUTH_PATH`, `DEVIN_CREDENTIALS`, `DEVIN_HOME`, `XDG_DATA_HOME`, and `HOME`, including explicit assignments and explicit unsets.
Path-valued credential selectors must be absolute in both approved wrappers and the inherited environment; a relative or empty value is rejected so neither live collection nor ambient captured file evidence can depend on the caller's working directory.
The adapter asks for `json-v2` first and falls back to `json` only when the installed Remainder rejects that format with exit 2, empty stdout, and the producer's exact quoted unsupported-format diagnostic for `"json-v2"` on stderr.
When exit 1, 2, 3, or 130 carries a nonempty JSON v2 envelope, that envelope is parsed rather than treating the process status as quota truth.
The subprocess is bounded by a ten-second deadline, evidence input is capped at 2 MiB, and stderr is never copied into routing records.
The helper itself still adds no credential readers, persistent quota daemon, profile discovery, or provider service.

The embedded v1 observations remain authoritative for timestamps, units, values, windows, account identity, freshness, and outcome.
v2 metadata is index-aligned and validated against provider, profile, and observation time before use.
Established `source_binding.reference` values are opaque `sbv1_...` strings; only equality/inequality is meaningful.
Applicability execution remains provider-unknown unless the producer proves it, so exact role or capability equality with a provider product label is not applicability evidence.
`default` names the harness default context, while an exact `sbv1_...` value binds to that established source reference.
A custom operator label is only a mapping hint, never credential identity.
Live evidence is tagged internally in Rust with the exact collection-context digest; a wrong digest never matches an ambient, custom-label, or exact-source mapping, and custom-label or exact-source mappings never accept untagged captured evidence.
A producer-controlled `sum_route_collection_context` field in captured JSON is only untrusted file data and is never live provenance.
Live collection failure outcomes are scoped to the same provider, profile, and collection-context digest, while untagged file outcomes can apply only to ambient default mappings.
Ambient default mappings may use untagged captured evidence only because no credential override is part of the approved launch.
Pool keys are redacted digests over provider plus each usable verified/historical account identity or established source binding and demonstrated account-window or provider-window semantics; template names and template-local operator product labels are not pool identity.
When both account identity and an established source binding are usable, keys for both principals are emitted so account-level sharing and continuity with earlier source-only reservations are both preserved.
When v2 metadata also establishes an explicit pool ID, the canonical demonstrated window key and explicit pool key are both emitted so v1 and v2 reservations cannot split the same restriction.
When neither principal identity is established, `pool_key` and `pool_keys` remain empty rather than fabricating a generic key, so an explicit pool cap fails closed as `pool-key-required`.
`allowance.pool_key` is the primary compatibility key, while `allowance.pool_keys` is the sorted complete set of demonstrated constrained pools for the route.

Collection/freshness and value state are separate axes.
Freshness can be fresh, fresh-with-historical-binding, partial, stale, unavailable, or unknown; value can be defined, zero, unlimited, unknown, or not applicable.
A zero or unlimited reading never overwrites stale or unavailable collection evidence.
Captured evidence is replayed only while current; observations older than the bounded replay age, future observations, or relevant windows whose reset has passed are stale at decision time.
Window reset time is resolved from the producer's structured `field: "reset"` limit as well as a reset carried by `field: "remaining"`; distinct reset timestamps use the earliest applicable reset conservatively.
Producer diagnostics, retry deadlines, availability-control states, provider identifiers, pool metadata, and additive forward-compatible fields are preserved internally without copying raw provider messages or source paths into decisions.

Paid, prepaid, metered, and credit-family windows are excluded before conservative or manual applicability.
Positive balances, `availability_controls`, Codex Fast hints, and provider identifiers never create spending permission.
Manual `allowance.windows` is an explicit operator applicability assertion, not a way to reclassify paid windows as included allowance.
A missing manual or jointly linked constraint, any contradictory same-window remaining readings, or any present included window without a usable remaining reading keeps effective allowance unknown.
A demonstrated zero in a current included window remains exhaustion even when another linked window lacks a reading or has a reset-expired reading.
A jointly linked paid, prepaid, metered, spend-class, balance, overage, or credit-family window stays on the spend path and never zeroes included allowance, including a paid or metered percentage-shaped Grok window.
A metadata-free or otherwise ambiguous linked window is unresolved unknown evidence rather than included exhaustion.
Configured percentage and amount reserves are evaluated independently against every still-current usable applicable same-unit included window before aggregate defined or unknown state is decided, even when a linked sibling window is reset-expired.
Under headroom ranking, demonstrably usable known included allowance ranks ahead of unknown allowance; collection quality then prefers fresh over partial among otherwise comparable usable readings.
Finite same-unit included windows are ranked by reset time, positive uniform-pace reserve (unused-at-risk allowance first), and amount only when the eligible candidates are comparable; mixed units fall back to policy preference.
`quota: "ignore"` skips quota ranking, including when Remainder evidence exists.
Eligibility-preserving caller hints still apply before configured preference order under that rule.

`--facts FILE` accepts normalized observations owned by the quota work; this helper adds no provider readers.

```json
{"version": 1, "templates": {"devin-swe21-high": {"quota": "available", "active": 1, "ref": "obs-17"}}}
```

`quota` is `available`, `low`, `exhausted`, or `unknown`; a missing file, template, or field is unknown.
`active` counts live assignments against `max_concurrent`; a zero limit is always full, and a positive limit with unknown occupancy is ineligible as `concurrency-unknown` rather than silently unlimited.
Recovery-filtered fixed named pins apply the same concurrency verdict before live allowance collection and again in final eligibility.
`ref` is an opaque, non-secret observation reference echoed in the result.
Remainder evidence, when explicitly supplied, supersedes these coarse quota labels for allowance ranking while `active` still supplies local occupancy facts.

## Worker recovery evaluation

`sum-route recover --input FILE` evaluates one frozen recovery record and prints a typed JSON decision.
Use `--input -` to read the record from standard input.
`FILE` must be a regular file opened read-only with nonblocking and no-controlling-terminal flags.
FIFOs, sockets, devices, and directories are invalid input rather than blocking reads.
Regular-file and standard-input records are limited to 1 MiB.

Replacement selection uses the same inspected selector pipeline as `select`.
Pass the ordinary selection inputs with `--role`, `--policy`, `--helpers`, `--facts`, `--remainder-file`, `--remainder-live`, `--remainder-bin`, `--pin`, `--prefer-template`, `--prefer-machine`, `--machine`, `--project`, `--context`, `--require`, `--min-quality`, and `--templates-dir`.
Recovery adds rejected-route and demonstrated shared-pool cooldown exclusions before ranking inside that selector.
It never treats self-attested route eligibility, template existence, executable identity, permission posture, quota, account binding, or paid authorization as proof.
A successful decision embeds the complete real `select` record in `launch_decision`, including its policy revision, template revision, launch digest, executable facts, candidate reasons, allowance assessment, and spend decision.
For a fixed pin that collects live allowance evidence, the fixed launch is inspected once before collection and that frozen inspection is the launch identity used by the final decision.
A fixed launch already permanently ineligible because of executable, wrapper, argv, digest, static policy, or foreign allowance-provider evidence never reaches live collection.
A fixed argv-only helper pin remains argv-only.
Its optional helper-entry `allowance` is the only allowance policy applied to that launch; recovery never consults a same-named policy template or Remainder pace telemetry as authorization for it.
Recovery never invents a template name for it, and fallback from any pin is limited to templates explicitly listed in the recovery record's `pin.authorized_fallbacks`.

With `--coordination-dir`, recovery uses a strictly read-only admission-store lookup and replaces self-attested reservation states only when reservation, assignment, role, template, and available task identity match.
When an attempt carries any reservation identity, omitting `--coordination-dir` cannot produce `release-allowed`; even a JSON-only `released` claim is unverified and requires reconciliation.
A missing or uninitialized store is reported without creating the coordination directory, `reservations/`, or `lock`.
The command otherwise remains read-only: it does not inspect terminals, read provider credentials, launch a replacement, write checkpoints, or mutate reservation files.
A launcher applies any resulting reservation transition through the explicit `release` or `reconcile` subcommand after performing the reconciliation required by [Resume](../skills/sum-resume/SKILL.md).
This separation keeps reservation mutation explicit and auditable while making route fallback deterministic.

Exit status is 0 for `select`, 3 for `wait`, 4 for `blocked`, 5 for `reconcile-required`, and 2 for malformed input or an invalid recovery schema.

The input schema is `sum-route-recovery-input-v1`.
Unknown extension fields are accepted only as opaque data and never change classification or eligibility.
The required top-level fields are `schema`, `role`, positive `max_attempts`, RFC 3339 `evaluated_at`, and the required `attempts` array.
Omitting `attempts` is malformed input.
Legacy flattened `routes` may be supplied to the pure evaluator, but they are not selection evidence for the real recovery command.
`authority` records the standing authorized redacted account identities in `allowed_accounts`, permission profiles, contexts, and `paid_authorization` copied from the current approved routing decision and explicit operator constraints.
`pin` records an explicit user pin or fixed `helpers.json` launch choice plus any fallback templates that pin explicitly authorizes.
An argv-only fixed helper omits `pin.template`.

Each attempt carries a stable nonempty `assignment_id`, template or fixed-launch label, optional typed `launch_kind`, typed outcome, typed `evidence_source`, optional structured native launch receipt, observed time, known pool keys, reset/retry evidence, optional admission reservation identity/state, writer/checkpoint/external-action facts, and candidate head.
`launch_kind` is `named` or `argv-only`; legacy records that use the fixed-launch label `argv` without the field are treated as argv-only, while a real named template called `argv` must carry `launch_kind: "named"`.
`launch_receipt.started` and `launch_receipt.first_message_sent` are `true`, `false`, or `"unknown"`.
Every dispatchable post-launch outcome requires coherent native delivery evidence and its outcome-specific typed evidence source.
`worktree_changes` is `confirmed-none`, `partial-work`, or `unknown`; it never conflates confirmed absence, partial changes, and uninspected state.
A `reservation_id` and `reservation_state` must appear together.
Empty pool keys, invalid timestamps, invalid commit-shaped candidate heads, missing assignment identities, and contradictory live admission observations are invalid or require reconciliation.
Null selected identity means unknown; recovery never invents account, context, pool, or permission identity.

A minimal typed pre-launch attempt has this shape:

```json
{
  "assignment_id": "assignment-1",
  "template": "first",
  "outcome": "definitive-pre-launch-failure",
  "evidence_source": "native-launch-error",
  "observed_at": "2026-12-03T01:59:00Z",
  "launch_receipt": {"started": false, "first_message_sent": false},
  "worktree_changes": "confirmed-none"
}
```

The typed outcomes are:

| Outcome | Meaning |
| --- | --- |
| `definitive-pre-launch-failure` | Native launch evidence proves the worker never started, with no partial work or first message |
| `confirmed-native-quota-refusal` | Documented native/provider evidence refused the specific route for quota after dispatch |
| `unavailable-meter` | A meter cannot be read and is neither quota nor authentication evidence |
| `auth-or-trust-problem` | Authentication or a trust gate requires operator resolution |
| `ambiguous-launch` | Launch, reservation, or first-message state is uncertain and must be reconciled |
| `settled-worker-failure` | The worker ran and is confirmed settled with no remaining writer |

Outcome labels never override contradictory native evidence.
A dispatchable outcome with `first_message_sent: false`, missing launch delivery evidence without completed settlement reconciliation, a non-native quota evidence source, or a pre-launch label contradicted by startup or worktree evidence is `reconcile-required` rather than a replacement trigger.
Repeated rows for one `assignment_id` are sorted by parsed UTC `observed_at` before they fold into one attempt for the finite retry budget, and that same chronological contract orders cross-assignment partial-work and unresolved-state checks regardless of input array order.
Equal or omitted observation times are ordered by deterministic typed attempt content rather than caller array position.
Template, launch kind, and reservation identity remain immutable within one assignment.
No possibly-live earlier attempt, unknown worktree state, classification contradiction, or unproven delivery/writer state may be hidden by a later row without an explicit matching verified reconciliation receipt.
Duplicate-observation equality uses material typed state only; unknown extension data on an attempt or nested receipt neither makes duplicates distinct nor reconciles a difference.
A reconciliation receipt carries typed `assignment_id`, `disposition`, `prior_outcome`, and `prior_observed_at` fields.
Only `verified`, `verified-resolved`, `resolved`, or `reconciled` dispositions can reconcile history, and the prior outcome plus parsed UTC observation instant must match the exact older observation.
A receipt clears exactly one matching observation; materially distinct intervening unresolved observations for the same assignment remain open and require reconciliation.
When two materially distinct unresolved observations anywhere in the complete attempt history share the targeted outcome and parsed observation instant, every receipt targeting that key is ambiguous, clears nothing, and remains `reconcile-required`.
Open unresolved observations and ambiguous receipt targets take precedence over generic unavailable-meter and authentication-or-trust blockers.
Replaying an identical receipt after it already cleared its target is a strict no-op and never clears another observation.
Receipt-shaped keys left in unknown extension data have no effect.

The output schema is `sum-route-recovery-decision-v1`.
Its `action` is `select`, `wait`, `blocked`, or `reconcile-required`.
`reservation_action` is `release-allowed` only for a confirmed unused pre-launch reservation, `reconcile-required` when admission evidence is unresolved, or `none`.
That release recommendation is evaluated independently of retry-budget exhaustion, while the replacement launch remains blocked when the budget is exhausted.
A `select` decision names the selected template when one exists and copies identity provenance available from the embedded real launch decision.
`replacement_reason`, `preserved_candidate_head`, checkpoint/external-action flags, blockers, and exclusion reasons provide fallback provenance.
`reconciliation_reservations` is a typed array of `{assignment_id, reservation_id}` entries for reconciled assignments whose exact reservation reference requires admission reconciliation.
Store verification preserves the exact reference that failed verification or remains unsettled rather than substituting another reservation observed for the same assignment.
A reservation already verified `released` through the admission store is omitted from those fields when reconciliation is required only for writer, launch, worktree, or external-action evidence.
The scalar `reservation_id` is populated only when one exact reservation remains in `reconciliation_reservations`; it is null when absent or ambiguous across multiple assignments or reservations.
`permission_boundary` states whether the replacement stayed inside the recorded account, permission profile, context, pin, and standing paid authorization; merge and deployment authority are never expanded.

Retries are finite because `max_attempts` counts distinct launch assignments in one attempt chain.
Every route rejected by a definitive pre-launch failure, confirmed quota refusal, or settled worker failure is excluded for the rest of that chain, so recovery cannot cycle back to it.
A confirmed quota refusal with known pool keys also cooldowns untried automatic or fixed routes sharing those demonstrated keys only when a `reset_at` or `retry_at` strictly after the observed refusal establishes clearing or future backoff.
Only coherent native-confirmed quota evidence creates that cooldown, and the immutable attempt chain retains that cooldown even when a later same-assignment row folds over it for outcome accounting.
A non-native or delivery-contradicted quota label imposes no shared-pool exclusion.
A reset/retry timestamp earlier than or equal to the refusal establishes nothing.
A demonstrated shared pool with no usable post-refusal timing blocks same-pool replacements as `shared-pool-exhausted-no-reset` for the chain.
Without pool keys the failure excludes only the demonstrated route and never fabricates shared-pool exhaustion.
Cooldown evidence is evaluated in canonical attempt order, independent of input array order.
Reset and retry deadlines are emitted in canonical UTC RFC 3339 form, equal parsed instants have deterministic tie-breaking, and repeated cooldown reasons are deduplicated.
Timestamps are valid only when their normalized UTC instant remains representable with a four-digit year from `0000` through `9999`.
For each otherwise authorized timed candidate, recovery first takes the latest applicable future cooldown on that candidate and then chooses the earliest of those per-candidate unblock times as the outer `wait_until`; `wait_candidates` records the supporting template, unblock time, and only the candidate pool keys intersecting active timed cooldowns.
Elapsed time alone never settles an ambiguous launch, a reservation, a checkpoint, a worker, or an externally visible action.

A pin can recover only to the pin itself or to templates named in its explicit `authorized_fallbacks` list.
Recovery enforces the authority exactly when standing account bindings, permission profiles, or contexts are present: a replacement outside that authorized set, or one with unknown identity, is ineligible.
Account freshness is an independent affirmative axis: complete or partial evidence with unknown freshness, historical binding, stale evidence, or a mismatched account never proves the account boundary.
A `paid` spend route is eligible only when `paid_authorization` is `standing`.
Recovery never authorizes a different account, a more permissive permission profile, a paid route, a merge, or a deployment merely because quota was refused.

Before replacing a post-launch attempt with partial work, the input must prove that the old writer is settled, a valid candidate head is recorded, a durable checkpoint reference is saved, and externally visible actions are rechecked.
Missing any one of those facts is `reconcile-required`, never a selection.
Post-launch replacement without partial work still requires settled-writer and external-action reconciliation evidence.
When a reservation is still live or uncertain after any post-launch outcome, recovery requires explicit admission reconciliation/release before replacement rather than bypassing the one-writer checkout invariant.
An earlier non-latest reservation left in `reserved`, `active`, or `uncertain` state requires reconciliation for that exact assignment even when the newest independent attempt is a clean pre-launch failure.

## Local admission reservations

Automatic launchers may coordinate concurrent admissions with the reservation subcommands:

```sh
sum-route reserve --coordination-dir "$PRIVATE/reservations" --task-id TASK --assignment-id ATTEMPT --role build --template TEMPLATE --pool-key POOL [--pool-key POOL ...] --policy-revision REV --template-revision REV --total-limit 4 --repository owner/repo --repository-limit 1 --pool-limit 1 --checkout "$WORKTREE" --checkout-limit 1
sum-route commit --coordination-dir "$PRIVATE/reservations" --reservation-id RSV --policy-revision REV --template-revision REV
sum-route release --coordination-dir "$PRIVATE/reservations" --reservation-id RSV --expect-state reserved --expect-assignment-id ATTEMPT --expect-role build --expect-template TEMPLATE [--expect-task-id TASK]
sum-route release --coordination-dir "$PRIVATE/reservations" --reservation-id RSV --expect-state released
sum-route reconcile --coordination-dir "$PRIVATE/reservations" --reservation-id RSV --evidence live|settled|failed|uncertain
sum-route reservations --coordination-dir "$PRIVATE/reservations"
```

`--repository-limit` requires `--repository` in the same reservation; omitting repository identity is invalid rather than silently skipping that cap.
Checkout paths must exist inside a Git worktree and are canonicalized to the enclosing worktree root before comparison, so symlink, `.`/`..`, root, and subdirectory aliases cannot duplicate a writer.
`--checkout-limit` requires `--checkout`, including a zero limit.
Repeat `--pool-key` for every `allowance.pool_keys` value emitted by the selected route; all keys are checked and held atomically under the same admission lock, with occupancy counted independently per key at both reserve and commit.
A route with no pool evidence may reserve without `--pool-key` when only total, repository, or checkout limits apply, and the record stores `pool_keys: []` rather than fabricating identity.
`--pool-limit` fails closed when no nonempty `--pool-key` is supplied.
The coordination directory and its reservations directory must be real private owner-owned directories (`0700`); reservation and lock files are private owner-owned files, symlink-free, staged uniquely, synced, atomically renamed, and directory-synced where the platform supports it.
Cross-process exclusion uses an `flock` lock descriptor rather than deleting stale lock files, so process death releases the lock without a removal race.

`reserve` atomically rejects a duplicate live task/assignment pair and honors total, per-repository, per-pool, explicit per-checkout, and the always-on one-live-writer-per-canonical-checkout exclusion.
The effective limits are persisted in the reservation record at admission.
Before calling `commit`, the operator or coordinator independently re-reads the current policy bytes and recomputes their digest, reruns `sum-route inspect` for the selected template, and uses those current revisions rather than copying stale placeholders from an earlier decision.
`commit` rechecks those persisted limits and both freshly supplied revisions before marking a reserved or uncertain attempt active.
Supplying a different non-omitted limit at commit is a mismatch error; omitting limit flags at commit never weakens the stored policy.
If that recheck fails, leave the reservation counted and reconcile or release it only from explicit evidence after inspecting policy/template input provenance.
`release` requires `--expect-state` and atomically compares that exact state under the admission lock before writing.
It is for a confirmed unused reserved launch or an idempotent already-released record.
It never directly releases active or uncertain work; reconcile that work first from explicit evidence.
When recovery returns `release-allowed`, the caller still invokes this subcommand explicitly for the exact confirmed unused reservation before reserving a replacement.
`reconcile uncertain` keeps possibly-live work counted; elapsed time alone never expires a reservation.
All five subcommands print JSON on success, use exit 0 for success and exit 2 for input/store/admission failure, reject unknown flags and positional arguments, and reject non-finite or negative estimates.

The lock and files are local workspace/core coordination only, not distributed cross-machine locking or provider-side global capping.


## Commands and records

```sh
sum-route explain --role build --policy "$POLICY" --machine studio --project owner/repo --context work
sum-route select  --role build --policy "$POLICY" --machine studio --project owner/repo --context work --previous "$NOTE_DIR/build-route.json"
sum-route select  --role build --policy "$POLICY" --machine studio --prefer-template devin-swe21-high
```

`explain` prints a concise human explanation (or the JSON decision with `--json`); `select` prints the JSON decision.
Both compute the same pure decision, so a preview agrees with the committed selection when the inspected inputs are unchanged.
Exit status is 0 for a selection, 3 for no eligible route, and 2 for invalid input.
With `--previous`, `select` adds `changes` such as `template-revised`, `launch-changed`, `policy-revised`, `facts-revised`, `pin-changed:old->new`, `selection-changed:old->new`, or `outcome-changed:selected->refused`.
Selection names in `selection-changed` come only from successful selections; a refused current decision uses `none` even when its `requested_pin` still identifies the unavailable pin.
For a hyphen-leading template name, pass pins as the separate `--pin "-build"` option value; the parser consumes the next token even when it starts with `-`, while `--pin=-build` is not a supported form.

Run `select` immediately before launching, then launch exactly the selected template through Work with native `hc run --bg`, so HC keeps parentage, notifications, and `first_message.sent`.
For a named template decision, the native launch passes the template name as positional argv after all `hc run` options and an explicit end-of-options delimiter: `hc run --bg --name <name> --cwd <cwd> -- <template> "<task>"`.
That delimiter keeps a template such as `-build` positional under the installed `hc run` positional `[ARGV]...` contract.
The installed `hc --skill` contract describes that name as a Markdown file at `<templates dir>/<name>.md`, and `hc run --help` exposes no template-path override, content snapshot, or expected-digest flag.
`hc get <addr> --json` reports the terminal's observable `template` name and `argv`, not a digest of the template content, so it cannot prove that HC consumed the selected bytes.
Because the launch does not carry the selected digest, never edit the named template while a launch using it is in flight.
Immediately before `hc run --bg`, re-run `sum-route inspect --templates-dir <dir> -- <template>` against the same template directory and compare its `template_revision`, `launch_digest`, `executable`, and `env_wrapper` with the selected decision's `launch.template_revision`, `launch.launch_digest`, `launch.executable`, and `launch.env_wrapper`.
Treat inspection failure, a missing `executable`, or any mismatch in those fields as grounds to stop before launch; discard the decision, run `select` again, and update the private task note.
Re-running `sum-route select` catches a retargeted executable symlink as `executable-changed` until the policy approves the new target.
After the launch starts and before relying on its output, inspect both the returned terminal and the named template.
Read the returned terminal with `hc get <addr> --json` and reconcile its `template` with the selected decision's `template`.
Privately split the quoted command from the same revision-verified template bytes without a shell and compare every element of that complete expected argv, in order and count, with the terminal's returned `argv`, including any `env` wrapper assignments and every harness argument.
An identically computed length-framed digest of both complete argv arrays is an equivalent private comparison.
Never write raw argv or environment values into the task note or a report.
At the same time, re-run `sum-route inspect --templates-dir <dir> -- <template>` on the named template and confirm that `template_revision`, `launch_digest`, `executable`, and `env_wrapper` still match the selected decision's `launch.template_revision`, `launch.launch_digest`, `launch.executable`, and `launch.env_wrapper`.
If either inspection fails, the executable is missing, the terminal's observable `template` does not match, any returned argv element or count differs, or any inspected field differs, close that owned mismatched terminal before giving it further work, discard the stale decision, reselect, and launch the revised selection.
When routing is enabled and a fixed `helpers.json` entry is argv-only, a successful decision validates that exact argv but intentionally records only its digest and executable.
Before launch, copy the private `helpers.json` once to a per-launch private snapshot, set that snapshot read-only, and treat it as immutable for that launch.
When routing is enabled, pass the snapshot to `sum-route select --helpers`.
Whether routing selected the entry or routing is disabled or `sum-route` is absent, the launcher must parse the same snapshot and pass the role's argv elements exactly as separate interactive-command words to native `hc run --bg`.
Never launch an unverified reread of the mutable source `helpers.json`; if the snapshot is edited or replaced before launch, discard any decision based on it and begin again from a new snapshot.
Do not reconstruct the argv from a redacted routing decision or substitute a template for an argv-only entry.
Record in the task note the role, `source` (`user-pin`, `helpers-pin`, or `policy`), `requested_pin` when present, template, template revision, policy revision, machine, project, context, capability and quality filters, and reason codes.
The record carries the canonical executable and operator launch paths, wrapper path, request and effective filters, fixed-argv digest, and `env` key names but never full argv or environment values; keep it in the private note, not in a PR.
A role with no eligible route records that blocker while independent eligible work continues.

## Reviewer routing

An approved policy may choose among allowed reviewer templates.
The selected reviewer is the one independent reviewer; it must not start its own hidden cross-provider hop.
Compound Engineering work-engine and cross-model defaults stay off, as declared in `.compound-engineering/config.yaml`.

## Qualification

Fixture tests in `tools/route/tests/` prove policy, allowance-evidence, reservation, and recovery-policy behavior only.
Live Remainder qualification is separate; see [issue 398 evidence](verification/issue-398.md).
Worker recovery proof is deterministic fixture/admission proof only; see [issue 400 evidence](verification/issue-400.md).
Each harness claimed as supported still needs an actual native launch recorded under [issue 397 evidence](verification/issue-397.md).
