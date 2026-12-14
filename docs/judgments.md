# Bounded judgments

`tools/judge/` is an optional typed judgment helper for callers that already have authority to make a bounded classification.
It is not part of ordinary Sum startup and is not required by native Work, Review, Finish, or Resume.
Those procedures remain fully usable when Rust, Cargo, the helper, Jev, and `TYPESAFE_API_KEY` are absent.
To put the helper on `PATH`, run `mise run judge:install`.
That optional task builds a locked release of `tools/judge` and copies `sum-judge` into `${SUM_BIN_DIR:-$HOME/.local/bin}`.
A custom `SUM_BIN_DIR` must be an absolute path.
`mise run judge:build` builds the same binary in the checkout and leaves installation to you.
Ordinary native Sum never requires Rust, Cargo, or an installed helper.

The helper answers only the exact question supplied in one request.
It does not mutate caller state, invoke tools, launch workers, broaden permissions, purchase credits, select among credentials, reset providers, or decide that its own answer applied.
The caller keeps those decisions and must enforce them in code outside the helper.

## Uses

Only nine use identities exist.
Unknown uses have no representation in the interface.

| Use | Permitted consequence of an answered result | Required additional qualification |
| --- | --- | --- |
| `work_kind` | Choose how the caller routes an already bounded task. | none |
| `reviewer` | Prefer or reject a reviewer only inside the caller's already eligible reviewer set. | none |
| `computer` | Record a bounded computer-use preference without replacing identity, trust, readiness, or permission checks. | none |
| `correction_retention` | Decide whether a correction may be retained; uncertainty or ambiguity cannot silently persist an instruction. | none |
| `tags` | Apply only tags already approved by the caller. | none |
| `routine_event_relevance` | Suppress only an optional routine event classified as unrelated; required operational events remain visible. | none |
| `output_readability` | Treat readability classification as advisory feedback about output. | none |
| `saved_reset` | Classify whether a saved reset is relevant; no reset follows automatically. | exact qualified capability `saved-reset-provider-hook` |
| `inside_approved_job` | Classify whether work is inside an already approved job; tool, credential, model, and permission authority do not change. | exact qualified capability `inside-approved-job-enforcing-hook` |

An abstained result has no positive downstream consequence.
In particular, uncertainty does not add a tag, retain an ambiguous correction, suppress a required event, reset a provider, or change permission authority.


## Absent or disabled behavior

The helper's absence is indistinguishable from a disabled use at the consumer boundary: the caller keeps its existing deterministic or native behavior.
Switching answerers never changes native worker ownership, task authority, review responsibility, or finish authority.

| Use | Behavior when the helper is absent, disabled, abstained, or fails |
| --- | --- |
| `work_kind` | Keep the caller's existing deterministic work-kind classification. |
| `reviewer` | Use ordinary reviewer selection with no positive model preference. |
| `computer` | Preserve existing computer identity, trust, readiness, and permission handling. |
| `correction_retention` | Do not silently persist an ambiguous or uncertain instruction. |
| `tags` | Apply no positive tag. |
| `routine_event_relevance` | Keep required operational events visible and leave optional events unchanged. |
| `output_readability` | Keep existing output and readability handling. |
| `saved_reset` | Remain unavailable or wait according to qualification state, and perform no provider reset. |
| `inside_approved_job` | Preserve normal permission and credential handling. |


## App judgment grants

The optional app reads use-bound grants from the absolute file named by `SUM_JUDGMENT_GRANTS`.
That file is host configuration, not a file beside the helper and not a launch `task_grants` entry.
Place it outside the helper checkout, keep it a regular file of at most 2 MiB, and do not store `TYPESAFE_API_KEY` or any other key in it.
Each use object requires `task_id`, `approved`, `policy_revision`, `permitted_data_categories`, `qualified_capabilities`, `allowed_answerers`, `fallback_order`, `account_context`, and `usage_cap`.
`qualified_capabilities` is a typed list: an empty list authorizes no hooks, including when the host has hooks configured.
`account_context` is null or a non-secret account name.
A named account is accepted only when `SUM_ACCOUNT_EVIDENCE` lists that name.
The request's account evidence does not authorize the grant.
Both generated service definitions copy that name list the same way a foreground start reads it, and neither definition stores a key.
`usage_cap` is null or a non-negative integer carried into the invocation.
A missing, unreadable, expired, revoked, or mismatched grant refuses the advice before the key-bearing helper starts.
A foreground process reads the current file at the call.
A supervised service copies the path at setup and does not inherit a later shell.
The copied path is not rewritten when it contains a dollar sign or a percent sign.
A foreground host may read `SUM_JEV_ENDPOINT` as an optional TypeSafe endpoint override.
`sum host setup` does not copy that endpoint override into a service definition.
Loopback endpoint coverage does not qualify a live TypeSafe account.

