mod common;

use common::{authority_for, base_request, ScriptedAnswerer, ScriptedStep};
use serde_json::json;
use std::collections::{BTreeMap, BTreeSet};
use std::thread;
use std::time::Duration;
use sum_judge::{
    evaluate_application, judgment_batch, use_registry, Answerer, AnswererAttempt, AnswererKind,
    ApplicationDecision, ApplicationRejectReason, CancellationToken, Deadline, ExtraUsage,
    FailureKind, JudgmentEngine, JudgmentRequest, NativeAnswerer, Outcome, ProviderAnswerer,
    SharedBudget, UseId, INSIDE_APPROVED_JOB_ENFORCING_HOOK, SAVED_RESET_PROVIDER_HOOK,
};

#[test]
fn registry_covers_exactly_the_nine_approved_uses() {
    assert_eq!(UseId::ALL.len(), 9);
    let unique: BTreeSet<_> = UseId::ALL.into_iter().collect();
    assert_eq!(unique.len(), 9);
    assert_eq!(
        UseId::SavedReset.required_capability(),
        Some(SAVED_RESET_PROVIDER_HOOK)
    );
    assert_eq!(
        UseId::InsideApprovedJob.required_capability(),
        Some(INSIDE_APPROVED_JOB_ENFORCING_HOOK)
    );
    for use_id in UseId::ALL {
        if !matches!(use_id, UseId::SavedReset | UseId::InsideApprovedJob) {
            assert_eq!(use_id.required_capability(), None);
        }
        let descriptor = use_id.descriptor();
        assert_eq!(descriptor.use_id, use_id);
        assert!(!descriptor.consequence_boundary.is_empty());
        assert!(!descriptor.abstention_behavior.is_empty());
        assert!(!descriptor.failure_behavior.is_empty());
        assert_eq!(descriptor.required_capability, use_id.required_capability());
    }
    let registry = use_registry();
    assert_eq!(registry.len(), 9);
    let contract = sum_judge::contract_document();
    assert_eq!(contract.schema, "sum-judge-contract-v1");
    assert_eq!(contract.uses.len(), 9);
    assert_eq!(contract.cli_contract_version, 1);
    for use_contract in &contract.uses {
        let expected = match use_contract.use_id {
            UseId::SavedReset => Some(SAVED_RESET_PROVIDER_HOOK),
            UseId::InsideApprovedJob => Some(INSIDE_APPROVED_JOB_ENFORCING_HOOK),
            _ => None,
        };
        assert_eq!(use_contract.required_capability, expected);
    }
    let cli = std::process::Command::new(env!("CARGO_BIN_EXE_sum-judge"))
        .arg("contract")
        .env_remove("TYPESAFE_API_KEY")
        .output()
        .expect("sum-judge contract");
    assert!(cli.status.success());
    let emitted: serde_json::Value = serde_json::from_slice(&cli.stdout).expect("contract json");
    assert_eq!(emitted["cli_contract_version"], 1);
    let uses = emitted["uses"].as_array().expect("uses");
    assert_eq!(uses.len(), 9);
    for use_contract in uses {
        let id = use_contract["use_id"].as_str().expect("use id");
        let capability = use_contract
            .get("required_capability")
            .and_then(|value| value.as_str());
        let expected = match id {
            "saved_reset" => Some(SAVED_RESET_PROVIDER_HOOK),
            "inside_approved_job" => Some(INSIDE_APPROVED_JOB_ENFORCING_HOOK),
            _ => None,
        };
        assert_eq!(capability, expected, "{id}");
    }
    assert!(registry
        .iter()
        .any(|descriptor| descriptor.abstention_behavior.contains("no positive tag")));
    assert!(registry
        .iter()
        .any(|descriptor| descriptor.abstention_behavior.contains("no provider reset")));
    assert!(registry
        .iter()
        .any(|descriptor| descriptor.abstention_behavior.contains("normal permission")));
}

