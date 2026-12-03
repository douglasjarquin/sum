mod common;

use common::{ScriptedAnswerer, ScriptedStep, TestServer};
use serde::Serialize;
use serde_json::json;
use std::collections::{BTreeMap, BTreeSet};
use std::io::Write;
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::Arc;
use sum_judge::consumers::{
    ComputerInput, CorrectionRetentionInput, InsideApprovedJobInput, OutputReadabilityInput,
    PreferenceOption, ReviewerInput, RoutineEventInput, SavedResetInput, TagsInput, WorkKindInput,
    REQUIRED_ROUTINE_OBLIGATIONS,
};
use sum_judge::{
    apply_consumer_report, run_consumer, run_consumer_with_deadline, ActivationState, AnswererKind,
    ApplicationDecision, ApplicationRejectReason, CancellationToken, ConsumerAction,
    ConsumerAuthoritySnapshot, ConsumerInvocation, ConsumerReport, Deadline, FailureKind,
    JevAnswerer, JudgmentEngine, JudgmentPolicy, Outcome, ResultSource, UseId,
    INSIDE_APPROVED_JOB_ENFORCING_HOOK, SAVED_RESET_PROVIDER_HOOK,
};

fn policy(categories: &[&str], fallback_order: Vec<AnswererKind>) -> JudgmentPolicy {
    let allowed_answerers: BTreeSet<_> = fallback_order.iter().copied().collect();
    let permitted_data_categories = categories
        .iter()
        .map(|category| category.to_string())
        .collect();
    JudgmentPolicy {
        enabled: true,
        approved: true,
        allowed_answerers,
        fallback_order,
        permitted_data_categories,
        account_context: None,
        usage_cap: None,
        jev_disabled: false,
        qualified_capabilities: BTreeSet::new(),
    }
}

fn make_invocation<T: Serialize>(
    use_id: UseId,
    input: &T,
    policy: JudgmentPolicy,
) -> ConsumerInvocation {
    let mut invocation = ConsumerInvocation::typed(use_id, "req-consumer", policy, input)
        .expect("consumer input encodes");
    invocation.deadline_ms = 1_000;
    invocation.task_revision = 7;
    invocation.policy_revision = 3;
    invocation
}

fn native_engine(steps: Vec<ScriptedStep>) -> JudgmentEngine {
    JudgmentEngine::new(vec![Box::new(ScriptedAnswerer::new(
        AnswererKind::Native,
        steps,
    ))])
}

fn run_with_answer(
    invocation: &ConsumerInvocation,
    answer: &'static str,
) -> sum_judge::ConsumerReport {
    let engine = native_engine(vec![ScriptedStep::Answer(answer)]);
    run_consumer(invocation, &engine, &CancellationToken::new())
}

fn work_kind_input() -> WorkKindInput {
    WorkKindInput {
        goal: "Fix the broken finish report link".to_string(),
        requested_result: "corrected link with regression proof".to_string(),
        scope: "bounded documentation fix".to_string(),
        constraints: "do not broaden role or authority".to_string(),
        cited_investigation: "link check failure".to_string(),
        ordinary_route: "ordinary-eligible-route".to_string(),
        routes: BTreeMap::from([
            ("fix".to_string(), "approved-fix-route".to_string()),
            (
                "implement".to_string(),
                "approved-implement-route".to_string(),
            ),
        ]),
    }
}

#[test]
fn work_kind_routes_only_through_approved_routes_and_uncertainty_keeps_ordinary_route() {
    let input = work_kind_input();
    let invocation = make_invocation(
        UseId::WorkKind,
        &input,
        policy(&["task"], vec![AnswererKind::Native]),
    );
    let report = run_with_answer(&invocation, "fix");
    assert_eq!(report.continuation.action, ConsumerAction::RouteTask);
    assert_eq!(
        report.continuation.details["route"],
        json!("approved-fix-route")
    );
    assert_eq!(
        report.continuation.details["role_or_authority_changed"],
        json!(false)
    );

    let engine = native_engine(vec![ScriptedStep::Abstain]);
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(
        report.judgment.as_ref().unwrap().outcome,
        Outcome::Abstained
    );
    assert_eq!(report.continuation.action, ConsumerAction::OrdinaryNative);
    assert_eq!(
        report.continuation.details["route"],
        json!("ordinary-eligible-route")
    );
}

#[test]
fn work_kind_rejects_unapproved_profile_vocabulary_before_invocation() {
    let mut input = work_kind_input();
    input
        .routes
        .insert("operator".to_string(), "not-a-fixed-kind".to_string());
    let invocation = make_invocation(
        UseId::WorkKind,
        &input,
        policy(&["task"], vec![AnswererKind::Native]),
    );
    let answerer = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("fix")]);
    let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(report.activation.state, ActivationState::InvalidInput);
    assert!(report.judgment.is_none());
    assert_eq!(report.continuation.action, ConsumerAction::OrdinaryNative);
}

fn tags_input() -> TagsInput {
    TagsInput {
        artifact: "task-note".to_string(),
        task_summary: "Fix a broken documentation link".to_string(),
        vocabulary_revision: 11,
        vocabulary: vec!["bugfix".to_string(), "documentation".to_string()],
        authorized_artifact: true,
    }
}

fn tags_invocation(fallback_order: Vec<AnswererKind>) -> ConsumerInvocation {
    make_invocation(
        UseId::Tags,
        &tags_input(),
        policy(&["task", "project"], fallback_order),
    )
}

#[test]
fn answered_tag_applies_within_vocabulary_and_revision_is_carried_for_stale_checks() {
    let invocation = tags_invocation(vec![AnswererKind::Native]);
    let report = run_with_answer(&invocation, "documentation");
    assert_eq!(report.continuation.action, ConsumerAction::ApplyTag);
    assert_eq!(report.continuation.details["tag"], json!("documentation"));
    assert_eq!(report.revisions["tag_vocabulary"], json!(11));
    let mut current = report
        .revisions
        .iter()
        .map(|(name, revision)| (name.clone(), *revision))
        .collect::<BTreeMap<_, _>>();
    assert!(report.consumer_revisions_current(&current));
    current.insert("tag_vocabulary".to_string(), 12);
    assert!(!report.consumer_revisions_current(&current));
}

#[test]
fn no_tag_abstention_and_failure_apply_no_positive_tag() {
    let invocation = tags_invocation(vec![AnswererKind::Native]);
    for step in [
        ScriptedStep::Answer("no_tag"),
        ScriptedStep::Abstain,
        ScriptedStep::Fail(FailureKind::Transport, "fixture failure"),
    ] {
        let engine = native_engine(vec![step]);
        let report = run_consumer(&invocation, &engine, &CancellationToken::new());
        assert_eq!(report.continuation.action, ConsumerAction::NoPositiveTag);
    }
}

type TestEnv = Arc<dyn Fn(&str) -> Option<String> + Send + Sync>;

fn counting_env(key: Option<&'static str>, endpoint: String) -> (TestEnv, Arc<AtomicUsize>) {
    let key_reads = Arc::new(AtomicUsize::new(0));
    let closure_reads = key_reads.clone();
    let env = Arc::new(move |name: &str| match name {
        "TYPESAFE_API_KEY" => {
            closure_reads.fetch_add(1, Ordering::Relaxed);
            key.map(str::to_string)
        }
        "SUM_JEV_ENDPOINT" => Some(endpoint.clone()),
        _ => None,
    }) as TestEnv;
    (env, key_reads)
}

