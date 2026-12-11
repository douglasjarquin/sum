# Milestone B acceptance-boundary evidence

## Scope and baseline

Issue [#432](https://github.com/douglasjarquin/sum/issues/432) closes the Milestone B acceptance boundaries for the optional Sum application and applies the PR #441 round-three control follow-ups.
The merge base is `7b20fe09a1b9d7ff9119e08a0d641f9e7a816779`; the final candidate identity is recorded in the implementation report.
The evidence below uses disposable Git checkouts, disposable coordination directories, a real local `sum-route` release artifact, a pinned real local `sum-judge` release artifact, loopback provider fixtures, Unix-socket HC fixtures, and isolated disposable HC sessions.
It does not use live authenticated Codex, Devin, Grok, Claude, TypeSafe, or Remainder provider accounts.

## Conditional lane accounting

The canonical `mise run test` and `mise run verify` tasks build `tools/route/target/release/sum-route` and `tools/judge/target/release/sum-judge` before `mise run app:check` when Cargo is available.
They preserve Cargo-free operation by skipping the optional helper builds and Rust tests when Cargo is unavailable.
The tasks record `cargo`, `hc`, and `cargo+hc` lane observations in the verifier's run-scoped conditional-lane file.
A row requiring the real release artifacts is credited only by the Cargo lane.
A row requiring the real isolated HC binary is credited only by the hc lane.
A row whose proof spans both the real resolver and the real isolated HC binary is credited only by the combined `cargo+hc` lane, so a missing either dependency cannot produce false pass credit.
The verifier recognizes the conditional driver `automated when cargo+hc is available:` because the lane name uses only the verifier's accepted command characters and is explicitly recorded by the canonical task.

## Verification matrix

| Boundary or repair | Success evidence | Refusal evidence | Conditional lane | Remaining limitation |
| --- | --- | --- | --- | --- |
| R3-F1 verified attach | `TestAttachWorkerReturnsVerifiedSocketAndRefusesUnverifiedTargets` in `apps/sum/internal/host/hc_control_test.go:290` returns the verified original socket only after bound readback. | The same test refuses a foreign core, wrong labels, and a wrong terminal name; `TestAttachWorkerRefusesMissingCoreBinding` at `apps/sum/internal/host/hc_control_test.go:364` refuses before contacting a core, and `TestAttachCommandPinsVerifiedSocketAndClearsInheritedHCScope` at `apps/sum/internal/tui/tasks_test.go:17` checks the CLI environment. | plain automated | No operator attaches to a live authenticated worker in this evidence. |
| R3-F2 finished readback | `TestVerifiedControlCommandsEnforceVerifiedIdentityAndLiveMutationState` in `apps/sum/internal/host/hc_control_test.go:98` permits read-only access to a bound finished terminal. | The same test keeps finished terminals closed to mutation and refuses wrong core, label, name, and foreign-core cases. | plain automated | No live provider terminal is read. |
| R3-F3 Markdown shape | `docs/judgments.md` and `docs/routing.md` split the edited multi-sentence lines into sentence-per-line Markdown. | Instruction-package documentation checks keep active links and package contracts mechanically checked. | plain automated | None. |
| R3-F4 control assertions | `TestVerifiedControlSendRetriesUnsettledOutputThroughSendWorker` in `apps/sum/internal/host/hc_control_test.go:246` retries unsettled output through the verified original-core path. | `TestVerifiedControlPathsUseOriginalCoreForSendKeysReadAndInterrupt` at `apps/sum/internal/host/hc_control_test.go:172` asserts the idle guard and makes foreign-core assertions non-vacuous. | plain automated | No live provider terminal receives input. |
| Worktree and enrollment | `TestIsolatedFallbackLaunchesOnlyInPreparedTaskWorktree` in `apps/sum/internal/host/worktree_acceptance_test.go:79` proves an unselected launch stays in the prepared task worktree. | `TestIsolatedFallbackRefusesPresentHelperHoldGitFailureAndEnrollment` at `apps/sum/internal/host/worktree_acceptance_test.go:108` refuses a present helper artifact, a checkout-wide hold, a Git inspection failure, and helper disappearance after enrollment without falling back elsewhere. | plain automated | The launcher is scripted rather than an authenticated worker. |
| Dispatch through settlement | `TestRealHCGovernedDispatchReadbackCommitAndSettlementSmoke` in `apps/sum/internal/host/hc_governed_real_test.go:18` covers reserve, dispatch hold, verified readback, commit, and settlement through an isolated real HC core; `TestApprovedSocketLaunchPublishesThroughRealGovernedReservation` in `apps/sum/internal/host/hc_socket_integration_test.go:261` proves a later attempt receives a distinct receipt. | `TestApprovedRealReturnedCommitStateDiffersAndFailsClosed` in `apps/sum/internal/host/settlement_real_test.go:45` covers a differing returned state, `TestApprovedRealEmptyTerminalListDoesNotSettleNonstart` at `apps/sum/internal/host/settlement_real_test.go:106` covers the empty-list case, and `TestApprovedLostNonstartSettlementReplyIsNotRepeated` in `apps/sum/internal/host/hc_shared_nonstart_test.go:132` covers lost-reply recovery. | `cargo+hc` | The real HC worker is a local fake shell command rather than an authenticated provider worker. |
| Readback authority | `TestReadbackAuthorityAdoptsWriterOnlyWhenArgvWorkspaceAccountAndGrantMatch` in `apps/sum/internal/host/readback_authority_acceptance_test.go:124` adopts the writer only when argv, workspace, account, and grant all match. | `TestReadbackAuthorityRefusesMissingOrDifferentObservations` at `apps/sum/internal/host/readback_authority_acceptance_test.go:135` covers missing or differing argv, workspace, account, and grant; `TestAuthorityChangeBeforeDispatchRefusesBeforeTerminalRun` at `apps/sum/internal/host/readback_authority_acceptance_test.go:191` covers mid-flight spend, reviewer-limit, grant, and permission changes before launch. | plain automated | Account names are configuration/grant evidence, not live provider verification. |
| Cross-checkout limits | `TestApprovedRealCrossCheckoutCapsAcrossNativeAndHostRestart` in `apps/sum/internal/host/cross_checkout_limits_test.go:144` applies template, repository, and pool caps across a native CLI checkout and a Go host checkout through host restart. | `TestApprovedRealCrossCheckoutMutationRefusesUnknownScope` at `apps/sum/internal/host/cross_checkout_limits_test.go:263` covers missing pool keys, unknown repository scope, and unknown checkout scope while proving no commit occurs. | Cargo | The competing checkouts are disposable rather than two live operator checkouts. |
| Remainder context | `TestRealRemainderJSONV2ExactAccountContextProjectsThroughHostSelection` in `apps/sum/internal/host/remainder_real_test.go:182` projects an exact synthetic json-v2 account/source context through real `sum-route` and host selection. | `TestRealRemainderJSONV2AdverseContextStaysUnknownNeverZeroOrUnlimited` at `apps/sum/internal/host/remainder_real_test.go:193` covers account mismatch, missing or wrong quota windows, partial or stale missing quota, an exhausted wrong window, incompatible schema, and unavailable envelope; each stays unknown rather than zero or unlimited. | Cargo | No live Remainder provider collection is run, and the Linux Remainder issue #78 packaged-release path remains manual. |
| Eligible advice | `TestApprovedRealJudgeAdviceThroughHost` in `apps/sum/internal/host/judge_real_test.go:216` runs the pinned real `sum-judge` through the Go host against a loopback TypeSafe fixture and preserves accepted reviewer application plus bounded continuation. | The same test keeps typed abstention, typed failure, timeout, unauthorized correction retention, and forged correction persistence distinct; `TestRealJudgeDigestMismatchRefusesReport` at `apps/sum/internal/host/judge_real_test.go:352` rejects a transparent tampering wrapper's mismatched digest after one loopback request; `TestRealJudgeArtifactPinMismatchStartsNothing` at `apps/sum/internal/host/judge_real_test.go:375` refuses before any loopback request. | Cargo | No live TypeSafe call or provider account is used. |

## Isolated HC 0.1.23 restart finding

`TestRealHCCoreRestartContinuityProbe` in `apps/sum/internal/host/hc_real_smoke_test.go:222` starts an isolated disposable HC 0.1.23 server with a unique session, socket, home, configuration, state, and runtime directory.
The initial generation-1 verified launch is live before restart.
`hc server stop --json` reports stopped, and `hc server start --json` preserves the same core id at generation 1.
After restart, the terminal is persisted as finished rather than live.
Core-bound readback still returns the original address, generated name, task and attempt labels, canonical workspace, argv, core id, and generation.
A send mutation to that finished terminal is refused, and host reconciliation records the intent outcome as finished.
The fixture removes its terminal, stops only its isolated server, and removes its scratch root; it never touches the default HC session or shared core.
Real HC 0.1.23 `terminal.get` emits `"template":null`, so the real-HC proof does not treat HC template metadata as available evidence.
Its binding evidence is the original core id and generation, generated terminal name, task and attempt labels, canonical workspace, exact argv, host, and account.
Unix-socket adverse coverage still proves that a conflicting nonempty template value refuses rather than being ignored.

## Verification commands

The final implementation report records the exit codes and key output for these exact commands:

```sh
MISE_ENABLE_TOOLS=go,python,node,aube MISE_RUST_VERSION=1.100.0 mise run route:build
MISE_ENABLE_TOOLS=go,python,node,aube MISE_RUST_VERSION=1.100.0 mise run judge:build
cd /Users/douglasjarquin/github/sum/.sum/dev/issue-432/apps/sum && CGO_ENABLED=0 SUM_REAL_HC_SMOKE=1 go test -count=1 -v ./internal/host ./internal/hcclient ./internal/judge ./internal/route ./internal/tui
MISE_ENABLE_TOOLS=go,python,node,aube MISE_RUST_VERSION=1.100.0 mise run test
MISE_ENABLE_TOOLS=go,python,node,aube MISE_RUST_VERSION=1.100.0 mise run lint
MISE_ENABLE_TOOLS=go,python,node,aube MISE_RUST_VERSION=1.100.0 .agents/skills/verify/scripts/sum-verify run --base 7b20fe09a1b9d7ff9119e08a0d641f9e7a816779
MISE_ENABLE_TOOLS=go,python,node,aube MISE_RUST_VERSION=1.100.0 .agents/skills/verify/scripts/sum-verify audit
```

Cargo-free verification strips Cargo from `PATH` and checks `app:build`, `app:check`, and `test` with the same mise tool selection.
The optional helper artifacts are skipped rather than fabricated in that mode.

## Remaining live and authenticated limitations

The following remain manual or unrun and are not claimed by this evidence:

- A live authenticated Codex, Devin, Grok, or Claude account journey.
- A live TypeSafe Jev request.
- A live Remainder provider collection.
- Two live operator checkouts contending in normal operation.
- A remote machine or shared production HC core.
- The Linux Remainder issue #78 packaged-release path.
- Operator consent, payment, quota consumption, or externally visible provider effects.

Disposable binary and loopback coverage proves local fail-closed behavior only within those boundaries.