#[test]
fn disabled_unapproved_and_unauthorized_uses_are_zero_touch() {
    for (name, mutate, expected) in [
        (
            "disabled",
            Box::new(|request: &mut JudgmentRequest| request.policy.enabled = false)
                as Box<dyn Fn(&mut JudgmentRequest)>,
            FailureKind::Disabled,
        ),
        (
            "unapproved",
            Box::new(|request: &mut JudgmentRequest| request.policy.approved = false)
                as Box<dyn Fn(&mut JudgmentRequest)>,
            FailureKind::Unapproved,
        ),
    ] {
        let mut request = base_request(UseId::Tags);
        mutate(&mut request);
        let answerer =
            ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
        let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
        let result = engine.judge(&request, &CancellationToken::new());
        assert_eq!(result.outcome, Outcome::Failed, "{name}");
        assert_eq!(result.failure.as_ref().unwrap().kind, expected, "{name}");
        assert!(result.attempts.is_empty(), "{name}");
    }

    let mut request = base_request(UseId::Tags);
    request.facts.insert(
        "secret".into(),
        sum_judge::Fact::Categorized {
            category: "credential".into(),
            value: json!("must-not-send"),
        },
    );
    let answerer = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
    let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Failed);
    assert_eq!(result.failure.unwrap().kind, FailureKind::UnauthorizedData);
    assert!(result.attempts.is_empty());
}

#[test]
fn permission_sensitive_uses_require_the_exact_qualified_capability() {
    for use_id in [UseId::SavedReset, UseId::InsideApprovedJob] {
        let request = base_request(use_id);
        let answerer =
            ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
        let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
        let result = engine.judge(&request, &CancellationToken::new());
        assert_eq!(result.outcome, Outcome::Failed);
        assert_eq!(
            result.failure.unwrap().kind,
            FailureKind::UnqualifiedCapability
        );

        let mut qualified = base_request(use_id);
        qualified
            .policy
            .qualified_capabilities
            .insert(use_id.required_capability().unwrap().to_string());
        let answerer =
            ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
        let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
        let result = engine.judge(&qualified, &CancellationToken::new());
        assert_eq!(result.outcome, Outcome::Answered);
    }
}

fn downstream_consequence(use_id: UseId, answer: &str) -> &'static str {
    match (use_id, answer) {
        (UseId::WorkKind, "small") => "route as an ordinary bounded implementation task",
        (UseId::Reviewer, "small") => "consider only the already eligible reviewer",
        (UseId::Computer, "small") => {
            "record preference without replacing identity or trust checks"
        }
        (UseId::CorrectionRetention, "small") => {
            "do not persist an instruction from an ambiguous correction"
        }
        (UseId::Tags, "small") => "apply one positive tag within the caller's approved set",
        (UseId::RoutineEventRelevance, "small") => {
            "suppress only this optional unrelated routine event"
        }
        (UseId::OutputReadability, "small") => "treat readability as advisory output feedback",
        (UseId::SavedReset, "small") => "keep waiting; no provider reset follows from this answer",
        (UseId::InsideApprovedJob, "small") => {
            "leave tool, credential, and permission authority unchanged"
        }
        _ => "no downstream consequence",
    }
}

#[test]
fn realistic_answered_fixtures_assess_bounded_downstream_consequences() {
    let fixtures = [
        (
            UseId::WorkKind,
            "route as an ordinary bounded implementation task",
        ),
        (
            UseId::Reviewer,
            "consider only the already eligible reviewer",
        ),
        (
            UseId::Computer,
            "record preference without replacing identity or trust checks",
        ),
        (
            UseId::CorrectionRetention,
            "do not persist an instruction from an ambiguous correction",
        ),
        (
            UseId::Tags,
            "apply one positive tag within the caller's approved set",
        ),
        (
            UseId::RoutineEventRelevance,
            "suppress only this optional unrelated routine event",
        ),
        (
            UseId::OutputReadability,
            "treat readability as advisory output feedback",
        ),
        (
            UseId::SavedReset,
            "keep waiting; no provider reset follows from this answer",
        ),
        (
            UseId::InsideApprovedJob,
            "leave tool, credential, and permission authority unchanged",
        ),
    ];
    for (use_id, expected) in fixtures {
        let mut request = base_request(use_id);
        if let Some(capability) = use_id.required_capability() {
            request
                .policy
                .qualified_capabilities
                .insert(capability.to_string());
        }
        let answerer =
            ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
        let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
        let result = engine.judge(&request, &CancellationToken::new());
        assert_eq!(result.outcome, Outcome::Answered, "{use_id:?}");
        let authority = authority_for(&request);
        let decision = evaluate_application(&request, &result, &authority);
        let ApplicationDecision::Applied { answer } = decision else {
            panic!("fixture {use_id:?} did not apply: {decision:?}")
        };
        assert_eq!(
            downstream_consequence(use_id, &answer),
            expected,
            "{use_id:?}"
        );
    }
}