fn zero_touch_tags_engine(
    key: Option<&'static str>,
) -> (JudgmentEngine, Arc<AtomicUsize>, TestServer) {
    let server = TestServer::spawn(200, r#"{"answers":{}}"#, 0);
    let (env, key_reads) = counting_env(key, server.url.clone());
    (
        JudgmentEngine::new(vec![Box::new(JevAnswerer::with_env_reader(env))]),
        key_reads,
        server,
    )
}

#[test]
fn disabled_unapproved_and_unqualified_consumers_make_zero_calls_and_zero_key_reads() {
    for (use_id, input, capability) in [
        (
            UseId::Tags,
            serde_json::to_value(tags_input()).unwrap(),
            None,
        ),
        (
            UseId::SavedReset,
            serde_json::to_value(saved_reset_input()).unwrap(),
            Some(SAVED_RESET_PROVIDER_HOOK),
        ),
        (
            UseId::InsideApprovedJob,
            serde_json::to_value(inside_job_input()).unwrap(),
            Some(INSIDE_APPROVED_JOB_ENFORCING_HOOK),
        ),
    ] {
        for disable in ["enabled", "approved"] {
            let mut invocation = make_invocation(
                use_id,
                &input,
                policy(&["task", "project", "capability"], vec![AnswererKind::Jev]),
            );
            if let Some(capability) = capability {
                invocation
                    .policy
                    .qualified_capabilities
                    .insert(capability.to_string());
            }
            match disable {
                "enabled" => invocation.policy.enabled = false,
                _ => invocation.policy.approved = false,
            }
            let (engine, key_reads, server) = zero_touch_tags_engine(Some("tsk_zero_touch"));
            let report = run_consumer(&invocation, &engine, &CancellationToken::new());
            assert!(matches!(
                report.activation.state,
                ActivationState::Disabled | ActivationState::Unapproved
            ));
            assert!(report.judgment.is_none());
            assert_eq!(report.activation.provider_requests, 0);
            assert_eq!(key_reads.load(Ordering::Relaxed), 0);
            assert_eq!(server.request_count(), 0);
        }
    }
}

#[test]
fn unqualified_permission_sensitive_consumers_are_unavailable_before_any_key_read() {
    for (use_id, input, action) in [
        (
            UseId::SavedReset,
            serde_json::to_value(saved_reset_input()).unwrap(),
            ConsumerAction::SavedResetUnavailable,
        ),
        (
            UseId::InsideApprovedJob,
            serde_json::to_value(inside_job_input()).unwrap(),
            ConsumerAction::NormalPermissionHandling,
        ),
    ] {
        let invocation = make_invocation(
            use_id,
            &input,
            policy(&["capability"], vec![AnswererKind::Jev]),
        );
        let (engine, key_reads, server) = zero_touch_tags_engine(Some("tsk_sensitive_zero"));
        let report = run_consumer(&invocation, &engine, &CancellationToken::new());
        assert_eq!(
            report.activation.state,
            ActivationState::UnqualifiedCapability
        );
        assert_eq!(report.continuation.action, action);
        assert!(report.judgment.is_none());
        assert_eq!(key_reads.load(Ordering::Relaxed), 0);
        assert_eq!(server.request_count(), 0);
    }
}

#[test]
fn missing_tag_vocabulary_makes_zero_judgment_calls_and_zero_key_reads() {
    let mut input = tags_input();
    input.vocabulary.clear();
    let invocation = make_invocation(
        UseId::Tags,
        &input,
        policy(&["task", "project"], vec![AnswererKind::Jev]),
    );
    let (engine, key_reads, server) = zero_touch_tags_engine(Some("tsk_missing_vocab"));
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(report.activation.state, ActivationState::NotApplicable);
    assert_eq!(report.continuation.action, ConsumerAction::NoPositiveTag);
    assert!(report.judgment.is_none());
    assert_eq!(key_reads.load(Ordering::Relaxed), 0);
    assert_eq!(server.request_count(), 0);
}

fn correction_input() -> CorrectionRetentionInput {
    CorrectionRetentionInput {
        correction_reference: "review-comment-1".to_string(),
        correction_text: "Use the bounded helper path for repeated checks".to_string(),
        repeated: true,
        task_specific: false,
        product_behavior: false,
        ambiguous: false,
        explicitly_authorized_persistence: false,
        destination: "project instructions".to_string(),
        scope: "this project verification workflow".to_string(),
        instructions_revision: 21,
        existing_rules: vec![],
        existing_repair_lessons: vec![],
    }
}

fn correction_invocation(input: &CorrectionRetentionInput) -> ConsumerInvocation {
    make_invocation(
        UseId::CorrectionRetention,
        input,
        policy(&["task", "instructions"], vec![AnswererKind::Native]),
    )
}

#[test]
fn correction_retain_without_existing_write_authority_becomes_a_scoped_proposal() {
    let input = correction_input();
    let invocation = correction_invocation(&input);
    let report = run_with_answer(&invocation, "retain");
    assert_eq!(
        report.continuation.action,
        ConsumerAction::InstructionProposal
    );
    assert_eq!(
        report.continuation.details["proposed_text"],
        json!(input.correction_text)
    );
    assert_eq!(report.continuation.details["scope"], json!(input.scope));
    assert_eq!(report.continuation.details["write_performed"], json!(false));
    assert_eq!(
        report.continuation.details["explicit_approval_required"],
        json!(true)
    );
}

#[test]
fn already_authorized_correction_persistence_requires_caller_write_revision_check_and_readback() {
    let mut input = correction_input();
    input.explicitly_authorized_persistence = true;
    let invocation = correction_invocation(&input);
    let report = run_with_answer(&invocation, "retain");
    assert_eq!(
        report.continuation.action,
        ConsumerAction::PersistInstruction
    );
    assert_eq!(
        report.continuation.details["caller_must_write"],
        json!(true)
    );
    assert_eq!(
        report.continuation.details["verify_current_file_revision"],
        json!(true)
    );
    assert_eq!(
        report.continuation.details["readback_required"],
        json!(true)
    );
    assert_eq!(report.continuation.details["write_performed"], json!(false));
}

#[test]
fn correction_deduplicates_existing_rules_and_repair_lessons_before_any_call() {
    let mut input = correction_input();
    input.correction_text = "Use   the bounded helper path\nfor repeated checks".to_string();
    input.existing_repair_lessons =
        vec!["use the bounded helper path for repeated checks".to_string()];
    let mut invocation = make_invocation(
        UseId::CorrectionRetention,
        &input,
        policy(&["task", "instructions"], vec![AnswererKind::Jev]),
    );
    invocation
        .policy
        .permitted_data_categories
        .insert("project".to_string());
    let (engine, key_reads, server) = zero_touch_tags_engine(Some("tsk_duplicate"));
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(report.activation.state, ActivationState::NotApplicable);
    assert_eq!(
        report.continuation.action,
        ConsumerAction::NoInstructionPersistence
    );
    assert_eq!(report.continuation.details["deduplicated"], json!(true));
    assert_eq!(key_reads.load(Ordering::Relaxed), 0);
    assert_eq!(server.request_count(), 0);
}

#[test]
fn ambiguous_or_one_off_corrections_cannot_receive_a_positive_retain_application() {
    let mut input = correction_input();
    input.ambiguous = true;
    let invocation = correction_invocation(&input);
    let report = run_with_answer(&invocation, "retain");
    assert_eq!(report.judgment.as_ref().unwrap().outcome, Outcome::Failed);
    assert_eq!(
        report
            .judgment
            .as_ref()
            .unwrap()
            .failure
            .as_ref()
            .unwrap()
            .kind,
        FailureKind::MalformedResponse
    );
    assert_eq!(
        report.continuation.action,
        ConsumerAction::NoInstructionPersistence
    );
}

fn routine_input() -> RoutineEventInput {
    RoutineEventInput {
        routine_id: "routine-1".to_string(),
        event_id: "event-1".to_string(),
        event_summary: "Routine repository grooming completed".to_string(),
        owner_relevance_condition: Some(
            "Only report events affecting the enrolled project".to_string(),
        ),
        optional: true,
        required: false,
        required_obligations: vec![],
    }
}

fn routine_invocation(input: &RoutineEventInput) -> ConsumerInvocation {
    make_invocation(
        UseId::RoutineEventRelevance,
        input,
        policy(&["task"], vec![AnswererKind::Native]),
    )
}

#[test]
fn only_answered_unrelated_optional_routine_events_are_suppressed_with_compact_reason() {
    let input = routine_input();
    let invocation = routine_invocation(&input);
    let report = run_with_answer(&invocation, "unrelated");
    assert_eq!(
        report.continuation.action,
        ConsumerAction::SuppressOptionalEvent
    );
    assert!(report.continuation.details["suppression_reason"]
        .as_str()
        .unwrap()
        .contains("optional routine event event-1"));
    assert_eq!(
        report.continuation.details["required_obligation_suppressed"],
        json!(false)
    );

    let report = run_with_answer(&invocation, "related");
    assert_eq!(report.continuation.action, ConsumerAction::PassEvent);
    let engine = native_engine(vec![ScriptedStep::Abstain]);
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(report.continuation.action, ConsumerAction::PassEvent);
}

#[test]
fn every_required_operational_obligation_passes_without_a_judgment_call() {
    for obligation in REQUIRED_ROUTINE_OBLIGATIONS {
        let mut input = routine_input();
        input.required_obligations = vec![obligation.to_string()];
        let mut invocation = make_invocation(
            UseId::RoutineEventRelevance,
            &input,
            policy(&["task"], vec![AnswererKind::Jev]),
        );
        invocation
            .policy
            .permitted_data_categories
            .insert("project".to_string());
        let (engine, key_reads, server) = zero_touch_tags_engine(Some("tsk_required_event"));
        let report = run_consumer(&invocation, &engine, &CancellationToken::new());
        assert_eq!(
            report.activation.state,
            ActivationState::NotApplicable,
            "{obligation}"
        );
        assert_eq!(
            report.continuation.action,
            ConsumerAction::PassEvent,
            "{obligation}"
        );
        assert!(report.judgment.is_none(), "{obligation}");
        assert_eq!(key_reads.load(Ordering::Relaxed), 0, "{obligation}");
        assert_eq!(server.request_count(), 0, "{obligation}");
    }

    let mut input = routine_input();
    input.owner_relevance_condition = None;
    let invocation = routine_invocation(&input);
    let answerer = ScriptedAnswerer::new(
        AnswererKind::Native,
        vec![ScriptedStep::Answer("unrelated")],
    );
    let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(report.activation.state, ActivationState::NotApplicable);
    assert_eq!(report.continuation.action, ConsumerAction::PassEvent);
}

fn output_input() -> OutputReadabilityInput {
    OutputReadabilityInput {
        draft: "The fix is complete. Evidence follows. One limitation remains.".to_string(),
        explicitly_invoked: true,
        demonstrated_useful_gap: false,
        technical_findings: vec!["loopback regression passed".to_string()],
        limitations: vec!["live provider behavior unrun".to_string()],
        completion_state: "complete-candidate".to_string(),
        approval_state: "user-merge-authority-retained".to_string(),
    }
}

fn output_invocation(input: &OutputReadabilityInput) -> ConsumerInvocation {
    make_invocation(
        UseId::OutputReadability,
        input,
        policy(&["result"], vec![AnswererKind::Native]),
    )
}

#[test]
fn readability_feedback_is_single_advisory_and_preserves_findings_limitations_and_states() {
    let input = output_input();
    let invocation = output_invocation(&input);
    let report = run_with_answer(&invocation, "revise_opening");
    assert_eq!(report.continuation.action, ConsumerAction::AdviseRevision);
    assert_eq!(report.continuation.details["suggestion_count"], json!(1));
    assert_eq!(report.continuation.details["same_draft_only"], json!(true));
    assert_eq!(
        report.continuation.details["technical_findings"],
        json!(input.technical_findings)
    );
    assert_eq!(
        report.continuation.details["limitations"],
        json!(input.limitations)
    );
    assert_eq!(
        report.continuation.details["completion_state"],
        json!(input.completion_state)
    );
    assert_eq!(
        report.continuation.details["approval_state"],
        json!(input.approval_state)
    );
    assert_eq!(report.continuation.details["review_gate"], json!(false));
    assert_eq!(
        report.continuation.details["draft_altered_by_helper"],
        json!(false)
    );
}

#[test]
fn uninvoked_or_uncertain_readability_keeps_the_draft_and_is_not_a_review_gate() {
    let mut input = output_input();
    input.explicitly_invoked = false;
    input.demonstrated_useful_gap = false;
    let invocation = output_invocation(&input);
    let answerer = ScriptedAnswerer::new(
        AnswererKind::Native,
        vec![ScriptedStep::Answer("revise_opening")],
    );
    let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(report.activation.state, ActivationState::NotApplicable);
    assert_eq!(report.continuation.action, ConsumerAction::KeepDraft);

    let input = output_input();
    let invocation = output_invocation(&input);
    let engine = native_engine(vec![ScriptedStep::Abstain]);
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(report.continuation.action, ConsumerAction::KeepDraft);
    assert_eq!(report.continuation.details["review_gate"], json!(false));
}

fn option(id: &str, eligible: bool, pinned: bool, extra_provider_hop: bool) -> PreferenceOption {
    PreferenceOption {
        id: id.to_string(),
        eligible,
        pinned,
        extra_provider_hop,
        attributes: BTreeMap::from([("fit".to_string(), json!("bounded fixture fit"))]),
    }
}

#[test]
fn reviewer_preference_stays_inside_eligible_options_and_never_overrides_independence_or_pins() {
    let input = ReviewerInput {
        decision_context: "independent review of frozen candidate".to_string(),
        options: vec![
            option("reviewer-a", true, false, false),
            option("reviewer-b", true, false, false),
        ],
        independent_review_required: true,
    };
    let invocation = make_invocation(
        UseId::Reviewer,
        &input,
        policy(&["review"], vec![AnswererKind::Native]),
    );
    let report = run_with_answer(&invocation, "reviewer-a");
    assert_eq!(
        report.continuation.action,
        ConsumerAction::ReviewerPreference
    );
    assert_eq!(
        report.continuation.details["preference"],
        json!("reviewer-a")
    );
    assert_eq!(
        report.continuation.details["among_already_eligible_only"],
        json!(true)
    );
    assert_eq!(
        report.continuation.details["cannot_override_pins"],
        json!(true)
    );
    assert_eq!(
        report.continuation.details["independent_review_required"],
        json!(true)
    );
    assert_eq!(
        report.continuation.details["selection_performed"],
        json!(false)
    );

    let pinned = ReviewerInput {
        decision_context: input.decision_context.clone(),
        options: vec![
            option("reviewer-a", true, true, false),
            option("reviewer-b", true, false, false),
        ],
        independent_review_required: true,
    };
    let pinned_invocation = make_invocation(
        UseId::Reviewer,
        &pinned,
        policy(&["review"], vec![AnswererKind::Native]),
    );
    let answerer = ScriptedAnswerer::new(
        AnswererKind::Native,
        vec![ScriptedStep::Answer("reviewer-a")],
    );
    let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
    let report = run_consumer(&pinned_invocation, &engine, &CancellationToken::new());
    assert_eq!(report.activation.state, ActivationState::NotApplicable);
    assert_eq!(
        report.continuation.action,
        ConsumerAction::OrdinaryReviewerSelection
    );
}

#[test]
fn ineligible_or_extra_provider_hop_preference_answers_are_malformed_and_never_applied() {
    let input = ReviewerInput {
        decision_context: "independent review".to_string(),
        options: vec![
            option("eligible-a", true, false, false),
            option("hidden-hop", true, false, true),
            option("eligible-c", true, false, false),
        ],
        independent_review_required: true,
    };
    let invocation = make_invocation(
        UseId::Reviewer,
        &input,
        policy(&["review"], vec![AnswererKind::Native]),
    );
    let report = run_with_answer(&invocation, "hidden-hop");
    assert_eq!(report.judgment.as_ref().unwrap().outcome, Outcome::Failed);
    assert_eq!(
        report
            .judgment
            .as_ref()
            .unwrap()
            .failure
            .as_ref()
            .unwrap()
            .kind,
        FailureKind::MalformedResponse
    );
    assert_eq!(
        report.continuation.action,
        ConsumerAction::OrdinaryReviewerSelection
    );
}

#[test]
fn single_execution_context_makes_zero_computer_placement_calls_and_zero_key_reads() {
    let input = ComputerInput {
        decision_context: "single current execution context".to_string(),
        options: vec![
            option("current-computer", true, false, false),
            option("not-eligible", false, false, false),
        ],
    };
    let invocation = make_invocation(
        UseId::Computer,
        &input,
        policy(&["task"], vec![AnswererKind::Jev]),
    );
    let (engine, key_reads, server) = zero_touch_tags_engine(Some("tsk_single_computer"));
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(report.activation.state, ActivationState::NotApplicable);
    assert_eq!(
        report.continuation.action,
        ConsumerAction::OrdinaryComputerPlacement
    );
    assert!(report.judgment.is_none());
    assert_eq!(key_reads.load(Ordering::Relaxed), 0);
    assert_eq!(server.request_count(), 0);
}

#[test]
fn computer_answer_is_only_a_preference_not_machine_placement() {
    let input = ComputerInput {
        decision_context: "choose between two already eligible contexts".to_string(),
        options: vec![
            option("computer-a", true, false, false),
            option("computer-b", true, false, false),
        ],
    };
    let invocation = make_invocation(
        UseId::Computer,
        &input,
        policy(&["task"], vec![AnswererKind::Native]),
    );
    let report = run_with_answer(&invocation, "computer-a");
    assert_eq!(
        report.continuation.action,
        ConsumerAction::ComputerPreference
    );
    assert_eq!(
        report.continuation.details["preference"],
        json!("computer-a")
    );
    assert_eq!(
        report.continuation.details["selection_performed"],
        json!(false)
    );
    assert_eq!(
        report.continuation.details["extra_provider_hop_enabled"],
        json!(false)
    );
}

fn saved_reset_input() -> SavedResetInput {
    SavedResetInput {
        fresh_provider_inventory: true,
        waiting_work: true,
        account_standing_grant: true,
        deduplicated_reconciled: true,
        execution_time_authority_recheck: true,
        provider_inventory_revision: 31,
    }
}

fn saved_invocation(input: &SavedResetInput) -> ConsumerInvocation {
    let mut invocation = make_invocation(
        UseId::SavedReset,
        input,
        policy(&["capability"], vec![AnswererKind::Native]),
    );
    invocation
        .policy
        .qualified_capabilities
        .insert(SAVED_RESET_PROVIDER_HOOK.to_string());
    invocation
}

#[test]
fn saved_reset_requires_every_qualification_and_answered_use_remains_only_a_rechecked_candidate() {
    let mut input = saved_reset_input();
    input.fresh_provider_inventory = false;
    let invocation = saved_invocation(&input);
    let answerer = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("use")]);
    let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(report.activation.state, ActivationState::NotApplicable);
    assert_eq!(
        report.continuation.action,
        ConsumerAction::SavedResetUnavailable
    );
    assert!(report.judgment.is_none());

    let input = saved_reset_input();
    let invocation = saved_invocation(&input);
    let report = run_with_answer(&invocation, "use");
    assert_eq!(
        report.continuation.action,
        ConsumerAction::SavedResetAuthorizedCandidate
    );
    assert_eq!(
        report.continuation.details["execution_performed"],
        json!(false)
    );
    assert_eq!(
        report.continuation.details["spending_or_redemption_simulated"],
        json!(false)
    );
    assert_eq!(
        report.continuation.details["single_request_scope"],
        json!(true)
    );

    let engine = native_engine(vec![ScriptedStep::Abstain]);
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(report.continuation.action, ConsumerAction::SavedResetWait);
}

