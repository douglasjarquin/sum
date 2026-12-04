# Template routing

`sum-route` is an optional, short-lived helper that chooses an approved HC template for a native assignment and explains the choice.
It lives in `tools/route/` as a small Rust library with a command interface.
HC still owns terminals, launches, and messages; [Work](../skills/sum-work/SKILL.md) and the [factory helper launch](../skills/sum-project-factory/references/operations.md#helper-launch) still own the assignment lifecycle.
The helper never launches, consumes a model turn, or reads provider credentials.
`contract` and `inspect` are read-only and side-effect-free.
`explain` and `select` write nothing and never maintain admission state; with file or offline inputs they are read-only and side-effect-free, while an explicit `--remainder-live` request invokes Remainder and may refresh Remainder's own cache under its contract.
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
A `--routing-policy` argument is the explicit opt-in used by the probe; omitting it returns `explicitly-disabled` without invoking the helper.
When the caller intends to use explicit local admission for the assignment, also pass that caller-owned directory as `--coordination-dir` so the probe can classify unreadable, unsafe, corrupt, or locked admission state without creating or modifying it.
A not-yet-created coordination directory below a writable parent is compatible because the explicit mutating admission command is responsible for creating it with private permissions; an existing unsafe or unreadable path is not compatible.
The read-only probe delegates existing admission validation to the same Rust admission implementation through `sum-route check-reservations`, uses no-follow descriptor checks, and never creates the coordination directory, reservations directory, lock, or reservation files.
Invalid resolver input exits 2 with a usage error rather than being misreported as a helper state.

`sum-route contract` is itself side-effect-free and prints `sum-route-contract-v1` JSON with the package version, CLI contract version, output schema version, decision and reservation schema identifiers, and a deterministic source digest.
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
The required contract fields are `schema`, `package`, `package_version`, `cli_contract_version`, `output_schema_version`, `decision_schema`, `reservation_schema`, `source_digest_algorithm`, and `source_digest`.
The required discovery fields are `schema`, `target`, `sum_checkout`, `artifact`, `routing_policy`, `state`, `available`, `contract`, `reservation`, and `diagnostics`.
Unknown additive fields in either JSON document are opaque extension data and are never interpreted.
The required compatibility values currently are CLI contract version `1`, output schema version `1`, `sum-route-decision-v1`, and `sum-route-reservation-v1`.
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
Every failure after a mutating admission command is spawned carries `reservation-effect-uncertain-reconcile-required`; reconcile the exact attempt before release, retry, or capacity accounting.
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
- `timed-out`: the bounded invocation exceeded its deadline and was killed.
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
3. A `helpers.json` entry of `{"auto": true}`, or a Work launch with no helpers file, uses the standing policy only when no explicit user constraint applies.

A pin is still inspected: a missing template, missing executable, a Codex command without `--no-daemon`, or a template that no longer matches its `helpers.json` argv refuses the launch instead of falling back.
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

Fill `approved` from the bounded `inspect --templates-dir <dir> -- <template>` invocation output, which reports the canonical resolved executable target, the operator launch path before symlink canonicalization, the resolved `env` wrapper when present, canonical permission profile (`inherited` when the command sets none), launch digest, template revision, and only the names of any `env` assignments.
When the template names a missing absolute executable, a valid inspection reports `executable_source: "missing"` with null executable fields; that truthful diagnostic is not malformed output, but it is never launch approval.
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
`ref` is an opaque, non-secret observation reference echoed in the result.
Remainder evidence, when explicitly supplied, supersedes these coarse quota labels for allowance ranking while `active` still supplies local occupancy facts.

## Local admission reservations

Automatic launchers may coordinate concurrent admissions with the reservation subcommands.
These examples use the bounded `route_invoke` shorthand defined above:

```sh
route_invoke reserve --coordination-dir "$PRIVATE/reservations" --task-id TASK --assignment-id ATTEMPT --role build --template TEMPLATE --pool-key POOL [--pool-key POOL ...] --policy-revision REV --template-revision REV --total-limit 4 --repository owner/repo --repository-limit 1 --pool-limit 1 --checkout "$WORKTREE" --checkout-limit 1
route_invoke commit --coordination-dir "$PRIVATE/reservations" --reservation-id RSV --policy-revision REV --template-revision REV
route_invoke release --coordination-dir "$PRIVATE/reservations" --reservation-id RSV
route_invoke reconcile --coordination-dir "$PRIVATE/reservations" --reservation-id RSV --evidence live|settled|failed|uncertain
route_invoke reservations --coordination-dir "$PRIVATE/reservations" [--reservation-id RSV | --task-id TASK | --assignment-id ATTEMPT | --state STATE] [--limit N] [--after RSV]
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
Before calling `commit`, the operator or coordinator independently re-reads the current policy bytes and recomputes their digest, reruns the bounded `inspect` invocation for the selected template, and uses those current revisions rather than copying stale placeholders from an earlier decision.
`commit` rechecks those persisted limits and both freshly supplied revisions before marking a reserved or uncertain attempt active.
Supplying a different non-omitted limit at commit is a mismatch error; omitting limit flags at commit never weakens the stored policy.
If that recheck fails, leave the reservation counted and reconcile or release it only from explicit evidence after inspecting policy/template input provenance.
`release` is for a definitive failed launch or settled attempt.
`reconcile` records the exact evidenced outcome as `active`, `settled`, `failed`, or `uncertain`.
`released`, `settled`, and `failed` are immutable terminal states: a stale reconcile returns the unchanged terminal receipt and never reopens capacity or returns the record to `active`, `uncertain`, or `reserved`.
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
route_invoke explain --json --role build --policy "$POLICY" --machine studio --project owner/repo --context work
route_invoke select  --role build --policy "$POLICY" --machine studio --project owner/repo --context work --previous "$NOTE_DIR/build-route.json"
route_invoke select  --role build --policy "$POLICY" --machine studio --prefer-template devin-swe21-high
```

The `route_invoke` examples below pass the shown arguments after `--invoke`; `sum-route contract` remains the internal compatibility command already run by discovery.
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
Immediately before `hc run --bg`, re-run the bounded `inspect --templates-dir <dir> -- <template>` invocation against the same template directory and compare its `output.template_revision`, `output.launch_digest`, `output.executable`, and `output.env_wrapper` with the selected decision's `launch.template_revision`, `launch.launch_digest`, `launch.executable`, and `launch.env_wrapper`.
Treat inspection failure, a missing `executable`, or any mismatch in those fields as grounds to stop before launch; discard the decision, run `select` again, and update the private task note.
Re-running the bounded `select` invocation catches a retargeted executable symlink as `executable-changed` until the policy approves the new target.
After the launch starts and before relying on its output, inspect both the returned terminal and the named template.
Read the returned terminal with `hc get <addr> --json` and reconcile its `template` with the selected decision's `template`.
Privately split the quoted command from the same revision-verified template bytes without a shell and compare every element of that complete expected argv, in order and count, with the terminal's returned `argv`, including any `env` wrapper assignments and every harness argument.
An identically computed length-framed digest of both complete argv arrays is an equivalent private comparison.
Never write raw argv or environment values into the task note or a report.
At the same time, re-run the bounded `inspect --templates-dir <dir> -- <template>` invocation on the named template and confirm that `output.template_revision`, `output.launch_digest`, `output.executable`, and `output.env_wrapper` still match the selected decision's `launch.template_revision`, `launch.launch_digest`, `launch.executable`, and `launch.env_wrapper`.
If either inspection fails, the executable is missing, the terminal's observable `template` does not match, any returned argv element or count differs, or any inspected field differs, close that owned mismatched terminal before giving it further work, discard the stale decision, reselect, and launch the revised selection.
When routing is enabled and a fixed `helpers.json` entry is argv-only, a successful decision validates that exact argv but intentionally records only its digest and executable.
Before launch, copy the private `helpers.json` once to a per-launch private snapshot, set that snapshot read-only, and treat it as immutable for that launch.
When routing is enabled, pass the snapshot path as `--helpers` to the bounded `select` invocation.
Whether routing selected the entry or discovery did not return `available`, the launcher must parse the same snapshot and pass the role's argv elements exactly as separate interactive-command words to native `hc run --bg` when that fixed launch is otherwise authorized.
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

Fixture tests in `tools/route/tests/` prove policy, allowance-evidence, reservation, contract, discovery, compatibility, timeout, malformed-output, stale-binary, fake-PATH-binary, and inaccessible-reservation behavior only.
Live Remainder qualification is separate; see [issue 398 evidence](verification/issue-398.md).
Direct-start and helper-backed launch qualification for each harness claimed as supported still needs an authenticated operator walkthrough; see [issue 403 evidence](verification/issue-403.md) and [issue 397 evidence](verification/issue-397.md).
