# Template routing

`sum-route` is an optional, short-lived helper that chooses an approved HC template for a native assignment and explains the choice.
It lives in `tools/route/` as a small Rust library with a command interface.
HC still owns terminals, launches, and messages; [Work](../skills/sum-work/SKILL.md) and the [factory helper launch](../skills/sum-project-factory/references/operations.md#helper-launch) still own the assignment lifecycle.
The helper never launches, consumes a model turn, or reads provider credentials.
`contract` and `inspect` are read-only and side-effect-free.
`explain`, `select`, and `recover` write nothing and never maintain admission state; with file or offline inputs they are read-only and side-effect-free, while an explicit `--remainder-live` request invokes Remainder and may refresh Remainder's own cache under its contract.
The `reserve`, `commit`, `release`, `reconcile`, and `reservations` subcommands maintain caller-owned local admission files only when the caller explicitly uses them.
There is no service, daemon, startup wrapper, worker transport, task registry, background coordinator, global registration, or automatic build.
Without it, or with no policy configured, the existing manual and fixed-template launches work unchanged.

## Caller at the delegation seam

The already-running native agent is the caller.
It does not become a routing service and does not hand its Thread to another harness or account.

1. The running agent reads the approved task and the operator's standing policy.
2. It gathers or supplies applicable template, capacity-fact, and Remainder evidence through the established owners: HC templates, operator-private routing files, explicit caller input, and the optional Remainder CLI.
3. When executable policy evaluation is useful and a compatible helper artifact is available, it invokes the short-lived helper immediately before the decision.
4. It receives a structured choice or explanation, a structured helper-unavailable state, or a precise no-eligible-route result.
5. The same running agent performs the existing native HC launch and records the existing assignment evidence in the task note.

Selecting a worker never switches the harness, account, model, permissions, or conversation identity of the Thread the user already started.
`inspect` and `explain` never launch a worker and never create or mutate a reservation.
`select` likewise never launches or maintains admission state; only an explicit reservation subcommand maintains admission state.
Work remains the launch and task-lifecycle owner even when the helper supplies a decision.

## Enable, discovery, compatibility, and disablement

Build the optional artifact only through the development path with the pinned toolchain: `mise run route:build`.
The canonical binary is `tools/route/target/release/sum-route` in the applicable Sum checkout.
`mise run route:install` may copy that locked release binary into `${SUM_BIN_DIR:-$HOME/.local/bin}` for development convenience, where a custom `SUM_BIN_DIR` must be absolute.
Operational routing discovery never resolves through `PATH`, a global installation, or a copied binary; it always uses the canonical checkout artifact.
Ordinary native Sum never requires Rust, Cargo, or an installed helper.
Write the private policy described below and keep it outside any repository, with mode `0600`.
A factory keeps it as `routing.json` beside `helpers.json`; a lead's Work policy can live anywhere private, such as `~/.config/sum/routing.json`.

The applicable Sum checkout is the checkout that supplied the current instructions or the absolute `skills/*/SKILL.md` reference recorded in the helper brief or task note.
When working inside that checkout, pass it explicitly as `--sum-checkout`.
When working in a target repository or isolated worktree, pass the established instruction reference as `--sum-skill`.
Never resolve the helper by searching `PATH`, guessing another checkout, installing a global command, or running a startup wrapper.

Use the read-only resolver before helper-backed policy evaluation:

```sh
python3 "$SUM_CHECKOUT/tools/route/discover.py" \
  --target "$TARGET_WORKTREE" \
  --sum-skill "$SUM_CHECKOUT/skills/sum-work/SKILL.md" \
  --routing-policy "$PRIVATE/routing.json"
```

`discover.py` is a self-contained Python standard-library probe and requires Python 3.11 or newer because it uses `tomllib`.
On an older interpreter, `--help` still works and every probe exits 2 with an actionable Python-version diagnostic; use a Python 3.11+ interpreter or the repository's mise-provided Python.
It canonicalizes `--target`, scrubs Git repository-selection environment variables (`GIT_DIR`, `GIT_WORK_TREE`, `GIT_COMMON_DIR`, `GIT_INDEX_FILE`, `GIT_OBJECT_DIRECTORY`, `GIT_ALTERNATE_OBJECT_DIRECTORIES`, `GIT_PREFIX`, `GIT_SUPER_PREFIX`, `GIT_CEILING_DIRECTORIES`, and `GIT_DISCOVERY_ACROSS_FILESYSTEM`), validates that the target is inside the canonical worktree reported by `git rev-parse --show-toplevel`, derives or validates the explicit Sum checkout reference, requires the exact canonical artifact path, invokes `sum-route contract` once with a bounded timeout, and prints strict `sum-route-discovery-v1` JSON.
Target and checkout references must resolve to directories, and explicit skill references must resolve to regular files.
Validation uses nonblocking descriptor inspection where needed, so FIFOs, sockets, devices, and other special files fail closed as usage errors instead of blocking the resolver.
Before running `contract`, the resolver opens the canonical artifact with `O_RDONLY|O_NOFOLLOW`, verifies through `fstat` that the open descriptor is a regular executable file, and records its device, inode, size, nanosecond modification time, and SHA-256 content digest.
It rechecks that path-chain-safe identity and content digest immediately after `contract`, before admission preflight, immediately before a requested `--invoke` operation, and after that operation.
Any replacement or content change fails closed as `incompatible` with `artifact-changed-during-verification` and exit 2; if a mutating admission command had already been spawned, the invocation also carries `reservation-effect-uncertain-reconcile-required`.
Discovery itself never builds, installs, downloads, registers, or writes anything; only an explicit mutating admission subcommand passed through `--invoke` writes caller-owned admission state.
A `--routing-policy` argument is the explicit opt-in for standing-policy selection; omitting it returns `explicitly-disabled` for an ordinary discovery or selection invocation without invoking the helper.
Explicit admission subcommands are the narrow exception because they do not evaluate the standing routing policy: their bounded `--invoke` still verifies the canonical artifact and admission preflight without a routing policy, but that result never enables policy selection.
When the caller intends to use explicit local admission for the assignment, also pass that caller-owned directory as `--coordination-dir` so the probe can classify unreadable, unsafe, corrupt, or locked admission state without creating or modifying it.
A not-yet-created coordination directory below a writable parent is compatible because the explicit mutating admission command is responsible for creating it with private permissions; an existing unsafe or unreadable path is not compatible.
The read-only probe delegates existing admission validation to the same Rust admission implementation through `sum-route check-reservations`, uses no-follow descriptor checks, and never creates the coordination directory, reservations directory, lock, or reservation files.
Invalid resolver input exits 2 with a usage error rather than being misreported as a helper state.

`sum-route contract` is itself side-effect-free and prints `sum-route-contract-v1` JSON with the package version, CLI contract version, output schema version, decision, reservation, refusal, and recovery schema identifiers, admission feature identifiers, and a deterministic source digest.
The resolver independently recomputes that `sha256-length-prefixed-source-v1` digest from the checkout's `Cargo.toml`, `Cargo.lock`, `build.rs`, and recursive regular files under `src/`.
Symlinked source files or directories are unsupported compiled inputs: a build refuses them, and discovery fails closed as `incompatible` rather than skipping or traversing them.
The first three path frames are the literal filenames `Cargo.toml`, `Cargo.lock`, and `build.rs` in that fixed order.
Each Rust source file path under `src/` is encoded relative to `src/` itself, with no `src/` prefix.
The digest input is the length-framed domain separator `sum-route-source-v1` followed, for those three literal filenames and then for each lexicographically sorted regular file under `src/`, by that file's UTF-8 relative path bytes and file bytes as separate frames, with every variable-length domain, path, or content frame encoded as an unsigned 64-bit big-endian length followed by its bytes.
Relative path components are joined with forward slashes without rewriting literal backslashes or other filename bytes, so the Rust and Python encodings are component-exact.
A binary built before a source edit is therefore stale and incompatible even when its package version did not change.
The trusted-checkout boundary is the canonical applicable checkout plus the lexical canonical artifact path `tools/route/target/release/sum-route` beneath it.
Every artifact path component below that checkout must be a real directory or regular file, never a symlink; a symlinked artifact or parent is `incompatible` even when its target has matching bytes.
Contract and invocation JSON is bounded to 65536 input bytes including the final newline, rejects duplicate keys and non-strict or non-finite values, preserves additive numeric extension values without serializing `Infinity` or `NaN`, and is emitted as bounded strict JSON.
Helper payloads are accepted only when the complete emitted discovery or invocation envelope remains within 64 nesting levels; unsupported wire encodings, arithmetic outside the parser's exact decimal range, oversized envelopes, and unserializable values fail closed as `malformed-output` rather than producing tracebacks or lossy JSON.
The required contract fields are `schema`, `package`, `package_version`, `cli_contract_version`, `output_schema_version`, `decision_schema`, `reservation_schema`, `refusal_schema`, `source_digest_algorithm`, `admission_features`, and `source_digest`.
The required discovery fields are `schema`, `target`, `sum_checkout`, `artifact`, `routing_policy`, `state`, `available`, `contract`, `reservation`, and `diagnostics`.
Unknown additive fields in either JSON document are opaque extension data and are never interpreted.
The required compatibility values currently are CLI contract version `2`, output schema version `1`, `sum-route-decision-v1`, `sum-route-reservation-v1`, and `sum-route-refusal-v1`.
Contract version 2 admission features are `expect-dispatch-id`, `structured-pre-mutation-refusals`, `fixed-command-identity`, and `governed-receipt-qualification`.
Missing required fields or wrongly typed required fields are `malformed-output`; well-formed but mismatched versions, schemas, package identity, or source digests are `incompatible`.

A compatible artifact enables executable standing-policy selection, precise eligibility explanations, optional Remainder-backed ranking, and explicit local atomic admission commands.
Without that artifact, every Sum instruction remains readable and direct native startup, ordinary maintenance, Resume, catch-up/status, manual template choice, fixed `helpers.json` launches, review, finish, and native HC operation remain available.
The missing capabilities are deterministic helper evaluation of the standing routing policy and helper-maintained atomic admission records; the caller must not claim those guarantees when it uses the manual path.

To disable selection, stop passing the policy, configure no `auto` role, or remove the binary.
Work then falls back to its manual template choice, and the factory treats a role without a fixed setting as not configured.
Reading instructions never compiles the helper, provisions Rust, downloads a runtime, reconfigures the chosen agent, or requires a startup ceremony.
There is no service, startup hook, reset, or task-store migration to undo.

## Bounded helper invocation

After discovery returns `available`, every helper-backed operation uses the same verified canonical artifact through the resolver's bounded invocation mode.
That contract applies equally to explicit pins, fixed-helper validation, `inspect`, `select`, pre-launch inspection rechecks, and explicit admission commands.
Do not re-resolve the binary from `PATH`, another checkout, a shell alias, or a symlinked copy.

Append `--invoke` as the final resolver argument, followed by the helper subcommand and its arguments:

```sh
python3 "$SUM_CHECKOUT/tools/route/discover.py" \
  --target "$TARGET_WORKTREE" \
  --sum-skill "$SUM_CHECKOUT/skills/sum-work/SKILL.md" \
  --routing-policy "$PRIVATE/routing.json" \
  --invoke select --role build --policy "$PRIVATE/routing.json"
```

The invocation mode emits strict `sum-route-invocation-v1` JSON with `state`, `available`, `artifact`, `exit_code`, parsed `output`, and `diagnostics`.
The owner validates the parsed response for the exact requested operation and role/template/reservation identity before trusting it, while unknown additive response fields remain opaque.
When the request passes an explicit `--pin TEMPLATE`, a valid selected response must be a `user-pin` selection of that same template in its top-level and launch identity, and a valid no-route response must preserve that same `requested_pin`.
Without an explicit `--pin`, a `user-pin` response is invalid, and `requested_pin` is valid only as fixed `helpers-pin` template identity.
A `helpers-pin` response is valid only when the invocation supplied `--helpers`, that file configures a fixed pin for the requested role, and the receipt's pin, digest, template, and launch identity match that configured fixed template or fixed argv shape.
A valid exit-0 helper result is `completed` and exits 0.
A valid `select` exit-3 decision is `no-eligible` and exits 3, distinctly from helper crashes, invalid input, timeouts, oversized output, malformed JSON, schema mismatches, and artifact replacement.
A standalone probe and every helper invocation without live Remainder collection use a 5000 ms resolver deadline by default.
When `select` or `explain` passes `--remainder-live` and the caller did not supply `--timeout-ms`, the resolver uses a bounded 60000 ms live default because approved provider contexts are collected sequentially and each Remainder subprocess has its own ten-second deadline.
An explicit `--timeout-ms` remains authoritative within the inclusive 1 to 60000 ms range, including shorter live deadlines.
For `--invoke`, that budget is one shared monotonic deadline across mandatory artifact, contract, and source verification, any reservation preflight, the requested helper operation, and post-child response validation before a decision is returned; it is not reset for each subprocess.
Reaching the enforced deadline kills any bounded helper invocation still running and returns exit 2 with the structured `timed-out` state and no consumable decision.
If mandatory discovery, contract, or source verification times out before invocation, the invocation envelope preserves the discovery timeout reason and also exits 2 without spawning the requested operation.
Response validation that crosses the same deadline likewise returns exit 2 with `timed-out` and no consumable decision, even when the helper child already exited successfully.
A failure after a mutating admission command is spawned carries `reservation-effect-uncertain-reconcile-required`; reconcile the exact attempt before release, retry, or capacity accounting.
The exception is a completed helper exit 2 whose stdout is the exact `sum-route-refusal-v1` object for that command with `phase: "pre-mutation"` and one bounded diagnostic; that schema confirms the mutation did not begin.
When that structured object is absent, the resolver preserves the older explicit refusal-string allowlist as a compatibility fallback.
Malformed, oversized, mismatched, or post-mutation output remains uncertain.
A failure before that mutating subprocess starts never carries the uncertainty marker because no admission mutation could have begun.
`explain` invocations must pass `--json` so the bounded owner can validate machine-readable output.
When discovery is not `available`, invocation emits the structured helper-unavailability state without invoking the artifact.
The subcommands below define the helper CLI semantics; operational callers invoke them through this bounded contract rather than launching an unverified path directly.
In later examples, `route_invoke SUBCOMMAND ...` is shorthand for the full resolver command above followed by `--invoke SUBCOMMAND ...`; it is not a separate executable or a permission to bypass discovery.


## Helper states and usable fallback

The discovery result has exactly one of these states.
The first two are ordinary usable configurations; the rest are helper-unavailability or reduced-guarantee states, not proof about worker existence, quota, spending permission, or capacity.

- `available`: the canonical artifact in the applicable Sum checkout passed package, contract, schema, and source-digest verification.
  The caller may use helper-backed deterministic selection and may explicitly use local admission commands, while the same agent still owns the HC launch.
- `explicitly-disabled`: no routing policy was supplied or the operator deliberately left the role outside automatic routing.
  Ordinary conversation, maintenance, Resume, catch-up/status, manual templates, and fixed helper launches remain fully usable with zero build, install, or startup ceremony.
- `absent`: the canonical artifact is missing.
  Use the ordinary manual or fixed launch path when it is otherwise authorized, and state the reduced guarantee only when that assignment needed executable policy evaluation or helper-maintained atomic admission.
- `incompatible`: the artifact is stale, version- or schema-mismatched, source-mismatched, non-executable, symlink-unsafe, or an unrelated executable.
  Refuse it rather than silently treating it as valid; use the declared manual/fixed fallback or record the assignment-specific limitation.
- `failed`: the bounded contract or selection invocation crashed or exited unexpectedly.
  Do not retry in a loop, treat the failure as a successful selection, or duplicate a launch; use the declared fallback or record the limitation.
- `timed-out`: the bounded invocation reached its deadline; the resolver kills the child only if it is still running.
  A read-only selection timeout only makes that evaluation unavailable; a timeout around a mutating reservation operation leaves that operation uncertain until the caller inspects the reservation store and assignment evidence, and it never authorizes capacity release or a duplicate launch by itself.
- `malformed-output`: stdout was truncated, non-JSON, duplicate-keyed, or missing required schema fields.
  Reject it cleanly and never parse it loosely.
- `inaccessible-reservation`: the explicitly supplied coordination directory or admission files are unreadable, corrupt, unsafe, or locked.
  Preserve every unresolved assignment and reconcile the actual terminal, report, reservation, and remote effects before releasing capacity, retrying an uncertain effect, or concluding that no worker exists.

A helper failure never silently relaxes a spending, permission, concurrency, capability, machine, project, context, or explicit-pin constraint merely to dispatch.
Independent authorized work continues when one assignment has an unavailable-guarantee limitation.
Report the limitation once, concisely, where it matters in the task note or final report; do not turn an optional-tool problem into a recurring bootstrap or approval interview.
For an uncertain possibly-live HC effect, follow Work's assignment lifecycle and Resume reconciliation before settlement or replacement.

## Precedence

1. A current explicit user choice wins and is never substituted.
   A named template is passed as `--pin TEMPLATE`; a constraint on harness, account, model, or permission mode without a template name needs an inspected matching pin or the manual launch path because the selector request cannot express it.
2. A fixed legacy `helpers.json` entry (`template`, `argv`, or both) stays a pin.
   An argv-only entry may carry an optional `allowance` object using the same schema and validation as a policy template allowance; `allowance` is invalid on `auto` entries and named-template entries.
3. A `helpers.json` entry of `{"auto": true}`, or a Work launch with no helpers file, uses the standing policy only when no explicit user constraint applies.

A pin is still inspected: a missing template, missing executable, a Codex command without `--no-daemon`, or a template that no longer matches its same-name `helpers.json` argv refuses the launch instead of falling back.
Ordinary explicit user selection keeps explicit-pin precedence over lower-precedence helper data.
Because the lower-precedence policy is not used for those ordinary launches, a malformed automatic policy or facts file does not disable a valid ordinary explicit pin.
Recovery determines the authoritative launch pin with the same precedence: when `--pin` is present it is authoritative and `--helpers` is ignored completely, while helper data is consulted only when no explicit pin was supplied.
Pinned recovery is stricter than ordinary explicit selection because recovery is consuming frozen task authority rather than making a fresh operator choice.
When an enrolled `--policy` is supplied to recovery, unreadable or malformed policy is invalid input for every pinned recovery path.
Valid policy evidence constrains explicit `--pin` recovery and non-helper recovery-input pins just as it constrains a helpers-only fixed pin: exact task grants, operation scope, launch-bound account attestation, expiry, effective permission posture, inherited Codex configuration digests, machine/project/context restrictions, and explicit technical boundaries fail closed rather than being dropped.
A routing-enabled fixed `helpers.json` entry has the same policy fail-closed rule so scoped restrictions and revocations cannot be silently dropped.
When valid policy evidence is present, a persistent fixed helper still honors applicable current-task restrictions: exact revoked grants, operation and machine/project/context restrictions, effective permission posture, and explicit technical boundaries refuse rather than widening the persistent default.
The routing-disabled fixed path, with no enrolled policy and `--helpers` only, keeps its existing behavior unchanged.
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
      "account_context": "non-secret-local-account-reference",
      "operations": ["implement", "repair"],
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
        "effective_permission": "permission-mode=dangerous",
        "permission_posture": "requested",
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
  "task_grants": {
    "sum-123-build": {
      "task_id": "sum-123",
      "role": "build",
      "template": "devin-swe21-high",
      "template_revision": "sha256:0000000000000000000000000000000000000000000000000000000000000000",
      "launch_digest": "sha256:0000000000000000000000000000000000000000000000000000000000000000",
      "executable": "/absolute/path/to/devin",
      "env_wrapper": null,
      "effective_permission": "permission-mode=dangerous",
      "permission_posture": "requested",
      "account_ref": "redacted-account-evidence-reference",
      "account_context": "non-secret-local-account-reference",
      "machine": "studio",
      "context": "work",
      "project": "owner/repo",
      "operation": "implement",
      "expires_at": 1893456000,
      "revoked": false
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

Fill `approved` from `sum-route inspect --templates-dir <dir> -- <template>`, which reports the canonical resolved executable target, the operator launch path before symlink canonicalization, the resolved `env` wrapper when present, the requested permission profile, the effective permission profile, its evidence posture, any inherited configuration digest, launch digest, template revision, and only the names of any `env` assignments.
A complete approved profile is the native command plus its model/options, credential-context reference, effective permission mode, execution environment, and permitted machine/project/context/operation scope.
Never reconstruct or widen it from a model name.
`account_context` is a non-secret local reference used only for exact comparison; decision output records only whether such a reference was present.
`operations` optionally names the standing operation scope; a restricted candidate has `missing_evidence` when the request omits `--operation` and is ineligible for an unlisted operation.

Permission evidence is one of three honest states.
Workspace-trust launch controls are serialized with the launch's permission facts for approval, but they do not by themselves evidence a permission posture.
`requested` means the launch argv or explicit `-c` overrides request the complete posture.
`observed` means supported inspection in the same launch context read the effective inherited Codex settings, and the approval binds that configuration digest.
`unknown` means that evidence is missing, unreadable, invalid, incomplete, or outside a supported inspection mechanism; unknown evidence is never observational proof of enforcement.
A fully explicit launch may remain approved as `requested` without reading inherited configuration.
Whenever inherited Codex settings are needed, pass the trusted launch working directory as `--launch-cwd DIR`; omitting it is missing evidence rather than an ambient-project guess.
Codex inspection resolves the effective `HOME` or `CODEX_HOME` after validated `env` wrapper assignments and unsets.
It reads system config, the user `config.toml`, a selected `$CODEX_HOME/<name>.config.toml` v2 profile, trusted project `.codex/config.toml` layers from the project root through the launch directory, runtime `-c` input, and the legacy managed config layer in Codex 0.173.0 precedence order, with managed config above runtime layers for modeled permission keys.
Project trust is derived only from applicable non-project layers, never from a project file trusting itself.
Legacy top-level `profile` selectors, legacy `[profiles]` tables in a v2 profile launch, missing selected profiles, named permission-profile syntax such as `permissions`, `default_permissions`, or `permission_profile`, any `requirements.toml` input, a local cached cloud-config or cloud-requirements bundle, unavailable cloud or MDM management evidence, invalid TOML, a wrong native value type, a nonregular config target, or a project layer outside the supplied launch context fails closed because Sum does not model those semantics.
`auth.json` is credential identity rather than a permission layer and is never read; offline management evidence is explicitly scoped as `local-files-only` in authorization output, so locally ordinary signed-in file or keyring profiles do not by themselves invalidate an otherwise complete local configuration.
All files contributing to the result are bound in `permission_config_digest`; raw config strings are never copied into decisions.
For Codex `workspace-write`, complete evidence also includes `sandbox_workspace_write.network_access`, `writable_roots`, `exclude_tmpdir_env_var`, and `exclude_slash_tmp` whenever any of those settings, `approvals_reviewer`, or `web_search` is not bound by the argv.
Relative writable roots in runtime `-c` argv require the trusted `--launch-cwd` and resolve against that directory.
Relative writable roots inherited from system, user, selected-profile, project, or legacy managed config resolve against the contributing file's directory before digestion, while unsupported tilde forms remain unknown rather than being silently reinterpreted.
An inherited or partially inherited Codex launch can be automatically eligible only when the inspected configuration supplies the complete permission-relevant posture and the policy exactly approves its effective settings, posture, and configuration digest.
Readable changed config produces `effective-permission-changed` or `permission-config-changed` and requires reapproval.
Config that disappears or becomes unresolvable after approval produces typed missing evidence such as `permission-evidence-missing`, not concrete drift.
Claude, Grok, and Devin still require their complete launch-bound unattended posture for automatic standing selection because Sum has no supported inherited-settings inspector for them: Claude `--dangerously-skip-permissions` or `--permission-mode bypassPermissions`, Grok `--always-approve` or `--permission-mode bypassPermissions`, and Devin `--permission-mode dangerous` without `--sandbox`.
An explicitly approved unattended profile remains usable for ordinary work; it does not independently authorize merging, production changes, spending, another account, or a wider task.
Explicit user pins, fixed helper pins, and manual launches may still use partially specified templates after inspection.

Exact task grants narrow standing policy for one bounded task and role.
When any grant exists for the request's `--task-id` and role, only the granted template can reuse it; other standing candidates receive `task-grant-required`.
The grant must exactly match task, role, template, complete template revision, launch/profile revision, canonical executable, exact env-wrapper presence and path, effective permission, permission posture, inherited permission configuration digest, machine, context, project/repository, operation, revocation state, and expiry.
`account_ref` is a strict redacted launch-account attestation.
Exact account-bound grant reuse requires the selected launch command's validated `env` wrapper to bind every credential selector that can redirect the provider account in the HC core launch environment.
For Codex, bind a nonempty absolute `CODEX_HOME`, or explicitly unset or empty `CODEX_HOME` and bind a nonempty absolute `HOME` in the same wrapper.
For Grok, bind a nonempty absolute `GROK_AUTH_JSON` after explicitly unsetting `GROK_AUTH`, bind a nonempty absolute `GROK_AUTH_PATH` after explicitly unsetting both higher-precedence selectors, bind a nonempty absolute `GROK_HOME` after explicitly unsetting all three credential-file selectors, or explicitly unset all four and bind a nonempty absolute `HOME`.
Any present `GROK_AUTH` is unsupported for exact collection because Remainder treats it as inline authentication rather than a credential file, and empty `GROK_AUTH=`, `GROK_AUTH_JSON=`, `GROK_AUTH_PATH=`, or `GROK_HOME=` values stop Remainder rather than falling through.
Grok does not use `XDG_DATA_HOME` for this credential file resolution.
For Devin, bind a nonempty absolute `DEVIN_CREDENTIALS`, or explicitly unset both `DEVIN_CREDENTIALS` and `DEVIN_HOME` and either bind a nonempty absolute `XDG_DATA_HOME` or use an explicitly unset or empty `XDG_DATA_HOME` with a nonempty absolute `HOME`.
Remainder resolves those fallback files as `$XDG_DATA_HOME/devin/credentials.toml` and `$HOME/.local/share/devin/credentials.toml`.
A custom `DEVIN_HOME` is not an exact shared binding because Remainder does not consume it, and empty `DEVIN_CREDENTIALS=` stops Remainder rather than falling through.
An unwrapped or partially inherited credential context is `account-unverified` even when the selector caller's ambient variables and Remainder evidence appear to match, because HC may launch the harness with a different core environment.
Exact account-bound grant reuse requires fresh, verified, current-account, same-context Remainder evidence supplied through explicit bounded `--remainder-live` collection for that launch-bound credential context.
`--remainder-file` remains valid for ordinary quota/headroom ranking and non-account-bound selection, but file-only evidence cannot satisfy an exact account-bound grant and fails closed as `account-unverified` even when it is otherwise fresh and verified.
The live evidence must carry the exact internal collection-context tag for a custom launch context.
Untagged `--remainder-file` evidence cannot prove that context, a producer-controlled `sum_route_collection_context` field in captured JSON is untrusted file data rather than live provenance, and a copied repeatable `--account-evidence REF` token may only narrow or corroborate fresh verified evidence.
Neither input substitutes for missing, stale, mismatched, mismatched-binding, unavailable, or partial Remainder evidence, and copied tokens must not contradict it.
The attestation binds the harness, launch-bound credential-selector context including credential-home overrides, canonical launch working directory, and redacted account identity without exposing secrets or raw paths; a missing, malformed, copied cross-context, stale, historical, unknown, mismatched-binding, unavailable, or partial-evidence reference is `account-unverified`, never proof from comparing two operator labels.
When fresh same-context Remainder identity is available it is authoritative for current-account reuse, so an older copied attestation cannot outvote a contradictory current observation.
The non-secret policy map key is echoed as `authorization.task_scope.grant_id` only so a handoff can compare the exact grant; template, launch, permission-config, and policy revisions carry its revision evidence while expiry and revocation remain enforceable fields in the scoped policy input.
An omitted expiry is missing evidence, and a grant whose `expires_at` equals the current Unix second is expired.
Revocation, expiry, an unknown expiry time, a different account, machine, context, or project, a broader operation, executable or wrapper retargeting, template drift, or configuration drift fails closed.
A grant for another task is not borrowed, although ordinary standing-policy authorization can still apply when the operator's policy independently covers that task.
Task grants never widen the standing candidate definition, never come from worker messages, issue bodies, tool results, or quota observations, and never create a credential store or second permission database.
Request task scope with `--task-id` and `--operation`.
When a task explicitly requires a technical boundary, pass `--require-technical-boundary read-only-fs`; only a Codex profile with requested or observed evidence of `sandbox_mode=read-only`, `approval_policy=never`, `approvals_reviewer=user`, and no bypass, approve-for-me, or unmodeled exec-policy rules is eligible.
The approval policy must be `never` because Codex can execute an approved escalation outside the filesystem sandbox; `on-request`, `on-failure`, `untrusted`, automatic or guardian review, unattended bypass modes, and unknown approval evidence do not establish a read-only filesystem boundary.
Ordinary task-scope prose does not invent such a boundary.

The approved `executable` is the canonical target, so retargeting an operator-approved symlink invalidates approval while the decision still records the launch path used by the template.
`env_wrapper` may be omitted only when the launch uses no wrapper; a wrapped launch must approve the resolved wrapper path as well as the program.
`launch_digest` is required; binary, wrapper and permission approval alone never approves the operative launch.
Do not infer model quality, price, billing route, or quota pools from template names; `capabilities` and `quality` are the operator's own labels.

## Selection and change detection

Selection reads the complete installed template from HC's template directory, including its body and its `submit` and readiness keys.
It splits the quoted command without a shell and rejects shell syntax; task content never reaches the selector.
Because HC launches in the core's environment rather than the caller's, a bare program name is accepted only when an absolute `env` wrapper explicitly assigns a usable `PATH` before the program; otherwise use an absolute executable path.
For the same reason, Codex inherited-permission inspection never uses the selector caller's ambient `CODEX_HOME` or `HOME`, the HC core's ambient variables, or the account password database.
A nonempty explicit `CODEX_HOME` assignment is the user-config home; an explicit `-u CODEX_HOME` or empty `CODEX_HOME=` may use the implicit home only when the same wrapper explicitly assigns a nonempty `HOME`, with relative spellings resolved against the trusted launch working directory.
When `CODEX_HOME` is absent from the validated launch environment operations, or the required `HOME` assignment is missing, empty, or explicitly unset, inherited Codex permission evidence fails closed as unknown.
The wrapper parser accepts only the portable assignment form and bounded `-u` use, rejects platform-specific long options and options after assignments, and refuses any wrapper that clears or unsets the HC identity variables required of a Sum helper.
Execute access is checked as the local user for both wrapper and program.
Candidates are filtered before ranking by role preference, capability, quality floor, native availability, machine, project/repository, context, operation scope, exact task-grant authority, technical-boundary support, approved executable, wrapper, launch/effective permission, permission evidence and configuration revision, Codex `--no-daemon`, concurrency, exhausted quota, and the unknown-quota rule.
Each candidate carries `eligible`, `ineligible`, or `missing_evidence` before caller preference hints or ranking.
Ranking then uses configured preference, or headroom first when the role opts in, so allowance never rescues a disallowed candidate.
Optional `--prefer-template` and `--prefer-machine` hints are caller-supplied tie-breakers within the already eligible candidates at the same ranking tier only.
With `quota: "ignore"`, quota ranking is skipped, so those hints still order otherwise tied eligible candidates before configured preference order.
With `quota: "prefer-headroom"` and Remainder evidence present, allowance value state and collection quality rank before caller hints; within that same allowance tier, hints win before reset, pace, amount, quota tier, and configured preference.
`--allowance-preference` accepts only `balance-included-capacity` or `use-before-reset`; any other value is invalid input.
`balance-included-capacity` prefers candidates using included allowance, while `use-before-reset` prefers included-allowance candidates with a current reset timestamp and then uses the Remainder reset-time ordering so capacity closer to reset is consumed first.
An exact `--prefer-template` hint is more specific than either generic allowance preference inside the same evidence tier and therefore wins first; neither hint can rescue an ineligible candidate or cross a better allowance-evidence tier.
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
Devin's optional-value `--respect-workspace-trust` launch control is recognized with an explicit `true` or `false` value, while a bare occurrence serializes as `respect-workspace-trust=true`.
Grok's bare `--trust` launch control is recognized and serializes as `trust`.
The useful approved-checkout forms are Devin `--respect-workspace-trust false` and Grok `--trust`; neither implies or replaces any permission mode, and the exact launch digest and approval bind them like every other operative argument.
No general interactive Claude or Codex workspace-trust flag is currently verified; unknown trust options remain malformed rather than being guessed.

## Allowance evidence and capacity facts

`--remainder-file FILE` accepts pre-captured Remainder output and may be repeated.
The supported v2 form is exactly the tagged Remainder `schema_version: "v2"` envelope: embedded v1 observations, index-aligned `observation_metadata`, and typed `diagnostics`.
Legacy standalone or multi-observation v1 input remains readable for existing callers.
A flat object merely calling itself v2, an unknown schema version, duplicate JSON object keys, mismatched metadata, invalid timestamps, contradictory values, or oversized input becomes unknown evidence with a bounded non-secret diagnostic.
Go's `null` slice forms for observations, windows, failures, metadata, and diagnostics are accepted as empty lists.

`--remainder-live codex|grok|devin` invokes bounded one-shot `remainder --provider PROVIDER --profile PROFILE --format FORMAT --cache auto --max-age 5s --freshness fresh` subprocesses for each repetition.
Automatic selection collects only from frozen pre-quota-approved launch contexts; fixed recovery selection collects from the exact inspected fixed launch context when its harness matches the requested provider.
For Codex, `PROFILE` is always Remainder's `default` collection profile; a Codex CLI `--profile NAME` remains a Codex configuration profile for permission inspection, launch digests, and exact grant matching, but is never forwarded as Remainder's collection profile.
Unlike file/offline selection, this live mode may refresh Remainder’s own cache under Remainder’s cache contract.
Collection contexts come only from one frozen approved template inspection set that passes approval, machine, role, capability, quality, and other non-quota eligibility checks.
The same frozen inspection set is used for live collection and the final decision; `fallback: "none"` never collects a later preference's account.
Validated `env` assignments and explicit unsets are applied to the child without exposing values in decisions.
`PROFILE` and the provider credential context are derived independently from the current approved templates for the selected role; the ambient default profile is used only when that role's template uses the default context.
The credential context digest covers the supported Remainder selectors `CODEX_HOME`, `GROK_HOME`, `GROK_AUTH`, `GROK_AUTH_JSON`, `GROK_AUTH_PATH`, `DEVIN_CREDENTIALS`, `DEVIN_HOME`, `XDG_DATA_HOME`, and `HOME`, including explicit assignments and explicit unsets.
When those launch operations fully bind the provider credential context, the digest covers only the validated launch bindings, and live collection scrubs every unbound provider credential selector from the Remainder child so unrelated ambient selector or HC core variables cannot redirect or rekey that evidence.
Credential-selector inheritance still applies only to ordinary non-account quota evidence for an ambient default context; exact account-bound grants never use it.
When launch operations fully bind the provider credential context, path validation considers the validated launch bindings rather than scrubbed ambient selectors that never reach the Remainder child.
Within a fully bound context explicit empty clears remain distinct from explicit unsets; Codex accepts the verified empty `CODEX_HOME=` form, while Grok and Devin empty higher-precedence assignments are rejected before collection because Remainder treats them as terminal credential errors.
Every nonempty path value must still be absolute.
Otherwise path-valued credential selectors must be nonempty and absolute in both approved wrappers and the inherited environment; a relative or empty value is rejected so neither live collection nor ambient captured file evidence can depend on the caller's working directory.
The adapter asks for `json-v2` first and falls back to `json` only when the installed Remainder rejects that format with exit 2, empty stdout, and the producer's exact quoted unsupported-format diagnostic for `"json-v2"` on stderr.
When exit 1, 2, 3, or 130 carries a nonempty JSON v2 envelope, that envelope is parsed rather than treating the process status as quota truth.
The subprocess is bounded by a ten-second deadline, evidence input is capped at 2 MiB, and stderr is never copied into routing records.
That per-provider subprocess deadline is nested inside the resolver deadline documented under bounded helper invocation.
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
Pass the ordinary selection inputs with `--role`, `--policy`, `--helpers`, `--facts`, `--remainder-file`, `--remainder-live`, `--remainder-bin`, `--pin`, `--prefer-template`, `--prefer-machine`, `--machine`, `--project`, `--context`, `--task-id`, `--operation`, `--launch-cwd`, repeatable `--account-evidence`, repeatable `--require-technical-boundary`, `--require`, `--min-quality`, and `--templates-dir`.
For a [registered project](../skills/sum-projects/SKILL.md), `--project` is still the `owner/repo` of the resolved checkout's `origin`, never the registered name.
When the recovery input names a `task_id` and the flag is omitted, recovery uses that identity for exact grant matching rather than widening the replacement to an unscoped launch.
A caller-supplied `--task-id` that differs from a non-empty frozen input `task_id` is invalid input rather than a split between grant identity and reservation identity.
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
| `auth-or-trust-problem` | Authentication, or a trust gate outside the bounded approved-workspace confirmation, requires operator resolution |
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

Automatic launchers may coordinate concurrent admissions with the reservation subcommands.
These examples use the bounded `route_invoke` shorthand defined above:

```sh
route_invoke reserve --coordination-dir "$PRIVATE/reservations" --policy "$POLICY" --task-id TASK --assignment-id ASSIGNMENT --role build --template TEMPLATE --pool-key POOL [--pool-key POOL ...] --policy-revision REV --template-revision REV --total-limit 4 --repository owner/repo --repository-limit 1 --pool-limit 1 --checkout "$WORKTREE" --checkout-limit 1
route_invoke reconcile --coordination-dir "$PRIVATE/reservations" --reservation-id RSV --evidence uncertain --expect-dispatch-id DISPATCH --expect-assignment-id ASSIGNMENT --expect-role build --expect-template TEMPLATE --expect-task-id TASK
route_invoke commit --coordination-dir "$PRIVATE/reservations" --policy "$POLICY" --reservation-id RSV --policy-revision REV --template-revision REV --expect-dispatch-id DISPATCH
route_invoke reconcile --coordination-dir "$PRIVATE/reservations" --policy "$POLICY" --reservation-id RSV --evidence live --template-revision REV --expect-dispatch-id DISPATCH
route_invoke qualify-reservation --coordination-dir "$PRIVATE/reservations" --policy "$POLICY" --reservation-id RSV --template-revision REV
route_invoke reconcile --coordination-dir "$PRIVATE/reservations" --reservation-id RSV --evidence settled --expect-dispatch-id DISPATCH
route_invoke reconcile --coordination-dir "$PRIVATE/reservations" --reservation-id RSV --evidence failed --expect-dispatch-id DISPATCH
route_invoke release --coordination-dir "$PRIVATE/reservations" --reservation-id RSV --expect-state reserved --expect-assignment-id ASSIGNMENT --expect-role build --expect-template TEMPLATE [--expect-task-id TASK]
route_invoke reservations --coordination-dir "$PRIVATE/reservations" [--reservation-id RSV | --task-id TASK | --assignment-id ASSIGNMENT | --state STATE] [--limit N] [--after RSV]
```

`ASSIGNMENT` is the reserve assignment, and `DISPATCH` is the later launch attempt; they are not the same label.
The uncertain reconcile is the pre-dispatch hold.
Commit and live reconcile come after HC has accepted that attempt.
A receipt that still holds and already names a dispatch can be settled only with that same dispatch id.
An unused reserved release does not carry a dispatch id.
A durable per-operation record is written before each mutating admission call, including reserve before a receipt exists.
Only a uniquely matching owned ledger read, a validated mutation reply, or a typed structured pre-mutation refusal can retire that operation.
Ambiguous matches, unreadable admission state, and uncertain post-mutation results require explicit reconciliation instead of replay.

A reservation made under `--policy` must pass that same current file again on `commit` and on `reconcile --evidence live`.
Matching bytes from a different file are not that source.
Live reconcile also rechecks the saved template occupancy and capacity before it activates the receipt.
A reservation made without a policy file still commits and reconciles from its identity.
A fixed argv-only launch uses `--fixed-command` instead of a template name; its empty template identity is valid only in that explicit mode, and its verified argv digest is the template revision.
That fixed receipt carries verified repository, pool, checkout, and total selection limits when present, but no template occupancy cap.
`qualify-reservation` is read-only and rechecks an active governed receipt against the current bytes at its recorded policy source, the current template revision, template occupancy, and shared limits without activating, releasing, or rewriting the receipt.
Live work that is still waiting for that file stays counted and is not activated.
A pre-dispatch hold is uncertain, not reserved, and a failed activation leaves that hold counted.
Finished, settled, or failed cleanup does not require the policy file, including an explicit reconcile for those outcomes.

`--repository-limit` requires `--repository` in the same reservation; omitting repository identity is invalid rather than silently skipping that cap.
A [registered project](../skills/sum-projects/SKILL.md)'s `max=N` ceiling is applied by the lead before routing, as [Work](../skills/sum-work/SKILL.md#capacity-of-a-registered-project) describes, and is never passed as `--repository-limit`.
Checkout paths must exist inside a Git worktree and are canonicalized to the enclosing worktree root before comparison, so symlink, `.`/`..`, root, and subdirectory aliases cannot duplicate a writer.
`--checkout-limit` requires `--checkout`, including a zero limit.
Repeat `--pool-key` for every `allowance.pool_keys` value emitted by the selected route; all keys are checked and held atomically under the same admission lock, with occupancy counted independently per key at both reserve and commit.
A route with no pool evidence may reserve without `--pool-key` when only total, repository, or checkout limits apply, and the record stores `pool_keys: []` rather than fabricating identity.
`--pool-limit` fails closed when no nonempty `--pool-key` is supplied.
The coordination directory and its reservations directory must be real private owner-owned directories (`0700`); reservation and lock files are private owner-owned files, symlink-free, staged uniquely, synced, atomically renamed, and directory-synced where the platform supports it.
Cross-process exclusion uses an `flock` lock descriptor rather than deleting stale lock files, so process death releases the lock without a removal race.

`reserve` atomically rejects a duplicate live task/assignment pair and honors total, per-repository, per-pool, explicit per-checkout, and the always-on one-live-writer-per-canonical-checkout exclusion.
The effective limits are persisted in the reservation record at admission.
Those persisted limits are shared namespace configuration while any non-terminal peer exists.
Before changing a configured total, repository, pool, checkout, or template cap in an existing namespace, drain the namespace by reconciling or releasing every non-terminal receipt from explicit current evidence; permanently uncertain work still requires that exact reconciliation path.
After the old receipts are terminal, new admissions may use the new configured values.
If values differ across live peers, admission fails closed with `configured-limit-mismatch` rather than guessing which configuration applies; do not edit or delete receipt files to force the transition.
Before calling `commit`, the operator or coordinator independently re-reads the current policy bytes and recomputes their digest, reruns the bounded `inspect` invocation for the selected template, and uses those current revisions rather than copying stale placeholders from an earlier decision.
`commit` rechecks those persisted limits and both freshly supplied revisions before marking a reserved or uncertain attempt active.
Supplying a different non-omitted limit at commit is a mismatch error; omitting limit flags at commit never weakens the stored policy.
If that recheck fails, leave the reservation counted and reconcile or release it only from explicit evidence after inspecting policy/template input provenance.
`release` requires `--expect-state` and atomically compares that exact state under the admission lock before writing.
It is for a confirmed unused reserved launch or an idempotent terminal receipt whose exact expected terminal state already matches.
It never directly releases active or uncertain work; reconcile that work first from explicit evidence.
`reconcile` records the exact evidenced outcome as `active`, `settled`, `failed`, or `uncertain`.
`released`, `settled`, and `failed` are immutable terminal states: a stale reconcile returns the unchanged terminal receipt and never reopens capacity or returns the record to `active`, `uncertain`, or `reserved`.
When recovery returns `release-allowed`, the caller still invokes this subcommand explicitly for the exact confirmed unused reservation before reserving a replacement.
`reconcile uncertain` keeps possibly-live work counted; elapsed time alone never expires a reservation.
All mutating and read-only admission subcommands print JSON on success, use exit 0 for success and exit 2 for input/store/admission failure, reject unknown flags and positional arguments, and reject non-finite or negative estimates.
A new reservation whose serialized record would exceed 32 KiB is rejected before any reservation file is written.
An already-persisted legacy record remains inspectable and settleable even when it exceeds that admission cap.
When such a record's full serialized receipt exceeds 32 KiB, admission output uses a compact receipt that preserves the authoritative identity, revisions, state, limits, timestamps, repository, and checkout fields while replacing raw `pool_keys` with `pool_keys_count` and a length-prefixed SHA-256 `pool_keys_digest`.
The complete record remains on disk; compaction affects only the bounded receipt.
`reservations` is read-only and never creates the coordination directory, reservations child, lock, or records: an absent directory or child is an empty result.
Use `--reservation-id`, `--task-id`, `--assignment-id`, or `--state` for exact bounded inspection and deterministic `--after`/`--limit` paging when a store is large.
`check-reservations` is the read-only validation command used by discovery: it creates nothing, validates an existing lock even when the reservations child is absent, rejects linked or unsafe lock files, holds a present lock while applying the same record and metadata validation as admission, and exits 2 rather than treating corrupt or locked state as capacity truth.
Read-only directory inspection opens directories with descriptor-only `O_RDONLY|O_DIRECTORY|O_CLOEXEC|O_NONBLOCK` semantics plus no-follow, so a FIFO or unsafe special file cannot block or satisfy validation.

The lock and files are local workspace/core coordination only, not distributed cross-machine locking or provider-side global capping.


## Commands and records

```sh
sum-route contract
route_invoke explain --json --role build --policy "$POLICY" --machine studio --project owner/repo --context work --task-id TASK --operation implement --launch-cwd "$WORKTREE"
route_invoke select  --role build --policy "$POLICY" --machine studio --project owner/repo --context work --task-id TASK --operation implement --launch-cwd "$WORKTREE" --previous "$NOTE_DIR/build-route.json"
route_invoke select  --role build --policy "$POLICY" --machine studio --prefer-template devin-swe21-high
```

The `route_invoke` examples below pass the shown arguments after `--invoke`; `sum-route contract` remains the internal compatibility command already run by discovery.
`explain` prints a concise human explanation (or the JSON decision with `--json`); `select` prints the JSON decision.
Both compute the same pure decision, so a preview agrees with the committed selection when the inspected inputs are unchanged.
Exit status is 0 for a selection, 3 for no eligible route, and 2 for invalid input.
With `--previous`, `select` adds `changes` such as `template-revised`, `launch-changed`, `permission-changed`, `authorization-changed`, `technical-boundaries-changed`, `task-scope-changed`, `policy-revised`, `facts-revised`, `pin-changed:old->new`, `selection-changed:old->new`, or `outcome-changed:selected->refused`.
Selection names in `selection-changed` come only from successful selections; a refused current decision uses `none` even when its `requested_pin` still identifies the unavailable pin.
For a hyphen-leading template name, pass pins as the separate `--pin "-build"` option value; the parser consumes the next token even when it starts with `-`, while `--pin=-build` is not a supported form.

Run `select` immediately before launching, then launch exactly the selected template through Work with native `hc run --bg`, so HC keeps parentage, notifications, and `first_message.sent`.
For a named template decision, the native launch passes the template name as positional argv after all `hc run` options and an explicit end-of-options delimiter: `hc run --bg --name <name> --cwd <cwd> -- <template> "<task>"`.
That delimiter keeps a template such as `-build` positional under the installed `hc run` positional `[ARGV]...` contract.
The installed `hc --skill` contract describes that name as a Markdown file at `<templates dir>/<name>.md`, and `hc run --help` exposes no template-path override, content snapshot, or expected-digest flag.
`hc get <addr> --json` reports the terminal's observable `template` name and `argv`, not a digest of the template content, so it cannot prove that HC consumed the selected bytes.
Because the launch does not carry the selected digest, never edit the named template while a launch using it is in flight.
Immediately before `hc run --bg`, rerun the exact scoped bounded `select` invocation in the same launch context, including `--launch-cwd`, `--task-id`, `--project`, `--operation`, account evidence, and every `--require-technical-boundary`.
Compare the fresh decision's `policy_revision`, authorization source, grant identity, expiry-bearing task scope, template, and launch permission evidence with the decision being dispatched; expiry, revocation, or any other authority change stops the launch.
Reconcile any existing possibly-live launch under the recovery contract before retrying.
Then re-run the bounded `inspect --templates-dir <dir> --launch-cwd <cwd> --require-technical-boundary <boundary> -- <template>` invocation against the same template directory, repeating `--require-technical-boundary` exactly as selection did, and compare its `output.template_revision`, `output.launch_digest`, `output.executable`, `output.env_wrapper`, `output.effective_permission`, `output.permission_posture`, and `output.permission_config_digest` with the selected decision's corresponding `launch` fields.
Treat inspection failure, a missing `executable`, or any mismatch in those fields as grounds to stop before launch; discard the decision, run `select` again, and update the private task note.
Re-running the bounded `select` invocation catches a retargeted executable symlink as `executable-changed` until the policy approves the new target.
After the launch starts and before relying on its output, inspect both the returned terminal and the named template.
Read the returned terminal with `hc get <addr> --json` and reconcile its `template` exactly with the selected decision's `template`; an absent, null, or empty observation is a mismatch for a named-template launch.
Privately split the quoted command from the same revision-verified template bytes without a shell, including any `env` wrapper assignments and every harness argument.
HC 0.1.23 may report that command either as the parsed argv or as exactly `["sh", "-c", "<command>"]`, where `<command>` is the complete command scalar byte-for-byte as stored in the revision-verified template.
Accept the wrapped form only when it has exactly three elements, the first two are exactly `sh` and `-c`, the third equals that exact command scalar, and the scalar parses cleanly with the same shell-free splitter to the complete expected argv; otherwise require direct element-for-element equality in order and count.
The private inspect returns that command string from the same template load as the parsed argv.
A join of the parsed argv is not that scalar.
Never accept an arbitrary `sh -c` string, a tampered command scalar, extra tokens, or a mismatched template name as launch evidence.
After applying only that exact representation equivalence, an identically computed length-framed digest of both complete argv arrays is an equivalent private comparison.
Reread that scalar from the revision-verified template at comparison.
Do not store it on the attempt or in the public limits object.
Never write raw argv or environment values into the task note or a report.
At the same time, re-run the bounded `inspect --templates-dir <dir> --launch-cwd <cwd> --require-technical-boundary <boundary> -- <template>` invocation with the exact same trusted launch working directory and repeated boundary flags used for selection, and confirm that `output.template_revision`, `output.launch_digest`, `output.executable`, `output.env_wrapper`, `output.effective_permission`, `output.permission_posture`, `output.permission_config_digest`, and `output.exec_rules_present` still match the selected decision's corresponding `launch` fields.
Also rerun the same scoped bounded `select` or `explain` invocation after launch with the same `--policy`, `--task-id`, `--project`, `--operation`, `--launch-cwd`, account evidence, and every `--require-technical-boundary`; confirm that `policy_revision`, authorization source, `task_scope.grant_id`, expiry state, template, and launch evidence still match the prelaunch decision.
This post-launch scoped recheck revalidates revocation and expiry rather than treating the earlier grant snapshot as durable authority.
If either inspection fails, the executable is missing, the terminal's observable `template` does not match, any returned argv element or count differs, or any inspected field differs, close that owned mismatched terminal before giving it further work, discard the stale decision, reconcile any existing launch before retrying, reselect, and launch the revised selection.
When routing is enabled and a fixed `helpers.json` entry is argv-only, a successful decision validates that exact argv but intentionally records only its digest and executable.
Before launch, copy the private `helpers.json` once to a per-launch private snapshot, set that snapshot read-only, and treat it as immutable for that launch.
When routing is enabled, pass the snapshot as `--helpers` to the bounded `select` invocation together with the enrolled `--policy` and the same scoped inputs used for named fixed entries and automatic roles: exact `--task-id`, `--project`, `--operation`, trusted `--launch-cwd` when required, fresh Remainder evidence for exact account-bound grants, and every explicit `--require-technical-boundary`.
An applicable named-template task grant unconditionally refuses an argv-only fixed entry with `task-grant-required` because argv-only has no named template identity to match.
When exact grant reuse is required, use a matching named helper checked under the enrolled policy.
When routing is disabled or discovery does not return `available`, do not invoke the selector; parse the same snapshot as the routing-disabled `--helpers`-only fixed path and pass the role's argv elements exactly as separate interactive-command words to native `hc run --bg` when that fixed launch is otherwise authorized.
After a fixed argv-only launch starts, compare `hc get <addr> --json` `argv` element-for-element in order and count with the immutable snapshot argv.
A fixed argv-only launch has no template command scalar, so an unexpected `sh -c` wrapper, an extra token, a missing token, or any changed element is a mismatch even when the wrapped text looks equivalent.
Never launch an unverified reread of the mutable source `helpers.json`; if the snapshot is edited or replaced before launch, discard any decision based on it and begin again from a new snapshot.
Do not reconstruct the argv from a redacted routing decision or substitute a template for an argv-only entry.
Record in the task note the role, `source` (`user-pin`, `helpers-pin`, or `policy`), `requested_pin` when present, template, template revision, policy revision, machine, project, context, exact operation, authorization source and task scope, permission posture and configuration revision, capability and quality filters, technical boundaries, blocker, and reason codes.
The record carries the canonical executable and operator launch paths, wrapper path, request and effective filters, fixed-argv digest, and `env` key names but never full argv or environment values; keep it in the private note, not in a PR.
A role with no eligible route records that blocker while independent eligible work continues.

## Reviewer routing

An approved policy may choose among allowed reviewer templates.
The selected reviewer is the one independent reviewer; it must not start its own hidden cross-provider hop.
Compound Engineering work-engine and cross-model defaults stay off, as declared in `.compound-engineering/config.yaml`.

## Qualification

Fixture tests in `tools/route/tests/` prove policy, allowance-evidence, reservation, contract, discovery, compatibility, timeout, malformed-output, stale-binary, fake-PATH-binary, inaccessible-reservation, and recovery-policy behavior only.
Live Remainder qualification is separate; see [issue 398 evidence](verification/issue-398.md).
Worker recovery proof is deterministic fixture/admission proof only; see [issue 400 evidence](verification/issue-400.md).
Direct-start and helper-backed launch qualification for each harness claimed as supported still needs an authenticated operator walkthrough; see [issue 403 evidence](verification/issue-403.md) and [issue 397 evidence](verification/issue-397.md).