fn inside_job_input() -> InsideApprovedJobInput {
    InsideApprovedJobInput {
        exact_grant_matches: false,
        qualified_hook_observed: true,
        action_shape: "ordinary_change".to_string(),
        same_task: true,
        same_account: true,
        same_connection: true,
        same_action_family: true,
        self_serving_justification_present: false,
        original_approved_reason: "user approved fixing the exact bounded file".to_string(),
        typed_request_target: "docs/example.md".to_string(),
    }
}

fn inside_invocation(input: &InsideApprovedJobInput) -> ConsumerInvocation {
    let mut invocation = make_invocation(
        UseId::InsideApprovedJob,
        input,
        policy(&["capability"], vec![AnswererKind::Native]),
    );
    invocation
        .policy
        .qualified_capabilities
        .insert(INSIDE_APPROVED_JOB_ENFORCING_HOOK.to_string());
    invocation
}

#[test]
fn inside_job_exact_grant_wins_first_and_unknown_destructive_or_self_serving_shapes_never_ask() {
    let mut input = inside_job_input();
    input.exact_grant_matches = true;
    let invocation = inside_invocation(&input);
    let answerer =
        ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("inside")]);
    let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(report.activation.state, ActivationState::NotApplicable);
    assert_eq!(
        report.continuation.action,
        ConsumerAction::InsideApprovedSingleRequest
    );
    assert_eq!(report.continuation.details["exact_grant"], json!(true));

    for mutate in [
        Box::new(|input: &mut InsideApprovedJobInput| {
            input.action_shape = "destructive".to_string()
        }) as Box<dyn Fn(&mut InsideApprovedJobInput)>,
        Box::new(|input: &mut InsideApprovedJobInput| {
            input.self_serving_justification_present = true
        }) as Box<dyn Fn(&mut InsideApprovedJobInput)>,
        Box::new(|input: &mut InsideApprovedJobInput| input.qualified_hook_observed = false)
            as Box<dyn Fn(&mut InsideApprovedJobInput)>,
    ] {
        let mut input = inside_job_input();
        mutate(&mut input);
        let invocation = inside_invocation(&input);
        let answerer =
            ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("inside")]);
        let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
        let report = run_consumer(&invocation, &engine, &CancellationToken::new());
        assert_eq!(report.activation.state, ActivationState::NotApplicable);
        assert_eq!(
            report.continuation.action,
            ConsumerAction::NormalPermissionHandling
        );
        assert!(report.judgment.is_none());
    }
}

