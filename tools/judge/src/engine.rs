use crate::{
    duration_from_ms, echo_fragment, monotonic_elapsed_ms, validate_request, Answerer,
    AnswererAttempt, AnswererKind, AttemptRecord, ExtraUsage, FailureDetail, FailureKind,
    JudgmentRequest, JudgmentResult, Outcome, ResultSource, MAX_ATTEMPTS,
};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};

#[derive(Clone, Debug)]
pub struct CancellationToken {
    pub(crate) flag: Arc<AtomicBool>,
}

impl CancellationToken {
    pub fn new() -> Self {
        Self {
            flag: Arc::new(AtomicBool::new(false)),
        }
    }

    pub fn cancel(&self) {
        self.flag.store(true, Ordering::Relaxed);
    }

    pub fn is_cancelled(&self) -> bool {
        self.flag.load(Ordering::Relaxed)
    }
}

impl Default for CancellationToken {
    fn default() -> Self {
        Self::new()
    }
}

#[derive(Clone, Copy, Debug)]
pub struct Deadline {
    start: Instant,
    budget: Duration,
}

impl Deadline {
    pub fn start(deadline_ms: u64) -> Self {
        Self::from_start(Instant::now(), deadline_ms)
    }

    pub(crate) fn from_start(start: Instant, deadline_ms: u64) -> Self {
        Self {
            start,
            budget: duration_from_ms(deadline_ms),
        }
    }

    pub fn remaining(&self) -> Option<Duration> {
        self.budget.checked_sub(self.start.elapsed())
    }

    pub fn remaining_ms(&self) -> u64 {
        self.remaining().map(|d| d.as_millis() as u64).unwrap_or(0)
    }

    pub fn expired(&self) -> bool {
        self.remaining().is_none()
    }

    pub fn elapsed_ms(&self) -> u64 {
        monotonic_elapsed_ms(self.start)
    }

    pub fn budget_ms(&self) -> u64 {
        self.budget.as_millis().min(u128::from(u64::MAX)) as u64
    }
}

#[derive(Clone, Copy, Debug)]
pub struct SharedBudget {
    deadline_ms: u64,
}

impl SharedBudget {
    pub fn new(deadline_ms: u64) -> Self {
        Self { deadline_ms }
    }
}

pub struct JudgmentEngine {
    answerers: Vec<Box<dyn Answerer>>,
}

impl JudgmentEngine {
    pub fn new(answerers: Vec<Box<dyn Answerer>>) -> Self {
        Self { answerers }
    }

    pub fn production() -> Self {
        Self::new(vec![
            Box::new(crate::JevAnswerer::production()),
            Box::new(crate::NativeAnswerer::unavailable()),
            Box::new(crate::ProviderAnswerer::unavailable()),
        ])
    }

    pub fn judge(
        &self,
        request: &JudgmentRequest,
        cancellation: &CancellationToken,
    ) -> JudgmentResult {
        let deadline = Deadline::start(request.deadline_ms);
        self.judge_with_deadline(request, &deadline, cancellation)
    }

