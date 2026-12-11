//! Bounded, typed one-shot judgments for optional Sum callers.
//!
//! This crate deliberately models a narrow seam: a caller supplies a closed
//! question and bounded facts, an answerer returns one closed answer or
//! abstains, and the caller separately decides whether the result can apply.

use serde::{Deserialize, Serialize};
use serde_json::Value;
use std::collections::{BTreeMap, BTreeSet};
use std::fmt;
use std::sync::atomic::AtomicBool;
use std::sync::Arc;
use std::time::{Duration, Instant};

pub mod consumers;
pub mod engine;
pub mod jev;
pub mod shape;

pub use consumers::{
    apply_consumer_report, consumer_invocation_digest, run_consumer, run_consumer_with_deadline, ActivationState,
    ConsumerAction, ConsumerActivation, ConsumerAuthoritySnapshot, ConsumerContinuation,
    ConsumerInvocation, ConsumerReport,
};
pub use engine::{
    judgment_batch, BatchJudgment, CancellationToken, Deadline, JudgmentEngine, SharedBudget,
};
pub use jev::{JevAnswerer, NativeAnswerer, ProviderAnswerer};
pub use shape::{
    ensure_consumer_apply_shape, ensure_consumer_input_shape, ensure_consumer_invocation_shape,
    ensure_judgment_request_shape,
};

pub const MAX_FACTS: usize = 16;
pub const MAX_FACT_BYTES: usize = 4 * 1024;
pub const MAX_SINGLE_FACT_BYTES: usize = 1024;
pub const MAX_ANSWERS: usize = 32;
pub const MAX_REQUEST_BYTES: usize = 64 * 1024;
pub const MAX_CONSUMER_APPLY_BYTES: usize = 256 * 1024;
pub const MAX_ATTEMPTS: usize = 8;
pub const MAX_QUESTION_BYTES: usize = 2 * 1024;
pub const MAX_ID_BYTES: usize = 128;

pub const SAVED_RESET_PROVIDER_HOOK: &str = "saved-reset-provider-hook";
pub const INSIDE_APPROVED_JOB_ENFORCING_HOOK: &str = "inside-approved-job-enforcing-hook";

#[derive(Clone, Copy, Debug, Eq, PartialEq, Ord, PartialOrd, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum UseId {
    WorkKind,
    Reviewer,
    Computer,
    CorrectionRetention,
    Tags,
    RoutineEventRelevance,
    OutputReadability,
    SavedReset,
    InsideApprovedJob,
}

impl UseId {
    pub const ALL: [UseId; 9] = [
        UseId::WorkKind,
        UseId::Reviewer,
        UseId::Computer,
        UseId::CorrectionRetention,
        UseId::Tags,
        UseId::RoutineEventRelevance,
        UseId::OutputReadability,
        UseId::SavedReset,
        UseId::InsideApprovedJob,
    ];

    pub fn required_capability(self) -> Option<&'static str> {
        match self {
            UseId::SavedReset => Some(SAVED_RESET_PROVIDER_HOOK),
            UseId::InsideApprovedJob => Some(INSIDE_APPROVED_JOB_ENFORCING_HOOK),
            _ => None,
        }
    }
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct UseDescriptor {
    pub use_id: UseId,
    pub consequence_boundary: &'static str,
    pub abstention_behavior: &'static str,
    pub failure_behavior: &'static str,
    pub required_capability: Option<&'static str>,
}