## Native workflow consumers

`tools/judge/src/consumers.rs` implements the nine caller-owned consumers over the same judgment seam.
The CLI exposes them with `sum-judge consumer`, reading one `ConsumerInvocation` JSON object from standard input and writing one `ConsumerReport` JSON object to standard output.
This is a short-lived helper invocation only.
It never installs, builds, bootstraps, daemonizes, watches files, writes instructions, selects credentials, resets providers, or types through terminal prompts.

A consumer invocation contains the use identity, request identity, judgment policy, deadline, task and policy revisions, revocation and cancellation state, caller-supplied bounded facts, and a consumer-specific `input` object.
The runner validates applicability before constructing the engine call.
When the use is disabled, unapproved, unauthorized, unqualified, invalid, already revoked, already cancelled, or otherwise not applicable, no judgment or fallback answerer is invoked and no credential variable needs to be read.
The report contains a canonical digest of the complete invocation, the effective original deadline budget, activation state, provider-request count, optional typed judgment and application decision, caller-owned continuation, and consumer revisions.
`provider_requests` counts attempts that actually attempted external provider egress.
The key is validated before transport as printable ASCII bytes `0x21..=0x7e`, matching the HTTP header representation; control characters and non-ASCII bytes fail pre-call.
Pre-call key absence, invalid authorization-header values, endpoint rejection, cancellation, helper unavailability, and policy denial record `provider_request: false`; a failed, timed-out, malformed-response, or eligible-set-rejected HTTP attempt records `provider_request: true` rather than falsely claiming zero provider requests.

The applicable data categories are part of the explicit policy boundary.
Work-kind, routine, computer, and task facts use `task`; tag vocabulary uses `project`; correction context uses `instructions`; readability drafts use `result`; reviewer options use `review`; saved-reset and inside-job capability facts use `capability`.
If any required category is not permitted, the consumer preserves ordinary native behavior before answerer invocation.

### Consumer gates and consequences

| Consumer | Zero-call gate | Answered consequence | Uncertain, failed, stale, cancelled, or rejected result |
| --- | --- | --- | --- |
| `work_kind` | No approved route mapping exists, or the mapping leaves the fixed `plan`, `research`, `retrieval`, `reproduce`, `implement`, `fix`, `chore` vocabulary. | Choose only the mapped caller-approved route for the answered kind; role, scope, credentials, and authority do not change. | Keep the standing policy's ordinary eligible route. |
| `tags` | The explicit project vocabulary or authorized target artifact is missing. | Return one in-vocabulary tag for the caller to apply after checking current task and vocabulary revisions. | Apply no positive tag. |
| `correction_retention` | The correction text, scope, or destination is empty, or the correction exactly duplicates an existing rule or repair lesson after whitespace/case normalization. | Return a scoped proposal, or an authorized-persistence plan only when the caller already had explicit standing-direction authority; the helper writes nothing and requires current-file revision verification and readback. | Do not silently persist an ambiguous, one-off, task-specific, product-behavior, or uncertain correction. |
| `routine_event_relevance` | No owner-defined relevance condition exists, or the event is required, non-optional, or carries any required operational obligation. | Only an answered `unrelated` suppresses that optional event with a compact suppression reason. | Pass the event through normally. |
| `output_readability` | Neither explicit invocation nor a demonstrated useful readability gap exists. | Return at most one bounded revision suggestion for the same draft. | Keep the draft unchanged. |
| `reviewer` | A pin exists or at most one currently eligible reviewer remains. | Return a preference inside the already eligible set. | Use ordinary reviewer selection. |
| `computer` | A pin exists or at most one currently eligible execution context remains. | Return a preference inside the already eligible set. | Preserve ordinary computer placement. |
| `saved_reset` | Fresh provider inventory, waiting work, account-specific standing grant, deduplication/reconciliation, execution-time authority recheck, or the exact qualified capability is missing. | Return only an authorized candidate for the caller's execution-time recheck; no reset, spending, redemption, or provider mutation is performed. | Wait or remain unavailable without simulating spending or redemption. |
| `inside_approved_job` | An exact grant already matches, the hook qualification is absent, the shape is destructive or unknown, task/account/connection/action-family scope differs, or a self-serving justification is present. | Return at most single-request containment for the typed target after caller rechecks; no broader grant or terminal prompt execution occurs. | Preserve normal permission and credential handling. |

