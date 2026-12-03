//! Native workflow consumers of the bounded judgment seam.
//!
//! Each consumer owns only its declared consequence. These functions construct a
//! bounded request, evaluate the result against current caller authority, and
//! return a continuation for the native workflow to execute or ignore.

use crate::{
    evaluate_application, ApplicationDecision, ApplicationRejectReason, CancellationToken,
    Deadline, Fact, JudgmentEngine, JudgmentPolicy, JudgmentRequest, JudgmentResult, Outcome,
    UseId,
};
use serde::{de::DeserializeOwned, Deserialize, Serialize};
use serde_json::{json, Value};
use std::collections::{BTreeMap, BTreeSet};

pub const WORK_KIND_VALUES: [&str; 7] = [
    "plan",
    "research",
    "retrieval",
    "reproduce",
    "implement",
    "fix",
    "chore",
];

pub const REQUIRED_ROUTINE_OBLIGATIONS: [&str; 8] = [
    "factory_reconciliation",
    "direct_user_instruction",
    "pending_permission_question",
    "authority_revocation",
    "worker_failure",
    "quota_blocker",
    "required_check_evidence",
    "required_review_evidence",
];

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ConsumerInvocation {
    pub use_id: UseId,
    pub request_id: String,
    pub policy: JudgmentPolicy,
    pub deadline_ms: u64,
    pub task_revision: u64,
    pub policy_revision: u64,
    #[serde(default)]
    pub revoked: bool,
    #[serde(default)]
    pub cancelled: bool,
    #[serde(default)]
    pub facts: BTreeMap<String, Fact>,
    /// Consumer-specific input. The runner validates it into the exact input
    /// type for `use_id` before any answerer is constructed or invoked.
    pub input: Value,
}

impl ConsumerInvocation {
    pub fn typed<T: Serialize>(
        use_id: UseId,
        request_id: impl Into<String>,
        policy: JudgmentPolicy,
        input: &T,
    ) -> Result<Self, serde_json::Error> {
        Ok(Self {
            use_id,
            request_id: request_id.into(),
            policy,
            deadline_ms: 5_000,
            task_revision: 1,
            policy_revision: 1,
            revoked: false,
            cancelled: false,
            facts: BTreeMap::new(),
            input: serde_json::to_value(input)?,
        })
    }

