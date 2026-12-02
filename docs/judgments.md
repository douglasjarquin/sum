# Bounded judgments

`tools/judge/` is an optional typed judgment helper for callers that already have authority to make a bounded classification.
It is not part of ordinary Sum startup and is not required by native Work, Review, Finish, or Resume.
Those procedures remain fully usable when Rust, Cargo, the helper, Jev, and `TYPESAFE_API_KEY` are absent.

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
| `saved_reset` | Wait and perform no provider reset. |
| `inside_approved_job` | Preserve normal permission and credential handling. |

## Request contract

A request is one bounded JSON object.
The CLI reads it from standard input and writes one result JSON object to standard output.
The library exposes the same contract to Rust callers.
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

A fact may be a plain JSON value or an object with `category` and `value`.
A plain fact is treated as category `task`.
Fact values are bounded in size and nesting depth so a request cannot become a general state transfer.
The caller must still send only the minimum specific facts needed for the question.

Policy contains explicit `enabled` and `approved` booleans, allowed answerer kinds, ordered fallback, permitted data categories, optional account context, an optional invocation cap, a Jev disable flag, and exact qualified capabilities.
Account context is bounded caller metadata for policy correlation; it is not a credential selector and is not sent as a Jev fact.
A disabled, unapproved, unauthorized-data, or unqualified use fails before any answerer is invoked.
That preflight path does not even read `TYPESAFE_API_KEY`.

## Answerers

The answerer kinds are `jev`, `native`, and `provider`.
`native` and `provider` are represented adapters in this build but report unqualified unless a caller supplies a qualified implementation through the library trait.
The `provider` kind is the Pi/provider extension boundary; this build claims no live provider availability, entitlement, or included billing.
They are placeholders for explicit future qualification, not hidden capability.

Jev is optional and is attempted only when policy enables and approves the use, allows and names `jev` in fallback order, does not set `jev_disabled`, and `TYPESAFE_API_KEY` is non-empty.
An unset or empty key means zero Jev network calls and normal fallback.
The helper never prints or stores the key.
It uses only `TYPESAFE_API_KEY`; it does not choose among credential stores or identities.

The production endpoint is `https://api.typesafe.ai/v1/systemone`.
`SUM_JEV_ENDPOINT` is accepted only for that same endpoint or a loopback fixture endpoint used by tests.
A non-loopback override is not used for egress.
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
`extra_usage` is `unknown` unless an answerer observed usage; the helper does not fabricate token or cost data.

A response outside `allowed_answers` or outside the caller's `eligible_answers` is malformed.
The engine does not apply it and may use the next authorized fallback answerer.
The invocation cap bounds actual answerer invocations.

Answering and application are separate.
`evaluate_application` rejects before application when the result shape is invalid, its echoed identity does not match the request, the current task or policy revision is stale, authority has been revoked or cancelled, the result is late, the outcome is not `answered`, or the answer is outside either the request's or the current authority's eligible set.
This check is caller-side authority enforcement, not model output.

The library exposes cancellation and batch entry points.
A batch shares one budget across requests, so a slow earlier assessment cannot give a later assessment a fresh hidden deadline.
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
It covers realistic classifications, abstention, unrelated routine events, ambiguous corrections, permission-sensitive uses, key-present and key-absent behavior, redaction, disabled uses, stale revisions, revocation, cancellation, malformed and out-of-range responses, late responses, fallback, invocation caps, and shared batch deadlines.

When Cargo is available, `mise run test` runs:

```bash
cargo test --manifest-path tools/judge/Cargo.toml
```

Cargo is optional for ordinary Sum use and for the rest of the repository test suite.
When Cargo is unavailable, the mise task reports that it is skipping the Rust suite and continues the non-Rust checks.

## Limitations

This build is a reusable boundary and helper, not an integration into native Work, Review, Finish, or Resume.
No live TypeSafe request was needed for the loopback suite, so live service latency, live provider behavior, and real cost are outside the proof.
The helper cannot judge whether a caller's facts are semantically minimal; it can only bound their size, shape, and declared categories.
No upstream TypeSafe SLA, availability, entitlement, billing allowance, native one-shot capability, or provider capability is claimed.
The caller remains responsible for deterministic authorization and for recording why any result was applied or rejected.