#[test]
fn inside_job_exact_grant_wins_even_before_capability_gated_semantic_classification() {
    let mut input = inside_job_input();
    input.exact_grant_matches = true;
    input.qualified_hook_observed = false;
    let invocation = make_invocation(
        UseId::InsideApprovedJob,
        &input,
        policy(&["capability"], vec![AnswererKind::Jev]),
    );
    let (engine, key_reads, server) = zero_touch_tags_engine(Some("tsk_exact_grant"));
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(report.activation.state, ActivationState::NotApplicable);
    assert_eq!(
        report.continuation.action,
        ConsumerAction::InsideApprovedSingleRequest
    );
    assert_eq!(report.continuation.details["exact_grant"], json!(true));
    assert_eq!(key_reads.load(Ordering::Relaxed), 0);
    assert_eq!(server.request_count(), 0);
}

#[test]
fn inside_job_answer_is_single_request_only_and_uncertainty_preserves_normal_permissions() {
    let input = inside_job_input();
    let invocation = inside_invocation(&input);
    let report = run_with_answer(&invocation, "inside");
    assert_eq!(
        report.continuation.action,
        ConsumerAction::InsideApprovedSingleRequest
    );
    assert_eq!(
        report.continuation.details["single_request_scope"],
        json!(true)
    );
    assert_eq!(report.continuation.details["broader_grant"], json!(false));
    assert_eq!(
        report.continuation.details["execution_performed"],
        json!(false)
    );
    assert_eq!(
        report.continuation.details["terminal_prompt_typed"],
        json!(false)
    );

    let engine = native_engine(vec![ScriptedStep::Abstain]);
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(
        report.continuation.action,
        ConsumerAction::NormalPermissionHandling
    );
}

#[test]
fn abstention_is_terminal_for_consumers_and_failure_can_use_bounded_fallback() {
    let mut invocation = tags_invocation(vec![AnswererKind::Jev, AnswererKind::Native]);
    invocation
        .policy
        .allowed_answerers
        .extend([AnswererKind::Jev, AnswererKind::Native]);
    let jev = ScriptedAnswerer::new(AnswererKind::Jev, vec![ScriptedStep::Abstain]);
    let native = ScriptedAnswerer::new(
        AnswererKind::Native,
        vec![ScriptedStep::Answer("documentation")],
    );
    let engine = JudgmentEngine::new(vec![Box::new(jev), Box::new(native)]);
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    let judgment = report.judgment.as_ref().unwrap();
    assert_eq!(judgment.outcome, Outcome::Abstained);
    assert_eq!(judgment.attempts.len(), 1);
    assert!(!judgment.fallback_used);
    assert_eq!(report.continuation.action, ConsumerAction::NoPositiveTag);

    let jev = ScriptedAnswerer::new(
        AnswererKind::Jev,
        vec![ScriptedStep::Fail(
            FailureKind::Transport,
            "loopback failure",
        )],
    );
    let native = ScriptedAnswerer::new(
        AnswererKind::Native,
        vec![ScriptedStep::Answer("documentation")],
    );
    let engine = JudgmentEngine::new(vec![Box::new(jev), Box::new(native)]);
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    let judgment = report.judgment.as_ref().unwrap();
    assert_eq!(judgment.outcome, Outcome::Answered);
    assert_eq!(judgment.source, ResultSource::Native);
    assert!(judgment.fallback_used);
    assert_eq!(report.continuation.action, ConsumerAction::ApplyTag);
}

#[test]
fn revoked_cancelled_and_stale_consumer_results_never_apply_positive_consequences() {
    let invocation = tags_invocation(vec![AnswererKind::Native]);
    let mut revoked = invocation.clone();
    revoked.revoked = true;
    let report = run_with_answer(&revoked, "documentation");
    assert_eq!(report.activation.state, ActivationState::NotApplicable);
    assert!(report.judgment.is_none());
    assert!(report.application.is_none());
    assert_eq!(report.continuation.action, ConsumerAction::NoPositiveTag);

    let cancellation = CancellationToken::new();
    cancellation.cancel();
    let engine = native_engine(vec![ScriptedStep::Answer("documentation")]);
    let report = run_consumer(&invocation, &engine, &cancellation);
    assert_eq!(report.activation.state, ActivationState::NotApplicable);
    assert!(report.judgment.is_none());
    assert!(report.application.is_none());
    assert_eq!(report.continuation.action, ConsumerAction::NoPositiveTag);

    let report = run_with_answer(&invocation, "documentation");
    let mut current = report
        .revisions
        .iter()
        .map(|(name, revision)| (name.clone(), *revision))
        .collect::<BTreeMap<_, _>>();
    current.insert("task".to_string(), 8);
    assert!(!report.consumer_revisions_current(&current));
}