Reviewer and computer answers are preferences, not selections.
They cannot override pins, authority, independent-review requirements, identity, trust, readiness, permission checks, or exclusions for extra hidden provider hops.
A single-context computer workflow makes zero placement judgment calls.
When a preference names an approved launch template, Work may pass the reapplied identifier to `sum-route select` or `explain` as `--prefer-template`.
An already-authorized remote or alternate-computer placement decision is applied before invoking local `sum-route` in that target context.
Without that authorized placement decision, Work keeps ordinary computer placement rather than passing a foreign machine name as a local template-affinity hint.
Work passes `--prefer-machine` only when the preference exactly names the verified local machine being inspected.
Those selector hints only order already eligible candidates at the same ranking tier; they never override explicit pins, fixed helper entries, capability or quality floors, machine/project/context restrictions, quota rules, concurrency limits, or independent-review requirements.

Routine screening never suppresses required factory reconciliation, direct user instructions, pending permission questions, authority revocations, worker failures, quota blockers, required check evidence, or required review evidence.
The consumer treats every entry in `required_obligations` conservatively as required and performs no judgment call for that event.

Readability feedback is advisory only.
It does not alter technical findings, hide limitations, alter completion or approval state, delay required reporting, or act as an independent review gate.

For correction retention, callers supply the current relevant instruction/rules and repair-lesson text as bounded input.
The consumer deduplicates exact normalized duplicates before asking; semantic minimality and final write authority remain caller-owned.
An answered `retain` is not eligible at all when the caller marks the correction ambiguous, one-off, task-specific, or product behavior.


### Consumer input shapes

Consumer-specific input is intentionally small and explicit:

- `work_kind`: `goal`, optional `requested_result`, `scope`, `constraints`, and `cited_investigation`, plus `ordinary_route` and a `routes` object mapping fixed work-kind answers to caller-approved routes.
- `tags`: `artifact`, `task_summary`, `vocabulary_revision`, `vocabulary`, and `authorized_artifact`.
- `correction_retention`: `correction_reference`, `correction_text`, repeated/ambiguity/task-specific/product-behavior markers, existing rules and repair lessons, destination, scope, instructions revision, and whether standing-direction persistence is already explicitly authorized.
- `routine_event_relevance`: `routine_id`, `event_id`, `event_summary`, optional owner relevance condition, optional/required markers, and `required_obligations`.
- `output_readability`: `draft`, explicit-invocation or demonstrated-gap markers, technical findings, limitations, completion state, and approval state.
- `reviewer` and `computer`: a decision context plus options carrying `id`, `eligible`, `pinned`, `extra_provider_hop`, and small caller-owned attributes.
  Reviewer input also carries `independent_review_required`.
- `saved_reset`: booleans for fresh provider inventory, waiting work, account-specific standing grant, deduplication/reconciliation, and execution-time recheck, plus `provider_inventory_revision`.
- `inside_approved_job`: exact-grant and qualified-hook markers, `ordinary_add` or `ordinary_change` action shape, same-task/account/connection/action-family markers, self-serving-justification marker, original approved reason, and typed request target.

