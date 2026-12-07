use crate::{
    duration_from_ms, echo_fragment, monotonic_elapsed_ms, preflight_denial, validate_request,
    Answerer, AnswererAttempt, AnswererKind, AttemptRecord, ExtraUsage, FailureDetail, FailureKind,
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
    original_budget: Duration,
}

impl Deadline {
    pub fn start(deadline_ms: u64) -> Self {
        Self::from_start(Instant::now(), deadline_ms)
    }

    pub(crate) fn from_start(start: Instant, deadline_ms: u64) -> Self {
        Self {
            start,
            budget: duration_from_ms(deadline_ms),
            original_budget: duration_from_ms(deadline_ms),
        }
    }

    pub fn remaining(&self) -> Option<Duration> {
        self.remaining_at(Instant::now())
    }

    fn remaining_at(&self, now: Instant) -> Option<Duration> {
        self.budget.checked_sub(now.duration_since(self.start))
    }

    pub fn remaining_ms(&self) -> u64 {
        self.remaining_ms_at(Instant::now())
    }

    fn remaining_ms_at(&self, now: Instant) -> u64 {
        self.remaining_at(now)
            .map(|d| d.as_millis() as u64)
            .unwrap_or(0)
    }

    fn for_batch_item(&self, start: Instant, request_deadline_ms: u64) -> Self {
        let budget_ms = self.remaining_ms_at(start).min(request_deadline_ms);
        Self::from_start(start, budget_ms)
    }

    pub fn expired(&self) -> bool {
        self.budget.is_zero() || self.remaining().is_none()
    }

    /// Construct a caller-visible deadline view after `elapsed_ms` of a
    /// `deadline_ms` budget has passed. This is intended for process-boundary
    /// application rechecks; in-process callers should retain and pass the
    /// original monotonic `Deadline` instead.
    pub fn at_elapsed(elapsed_ms: u64, deadline_ms: u64) -> Self {
        Self {
            start: Instant::now(),
            budget: duration_from_ms(deadline_ms.saturating_sub(elapsed_ms)),
            original_budget: duration_from_ms(deadline_ms),
        }
    }

    pub fn elapsed_ms(&self) -> u64 {
        monotonic_elapsed_ms(self.start)
    }

    pub fn budget_ms(&self) -> u64 {
        self.budget.as_millis().min(u128::from(u64::MAX)) as u64
    }

    pub fn original_budget_ms(&self) -> u64 {
        self.original_budget.as_millis().min(u128::from(u64::MAX)) as u64
    }

    pub(crate) fn clamped_to(&self, max_deadline_ms: u64) -> Self {
        let max_original_budget = duration_from_ms(max_deadline_ms);
        if self.original_budget <= max_original_budget {
            return *self;
        }
        let elapsed_before_view = self.original_budget.saturating_sub(self.budget);
        let budget = max_original_budget
            .saturating_sub(elapsed_before_view)
            .min(self.budget);
        Self {
            start: self.start,
            budget,
            original_budget: max_original_budget,
        }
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
        let effective_budget = deadline.budget.min(duration_from_ms(request.deadline_ms));
        let effective_deadline = Deadline {
            start: deadline.start,
            budget: effective_budget,
            original_budget: effective_budget,
        };
        let deadline = &effective_deadline;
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
                    let mut rejected = AnswererAttempt::failed(
                        last_failure.clone(),
                        bounded_attempt.elapsed_ms,
                        bounded_attempt.extra_usage.clone(),
                    );
                    rejected.provider_request = bounded_attempt.provider_request;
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
        Outcome::Answered => attempt.answer,
        _ => None,
    };
    AnswererAttempt {
        outcome: attempt.outcome,
        answer,
        failure,
        elapsed_ms,
        extra_usage: attempt.extra_usage,
        provider_request: attempt.provider_request,
    }
}

