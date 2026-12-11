# Verification contract

This optional developer contract verifies Sum's instruction package, portable tools, optional routing and bounded-judgment helpers, excluded Bot pack preservation, and website.
Ordinary instruction use needs none of these tools or checks at startup.
The portable tool is the `sum-verify` binary, built from `tools/verify/` and driven through `.agents/skills/verify/scripts/sum-verify`; `.agents/skills/evidence/` covers optional evidence capture.

```verify
entrypoint = "mise run verify"
feature_maps = "docs/features/README.md"
artifacts = ".artifacts/verification"
evidence = ".artifacts/evidence"
task_owner = "."
timeout_seconds = 3600
policy_files = ["skills/", "tools/verify/", "mise-tasks/build-sum-verify-release"]

[requires]
commands = ["git", "mise", "go", "python3", "node", "aube"]
```

## Setup

Use the pinned tools with `mise install go python node aube` for repository development.
Automatic `test`/`lint`/`verify` uses Rust `1.100.0` when Cargo is installed, either as `cargo` on PATH or as CI's `rust@1.100.0`; when Cargo is absent those tasks skip the optional Rust lane.
Explicitly invoking `mise run route:build` or `mise run judge:build` requires Cargo and builds inside the checkout.
`mise run route:install` and `mise run judge:install` copy those locked release binaries into `${SUM_BIN_DIR:-$HOME/.local/bin}`.
A custom `SUM_BIN_DIR` must be an absolute path.
`mise run verify`, `mise run test`, and ordinary Sum startup do not run the install tasks.
Hosted CI installs pinned Rust `1.100.0` with `rustfmt` and `clippy`.
The optional Go application can be built with `mise run app:build` and checked with `mise run app:check`.
These tasks do not install or start its host.
Ordinary native Sum never requires Rust, Cargo, or an installed helper.
Inside this repository the wrapper builds `sum-verify` from source with the pinned Go; adopting projects run a pinned release binary instead.

## Readiness

Run from this repository root; `mise tasks ls` must resolve verify here.
`.agents/skills/verify/scripts/sum-verify run --check` checks prerequisites without executing the aggregate.
Limit mise to relevant tools with `MISE_ENABLE_TOOLS=go,python,node,aube`.

## Automated checks

Each verification role runs the canonical aggregate once for its final candidate; targeted iteration is separate.
A passing aggregate does not record an independent root-policy disposition for a changed feature map. That disposition stays outstanding until the review that owns it records it.
Use `MISE_ENABLE_TOOLS=go,python,node,aube .agents/skills/verify/scripts/sum-verify run --base <merge-base>` after committing.

| Check | Command | Proves |
| --- | --- | --- |
| Optional app | `mise run app:deps` once, then `mise run app:check` | Disposable SQLite, socket host, request identity, decision, terminal model, saved-view and offline Pi SDK policy checks; not authenticated engine or service acceptance |
| Portable tools | `cd tools/verify && go test ./...`, `cd tests/portable && python3 ../../mise-tasks/fixture-git-env -- go test -count=1 ./...` | Scaffold, verifier, audit, capture, evidence, publication, and packaging behavior of the built `sum-verify` in disposable projects, without a Sum runtime |
| Package and Bot contracts | `python3 mise-tasks/fixture-git-env -- python3 -m unittest discover -s tests -p 'test_*.py'` | Four native procedures plus maintainer discovery, entry packaging, protected immutable-baseline bytes, Bot recipe/invariant tests, Git isolation, active local links, and Cargo-free routing-helper absent/disabled fallback |
| Routing helper | `cargo fmt --check`, `cargo clippy --locked --all-targets -- -D warnings`, `cargo test --locked` in `tools/route/` when Cargo is available, otherwise a documented skip | `sum-route` precedence, eligibility, deterministic ordering, unknown quota, changed templates, preview/select agreement, no-eligible-route results, side-effect-free contract metadata, checkout-scoped discovery compatibility, all eight structured fallback states, stale/fake binary refusal, bounded timeout, malformed-output rejection, and inaccessible-reservation handling against synthetic fixtures; not live native launch qualification |
| Website | `aube -C web install --frozen-lockfile`, `aube -C web run check`, `aube -C web run test:unit`, `aube -C web run build`, route assertions | Dependency lock, Astro/type checks, URL helper tests, static routes under /sum/ |
| Bounded judgments | `cargo test --manifest-path tools/judge/Cargo.toml` when Cargo is available, otherwise a documented skip | Optional typed judgment contract, loopback Jev adapter behavior, application guards, redaction, deadlines, cancellation, and fallback without live TypeSafe access |

The optional `tools/route/discover.py` probe tests in the routing-helper lane require Python 3.11 or newer on `PATH` (or `SUM_ROUTE_PYTHON`); `mise run test` supplies the repository's pinned Python automatically, while standalone Cargo invocation needs that interpreter already available.
`mise run lint` checks formatting and vets the optional app, the `sum-verify` module and the standalone Go test module; when Cargo, rustfmt, or clippy is available it also checks the optional Rust helpers.
`mise run test` runs retained Go/Python suites for iteration and runs the routing-helper and bounded-judgment tests when Cargo is available.
`mise run web:test` runs website unit and e2e browser checks; `mise run web:deps` installs its optional Chromium browser once.
Before opening a PR for a website change, run `mise run web:test` locally as a required browser lane separate from the canonical aggregate.
For local browser repair, run `aube -C web run test:e2e` and inspect `web/.e2e/report.json` plus the failing attempt's trace.
GitHub Actions uses the same canonical runner and separately runs the website E2E build workflow.
A passing hosted job is not authenticated native workflow acceptance.

## Scenarios

The maps under docs/features/ distinguish automated package/tool behavior from manual native conversations.
Rows marked manual remain not-run unless actually exercised and reported with --scenario.
[docs/ACCEPTANCE.md](docs/ACCEPTANCE.md) defines all issue acceptance scenarios and [issue evidence](docs/verification/issue-348.md) records actual limitations.
Static instructions, CLI help, model-free fixtures, and native done status cannot prove native messages reached an authenticated lead.
Do not infer qualification from version strings.

## Isolation

Tests use disposable repositories and ephemeral processes/ports.
The Git fixture wrapper gives child test commands a private unsigned fixture identity and retained config under .artifacts/test-git/.
No live Sum installation, credentials, shared HC core, or user's default HC session is used.
For native lifecycle exercises follow upstream isolated-session guidance with a distinct HC_SESSION and scratch XDG paths.
Preserve reports/output before exact owned-process cleanup; do not remove unfinished work or restart shared cores.

## Teardown

Offline checks leave no intended long-running services.
Retain run logs and helper reports before removing any exact task-owned temporary process.

## Artifacts

Each run records its outcome, candidate SHA, dirty state, command, scenario statuses, policy changes, and unrun scenarios under .artifacts/verification/ with a retained verify.log.
Before/after evidence lives under .artifacts/evidence/ when explicitly captured.

## Policy

A dirty-tree run reports `provisional`; a policy-changing candidate reports `needs-root-review`, requires independent root review, and cannot certify its own new standard.
Changes to VERIFY.md, mise tasks, feature maps, portable verification skills, the `sum-verify` source, the release build guard, CI, AGENTS.md, or declared skills policy must be reviewed independently against --base.
Base policy paths stay protected even when the candidate removes them.
A changed map is an authored coverage claim, not execution evidence.
Use the existing maintenance audit to check stale paths/tasks/coverage; no mandatory runtime delivery gate or second full local run is added.
The user retains merge and independent-adoption authority.