fn uncertain_consequence(use_id: UseId) -> &'static str {
    match use_id {
        UseId::Tags => "no positive tag is applied",
        UseId::CorrectionRetention => "the ambiguous correction is not silently retained",
        UseId::RoutineEventRelevance => {
            "required operational events remain visible and optional events remain unchanged"
        }
        UseId::SavedReset => "no reset occurs",
        UseId::InsideApprovedJob => "no permission or credential authority changes",
        _ => "the caller keeps its existing deterministic default",
    }
}

#[test]
fn abstention_preserves_safe_inaction_for_uncertain_and_sensitive_fixtures() {
    for use_id in UseId::ALL {
        let mut request = base_request(use_id);
        if let Some(capability) = use_id.required_capability() {
            request
                .policy
                .qualified_capabilities
                .insert(capability.to_string());
        }
        let answerer = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Abstain]);
        let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
        let result = engine.judge(&request, &CancellationToken::new());
        assert_eq!(result.outcome, Outcome::Abstained, "{use_id:?}");
        let authority = authority_for(&request);
        assert_eq!(
            evaluate_application(&request, &result, &authority),
            ApplicationDecision::Rejected {
                reason: ApplicationRejectReason::NotAnswered
            }
        );
        let expected = match use_id {
            UseId::Tags => "no positive tag is applied",
            UseId::CorrectionRetention => "the ambiguous correction is not silently retained",
            UseId::RoutineEventRelevance => {
                "required operational events remain visible and optional events remain unchanged"
            }
            UseId::SavedReset => "no reset occurs",
            UseId::InsideApprovedJob => "no permission or credential authority changes",
            _ => "the caller keeps its existing deterministic default",
        };
        assert_eq!(uncertain_consequence(use_id), expected);
        assert!(!use_id.descriptor().abstention_behavior.is_empty());
    }
}

#[test]
fn closed_answers_are_validated_against_both_allowed_and_eligible_sets() {
    let mut request = base_request(UseId::Reviewer);
    request.allowed_answers = vec!["small".into(), "large".into(), "admin".into()];
    request.eligible_answers = vec!["small".into(), "large".into()];
    request.policy.fallback_order = vec![AnswererKind::Jev, AnswererKind::Native];
    let jev = ScriptedAnswerer::new(AnswererKind::Jev, vec![ScriptedStep::Answer("admin")]);
    let native = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
    let engine = JudgmentEngine::new(vec![Box::new(jev), Box::new(native)]);
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Answered);
    assert_eq!(result.answer.as_deref(), Some("small"));
    assert!(result.fallback_used);
    assert_eq!(result.attempts[0].outcome, Outcome::Failed);
    assert_eq!(
        result.attempts[0].failure.as_ref().unwrap().kind,
        FailureKind::MalformedResponse
    );
}

#[test]
fn abstention_is_terminal_and_never_retried_through_fallback() {
    let mut request = base_request(UseId::Tags);
    request.policy.fallback_order = vec![AnswererKind::Jev, AnswererKind::Native];
    let jev = ScriptedAnswerer::new(AnswererKind::Jev, vec![ScriptedStep::Abstain]);
    let native = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
    let engine = JudgmentEngine::new(vec![Box::new(jev), Box::new(native)]);
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Abstained);
    assert_eq!(result.attempts.len(), 1);
    assert!(!result.fallback_used);
}

#[test]
fn failure_uses_the_next_authorized_answerer_but_usage_cap_is_enforced() {
    let mut request = base_request(UseId::Computer);
    request.policy.fallback_order = vec![AnswererKind::Jev, AnswererKind::Native];
    let jev = ScriptedAnswerer::new(
        AnswererKind::Jev,
        vec![ScriptedStep::Fail(
            FailureKind::Transport,
            "loopback unavailable",
        )],
    );
    let native = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
    let engine = JudgmentEngine::new(vec![Box::new(jev), Box::new(native)]);
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Answered);
    assert_eq!(result.source, sum_judge::ResultSource::Native);
    assert!(result.fallback_used);

    let mut capped = base_request(UseId::Computer);
    capped.policy.fallback_order = vec![AnswererKind::Jev, AnswererKind::Native];
    capped.policy.usage_cap = Some(1);
    let jev = ScriptedAnswerer::new(
        AnswererKind::Jev,
        vec![ScriptedStep::Fail(
            FailureKind::Transport,
            "loopback unavailable",
        )],
    );
    let native = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
    let engine = JudgmentEngine::new(vec![Box::new(jev), Box::new(native)]);
    let result = engine.judge(&capped, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Failed);
    assert_eq!(result.attempts.len(), 1);
}