The typed Rust structs in `tools/judge/src/consumers.rs` are the canonical schema.
At every CLI trust boundary, JSON is parsed with recursive duplicate-object-key rejection and then explicitly checked for object-shaped typed structs before serde deserialization.
Positional arrays are invalid for the generic request, policy, consumer invocation, consumer-specific input, preference options, consumer-apply envelope, report, judgment result, attempts, failure details, continuation, and current-authority snapshot; arrays remain valid only for genuinely list-valued fields.
Unknown input members, wrong types, empty work-kind route values, reserved tag answer identifiers (`no_tag`, `abstain`, and `uncertain`), missing correction scope or destination, missing authorized-persistence current-file revision, prohibited extra inside-job facts, and empty hook-supplied inside-job reason/target fields fail closed before answerer invocation.
Preference option attributes are carried only in the explicit `attributes` object.

### Consumer revisions and application

`run_consumer` refuses already revoked or cancelled authority before invocation and evaluates answered results through `evaluate_application` before producing an initial continuation.
That initial evaluation is not authority to apply a saved positive consequence later.
Immediately before application, the caller must use `apply_consumer_report` with the exact original invocation, retained caller-owned monotonic `Deadline`, and a post-call `ConsumerAuthoritySnapshot`, or use the `sum-judge consumer-apply` CLI transport with the bound effective deadline budget and elapsed milliseconds.
The host computes that canonical digest before it starts the key-bearing consumer.
`sum-judge digest` reads one bounded consumer invocation JSON object from standard input and prints that canonical `fnv1a64:` digest without reading a key or starting a judgment.
A pinned helper whose digest output lacks the `fnv1a64:` prefix does not receive the request.
The report's `invocation_digest` must match the canonical digest recomputed over the complete supplied invocation, including route mappings, options, targets, revisions, and deadline fields.
FNV-1a 64 detects accidental invocation mismatch or corruption; it is not cryptographic collision resistance or an authentication boundary.
The exact helper identity, strict invocation schema, and current-authority application checks remain required.
The report's `deadline_ms` is the effective original budget: the smaller of the invocation's `deadline_ms` and the caller-owned deadline budget supplied when the report was produced.
In-process application clamps the retained caller-owned monotonic deadline to that same effective budget without moving its start, and the clamped effective budget must exactly match the report's bound budget.
The `consumer-apply` transport accepts only the bound effective budget plus elapsed milliseconds because it cannot carry the original monotonic clock across processes.
An inflated or mismatched effective budget fails closed before use, and deadline expiry is evaluated against the clamped clock even when a longer caller budget would otherwise remain.
The application gate reconstructs the typed request without invoking an answerer, reruns `evaluate_application` against current task/policy revisions, revocation, cancellation, deadline, and eligible answers, checks consumer-owned revisions such as `tag_vocabulary`, `instructions`, and `provider_inventory`, and recomputes the continuation.
A legitimate unanswered or failed judgment is rejected as `not_answered`; `invalid_result` is reserved for malformed result provenance.
The helper intentionally does not mutate the target artifact itself, so a stale report can never apply a tag, write an instruction, suppress an event, reset a provider, or widen permission authority by itself.

## Native activation boundary

Native Work, Project Factory, and Finish instructions consume the typed continuations only as bounded advice when `TYPESAFE_API_KEY` is non-empty, the helper is installed, and Jev is not explicitly disabled.
No separate task-policy enablement ceremony is required for the eligible automatic consumers.
Absence, disablement, uncertainty, failure, invalid input, staleness, revocation, cancellation, or deadline expiry always preserves the ordinary native path.
`saved_reset` and `inside_approved_job` remain unavailable until their exact qualified provider/hook capabilities exist.

## Request contract

A request is one bounded JSON object.
The CLI reads it from standard input and writes one JSON object to standard output.
`sum-judge contract` prints the read-only registry, including `cli_contract_version`, and does not read a key or start a judgment.
`sum-judge digest` prints only the canonical invocation digest described above and likewise does not read a key or start a judgment.
An individual generic judgment or `consumer` invocation is bounded to 64 KiB.
A `consumer-apply` envelope is bounded to 256 KiB because it carries the exact accepted invocation, its generated report, and the current authority snapshot; it is not a general state-transfer channel.
When input decodes to a request but validation or preflight rejects it, the output is the standard `JudgmentResult` failure shape.
When standard input cannot be read, exceeds the bounded size, contains recursive duplicate JSON object keys, has unknown or misspelled request members, or does not decode as a judgment request at all, the output is the typed input-error envelope `{"error":"invalid_request","failure":{"kind":"invalid_request","detail":"..."}}` and the process exits nonzero.
The library exposes the same request/result contract plus `InputErrorEnvelope` to Rust callers.
The implementation uses blocking `ureq` HTTPS plus `serde`/`serde_json`; it has no async runtime or background service.