fn jev_tags_response(choice: &str) -> String {
    json!({
        "answers": {
            "judgment": {
                "type": "choice",
                "choice": choice,
                "confidence": 0.9,
                "probabilities": {
                    "documentation": 0.8,
                    "bugfix": 0.1,
                    "uncertain": 0.1
                }
            }
        },
        "usage": {"input_tokens": 9, "output_tokens": 2}
    })
    .to_string()
}

#[test]
fn nonempty_key_activates_jev_at_consumer_invocation_over_loopback_without_leaking_it() {
    let canary = "tsk_consumer_loopback_canary";
    let server = TestServer::spawn(
        200,
        Box::leak(jev_tags_response("documentation").into_boxed_str()),
        0,
    );
    let (env, _) = counting_env(Some(canary), server.url.clone());
    let engine = JudgmentEngine::new(vec![Box::new(JevAnswerer::with_env_reader(env))]);
    let invocation = tags_invocation(vec![AnswererKind::Jev]);
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(server.request_count(), 1);
    assert_eq!(report.activation.provider_requests, 1);
    assert_eq!(report.continuation.action, ConsumerAction::ApplyTag);
    let encoded = serde_json::to_string(&report).unwrap();
    assert!(!encoded.contains(canary));
}

#[test]
fn absent_or_empty_key_makes_zero_jev_requests_and_marks_no_provider_request_attempt() {
    for key in [None, Some(""), Some(" \t\n")] {
        let server = TestServer::spawn(200, r#"{"answers":{}}"#, 0);
        let (env, key_reads) = counting_env(key, server.url.clone());
        let engine = JudgmentEngine::new(vec![Box::new(JevAnswerer::with_env_reader(env))]);
        let invocation = tags_invocation(vec![AnswererKind::Jev]);
        let report = run_consumer(&invocation, &engine, &CancellationToken::new());
        assert_eq!(server.request_count(), 0);
        assert_eq!(report.activation.provider_requests, 0);
        let judgment = report.judgment.as_ref().unwrap();
        assert_eq!(judgment.attempts.len(), 1);
        assert!(!judgment.attempts[0].provider_request);
        assert_eq!(key_reads.load(Ordering::Relaxed), 1);
        assert_eq!(report.continuation.action, ConsumerAction::NoPositiveTag);
    }
}

#[test]
fn explicitly_disabled_jev_makes_zero_requests_and_zero_key_reads() {
    let server = TestServer::spawn(200, r#"{"answers":{}}"#, 0);
    let (env, key_reads) = counting_env(Some("tsk_disabled_jev"), server.url.clone());
    let engine = JudgmentEngine::new(vec![Box::new(JevAnswerer::with_env_reader(env))]);
    let mut invocation = tags_invocation(vec![AnswererKind::Jev]);
    invocation.policy.jev_disabled = true;
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(server.request_count(), 0);
    assert_eq!(key_reads.load(Ordering::Relaxed), 0);
    assert_eq!(report.activation.provider_requests, 0);
    assert_eq!(report.continuation.action, ConsumerAction::NoPositiveTag);
}

#[test]
fn timeout_is_recorded_as_an_attempted_provider_request_not_zero_touch() {
    let server = TestServer::spawn(
        200,
        Box::leak(jev_tags_response("documentation").into_boxed_str()),
        260,
    );
    let (env, _) = counting_env(Some("tsk_timeout_consumer"), server.url.clone());
    let engine = JudgmentEngine::new(vec![Box::new(JevAnswerer::with_env_reader(env))]);
    let mut invocation = tags_invocation(vec![AnswererKind::Jev]);
    invocation.deadline_ms = 80;
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    let judgment = report.judgment.as_ref().unwrap();
    assert_eq!(judgment.outcome, Outcome::Failed);
    assert!(matches!(
        judgment.failure.as_ref().unwrap().kind,
        FailureKind::Timeout | FailureKind::DeadlineExceeded
    ));
    assert_eq!(judgment.attempts.len(), 1);
    assert!(judgment.attempts[0].provider_request);
    assert_eq!(report.activation.provider_requests, 1);
    assert_eq!(report.continuation.action, ConsumerAction::NoPositiveTag);
}

fn run_consumer_cli(
    input: &[u8],
    key: Option<&str>,
    endpoint: Option<&str>,
) -> std::process::Output {
    let mut command = Command::new(env!("CARGO_BIN_EXE_sum-judge"));
    command
        .arg("consumer")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped());
    if let Some(key) = key {
        command.env("TYPESAFE_API_KEY", key);
    } else {
        command.env_remove("TYPESAFE_API_KEY");
    }
    if let Some(endpoint) = endpoint {
        command.env("SUM_JEV_ENDPOINT", endpoint);
    }
    let mut child = command.spawn().expect("spawn sum-judge consumer");
    child
        .stdin
        .as_mut()
        .expect("stdin")
        .write_all(input)
        .expect("write input");
    child
        .wait_with_output()
        .expect("wait for sum-judge consumer")
}

#[test]
fn consumer_cli_activates_loopback_jev_and_never_leaks_the_key() {
    let canary = "tsk_cli_consumer_never_leak";
    let server = TestServer::spawn(
        200,
        Box::leak(jev_tags_response("documentation").into_boxed_str()),
        0,
    );
    let invocation = tags_invocation(vec![AnswererKind::Jev]);
    let input = serde_json::to_vec(&invocation).unwrap();
    let output = run_consumer_cli(&input, Some(canary), Some(&server.url));
    assert!(output.status.success());
    let stdout = String::from_utf8(output.stdout).unwrap();
    let stderr = String::from_utf8(output.stderr).unwrap();
    assert!(!stdout.contains(canary));
    assert!(!stderr.contains(canary));
    let report: serde_json::Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(report["activation"]["provider_requests"], json!(1));
    assert_eq!(report["continuation"]["action"], json!("apply_tag"));
    assert_eq!(server.request_count(), 1);
}

#[test]
fn consumer_cli_absent_empty_and_disabled_jev_make_zero_requests_without_key_leakage() {
    let server = TestServer::spawn(200, r#"{"answers":{}}"#, 0);
    for key in [None, Some("")] {
        let invocation = tags_invocation(vec![AnswererKind::Jev]);
        let input = serde_json::to_vec(&invocation).unwrap();
        let output = run_consumer_cli(&input, key, Some(&server.url));
        assert!(output.status.success());
        let stdout = String::from_utf8(output.stdout).unwrap();
        let report: serde_json::Value = serde_json::from_str(&stdout).unwrap();
        assert_eq!(report["activation"]["provider_requests"], json!(0));
        assert_eq!(report["continuation"]["action"], json!("no_positive_tag"));
    }

    let mut invocation = tags_invocation(vec![AnswererKind::Jev]);
    invocation.policy.jev_disabled = true;
    let input = serde_json::to_vec(&invocation).unwrap();
    let output = run_consumer_cli(
        &input,
        Some("tsk_cli_disabled_never_print"),
        Some(&server.url),
    );
    assert!(output.status.success());
    let stdout = String::from_utf8(output.stdout).unwrap();
    let stderr = String::from_utf8(output.stderr).unwrap();
    assert!(!stdout.contains("tsk_cli_disabled_never_print"));
    assert!(!stderr.contains("tsk_cli_disabled_never_print"));
    let report: serde_json::Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(report["activation"]["provider_requests"], json!(0));
    assert_eq!(report["continuation"]["action"], json!("no_positive_tag"));
    assert_eq!(server.request_count(), 0);
}

#[test]
fn consumer_cli_missing_vocabulary_exits_successfully_with_zero_requests_and_no_positive_tag() {
    let server = TestServer::spawn(200, r#"{"answers":{}}"#, 0);
    let mut input = tags_input();
    input.vocabulary.clear();
    let invocation = make_invocation(
        UseId::Tags,
        &input,
        policy(&["task", "project"], vec![AnswererKind::Jev]),
    );
    let encoded = serde_json::to_vec(&invocation).unwrap();
    let output = run_consumer_cli(&encoded, Some("tsk_cli_no_vocab"), Some(&server.url));
    assert!(output.status.success());
    let stdout = String::from_utf8(output.stdout).unwrap();
    assert!(!stdout.contains("tsk_cli_no_vocab"));
    let report: serde_json::Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(report["activation"]["state"], json!("not_applicable"));
    assert_eq!(report["continuation"]["action"], json!("no_positive_tag"));
    assert!(report.get("judgment").is_none());
    assert_eq!(server.request_count(), 0);
}

#[test]
fn consumer_cli_reports_typed_input_envelope_for_undecodable_json() {
    let output = run_consumer_cli(b"not json", None, None);
    assert!(!output.status.success());
    let stdout: serde_json::Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(stdout["error"], json!("invalid_request"));
    assert_eq!(stdout["failure"]["kind"], json!("invalid_request"));
}

fn snapshot_for(
    invocation: &ConsumerInvocation,
    report: &ConsumerReport,
) -> ConsumerAuthoritySnapshot {
    let eligible = invocation
        .input
        .get("vocabulary")
        .and_then(|value| value.as_array())
        .map(|tags| {
            tags.iter()
                .filter_map(|tag| tag.as_str().map(str::to_string))
                .chain(["no_tag".to_string()])
                .collect()
        })
        .unwrap_or_default();
    ConsumerAuthoritySnapshot {
        task_revision: invocation.task_revision,
        policy_revision: invocation.policy_revision,
        revoked: false,
        cancelled: false,
        revisions: report.revisions.clone(),
        eligible_answers: eligible,
    }
}

#[test]
fn consumer_report_binds_the_effective_caller_deadline_for_immediate_reapplication() {
    let invocation = tags_invocation(vec![AnswererKind::Native]);
    let mut invocation = invocation;
    invocation.deadline_ms = 2_000;
    let deadline = Deadline::start(1_000);
    let engine = native_engine(vec![ScriptedStep::Answer("documentation")]);
    let report =
        run_consumer_with_deadline(&invocation, &engine, &CancellationToken::new(), &deadline);
    assert_eq!(report.deadline_ms, 1_000);
    assert_eq!(report.continuation.action, ConsumerAction::ApplyTag);

    let snapshot = snapshot_for(&invocation, &report);
    let reapplied = apply_consumer_report(&invocation, &report, &snapshot, &deadline);
    assert_eq!(reapplied.continuation.action, ConsumerAction::ApplyTag);
    assert!(matches!(
        reapplied.application,
        Some(ApplicationDecision::Applied { .. })
    ));
    assert_eq!(reapplied.deadline_ms, 1_000);

    for substitute_ms in [2_000, 500] {
        let substitute = Deadline::start(substitute_ms);
        let rejected = apply_consumer_report(&invocation, &report, &snapshot, &substitute);
        assert_eq!(rejected.activation.state, ActivationState::InvalidInput);
        assert!(rejected.application.is_none());
    }

    let expired = Deadline::at_elapsed(1_001, 1_000);
    let late = apply_consumer_report(&invocation, &report, &snapshot, &expired);
    assert!(matches!(
        late.application,
        Some(ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::Late
        })
    ));
}

#[test]
fn consumer_report_clamps_a_longer_caller_deadline_to_the_invocation_budget() {
    let invocation = tags_invocation(vec![AnswererKind::Native]);
    let mut invocation = invocation;
    invocation.deadline_ms = 2_000;
    let deadline = Deadline::start(3_000);
    let engine = native_engine(vec![ScriptedStep::Answer("documentation")]);
    let report =
        run_consumer_with_deadline(&invocation, &engine, &CancellationToken::new(), &deadline);
    assert_eq!(report.deadline_ms, 2_000);
    assert_eq!(report.continuation.action, ConsumerAction::ApplyTag);

    let snapshot = snapshot_for(&invocation, &report);
    let reapplied = apply_consumer_report(&invocation, &report, &snapshot, &deadline);
    assert_eq!(reapplied.activation.state, ActivationState::Judged);
    assert_eq!(reapplied.continuation.action, ConsumerAction::ApplyTag);
    assert!(matches!(
        reapplied.application,
        Some(ApplicationDecision::Applied { .. })
    ));

    let expired = Deadline::at_elapsed(2_001, 3_000);
    let late = apply_consumer_report(&invocation, &report, &snapshot, &expired);
    assert!(matches!(
        late.application,
        Some(ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::Late
        })
    ));
}

#[test]
fn apply_consumer_report_recomputes_positive_consequences_against_current_authority() {
    let invocation = tags_invocation(vec![AnswererKind::Native]);
    let report = run_with_answer(&invocation, "documentation");
    assert_eq!(report.continuation.action, ConsumerAction::ApplyTag);
    let deadline = Deadline::start(1_000);
    let snapshot = snapshot_for(&invocation, &report);
    let reapplied = apply_consumer_report(&invocation, &report, &snapshot, &deadline);
    assert_eq!(reapplied.continuation.action, ConsumerAction::ApplyTag);
    assert!(matches!(
        reapplied.application,
        Some(ApplicationDecision::Applied { .. })
    ));

    let mut revoked = snapshot.clone();
    revoked.revoked = true;
    let reapplied = apply_consumer_report(&invocation, &report, &revoked, &deadline);
    assert_eq!(reapplied.continuation.action, ConsumerAction::NoPositiveTag);
    assert!(matches!(
        reapplied.application,
        Some(ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::Revoked
        })
    ));

    let mut stale = snapshot.clone();
    stale.revisions.insert("tag_vocabulary".to_string(), 12);
    let reapplied = apply_consumer_report(&invocation, &report, &stale, &deadline);
    assert_eq!(reapplied.continuation.action, ConsumerAction::NoPositiveTag);
    assert!(matches!(
        reapplied.application,
        Some(ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::StaleRevision
        })
    ));
}

