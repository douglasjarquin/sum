# Direct startup and routing helper contract evidence

## Scope and baseline

Issue [#403](https://github.com/douglasjarquin/sum/issues/403) qualifies direct native startup and the optional agent-invoked routing helper contract.
The branch base is `a5a1926323f393938293f6d67d15c2456d5c1c7f`.
The final committed head identifies the exact candidate.
This record separates observed local evidence from authenticated interactive Herdr scenarios.

At that base, `sum-route` already provided policy selection and explicit admission commands.
It had no side-effect-free machine-readable compatibility contract, no checkout-scoped resolver, no stale-source detection independent of package version, and no single canonical fallback contract for all helper-unavailability states.
The architecture text also described the whole helper as read-only even though explicit reservation subcommands maintain caller-owned files.

## Implementation evidence

The candidate adds `sum-route contract`, implemented by `tools/route/src/contract.rs` and dispatched in `tools/route/src/main.rs`.
The command writes nothing and prints `sum-route-contract-v1` JSON containing the package version, CLI contract version `1`, output schema version `1`, decision schema, reservation schema, recovery input/output schemas, digest algorithm, and embedded source digest.
`tools/route/build.rs` embeds a deterministic `sha256-length-prefixed-source-v1` digest over `Cargo.toml`, `Cargo.lock`, `build.rs`, and the recursive `src/` sources.

The candidate adds the self-contained standard-library resolver `tools/route/discover.py`.
It requires Python 3.11 or newer for the optional probe and exits 2 with an actionable diagnostic on older interpreters while preserving `--help`.
It requires an explicit applicable checkout or an explicit `skills/*/SKILL.md` reference, canonicalizes and validates the target inside its Git worktree with repository-selection environment variables scrubbed, resolves only `<checkout>/tools/route/target/release/sum-route`, rejects symlinked artifact path components, invokes the contract command once under a bounded timeout, independently recomputes the source digest, and emits bounded strict `sum-route-discovery-v1` JSON.
Before and after helper execution it repeats the full `lstat` component check across `tools`, `route`, `target`, `release`, and `sum-route` and revalidates the artifact's descriptor-verified device, inode, size, modification time, and SHA-256 content digest so symlinked parents or replacement during verification or invocation fail closed.
It never searches `PATH`, builds, installs, downloads, registers, or writes.
Unknown additive JSON fields remain opaque under strict depth, size, duplicate-key, and finite-JSON limits.
The same resolver provides the documented bounded `--invoke` contract used for validated `inspect`, `explain --json`, `select`, read-only `recover`, and admission operations through the verified canonical artifact.
Invocation output is parsed and validated for the exact requested operation, role, template, reservation identity, required-field types, operation-specific revisions, reconciliation state, launch identity, strictly ordered reservation IDs, and terminal status before it is trusted; unknown additive fields remain opaque.
Oversized already-persisted reservation records use compact receipts that preserve authoritative identity and reconciliation fields while replacing raw pool keys with their count and digest; the complete record remains on disk.
Persisted reservation identity reads accept every non-empty identity within the base schema's 512-byte bound so historical base-created records remain inspectable and reconcilable, while new `reserve` writes retain the stricter nonblank no-control rule.
Post-spawn mutating admission failures carry `reservation-effect-uncertain-reconcile-required`, including output overflow, malformed receipts, serialization loss, timeout, nonzero failure, and artifact replacement.
The resolver propagates whether the child actually spawned, so a timeout before a mutating admission subprocess starts never carries that marker.
For `--invoke`, the same monotonic deadline also covers artifact rehashing, source verification, fixed-helper input validation, response validation, and final envelope preparation before any consumable decision or receipt is emitted.

## Automated controlled evidence

`tools/route/tests/discovery.rs` contains eighty-two controlled integration tests that execute the real resolver and real or deliberately fake helper binaries in disposable directories.
`tools/route/tests/admission.rs` contains controlled read-only, filtering, paging, nonblocking-special-file, oversized-record, and historical persisted-identity compatibility tests.
The discovery tests cover:

- `available` from a separate temporary target Git worktree through the explicit Sum skill reference;
- no filesystem writes during successful discovery;
- a fake `sum-route` earlier on `PATH` remaining unused in both available and absent cases;
- `explicitly-disabled` when no routing policy is supplied;
- `absent` when the canonical artifact does not exist;
- `incompatible` when source changes after the binary was built, proving stale-binary detection;
- `incompatible` when well-formed JSON carries the wrong CLI contract version;
- `failed` for an unexpected nonzero helper exit;
- `timed-out` for a hanging helper process group killed by the bounded probe;
- `malformed-output` for non-JSON, duplicate-keyed JSON, missing-required-field schema output, non-strict constants, and oversized output under the bounded capture;
- unknown additive contract fields remaining opaque while a valid contract is `available`;
- a not-yet-created coordination directory remaining compatible without the read-only probe creating it;
- `inaccessible-reservation` for corrupt or incomplete admission JSON, a locked admission lock file, a multiply linked lock, empty or over-sized persisted reservation identity, a held lock with no reservations child, and a reservation directory without the required private owner-writable mode;
- symlinked artifact and parent-directory escapes remaining `incompatible`;
- ambient `GIT_DIR`/`GIT_WORK_TREE` repository selection failing closed for a plain directory while a real linked worktree remains valid;
- target-root and descendant case aliases plus mixed-case equivalent `--sum-checkout` and `--sum-skill` references resolving through platform filesystem canonicalization on case-insensitive volumes, while unrelated checkouts still fail closed;
- Python 3.9 producing the actionable Python 3.11+ diagnostic while `--help` remains usable;
- exact digest encoding for a literal POSIX backslash filename and fail-closed behavior for a symlinked source file whose target is edited;
- strict bounded JSON for additive `1e400`, input nesting at depth 64 and deeper, duplicate keys, non-strict constants, unsupported UTF-16 wire bytes, excessive decimal exponents, and oversized output;
- bounded `select` invocation for a valid selected decision, valid exit-3 no-eligible result, timeout, malformed output, and immediate FIFO-backed `--previous` failure;
- strict rejection of wrong-role selected and no-eligible outputs, unrelated inspect output, and malformed reservation identities/states;
- parsed `check-reservations` preflight output rather than trust in exit status alone;
- artifact replacement after a valid contract remaining unexecuted under `--invoke` and producing `artifact-changed-during-verification`;
- replacement of the `release` parent directory by a symlink during `contract` failing closed even when executable bytes remain identical;
- valid reservation receipts and exact filtered reads passing strict invocation validation;
- bounded exact inspection, commit, release, and settled reconciliation of both 36,903-byte and 75,304-byte pre-existing reservation records, with compact receipts preserving the complete on-disk records and releasing capacity;
- wrong JSON types such as object-valued reservation states and array-valued decision sources producing structured `malformed-output` rather than tracebacks or lost mutation outcomes;
- commit revision mismatches, invalid reconcile terminal states, contradictory fixed-argv source or launch identity, and duplicate reservation IDs failing validation;
- exact helper option-value boundary parsing when a valued option consumes a flag-shaped token;
- valid fixed-argv helper selections passing validation without exposing raw argv;
- exit-3 invocation-envelope overflow returning exit 2 with a complete malformed-output fallback;
- discovery-envelope overflow retaining the complete discovery schema within the byte bound;
- direct UTF-8 byte emission remaining valid under `PYTHONIOENCODING=latin-1`;
- mutating output overflow and invocation-envelope serialization loss both carrying uncertain-effect reconciliation evidence;
- immutable terminal reservation receipts preventing stale `live` or `uncertain` reconciliation from reopening settled, failed, or released capacity after replacement admission;
- unchanged settled and failed terminal receipts passing bounded release and cross-terminal reconciliation while the replacement reservation remains counted;
- exact explicit-pin identity validation for both selected and refused decisions;
- replayed explicit-pin selected and refused replies failing closed for unpinned `select` and `explain --json`, while genuine fixed-helper template and argv pins remain valid;
- fixed-helper template receipts binding to the actual `--helpers` file, requested role, configured pin, and template or launch identity for both `select` and `explain --json` in selected and refused outcomes;
- genuine fixed-template refusals preserving exit 3 semantics while forged fixed-template replies without a matching helpers pin fail closed;
- genuine standing-policy selected and refused decisions passing bounded validation for both `select` and `explain --json`;
- versioned helper documents selecting fixed templates and fixed argv through both bounded verbs while envelope misuse, duplicate envelope keys, and requested-role errors fail closed;
- malformed or duplicate fields in unrelated sibling helper roles remaining isolated from the requested role;
- fixed helper template or argv entries taking precedence over replayed policy selected and refused receipts while automatic helper entries and early machine-unverified refusals remain valid;
- helper input documents following the same nesting boundary as the Rust helper input parser, with unrelated 65-array and boundary-valid sibling content passing both direct and bounded verbs while deeper input fails in both;
- policy provenance passing only when automatic selection is reachable without an explicit pin, with missing, invalid, and fixed helper entries plus explicit-pin replay rejected while genuine role-not-configured refusals remain valid;
- helper input scalar validity matching the Rust JSON parser for unrelated sibling `1e400` overflow and unpaired UTF-16 surrogates, while unrelated valid 65-array sibling content and ordinary automatic controls pass bounded validation;
- genuine wrapped fixed-argv selections and missing-inner-executable refusals passing bounded validation with the inner harness and resolved `env` wrapper bound to the complete configured argv digest;
- supplied fixed-argv refusal identities failing closed when they contradict the configured argv, while genuinely omitted launch facts from inspection failures remain valid;
- fixed-argv executable facts binding the configured inner program, absolute or explicit-wrapper-path resolution, canonical executable, and missing-executable null pairs for both bounded verbs;
- fixed-argv absolute, wrapper-`PATH`, and `env` wrapper-path case aliases passing both bounded verbs when the volume supports them, while requested-spelling launch paths remain bound, missing `--no-daemon` refusals retain launch facts, and unrelated executable mutations fail closed;
- finite-`f64` boundary helper input matching locked `serde_json` without `float_roundtrip` for both bounded verbs, including accepted signed `1.7976931348623157e308` forms and rejected signed `1.7976931348623158e308`, `17976931348623158e292`, and `1e400` forms in real input and replayed exit-0 or exit-3 policy receipts;
- selected Codex receipts requiring `launch.no_daemon: true` plus non-missing executable identity on exit 0, while genuine exit-3 `codex-missing-no-daemon` refusals retain `launch.no_daemon: false` and complete launch facts;
- historical base-compatible whitespace and control-character persisted reservation identities passing `check-reservations`, discovery, bounded exact-ID reads, capacity accounting, and exact-ID reconciliation for a single ASCII space, `U+001C` alone, and `U+001C` followed by `U+2003`, while the same identities remain invalid for new `reserve` writes;
- valid missing-absolute-executable inspect diagnostics passing bounded validation, while omitted executable keys fail closed;
- empty and 514-byte persisted reservation identity fields failing `check-reservations`, bounded authoritative reads, and discovery together;
- reservation identity fields accepting exactly 512 UTF-8 bytes and rejecting 514 UTF-8 bytes;
- artifact identity replacement during failed reservation preflight taking precedence over lock classification;
- clean exit-2 usage handling for `--timeout-ms 0` without a Python traceback;
- direct FIFO `--target`, `--sum-checkout`, and `--sum-skill` references plus a symlinked FIFO target failing promptly with exit 2 instead of blocking path validation;
- `select --remainder-live` completing with fresh evidence under the bounded live default when a synthetic provider answer arrives after the ordinary 5000 ms deadline, while an explicit shorter `--timeout-ms` still fails closed as `timed-out`;
- mandatory contract verification timing out inside `--invoke` returning exit 2 while preserving the structured `contract-probe-timed-out` reason;
- reservation preflight budget exhaustion inside `--invoke` returning exit 2 as structured `timed-out` rather than ordinary `inaccessible-reservation` fallback;
- one shared monotonic `--invoke` deadline spanning contract verification and the requested operation rather than resetting the budget for each subprocess;
- post-child fixed-helper validation of a valid 16 MiB whitespace-padded helpers document crossing the shared deadline and returning exit 2 as `timed-out` with no consumable decision or false reservation uncertainty;
- source verification budget exhaustion before a mutating `reserve` subprocess starts returning exit 2 as `timed-out` without `reservation-effect-uncertain-reconcile-required`, with the phase log proving only the contract child started and the coordination directory remaining empty;
- a mutating `reserve` subprocess that actually starts and then crosses the shared deadline retaining `reservation-effect-uncertain-reconcile-required`, with phase logs proving the contract and mutation stages reached;
- a completed `select` decision or spawned `reserve` receipt whose final envelope preparation crosses the shared deadline being replaced by a compact `timed-out` frame before stdout emission, with `reservation-effect-uncertain-reconcile-required` only for the spawned mutation;
- reservation-preflight, shared-stage, read-only-operation, and mutating-operation timeout fixtures using generous shared budgets, deliberately held target stages, and exact phase-log assertions instead of tight 50 or 100 ms setup margins;
- a `--policy` operand shaped exactly like `--remainder-live` retaining the ordinary 5000 ms non-live deadline while genuine `--remainder-live PROVIDER` use receives the bounded live default;
- permission-reuse flags such as `--task-id`, `--operation`, `--launch-cwd`, repeatable `--account-evidence`, and repeatable `--require-technical-boundary` being forwarded intact and bound into validated selection receipts;
- read-only recovery invocations forwarding the complete selector surface, accepting a valid typed decision, rejecting malformed recovery output, and never carrying mutating-reservation uncertainty when they time out.

`tests/test_route_discovery.py` adds three Cargo-free controlled tests proving that the resolver still returns structured `absent` and `explicitly-disabled` fallback states when no Rust toolchain or helper binary is present, while a missing explicit checkout remains a usage error rather than a helper state.
The tests prove controlled CLI, discovery, compatibility, and fault-handling behavior.
They do not prove authenticated native startup, live HC delegation, provider quota, or interactive harness behavior.

## Observed local evidence

Non-mutating local version probes observed `codex-cli 0.173.0`, `grok 1.0.92 (b06756fd6256) [stable]`, `devin 3000.16.11 (75828d707425)`, and `hc 0.1.23` present on the development host.
These presence and version observations are not interactive harness or HC qualification.

With pinned Rust `1.100.0`, `mise run route:build` completed with exit 0 and produced `tools/route/target/release/sum-route`.
The build emitted the host toolchain's nonfatal `rust-objcopy` `libLLVM.dylib` warning while still finishing successfully.

A separate temporary Git worktree was created outside the Sum checkout, with a temporary empty routing policy.
The resolver was invoked from that target with `--sum-skill` pointing at this checkout's `skills/sum-work/SKILL.md`.
It exited 0 and returned `state: "available"`, `available: true`, the exact canonical artifact path in this checkout, CLI contract version `1`, output schema version `1`, and matching source digest `sha256:ac812e5bf38be23f0ee61357470afd4b5f0cb1d46b42e6057a7797fce350962d`.
A direct `sum-route contract extra` invocation exited 2 with `sum-route: contract takes no arguments`, confirming that the compatibility command does not silently accept arguments.
Controlled CLI tests also confirmed that helper file arguments reject FIFOs and symlinks without blocking, including immediate `select --previous <FIFO>` failure.
Resolver path validation likewise rejected direct FIFO target, checkout, and skill references plus a symlinked FIFO target in well under one second while preserving the valid case-alias controls.
The temporary directory was removed after the observation.
This was local non-destructive evidence only; no HC worker was launched.

The full verification commands, exit codes, and test counts for the committed candidate are recorded in the build report and in the canonical verification artifacts when available.

## Direct-start walkthrough matrix

These rows are operator qualification scenarios, not claims observed in this bounded maintenance session.
The required flow for each row is: open Herdr, `cd` into the Sum checkout, start the native agent directly, converse, request delegated work, and receive the worker report.
No Sum build, install, startup command, global registration, harness switch, or account switch is part of the flow.

| Harness | Required direct start | Helper routing scenario | Status in this record |
| --- | --- | --- | --- |
| Codex | `codex --no-daemon` in an HC-backed Herdr terminal | First with routing absent or disabled using the manual/fixed path; then, when the operator enables it, with an `available` compatible artifact | manual operator scenario, unrun here |
| Grok | `grok` in an HC-backed Herdr terminal | First with routing absent or disabled using the manual/fixed path; then, when the operator enables it, with an `available` compatible artifact | manual operator scenario, unrun here |
| Devin | `devin` in an HC-backed Herdr terminal | First with routing absent or disabled using the manual/fixed path; then, when the operator enables it, with an `available` compatible artifact | manual operator scenario, unrun here |

This bounded `sum-develop` assignment explicitly prohibited `hc run` and delegation.
The API maintenance session also is not an authenticated interactive Herdr operator session.
Therefore no live multi-harness walkthrough was fabricated or inferred from local CLI evidence.

## Fallback and reconciliation evidence

The canonical fallback contract is documented in [template routing](../routing.md#helper-states-and-usable-fallback) and referenced by [Work](../../skills/sum-work/SKILL.md), [Resume](../../skills/sum-resume/SKILL.md), and [factory operations](../../skills/sum-project-factory/references/operations.md).
It states that helper unavailability is not worker, quota, capacity, or spending evidence; explicit pins and permission/spend/concurrency constraints are not relaxed; independent authorized work continues; and uncertain reservation effects are reconciled before release or retry.
Automated tests exercise corrupt, locked, and unsafe or unwritable admission files as `inaccessible-reservation`.
They do not exercise live reservation reconciliation because doing so would require actual HC assignment effects.

## Repair-round local verification

With pinned Rust `1.100.0` and mise Python `3.13.5`, `cargo fmt --check` passed, `cargo clippy --locked --all-targets -- -D warnings` passed, and `cargo test --locked` passed 510 tests across the route library, admission, contract/discovery, permission-reuse, recovery, remainder, repair, and selection suites with zero failures.
The discovery suite contributed exactly 82 of those tests.
`mise run route:build` exited 0 and produced the release artifact whose contract reported source digest `sha256:ac812e5bf38be23f0ee61357470afd4b5f0cb1d46b42e6057a7797fce350962d`.
New reservation records larger than 32 KiB are rejected before any reservation file is written.
Already-persisted oversized records remain bounded, inspectable, committable, releasable, and reconcilable through compact receipts while their complete on-disk records are preserved.
Exact filtered or deterministically paged `reservations` reads provide bounded authoritative inspection without creating absent read-only state.
`MISE_ENABLE_TOOLS=go,python,node,aube mise run test` exited 0, including the Go verify and portable suites, 166 Python tests, the Rust helper suites, and the workflow judgment integration.
`MISE_ENABLE_TOOLS=go,python,node,aube mise run lint` exited 0.
A cargo-free run with `cargo` and `rustc` absent from `PATH` completed the Go and Python lanes and printed `cargo not found; skipping optional Rust helper tests` as designed.
The system `/usr/bin/python3` 3.9.6 probe exits 2 with the Python 3.11+ diagnostic while its `--help` path exits 0.

## Non-claims and remaining qualification

No authenticated Codex, Grok, or Devin direct-start walkthrough ran here.
No `hc run` worker was launched.
No live Remainder provider collection ran.
No spending permission, quota state, worker existence, or capacity availability is inferred from helper fixtures.
The optional Jev `TYPESAFE_API_KEY` activation and fallback contract remains owned by issues #401, #402, and #404 and was not changed by this work.