impl UseId {
    pub fn descriptor(self) -> UseDescriptor {
        let (consequence_boundary, abstention_behavior, failure_behavior) = match self {
            UseId::WorkKind => (
                "route only the already bounded task through an existing caller-owned work route",
                "keep the caller's existing deterministic work-kind classification",
                "keep the caller's existing deterministic work-kind classification",
            ),
            UseId::Reviewer => (
                "prefer or reject only reviewers already eligible to the caller",
                "use the caller's ordinary reviewer selection without a positive preference",
                "use the caller's ordinary reviewer selection without a positive preference",
            ),
            UseId::Computer => (
                "record a bounded computer-use preference without replacing identity, trust, readiness, or permission checks",
                "preserve the current computer identity, trust, readiness, and permission handling",
                "preserve the current computer identity, trust, readiness, and permission handling",
            ),
            UseId::CorrectionRetention => (
                "retain only a correction the caller was already authorized to retain",
                "do not silently persist an ambiguous or uncertain instruction",
                "do not silently persist an ambiguous or uncertain instruction",
            ),
            UseId::Tags => (
                "apply only tags already approved by the caller",
                "apply no positive tag",
                "apply no positive tag",
            ),
            UseId::RoutineEventRelevance => (
                "suppress only an optional routine event classified as unrelated",
                "leave required operational events visible and optional events unchanged",
                "leave required operational events visible and optional events unchanged",
            ),
            UseId::OutputReadability => (
                "use readability only as advisory output feedback",
                "keep the caller's existing output and readability handling",
                "keep the caller's existing output and readability handling",
            ),
            UseId::SavedReset => (
                "classify reset relevance while the caller alone decides any reset",
                "wait and perform no provider reset",
                "wait and perform no provider reset",
            ),
            UseId::InsideApprovedJob => (
                "classify job containment without changing tool, credential, model, or permission authority",
                "preserve normal permission and credential handling",
                "preserve normal permission and credential handling",
            ),
        };
        UseDescriptor {
            use_id: self,
            consequence_boundary,
            abstention_behavior,
            failure_behavior,
            required_capability: self.required_capability(),
        }
    }
}

pub fn use_registry() -> [UseDescriptor; 9] {
    UseId::ALL.map(UseId::descriptor)
}

#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
pub struct ContractUse {
    pub use_id: UseId,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub required_capability: Option<&'static str>,
}

#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
pub struct ContractDocument {
    pub schema: &'static str,
    pub package: &'static str,
    pub cli_contract_version: u32,
    pub uses: Vec<ContractUse>,
}

pub fn contract_document() -> ContractDocument {
    ContractDocument {
        schema: "sum-judge-contract-v1",
        package: "sum-judge",
        cli_contract_version: 1,
        uses: UseId::ALL
            .into_iter()
            .map(|use_id| ContractUse {
                use_id,
                required_capability: use_id.required_capability(),
            })
            .collect(),
    }
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Ord, PartialOrd, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum AnswererKind {
    Jev,
    Native,
    Provider,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ResultSource {
    Jev,
    Native,
    Provider,
    Policy,
    Caller,
}

impl From<AnswererKind> for ResultSource {
    fn from(kind: AnswererKind) -> Self {
        match kind {
            AnswererKind::Jev => ResultSource::Jev,
            AnswererKind::Native => ResultSource::Native,
            AnswererKind::Provider => ResultSource::Provider,
        }
    }
}

#[derive(Clone, Debug)]
pub enum Fact {
    Plain(Value),
    Categorized { category: String, value: Value },
}

impl Serialize for Fact {
    fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        match self {
            Fact::Plain(value) => value.serialize(serializer),
            Fact::Categorized { category, value } => serde_json::json!({
                "category": category,
                "value": value,
            })
            .serialize(serializer),
        }
    }
}

struct StrictValueVisitor;

impl<'de> serde::de::Visitor<'de> for StrictValueVisitor {
    type Value = Value;

    fn expecting(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("any JSON value without duplicate object keys")
    }

    fn visit_bool<E>(self, value: bool) -> Result<Self::Value, E> {
        Ok(Value::Bool(value))
    }

    fn visit_i64<E>(self, value: i64) -> Result<Self::Value, E> {
        Ok(Value::Number(value.into()))
    }

    fn visit_u64<E>(self, value: u64) -> Result<Self::Value, E> {
        Ok(Value::Number(value.into()))
    }

    fn visit_f64<E: serde::de::Error>(self, value: f64) -> Result<Self::Value, E> {
        serde_json::Number::from_f64(value)
            .map(Value::Number)
            .ok_or_else(|| E::custom("JSON numbers must be finite"))
    }

    fn visit_str<E>(self, value: &str) -> Result<Self::Value, E> {
        Ok(Value::String(value.to_string()))
    }

    fn visit_string<E>(self, value: String) -> Result<Self::Value, E> {
        Ok(Value::String(value))
    }

    fn visit_none<E>(self) -> Result<Self::Value, E> {
        Ok(Value::Null)
    }

    fn visit_unit<E>(self) -> Result<Self::Value, E> {
        Ok(Value::Null)
    }

    fn visit_some<D: serde::Deserializer<'de>>(
        self,
        deserializer: D,
    ) -> Result<Self::Value, D::Error> {
        deserializer.deserialize_any(StrictValueVisitor)
    }

    fn visit_seq<A: serde::de::SeqAccess<'de>>(
        self,
        mut sequence: A,
    ) -> Result<Self::Value, A::Error> {
        let mut items = Vec::with_capacity(sequence.size_hint().unwrap_or(0));
        while let Some(item) = sequence.next_element_seed(StrictValueSeed)? {
            items.push(item);
        }
        Ok(Value::Array(items))
    }

    fn visit_map<A: serde::de::MapAccess<'de>>(self, mut map: A) -> Result<Self::Value, A::Error> {
        let mut object = serde_json::Map::new();
        while let Some(key) = map.next_key::<String>()? {
            if object.contains_key(&key) {
                return Err(serde::de::Error::custom(format!(
                    "duplicate key `{key}` in fact object"
                )));
            }
            object.insert(key, map.next_value_seed(StrictValueSeed)?);
        }
        Ok(Value::Object(object))
    }
}