The important fields are:

- `use_id`, one of the nine identities above.
- `request_id`, `question_id`, `question_version`, and `question`, identifying the exact versioned wording.
- `facts`, at most 16 small facts with at most 4 KiB of serialized fact values.
- `allowed_answers`, a closed set of at most 32 printable answers.
- `eligible_answers`, the caller's narrower currently eligible subset of `allowed_answers`.
- `abstention_value`, an explicit closed value distinct from every allowed answer.
- `policy`, the caller's approval and answerer policy.
- `deadline_ms`, a positive budget of at most 30 seconds.
- `task_revision` and `policy_revision`, the caller-side authority revisions being classified.

A fact may be a plain JSON value or an exact categorized wrapper object with only two fields: string `category` and JSON `value`.
A plain fact is treated as category `task`.
A fact object that contains either reserved wrapper key but is not exactly that two-field wrapper is invalid JSON input, not silently treated as plain task data.
Fact values are bounded in size and nesting depth so a request cannot become a general state transfer.
The caller must still send only the minimum specific facts needed for the question.

Policy contains explicit `enabled` and `approved` booleans, allowed answerer kinds, ordered fallback, permitted data categories, optional account context, an optional invocation cap, a Jev disable flag, and exact qualified capabilities.
Account context is bounded caller metadata for policy correlation; it is not a credential selector and is not sent as a Jev fact.
A disabled, unapproved, unauthorized-data, or unqualified use fails before any answerer is invoked.
That preflight path does not even read `TYPESAFE_API_KEY`.

## Answerers

The answerer kinds are `jev`, `native`, and `provider`.
`native` and `provider` are represented adapters in this build but report unqualified unless a caller supplies a qualified implementation through the library trait.
The `provider` kind is the external-provider extension boundary; this build claims no live provider availability, entitlement, or included billing.
They are placeholders for explicit future qualification, not hidden capability.

Jev is optional and is attempted only when policy enables and approves the use, allows and names `jev` in fallback order, does not set `jev_disabled`, and `TYPESAFE_API_KEY` is non-empty.
An unset or empty key means zero Jev network calls and normal fallback.
The helper never prints or stores the key.
It uses only `TYPESAFE_API_KEY`; it does not choose among credential stores or identities.

The production endpoint is `https://api.typesafe.ai/v1/systemone`.
`SUM_JEV_ENDPOINT` is parsed as a URL and accepted only when it is exactly that same endpoint or a loopback fixture host (`localhost`, any IPv4 loopback address in `127.0.0.0/8`, or IPv6 `::1`) used by tests.
Userinfo, lookalike prefixes, non-loopback overrides, and non-HTTP schemes are rejected before egress.
The exact parsed and validated URL is the URL used for transport, and redirects are disabled rather than followed.
The helper uses the `jev-latest` model alias and does not select a different paid route, account, or credential.

A Jev request is one TypeSafe `choice` question.
The supplied facts become the bounded `state`, the exact question wording becomes the instruction, and every allowed answer plus the explicit abstention value becomes a closed criterion.
The helper validates the response type, selected choice, confidence, probabilities, and token-usage shape.
Malformed, out-of-range, authentication, transport, timeout, and unavailable outcomes are failures that may fall back according to policy.

## Result and application authority

A result is exactly one of `answered`, `abstained`, or `failed`.
`answered` carries one closed answer.
`abstained` carries no answer and is terminal; the engine never retries it through fallback.
`failed` carries a bounded failure kind and detail.
Every result records its source, bounded answerer attempts, whether fallback was used, elapsed time, echoed request identity and revisions, and `extra_usage`.
Each attempt also records whether an external provider request was actually attempted.
`extra_usage` is `unknown` unless an answerer observed usage; the helper does not fabricate token or cost data.