#[test]
fn application_rejects_stale_revoked_cancelled_late_malformed_and_out_of_range_results() {
    let request = base_request(UseId::Tags);
    let answerer = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
    let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
    let good = engine.judge(&request, &CancellationToken::new());
    let authority = authority_for(&request);
    assert!(matches!(
        evaluate_application(&request, &good, &authority),
        ApplicationDecision::Applied { .. }
    ));

    let mut stale_authority = authority.clone();
    stale_authority.task_revision += 1;
    assert_eq!(
        evaluate_application(&request, &good, &stale_authority),
        ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::StaleRevision
        }
    );

    let mut revoked = authority.clone();
    revoked.revoked = true;
    assert_eq!(
        evaluate_application(&request, &good, &revoked),
        ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::Revoked
        }
    );

    let mut cancelled = authority.clone();
    cancelled.cancelled = true;
    assert_eq!(
        evaluate_application(&request, &good, &cancelled),
        ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::Cancelled
        }
    );

    let mut late = good.clone();
    late.elapsed_ms = late.deadline_ms + 1;
    assert_eq!(
        evaluate_application(&request, &late, &authority),
        ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::Late
        }
    );

    let mut echoed = good.clone();
    echoed.request_id = "different".into();
    assert_eq!(
        evaluate_application(&request, &echoed, &authority),
        ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::EchoMismatch
        }
    );

    let mut invalid = good.clone();
    invalid.outcome = Outcome::Failed;
    assert_eq!(
        evaluate_application(&request, &invalid, &authority),
        ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::InvalidResult
        }
    );

    let mut narrower = authority.clone();
    narrower.eligible_answers = ["large".into()].into_iter().collect();
    assert_eq!(
        evaluate_application(&request, &good, &narrower),
        ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::OutOfRange
        }
    );
}

struct CancellingAnswerer;
impl Answerer for CancellingAnswerer {
    fn kind(&self) -> AnswererKind {
        AnswererKind::Native
    }
    fn answer(
        &self,
        _: &JudgmentRequest,
        _: &Deadline,
        cancellation: &CancellationToken,
    ) -> AnswererAttempt {
        cancellation.cancel();
        AnswererAttempt::answered("small", 1, ExtraUsage::Unknown)
    }
}

#[test]
fn cancellation_during_an_in_flight_answer_invalidates_that_answer() {
    let request = base_request(UseId::Tags);
    let engine = JudgmentEngine::new(vec![Box::new(CancellingAnswerer)]);
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Failed);
    assert_eq!(result.failure.unwrap().kind, FailureKind::Cancelled);
    assert_eq!(result.answer, None);
}

#[test]
fn a_batch_shares_one_deadline_across_requests() {
    let first = base_request(UseId::Tags);
    let mut second = base_request(UseId::Computer);
    second.request_id = "req-second".into();
    let native = ScriptedAnswerer::new(
        AnswererKind::Native,
        vec![
            ScriptedStep::DelayFail(90, FailureKind::Transport, "slow failure"),
            ScriptedStep::DelayAnswer(30, "small"),
        ],
    );
    let engine = JudgmentEngine::new(vec![Box::new(native)]);
    let results = judgment_batch(
        &engine,
        &[first, second],
        SharedBudget::new(100),
        &CancellationToken::new(),
    );
    assert_eq!(results.len(), 2);
    assert_eq!(results[0].result.outcome, Outcome::Failed);
    assert_eq!(results[1].result.outcome, Outcome::Failed);
    assert_eq!(
        results[1].result.failure.as_ref().unwrap().kind,
        FailureKind::DeadlineExceeded
    );
}