struct StrictValueSeed;

impl<'de> serde::de::DeserializeSeed<'de> for StrictValueSeed {
    type Value = Value;

    fn deserialize<D: serde::Deserializer<'de>>(
        self,
        deserializer: D,
    ) -> Result<Self::Value, D::Error> {
        deserializer.deserialize_any(StrictValueVisitor)
    }
}

/// Parse one JSON value while rejecting duplicate object keys recursively.
///
/// Ordinary `serde_json::Value` deserialization keeps only the last duplicate
/// object member, so CLI trust boundaries must use this parser before typed
/// deserialization.
pub fn parse_strict_json(bytes: &[u8]) -> Result<Value, serde_json::Error> {
    let mut deserializer = serde_json::Deserializer::from_slice(bytes);
    let value = serde::Deserializer::deserialize_any(&mut deserializer, StrictValueVisitor)?;
    deserializer.end()?;
    Ok(value)
}

impl<'de> Deserialize<'de> for Fact {
    fn deserialize<D: serde::Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let value = deserializer.deserialize_any(StrictValueVisitor)?;
        let Some(object) = value.as_object() else {
            return Ok(Fact::Plain(value));
        };
        let wrapper_keys = object.contains_key("category") || object.contains_key("value");
        if !wrapper_keys {
            return Ok(Fact::Plain(value));
        }
        if object.len() == 2 {
            if let (Some(Value::String(category)), Some(fact_value)) =
                (object.get("category"), object.get("value"))
            {
                return Ok(Fact::Categorized {
                    category: category.clone(),
                    value: fact_value.clone(),
                });
            }
        }
        Err(serde::de::Error::custom(
            "fact objects containing `category` or `value` must be exactly the categorized wrapper shape",
        ))
    }
}

impl Fact {
    pub fn category(&self) -> &str {
        match self {
            Fact::Plain(_) => "task",
            Fact::Categorized { category, .. } => category,
        }
    }