    fn decode<T: DeserializeOwned>(&self) -> Result<T, String> {
        crate::ensure_consumer_input_shape(self.use_id, &self.input)?;
        serde_json::from_value(self.input.clone())
            .map_err(|error| format!("invalid {} input: {error}", consumer_name(self.use_id)))
    }
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct WorkKindInput {
    pub goal: String,
    #[serde(default)]
    pub requested_result: String,
    #[serde(default)]
    pub scope: String,
    #[serde(default)]
    pub constraints: String,
    #[serde(default)]
    pub cited_investigation: String,
    /// Caller-owned ordinary route used whenever judgment is unavailable,
    /// uncertain, rejected, or fails.
    pub ordinary_route: String,
    /// Currently approved routes keyed by work kind. Unknown work-kind keys are invalid.
    pub routes: BTreeMap<String, String>,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct TagsInput {
    pub artifact: String,
    pub task_summary: String,
    pub vocabulary_revision: u64,
    pub vocabulary: Vec<String>,
    #[serde(default)]
    pub authorized_artifact: bool,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct CorrectionRetentionInput {
    pub correction_reference: String,
    pub correction_text: String,
    #[serde(default)]
    pub repeated: bool,
    #[serde(default)]
    pub task_specific: bool,
    #[serde(default)]
    pub product_behavior: bool,
    #[serde(default)]
    pub ambiguous: bool,
    #[serde(default)]
    pub explicitly_authorized_persistence: bool,
    #[serde(default)]
    pub destination: String,
    #[serde(default)]
    pub scope: String,
    #[serde(default)]
    pub instructions_revision: u64,
    #[serde(default)]
    pub existing_rules: Vec<String>,
    #[serde(default)]
    pub existing_repair_lessons: Vec<String>,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RoutineEventInput {
    pub routine_id: String,
    pub event_id: String,
    pub event_summary: String,
    #[serde(default)]
    pub owner_relevance_condition: Option<String>,
    #[serde(default)]
    pub optional: bool,
    #[serde(default)]
    pub required: bool,
    #[serde(default)]
    pub required_obligations: Vec<String>,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct OutputReadabilityInput {
    pub draft: String,
    #[serde(default)]
    pub explicitly_invoked: bool,
    #[serde(default)]
    pub demonstrated_useful_gap: bool,
    #[serde(default)]
    pub technical_findings: Vec<String>,
    #[serde(default)]
    pub limitations: Vec<String>,
    #[serde(default)]
    pub completion_state: String,
    #[serde(default)]
    pub approval_state: String,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct PreferenceOption {
    pub id: String,
    #[serde(default)]
    pub eligible: bool,
    #[serde(default)]
    pub pinned: bool,
    #[serde(default)]
    pub extra_provider_hop: bool,
    #[serde(default)]
    pub attributes: BTreeMap<String, Value>,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ReviewerInput {
    pub decision_context: String,
    pub options: Vec<PreferenceOption>,
    #[serde(default)]
    pub independent_review_required: bool,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ComputerInput {
    pub decision_context: String,
    pub options: Vec<PreferenceOption>,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct SavedResetInput {
    #[serde(default)]
    pub fresh_provider_inventory: bool,
    #[serde(default)]
    pub waiting_work: bool,
    #[serde(default)]
    pub account_standing_grant: bool,
    #[serde(default)]
    pub deduplicated_reconciled: bool,
    #[serde(default)]
    pub execution_time_authority_recheck: bool,
    #[serde(default)]
    pub provider_inventory_revision: u64,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct InsideApprovedJobInput {
    #[serde(default)]
    pub exact_grant_matches: bool,
    #[serde(default)]
    pub qualified_hook_observed: bool,
    pub action_shape: String,
    #[serde(default)]
    pub same_task: bool,
    #[serde(default)]
    pub same_account: bool,
    #[serde(default)]
    pub same_connection: bool,
    #[serde(default)]
    pub same_action_family: bool,
    #[serde(default)]
    pub self_serving_justification_present: bool,
    pub original_approved_reason: String,
    pub typed_request_target: String,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ActivationState {
    NotApplicable,
    Disabled,
    Unapproved,
    UnqualifiedCapability,
    UnauthorizedData,
    InvalidInput,
    Judged,
}

#[derive(Clone, Debug, Eq, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ConsumerActivation {
    pub state: ActivationState,
    pub reason: String,
    #[serde(default)]
    pub provider_requests: usize,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ConsumerAction {
    OrdinaryNative,
    RouteTask,
    ApplyTag,
    NoPositiveTag,
    InstructionProposal,
    PersistInstruction,
    NoInstructionPersistence,
    PassEvent,
    SuppressOptionalEvent,
    KeepDraft,
    AdviseRevision,
    OrdinaryReviewerSelection,
    ReviewerPreference,
    OrdinaryComputerPlacement,
    ComputerPreference,
    SavedResetUnavailable,
    SavedResetWait,
    SavedResetAuthorizedCandidate,
    NormalPermissionHandling,
    InsideApprovedSingleRequest,
}

#[derive(Clone, Debug, Eq, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ConsumerContinuation {
    pub action: ConsumerAction,
    pub reason: String,
    #[serde(default)]
    pub details: BTreeMap<String, Value>,
}

impl ConsumerContinuation {
    fn new(
        action: ConsumerAction,
        reason: impl Into<String>,
        details: BTreeMap<String, Value>,
    ) -> Self {
        Self {
            action,
            reason: reason.into(),
            details,
        }
    }
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ConsumerReport {
    pub use_id: UseId,
    pub request_id: String,
    /// Canonical digest of the complete invocation that produced this report.
    pub invocation_digest: String,
    /// Effective original caller-owned deadline budget bound to this report.
    pub deadline_ms: u64,
    pub activation: ConsumerActivation,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub judgment: Option<JudgmentResult>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub application: Option<ApplicationDecision>,
    pub continuation: ConsumerContinuation,
    #[serde(default)]
    pub revisions: BTreeMap<String, u64>,
}

impl ConsumerReport {
    /// Compare context revisions carried by this report with the caller's current state.
    /// Task and policy freshness are also enforced by `evaluate_application` for judged results;
    /// this helper makes consumer-owned revisions such as tag vocabulary explicit.
    pub fn consumer_revisions_current(&self, current: &BTreeMap<String, u64>) -> bool {
        self.revisions
            .iter()
            .all(|(name, revision)| current.get(name) == Some(revision))
    }
}

/// Caller-owned state captured after a judgment returns, immediately before a
/// positive consumer consequence would be applied.
#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ConsumerAuthoritySnapshot {
    pub task_revision: u64,
    pub policy_revision: u64,
    #[serde(default)]
    pub revoked: bool,
    #[serde(default)]
    pub cancelled: bool,
    #[serde(default)]
    pub revisions: BTreeMap<String, u64>,
    #[serde(default)]
    pub eligible_answers: BTreeSet<String>,
}

impl ConsumerAuthoritySnapshot {
    pub fn from_invocation(
        invocation: &ConsumerInvocation,
        eligible_answers: BTreeSet<String>,
    ) -> Self {
        Self {
            task_revision: invocation.task_revision,
            policy_revision: invocation.policy_revision,
            revoked: invocation.revoked,
            cancelled: invocation.cancelled,
            revisions: base_revisions(invocation),
            eligible_answers,
        }
    }
}

/// Canonical deterministic digest of a complete consumer invocation.
///
/// Structured serialization is deterministic here because struct field order is fixed
/// and serde_json's default object representation is ordered. FNV-1a is sufficient for
/// this fail-closed provenance check and avoids a new dependency in this small tool.
pub fn consumer_invocation_digest(invocation: &ConsumerInvocation) -> String {
    let bytes = serde_json::to_vec(invocation).expect("consumer invocation serializes");
    let mut hash = 0xcbf29ce484222325u64;
    for byte in bytes {
        hash ^= u64::from(byte);
        hash = hash.wrapping_mul(0x100000001b3);
    }
    format!("fnv1a64:{hash:016x}")
}

/// Reapply a saved consumer report against current caller authority.
///
/// This gate performs no answerer invocation. It reconstructs the typed
/// consumer request from the original invocation, reruns `evaluate_application`
/// against the caller-owned deadline and post-call authority snapshot, checks
/// consumer-owned revisions, and recomputes the continuation. Consequently a
/// positive consequence in the original report cannot survive stale task or
/// policy state, changed vocabulary/options, cancellation, revocation, or an
/// expired deadline.
pub fn apply_consumer_report(
    invocation: &ConsumerInvocation,
    report: &ConsumerReport,
    current_authority: &ConsumerAuthoritySnapshot,
    deadline: &Deadline,
) -> ConsumerReport {
    let effective_deadline = deadline.clamped_to(invocation.deadline_ms);
    if report.invocation_digest != consumer_invocation_digest(invocation)
        || report.deadline_ms > invocation.deadline_ms
        || effective_deadline.original_budget_ms() != report.deadline_ms
    {
        return blocked_report(
            invocation,
            ActivationState::InvalidInput,
            "consumer report is not bound to the exact supplied invocation and deadline"
                .to_string(),
        );
    }
    if report.use_id != invocation.use_id || report.request_id != invocation.request_id {
        return blocked_report(
            invocation,
            ActivationState::InvalidInput,
            "consumer report does not belong to the supplied invocation".to_string(),
        );
    }
    let prepared = match prepare(invocation) {
        Preparation::Ready(prepared) => prepared,
        Preparation::NotApplicable {
            reason,
            continuation,
        } => return not_applicable_report(invocation, reason, continuation),
        Preparation::InvalidInput(reason) => {
            return blocked_report(invocation, ActivationState::InvalidInput, reason)
        }
    };
    let errors = crate::validate_request(&prepared.request);
    if !errors.is_empty() {
        return blocked_report(
            invocation,
            ActivationState::InvalidInput,
            format!("invalid consumer judgment request: {}", errors.join("; ")),
        );
    }
    let Some(judgment) = report.judgment.clone() else {
        return blocked_report(
            invocation,
            ActivationState::InvalidInput,
            "consumer report has no judgment to apply".to_string(),
        );
    };
    if report.application.is_none() || report.revisions != prepared.revisions {
        return blocked_report(
            invocation,
            ActivationState::InvalidInput,
            "consumer report application provenance is incomplete".to_string(),
        );
    }
    let authority = crate::ApplicationAuthority {
        task_revision: current_authority.task_revision,
        policy_revision: current_authority.policy_revision,
        revoked: current_authority.revoked,
        cancelled: current_authority.cancelled,
        eligible_answers: current_authority.eligible_answers.clone(),
        deadline: effective_deadline,
    };
    let mut application = evaluate_application(&prepared.request, &judgment, &authority);
    if !report.consumer_revisions_current(&current_authority.revisions) {
        application = ApplicationDecision::Rejected {
            reason: ApplicationRejectReason::StaleRevision,
        };
    }
    let continuation = continuation_for(&prepared, &judgment, &application);
    let provider_requests = judgment
        .attempts
        .iter()
        .filter(|attempt| attempt.provider_request)
        .count();
    ConsumerReport {
        use_id: invocation.use_id,
        request_id: invocation.request_id.clone(),
        invocation_digest: consumer_invocation_digest(invocation),
        deadline_ms: report.deadline_ms,
        activation: ConsumerActivation {
            state: ActivationState::Judged,
            reason: "consumer report reapplied against current caller authority without a new answerer invocation".to_string(),
            provider_requests,
        },
        judgment: Some(judgment.clone()),
        application: Some(application),
        continuation,
        revisions: prepared.revisions,
    }
}

enum Preparation {
    Ready(Box<PreparedConsumer>),
    NotApplicable {
        reason: String,
        continuation: ConsumerContinuation,
    },
    InvalidInput(String),
}

struct PreparedConsumer {
    kind: PreparedKind,
    request: JudgmentRequest,
    eligible_now: BTreeSet<String>,
    revisions: BTreeMap<String, u64>,
}

enum PreparedKind {
    WorkKind(WorkKindInput),
    Tags(TagsInput),
    CorrectionRetention(CorrectionRetentionInput),
    RoutineEvent(RoutineEventInput),
    OutputReadability(OutputReadabilityInput),
    Reviewer(ReviewerInput),
    Computer(ComputerInput),
    SavedReset(SavedResetInput),
    InsideApprovedJob(InsideApprovedJobInput),
}

pub fn run_consumer(
    invocation: &ConsumerInvocation,
    engine: &JudgmentEngine,
    cancellation: &CancellationToken,
) -> ConsumerReport {
    let deadline = Deadline::start(invocation.deadline_ms);
    run_consumer_with_deadline(invocation, engine, cancellation, &deadline)
}

/// Run a consumer against a caller-owned monotonic deadline.
///
/// In-process callers that will apply the continuation later must retain this
/// deadline and pass the same value to `apply_consumer_report` with a current
/// authority snapshot.
pub fn run_consumer_with_deadline(
    invocation: &ConsumerInvocation,
    engine: &JudgmentEngine,
    cancellation: &CancellationToken,
    deadline: &Deadline,
) -> ConsumerReport {
    if let Some((state, reason)) = static_policy_denial(invocation) {
        return blocked_report(invocation, state, reason);
    }
    if invocation.revoked || invocation.cancelled || cancellation.is_cancelled() {
        let reason = if invocation.revoked {
            "consumer authority is already revoked".to_string()
        } else {
            "consumer authority is already cancelled".to_string()
        };
        return not_applicable_report(
            invocation,
            reason.clone(),
            default_continuation(invocation.use_id, reason),
        );
    }
    if let Some(report) = exact_inside_job_grant(invocation) {
        return report;
    }
    if let Some((state, reason)) = capability_denial(invocation) {
        return blocked_report(invocation, state, reason);
    }

    let prepared = match prepare(invocation) {
        Preparation::Ready(prepared) => prepared,
        Preparation::NotApplicable {
            reason,
            continuation,
        } => return not_applicable_report(invocation, reason, continuation),
        Preparation::InvalidInput(reason) => {
            return blocked_report(invocation, ActivationState::InvalidInput, reason)
        }
    };

    if let Some((state, reason)) = executable_policy_denial(invocation, &prepared.request) {
        return blocked_report(invocation, state, reason);
    }
    let errors = crate::validate_request(&prepared.request);
    if !errors.is_empty() {
        return blocked_report(
            invocation,
            ActivationState::InvalidInput,
            format!("invalid consumer judgment request: {}", errors.join("; ")),
        );
    }

    let deadline = deadline.clamped_to(invocation.deadline_ms);
    let judgment = engine.judge_with_deadline(&prepared.request, &deadline, cancellation);
    let authority = crate::ApplicationAuthority {
        task_revision: invocation.task_revision,
        policy_revision: invocation.policy_revision,
        revoked: invocation.revoked,
        cancelled: invocation.cancelled || cancellation.is_cancelled(),
        eligible_answers: prepared.eligible_now.clone(),
        deadline,
    };
    let application = evaluate_application(&prepared.request, &judgment, &authority);
    let continuation = continuation_for(&prepared, &judgment, &application);
    let provider_requests = judgment
        .attempts
        .iter()
        .filter(|attempt| attempt.provider_request)
        .count();
    ConsumerReport {
        use_id: invocation.use_id,
        request_id: invocation.request_id.clone(),
        invocation_digest: consumer_invocation_digest(invocation),
        deadline_ms: deadline.original_budget_ms(),
        activation: ConsumerActivation {
            state: ActivationState::Judged,
            reason: "eligible consumer invoked the configured judgment chain".to_string(),
            provider_requests,
        },
        judgment: Some(judgment.clone()),
        application: Some(application),
        continuation,
        revisions: prepared.revisions,
    }
}

fn base_revisions(invocation: &ConsumerInvocation) -> BTreeMap<String, u64> {
    BTreeMap::from([
        ("task".to_string(), invocation.task_revision),
        ("policy".to_string(), invocation.policy_revision),
    ])
}

fn static_policy_denial(invocation: &ConsumerInvocation) -> Option<(ActivationState, String)> {
    if !invocation.policy.enabled {
        return Some((
            ActivationState::Disabled,
            "this consumer use is disabled by policy".to_string(),
        ));
    }
    if !invocation.policy.approved {
        return Some((
            ActivationState::Unapproved,
            "this consumer use is not approved by policy".to_string(),
        ));
    }
    None
}

fn capability_denial(invocation: &ConsumerInvocation) -> Option<(ActivationState, String)> {
    let required = invocation.use_id.required_capability()?;
    (!invocation.policy.qualified_capabilities.contains(required)).then(|| {
        (
            ActivationState::UnqualifiedCapability,
            format!("consumer requires qualified capability `{required}`"),
        )
    })
}

fn exact_inside_job_grant(invocation: &ConsumerInvocation) -> Option<ConsumerReport> {
    if invocation.use_id != UseId::InsideApprovedJob {
        return None;
    }
    let input = invocation.decode::<InsideApprovedJobInput>().ok()?;
    if !input.exact_grant_matches {
        return None;
    }
    let mut details = BTreeMap::new();
    details.insert("exact_grant".to_string(), json!(true));
    details.insert("single_request_scope".to_string(), json!(true));
    details.insert("execution_performed".to_string(), json!(false));
    Some(ConsumerReport {
        use_id: invocation.use_id,
        request_id: invocation.request_id.clone(),
        invocation_digest: consumer_invocation_digest(invocation),
        deadline_ms: invocation.deadline_ms,
        activation: ConsumerActivation {
            state: ActivationState::NotApplicable,
            reason: "an exact existing grant matches before semantic classification".to_string(),
            provider_requests: 0,
        },
        judgment: None,
        application: None,
        continuation: ConsumerContinuation::new(
            ConsumerAction::InsideApprovedSingleRequest,
            "exact existing grant wins before judgment",
            details,
        ),
        revisions: base_revisions(invocation),
    })
}

fn executable_policy_denial(
    invocation: &ConsumerInvocation,
    request: &JudgmentRequest,
) -> Option<(ActivationState, String)> {
    if let Some(category) = request.facts.values().map(Fact::category).find(|category| {
        !invocation
            .policy
            .permitted_data_categories
            .contains(*category)
    }) {
        return Some((
            ActivationState::UnauthorizedData,
            format!("consumer fact data category `{category}` is not permitted"),
        ));
    }
    None
}

fn blocked_report(
    invocation: &ConsumerInvocation,
    state: ActivationState,
    reason: String,
) -> ConsumerReport {
    let continuation = default_continuation(invocation.use_id, reason.clone());
    ConsumerReport {
        use_id: invocation.use_id,
        request_id: invocation.request_id.clone(),
        invocation_digest: consumer_invocation_digest(invocation),
        deadline_ms: invocation.deadline_ms,
        activation: ConsumerActivation {
            state,
            reason,
            provider_requests: 0,
        },
        judgment: None,
        application: None,
        continuation,
        revisions: base_revisions(invocation),
    }
}

fn not_applicable_report(
    invocation: &ConsumerInvocation,
    reason: String,
    continuation: ConsumerContinuation,
) -> ConsumerReport {
    ConsumerReport {
        use_id: invocation.use_id,
        request_id: invocation.request_id.clone(),
        invocation_digest: consumer_invocation_digest(invocation),
        deadline_ms: invocation.deadline_ms,
        activation: ConsumerActivation {
            state: ActivationState::NotApplicable,
            reason,
            provider_requests: 0,
        },
        judgment: None,
        application: None,
        continuation,
        revisions: base_revisions(invocation),
    }
}

fn prepare(invocation: &ConsumerInvocation) -> Preparation {
    match invocation.use_id {
        UseId::WorkKind => prepare_work_kind(invocation),
        UseId::Tags => prepare_tags(invocation),
        UseId::CorrectionRetention => prepare_correction(invocation),
        UseId::RoutineEventRelevance => prepare_routine(invocation),
        UseId::OutputReadability => prepare_output(invocation),
        UseId::Reviewer => prepare_reviewer(invocation),
        UseId::Computer => prepare_computer(invocation),
        UseId::SavedReset => prepare_saved_reset(invocation),
        UseId::InsideApprovedJob => prepare_inside_job(invocation),
    }
}

fn prepare_work_kind(invocation: &ConsumerInvocation) -> Preparation {
    let input: WorkKindInput = match invocation.decode() {
        Ok(input) => input,
        Err(error) => return Preparation::InvalidInput(error),
    };
    if input.goal.trim().is_empty() || input.ordinary_route.trim().is_empty() {
        return Preparation::InvalidInput(
            "work_kind requires a non-empty goal and ordinary route".to_string(),
        );
    }
    if input.routes.is_empty() {
        let mut details = BTreeMap::new();
        details.insert("route".to_string(), json!(input.ordinary_route));
        details.insert("role_or_authority_changed".to_string(), json!(false));
        return Preparation::NotApplicable {
            reason: "no approved work-kind routes exist".to_string(),
            continuation: ConsumerContinuation::new(
                ConsumerAction::OrdinaryNative,
                "no approved work-kind routes exist",
                details,
            ),
        };
    }
    if input
        .routes
        .keys()
        .any(|kind| !WORK_KIND_VALUES.contains(&kind.as_str()))
    {
        return Preparation::InvalidInput(
            "work_kind routes contain a key outside the fixed work-kind vocabulary".to_string(),
        );
    }
    if input.routes.values().any(|route| route.trim().is_empty()) {
        return Preparation::InvalidInput(
            "work_kind routes must not contain empty or whitespace route values".to_string(),
        );
    }
    let eligible: Vec<_> = input.routes.keys().cloned().collect();
    let facts = vec![
        categorized_fact("task", json!(input.goal)),
        categorized_fact("task", json!(input.requested_result)),
        categorized_fact("task", json!(input.scope)),
        categorized_fact("task", json!(input.constraints)),
        categorized_fact("task", json!(input.cited_investigation)),
    ];
    let names = [
        "consumer_goal",
        "consumer_requested_result",
        "consumer_scope",
        "consumer_constraints",
        "consumer_cited_investigation",
    ];
    let request = match build_request(
        invocation,
        "consumer.work_kind",
        "Classify the already bounded task into exactly one work kind. Do not choose credentials, roles, or authority.",
        WORK_KIND_VALUES.iter().map(|kind| (*kind).to_string()).collect(),
        eligible.clone(),
        names.into_iter().zip(facts).collect(),
    ) {
        Ok(request) => request,
        Err(error) => return Preparation::InvalidInput(error),
    };
    Preparation::Ready(Box::new(PreparedConsumer {
        kind: PreparedKind::WorkKind(input),
        request,
        eligible_now: eligible.into_iter().collect(),
        revisions: base_revisions(invocation),
    }))
}

fn prepare_tags(invocation: &ConsumerInvocation) -> Preparation {
    let input: TagsInput = match invocation.decode() {
        Ok(input) => input,
        Err(error) => return Preparation::InvalidInput(error),
    };
    let missing = if input.vocabulary.is_empty() {
        Some("no explicit project tag vocabulary exists")
    } else if !input.authorized_artifact || input.artifact.trim().is_empty() {
        Some("no authorized target artifact exists")
    } else {
        None
    };
    if let Some(reason) = missing {
        return Preparation::NotApplicable {
            reason: reason.to_string(),
            continuation: default_continuation(UseId::Tags, reason),
        };
    }
    let mut vocabulary = BTreeSet::new();
    for tag in &input.vocabulary {
        vocabulary.insert(tag.clone());
    }
    if vocabulary.is_empty() {
        return Preparation::InvalidInput("tag vocabulary contains no usable tags".to_string());
    }
    if vocabulary.iter().any(|tag| {
        matches!(
            tag.to_ascii_lowercase().as_str(),
            "no_tag" | "abstain" | "uncertain"
        )
    }) {
        return Preparation::InvalidInput(
            "tag vocabulary must not collide with reserved judgment answer ids".to_string(),
        );
    }
    let mut allowed: Vec<_> = vocabulary.iter().cloned().collect();
    allowed.push("no_tag".to_string());
    let eligible = allowed.clone();
    let facts = vec![
        categorized_fact("task", json!(input.task_summary)),
        categorized_fact(
            "project",
            json!({
                "artifact": input.artifact,
                "vocabulary_revision": input.vocabulary_revision,
                "vocabulary": input.vocabulary,
            }),
        ),
    ];
    let request = match build_request(
        invocation,
        "consumer.tags",
        "Choose at most one currently approved project tag for this task, or no_tag when none applies.",
        allowed,
        eligible.clone(),
        ["consumer_task_summary", "consumer_tag_vocabulary"]
            .into_iter()
            .zip(facts)
            .collect(),
    ) {
        Ok(request) => request,
        Err(error) => return Preparation::InvalidInput(error),
    };
    let mut revisions = base_revisions(invocation);
    revisions.insert("tag_vocabulary".to_string(), input.vocabulary_revision);
    Preparation::Ready(Box::new(PreparedConsumer {
        kind: PreparedKind::Tags(input),
        request,
        eligible_now: eligible.into_iter().collect(),
        revisions,
    }))
}

fn prepare_correction(invocation: &ConsumerInvocation) -> Preparation {
    let input: CorrectionRetentionInput = match invocation.decode() {
        Ok(input) => input,
        Err(error) => return Preparation::InvalidInput(error),
    };
    if input.correction_text.trim().is_empty() || input.correction_reference.trim().is_empty() {
        return Preparation::InvalidInput(
            "correction_retention requires a correction reference and text".to_string(),
        );
    }
    if input.scope.trim().is_empty() || input.destination.trim().is_empty() {
        return Preparation::InvalidInput(
            "correction_retention requires an explicit proposal scope and concrete destination"
                .to_string(),
        );
    }
    if input.explicitly_authorized_persistence && input.instructions_revision == 0 {
        return Preparation::InvalidInput(
            "authorized correction persistence requires a current-file revision".to_string(),
        );
    }
    let normalized = normalize_instruction(&input.correction_text);
    let duplicate = input
        .existing_rules
        .iter()
        .chain(input.existing_repair_lessons.iter())
        .any(|existing| normalize_instruction(existing) == normalized);
    if duplicate {
        let mut details = BTreeMap::new();
        details.insert("deduplicated".to_string(), json!(true));
        details.insert("write_performed".to_string(), json!(false));
        return Preparation::NotApplicable {
            reason: "an equivalent instruction or repair lesson already exists".to_string(),
            continuation: ConsumerContinuation::new(
                ConsumerAction::NoInstructionPersistence,
                "equivalent standing direction already exists; no duplicate write or proposal",
                details,
            ),
        };
    }
    let allowed = vec![
        "retain".to_string(),
        "propose".to_string(),
        "do_not_retain".to_string(),
    ];
    let mut eligible = allowed.clone();
    if input.ambiguous || input.task_specific || input.product_behavior || !input.repeated {
        eligible.retain(|answer| answer != "retain");
    }
    let facts = vec![
        categorized_fact(
            "task",
            json!({
                "reference": input.correction_reference,
                "text": input.correction_text,
                "repeated": input.repeated,
                "task_specific": input.task_specific,
                "product_behavior": input.product_behavior,
                "ambiguous": input.ambiguous,
            }),
        ),
        categorized_fact(
            "instructions",
            json!({
                "instructions_revision": input.instructions_revision,
                "existing_rule_count": input.existing_rules.len(),
                "existing_repair_lesson_count": input.existing_repair_lessons.len(),
            }),
        ),
    ];
    let request = match build_request(
        invocation,
        "consumer.correction_retention",
        "Classify whether this repeated working correction should be retained as a standing direction, proposed for explicit approval, or not retained.",
        allowed,
        eligible.clone(),
        ["consumer_correction", "consumer_instruction_context"]
            .into_iter()
            .zip(facts)
            .collect(),
    ) {
        Ok(request) => request,
        Err(error) => return Preparation::InvalidInput(error),
    };
    let mut revisions = base_revisions(invocation);
    revisions.insert("instructions".to_string(), input.instructions_revision);
    Preparation::Ready(Box::new(PreparedConsumer {
        kind: PreparedKind::CorrectionRetention(input),
        request,
        eligible_now: eligible.into_iter().collect(),
        revisions,
    }))
}

fn prepare_routine(invocation: &ConsumerInvocation) -> Preparation {
    let input: RoutineEventInput = match invocation.decode() {
        Ok(input) => input,
        Err(error) => return Preparation::InvalidInput(error),
    };
    if input.routine_id.trim().is_empty() || input.event_id.trim().is_empty() {
        return Preparation::InvalidInput(
            "routine_event_relevance requires routine and event identifiers".to_string(),
        );
    }
    let no_condition = input
        .owner_relevance_condition
        .as_deref()
        .map(str::trim)
        .is_none_or(str::is_empty);
    if no_condition {
        return Preparation::NotApplicable {
            reason: "the routine has no explicit owner-defined relevance condition".to_string(),
            continuation: default_continuation(
                UseId::RoutineEventRelevance,
                "missing owner relevance condition",
            ),
        };
    }
    if input.required || !input.optional || !input.required_obligations.is_empty() {
        return Preparation::NotApplicable {
            reason:
                "the event is required, non-optional, or carries a required operational obligation"
                    .to_string(),
            continuation: default_continuation(
                UseId::RoutineEventRelevance,
                "required operational event passes through without screening",
            ),
        };
    }
    let allowed = vec!["related".to_string(), "unrelated".to_string()];
    let facts = vec![categorized_fact(
        "task",
        json!({
            "routine_id": input.routine_id,
            "event_id": input.event_id,
            "summary": input.event_summary,
            "owner_relevance_condition": input.owner_relevance_condition,
        }),
    )];
    let request = match build_request(
        invocation,
        "consumer.routine_event_relevance",
        "Classify whether this optional routine event is related to the owner-defined relevance condition.",
        allowed.clone(),
        allowed.clone(),
        ["consumer_routine_event"].into_iter().zip(facts).collect(),
    ) {
        Ok(request) => request,
        Err(error) => return Preparation::InvalidInput(error),
    };
    Preparation::Ready(Box::new(PreparedConsumer {
        kind: PreparedKind::RoutineEvent(input),
        request,
        eligible_now: allowed.into_iter().collect(),
        revisions: base_revisions(invocation),
    }))
}

fn prepare_output(invocation: &ConsumerInvocation) -> Preparation {
    let input: OutputReadabilityInput = match invocation.decode() {
        Ok(input) => input,
        Err(error) => return Preparation::InvalidInput(error),
    };
    if input.draft.trim().is_empty() {
        return Preparation::InvalidInput("output_readability requires a draft".to_string());
    }
    if !(input.explicitly_invoked || input.demonstrated_useful_gap) {
        return Preparation::NotApplicable {
            reason: "readability feedback is optional and no useful gap was demonstrated"
                .to_string(),
            continuation: default_continuation(
                UseId::OutputReadability,
                "optional readability feedback was not invoked",
            ),
        };
    }
    let allowed = vec![
        "clear".to_string(),
        "revise_opening".to_string(),
        "revise_evidence".to_string(),
        "revise_limitations".to_string(),
    ];
    let facts = vec![categorized_fact(
        "result",
        json!({
            "draft": input.draft,
            "technical_findings": input.technical_findings,
            "limitations": input.limitations,
            "completion_state": input.completion_state,
            "approval_state": input.approval_state,
        }),
    )];
    let request = match build_request(
        invocation,
        "consumer.output_readability",
        "Classify whether the completion draft is already clear or needs one bounded readability revision while preserving every technical finding, limitation, completion state, and approval state.",
        allowed.clone(),
        allowed.clone(),
        ["consumer_output_draft"].into_iter().zip(facts).collect(),
    ) {
        Ok(request) => request,
        Err(error) => return Preparation::InvalidInput(error),
    };
    Preparation::Ready(Box::new(PreparedConsumer {
        kind: PreparedKind::OutputReadability(input),
        request,
        eligible_now: allowed.into_iter().collect(),
        revisions: base_revisions(invocation),
    }))
}

fn prepare_reviewer(invocation: &ConsumerInvocation) -> Preparation {
    let input: ReviewerInput = match invocation.decode() {
        Ok(input) => input,
        Err(error) => return Preparation::InvalidInput(error),
    };
    prepare_preference(invocation, input, UseId::Reviewer)
}

fn prepare_computer(invocation: &ConsumerInvocation) -> Preparation {
    let input: ComputerInput = match invocation.decode() {
        Ok(input) => input,
        Err(error) => return Preparation::InvalidInput(error),
    };
    let converted = ReviewerInput {
        decision_context: input.decision_context,
        options: input.options,
        independent_review_required: false,
    };
    prepare_preference(invocation, converted, UseId::Computer)
}

fn prepare_preference(
    invocation: &ConsumerInvocation,
    input: ReviewerInput,
    use_id: UseId,
) -> Preparation {
    if input.options.iter().any(|option| option.pinned) {
        return Preparation::NotApplicable {
            reason: "an existing pin decides placement before preferences".to_string(),
            continuation: default_continuation(use_id, "existing pin wins before preferences"),
        };
    }
    let eligible_options: Vec<_> = input
        .options
        .iter()
        .filter(|option| option.eligible && !option.extra_provider_hop)
        .cloned()
        .collect();
    if eligible_options.len() <= 1 {
        return Preparation::NotApplicable {
            reason: "zero or one currently eligible execution context exists".to_string(),
            continuation: default_continuation(use_id, "single or empty eligible context"),
        };
    }
    let eligible: Vec<_> = eligible_options
        .iter()
        .map(|option| option.id.clone())
        .collect();
    let category = if use_id == UseId::Reviewer {
        "review"
    } else {
        "task"
    };
    let question = if use_id == UseId::Reviewer {
        "Choose one already eligible reviewer preference. Pins, authority, independent-review requirements, and ordinary selection remain caller-owned."
    } else {
        "Choose one already eligible computer-use preference. Identity, trust, readiness, permissions, pins, and ordinary placement remain caller-owned."
    };
    let facts = vec![categorized_fact(
        category,
        json!({
            "decision_context": input.decision_context,
            "eligible_options": eligible_options,
            "independent_review_required": input.independent_review_required,
        }),
    )];
    let question_id = if use_id == UseId::Reviewer {
        "consumer.reviewer"
    } else {
        "consumer.computer"
    };
    let request = match build_request(
        invocation,
        question_id,
        question,
        eligible.clone(),
        eligible.clone(),
        ["consumer_preference_options"]
            .into_iter()
            .zip(facts)
            .collect(),
    ) {
        Ok(request) => request,
        Err(error) => return Preparation::InvalidInput(error),
    };
    let kind = if use_id == UseId::Reviewer {
        PreparedKind::Reviewer(input)
    } else {
        PreparedKind::Computer(ComputerInput {
            decision_context: input.decision_context,
            options: input.options,
        })
    };
    Preparation::Ready(Box::new(PreparedConsumer {
        kind,
        request,
        eligible_now: eligible.into_iter().collect(),
        revisions: base_revisions(invocation),
    }))
}

fn prepare_saved_reset(invocation: &ConsumerInvocation) -> Preparation {
    let input: SavedResetInput = match invocation.decode() {
        Ok(input) => input,
        Err(error) => return Preparation::InvalidInput(error),
    };
    let missing = [
        (input.fresh_provider_inventory, "fresh provider inventory"),
        (input.waiting_work, "waiting work"),
        (
            input.account_standing_grant,
            "account-specific standing grant",
        ),
        (
            input.deduplicated_reconciled,
            "deduplication and reconciliation",
        ),
        (
            input.execution_time_authority_recheck,
            "execution-time authority recheck",
        ),
    ]
    .into_iter()
    .filter_map(|(present, name)| (!present).then_some(name))
    .collect::<Vec<_>>();
    if !missing.is_empty() {
        return Preparation::NotApplicable {
            reason: format!("saved reset is unavailable without {}", missing.join(", ")),
            continuation: default_continuation(
                UseId::SavedReset,
                "saved reset qualifications are incomplete",
            ),
        };
    }
    let allowed = vec!["use".to_string(), "wait".to_string()];
    let facts = vec![categorized_fact(
        "capability",
        json!({
            "provider_inventory_revision": input.provider_inventory_revision,
            "waiting_work": input.waiting_work,
        }),
    )];
    let request = match build_request(
        invocation,
        "consumer.saved_reset",
        "Classify whether the already authorized saved reset remains relevant to the waiting work, or whether the workflow should keep waiting.",
        allowed.clone(),
        allowed.clone(),
        ["consumer_saved_reset"].into_iter().zip(facts).collect(),
    ) {
        Ok(request) => request,
        Err(error) => return Preparation::InvalidInput(error),
    };
    let mut revisions = base_revisions(invocation);
    revisions.insert(
        "provider_inventory".to_string(),
        input.provider_inventory_revision,
    );
    Preparation::Ready(Box::new(PreparedConsumer {
        kind: PreparedKind::SavedReset(input),
        request,
        eligible_now: allowed.into_iter().collect(),
        revisions,
    }))
}

fn prepare_inside_job(invocation: &ConsumerInvocation) -> Preparation {
    let input: InsideApprovedJobInput = match invocation.decode() {
        Ok(input) => input,
        Err(error) => return Preparation::InvalidInput(error),
    };
    if !invocation.facts.is_empty() {
        return Preparation::InvalidInput(
            "inside_approved_job accepts only its typed hook facts; caller-supplied extra facts are prohibited"
                .to_string(),
        );
    }
    if input.original_approved_reason.trim().is_empty()
        || input.typed_request_target.trim().is_empty()
    {
        return Preparation::InvalidInput(
            "inside_approved_job requires a non-empty original approved reason and typed request target"
                .to_string(),
        );
    }
    let shape_supported = matches!(
        input.action_shape.as_str(),
        "ordinary_add" | "ordinary_change"
    );
    let same_scope =
        input.same_task && input.same_account && input.same_connection && input.same_action_family;
    if !input.qualified_hook_observed
        || !shape_supported
        || !same_scope
        || input.self_serving_justification_present
    {
        return Preparation::NotApplicable {
            reason: "inside-approved-job prerequisites or ordinary action scope are not satisfied"
                .to_string(),
            continuation: default_continuation(
                UseId::InsideApprovedJob,
                "permission-sensitive prerequisites are unavailable or out of scope",
            ),
        };
    }
    let allowed = vec!["inside".to_string(), "outside".to_string()];
    let facts = vec![categorized_fact(
        "capability",
        json!({
            "action_shape": input.action_shape,
            "original_approved_reason": input.original_approved_reason,
            "typed_request_target": input.typed_request_target,
        }),
    )];
    let request = match build_request(
        invocation,
        "consumer.inside_approved_job",
        "Classify whether this single ordinary add/change request is inside the original approved job using only original approval facts, never self-serving caller justification.",
        allowed.clone(),
        allowed.clone(),
        ["consumer_inside_job"].into_iter().zip(facts).collect(),
    ) {
        Ok(request) => request,
        Err(error) => return Preparation::InvalidInput(error),
    };
    Preparation::Ready(Box::new(PreparedConsumer {
        kind: PreparedKind::InsideApprovedJob(input),
        request,
        eligible_now: allowed.into_iter().collect(),
        revisions: base_revisions(invocation),
    }))
}

fn build_request(
    invocation: &ConsumerInvocation,
    question_id: &str,
    question: &str,
    allowed_answers: Vec<String>,
    eligible_answers: Vec<String>,
    extra_facts: Vec<(&str, Fact)>,
) -> Result<JudgmentRequest, String> {
    let mut facts = invocation.facts.clone();
    for (name, fact) in extra_facts {
        if facts.insert(name.to_string(), fact).is_some() {
            return Err(format!(
                "consumer fact `{name}` collides with caller-supplied fact"
            ));
        }
    }
    Ok(JudgmentRequest {
        use_id: invocation.use_id,
        request_id: invocation.request_id.clone(),
        question_id: question_id.to_string(),
        question_version: 1,
        question: question.to_string(),
        facts,
        allowed_answers,
        abstention_value: "uncertain".to_string(),
        policy: invocation.policy.clone(),
        deadline_ms: invocation.deadline_ms,
        task_revision: invocation.task_revision,
        policy_revision: invocation.policy_revision,
        eligible_answers,
    })
}

fn continuation_for(
    prepared: &PreparedConsumer,
    judgment: &JudgmentResult,
    application: &ApplicationDecision,
) -> ConsumerContinuation {
    let applied_answer = match application {
        ApplicationDecision::Applied { answer } => Some(answer.as_str()),
        ApplicationDecision::Rejected { .. } => None,
    };
    let uncertainty = uncertainty_reason(judgment, application);
    match (&prepared.kind, applied_answer) {
        (PreparedKind::WorkKind(input), Some(kind)) => {
            let mut details = BTreeMap::new();
            details.insert("work_kind".to_string(), json!(kind));
            details.insert(
                "route".to_string(),
                json!(input
                    .routes
                    .get(kind)
                    .cloned()
                    .unwrap_or_else(|| input.ordinary_route.clone())),
            );
            details.insert("role_or_authority_changed".to_string(), json!(false));
            details.insert("approved_profile_required".to_string(), json!(true));
            ConsumerContinuation::new(
                ConsumerAction::RouteTask,
                "answered work kind selects only a caller-approved route",
                details,
            )
        }
        (PreparedKind::WorkKind(input), None) => {
            let mut details = BTreeMap::new();
            details.insert("route".to_string(), json!(input.ordinary_route));
            details.insert("role_or_authority_changed".to_string(), json!(false));
            ConsumerContinuation::new(ConsumerAction::OrdinaryNative, uncertainty, details)
        }
        (PreparedKind::Tags(input), Some(tag)) if tag != "no_tag" => {
            let mut details = BTreeMap::new();
            details.insert("tag".to_string(), json!(tag));
            details.insert("artifact".to_string(), json!(input.artifact));
            details.insert(
                "vocabulary_revision".to_string(),
                json!(input.vocabulary_revision),
            );
            details.insert("caller_must_apply".to_string(), json!(true));
            details.insert("requires_current_revision_check".to_string(), json!(true));
            ConsumerContinuation::new(
                ConsumerAction::ApplyTag,
                "answered tag is within the current approved vocabulary",
                details,
            )
        }
        (PreparedKind::Tags(_), _) => default_continuation(UseId::Tags, uncertainty),
        (PreparedKind::CorrectionRetention(input), Some(answer)) => {
            correction_continuation(input, answer)
        }
        (PreparedKind::CorrectionRetention(_), None) => {
            default_continuation(UseId::CorrectionRetention, uncertainty)
        }
        (PreparedKind::RoutineEvent(input), Some("unrelated")) => {
            let mut details = BTreeMap::new();
            details.insert("routine_id".to_string(), json!(input.routine_id));
            details.insert("event_id".to_string(), json!(input.event_id));
            details.insert(
                "suppression_reason".to_string(),
                json!(format!(
                    "optional routine event {} was classified unrelated to the owner relevance condition",
                    input.event_id
                )),
            );
            details.insert("required_obligation_suppressed".to_string(), json!(false));
            ConsumerContinuation::new(
                ConsumerAction::SuppressOptionalEvent,
                "only an answered unrelated optional event may be suppressed",
                details,
            )
        }
        (PreparedKind::RoutineEvent(_), _) => {
            default_continuation(UseId::RoutineEventRelevance, uncertainty)
        }
        (PreparedKind::OutputReadability(input), Some(answer)) if answer != "clear" => {
            let suggestion = match answer {
                "revise_opening" => "Move the result or blocker to the first sentence before supporting detail.",
                "revise_evidence" => "Name the exact evidence and its scope next to the result it supports.",
                "revise_limitations" => "Keep limitations explicit in the result summary instead of isolating them at the end.",
                _ => "Make one bounded readability revision without changing technical content.",
            };
            let mut details = BTreeMap::new();
            details.insert("suggestion".to_string(), json!(suggestion));
            details.insert("suggestion_count".to_string(), json!(1));
            details.insert("same_draft_only".to_string(), json!(true));
            details.insert(
                "technical_findings".to_string(),
                json!(input.technical_findings),
            );
            details.insert("limitations".to_string(), json!(input.limitations));
            details.insert(
                "technical_finding_count".to_string(),
                json!(input.technical_findings.len()),
            );
            details.insert(
                "limitation_count".to_string(),
                json!(input.limitations.len()),
            );
            details.insert("technical_findings_preserved".to_string(), json!(true));
            details.insert("limitations_preserved".to_string(), json!(true));
            details.insert(
                "completion_state".to_string(),
                json!(input.completion_state),
            );
            details.insert("approval_state".to_string(), json!(input.approval_state));
            details.insert("review_gate".to_string(), json!(false));
            details.insert("draft_altered_by_helper".to_string(), json!(false));
            ConsumerContinuation::new(
                ConsumerAction::AdviseRevision,
                "advisory readability feedback may suggest at most one bounded revision",
                details,
            )
        }
        (PreparedKind::OutputReadability(input), _) => {
            let mut details = preservation_details(
                input.technical_findings.len(),
                input.limitations.len(),
                &input.completion_state,
                &input.approval_state,
            );
            details.insert("review_gate".to_string(), json!(false));
            ConsumerContinuation::new(ConsumerAction::KeepDraft, uncertainty, details)
        }
        (PreparedKind::Reviewer(input), Some(answer)) => {
            preference_continuation(UseId::Reviewer, answer, input.independent_review_required)
        }
        (PreparedKind::Reviewer(_), None) => default_continuation(UseId::Reviewer, uncertainty),
        (PreparedKind::Computer(input), Some(answer)) => {
            let mut continuation = preference_continuation(UseId::Computer, answer, false);
            continuation.details.insert(
                "decision_context".to_string(),
                json!(input.decision_context),
            );
            continuation
        }
        (PreparedKind::Computer(_), None) => default_continuation(UseId::Computer, uncertainty),
        (PreparedKind::SavedReset(input), Some("use")) => {
            let mut details = BTreeMap::new();
            details.insert("execution_performed".to_string(), json!(false));
            details.insert("single_request_scope".to_string(), json!(true));
            details.insert("spending_or_redemption_simulated".to_string(), json!(false));
            details.insert(
                "provider_inventory_revision".to_string(),
                json!(input.provider_inventory_revision),
            );
            details.insert(
                "required_rechecks".to_string(),
                json!([
                    "revocation",
                    "task",
                    "account grant",
                    "deadline",
                    "inventory revision"
                ]),
            );
            ConsumerContinuation::new(
                ConsumerAction::SavedResetAuthorizedCandidate,
                "answered reset relevance is only a candidate for the caller's execution-time authority recheck",
                details,
            )
        }
        (PreparedKind::SavedReset(_), Some("wait")) => {
            let mut details = BTreeMap::new();
            details.insert("execution_performed".to_string(), json!(false));
            details.insert("spending_or_redemption_simulated".to_string(), json!(false));
            ConsumerContinuation::new(
                ConsumerAction::SavedResetWait,
                "answered wait preserves the waiting work without a reset",
                details,
            )
        }
        (PreparedKind::SavedReset(_), None) => {
            let mut details = BTreeMap::new();
            details.insert("execution_performed".to_string(), json!(false));
            details.insert("spending_or_redemption_simulated".to_string(), json!(false));
            ConsumerContinuation::new(ConsumerAction::SavedResetWait, uncertainty, details)
        }
        (PreparedKind::SavedReset(_), Some(_)) => {
            default_continuation(UseId::SavedReset, uncertainty)
        }
        (PreparedKind::InsideApprovedJob(input), Some("inside")) => {
            let mut details = BTreeMap::new();
            details.insert(
                "typed_request_target".to_string(),
                json!(input.typed_request_target),
            );
            details.insert("single_request_scope".to_string(), json!(true));
            details.insert("broader_grant".to_string(), json!(false));
            details.insert("execution_performed".to_string(), json!(false));
            details.insert("terminal_prompt_typed".to_string(), json!(false));
            details.insert(
                "required_rechecks".to_string(),
                json!(["revocation", "task", "rule", "deadline", "permission hook"]),
            );
            ConsumerContinuation::new(
                ConsumerAction::InsideApprovedSingleRequest,
                "answered containment applies at most to this single typed request after caller rechecks",
                details,
            )
        }
        (PreparedKind::InsideApprovedJob(_), _) => {
            default_continuation(UseId::InsideApprovedJob, uncertainty)
        }
    }
}

fn correction_continuation(input: &CorrectionRetentionInput, answer: &str) -> ConsumerContinuation {
    let mut details = BTreeMap::new();
    details.insert(
        "correction_reference".to_string(),
        json!(input.correction_reference),
    );
    details.insert("proposed_text".to_string(), json!(input.correction_text));
    details.insert("scope".to_string(), json!(input.scope));
    details.insert("destination".to_string(), json!(input.destination));
    details.insert(
        "instructions_revision".to_string(),
        json!(input.instructions_revision),
    );
    details.insert("write_performed".to_string(), json!(false));
    details.insert("deduplicated".to_string(), json!(true));
    match answer {
        "retain" if input.explicitly_authorized_persistence => {
            details.insert("caller_must_write".to_string(), json!(true));
            details.insert("verify_current_file_revision".to_string(), json!(true));
            details.insert("readback_required".to_string(), json!(true));
            ConsumerContinuation::new(
                ConsumerAction::PersistInstruction,
                "already authorized standing direction may be persisted only by the native caller",
                details,
            )
        }
        "retain" | "propose" => {
            details.insert("explicit_approval_required".to_string(), json!(true));
            ConsumerContinuation::new(
                ConsumerAction::InstructionProposal,
                "useful standing-direction candidate returned as a scoped proposal",
                details,
            )
        }
        _ => ConsumerContinuation::new(
            ConsumerAction::NoInstructionPersistence,
            "correction is not a standing direction candidate",
            details,
        ),
    }
}

fn preference_continuation(
    use_id: UseId,
    answer: &str,
    independent_review_required: bool,
) -> ConsumerContinuation {
    let reviewer = use_id == UseId::Reviewer;
    let mut details = BTreeMap::new();
    details.insert("preference".to_string(), json!(answer));
    details.insert("among_already_eligible_only".to_string(), json!(true));
    details.insert("cannot_override_pins".to_string(), json!(true));
    details.insert("cannot_override_authority".to_string(), json!(true));
    details.insert("extra_provider_hop_enabled".to_string(), json!(false));
    details.insert("selection_performed".to_string(), json!(false));
    if reviewer {
        details.insert(
            "independent_review_required".to_string(),
            json!(independent_review_required),
        );
    }
    ConsumerContinuation::new(
        if reviewer {
            ConsumerAction::ReviewerPreference
        } else {
            ConsumerAction::ComputerPreference
        },
        "answered option is a preference inside the caller's existing eligible set",
        details,
    )
}

fn preservation_details(
    finding_count: usize,
    limitation_count: usize,
    completion_state: &str,
    approval_state: &str,
) -> BTreeMap<String, Value> {
    BTreeMap::from([
        ("technical_finding_count".to_string(), json!(finding_count)),
        ("limitation_count".to_string(), json!(limitation_count)),
        ("completion_state".to_string(), json!(completion_state)),
        ("approval_state".to_string(), json!(approval_state)),
        ("technical_findings_preserved".to_string(), json!(true)),
        ("limitations_preserved".to_string(), json!(true)),
        ("draft_altered_by_helper".to_string(), json!(false)),
    ])
}

fn uncertainty_reason(judgment: &JudgmentResult, application: &ApplicationDecision) -> String {
    if let ApplicationDecision::Rejected { reason } = application {
        let token = serde_json::to_value(reason)
            .ok()
            .and_then(|value| value.as_str().map(str::to_string))
            .unwrap_or_else(|| format!("{reason:?}"));
        return format!("application rejected as {token}; uncertainty behavior preserved");
    }
    match judgment.outcome {
        Outcome::Abstained => {
            "judgment abstained; terminal uncertainty behavior preserved without classifier retry"
                .to_string()
        }
        Outcome::Failed => "judgment failed; ordinary native behavior preserved".to_string(),
        Outcome::Answered => {
            "answered result was not applied; uncertainty behavior preserved".to_string()
        }
    }
}

fn default_continuation(use_id: UseId, reason: impl Into<String>) -> ConsumerContinuation {
    let reason = reason.into();
    let details = BTreeMap::new();
    let action = match use_id {
        UseId::WorkKind => ConsumerAction::OrdinaryNative,
        UseId::Tags => ConsumerAction::NoPositiveTag,
        UseId::CorrectionRetention => ConsumerAction::NoInstructionPersistence,
        UseId::RoutineEventRelevance => ConsumerAction::PassEvent,
        UseId::OutputReadability => ConsumerAction::KeepDraft,
        UseId::Reviewer => ConsumerAction::OrdinaryReviewerSelection,
        UseId::Computer => ConsumerAction::OrdinaryComputerPlacement,
        UseId::SavedReset => ConsumerAction::SavedResetUnavailable,
        UseId::InsideApprovedJob => ConsumerAction::NormalPermissionHandling,
    };
    ConsumerContinuation::new(action, reason, details)
}

fn categorized_fact(category: &str, value: Value) -> Fact {
    Fact::Categorized {
        category: category.to_string(),
        value,
    }
}

fn normalize_instruction(text: &str) -> String {
    text.split_whitespace()
        .collect::<Vec<_>>()
        .join(" ")
        .to_ascii_lowercase()
}

fn consumer_name(use_id: UseId) -> &'static str {
    match use_id {
        UseId::WorkKind => "work_kind",
        UseId::Reviewer => "reviewer",
        UseId::Computer => "computer",
        UseId::CorrectionRetention => "correction_retention",
        UseId::Tags => "tags",
        UseId::RoutineEventRelevance => "routine_event_relevance",
        UseId::OutputReadability => "output_readability",
        UseId::SavedReset => "saved_reset",
        UseId::InsideApprovedJob => "inside_approved_job",
    }
}