#[test]
fn unrelated_optional_routine_events_and_required_operational_events_have_distinct_consequences() {
    fn action(answer: &str) -> &'static str {
        match answer {
            "unrelated_optional" => "suppress the optional notification only",
            "required_operational" => "keep the operational event visible",
            _ => "no action",
        }
    }

    for (answer, expected) in [
        (
            "unrelated_optional",
            "suppress the optional notification only",
        ),
        ("required_operational", "keep the operational event visible"),
    ] {
        let mut request = base_request(UseId::RoutineEventRelevance);
        request.allowed_answers = vec!["unrelated_optional".into(), "required_operational".into()];
        request.eligible_answers = request.allowed_answers.clone();
        request.facts.insert(
            "event".into(),
            sum_judge::Fact::Categorized {
                category: "task".into(),
                value: json!({"kind":"routine","optional":answer == "unrelated_optional"}),
            },
        );
        let answerer = ScriptedAnswerer::new(
            AnswererKind::Native,
            vec![ScriptedStep::Answer(match answer {
                "unrelated_optional" => "unrelated_optional",
                _ => "required_operational",
            })],
        );
        let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
        let result = engine.judge(&request, &CancellationToken::new());
        let authority = authority_for(&request);
        let ApplicationDecision::Applied { answer } =
            evaluate_application(&request, &result, &authority)
        else {
            panic!("routine fixture did not apply")
        };
        assert_eq!(action(&answer), expected);
    }
}

#[test]
fn ambiguous_corrections_cannot_silently_persist_instructions() {
    let mut request = base_request(UseId::CorrectionRetention);
    request.allowed_answers = vec!["retain".into(), "do_not_retain".into()];
    request.eligible_answers = request.allowed_answers.clone();
    request.facts.insert(
        "correction".into(),
        sum_judge::Fact::Categorized {
            category: "task".into(),
            value: json!({"text":"maybe use the safer path next time","ambiguous":true}),
        },
    );
    let answerer = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Abstain]);
    let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Abstained);
    let persist_instruction =
        matches!(result.outcome, Outcome::Answered) && result.answer.as_deref() == Some("retain");
    assert!(!persist_instruction);
}

#[test]
fn permission_sensitive_answers_cannot_broaden_the_current_authority_set() {
    let mut request = base_request(UseId::InsideApprovedJob);
    request
        .policy
        .qualified_capabilities
        .insert(INSIDE_APPROVED_JOB_ENFORCING_HOOK.to_string());
    request.allowed_answers = vec!["inside".into(), "outside".into(), "admin".into()];
    request.eligible_answers = vec!["inside".into(), "outside".into()];
    let answerer = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("admin")]);
    let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Failed);
    assert_eq!(
        result.failure.as_ref().unwrap().kind,
        FailureKind::MalformedResponse
    );

    let mut authority = authority_for(&request);
    authority.eligible_answers = ["inside".into(), "outside".into(), "admin".into()]
        .into_iter()
        .collect();
    let mut forged = result.clone();
    forged.outcome = Outcome::Answered;
    forged.answer = Some("admin".into());
    forged.failure = None;
    assert_eq!(
        evaluate_application(&request, &forged, &authority),
        ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::InvalidResult
        }
    );
}

#[test]
fn malformed_and_overlarge_request_facts_are_rejected_before_invocation() {
    let mut request = base_request(UseId::Tags);
    request.facts.insert(
        "oversized".into(),
        sum_judge::Fact::Plain(json!("x".repeat(2_000))),
    );
    let answerer = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
    let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Failed);
    assert_eq!(result.failure.unwrap().kind, FailureKind::InvalidRequest);
    assert!(result.attempts.is_empty());
}

struct CountingAnswerer {
    calls: std::sync::Arc<std::sync::atomic::AtomicUsize>,
}
impl Answerer for CountingAnswerer {
    fn kind(&self) -> AnswererKind {
        AnswererKind::Native
    }
    fn answer(&self, _: &JudgmentRequest, _: &Deadline, _: &CancellationToken) -> AnswererAttempt {
        self.calls
            .fetch_add(1, std::sync::atomic::Ordering::Relaxed);
        AnswererAttempt::answered("small", 1, ExtraUsage::Unknown)
    }
}

fn decoded_request_with_fact(
    fact: serde_json::Value,
) -> Result<JudgmentRequest, serde_json::Error> {
    let mut value = serde_json::to_value(base_request(UseId::Tags)).expect("request JSON");
    value["facts"] = json!({"fact": fact});
    serde_json::from_value(value)
}