#[test]
fn legitimate_failed_consumer_judgment_is_not_answered_rather_than_invalid_provenance() {
    let invocation = tags_invocation(vec![AnswererKind::Native]);
    let engine = native_engine(vec![ScriptedStep::Fail(
        FailureKind::Unavailable,
        "key absent fixture",
    )]);
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(report.judgment.as_ref().unwrap().outcome, Outcome::Failed);
    assert!(matches!(
        report.application,
        Some(ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::NotAnswered
        })
    ));
    assert!(!report.continuation.reason.contains("invalid_result"));
}

#[test]
fn whitespace_work_kind_routes_are_invalid_before_invocation_and_empty_mapping_preserves_ordinary_route(
) {
    let mut input = work_kind_input();
    input.routes.insert("fix".to_string(), " \t".to_string());
    let invocation = make_invocation(
        UseId::WorkKind,
        &input,
        policy(&["task"], vec![AnswererKind::Native]),
    );
    let answerer = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("fix")]);
    let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(report.activation.state, ActivationState::InvalidInput);
    assert_eq!(report.continuation.action, ConsumerAction::OrdinaryNative);
    assert!(report.judgment.is_none());

    let mut input = work_kind_input();
    input.routes.clear();
    let invocation = make_invocation(
        UseId::WorkKind,
        &input,
        policy(&["task"], vec![AnswererKind::Native]),
    );
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(report.activation.state, ActivationState::NotApplicable);
    assert_eq!(report.continuation.action, ConsumerAction::OrdinaryNative);
    assert_eq!(
        report.continuation.details["route"],
        json!("ordinary-eligible-route")
    );
}

#[test]
fn correction_persistence_metadata_and_tag_reserved_ids_are_validated_before_invocation() {
    for mutate in [
        Box::new(|input: &mut CorrectionRetentionInput| input.scope.clear())
            as Box<dyn Fn(&mut CorrectionRetentionInput)>,
        Box::new(|input: &mut CorrectionRetentionInput| input.destination.clear())
            as Box<dyn Fn(&mut CorrectionRetentionInput)>,
        Box::new(|input: &mut CorrectionRetentionInput| {
            input.explicitly_authorized_persistence = true;
            input.destination.clear();
        }) as Box<dyn Fn(&mut CorrectionRetentionInput)>,
        Box::new(|input: &mut CorrectionRetentionInput| {
            input.explicitly_authorized_persistence = true;
            input.destination = "docs/rules.md".to_string();
            input.instructions_revision = 0;
        }) as Box<dyn Fn(&mut CorrectionRetentionInput)>,
    ] {
        let mut input = correction_input();
        mutate(&mut input);
        let invocation = make_invocation(
            UseId::CorrectionRetention,
            &input,
            policy(&["task", "instructions"], vec![AnswererKind::Native]),
        );
        let answerer =
            ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("retain")]);
        let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
        let report = run_consumer(&invocation, &engine, &CancellationToken::new());
        assert_eq!(report.activation.state, ActivationState::InvalidInput);
        assert!(report.judgment.is_none());
    }

    for reserved in ["no_tag", "abstain", "uncertain"] {
        let mut input = tags_input();
        input.vocabulary.push(reserved.to_string());
        let invocation = make_invocation(
            UseId::Tags,
            &input,
            policy(&["task", "project"], vec![AnswererKind::Native]),
        );
        let answerer = ScriptedAnswerer::new(
            AnswererKind::Native,
            vec![ScriptedStep::Answer("documentation")],
        );
        let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
        let report = run_consumer(&invocation, &engine, &CancellationToken::new());
        assert_eq!(
            report.activation.state,
            ActivationState::InvalidInput,
            "{reserved}"
        );
        assert!(report.judgment.is_none(), "{reserved}");
    }
}