    pub fn judge_with_deadline(
        &self,
        request: &JudgmentRequest,
        deadline: &Deadline,
        cancellation: &CancellationToken,
    ) -> JudgmentResult {
        if let Err(failure) = validate_executable_request(request) {
            return failure_result(request, failure, deadline.elapsed_ms(), Vec::new(), false);
        }
        if let Some(failure) = preflight_denial(request) {
            return failure_result(request, failure, deadline.elapsed_ms(), Vec::new(), false);
        }

        let mut attempts = Vec::new();
        let mut invocations = 0u32;
        let mut fallback_step_used = false;
        let mut last_failure = FailureDetail::new(
            FailureKind::FallbackExhausted,
            "no authorized answerer was usable",
        );

        for (fallback_index, kind) in request.policy.fallback_order.iter().enumerate() {
            if cancellation.is_cancelled() {
                return failure_result(
                    request,
                    FailureDetail::new(
                        FailureKind::Cancelled,
                        "cancellation was requested before the next answerer",
                    ),
                    deadline.elapsed_ms(),
                    attempts,
                    fallback_step_used,
                );
            }
            if deadline.expired() {
                return failure_result(
                    request,
                    FailureDetail::new(
                        FailureKind::DeadlineExceeded,
                        "the shared deadline expired before the next answerer",
                    ),
                    deadline.elapsed_ms(),
                    attempts,
                    fallback_step_used,
                );
            }
            if *kind == AnswererKind::Jev && request.policy.jev_disabled {
                continue;
            }
            if request
                .policy
                .usage_cap
                .is_some_and(|cap| invocations >= cap)
            {
                break;
            }
            let Some(answerer) = self
                .answerers
                .iter()
                .find(|answerer| answerer.kind() == *kind)
            else {
                last_failure = FailureDetail::new(
                    FailureKind::Unavailable,
                    "authorized answerer has no configured adapter",
                );
                continue;
            };

            invocations = invocations.saturating_add(1);
            fallback_step_used |= fallback_index > 0;
            let attempt_start = Instant::now();
            let attempt = answerer.answer(request, deadline, cancellation);
            let elapsed_ms = monotonic_elapsed_ms(attempt_start).max(attempt.elapsed_ms);
            let bounded_attempt = bounded_attempt(attempt, *kind, elapsed_ms);

            if cancellation.is_cancelled() {
                attempts.push(record_attempt(&bounded_attempt, *kind));
                return failure_result(
                    request,
                    FailureDetail::new(
                        FailureKind::Cancelled,
                        "cancellation was requested while an answer was in flight",
                    ),
                    deadline.elapsed_ms(),
                    attempts,
                    fallback_step_used,
                );
            }
            if deadline.expired() {
                attempts.push(record_attempt(&bounded_attempt, *kind));
                return failure_result(
                    request,
                    FailureDetail::new(
                        FailureKind::DeadlineExceeded,
                        "the answer arrived after the shared deadline",
                    ),
                    deadline.elapsed_ms(),
                    attempts,
                    fallback_step_used,
                );
            }

            match bounded_attempt.outcome {
                Outcome::Answered => {
                    let answer = bounded_attempt.answer.clone().unwrap_or_default();
                    if closed_answer_allowed(request, &answer) {
                        attempts.push(record_attempt(&bounded_attempt, *kind));
                        return answered_result(
                            request,
                            *kind,
                            answer,
                            deadline.elapsed_ms(),
                            attempts,
                            fallback_step_used,
                            bounded_attempt.extra_usage,
                        );
                    }
                    last_failure = FailureDetail::new(
                        FailureKind::MalformedResponse,
                        "answerer returned a value outside the closed eligible answer set",
                    );
                    let rejected = AnswererAttempt::failed(
                        last_failure.clone(),
                        bounded_attempt.elapsed_ms,
                        bounded_attempt.extra_usage.clone(),
                    );
                    attempts.push(record_attempt(&rejected, *kind));
                }
                Outcome::Abstained => {
                    attempts.push(record_attempt(&bounded_attempt, *kind));
                    return abstained_result(
                        request,
                        *kind,
                        deadline.elapsed_ms(),
                        attempts,
                        fallback_step_used,
                        bounded_attempt.extra_usage,
                    );
                }
                Outcome::Failed => {
                    last_failure = bounded_attempt.failure.clone().unwrap_or_else(|| {
                        FailureDetail::new(
                            FailureKind::Unavailable,
                            "answerer failed without detail",
                        )
                    });
                    attempts.push(record_attempt(&bounded_attempt, *kind));
                }
            }
        }

        if cancellation.is_cancelled() {
            last_failure = FailureDetail::new(FailureKind::Cancelled, "cancellation was requested");
        } else if deadline.expired() {
            last_failure =
                FailureDetail::new(FailureKind::DeadlineExceeded, "the shared deadline expired");
        }
        failure_result(
            request,
            last_failure,
            deadline.elapsed_ms(),
            attempts,
            fallback_step_used,
        )
    }
}

fn validate_executable_request(request: &JudgmentRequest) -> Result<(), FailureDetail> {
    let errors = validate_request(request);
    if errors.is_empty() {
        Ok(())
    } else {
        Err(FailureDetail::new(
            FailureKind::InvalidRequest,
            format!("invalid request: {}", errors.join("; ")),
        ))
    }
}