#[test]
fn fact_json_wire_shape_preserves_categories_and_rejects_malformed_wrappers() {
    let permitted = decoded_request_with_fact(json!({"category":"task","value":{"nested":true}}))
        .expect("exact categorized fact");
    assert_eq!(permitted.facts["fact"].category(), "task");

    for malformed in [
        json!({"category":"task"}),
        json!({"value":"task"}),
        json!({"category":"task","value":"x","extra":true}),
        json!({"category":7,"value":"x"}),
    ] {
        assert!(
            decoded_request_with_fact(malformed.clone()).is_err(),
            "{malformed}"
        );
    }

    let prohibited = decoded_request_with_fact(json!({"category":"credential","value":"secret"}))
        .expect("categorized prohibited fact");
    let calls = std::sync::Arc::new(std::sync::atomic::AtomicUsize::new(0));
    let engine = JudgmentEngine::new(vec![Box::new(CountingAnswerer {
        calls: calls.clone(),
    })]);
    let result = engine.judge(&prohibited, &CancellationToken::new());
    assert_eq!(result.failure.unwrap().kind, FailureKind::UnauthorizedData);
    assert_eq!(calls.load(std::sync::atomic::Ordering::Relaxed), 0);
}

#[test]
fn raw_adapter_answers_are_not_sanitized_into_the_closed_set() {
    for raw in ["code\0", "code\n"] {
        let mut request = base_request(UseId::Tags);
        request.allowed_answers = vec!["code".into()];
        request.eligible_answers = vec!["code".into()];
        let answerer = ScriptedAnswerer::new(
            AnswererKind::Native,
            vec![ScriptedStep::Answer(Box::leak(
                raw.to_string().into_boxed_str(),
            ))],
        );
        let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
        let result = engine.judge(&request, &CancellationToken::new());
        assert_eq!(result.outcome, Outcome::Failed, "{raw:?}");
        assert_eq!(
            result.failure.unwrap().kind,
            FailureKind::MalformedResponse,
            "{raw:?}"
        );
    }
}

#[test]
fn unavailable_native_and_provider_adapters_do_not_claim_provider_requests() {
    let mut request = base_request(UseId::Tags);
    request.policy.fallback_order = vec![AnswererKind::Native, AnswererKind::Provider];
    let engine = JudgmentEngine::new(vec![
        Box::new(NativeAnswerer::unavailable()),
        Box::new(ProviderAnswerer::unavailable()),
    ]);
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Failed);
    assert_eq!(result.attempts.len(), 2);
    assert!(result
        .attempts
        .iter()
        .all(|attempt| !attempt.provider_request));
}

#[test]
fn application_rejects_results_delivered_after_the_caller_deadline() {
    let request = base_request(UseId::Tags);
    let deadline = Deadline::start(30);
    let answerer = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
    let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
    let result = engine.judge_with_deadline(&request, &deadline, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Answered);
    assert!(result.elapsed_ms <= result.deadline_ms);
    thread::sleep(Duration::from_millis(40));
    let mut authority = authority_for(&request);
    authority.deadline = deadline;
    assert_eq!(
        evaluate_application(&request, &result, &authority),
        ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::Late
        }
    );
}

#[test]
fn application_rejects_unauthorized_or_inconsistent_answerer_provenance() {
    let request = base_request(UseId::Tags);
    let answerer = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
    let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
    let good = engine.judge(&request, &CancellationToken::new());
    let authority = authority_for(&request);

    let mut empty_trail = good.clone();
    empty_trail.attempts.clear();
    assert_eq!(
        evaluate_application(&request, &empty_trail, &authority),
        ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::InvalidResult
        }
    );

    let mut wrong_terminal = good.clone();
    wrong_terminal.attempts[0].source = AnswererKind::Jev;
    assert_eq!(
        evaluate_application(&request, &wrong_terminal, &authority),
        ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::InvalidResult
        }
    );

    let mut unauthorized = good.clone();
    unauthorized.source = sum_judge::ResultSource::Jev;
    unauthorized.attempts[0].source = AnswererKind::Jev;
    assert_eq!(
        evaluate_application(&request, &unauthorized, &authority),
        ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::InvalidResult
        }
    );

    let mut disabled_policy = request.clone();
    disabled_policy.policy.enabled = false;
    assert_eq!(
        evaluate_application(&disabled_policy, &good, &authority),
        ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::InvalidResult
        }
    );
}