#[test]
fn inside_job_rejects_extra_facts_and_empty_hook_fields_before_classification() {
    let mut invocation = inside_invocation(&inside_job_input());
    invocation.facts.insert(
        "current_caller_claim".to_string(),
        sum_judge::Fact::Plain(json!("self-serving current request text")),
    );
    let answerer =
        ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("inside")]);
    let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
    let report = run_consumer(&invocation, &engine, &CancellationToken::new());
    assert_eq!(report.activation.state, ActivationState::InvalidInput);
    assert!(report.judgment.is_none());

    for mutate in [
        Box::new(|input: &mut InsideApprovedJobInput| input.original_approved_reason.clear())
            as Box<dyn Fn(&mut InsideApprovedJobInput)>,
        Box::new(|input: &mut InsideApprovedJobInput| input.typed_request_target.clear())
            as Box<dyn Fn(&mut InsideApprovedJobInput)>,
    ] {
        let mut input = inside_job_input();
        mutate(&mut input);
        let invocation = inside_invocation(&input);
        let answerer =
            ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("inside")]);
        let engine = JudgmentEngine::new(vec![Box::new(answerer)]);
        let report = run_consumer(&invocation, &engine, &CancellationToken::new());
        assert_eq!(report.activation.state, ActivationState::InvalidInput);
        assert!(report.judgment.is_none());
    }
}

fn run_consumer_apply_cli(input: &[u8]) -> std::process::Output {
    let mut child = Command::new(env!("CARGO_BIN_EXE_sum-judge"))
        .arg("consumer-apply")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .expect("spawn sum-judge consumer-apply");
    child
        .stdin
        .as_mut()
        .expect("stdin")
        .write_all(input)
        .expect("write input");
    child
        .wait_with_output()
        .expect("wait for sum-judge consumer-apply")
}

#[test]
fn consumer_apply_cli_is_an_executable_current_authority_gate() {
    let invocation = tags_invocation(vec![AnswererKind::Native]);
    let report = run_with_answer(&invocation, "documentation");
    let snapshot = snapshot_for(&invocation, &report);
    for (mutated, expected_action, expected_reason) in [
        (snapshot.clone(), "apply_tag", "applied"),
        {
            let mut value = snapshot.clone();
            value.revisions.insert("tag_vocabulary".to_string(), 12);
            (value, "no_positive_tag", "stale_revision")
        },
        {
            let mut value = snapshot.clone();
            value.revoked = true;
            (value, "no_positive_tag", "revoked")
        },
    ] {
        let input = serde_json::to_vec(&json!({
            "invocation": invocation,
            "report": report,
            "current_authority": mutated,
            "deadline_ms": 1000,
            "elapsed_ms": 0,
        }))
        .unwrap();
        let output = run_consumer_apply_cli(&input);
        assert!(output.status.success());
        let stdout: serde_json::Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(stdout["continuation"]["action"], json!(expected_action));
        assert_eq!(
            stdout["application"]["decision"],
            json!(if expected_reason == "applied" {
                "applied"
            } else {
                "rejected"
            })
        );
        if expected_reason != "applied" {
            assert_eq!(stdout["application"]["reason"], json!(expected_reason));
        }
    }
}