fn record_attempt(attempt: &AnswererAttempt, source: AnswererKind) -> AttemptRecord {
    AttemptRecord {
        source,
        outcome: attempt.outcome,
        failure: attempt.failure.clone(),
        elapsed_ms: attempt.elapsed_ms,
        provider_request: attempt.provider_request,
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

#[derive(Clone, Debug)]
pub struct BatchJudgment {
    pub result: JudgmentResult,
    pub application_deadline: Deadline,
}

pub fn judgment_batch(
    engine: &JudgmentEngine,
    requests: &[JudgmentRequest],
    budget: SharedBudget,
    cancellation: &CancellationToken,
) -> Vec<BatchJudgment> {
    judgment_batch_with(requests, budget, Instant::now, |request, deadline| {
        engine.judge_with_deadline(request, deadline, cancellation)
    })
}

fn judgment_batch_with(
    requests: &[JudgmentRequest],
    budget: SharedBudget,
    now: impl Fn() -> Instant,
    mut judge: impl FnMut(&JudgmentRequest, &Deadline) -> JudgmentResult,
) -> Vec<BatchJudgment> {
    let shared = Deadline::from_start(now(), budget.deadline_ms);
    requests
        .iter()
        .map(|request| {
            let deadline = shared.for_batch_item(now(), request.deadline_ms);
            BatchJudgment {
                result: judge(request, &deadline),
                application_deadline: deadline,
            }
        })
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::{AnswererKind, JudgmentPolicy};
    use std::cell::Cell;
    use std::collections::{BTreeMap, BTreeSet};

    #[test]
    fn batch_remaining_time_is_not_charged_twice() {
        // docs/judgments.md: each item's remaining budget starts when that item starts.
        let batch_start = Instant::now();
        let second_start = batch_start + Duration::from_millis(80);
        let clock = Cell::new(batch_start);
        let mut dispatched = Vec::new();
        let results = judgment_batch_with(
            &[tag_request("req-first"), tag_request("req-second")],
            SharedBudget::new(100),
            || clock.get(),
            |request, deadline| {
                dispatched.push(*deadline);
                if request.request_id == "req-first" {
                    clock.set(second_start);
                    failure_result(
                        request,
                        FailureDetail::new(FailureKind::Transport, "slow failure"),
                        80,
                        Vec::new(),
                        false,
                    )
                } else {
                    answered_result(
                        request,
                        AnswererKind::Native,
                        "yes".into(),
                        5,
                        Vec::new(),
                        false,
                        ExtraUsage::Unknown,
                    )
                }
            },
        );

        for (label, deadline) in [
            ("dispatched", dispatched[1]),
            ("retained", results[1].application_deadline),
        ] {
            assert_eq!(deadline.budget_ms(), 20, "{label} budget");
            assert_eq!(deadline.start, second_start, "{label} start");
        }
    }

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
        let request = tag_request("");
        let result =
            JudgmentEngine::new(vec![Box::new(Never)]).judge(&request, &CancellationToken::new());
        assert_eq!(result.outcome, Outcome::Failed);
        assert_eq!(result.failure.unwrap().kind, FailureKind::InvalidRequest);
    }

    fn tag_request(request_id: &str) -> JudgmentRequest {
        JudgmentRequest {
            use_id: crate::UseId::Tags,
            request_id: request_id.into(),
            question_id: "q".into(),
            question_version: 1,
            question: "q?".into(),
            facts: BTreeMap::new(),
            allowed_answers: vec!["yes".into()],
            abstention_value: "uncertain".into(),
            policy: JudgmentPolicy {
                enabled: true,
                approved: true,
                allowed_answerers: BTreeSet::from([AnswererKind::Native]),
                fallback_order: vec![AnswererKind::Native],
                ..JudgmentPolicy::default()
            },
            deadline_ms: 1000,
            task_revision: 1,
            policy_revision: 1,
            eligible_answers: vec!["yes".into()],
        }
    }
}