fn preflight_denial(request: &JudgmentRequest) -> Option<FailureDetail> {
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

fn closed_answer_allowed(request: &JudgmentRequest, answer: &str) -> bool {
    request
        .allowed_answers
        .iter()
        .any(|allowed| allowed == answer)
        && request
            .eligible_answers
            .iter()
            .any(|eligible| eligible == answer)
}

fn bounded_attempt(
    attempt: AnswererAttempt,
    source: AnswererKind,
    elapsed_ms: u64,
) -> AnswererAttempt {
    let failure = match attempt.outcome {
        Outcome::Failed => Some(attempt.failure.unwrap_or_else(|| {
            FailureDetail::new(
                FailureKind::Unavailable,
                format!("{source:?} failed without detail"),
            )
        })),
        _ => None,
    };
    let answer = match attempt.outcome {
        Outcome::Answered => attempt.answer.map(|answer| echo_fragment(&answer)),
        _ => None,
    };
    AnswererAttempt {
        outcome: attempt.outcome,
        answer,
        failure,
        elapsed_ms,
        extra_usage: attempt.extra_usage,
    }
}

fn record_attempt(attempt: &AnswererAttempt, source: AnswererKind) -> AttemptRecord {
    AttemptRecord {
        source,
        outcome: attempt.outcome,
        failure: attempt.failure.clone(),
        elapsed_ms: attempt.elapsed_ms,
        extra_usage: attempt.extra_usage.clone(),
    }
}

fn result_shell(
    request: &JudgmentRequest,
    elapsed_ms: u64,
    attempts: Vec<AttemptRecord>,
    fallback_used: bool,
) -> JudgmentResult {
    JudgmentResult {
        outcome: Outcome::Failed,
        answer: None,
        source: ResultSource::Policy,
        use_id: request.use_id,
        request_id: echo_fragment(&request.request_id),
        question_id: echo_fragment(&request.question_id),
        question_version: request.question_version,
        task_revision: request.task_revision,
        policy_revision: request.policy_revision,
        deadline_ms: request.deadline_ms,
        elapsed_ms,
        attempts: attempts.into_iter().take(MAX_ATTEMPTS).collect(),
        fallback_used,
        failure: None,
        extra_usage: ExtraUsage::Unknown,
    }
}

fn answered_result(
    request: &JudgmentRequest,
    source: AnswererKind,
    answer: String,
    elapsed_ms: u64,
    attempts: Vec<AttemptRecord>,
    fallback_used: bool,
    extra_usage: ExtraUsage,
) -> JudgmentResult {
    let mut result = result_shell(request, elapsed_ms, attempts, fallback_used);
    result.outcome = Outcome::Answered;
    result.answer = Some(answer);
    result.source = source.into();
    result.extra_usage = extra_usage;
    result
}

fn abstained_result(
    request: &JudgmentRequest,
    source: AnswererKind,
    elapsed_ms: u64,
    attempts: Vec<AttemptRecord>,
    fallback_used: bool,
    extra_usage: ExtraUsage,
) -> JudgmentResult {
    let mut result = result_shell(request, elapsed_ms, attempts, fallback_used);
    result.outcome = Outcome::Abstained;
    result.source = source.into();
    result.extra_usage = extra_usage;
    result
}

fn failure_result(
    request: &JudgmentRequest,
    failure: FailureDetail,
    elapsed_ms: u64,
    attempts: Vec<AttemptRecord>,
    fallback_used: bool,
) -> JudgmentResult {
    let mut result = result_shell(request, elapsed_ms, attempts, fallback_used);
    result.outcome = Outcome::Failed;
    result.failure = Some(failure);
    result
}

pub fn judgment_batch(
    engine: &JudgmentEngine,
    requests: &[JudgmentRequest],
    budget: SharedBudget,
    cancellation: &CancellationToken,
) -> Vec<JudgmentResult> {
    let shared_start = Instant::now();
    let shared = Deadline::from_start(shared_start, budget.deadline_ms);
    requests
        .iter()
        .map(|request| {
            let remaining = shared.remaining_ms();
            let budget_ms = request.deadline_ms.min(remaining);
            let deadline = Deadline::from_start(shared_start, budget_ms);
            engine.judge_with_deadline(request, &deadline, cancellation)
        })
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::{AnswererKind, JudgmentPolicy};
    use std::collections::{BTreeMap, BTreeSet};

    #[test]
    fn cancellation_token_is_shared() {
        let token = CancellationToken::new();
        let clone = token.clone();
        token.cancel();
        assert!(clone.is_cancelled());
    }

    #[test]
    fn invalid_request_does_not_invoke_answerer() {
        struct Never;
        impl Answerer for Never {
            fn kind(&self) -> AnswererKind {
                AnswererKind::Native
            }
            fn answer(
                &self,
                _: &JudgmentRequest,
                _: &Deadline,
                _: &CancellationToken,
            ) -> AnswererAttempt {
                panic!("must not be invoked")
            }
        }
        let mut allowed = BTreeSet::new();
        allowed.insert(AnswererKind::Native);
        let request = JudgmentRequest {
            use_id: crate::UseId::Tags,
            request_id: String::new(),
            question_id: "q".into(),
            question_version: 1,
            question: "q?".into(),
            facts: BTreeMap::new(),
            allowed_answers: vec!["yes".into()],
            abstention_value: "uncertain".into(),
            policy: JudgmentPolicy {
                enabled: true,
                approved: true,
                allowed_answerers: allowed,
                fallback_order: vec![AnswererKind::Native],
                ..JudgmentPolicy::default()
            },
            deadline_ms: 1000,
            task_revision: 1,
            policy_revision: 1,
            eligible_answers: vec!["yes".into()],
        };
        let result =
            JudgmentEngine::new(vec![Box::new(Never)]).judge(&request, &CancellationToken::new());
        assert_eq!(result.outcome, Outcome::Failed);
        assert_eq!(result.failure.unwrap().kind, FailureKind::InvalidRequest);
    }
}