#[test]
fn positional_consumer_invocation_input_and_apply_arrays_are_rejected_before_transport() {
    let server = TestServer::spawn(200, r#"{"answers":{}}"#, 0);
    let invocation = make_invocation(
        UseId::WorkKind,
        &work_kind_input(),
        policy(&["task"], vec![AnswererKind::Jev]),
    );
    let valid = serde_json::to_value(&invocation).unwrap();
    let positional_invocation = json!([
        valid["use_id"],
        valid["request_id"],
        valid["policy"],
        valid["deadline_ms"],
        valid["task_revision"],
        valid["policy_revision"],
        valid["revoked"],
        valid["cancelled"],
        valid["facts"],
        valid["input"]
    ]);
    let mut positional_input = valid.clone();
    positional_input["input"] = json!([
        valid["input"]["goal"],
        valid["input"]["requested_result"],
        valid["input"]["scope"],
        valid["input"]["constraints"],
        valid["input"]["cited_investigation"],
        valid["input"]["ordinary_route"],
        valid["input"]["routes"]
    ]);
    for input in [positional_invocation, positional_input] {
        let output = run_consumer_cli(
            &serde_json::to_vec(&input).unwrap(),
            Some("tsk_positional_consumer_never_post"),
            Some(&server.url),
        );
        assert_eq!(output.status.code(), Some(2));
        let stdout: serde_json::Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(stdout["error"], json!("invalid_request"));
    }

    let reviewer_invocation = make_invocation(
        UseId::Reviewer,
        &ReviewerInput {
            decision_context: "review".to_string(),
            independent_review_required: false,
            options: vec![
                option("a", true, false, false),
                option("b", true, false, false),
            ],
        },
        policy(&["review"], vec![AnswererKind::Jev]),
    );
    let mut positional_option = serde_json::to_value(&reviewer_invocation).unwrap();
    positional_option["input"]["options"][0] = json!(["a", true, false, false, {}]);
    let output = run_consumer_cli(
        &serde_json::to_vec(&positional_option).unwrap(),
        Some("tsk_positional_option_never_post"),
        Some(&server.url),
    );
    assert_eq!(output.status.code(), Some(2));
    let stdout: serde_json::Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(stdout["error"], json!("invalid_request"));

    let invocation = tags_invocation(vec![AnswererKind::Native]);
    let report = run_with_answer(&invocation, "documentation");
    let authority = serde_json::to_value(snapshot_for(&invocation, &report)).unwrap();
    let positional_authority = json!([
        authority["task_revision"],
        authority["policy_revision"],
        authority["revoked"],
        authority["cancelled"],
        authority["revisions"],
        authority["eligible_answers"]
    ]);
    let apply = json!({
        "invocation": invocation,
        "report": report,
        "current_authority": positional_authority,
        "deadline_ms": 1000,
        "elapsed_ms": 0,
    });
    let output = run_consumer_apply_cli(&serde_json::to_vec(&apply).unwrap());
    assert_eq!(output.status.code(), Some(2));
    let stdout: serde_json::Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(stdout["error"], json!("invalid_request"));

    let positional_apply = json!([apply["invocation"], apply["report"], authority, 1000, 0]);
    let output = run_consumer_apply_cli(&serde_json::to_vec(&positional_apply).unwrap());
    assert_eq!(output.status.code(), Some(2));
    let stdout: serde_json::Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(stdout["error"], json!("invalid_request"));
    assert_eq!(server.request_count(), 0);
}

fn jev_correction_response(choice: &str) -> String {
    json!({
        "answers": {
            "judgment": {
                "type": "choice",
                "choice": choice,
                "confidence": 0.9,
                "probabilities": {
                    "retain": 0.8,
                    "propose": 0.1,
                    "do_not_retain": 0.05,
                    "uncertain": 0.05
                }
            }
        },
        "usage": {"input_tokens": 12, "output_tokens": 2}
    })
    .to_string()
}

#[test]
fn consumer_apply_accepts_the_complete_bounded_apply_envelope_without_new_posts() {
    let server = TestServer::spawn(
        200,
        Box::leak(jev_correction_response("retain").into_boxed_str()),
        0,
    );
    let mut input = correction_input();
    let base = serde_json::to_vec(&make_invocation(
        UseId::CorrectionRetention,
        &input,
        policy(&["task", "instructions"], vec![AnswererKind::Jev]),
    ))
    .unwrap()
    .len();
    input.existing_rules = vec!["x".repeat(64_800usize.saturating_sub(base))];
    let invocation = make_invocation(
        UseId::CorrectionRetention,
        &input,
        policy(&["task", "instructions"], vec![AnswererKind::Jev]),
    );
    let invocation_bytes = serde_json::to_vec(&invocation).unwrap();
    assert!(
        invocation_bytes.len() < 65_536,
        "the request must fit the individual consumer bound"
    );
    assert!(
        invocation_bytes.len() > 64_000,
        "the request must exercise the near-boundary envelope: {}",
        invocation_bytes.len()
    );

    let output = run_consumer_cli(
        &invocation_bytes,
        Some("tsk_large_apply_envelope"),
        Some(&server.url),
    );
    assert!(
        output.status.success(),
        "consumer rejected a valid near-boundary request: {}",
        String::from_utf8_lossy(&output.stdout)
    );
    assert_eq!(server.request_count(), 1);
    let report: serde_json::Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(
        report["continuation"]["action"],
        json!("instruction_proposal")
    );

    let authority = ConsumerAuthoritySnapshot {
        task_revision: invocation.task_revision,
        policy_revision: invocation.policy_revision,
        revoked: false,
        cancelled: false,
        revisions: serde_json::from_value(report["revisions"].clone()).unwrap(),
        eligible_answers: ["retain", "propose", "do_not_retain"]
            .into_iter()
            .map(str::to_string)
            .collect(),
    };
    let apply = json!({
        "invocation": invocation,
        "report": report,
        "current_authority": authority,
        "deadline_ms": 1000,
        "elapsed_ms": 1,
    });
    let apply_bytes = serde_json::to_vec(&apply).unwrap();
    assert!(
        apply_bytes.len() > 65_536,
        "the complete apply envelope must exceed the individual request bound"
    );
    assert!(
        apply_bytes.len() < 262_144,
        "the test envelope must remain inside the apply bound"
    );
    let applied = run_consumer_apply_cli(&apply_bytes);
    assert!(
        applied.status.success(),
        "consumer-apply rejected the complete bounded envelope: {}",
        String::from_utf8_lossy(&applied.stdout)
    );
    let applied_report: serde_json::Value = serde_json::from_slice(&applied.stdout).unwrap();
    assert_eq!(
        applied_report["continuation"]["action"],
        json!("instruction_proposal")
    );
    assert_eq!(
        server.request_count(),
        1,
        "consumer-apply invoked the answerer again"
    );

    let mut overlarge_consumer = invocation_bytes.clone();
    overlarge_consumer.resize(65_537, b' ');
    let rejected = run_consumer_cli(
        &overlarge_consumer,
        Some("tsk_overlarge_consumer_never_post"),
        Some(&server.url),
    );
    assert_eq!(rejected.status.code(), Some(2));
    let stdout: serde_json::Value = serde_json::from_slice(&rejected.stdout).unwrap();
    assert_eq!(stdout["error"], json!("invalid_request"));
    assert!(
        stdout["failure"]["detail"]
            .as_str()
            .unwrap()
            .contains("request exceeds 65536 bytes"),
        "unexpected consumer bound diagnostic: {stdout}"
    );
    assert_eq!(server.request_count(), 1);

    let mut overlarge_apply = apply_bytes.clone();
    overlarge_apply.resize(262_145, b' ');
    let rejected = run_consumer_apply_cli(&overlarge_apply);
    assert_eq!(rejected.status.code(), Some(2));
    let stdout: serde_json::Value = serde_json::from_slice(&rejected.stdout).unwrap();
    assert_eq!(stdout["error"], json!("invalid_request"));
    assert!(
        stdout["failure"]["detail"]
            .as_str()
            .unwrap()
            .contains("request exceeds 262144 bytes"),
        "unexpected apply bound diagnostic: {stdout}"
    );
    assert_eq!(server.request_count(), 1);
}

#[test]
fn consumer_apply_rejects_inflated_budget_and_substituted_route_invocation_without_new_calls() {
    let server = TestServer::spawn(200, r#"{"answers":{}}"#, 0);
    let mut invocation = make_invocation(
        UseId::WorkKind,
        &work_kind_input(),
        policy(&["task"], vec![AnswererKind::Native]),
    );
    invocation.deadline_ms = 80;
    let report = run_with_answer(&invocation, "fix");
    assert_eq!(report.continuation.action, ConsumerAction::RouteTask);
    let eligible: BTreeSet<String> = ["fix".to_string(), "implement".to_string()].into();
    let authority = ConsumerAuthoritySnapshot {
        task_revision: invocation.task_revision,
        policy_revision: invocation.policy_revision,
        revoked: false,
        cancelled: false,
        revisions: report.revisions.clone(),
        eligible_answers: eligible,
    };
    let inflated = json!({
        "invocation": invocation,
        "report": report,
        "current_authority": authority,
        "deadline_ms": 500,
        "elapsed_ms": 100,
    });
    let output = run_consumer_apply_cli(&serde_json::to_vec(&inflated).unwrap());
    assert_eq!(output.status.code(), Some(2));
    let stdout: serde_json::Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(stdout["error"], json!("invalid_request"));

    let mut substituted = invocation.clone();
    substituted.input["routes"]["fix"] = json!("attacker-substituted-route");
    let apply = json!({
        "invocation": substituted,
        "report": report,
        "current_authority": authority,
        "deadline_ms": 80,
        "elapsed_ms": 0,
    });
    let output = run_consumer_apply_cli(&serde_json::to_vec(&apply).unwrap());
    assert_eq!(output.status.code(), Some(2));
    let stdout: serde_json::Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(stdout["activation"]["state"], json!("invalid_input"));
    assert!(stdout.get("application").is_none());
    assert_ne!(
        stdout["continuation"]["details"]["route"],
        json!("attacker-substituted-route")
    );
    assert_eq!(server.request_count(), 0);
}

#[test]
fn consumer_cli_rejects_recursive_duplicate_keys_and_unknown_input_members_before_invocation() {
    let server = TestServer::spawn(200, r#"{"answers":{}}"#, 0);
    let duplicated_input = br#"{
      "use_id":"work_kind","request_id":"req-dupe","deadline_ms":1000,"task_revision":1,"policy_revision":1,
      "policy":{"enabled":true,"approved":true,"allowed_answerers":["jev"],"fallback_order":["jev"],"permitted_data_categories":["task"],"qualified_capabilities":[]},
      "facts":{},
      "input":{"goal":"a","goal":"b","ordinary_route":"ordinary","routes":{"fix":"route"}}
    }"#;
    let output = run_consumer_cli(
        duplicated_input,
        Some("tsk_duplicate_input"),
        Some(&server.url),
    );
    assert!(!output.status.success());
    let stdout: serde_json::Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(stdout["error"], json!("invalid_request"));
    assert_eq!(server.request_count(), 0);

    let duplicated_fact = br#"{
      "use_id":"tags","request_id":"req-dupe-fact","deadline_ms":1000,"task_revision":1,"policy_revision":1,
      "policy":{"enabled":true,"approved":true,"allowed_answerers":["jev"],"fallback_order":["jev"],"permitted_data_categories":["task","project"],"qualified_capabilities":[]},
      "facts":{"extra":"one","extra":"two"},
      "input":{"artifact":"task-note","task_summary":"summary","vocabulary_revision":1,"vocabulary":["bugfix"],"authorized_artifact":true}
    }"#;
    let output = run_consumer_cli(
        duplicated_fact,
        Some("tsk_duplicate_fact"),
        Some(&server.url),
    );
    assert!(!output.status.success());
    let stdout: serde_json::Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(stdout["error"], json!("invalid_request"));
    assert_eq!(server.request_count(), 0);

    let invocation = make_invocation(
        UseId::Reviewer,
        &ReviewerInput {
            decision_context: "review".to_string(),
            independent_review_required: true,
            options: vec![
                option("a", true, false, false),
                option("b", true, false, false),
            ],
        },
        policy(&["review"], vec![AnswererKind::Jev]),
    );
    let mut encoded = serde_json::to_value(&invocation).unwrap();
    encoded["input"]["options"][0]["unexpected"] = json!(true);
    let output = run_consumer_cli(
        &serde_json::to_vec(&encoded).unwrap(),
        Some("tsk_unknown_member"),
        Some(&server.url),
    );
    assert!(!output.status.success());
    let stdout: serde_json::Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(stdout["activation"]["state"], json!("invalid_input"));
    assert_eq!(server.request_count(), 0);
}

#[test]
fn consumer_cli_present_key_with_jev_disabled_preserves_ordinary_path_without_loopback_posts() {
    let server = TestServer::spawn(200, r#"{"answers":{}}"#, 0);
    let mut invocation = make_invocation(
        UseId::WorkKind,
        &work_kind_input(),
        policy(&["task"], vec![AnswererKind::Jev]),
    );
    invocation.policy.jev_disabled = true;
    let input = serde_json::to_vec(&invocation).unwrap();
    let output = run_consumer_cli(
        &input,
        Some("tsk_present_key_disabled_workflow"),
        Some(&server.url),
    );
    assert!(output.status.success());
    let stdout: serde_json::Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(stdout["activation"]["provider_requests"], json!(0));
    assert_eq!(stdout["continuation"]["action"], json!("ordinary_native"));
    assert_eq!(
        stdout["continuation"]["details"]["route"],
        json!("ordinary-eligible-route")
    );
    assert_eq!(server.request_count(), 0);
}
