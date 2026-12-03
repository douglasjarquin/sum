# Workflow judgment consumer evidence

## Scope and baseline

Issue [#402](https://github.com/douglasjarquin/sum/issues/402) applies bounded judgments to native task and instruction workflows without adding a control plane.
Issue [#404](https://github.com/douglasjarquin/sum/issues/404) reconciles activation, abstention, fallback, and honest failure semantics across those consumers.
The merge base is `c9f56571713cfb122207658d11370809e1122ddf`, which already contains the issue #401 bounded-judgment boundary.
The final PR head identifies the committed candidate for this change.

The implementation adds `tools/judge/src/consumers.rs`, `sum-judge consumer` and `consumer-apply` CLI modes, provider-request accounting on answerer attempts, strict object-shaped CLI preflight, exact consumer-report invocation/deadline binding, printable-ASCII key preflight, eligibility-safe `sum-route` preference hints, consumer documentation in [Bounded judgments](../judgments.md), feature coverage in [the judgments feature map](../features/judgments.md), and Finish guidance for optional correction-retention/readability advice.
It adds no Cargo dependency, daemon, watcher, database, UI, credential reader, provider reset path, permission mutation path, automatic bootstrap, or native startup requirement.

## Automated offline coverage

`tools/judge/tests/consumers.rs` adds deterministic consumer tests on top of the 42 pre-existing issue #401 tests, and `tools/judge/tests/fixtures.rs` adds a provider-request regression for unavailable native/provider adapters.
The tests use scripted answerers, counting environment readers, and loopback HTTP fixtures only.
They do not use live TypeSafe credentials or network access.

The consumer suite covers:

- fixed work-kind answers routing only through caller-approved route mappings while abstention keeps the ordinary eligible route;
- invalid work-kind/profile vocabulary failing closed before invocation;
- in-vocabulary tag continuations carrying `tag_vocabulary` revisions for caller-side stale-output checks;
- missing tag vocabulary producing no judgment call, no fallback call, no key read, and no positive tag;
- correction candidates becoming scoped proposals when standing-direction write authority is absent;
- already authorized correction persistence remaining caller-written with current-file revision verification and readback;
- exact normalized deduplication against existing rules and repair lessons before any key read or answerer invocation;
- ambiguous corrections being unable to receive a positive `retain` application;
- optional unrelated routine events being suppressed only after an answered `unrelated` result with a compact suppression reason;
- every named required operational obligation passing through without a judgment call: factory reconciliation, direct user instructions, pending permission questions, authority revocations, worker failures, quota blockers, required check evidence, and required review evidence;
- advisory readability producing at most one same-draft suggestion while preserving technical findings, limitations, completion state, and approval state and never acting as a review gate;
- reviewer and computer answers remaining preferences among already eligible options, with pins, independent-review requirements, authority, and extra-provider-hop exclusions outside model control;
- zero or one eligible execution context producing zero computer placement calls and zero key reads;
- saved-reset unavailability until fresh provider inventory, waiting work, account-specific standing grant, deduplication/reconciliation, execution-time recheck, and the exact capability all exist;
- saved-reset positive output remaining only a rechecked candidate, never execution, spending, redemption, or provider mutation;
- exact inside-job grants winning before semantic classification even when the capability-gated classifier is unavailable;
- destructive, unknown, cross-scope, self-serving, or hookless inside-job requests never reaching a classifier;
- inside-job positive output remaining single-request only with no broader grant, execution, or terminal prompt typing;
- terminal abstention producing zero fallback classifier calls;
- failure using the configured authorized fallback inside the existing deadline and usage policy;
- already revoked or cancelled consumer authority producing zero invocation, while retained authority tests reject revoked, cancelled, late, or stale results before application;
- stale task revisions and stale consumer vocabulary revisions preventing positive continuations;
- executable `consumer-apply` current-authority rechecks downgrading positive continuations after revocation, stale vocabulary, or other current-state rejection without a new answerer invocation;
- exact report binding to the complete canonical invocation digest and effective caller-owned deadline, with shorter caller deadlines reapplied immediately and substituted route mappings or inflated application budgets rejected before use;
- complete near-64-KiB consumer invocations plus their generated reports and current authority fitting the bounded `consumer-apply` envelope without another provider request;
- recursive duplicate keys, unknown input members, positional arrays at typed-object boundaries in all three CLI modes, whitespace route values, reserved tag answer collisions, missing correction destination/scope or persistence revision, prohibited inside-job extra facts, and invalid printable-ASCII authorization headers failing closed before invocation or transport.

The activation suite covers:

- non-empty `TYPESAFE_API_KEY` activating the configured Jev path automatically at consumer invocation against a loopback fixture;
- unset, empty, and whitespace-only keys producing zero loopback Jev requests and `provider_request: false` for the pre-call unavailability;
- explicit `jev_disabled` producing zero key reads, zero loopback requests, and ordinary uncertainty behavior;
- slow loopback responses recording timeout/deadline failure with `provider_request: true`, so an attempted provider call is never falsely reported as zero-touch;
- unavailable native/provider adapters recording no provider request before any call exists;
- CLI consumer invocation emitting no key material on stdout or stderr;
- malformed consumer CLI input returning the typed invalid-request envelope or invalid-input consumer report nonzero;
- absent/disabled helper paths preserving the ordinary native route, a non-empty key with explicit disablement producing zero loopback POSTs, and an eligible loopback helper continuing through `consumer-apply` into `sum-route select --prefer-template` without allowing an ineligible preference to bypass selector eligibility.

The retained issue #401 suite continues to cover generic request bounds, fact shape validation, duplicate JSON keys, endpoint validation, redirect refusal, malformed/out-of-range Jev responses, authentication failure redaction, closed answer sets, fallback ordering, invocation caps, application authority, revision/revocation/cancellation/lateness guards, cancellation, and shared batch deadlines.

## Workflow documentation coverage

[Bounded judgments](../judgments.md) now documents the consumer invocation schema, strict object-only CLI JSON, data categories, zero-call gates, caller-owned consequences, uncertainty behavior, printable-ASCII key preflight, exact invocation-digest/deadline binding, and revision checks for each of the nine consumers.
[Work](../../skills/sum-work/SKILL.md), [Project Factory](../../skills/sum-project-factory/SKILL.md), [Finish](../../skills/sum-finish/SKILL.md), and [the task template](../../templates/task.md) document automatic eligible activation, deterministic fallback, compact note fields, current-authority application gates, monotonic elapsed-time retention across the consumer/apply pair, and the `sum-route` preference handoff without making the helper a native prerequisite or duplicating the existing repair-lesson capture procedure.
The routing handoff treats `--prefer-machine` as local-only template affinity: already-authorized remote or alternate-computer placement is applied before invoking `sum-route` in that target context, and a foreign machine name is never passed as a local ordering hint without that placement authority.
The feature map marks live Jev, authenticated native adoption, and real provider-hook scenarios as manual/not run.

## Non-claims and unrun scenarios

No live TypeSafe request was made.
Live service latency, availability, provider behavior, and real cost remain unobserved.
No authenticated HC workflow adoption was exercised.
No real provider-specific saved-reset inventory, account standing grant, redemption, spending, or reset support exists or is claimed.
No real native permission hook/integration gateway exists or is claimed for inside-approved-job containment.
The consumer helper never writes instructions, applies tags, suppresses events, selects reviewers or computers, resets providers, widens permissions, or types through terminal prompts; native callers remain responsible for executing or rejecting each continuation after their own current authority checks.
