# Milestone B acceptance-boundary evidence

## Scope and baseline

Issue [#432](https://github.com/douglasjarquin/sum/issues/432) closes the Milestone B acceptance boundaries for the optional Sum application and applies the PR #441 round-three control follow-ups.
The merge base is `7b20fe09a1b9d7ff9119e08a0d641f9e7a816779`; the final candidate identity is recorded in the implementation report.
The evidence below uses disposable Git checkouts, disposable coordination directories, a real local `sum-route` release artifact, a pinned real local `sum-judge` release artifact, loopback provider fixtures, Unix-socket HC fixtures, and isolated disposable HC sessions.
It does not use live authenticated Codex, Devin, Grok, Claude, TypeSafe, or Remainder provider accounts.

## Conditional lane accounting

The canonical `mise run test` and `mise run verify` tasks build `tools/route/target/release/sum-route` and `tools/judge/target/release/sum-judge` before `mise run app:check` when Cargo is available.
Those helper builds explicitly ignore an inherited `CARGO_TARGET_DIR` and fail the task if either checkout-local release artifact is absent afterward.
`mise run app:check` forces uncached Go evidence with `go test -count=1` so a prior pass cannot be replayed after an external artifact or HC prerequisite disappears.
They preserve Cargo-free operation by skipping the optional helper builds and Rust tests when Cargo is unavailable.
The tasks record `cargo`, `hc`, and `cargo+hc` lane observations in the verifier's run-scoped conditional-lane file.
A row requiring the real release artifacts is credited only by the Cargo lane.
A row requiring the real isolated HC binary is credited only by the hc lane.
A row whose proof spans both the real resolver and the real isolated HC binary is credited only by the combined `cargo+hc` lane, so a missing either dependency cannot produce false pass credit.
The verifier recognizes the conditional driver `automated when cargo+hc is available:` because the lane name uses only the verifier's accepted command characters and is explicitly recorded by the canonical task.

## Verification matrix

| Boundary or repair | Success evidence | Refusal evidence | Conditional lane | Remaining limitation |
| --- | --- | --- | --- | --- |
| R3-F1 verified attach prevalidation and best-effort handoff | `TestAttachWorkerReturnsVerifiedSocketAndRefusesUnverifiedTargets` returns the verified generated terminal name as the attach selector plus the canonical absolute socket used by the verified original-core readback; `TestAttachWorkerReturnsCanonicalSocketForRelativeHCOverride` proves relative endpoint input becomes one canonical absolute endpoint, and `TestAttachWorkerKeepsTheVerifiedSocketWhenResolutionChanges` proves a later environment change cannot substitute the endpoint. | The same tests refuse a foreign core, wrong labels, and a wrong terminal name; `TestAttachWorkerRefusesMissingCoreBinding` refuses before contacting a core; `TestAttachWorkerReadbackTimeoutAndCloseCancellation` covers a hung readback and host close; `TestAttachCallRefusesMissingEmptyAndRelativeSocket`, `TestAttachCommandRefusesMissingEmptyAndRelativeSockets`, and `TestAttachResponseWithoutVerifiedSocketSpawnsNoProcess` prove that no fallback attach command or process is started. | plain automated | The interactive `hc attach` process remains a separate best-effort handoff because HC 0.1.23 exposes no expected-core, generation, or label arguments for attach; the verified generated terminal name is the selector, but the external process still cannot prove labels or core identity when it resolves it; no operator attaches to a live authenticated worker in this evidence. |
| R3-F2 finished readback and round-4 screen contract | `TestVerifiedControlCommandsEnforceVerifiedIdentityAndLiveMutationState` permits read-only access to a bound finished terminal in the Unix-socket fixture, `TestReadWorkerReturnsPlainScreenTextForLiveAndFinishedTerminals` proves exact plain screen text for live and finished terminals, `TestReadWorkerWirePreservesEmptyScreenPresence` proves empty screens remain present on the protocol-v2 wire, `TestReadWorkerCallRequiresScreenPresence` proves clients fail closed when screen is absent, `TestPollScreenTreatsReadOutputAsPlainTerminalText` proves downstream polling consumes plain text literally, and `TestRealHCCoreRestartContinuityProbe` reads preserved plain screen content through `readWorker` from the finished original real HC terminal after restart. | The mock test keeps finished terminals closed to mutation and refuses wrong core, label, name, and foreign-core cases; the real restart probe proves a foreign core receives zero `terminal.get` or `terminal.read` calls and rejects JSON-wrapped screen output; `TestDirectoryTrustDoesNotDecodeLiteralJSONScreen` proves literal JSON-shaped screen text cannot synthesize hidden trust confirmation keys. | `hc` lane for the real restart proof, plain automated for the mock and protocol proofs | No live provider terminal is read. |
| R3-F3 Markdown shape | `docs/judgments.md` and `docs/routing.md` split the edited multi-sentence lines into sentence-per-line Markdown. | Instruction-package documentation checks keep active links and package contracts mechanically checked. | plain automated | None. |
| R3-F4 control assertions | `TestVerifiedControlSendRetriesUnsettledOutputThroughSendWorker` in `apps/sum/internal/host/hc_control_test.go` retries unsettled output through the verified original-core path. | `TestVerifiedControlPathsUseOriginalCoreForSendKeysReadAndInterrupt` at `apps/sum/internal/host/hc_control_test.go` asserts the idle guard and makes foreign-core assertions non-vacuous. | plain automated | No live provider terminal receives input. |
| Round-3/4 bounded HC evidence and post-start containment | `TestAdmissionEvidenceReadbackTimeoutReleasesScopeMu` and `TestReconcilePublishPendingReadbackTimeoutReleasesScopeMu` prove a hung `terminal.get` times out without holding `scopeMu`; `TestRejectedStartedLaunchContainment`, `TestReconcileMatchedLiveMismatchContainsStartedTerminal`, `TestPublishPendingMismatchContainsStartedTerminal`, `TestPublishPendingGrantAndAccountRejectionContainsStartedTerminal`, `TestPublishPendingReservationRejectionContainsStartedTerminal`, `TestPublishPendingCustodyRejectionContainsStartedTerminal`, `TestStartedLaunchRecordCommitFailureContainsStartedWorker`, `TestStartedLaunchPostRecordCancellationContainsStartedWorker`, `TestHostCloseCancellationDoesNotPreventStartedWorkerContainment`, `TestInspectionErrorsContainStartedLiveRecoveryAndPublication`, and `TestMatchedLiveRecordCommitFailureContainsStartedWorker` prove verified containment after post-start rejection and recovery abandonment. | `TestRejectedStartedLaunchContainment` proves wrong generated names or labels are not killed, a successful live `terminal.kill` result is surfaced as verified containment failure, and kill failure is surfaced separately; `TestRealHCRejectedStartedLaunchIsContained` exercises the containment boundary through isolated real HC. | plain automated for the Unix-socket proofs, `hc` lane for the real smoke proof | The real HC worker is a local fake shell command rather than an authenticated provider worker. |
| Round-6/7 publication ownership and verified-template boundaries | `TestConcurrentMatchedLiveRecoveryDoesNotKillWinner` coordinates two matched-live reconcilers so the loser enters the per-intent publication lock only after the winner publishes, proving zero `terminal.kill` calls and a still-claimed winner; `TestHyphenLeadingTemplateSelectionAndPrivateCommandVerification` proves `-build` selection, private-command verification, store launch validation, CLI end-of-options argv construction, and direct `terminal.run` argv shape together. | `TestPublicationConflictOwnershipBoundaries` proves divergent intent-row and writer-row addresses plus empty containment address or generated intent name produce explicit uncertainty with zero kills; the same hyphen-template regression proves unverified hyphen-leading fixed argv remains refused; `TestPublishedWriterPostPublicationValidationFailureStillContainsTerminal` proves post-publication validation and revocation failures still perform exactly one verified kill. | plain automated | The race and ownership proofs use the Unix-socket HC fixture rather than a production shared core, and the verified template launch proof uses a synthetic local template rather than an authenticated provider worker. |
| Worktree and enrollment | `TestIsolatedFallbackLaunchesOnlyInPreparedTaskWorktree` in `apps/sum/internal/host/worktree_acceptance_test.go` proves an unselected launch stays in the prepared task worktree. | `TestIsolatedFallbackRefusesPresentHelperHoldGitFailureAndEnrollment` at `apps/sum/internal/host/worktree_acceptance_test.go` refuses a present helper artifact, a checkout-wide hold, a Git inspection failure, and helper disappearance after enrollment without falling back elsewhere. | plain automated | The launcher is scripted rather than an authenticated worker. |
| Dispatch through settlement | `TestRealHCGovernedDispatchReadbackCommitAndSettlementSmoke` in `apps/sum/internal/host/hc_governed_real_test.go` covers reserve, dispatch hold, verified readback, commit, and settlement through an isolated real HC core; `TestApprovedSocketLaunchPublishesThroughRealGovernedReservation` in `apps/sum/internal/host/hc_socket_integration_test.go` proves a later attempt receives a distinct receipt. | `TestApprovedRealReturnedCommitStateDiffersAndFailsClosed` in `apps/sum/internal/host/settlement_real_test.go` covers a differing returned state, `TestApprovedRealEmptyTerminalListDoesNotSettleNonstart` at `apps/sum/internal/host/settlement_real_test.go` covers the empty-list case, and `TestApprovedLostNonstartSettlementReplyIsNotRepeated` in `apps/sum/internal/host/hc_shared_nonstart_test.go` covers lost-reply recovery. | `cargo+hc` | The real HC worker is a local fake shell command rather than an authenticated provider worker. |
| Readback authority | `TestReadbackAuthorityAdoptsWriterOnlyWhenArgvWorkspaceAccountAndGrantMatch` in `apps/sum/internal/host/readback_authority_acceptance_test.go` adopts the writer only when argv, workspace, account, and grant all match. | `TestReadbackAuthorityRefusesMissingOrDifferentObservations` at `apps/sum/internal/host/readback_authority_acceptance_test.go` covers missing or differing argv, workspace, account, and grant; `TestAuthorityChangeBeforeDispatchRefusesBeforeTerminalRun` at `apps/sum/internal/host/readback_authority_acceptance_test.go` covers mid-flight spend, reviewer-limit, grant, and permission changes before launch. | plain automated | Account names are configuration/grant evidence, not live provider verification. |
| Cross-checkout limits | `TestApprovedRealCrossCheckoutCapsAcrossNativeAndHostRestart` in `apps/sum/internal/host/cross_checkout_limits_test.go` applies template, repository, and pool caps across a native CLI checkout and a Go host checkout through host restart. | `TestApprovedRealCrossCheckoutMutationRefusesUnknownScope` at `apps/sum/internal/host/cross_checkout_limits_test.go` covers missing pool keys, unknown repository scope, and unknown checkout scope while proving no commit occurs. | Cargo | The competing checkouts are disposable rather than two live operator checkouts. |
| Remainder context | `TestRealRemainderJSONV2ExactAccountContextProjectsThroughHostSelection` in `apps/sum/internal/host/remainder_real_test.go` projects an exact synthetic json-v2 account/source context through real `sum-route` and host selection. | `TestRealRemainderJSONV2AdverseContextStaysUnknownNeverZeroOrUnlimited` at `apps/sum/internal/host/remainder_real_test.go` covers account mismatch, missing or wrong quota windows, partial or stale missing quota, an exhausted wrong window, incompatible schema, and unavailable envelope; each stays unknown rather than zero or unlimited. | Cargo | No live Remainder provider collection is run, and the Linux Remainder issue #78 packaged-release path remains manual. |
| Eligible advice | `TestApprovedRealJudgeAdviceThroughHost` in `apps/sum/internal/host/judge_real_test.go` runs the pinned real `sum-judge` through the Go host against a loopback TypeSafe fixture and preserves accepted reviewer application plus bounded continuation. | The same test keeps typed abstention, typed failure, timeout, unauthorized correction retention, and forged correction persistence distinct; `TestRealJudgeDigestMismatchRefusesReport` at `apps/sum/internal/host/judge_real_test.go` rejects a transparent tampering wrapper's mismatched digest after one loopback request; `TestRealJudgeArtifactPinMismatchStartsNothing` at `apps/sum/internal/host/judge_real_test.go` refuses before any loopback request. | Cargo | No live TypeSafe call or provider account is used. |

## Isolated HC 0.1.23 restart finding

`TestRealHCCoreRestartContinuityProbe` starts an isolated disposable HC 0.1.23 server with a unique session, socket, home, configuration, state, and runtime directory.
The initial generation-1 verified launch is live before restart, and the probe waits until the worker marker is visible through the host-level read.
`hc server stop --json` reports stopped, and `hc server start --json` preserves the same core id at generation 1.
After restart, the terminal is persisted as finished rather than live.
Core-bound readback still returns the original address, generated name, task and attempt labels, canonical workspace, argv, core id, and generation.
Host-level `readWorker` succeeds on that correctly bound finished terminal and returns plain screen data, not a JSON envelope, containing the pre-restart worker marker.
A send mutation to that finished terminal is refused, a foreign-core fixture receives zero terminal reads, and host reconciliation records the intent outcome as finished.
The fixture removes its terminal, stops only its isolated server, and removes its scratch root; it never touches the default HC session or shared core.

`TestRealHCGovernedDispatchReadbackCommitAndSettlementSmoke` now installs a genuine isolated HC template file and launches by its template name.
Real HC 0.1.23 reports that terminal's `template` as the exact template name and reports argv in the documented `sh -c` command-scalar form.
Sum compares that scalar byte-for-byte with the revision-checked template command, parses it without a shell, and requires exact nonempty template metadata through the same fail-closed helper on publish, reconcile, and live-admission paths.
Absent, null, empty, and conflicting template observations are always-on Unix-socket adverse cases.

## Verification commands

The final implementation report records the exit codes and key output for these exact commands:

```sh
MISE_ENABLE_TOOLS=go,python,node,aube MISE_RUST_VERSION=1.100.0 mise run route:build
MISE_ENABLE_TOOLS=go,python,node,aube MISE_RUST_VERSION=1.100.0 mise run judge:build
(cd apps/sum && CGO_ENABLED=0 go test -race -count=1 -v ./internal/host ./internal/store -run 'TestConcurrent|TestLaunchAndReconcile|TestPublished|TestPublicationConflict|TestHyphen|TestRejectedStartedLaunchContainment|TestValidateLaunch')
MISE_ENABLE_TOOLS=go,python,node,aube MISE_RUST_VERSION=1.100.0 SUM_REAL_HC_SMOKE=1 mise run app:check
(cd apps/sum && CGO_ENABLED=0 SUM_REAL_HC_SMOKE=1 go test -count=1 -v ./internal/host ./internal/store ./internal/hcclient ./internal/judge ./internal/route ./internal/protocol ./internal/tui)
MISE_ENABLE_TOOLS=go,python,node,aube MISE_RUST_VERSION=1.100.0 mise run test
MISE_ENABLE_TOOLS=go,python,node,aube MISE_RUST_VERSION=1.100.0 mise run lint
MISE_ENABLE_TOOLS=go,python,node,aube MISE_RUST_VERSION=1.100.0 .agents/skills/verify/scripts/sum-verify run --base 7b20fe09a1b9d7ff9119e08a0d641f9e7a816779
MISE_ENABLE_TOOLS=go,python,node,aube MISE_RUST_VERSION=1.100.0 .agents/skills/verify/scripts/sum-verify audit
```

The canonical `app:check` invocation covers the full Go application suite, while the focused subshell invocation preserves the verbose zero-skip package evidence without changing the shell session's working directory.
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
