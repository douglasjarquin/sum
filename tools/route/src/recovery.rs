//! Bounded worker recovery decisions.
//!
//! The evaluator is deliberately small and deterministic. It consumes explicit
//! evidence already reconciled by Work/Resume plus the currently authorized
//! route inventory; it never inspects terminals, mutates reservations, replays
//! provider traffic, or treats prose as a provider event. Unknown JSON fields
//! are carried only as opaque extension data and never gain meaning here.

use std::collections::{BTreeMap, BTreeSet};

use serde::{Deserialize, Serialize};

use crate::admission::ReservationState;
use crate::policy::SpendAuthorization;
use crate::remainder::{parse_time, parse_time_precise};
use crate::select::SpendRoute;

pub const INPUT_SCHEMA: &str = "sum-route-recovery-input-v1";
pub const OUTPUT_SCHEMA: &str = "sum-route-recovery-decision-v1";

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum AttemptOutcome {
    DefinitivePreLaunchFailure,
    ConfirmedNativeQuotaRefusal,
    UnavailableMeter,
    AuthOrTrustProblem,
    AmbiguousLaunch,
    SettledWorkerFailure,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum RecoveryAction {
    Select,
    Wait,
    Blocked,
    ReconcileRequired,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum ReservationAction {
    None,
    ReleaseAllowed,
    ReconcileRequired,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct RecoveryInput {
    pub schema: String,
    pub role: String,
    /// Maximum number of launches in the attempt chain, including the original.
    pub max_attempts: u32,
    /// RFC 3339 time at which the caller froze this evaluation.
    pub evaluated_at: String,
    #[serde(default)]
    pub authority: Authority,
    #[serde(default)]
    pub pin: Option<Pin>,
    #[serde(default)]
    pub routes: Vec<Route>,
    #[serde(default)]
    pub attempts: Vec<Attempt>,
    /// Unknown or forward-compatible fields remain opaque to recovery logic.
    #[serde(flatten)]
    pub extensions: BTreeMap<String, serde_json::Value>,
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct Authority {
    /// Standing authorized replacement account bindings copied from routing
    /// policy or explicit operator authority. An empty list means the assignment
    /// has no account-binding restriction; it never means a missing route
    /// identity can satisfy a nonempty restriction.
    #[serde(default)]
    pub account_bindings: Vec<String>,
    #[serde(default)]
    pub permission_profiles: Vec<String>,
    #[serde(default)]
    pub contexts: Vec<String>,
    /// Standing paid-spend authorization copied from routing policy. A denied
    /// or absent standing decision never becomes authorization during fallback.
    #[serde(default)]
    pub paid_authorization: SpendAuthorization,
    #[serde(flatten)]
    pub extensions: BTreeMap<String, serde_json::Value>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Pin {
    pub template: String,
    /// Explicit operator/user fallback inside the pin. Without this list a
    /// quota or failure event never authorizes substitution of a pin.
    #[serde(default)]
    pub fallback_templates: Vec<String>,
    #[serde(flatten)]
    pub extensions: BTreeMap<String, serde_json::Value>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Route {
    pub template: String,
    /// Explicit caller attestation that the route is eligible in the current
    /// selection decision. There is no implicit fail-open default.
    pub eligible: bool,
    /// Explicit caller attestation that the route satisfies the assignment's
    /// account, model, machine, context, and permission constraints.
    pub constraints_match: bool,
    #[serde(default)]
    pub account_binding: Option<String>,
    #[serde(default)]
    pub permission_profile: Option<String>,
    #[serde(default)]
    pub context: Option<String>,
    /// Included allowance, paid, saved-reset, or none, copied from the typed
    /// selector decision by the caller. Recovery compares but never redefines it.
    #[serde(default)]
    pub spend_route: Option<SpendRoute>,
    #[serde(default)]
    pub pool_keys: Vec<String>,
    #[serde(default)]
    pub reset_at: Option<String>,
    #[serde(default)]
    pub backoff_until: Option<String>,
    #[serde(flatten)]
    pub extensions: BTreeMap<String, serde_json::Value>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Attempt {
    pub template: String,
    pub outcome: AttemptOutcome,
    #[serde(default)]
    pub observed_at: Option<String>,
    /// Evidence category selected by the caller, such as native-exit,
    /// native-status, remainder, report, or worktree. The string is audit
    /// provenance only; recovery does not parse provider prose.
    #[serde(default)]
    pub evidence: Option<String>,
    #[serde(default)]
    pub pool_keys: Vec<String>,
    #[serde(default)]
    pub reset_at: Option<String>,
    #[serde(default)]
    pub retry_at: Option<String>,
    #[serde(default)]
    pub reservation_id: Option<String>,
    #[serde(default)]
    pub reservation_state: Option<ReservationState>,
    /// Explicit evidence that a pre-launch reservation capacity unit was never
    /// consumed by a started worker.
    #[serde(default)]
    pub unused_reservation_confirmed: bool,
    /// Explicit evidence that the old worker no longer writes the checkout.
    #[serde(default)]
    pub writer_settled: bool,
    /// Explicit evidence that files changed before failure or refusal.
    #[serde(default)]
    pub partial_work: bool,
    /// The compact checkpoint or durable task-note preservation required before
    /// replacing a partial worker.
    #[serde(default)]
    pub checkpoint_saved: bool,
    #[serde(default)]
    pub candidate_head: Option<String>,
    /// Recheck of externally visible actions before any replay.
    #[serde(default)]
    pub external_actions_rechecked: bool,
    #[serde(flatten)]
    pub extensions: BTreeMap<String, serde_json::Value>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ExcludedRoute {
    pub template: String,
    pub reasons: Vec<String>,
    #[serde(default)]
    pub until: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct PermissionBoundary {
    pub account_preserved: bool,
    pub permission_profile_preserved: bool,
    pub context_preserved: bool,
    pub paid_route_within_standing_authorization: bool,
    pub pin_preserved: bool,
    pub merge_authorization_changed: bool,
    pub deployment_authorization_changed: bool,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct RecoveryDecision {
    pub schema: String,
    pub role: String,
    pub action: RecoveryAction,
    pub outcome: Option<AttemptOutcome>,
    #[serde(default)]
    pub selected_template: Option<String>,
    /// Exact replacement identity copied from the selected route. Null means
    /// unknown; recovery never invents account, context, or permission identity.
    #[serde(default)]
    pub selected_account_binding: Option<String>,
    #[serde(default)]
    pub selected_permission_profile: Option<String>,
    #[serde(default)]
    pub selected_context: Option<String>,
    #[serde(default)]
    pub selected_spend_route: Option<SpendRoute>,
    #[serde(default)]
    pub selected_pool_keys: Vec<String>,
    #[serde(default)]
    pub wait_until: Option<String>,
    pub blockers: Vec<String>,
    pub excluded_routes: Vec<ExcludedRoute>,
    pub attempts_used: u32,
    pub max_attempts: u32,
    pub reservation_action: ReservationAction,
    #[serde(default)]
    pub reservation_id: Option<String>,
    pub checkpoint_required: bool,
    pub writer_reconciliation_required: bool,
    pub external_action_recheck_required: bool,
    #[serde(default)]
    pub replacement_reason: Option<String>,
    #[serde(default)]
    pub preserved_candidate_head: Option<String>,
    pub permission_boundary: PermissionBoundary,
}

pub fn parse_input(bytes: &[u8]) -> Result<RecoveryInput, String> {
    let input: RecoveryInput = serde_json::from_slice(bytes).map_err(|e| e.to_string())?;
    validate(&input)?;
    Ok(input)
}

fn valid_time(value: &Option<String>, field: &str) -> Result<(), String> {
    if let Some(value) = value
        && parse_time(value).is_none()
    {
        return Err(format!("invalid {field} timestamp"));
    }
    Ok(())
}

pub fn validate(input: &RecoveryInput) -> Result<(), String> {
    if input.schema != INPUT_SCHEMA {
        return Err("recovery-input-schema".into());
    }
    if input.role.is_empty() {
        return Err("role-required".into());
    }
    if input.max_attempts == 0 {
        return Err("max-attempts-positive".into());
    }
    if parse_time(&input.evaluated_at).is_none() {
        return Err("invalid evaluated_at timestamp".into());
    }
    let mut route_names = BTreeSet::new();
    for route in &input.routes {
        if route.template.is_empty() {
            return Err("route-template-required".into());
        }
        if !route_names.insert(route.template.clone()) {
            return Err(format!("duplicate route {}", route.template));
        }
        valid_time(&route.reset_at, "route.reset_at")?;
        valid_time(&route.backoff_until, "route.backoff_until")?;
    }
    for attempt in &input.attempts {
        if attempt.template.is_empty() {
            return Err("attempt-template-required".into());
        }
        valid_time(&attempt.observed_at, "attempt.observed_at")?;
        valid_time(&attempt.reset_at, "attempt.reset_at")?;
        valid_time(&attempt.retry_at, "attempt.retry_at")?;
    }
    if let Some(pin) = &input.pin {
        if pin.template.is_empty() {
            return Err("pin-template-required".into());
        }
        if pin.fallback_templates.iter().any(String::is_empty) {
            return Err("pin-fallback-template-required".into());
        }
    }
    Ok(())
}

fn future(value: &Option<String>, now: (i64, u32)) -> bool {
    value
        .as_deref()
        .and_then(parse_time_precise)
        .is_some_and(|time| time > now)
}

fn earliest(values: impl IntoIterator<Item = String>) -> Option<String> {
    values
        .into_iter()
        .filter_map(|value| parse_time_precise(&value).map(|time| (time, value)))
        .min_by_key(|(time, _)| *time)
        .map(|(_, value)| value)
}

fn latest_time(values: impl IntoIterator<Item = String>) -> Option<String> {
    values
        .into_iter()
        .filter_map(|value| parse_time_precise(&value).map(|time| (time, value)))
        .max_by_key(|(time, _)| *time)
        .map(|(_, value)| value)
}

fn boundary(input: &RecoveryInput, selected: Option<&Route>) -> PermissionBoundary {
    let authority = &input.authority;
    PermissionBoundary {
        account_preserved: authority.account_bindings.is_empty()
            || selected.is_some_and(|route| {
                route
                    .account_binding
                    .as_ref()
                    .is_some_and(|actual| authority.account_bindings.contains(actual))
            }),
        permission_profile_preserved: authority.permission_profiles.is_empty()
            || selected.is_some_and(|route| {
                route
                    .permission_profile
                    .as_ref()
                    .is_some_and(|actual| authority.permission_profiles.contains(actual))
            }),
        context_preserved: authority.contexts.is_empty()
            || selected.is_some_and(|route| {
                route
                    .context
                    .as_ref()
                    .is_some_and(|actual| authority.contexts.contains(actual))
            }),
        paid_route_within_standing_authorization: !selected
            .is_some_and(|route| route.spend_route == Some(SpendRoute::Paid))
            || authority.paid_authorization == SpendAuthorization::Standing,
        pin_preserved: input.pin.as_ref().is_none_or(|pin| {
            selected.is_none_or(|route| {
                route.template == pin.template || pin.fallback_templates.contains(&route.template)
            })
        }),
        merge_authorization_changed: false,
        deployment_authorization_changed: false,
    }
}

fn base_decision(input: &RecoveryInput, action: RecoveryAction) -> RecoveryDecision {
    let latest = input.attempts.last();
    RecoveryDecision {
        schema: OUTPUT_SCHEMA.into(),
        role: input.role.clone(),
        action,
        outcome: latest.map(|attempt| attempt.outcome),
        selected_template: None,
        selected_account_binding: None,
        selected_permission_profile: None,
        selected_context: None,
        selected_spend_route: None,
        selected_pool_keys: Vec::new(),
        wait_until: None,
        blockers: Vec::new(),
        excluded_routes: Vec::new(),
        attempts_used: input.attempts.len() as u32,
        max_attempts: input.max_attempts,
        reservation_action: ReservationAction::None,
        reservation_id: latest.and_then(|attempt| attempt.reservation_id.clone()),
        checkpoint_required: false,
        writer_reconciliation_required: false,
        external_action_recheck_required: false,
        replacement_reason: None,
        preserved_candidate_head: latest.and_then(|attempt| attempt.candidate_head.clone()),
        permission_boundary: boundary(input, None),
    }
}

fn add_exclusion(
    decision: &mut RecoveryDecision,
    template: &str,
    reason: impl Into<String>,
    until: Option<String>,
) {
    let reason = reason.into();
    if let Some(existing) = decision
        .excluded_routes
        .iter_mut()
        .find(|excluded| excluded.template == template)
    {
        if !existing.reasons.contains(&reason) {
            existing.reasons.push(reason);
        }
        if existing.until.is_none() {
            existing.until = until;
        }
    } else {
        decision.excluded_routes.push(ExcludedRoute {
            template: template.into(),
            reasons: vec![reason],
            until,
        });
    }
}

/// Evaluate one frozen recovery input. The result is deterministic and has no
/// side effects; callers explicitly perform any reconciliation, release,
/// checkpoint, or native launch through the owning workflow.
pub fn evaluate(input: &RecoveryInput) -> RecoveryDecision {
    if input.attempts.is_empty() {
        let mut decision = base_decision(input, RecoveryAction::Blocked);
        decision.blockers.push("no-attempt-outcome".into());
        return decision;
    }
    let latest = input.attempts.last().expect("nonempty attempts");
    let now = parse_time_precise(&input.evaluated_at).unwrap_or((0, 0));

    match latest.outcome {
        AttemptOutcome::UnavailableMeter => {
            let mut decision = base_decision(input, RecoveryAction::Blocked);
            decision
                .blockers
                .push("meter-unavailable-not-quota-or-auth-evidence".into());
            return decision;
        }
        AttemptOutcome::AuthOrTrustProblem => {
            let mut decision = base_decision(input, RecoveryAction::Blocked);
            decision
                .blockers
                .push("authentication-or-trust-requires-operator".into());
            return decision;
        }
        AttemptOutcome::AmbiguousLaunch => {
            let mut decision = base_decision(input, RecoveryAction::ReconcileRequired);
            decision
                .blockers
                .push("inspect-native-address-status-report-and-worktree-before-retry".into());
            decision.writer_reconciliation_required = true;
            decision.reservation_action = ReservationAction::ReconcileRequired;
            return decision;
        }
        _ => {}
    }

    if input.attempts.len() as u32 >= input.max_attempts {
        let mut decision = base_decision(input, RecoveryAction::Blocked);
        decision.blockers.push("retry-budget-exhausted".into());
        return decision;
    }

    if latest.partial_work {
        if !latest.writer_settled {
            let mut decision = base_decision(input, RecoveryAction::ReconcileRequired);
            decision
                .blockers
                .push("previous-writer-not-proven-settled".into());
            decision.writer_reconciliation_required = true;
            decision.reservation_action = ReservationAction::ReconcileRequired;
            return decision;
        }
        if !latest.checkpoint_saved {
            let mut decision = base_decision(input, RecoveryAction::Blocked);
            decision
                .blockers
                .push("checkpoint-or-durable-task-note-required-before-replacement".into());
            decision.checkpoint_required = true;
            return decision;
        }
    } else if latest.outcome != AttemptOutcome::DefinitivePreLaunchFailure && !latest.writer_settled
    {
        let mut decision = base_decision(input, RecoveryAction::ReconcileRequired);
        decision
            .blockers
            .push("post-launch-writer-state-unreconciled".into());
        decision.writer_reconciliation_required = true;
        decision.reservation_action = ReservationAction::ReconcileRequired;
        return decision;
    }
    if latest.outcome != AttemptOutcome::DefinitivePreLaunchFailure
        && !latest.external_actions_rechecked
    {
        let mut decision = base_decision(input, RecoveryAction::Blocked);
        decision
            .blockers
            .push("externally-visible-actions-unrechecked".into());
        decision.external_action_recheck_required = true;
        return decision;
    }

    let mut decision = base_decision(input, RecoveryAction::Blocked);
    if latest.outcome == AttemptOutcome::DefinitivePreLaunchFailure {
        if latest.unused_reservation_confirmed {
            if latest
                .reservation_state
                .as_ref()
                .is_some_and(|state| *state != ReservationState::Released)
            {
                decision.reservation_action = ReservationAction::ReleaseAllowed;
            }
        } else if latest.reservation_state.is_some() {
            decision.action = RecoveryAction::ReconcileRequired;
            decision.reservation_action = ReservationAction::ReconcileRequired;
            decision
                .blockers
                .push("pre-launch-reservation-use-unconfirmed".into());
            return decision;
        }
    } else if latest
        .reservation_state
        .as_ref()
        .is_some_and(|state| *state != ReservationState::Released)
    {
        decision.action = RecoveryAction::ReconcileRequired;
        decision.reservation_action = ReservationAction::ReconcileRequired;
        decision
            .blockers
            .push("reservation-not-reconciled-released".into());
        return decision;
    }

    // Failed or rejected routes are excluded for the remainder of this attempt
    // chain. This is what makes retries finite and prevents oscillation.
    let mut failed = BTreeSet::new();
    for attempt in &input.attempts {
        if matches!(
            attempt.outcome,
            AttemptOutcome::DefinitivePreLaunchFailure
                | AttemptOutcome::ConfirmedNativeQuotaRefusal
                | AttemptOutcome::SettledWorkerFailure
        ) {
            failed.insert(attempt.template.clone());
        }
    }

    let mut pin_allowed: Option<BTreeSet<String>> = None;
    if let Some(pin) = &input.pin {
        let mut allowed = BTreeSet::from([pin.template.clone()]);
        allowed.extend(pin.fallback_templates.iter().cloned());
        pin_allowed = Some(allowed);
    }

    let quota_attempts: Vec<&Attempt> = input
        .attempts
        .iter()
        .filter(|attempt| attempt.outcome == AttemptOutcome::ConfirmedNativeQuotaRefusal)
        .collect();
    let mut wait_candidates = Vec::new();

    for route in &input.routes {
        let mut permanent = Vec::new();
        let mut until_values = Vec::new();
        if !route.eligible {
            permanent.push("route-ineligible".to_string());
        }
        if !route.constraints_match {
            permanent.push("explicit-constraints-not-preserved".to_string());
        }
        if failed.contains(&route.template) {
            permanent.push("route-rejected-in-attempt-chain".to_string());
        }
        if let Some(allowed) = &pin_allowed
            && !allowed.contains(&route.template)
        {
            permanent.push("not-authorized-pin-or-explicit-pin-fallback".to_string());
        }
        if !input.authority.account_bindings.is_empty() {
            match &route.account_binding {
                Some(actual) if input.authority.account_bindings.contains(actual) => {}
                Some(_) => permanent.push("account-binding-changed".to_string()),
                None => permanent.push("account-binding-unknown".to_string()),
            }
        }
        if !input.authority.permission_profiles.is_empty() {
            match &route.permission_profile {
                Some(actual) if input.authority.permission_profiles.contains(actual) => {}
                Some(_) => permanent.push("permission-profile-changed".to_string()),
                None => permanent.push("permission-profile-unknown".to_string()),
            }
        }
        if !input.authority.contexts.is_empty() {
            match &route.context {
                Some(actual) if input.authority.contexts.contains(actual) => {}
                Some(_) => permanent.push("context-changed".to_string()),
                None => permanent.push("context-unknown".to_string()),
            }
        }
        if route.spend_route == Some(SpendRoute::Paid)
            && input.authority.paid_authorization != SpendAuthorization::Standing
        {
            permanent.push("paid-route-not-within-standing-authorization".to_string());
        }

        for time in [&route.reset_at, &route.backoff_until]
            .into_iter()
            .flatten()
        {
            if future(&Some(time.clone()), now) {
                until_values.push(time.clone());
            }
        }
        for attempt in &quota_attempts {
            let shared_pool = !attempt.pool_keys.is_empty()
                && attempt
                    .pool_keys
                    .iter()
                    .any(|key| route.pool_keys.contains(key));
            if shared_pool {
                let mut pool_wait = Vec::new();
                for time in [&attempt.reset_at, &attempt.retry_at].into_iter().flatten() {
                    if future(&Some(time.clone()), now) {
                        pool_wait.push(time.clone());
                    }
                }
                if !pool_wait.is_empty() {
                    until_values.extend(pool_wait);
                } else if attempt.reset_at.is_none() && attempt.retry_at.is_none() {
                    permanent.push("shared-pool-quota-refusal-without-reset".to_string());
                }
            }
        }

        if !permanent.is_empty() || !until_values.is_empty() {
            let until = latest_time(until_values);
            if until.is_none() || !permanent.is_empty() {
                for reason in &permanent {
                    add_exclusion(
                        &mut decision,
                        &route.template,
                        reason.clone(),
                        until.clone(),
                    );
                }
            } else {
                add_exclusion(
                    &mut decision,
                    &route.template,
                    "route-backoff-or-reset-pending",
                    until.clone(),
                );
            }
            if permanent.is_empty()
                && let Some(until) = until
            {
                wait_candidates.push(until);
            }
            continue;
        }

        decision.selected_template = Some(route.template.clone());
        decision.selected_account_binding = route.account_binding.clone();
        decision.selected_permission_profile = route.permission_profile.clone();
        decision.selected_context = route.context.clone();
        decision.selected_spend_route = route.spend_route;
        decision.selected_pool_keys = route.pool_keys.clone();
        decision.action = RecoveryAction::Select;
        decision.replacement_reason = Some(
            match latest.outcome {
                AttemptOutcome::DefinitivePreLaunchFailure => "definitive-pre-launch-failure",
                AttemptOutcome::ConfirmedNativeQuotaRefusal => "confirmed-native-quota-refusal",
                AttemptOutcome::SettledWorkerFailure => "settled-worker-failure",
                _ => "attempt-outcome",
            }
            .into(),
        );
        decision.permission_boundary = boundary(input, Some(route));
        return decision;
    }

    if input.pin.is_some()
        && input
            .pin
            .as_ref()
            .is_some_and(|pin| pin.fallback_templates.is_empty())
    {
        decision
            .blockers
            .push("pin-has-no-explicit-authorized-fallback".into());
    }
    if let Some(wait_until) = earliest(wait_candidates) {
        decision.action = RecoveryAction::Wait;
        decision.wait_until = Some(wait_until);
        decision
            .blockers
            .push("eligible-routes-waiting-for-reset-or-backoff".into());
    } else {
        decision
            .blockers
            .push("no-eligible-route-within-authority".into());
    }
    decision.permission_boundary = boundary(input, None);
    decision
}