A response outside `allowed_answers` or outside the caller's `eligible_answers` is malformed.
The engine does not apply it and may use the next authorized fallback answerer.
The invocation cap bounds actual answerer invocations.

Answering and application are separate.
`evaluate_application` rejects before application when the result shape or answerer provenance is invalid, its echoed identity does not match the request, the request itself fails validation or preflight policy, the reported source was not authorized by the request's fallback policy, the current task or policy revision is stale, authority has been revoked or cancelled, the result is late, the outcome is not `answered`, or the answer is outside either the request's or the current authority's eligible set.
Application lateness is checked against both the echoed bounded fields and the caller-owned monotonic `Deadline` retained in `ApplicationAuthority`.
A result delivered after that monotonic expiration is rejected even when its self-reported `elapsed_ms` appears in range.
This check is caller-side authority enforcement, not model output.

The library exposes cancellation and batch entry points.
A batch shares one budget across requests, so a slow earlier assessment cannot give a later assessment a fresh hidden deadline.
Each item's remaining budget starts when that item starts; earlier elapsed time is charged once, not subtracted twice.
`judgment_batch` returns each result with the item's monotonic `application_deadline`, which the caller must retain in `ApplicationAuthority` when deciding whether that result may apply.
When applying a single result, construct one `Deadline` first, pass it to `judge_with_deadline`, and retain the same value in `ApplicationAuthority`; the convenience `judge` entry point is for callers that do not apply the result.
Cancellation invalidates an answer that arrives while cancellation is in flight.
The short-lived CLI process has no independent retry or recovery loop; a caller that needs cancellation can stop the process or use the library.

## Example

```json
{
  "use_id": "tags",
  "request_id": "example-1",
  "question_id": "tags.summary",
  "question_version": 1,
  "question": "Which already approved tag best describes this task?",
  "facts": {
    "summary": {
      "category": "task",
      "value": "Fix a broken documentation link"
    }
  },
  "allowed_answers": ["documentation", "bugfix"],
  "abstention_value": "uncertain",
  "policy": {
    "enabled": true,
    "approved": true,
    "allowed_answerers": ["jev", "native"],
    "fallback_order": ["jev", "native"],
    "permitted_data_categories": ["task"],
    "usage_cap": 1,
    "qualified_capabilities": []
  },
  "deadline_ms": 5000,
  "task_revision": 4,
  "policy_revision": 2,
  "eligible_answers": ["documentation", "bugfix"]
}
```

Run the CLI with one such object on standard input:

```bash
cargo run --manifest-path tools/judge/Cargo.toml --quiet < request.json
```

The command is a development invocation, not a Sum prerequisite.
Use `cargo build` and invoke the resulting binary when a caller needs a short-lived helper process.

## Local verification

The Rust suite uses loopback HTTP fixtures and does not require live TypeSafe access.
It covers all nine consumer gates and continuations, activation with present/absent/empty/disabled keys, provider-request honesty for failure and timeout, terminal abstention, bounded fallback, missing tag vocabularies, single execution contexts, correction proposals and authorized persistence plans, deduplication, required routine obligations, advisory readability preservation, reviewer/computer preference limits, capability-gated unavailability, realistic classifications, redaction, disabled uses, stale revisions, revocation, cancellation, malformed and out-of-range responses, late responses, invocation caps, and shared batch deadlines.

When Cargo is available, `mise run test` runs:

```bash
cargo test --manifest-path tools/judge/Cargo.toml
```

Cargo is optional for ordinary Sum use and for the rest of the repository test suite.
When Cargo is unavailable, the mise task reports that it is skipping the Rust suite and continues the non-Rust checks.
The crate's declared minimum Rust version is 1.88, matching the locked transitive dependency graph.

## Limitations

This build implements the reusable boundary, executable consumer helpers, and native workflow guidance; it does not prove authenticated native workflow adoption.
No live TypeSafe request was needed for the loopback suite, so live service latency, live provider behavior, and real cost are outside the proof.
The helper cannot judge whether a caller's facts are semantically minimal; it can only bound their size, shape, and declared categories.
No upstream TypeSafe SLA, availability, entitlement, billing allowance, native one-shot capability, or provider capability is claimed.
The caller remains responsible for deterministic authorization and for recording why any result was applied or rejected.