    pub fn value(&self) -> &Value {
        match self {
            Fact::Plain(value) => value,
            Fact::Categorized { value, .. } => value,
        }
    }
}

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct JudgmentPolicy {
    pub enabled: bool,
    pub approved: bool,
    #[serde(default)]
    pub allowed_answerers: BTreeSet<AnswererKind>,
    #[serde(default)]
    pub fallback_order: Vec<AnswererKind>,
    #[serde(default)]
    pub permitted_data_categories: BTreeSet<String>,
    #[serde(default)]
    pub account_context: Option<String>,
    #[serde(default)]
    pub usage_cap: Option<u32>,
    #[serde(default)]
    pub jev_disabled: bool,
    #[serde(default)]
    pub qualified_capabilities: BTreeSet<String>,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct JudgmentRequest {
    pub use_id: UseId,
    pub request_id: String,
    pub question_id: String,
    pub question_version: u32,
    pub question: String,
    pub facts: BTreeMap<String, Fact>,
    pub allowed_answers: Vec<String>,
    pub abstention_value: String,
    pub policy: JudgmentPolicy,
    pub deadline_ms: u64,
    pub task_revision: u64,
    pub policy_revision: u64,
    #[serde(default)]
    pub eligible_answers: Vec<String>,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Outcome {
    Answered,
    Abstained,
    Failed,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum FailureKind {
    Disabled,
    Unapproved,
    UnauthorizedData,
    UnqualifiedCapability,
    InvalidRequest,
    Unavailable,
    Transport,
    Timeout,
    DeadlineExceeded,
    Cancelled,
    MalformedResponse,
    Authentication,
    FallbackExhausted,
}

#[derive(Clone, Debug, Eq, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct FailureDetail {
    pub kind: FailureKind,
    pub detail: String,
}

impl FailureDetail {
    pub fn new(kind: FailureKind, detail: impl AsRef<str>) -> Self {
        Self {
            kind,
            detail: sanitize_detail(detail.as_ref()),
        }
    }
}

#[derive(Clone, Debug, Default, Eq, PartialEq, Serialize, Deserialize)]
#[serde(tag = "status", rename_all = "snake_case")]
pub enum ExtraUsage {
    #[default]
    Unknown,
    Observed {
        fields: BTreeMap<String, Value>,
    },
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct AttemptRecord {
    pub source: AnswererKind,
    pub outcome: Outcome,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub failure: Option<FailureDetail>,
    pub elapsed_ms: u64,
    /// Whether this attempt actually attempted an external provider request.
    /// Pre-call unavailability, policy denial, endpoint rejection, and cancellation
    /// remain false so callers do not mistake them for attempted paid egress.
    #[serde(default)]
    pub provider_request: bool,
    #[serde(default)]
    pub extra_usage: ExtraUsage,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct JudgmentResult {
    pub outcome: Outcome,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub answer: Option<String>,
    pub source: ResultSource,
    pub use_id: UseId,
    pub request_id: String,
    pub question_id: String,
    pub question_version: u32,
    pub task_revision: u64,
    pub policy_revision: u64,
    pub deadline_ms: u64,
    pub elapsed_ms: u64,
    #[serde(default)]
    pub attempts: Vec<AttemptRecord>,
    pub fallback_used: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub failure: Option<FailureDetail>,
    #[serde(default)]
    pub extra_usage: ExtraUsage,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(tag = "error", rename_all = "snake_case")]
pub enum InputErrorEnvelope {
    InvalidRequest { failure: FailureDetail },
}

impl InputErrorEnvelope {
    pub fn invalid_request(detail: impl AsRef<str>) -> Self {
        Self::InvalidRequest {
            failure: FailureDetail::new(FailureKind::InvalidRequest, detail),
        }
    }
}

#[derive(Clone, Debug)]
pub struct ApplicationAuthority {
    pub task_revision: u64,
    pub policy_revision: u64,
    pub revoked: bool,
    pub cancelled: bool,
    pub eligible_answers: BTreeSet<String>,
    /// The caller-owned monotonic deadline supplied to the judgment that produced the result.
    pub deadline: Deadline,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ApplicationRejectReason {
    NotAnswered,
    EchoMismatch,
    StaleRevision,
    Revoked,
    Cancelled,
    Late,
    OutOfRange,
    InvalidResult,
}

#[derive(Clone, Debug, Eq, PartialEq, Serialize, Deserialize)]
#[serde(tag = "decision", rename_all = "snake_case")]
pub enum ApplicationDecision {
    Applied { answer: String },
    Rejected { reason: ApplicationRejectReason },
}

pub trait Answerer: Send {
    fn kind(&self) -> AnswererKind;
    fn answer(
        &self,
        request: &JudgmentRequest,
        deadline: &Deadline,
        cancellation: &CancellationToken,
    ) -> AnswererAttempt;
}

#[derive(Clone, Debug)]
pub struct AnswererAttempt {
    pub outcome: Outcome,
    pub answer: Option<String>,
    pub failure: Option<FailureDetail>,
    pub elapsed_ms: u64,
    pub extra_usage: ExtraUsage,
    pub provider_request: bool,
}

impl AnswererAttempt {
    pub fn answered(answer: impl Into<String>, elapsed_ms: u64, extra_usage: ExtraUsage) -> Self {
        Self {
            outcome: Outcome::Answered,
            answer: Some(answer.into()),
            failure: None,
            elapsed_ms,
            extra_usage,
            provider_request: false,
        }
    }

    pub fn abstained(elapsed_ms: u64, extra_usage: ExtraUsage) -> Self {
        Self {
            outcome: Outcome::Abstained,
            answer: None,
            failure: None,
            elapsed_ms,
            extra_usage,
            provider_request: false,
        }
    }

    pub fn failed(failure: FailureDetail, elapsed_ms: u64, extra_usage: ExtraUsage) -> Self {
        Self {
            outcome: Outcome::Failed,
            answer: None,
            failure: Some(failure),
            elapsed_ms,
            extra_usage,
            provider_request: false,
        }
    }

    pub fn with_provider_request(mut self) -> Self {
        self.provider_request = true;
        self
    }
}

pub fn validate_request(request: &JudgmentRequest) -> Vec<String> {
    let mut errors = Vec::new();
    valid_id(&request.request_id, "request_id", &mut errors);
    valid_id(&request.question_id, "question_id", &mut errors);
    if request.question_version == 0 {
        errors.push("question_version must be positive".to_string());
    }
    if request.question.is_empty() || request.question.len() > MAX_QUESTION_BYTES {
        errors.push("question must be non-empty and at most 2048 bytes".to_string());
    }
    if request.question.chars().any(char::is_control) {
        errors.push("question must not contain control characters".to_string());
    }
    if request.facts.len() > MAX_FACTS {
        errors.push(format!("facts contain more than {MAX_FACTS} entries"));
    }
    let mut total_fact_bytes = 0usize;
    for (name, fact) in &request.facts {
        valid_id(name, "fact name", &mut errors);
        valid_category(fact.category(), &mut errors);
        let bytes = serde_json::to_vec(fact.value())
            .map(|v| v.len())
            .unwrap_or(MAX_SINGLE_FACT_BYTES + 1);
        total_fact_bytes = total_fact_bytes.saturating_add(bytes);
        if bytes > MAX_SINGLE_FACT_BYTES {
            errors.push(format!(
                "fact `{name}` exceeds {MAX_SINGLE_FACT_BYTES} serialized bytes"
            ));
        }
        if value_depth(fact.value(), 0) > 5 {
            errors.push(format!("fact `{name}` is nested too deeply"));
        }
    }
    if total_fact_bytes > MAX_FACT_BYTES {
        errors.push(format!("facts exceed {MAX_FACT_BYTES} serialized bytes"));
    }
    validate_answers(request, &mut errors);
    if request.deadline_ms == 0 || request.deadline_ms > 30_000 {
        errors.push("deadline_ms must be between 1 and 30000".to_string());
    }
    validate_policy(request, &mut errors);
    errors
}

fn validate_answers(request: &JudgmentRequest, errors: &mut Vec<String>) {
    if request.allowed_answers.is_empty() || request.allowed_answers.len() > MAX_ANSWERS {
        errors.push("allowed_answers must contain between 1 and 32 answers".to_string());
    }
    let mut seen = BTreeSet::new();
    for answer in &request.allowed_answers {
        valid_answer(answer, "allowed answer", errors);
        if !seen.insert(answer) {
            errors.push(format!("duplicate allowed answer `{answer}`"));
        }
    }
    valid_answer(&request.abstention_value, "abstention value", errors);
    if seen.contains(&request.abstention_value) {
        errors.push("abstention_value must be distinct from allowed answers".to_string());
    }
    if request.eligible_answers.is_empty() {
        errors.push("eligible_answers must be non-empty".to_string());
    }
    let allowed: BTreeSet<_> = request.allowed_answers.iter().collect();
    let mut eligible_seen = BTreeSet::new();
    for answer in &request.eligible_answers {
        valid_answer(answer, "eligible answer", errors);
        if !allowed.contains(&answer) {
            errors.push(format!(
                "eligible answer `{answer}` is not an allowed answer"
            ));
        }
        if !eligible_seen.insert(answer) {
            errors.push(format!("duplicate eligible answer `{answer}`"));
        }
    }
}

fn validate_policy(request: &JudgmentRequest, errors: &mut Vec<String>) {
    if request.policy.fallback_order.is_empty()
        || request.policy.fallback_order.len() > MAX_ATTEMPTS
    {
        errors.push("fallback_order must contain between 1 and 8 answerers".to_string());
    }
    let mut fallback_seen = BTreeSet::new();
    for kind in &request.policy.fallback_order {
        if !request.policy.allowed_answerers.contains(kind) {
            errors.push(format!("fallback answerer `{kind:?}` is not allowed"));
        }
        if !fallback_seen.insert(*kind) {
            errors.push(format!("duplicate fallback answerer `{kind:?}`"));
        }
    }
    for category in &request.policy.permitted_data_categories {
        valid_category(category, errors);
    }
    if let Some(context) = &request.policy.account_context {
        if context.len() > MAX_ID_BYTES || context.chars().any(char::is_control) {
            errors.push("account_context must be a bounded printable string".to_string());
        }
    }
    for capability in &request.policy.qualified_capabilities {
        valid_id(capability, "qualified capability", errors);
    }
}

fn valid_id(value: &str, label: &str, errors: &mut Vec<String>) {
    if value.is_empty() || value.len() > MAX_ID_BYTES {
        errors.push(format!(
            "{label} must be non-empty and at most {MAX_ID_BYTES} bytes"
        ));
    }
    if value.chars().any(|c| c.is_control() || c.is_whitespace()) {
        errors.push(format!(
            "{label} must not contain whitespace or control characters"
        ));
    }
}

fn valid_answer(value: &str, label: &str, errors: &mut Vec<String>) {
    if value.is_empty() || value.len() > MAX_ID_BYTES {
        errors.push(format!(
            "{label} must be non-empty and at most {MAX_ID_BYTES} bytes"
        ));
    }
    if value.chars().any(char::is_control) {
        errors.push(format!("{label} must not contain control characters"));
    }
}

fn valid_category(value: &str, errors: &mut Vec<String>) {
    if value.is_empty()
        || value.len() > 64
        || value.chars().any(|c| c.is_control() || c.is_whitespace())
    {
        errors.push("data category must be a printable token of at most 64 bytes".to_string());
    }
}

fn value_depth(value: &Value, depth: usize) -> usize {
    match value {
        Value::Array(items) => items
            .iter()
            .map(|item| value_depth(item, depth + 1))
            .max()
            .unwrap_or(depth + 1),
        Value::Object(items) => items
            .values()
            .map(|item| value_depth(item, depth + 1))
            .max()
            .unwrap_or(depth + 1),
        _ => depth + 1,
    }
}

pub fn validate_result(result: &JudgmentResult) -> bool {
    let mut errors = Vec::new();
    valid_id(&result.request_id, "result request_id", &mut errors);
    valid_id(&result.question_id, "result question_id", &mut errors);
    if result.question_version == 0 || result.deadline_ms == 0 || result.deadline_ms > 30_000 {
        return false;
    }
    if !errors.is_empty() || result.attempts.len() > MAX_ATTEMPTS {
        return false;
    }
    let detail_valid = |failure: &FailureDetail| {
        failure.detail.len() <= 240 && !failure.detail.chars().any(char::is_control)
    };
    let usage_valid = |usage: &ExtraUsage| match usage {
        ExtraUsage::Unknown => true,
        ExtraUsage::Observed { fields } => {
            fields.len() <= 16
                && fields.iter().all(|(name, value)| {
                    !name.is_empty()
                        && name.len() <= MAX_ID_BYTES
                        && !name.chars().any(|c| c.is_control() || c.is_whitespace())
                        && serde_json::to_vec(value)
                            .map(|bytes| bytes.len() <= 1024)
                            .unwrap_or(false)
                        && value_depth(value, 0) <= 5
                })
        }
    };
    let attempts_valid = result.attempts.iter().all(|attempt| {
        usage_valid(&attempt.extra_usage)
            && match attempt.outcome {
                Outcome::Answered | Outcome::Abstained => attempt.failure.is_none(),
                Outcome::Failed => attempt.failure.as_ref().is_some_and(detail_valid),
            }
    });
    let preterminal_failed = result
        .attempts
        .iter()
        .take(result.attempts.len().saturating_sub(1))
        .all(|attempt| attempt.outcome == Outcome::Failed);
    let usage_consistent = match result.outcome {
        Outcome::Answered | Outcome::Abstained => result
            .attempts
            .last()
            .is_some_and(|attempt| attempt.extra_usage == result.extra_usage),
        Outcome::Failed => result.extra_usage == ExtraUsage::Unknown,
    };
    if !attempts_valid
        || !preterminal_failed
        || !usage_consistent
        || !usage_valid(&result.extra_usage)
    {
        return false;
    }
    if let Some(failure) = &result.failure {
        if !detail_valid(failure) {
            return false;
        }
    }
    if let Some(answer) = &result.answer {
        let mut answer_errors = Vec::new();
        valid_answer(answer, "result answer", &mut answer_errors);
        if !answer_errors.is_empty() {
            return false;
        }
    }
    let terminal_consistent = |source: ResultSource, outcome: Outcome| {
        result.attempts.last().is_some_and(|attempt| {
            Some(attempt.source) == answerer_kind_for_source(source) && attempt.outcome == outcome
        })
    };
    match result.outcome {
        Outcome::Answered => {
            result.answer.is_some()
                && result.failure.is_none()
                && answerer_kind_for_source(result.source).is_some()
                && terminal_consistent(result.source, Outcome::Answered)
        }
        Outcome::Abstained => {
            result.answer.is_none()
                && result.failure.is_none()
                && answerer_kind_for_source(result.source).is_some()
                && terminal_consistent(result.source, Outcome::Abstained)
        }
        Outcome::Failed => result.answer.is_none() && result.failure.is_some(),
    }
}

fn answerer_kind_for_source(source: ResultSource) -> Option<AnswererKind> {
    match source {
        ResultSource::Jev => Some(AnswererKind::Jev),
        ResultSource::Native => Some(AnswererKind::Native),
        ResultSource::Provider => Some(AnswererKind::Provider),
        ResultSource::Policy | ResultSource::Caller => None,
    }
}

pub(crate) fn preflight_denial(request: &JudgmentRequest) -> Option<FailureDetail> {
    if !request.policy.enabled {
        return Some(FailureDetail::new(
            FailureKind::Disabled,
            "this use is disabled by policy",
        ));
    }
    if !request.policy.approved {
        return Some(FailureDetail::new(
            FailureKind::Unapproved,
            "this use is not approved by policy",
        ));
    }
    if let Some(category) = request
        .facts
        .values()
        .map(|fact| fact.category())
        .find(|category| !request.policy.permitted_data_categories.contains(*category))
    {
        return Some(FailureDetail::new(
            FailureKind::UnauthorizedData,
            format!("fact data category `{category}` is not permitted"),
        ));
    }
    if let Some(required) = request.use_id.required_capability() {
        if !request.policy.qualified_capabilities.contains(required) {
            return Some(FailureDetail::new(
                FailureKind::UnqualifiedCapability,
                format!("use requires qualified capability `{required}`"),
            ));
        }
    }
    None
}

fn provenance_consistent(request: &JudgmentRequest, result: &JudgmentResult) -> bool {
    if result.outcome != Outcome::Failed {
        let Some(kind) = answerer_kind_for_source(result.source) else {
            return false;
        };
        if !request.policy.allowed_answerers.contains(&kind)
            || !request.policy.fallback_order.contains(&kind)
            || (kind == AnswererKind::Jev && request.policy.jev_disabled)
        {
            return false;
        }
    }
    if request
        .policy
        .usage_cap
        .is_some_and(|cap| result.attempts.len() > cap as usize)
    {
        return false;
    }
    let mut position = 0usize;
    let mut positions = Vec::with_capacity(result.attempts.len());
    for attempt in &result.attempts {
        if !request.policy.allowed_answerers.contains(&attempt.source)
            || (attempt.source == AnswererKind::Jev && request.policy.jev_disabled)
        {
            return false;
        }
        let Some(index) = request.policy.fallback_order[position..]
            .iter()
            .position(|candidate| *candidate == attempt.source)
            .map(|index| position + index)
        else {
            return false;
        };
        positions.push(index);
        position = index + 1;
    }
    result.fallback_used == positions.iter().any(|index| *index > 0)
}

pub fn evaluate_application(
    request: &JudgmentRequest,
    result: &JudgmentResult,
    authority: &ApplicationAuthority,
) -> ApplicationDecision {
    use ApplicationRejectReason::*;
    if !validate_result(result) {
        return ApplicationDecision::Rejected {
            reason: InvalidResult,
        };
    }
    if result.use_id != request.use_id
        || result.request_id != request.request_id
        || result.question_id != request.question_id
        || result.question_version != request.question_version
        || result.task_revision != request.task_revision
        || result.policy_revision != request.policy_revision
        || result.deadline_ms != request.deadline_ms
    {
        return ApplicationDecision::Rejected {
            reason: EchoMismatch,
        };
    }
    if !validate_request(request).is_empty()
        || preflight_denial(request).is_some()
        || !provenance_consistent(request, result)
    {
        return ApplicationDecision::Rejected {
            reason: InvalidResult,
        };
    }
    if authority.task_revision != request.task_revision
        || authority.policy_revision != request.policy_revision
    {
        return ApplicationDecision::Rejected {
            reason: StaleRevision,
        };
    }
    if authority.revoked {
        return ApplicationDecision::Rejected { reason: Revoked };
    }
    if authority.cancelled {
        return ApplicationDecision::Rejected { reason: Cancelled };
    }
    if result.elapsed_ms > result.deadline_ms || authority.deadline.expired() {
        return ApplicationDecision::Rejected { reason: Late };
    }
    if result.outcome != Outcome::Answered {
        return ApplicationDecision::Rejected {
            reason: NotAnswered,
        };
    }
    let answer = result.answer.as_ref().expect("validated answered result");
    let request_eligible: BTreeSet<_> = request.eligible_answers.iter().collect();
    if !request.allowed_answers.contains(answer)
        || !request_eligible.contains(&answer)
        || !authority.eligible_answers.contains(answer)
    {
        return ApplicationDecision::Rejected { reason: OutOfRange };
    }
    ApplicationDecision::Applied {
        answer: answer.clone(),
    }
}

pub fn sanitize_detail(detail: &str) -> String {
    detail
        .chars()
        .filter(|c| !c.is_control())
        .take(240)
        .collect::<String>()
}

pub fn echo_fragment(value: &str) -> String {
    value
        .chars()
        .filter(|c| !c.is_control())
        .take(MAX_ID_BYTES)
        .collect()
}

pub fn redact(text: &str, secret: Option<&str>) -> String {
    match secret.filter(|s| !s.is_empty()) {
        Some(secret) => text.replace(secret, "[redacted]"),
        None => text.to_string(),
    }
}

impl fmt::Debug for dyn Answerer {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "Answerer({:?})", self.kind())
    }
}

pub fn cancellation_flag() -> (CancellationToken, Arc<AtomicBool>) {
    let flag = Arc::new(AtomicBool::new(false));
    (CancellationToken { flag: flag.clone() }, flag)
}

pub(crate) fn monotonic_elapsed_ms(start: Instant) -> u64 {
    start.elapsed().as_millis().min(u128::from(u64::MAX)) as u64
}

pub(crate) fn duration_from_ms(ms: u64) -> Duration {
    Duration::from_millis(ms)
}