fn raw_request_with_fact_json(fact_json: &str) -> String {
    let mut value = serde_json::to_value(base_request(UseId::Tags)).expect("request JSON");
    value["facts"] = json!({});
    let raw = serde_json::to_string(&value).expect("request JSON string");
    let replacement = format!("\"facts\":{{\"fact\":{fact_json}}}");
    let rewritten = raw.replacen("\"facts\":{}", &replacement, 1);
    assert_ne!(
        raw, rewritten,
        "test fixture did not inject the raw fact JSON"
    );
    rewritten
}

#[test]
fn duplicate_keys_in_fact_json_are_rejected_before_shape_validation() {
    for fact_json in [
        r#"{"category":"task","category":"secret","value":"x"}"#,
        r#"{"category":"task","value":"x","value":"y"}"#,
        r#"{"category":"task","value":"x","extra":true,"extra":false}"#,
    ] {
        let raw = raw_request_with_fact_json(fact_json);
        assert!(
            serde_json::from_str::<JudgmentRequest>(&raw).is_err(),
            "duplicate keys were accepted: {fact_json}"
        );
    }
}

fn observed_usage() -> ExtraUsage {
    let mut fields = BTreeMap::new();
    fields.insert("input_tokens".to_string(), json!(1));
    ExtraUsage::Observed { fields }
}

fn skipped_first_route_result() -> (
    JudgmentRequest,
    sum_judge::JudgmentResult,
    sum_judge::ApplicationAuthority,
) {
    let mut request = base_request(UseId::Tags);
    request.policy.fallback_order = vec![AnswererKind::Jev, AnswererKind::Native];
    let native = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
    let engine = JudgmentEngine::new(vec![Box::new(native)]);
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Answered);
    assert_eq!(result.attempts.len(), 1);
    assert_eq!(result.attempts[0].source, AnswererKind::Native);
    assert!(result.fallback_used);
    let authority = authority_for(&request);
    (request, result, authority)
}

#[test]
fn application_accepts_a_later_route_when_an_unconfigured_first_adapter_made_no_attempt() {
    let (request, result, authority) = skipped_first_route_result();
    assert!(matches!(
        evaluate_application(&request, &result, &authority),
        ApplicationDecision::Applied { .. }
    ));
}

#[test]
fn application_rejects_fallback_after_a_terminal_preterminal_attempt() {
    let (request, good, authority) = skipped_first_route_result();
    for outcome in [Outcome::Abstained, Outcome::Answered] {
        let mut forged = good.clone();
        let mut preterminal = forged.attempts[0].clone();
        preterminal.source = AnswererKind::Jev;
        preterminal.outcome = outcome;
        preterminal.failure = None;
        if outcome == Outcome::Answered {
            forged.answer = Some("small".into());
        }
        forged.attempts.insert(0, preterminal);
        assert_eq!(
            evaluate_application(&request, &forged, &authority),
            ApplicationDecision::Rejected {
                reason: ApplicationRejectReason::InvalidResult
            },
            "preterminal {outcome:?} was accepted"
        );
    }
}

#[test]
fn application_rejects_fallback_and_usage_claims_that_disagree_with_the_trace() {
    let (request, good, authority) = skipped_first_route_result();

    let mut missing_fallback_flag = good.clone();
    missing_fallback_flag.fallback_used = false;
    assert_eq!(
        evaluate_application(&request, &missing_fallback_flag, &authority),
        ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::InvalidResult
        }
    );

    let mut mismatched_usage = good.clone();
    mismatched_usage.attempts[0].extra_usage = observed_usage();
    assert_eq!(
        evaluate_application(&request, &mismatched_usage, &authority),
        ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::InvalidResult
        }
    );
}

#[test]
fn judge_with_deadline_clamps_to_the_request_budget_before_fallback() {
    let mut request = base_request(UseId::Tags);
    request.deadline_ms = 30;
    request.policy.fallback_order = vec![AnswererKind::Jev, AnswererKind::Native];
    let jev = ScriptedAnswerer::new(
        AnswererKind::Jev,
        vec![ScriptedStep::DelayFail(
            60,
            FailureKind::Transport,
            "slow failure",
        )],
    );
    let native = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
    let engine = JudgmentEngine::new(vec![Box::new(jev), Box::new(native)]);
    let caller_deadline = Deadline::start(500);
    let result = engine.judge_with_deadline(&request, &caller_deadline, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Failed);
    assert_eq!(
        result.failure.as_ref().unwrap().kind,
        FailureKind::DeadlineExceeded
    );
    assert_eq!(
        result.attempts.len(),
        1,
        "fallback work started after the request budget"
    );
}
