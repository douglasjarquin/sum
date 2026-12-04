//! Bounded worker recovery decisions.
//!
//! The evaluator consumes typed, reconciled evidence. Unknown JSON fields are
//! carried only as opaque extension data and never gain meaning here.

use std::cmp::Ordering;
use std::collections::{BTreeMap, BTreeSet};

use serde::{Deserialize, Serialize};

use crate::admission::ReservationState;
use crate::policy::SpendAuthorization;
use crate::remainder::{PreciseInstant, format_precise_instant, parse_time, parse_time_precise};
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

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum EvidenceSource {
    NativeLaunchError,
    NativeProviderRefusal,
    NativeWorkerFailure,
    RemainderOnly,
    TerminalProse,
    NativeAuthOrTrust,
    Missing,
}

impl<'de> Deserialize<'de> for EvidenceSource {
    fn deserialize<D>(deserializer: D) -> Result<Self, D::Error>
    where
        D: serde::Deserializer<'de>,
    {
        let value = String::deserialize(deserializer)?;
        match value.as_str() {
            "native-launch-error" => Ok(Self::NativeLaunchError),
            "native-provider-refusal" => Ok(Self::NativeProviderRefusal),
            "native-worker-failure" => Ok(Self::NativeWorkerFailure),
            "remainder-only" => Ok(Self::RemainderOnly),
            "terminal-prose" => Ok(Self::TerminalProse),
            "native-auth-or-trust" => Ok(Self::NativeAuthOrTrust),
            "missing" => Ok(Self::Missing),
            _ => Err(serde::de::Error::custom("unknown evidence source")),
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum EvidenceBool {
    True,
    False,
    Unknown,
}

impl<'de> Deserialize<'de> for EvidenceBool {
    fn deserialize<D>(deserializer: D) -> Result<Self, D::Error>
    where
        D: serde::Deserializer<'de>,
    {
        let value = serde_json::Value::deserialize(deserializer)?;
        match value {
            serde_json::Value::Bool(true) => Ok(Self::True),
            serde_json::Value::Bool(false) => Ok(Self::False),
            serde_json::Value::String(value) if value == "unknown" => Ok(Self::Unknown),
            _ => Err(serde::de::Error::custom(
                "expected true, false, or \"unknown\"",
            )),
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum WorktreeChanges {
    ConfirmedNone,
    PartialWork,
    Unknown,
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct LaunchReceipt {
    #[serde(default)]
    pub started: Option<EvidenceBool>,
    #[serde(default)]
    pub first_message_sent: Option<EvidenceBool>,
    #[serde(default)]
    pub native_address: Option<String>,
    #[serde(flatten)]
    pub extensions: BTreeMap<String, serde_json::Value>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct RecoveryInput {
    pub schema: String,
    pub role: String,
    #[serde(default)]
    pub task_id: Option<String>,
    /// Maximum number of distinct launch assignments in the chain, including the original.
    pub max_attempts: u32,
    /// RFC 3339 time at which the caller froze this evaluation.
    pub evaluated_at: String,
    #[serde(default)]
    pub authority: Authority,
    #[serde(default)]
    pub pin: Option<Pin>,
    /// Legacy flattened routes are accepted for the pure evaluator but are not
    /// a substitute for inspected selector inputs at the CLI boundary.
    #[serde(default)]
    pub routes: Vec<Route>,
    /// Attempt history. This array is required; omitting it is malformed input.
    pub attempts: Vec<Attempt>,
    /// Unknown or forward-compatible fields remain opaque to recovery logic.
    #[serde(flatten)]
    pub extensions: BTreeMap<String, serde_json::Value>,
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct Authority {
    #[serde(default)]
    pub allowed_accounts: Vec<String>,
    #[serde(default)]
    pub permission_profiles: Vec<String>,
    #[serde(default)]
    pub contexts: Vec<String>,
    #[serde(default)]
    pub paid_authorization: SpendAuthorization,
    #[serde(flatten)]
    pub extensions: BTreeMap<String, serde_json::Value>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Pin {
    /// Named template pins carry their template here. Fixed argv-only helper
    /// pins omit it; recovery never invents a template name for them.
    #[serde(default)]
    pub template: Option<String>,
    /// Explicit operator/user fallback inside the pin. Without this list a
    /// quota or failure event never authorizes substitution of a pin.
    #[serde(default)]
    pub authorized_fallbacks: Vec<String>,
    #[serde(flatten)]
    pub extensions: BTreeMap<String, serde_json::Value>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Route {
    pub template: String,
    pub eligible: bool,
    pub constraints_match: bool,
    #[serde(default)]
    pub account_binding: Option<String>,
    #[serde(default)]
    pub permission_profile: Option<String>,
    #[serde(default)]
    pub context: Option<String>,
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
pub struct ReconciliationReceipt {
    pub assignment_id: String,
    pub disposition: String,
    /// Exact outcome this receipt reconciles. Unknown extension aliases are
    /// opaque and never substitute for this typed binding.
    #[serde(default)]
    pub prior_outcome: Option<AttemptOutcome>,
    /// Exact observation timestamp of the state this receipt reconciles.
    #[serde(default)]
    pub prior_observed_at: Option<String>,
    #[serde(flatten)]
    pub extensions: BTreeMap<String, serde_json::Value>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum LaunchKind {
    Named,
    ArgvOnly,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Attempt {
    /// Stable identity of the launch assignment. Repeated observations for the
    /// same launch fold into one attempt rather than consuming budget twice.
    pub assignment_id: String,
    pub template: String,
    /// Typed launch identity. New records set this explicitly; legacy records
    /// that use the fixed-launch label `argv` without the field are argv-only.
    #[serde(default)]
    pub launch_kind: Option<LaunchKind>,
    pub outcome: AttemptOutcome,
    /// Typed provenance for the outcome classification.
    pub evidence_source: EvidenceSource,
    #[serde(default)]
    pub launch_receipt: Option<LaunchReceipt>,
    #[serde(default)]
    pub reconciliation_receipt: Option<ReconciliationReceipt>,
    #[serde(default)]
    pub observed_at: Option<String>,
    /// Legacy audit label. It is never classification evidence.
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
    #[serde(default)]
    pub unused_reservation_confirmed: bool,
    #[serde(default)]
    pub writer_settled: bool,
    /// Legacy partial-work boolean. New inputs should use `worktree_changes`.
    #[serde(default)]
    pub partial_work: bool,
    pub worktree_changes: WorktreeChanges,
    /// Legacy checkpoint boolean. New inputs must carry `checkpoint_ref` for
    /// partial-work replacement.
    #[serde(default)]
    pub checkpoint_saved: bool,
    #[serde(default)]
    pub checkpoint_ref: Option<String>,
    #[serde(default)]
    pub candidate_head: Option<String>,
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

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct HandoffEvidence {
    #[serde(default)]
    pub previous_assignment_id: Option<String>,
    #[serde(default)]
    pub source_assignment_id: Option<String>,
    #[serde(default)]
    pub checkpoint_ref: Option<String>,
    #[serde(default)]
    pub preserved_candidate_head: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ReconciliationReservation {
    pub assignment_id: String,
    pub reservation_id: String,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct RecoveryDecision {
    pub schema: String,
    pub role: String,
    pub action: RecoveryAction,
    pub outcome: Option<AttemptOutcome>,
    #[serde(default)]
    pub selected_template: Option<String>,
    #[serde(default)]
    pub selected_account_binding: Option<String>,
    #[serde(default)]
    pub selected_account_identity: Option<String>,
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
    #[serde(default)]
    pub wait_candidates: Vec<WaitCandidate>,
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
    /// Exact assignments whose unresolved evidence requires reconciliation.
    #[serde(default)]
    pub reconciliation_assignment_ids: Vec<String>,
    /// Reservation identities associated with those reconciled assignments.
    #[serde(default)]
    pub reconciliation_reservations: Vec<ReconciliationReservation>,
    #[serde(default)]
    pub replacement_reason: Option<String>,
    #[serde(default)]
    pub preserved_candidate_head: Option<String>,
    pub permission_boundary: PermissionBoundary,
    #[serde(default)]
    pub handoff: HandoffEvidence,
    /// Full inspected launch decision when replacement selection used the real
    /// selector. It is absent for reconciliation, malformed, or pure flattened
    /// evaluations.
    #[serde(default)]
    pub launch_decision: Option<crate::select::Decision>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct WaitCandidate {
    pub template: String,
    pub unblock_at: String,
    pub pool_keys: Vec<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, PartialOrd, Ord)]
pub struct PoolCooldown {
    pub pool_keys: BTreeSet<String>,
    pub usable_timing: bool,
    pub wait_until: Option<String>,
    pub wait_instant: Option<PreciseInstant>,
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

fn nonempty_pool_keys(keys: &[String], field: &str) -> Result<(), String> {
    if keys.iter().any(|key| key.trim().is_empty()) {
        return Err(format!("{field}-empty-pool-key"));
    }
    Ok(())
}

fn valid_commitish(value: &str) -> bool {
    (7..=40).contains(&value.len()) && value.chars().all(|c| c.is_ascii_hexdigit())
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
        nonempty_pool_keys(&route.pool_keys, "route.pool_keys")?;
        valid_time(&route.reset_at, "route.reset_at")?;
        valid_time(&route.backoff_until, "route.backoff_until")?;
    }
    for attempt in &input.attempts {
        if attempt.assignment_id.trim().is_empty() {
            return Err("assignment-id-required".into());
        }
        if attempt.template.trim().is_empty() {
            return Err("attempt-template-required".into());
        }
        nonempty_pool_keys(&attempt.pool_keys, "attempt.pool_keys")?;
        valid_time(&attempt.observed_at, "attempt.observed_at")?;
        valid_time(&attempt.reset_at, "attempt.reset_at")?;
        valid_time(&attempt.retry_at, "attempt.retry_at")?;
        if let Some(receipt) = &attempt.reconciliation_receipt {
            valid_time(
                &receipt.prior_observed_at,
                "reconciliation_receipt.prior_observed_at",
            )?;
        }
        match (&attempt.reservation_id, &attempt.reservation_state) {
            (Some(id), Some(_)) if !id.trim().is_empty() => {}
            (None, None) => {}
            _ => return Err("reservation-identity-state-mismatch".into()),
        }
        if let Some(head) = &attempt.candidate_head
            && !valid_commitish(head.trim())
        {
            return Err("candidate-head-not-commitish".into());
        }
        if attempt.partial_work && attempt.worktree_changes != WorktreeChanges::PartialWork {
            return Err("partial-work-evidence-contradiction".into());
        }
    }
    if let Some(pin) = &input.pin {
        if pin.template.as_deref().is_some_and(str::is_empty) {
            return Err("pin-template-required".into());
        }
        if pin
            .authorized_fallbacks
            .iter()
            .any(|fallback| fallback.trim().is_empty())
        {
            return Err("pin-fallback-template-required".into());
        }
    }
    Ok(())
}

fn earliest_instant(values: impl IntoIterator<Item = PreciseInstant>) -> Option<PreciseInstant> {
    values.into_iter().min()
}

fn latest_instant(values: impl IntoIterator<Item = PreciseInstant>) -> Option<PreciseInstant> {
    values.into_iter().max()
}

fn boundary(input: &RecoveryInput, selected: Option<&Route>) -> PermissionBoundary {
    let authority = &input.authority;
    PermissionBoundary {
        account_preserved: authority.allowed_accounts.is_empty()
            || selected.is_some_and(|route| {
                route
                    .account_binding
                    .as_ref()
                    .is_some_and(|actual| authority.allowed_accounts.contains(actual))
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
                pin.template.as_deref() == Some(route.template.as_str())
                    || pin.authorized_fallbacks.contains(&route.template)
            })
        }),
        merge_authorization_changed: false,
        deployment_authorization_changed: false,
    }
}

fn valid_partial_handoff(attempt: &Attempt) -> bool {
    attempt.worktree_changes == WorktreeChanges::PartialWork
        && attempt.writer_settled
        && attempt.external_actions_rechecked
        && attempt
            .candidate_head
            .as_deref()
            .is_some_and(valid_commitish)
        && attempt
            .checkpoint_ref
            .as_deref()
            .is_some_and(|reference| !reference.trim().is_empty())
}

fn valid_partial_handoff_source(attempts: &[Attempt]) -> Option<&Attempt> {
    attempts
        .iter()
        .rev()
        .find(|attempt| valid_partial_handoff(attempt))
}

fn handoff_source(attempts: &[Attempt]) -> Option<&Attempt> {
    valid_partial_handoff_source(attempts)
}

fn handoff_evidence(attempts: &[Attempt]) -> (Option<String>, HandoffEvidence) {
    let handoff_source = handoff_source(attempts);
    (
        handoff_source.and_then(|attempt| attempt.candidate_head.clone()),
        HandoffEvidence {
            previous_assignment_id: attempts.last().map(|attempt| attempt.assignment_id.clone()),
            source_assignment_id: handoff_source.map(|attempt| attempt.assignment_id.clone()),
            checkpoint_ref: handoff_source.and_then(|attempt| {
                attempt
                    .checkpoint_ref
                    .as_deref()
                    .map(str::trim)
                    .filter(|reference| !reference.is_empty())
                    .map(str::to_string)
            }),
            preserved_candidate_head: handoff_source
                .and_then(|attempt| attempt.candidate_head.clone()),
        },
    )
}

fn apply_handoff_history(decision: &mut RecoveryDecision, attempts: &[Attempt]) {
    let (preserved_candidate_head, handoff) = handoff_evidence(attempts);
    decision.preserved_candidate_head = preserved_candidate_head;
    decision.handoff = handoff;
}

fn partial_work_receipt_cleared(
    ordered_input: &[Attempt],
    partial_index: usize,
    ambiguous_receipt_assignments: &BTreeSet<String>,
) -> bool {
    let partial = &ordered_input[partial_index];
    if partial.worktree_changes != WorktreeChanges::PartialWork
        || ambiguous_receipt_assignments.contains(&partial.assignment_id)
    {
        return false;
    }
    ordered_input
        .iter()
        .skip(partial_index + 1)
        .filter(|attempt| attempt.assignment_id == partial.assignment_id)
        .any(|attempt| {
            resolution_verified(attempt, partial)
                && matching_receipt_target_count(ordered_input, attempt) == 1
        })
}

/// Canonical handoff observations with exactly the partial-work rows removed
/// that a unique verified receipt cleared. Ambiguous receipts never clear any
/// partial work for their assignment, so checkpoint evidence remains fail-closed.
fn receipt_aware_handoff_history(
    ordered_input: &[Attempt],
    ambiguous_receipt_assignments: &BTreeSet<String>,
) -> Vec<Attempt> {
    ordered_input
        .iter()
        .enumerate()
        .filter(|(index, attempt)| {
            attempt.worktree_changes != WorktreeChanges::PartialWork
                || !partial_work_receipt_cleared(
                    ordered_input,
                    *index,
                    ambiguous_receipt_assignments,
                )
        })
        .map(|(_, attempt)| attempt.clone())
        .collect()
}

fn receipt_aware_scope(input: &RecoveryInput) -> (Vec<Attempt>, BTreeSet<String>) {
    let ordered_input = chronological_attempts(&input.attempts);
    match fold_attempts(input) {
        Ok(folded) => {
            let history = receipt_aware_handoff_history(
                &ordered_input,
                &folded.ambiguous_receipt_assignments,
            );
            (history, folded.ambiguous_receipt_assignments)
        }
        // Malformed history already requires reconciliation; do not let any
        // receipt erase partial-work evidence while the fold cannot validate it.
        Err(_) => (ordered_input, BTreeSet::new()),
    }
}

fn sort_reconciliation_assignment_ids(decision: &mut RecoveryDecision) {
    decision.reconciliation_assignment_ids.sort();
    decision.reconciliation_assignment_ids.dedup();
}

/// Apply the single receipt-aware handoff derivation shared by every
/// reconciliation path. Validly cleared partial work is excluded; ambiguous or
/// failed erasure keeps its canonical partial-work observations eligible.
fn apply_sticky_reconciliation_scope(input: &RecoveryInput, decision: &mut RecoveryDecision) {
    let (handoff_history, ambiguous_receipt_assignments) = receipt_aware_scope(input);
    for assignment_id in &ambiguous_receipt_assignments {
        mark_reconciliation(decision, assignment_id);
    }
    sort_reconciliation_assignment_ids(decision);
    apply_handoff_history(decision, &handoff_history);
}

fn base_decision(
    input: &RecoveryInput,
    attempts: &[Attempt],
    action: RecoveryAction,
) -> RecoveryDecision {
    base_decision_with_handoff(input, attempts, action, attempts)
}

fn base_decision_with_handoff(
    input: &RecoveryInput,
    attempts: &[Attempt],
    action: RecoveryAction,
    handoff_attempts: &[Attempt],
) -> RecoveryDecision {
    let latest = attempts.last();
    let (preserved_candidate_head, handoff) = handoff_evidence(handoff_attempts);
    RecoveryDecision {
        schema: OUTPUT_SCHEMA.into(),
        role: input.role.clone(),
        action,
        outcome: latest.map(|attempt| attempt.outcome),
        selected_template: None,
        selected_account_binding: None,
        selected_account_identity: None,
        selected_permission_profile: None,
        selected_context: None,
        selected_spend_route: None,
        selected_pool_keys: Vec::new(),
        wait_until: None,
        wait_candidates: Vec::new(),
        blockers: Vec::new(),
        excluded_routes: Vec::new(),
        attempts_used: attempts.len() as u32,
        max_attempts: input.max_attempts,
        reservation_action: ReservationAction::None,
        reservation_id: latest.and_then(|attempt| attempt.reservation_id.clone()),
        checkpoint_required: false,
        writer_reconciliation_required: false,
        external_action_recheck_required: false,
        reconciliation_assignment_ids: Vec::new(),
        reconciliation_reservations: Vec::new(),
        replacement_reason: None,
        preserved_candidate_head,
        permission_boundary: boundary(input, None),
        handoff,
        launch_decision: None,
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

fn valid_reconciliation_disposition(receipt: &ReconciliationReceipt) -> bool {
    matches!(
        receipt.disposition.as_str(),
        "verified" | "verified-resolved" | "resolved" | "reconciled"
    )
}

fn exact_receipt_target_fields_present(receipt: &ReconciliationReceipt) -> bool {
    receipt.prior_outcome.is_some()
        && receipt
            .prior_observed_at
            .as_deref()
            .and_then(parse_time_precise)
            .is_some()
}

fn validate_receipt_structure(attempt: &Attempt) -> Result<(), String> {
    if let Some(receipt) = &attempt.reconciliation_receipt
        && (receipt.assignment_id != attempt.assignment_id
            || !valid_reconciliation_disposition(receipt)
            || !exact_receipt_target_fields_present(receipt))
    {
        return Err("attempt-observation-contradicts-unresolved-history".into());
    }
    Ok(())
}

fn resolution_verified(attempt: &Attempt, previous: &Attempt) -> bool {
    attempt
        .reconciliation_receipt
        .as_ref()
        .is_some_and(|receipt| {
            if receipt.assignment_id != attempt.assignment_id
                || !valid_reconciliation_disposition(receipt)
            {
                return false;
            }
            // The receipt must bind exactly to the state it resolves through
            // typed first-class fields. Unknown extension keys remain opaque
            // even when their names look receipt-like.
            receipt.prior_outcome == Some(previous.outcome)
                && match (
                    previous.observed_at.as_deref().and_then(parse_time_precise),
                    receipt
                        .prior_observed_at
                        .as_deref()
                        .and_then(parse_time_precise),
                ) {
                    (Some(previous_time), Some(receipt_time)) => previous_time == receipt_time,
                    _ => false,
                }
        })
}

/// Count the materially distinct observations in the complete canonical
/// history that a receipt could target for unresolved-history reconciliation
/// or partial-work erasure. This deliberately ignores fold progress: a receipt
/// whose key matches multiple distinct observations is ambiguous even when
/// canonical content ordering has not yet presented all of those observations
/// to the fold.
fn matching_receipt_target_count(ordered_input: &[Attempt], attempt: &Attempt) -> usize {
    let Some(receipt) = &attempt.reconciliation_receipt else {
        return 0;
    };
    if receipt.assignment_id != attempt.assignment_id
        || !matches!(
            receipt.disposition.as_str(),
            "verified" | "verified-resolved" | "resolved" | "reconciled"
        )
    {
        return 0;
    }
    let Some(prior_outcome) = receipt.prior_outcome else {
        return 0;
    };
    let Some(prior_time) = receipt
        .prior_observed_at
        .as_deref()
        .and_then(parse_time_precise)
    else {
        return 0;
    };
    let mut distinct: Vec<&Attempt> = Vec::new();
    for candidate in ordered_input {
        if candidate.assignment_id != attempt.assignment_id
            || candidate.outcome != prior_outcome
            || !(open_reconciliation_evidence(candidate)
                || candidate.worktree_changes == WorktreeChanges::PartialWork)
            || candidate
                .observed_at
                .as_deref()
                .and_then(parse_time_precise)
                != Some(prior_time)
        {
            continue;
        }
        if !distinct
            .iter()
            .any(|existing| attempt_material_eq(existing, candidate))
        {
            distinct.push(candidate);
        }
    }
    distinct.len()
}

fn launch_receipt_material_eq(left: &LaunchReceipt, right: &LaunchReceipt) -> bool {
    left.started == right.started
        && left.first_message_sent == right.first_message_sent
        && left.native_address == right.native_address
}

fn time_material_eq(left: Option<&str>, right: Option<&str>) -> bool {
    left.and_then(parse_time_precise) == right.and_then(parse_time_precise)
}

fn launch_receipt_has_typed_evidence(receipt: &LaunchReceipt) -> bool {
    receipt.started.is_some()
        || receipt.first_message_sent.is_some()
        || receipt.native_address.is_some()
}

fn effective_launch_receipt(attempt: &Attempt) -> Option<&LaunchReceipt> {
    attempt
        .launch_receipt
        .as_ref()
        .filter(|receipt| launch_receipt_has_typed_evidence(receipt))
}

fn reconciliation_material_eq(left: &ReconciliationReceipt, right: &ReconciliationReceipt) -> bool {
    left.assignment_id == right.assignment_id
        && left.disposition == right.disposition
        && left.prior_outcome == right.prior_outcome
        && time_material_eq(
            left.prior_observed_at.as_deref(),
            right.prior_observed_at.as_deref(),
        )
}

/// Material equality for duplicate observations. Unknown extension data is
/// opaque: it can neither create nor erase a semantic difference.
fn attempt_material_eq(left: &Attempt, right: &Attempt) -> bool {
    left.assignment_id == right.assignment_id
        && left.template == right.template
        && left.launch_kind == right.launch_kind
        && left.outcome == right.outcome
        && left.evidence_source == right.evidence_source
        && match (
            effective_launch_receipt(left),
            effective_launch_receipt(right),
        ) {
            (Some(left), Some(right)) => launch_receipt_material_eq(left, right),
            (None, None) => true,
            _ => false,
        }
        && match (&left.reconciliation_receipt, &right.reconciliation_receipt) {
            (Some(left), Some(right)) => reconciliation_material_eq(left, right),
            (None, None) => true,
            _ => false,
        }
        && time_material_eq(left.observed_at.as_deref(), right.observed_at.as_deref())
        && left.pool_keys == right.pool_keys
        && time_material_eq(left.reset_at.as_deref(), right.reset_at.as_deref())
        && time_material_eq(left.retry_at.as_deref(), right.retry_at.as_deref())
        && left.reservation_id == right.reservation_id
        && left.reservation_state == right.reservation_state
        && left.unused_reservation_confirmed == right.unused_reservation_confirmed
        && left.writer_settled == right.writer_settled
        && left.partial_work == right.partial_work
        && left.worktree_changes == right.worktree_changes
        && left.checkpoint_saved == right.checkpoint_saved
        && left.checkpoint_ref == right.checkpoint_ref
        && left.candidate_head == right.candidate_head
        && left.external_actions_rechecked == right.external_actions_rechecked
}

fn classification_contradicts_evidence(attempt: &Attempt) -> bool {
    let receipt = effective_launch_receipt(attempt);
    let started = evidence_bool(receipt, true);
    let first_message = evidence_bool(receipt, false);
    if started == EvidenceBool::False && first_message == EvidenceBool::True {
        return true;
    }
    match attempt.outcome {
        AttemptOutcome::ConfirmedNativeQuotaRefusal => {
            attempt.evidence_source != EvidenceSource::NativeProviderRefusal
                || receipt.is_none()
                || started != EvidenceBool::True
                || first_message != EvidenceBool::True
        }
        AttemptOutcome::SettledWorkerFailure => {
            attempt.evidence_source != EvidenceSource::NativeWorkerFailure
                || receipt.is_none()
                || started != EvidenceBool::True
                || first_message != EvidenceBool::True
        }
        AttemptOutcome::DefinitivePreLaunchFailure => {
            attempt.evidence_source != EvidenceSource::NativeLaunchError
                || started != EvidenceBool::False
                || first_message != EvidenceBool::False
                || worktree_state(attempt) != WorktreeChanges::ConfirmedNone
        }
        _ => false,
    }
}

fn delivery_proven(attempt: &Attempt) -> bool {
    let receipt = effective_launch_receipt(attempt);
    evidence_bool(receipt, true) == EvidenceBool::True
        && evidence_bool(receipt, false) == EvidenceBool::True
}

fn reservation_unresolved(attempt: &Attempt) -> bool {
    if matches!(
        attempt.reservation_state,
        Some(ReservationState::Active | ReservationState::Uncertain)
    ) {
        return true;
    }
    if matches!(attempt.reservation_state, Some(ReservationState::Reserved)) {
        if attempt.outcome == AttemptOutcome::DefinitivePreLaunchFailure {
            return !attempt.unused_reservation_confirmed;
        }
        return true;
    }
    false
}

fn potentially_live_or_undelivered(attempt: &Attempt) -> bool {
    if attempt.outcome == AttemptOutcome::DefinitivePreLaunchFailure {
        return false;
    }
    let receipt = effective_launch_receipt(attempt);
    let started = evidence_bool(receipt, true);
    let first_message = evidence_bool(receipt, false);
    match (started, first_message) {
        (EvidenceBool::False, EvidenceBool::False) | (EvidenceBool::True, EvidenceBool::True) => {
            !attempt.writer_settled || !attempt.external_actions_rechecked
        }
        _ => true,
    }
}

fn partial_work_unresolved(attempt: &Attempt) -> bool {
    if attempt.worktree_changes != WorktreeChanges::PartialWork {
        return false;
    }
    !attempt.writer_settled
        || attempt
            .candidate_head
            .as_deref()
            .is_none_or(|head| !valid_commitish(head))
        || attempt
            .checkpoint_ref
            .as_deref()
            .is_none_or(|reference| reference.trim().is_empty())
        || !attempt.external_actions_rechecked
}

fn unresolved_evidence(attempt: &Attempt) -> bool {
    if classification_contradicts_evidence(attempt) {
        return true;
    }
    if attempt.outcome == AttemptOutcome::AmbiguousLaunch || reservation_unresolved(attempt) {
        return true;
    }
    if attempt.worktree_changes == WorktreeChanges::Unknown {
        return true;
    }
    if partial_work_unresolved(attempt) {
        return true;
    }
    if potentially_live_or_undelivered(attempt) {
        return true;
    }
    if matches!(
        attempt.outcome,
        AttemptOutcome::ConfirmedNativeQuotaRefusal | AttemptOutcome::SettledWorkerFailure
    ) {
        return !delivery_proven(attempt);
    }
    false
}

/// Evidence that remains open until an exact reconciliation receipt resolves
/// it. Unresolved launch, writer, worktree, external-action, partial-work, or
/// reservation evidence stays open regardless of the outcome label attached to
/// the observation.
fn open_reconciliation_evidence(attempt: &Attempt) -> bool {
    unresolved_evidence(attempt)
}

fn distinct_assignment_unresolved(attempt: &Attempt) -> bool {
    if classification_contradicts_evidence(attempt) {
        return true;
    }
    // An earlier assignment cannot leave even a confirmed-unused reservation
    // live. Release authorization belongs only to the latest settled boundary;
    // older records must be reconciled or explicitly released first.
    if matches!(
        attempt.reservation_state,
        Some(ReservationState::Active | ReservationState::Uncertain | ReservationState::Reserved)
    ) {
        return true;
    }
    if attempt.outcome == AttemptOutcome::AmbiguousLaunch || reservation_unresolved(attempt) {
        return true;
    }
    attempt.worktree_changes == WorktreeChanges::Unknown
        || potentially_live_or_undelivered(attempt)
        || (matches!(
            attempt.outcome,
            AttemptOutcome::ConfirmedNativeQuotaRefusal | AttemptOutcome::SettledWorkerFailure
        ) && !delivery_proven(attempt))
}

fn mark_reconciliation(decision: &mut RecoveryDecision, assignment_id: &str) {
    if !decision
        .reconciliation_assignment_ids
        .iter()
        .any(|id| id == assignment_id)
    {
        decision
            .reconciliation_assignment_ids
            .push(assignment_id.to_string());
    }
}

/// Populate typed reservation associations for reconciliation output. The
/// legacy scalar is emitted only when exactly one assignment is reconciled and
/// that same assignment carries the reservation.
fn finalize_reconciliation(decision: &mut RecoveryDecision, attempts: &[Attempt]) {
    let mut by_assignment: BTreeMap<&str, &str> = BTreeMap::new();
    for attempt in attempts {
        if let Some(reservation_id) = &attempt.reservation_id {
            by_assignment
                .entry(attempt.assignment_id.as_str())
                .or_insert(reservation_id.as_str());
        }
    }
    decision.reconciliation_reservations = decision
        .reconciliation_assignment_ids
        .iter()
        .filter_map(|assignment_id| {
            by_assignment
                .get(assignment_id.as_str())
                .map(|reservation_id| ReconciliationReservation {
                    assignment_id: assignment_id.clone(),
                    reservation_id: (*reservation_id).to_string(),
                })
        })
        .collect();
    decision.reservation_id = if decision.reconciliation_assignment_ids.len() == 1 {
        let assignment_id = &decision.reconciliation_assignment_ids[0];
        by_assignment
            .get(assignment_id.as_str())
            .map(|reservation_id| (*reservation_id).to_string())
    } else {
        None
    };
}

fn attempt_time(attempt: &Attempt) -> Option<PreciseInstant> {
    attempt.observed_at.as_deref().and_then(parse_time_precise)
}

fn observation_time_key(attempt: &Attempt) -> PreciseInstant {
    attempt_time(attempt).unwrap_or((i64::MIN, false, 0))
}

#[derive(Serialize)]
struct LaunchReceiptKey<'a> {
    started: Option<EvidenceBool>,
    first_message_sent: Option<EvidenceBool>,
    native_address: Option<&'a str>,
}

#[derive(Serialize)]
struct ReconciliationReceiptKey<'a> {
    assignment_id: &'a str,
    disposition: &'a str,
    prior_outcome: Option<AttemptOutcome>,
    prior_observed_at: Option<PreciseInstant>,
}

#[derive(Serialize)]
struct AttemptKey<'a> {
    assignment_id: &'a str,
    template: &'a str,
    launch_kind: Option<LaunchKind>,
    outcome: &'a AttemptOutcome,
    evidence_source: &'a EvidenceSource,
    launch_receipt: Option<LaunchReceiptKey<'a>>,
    reconciliation_receipt: Option<ReconciliationReceiptKey<'a>>,
    observed_at: Option<PreciseInstant>,
    pool_keys: &'a [String],
    reset_at: Option<PreciseInstant>,
    retry_at: Option<PreciseInstant>,
    reservation_id: Option<&'a str>,
    reservation_state: Option<&'a ReservationState>,
    unused_reservation_confirmed: bool,
    writer_settled: bool,
    partial_work: bool,
    worktree_changes: WorktreeChanges,
    checkpoint_saved: bool,
    checkpoint_ref: Option<&'a str>,
    candidate_head: Option<&'a str>,
    external_actions_rechecked: bool,
}

fn attempt_content_key(attempt: &Attempt) -> String {
    let key = AttemptKey {
        assignment_id: &attempt.assignment_id,
        template: &attempt.template,
        launch_kind: attempt.launch_kind,
        outcome: &attempt.outcome,
        evidence_source: &attempt.evidence_source,
        launch_receipt: effective_launch_receipt(attempt).map(|receipt| LaunchReceiptKey {
            started: receipt.started,
            first_message_sent: receipt.first_message_sent,
            native_address: receipt.native_address.as_deref(),
        }),
        reconciliation_receipt: attempt.reconciliation_receipt.as_ref().map(|receipt| {
            ReconciliationReceiptKey {
                assignment_id: &receipt.assignment_id,
                disposition: &receipt.disposition,
                prior_outcome: receipt.prior_outcome,
                prior_observed_at: receipt
                    .prior_observed_at
                    .as_deref()
                    .and_then(parse_time_precise),
            }
        }),
        observed_at: attempt.observed_at.as_deref().and_then(parse_time_precise),
        pool_keys: attempt.pool_keys.as_slice(),
        reset_at: attempt.reset_at.as_deref().and_then(parse_time_precise),
        retry_at: attempt.retry_at.as_deref().and_then(parse_time_precise),
        reservation_id: attempt.reservation_id.as_deref(),
        reservation_state: attempt.reservation_state.as_ref(),
        unused_reservation_confirmed: attempt.unused_reservation_confirmed,
        writer_settled: attempt.writer_settled,
        partial_work: attempt.partial_work,
        worktree_changes: attempt.worktree_changes,
        checkpoint_saved: attempt.checkpoint_saved,
        checkpoint_ref: attempt.checkpoint_ref.as_deref(),
        candidate_head: attempt.candidate_head.as_deref(),
        external_actions_rechecked: attempt.external_actions_rechecked,
    };
    serde_json::to_string(&key).expect("typed attempt key serializes deterministically")
}

fn compare_attempts_chronologically(left: &Attempt, right: &Attempt) -> Ordering {
    observation_time_key(left)
        .cmp(&observation_time_key(right))
        .then_with(|| attempt_content_key(left).cmp(&attempt_content_key(right)))
}

fn chronological_attempts(attempts: &[Attempt]) -> Vec<Attempt> {
    let mut ordered: Vec<&Attempt> = attempts.iter().collect();
    ordered.sort_by(|left, right| compare_attempts_chronologically(left, right));
    ordered.into_iter().cloned().collect()
}

pub fn attempt_launch_kind(attempt: &Attempt) -> LaunchKind {
    attempt.launch_kind.unwrap_or({
        if attempt.template == "argv" {
            LaunchKind::ArgvOnly
        } else {
            LaunchKind::Named
        }
    })
}

fn validate_assignment_identity(input: &RecoveryInput) -> Result<(), String> {
    let mut identities: BTreeMap<&str, (&str, LaunchKind, Option<&str>)> = BTreeMap::new();
    for attempt in &input.attempts {
        let identity = (
            attempt.template.as_str(),
            attempt_launch_kind(attempt),
            attempt.reservation_id.as_deref(),
        );
        if let Some(previous) = identities.get(attempt.assignment_id.as_str()) {
            if previous.0 != identity.0 {
                return Err("attempt-template-identity-changed".into());
            }
            if previous.1 != identity.1 {
                return Err("attempt-launch-kind-identity-changed".into());
            }
            if previous.2 != identity.2 {
                return Err("attempt-reservation-identity-changed".into());
            }
        } else {
            identities.insert(attempt.assignment_id.as_str(), identity);
        }
    }
    Ok(())
}

struct FoldedAttempts {
    attempts: Vec<Attempt>,
    open_unresolved: Vec<Attempt>,
    ambiguous_receipt_assignments: BTreeSet<String>,
}

fn fold_attempts(input: &RecoveryInput) -> Result<FoldedAttempts, String> {
    let ordered_input = chronological_attempts(&input.attempts);
    let mut order: Vec<String> = Vec::new();
    let mut folded: BTreeMap<String, Attempt> = BTreeMap::new();
    let mut open_unresolved: Vec<Attempt> = Vec::new();
    let mut ambiguous_receipt_assignments: BTreeSet<String> = BTreeSet::new();
    let mut processed_receipts: Vec<ReconciliationReceipt> = Vec::new();
    for (attempt_index, attempt) in ordered_input.iter().enumerate() {
        if let Some(previous) = folded.get(&attempt.assignment_id) {
            if previous.template != attempt.template {
                return Err("attempt-template-identity-changed".into());
            }
            if attempt_launch_kind(previous) != attempt_launch_kind(attempt) {
                return Err("attempt-launch-kind-identity-changed".into());
            }
            if previous.reservation_id != attempt.reservation_id {
                return Err("attempt-reservation-identity-changed".into());
            }
            let regression = match (attempt_time(previous), attempt_time(attempt)) {
                (Some(previous_time), Some(current_time)) => current_time < previous_time,
                _ => false,
            };
            if regression && (unresolved_evidence(previous) || unresolved_evidence(attempt)) {
                return Err("attempt-observation-regresses-unresolved-history".into());
            }
        }
        // A receipt is scoped to the exact prior observation it names. It
        // must not erase a materially different intervening unresolved
        // observation for the same assignment, even when that intervening
        // row is the immediately preceding folded row.
        if let Some(receipt) = &attempt.reconciliation_receipt {
            validate_receipt_structure(attempt)?;
            let already_processed = processed_receipts
                .iter()
                .any(|processed| reconciliation_material_eq(processed, receipt));
            let target_count = matching_receipt_target_count(&ordered_input, attempt);
            if target_count > 1 {
                ambiguous_receipt_assignments.insert(attempt.assignment_id.clone());
            }
            if !already_processed {
                let matches: Vec<usize> = open_unresolved
                    .iter()
                    .enumerate()
                    .filter(|(_, open)| {
                        open.assignment_id == attempt.assignment_id
                            && resolution_verified(attempt, open)
                    })
                    .map(|(index, _)| index)
                    .collect();
                if target_count == 1 && matches.len() == 1 {
                    for index in matches.into_iter().rev() {
                        open_unresolved.remove(index);
                    }
                    processed_receipts.push(receipt.clone());
                } else if target_count <= 1 && matches.is_empty() {
                    let ever_matched = ordered_input[..attempt_index].iter().any(|previous| {
                        previous.assignment_id == attempt.assignment_id
                            && resolution_verified(attempt, previous)
                    });
                    let still_open = open_unresolved
                        .iter()
                        .any(|open| open.assignment_id == attempt.assignment_id);
                    if target_count == 0 && !still_open && !ever_matched {
                        return Err("attempt-observation-contradicts-unresolved-history".into());
                    }
                }
                // More than one materially distinct matching observation in
                // the complete history makes the receipt target ambiguous.
                // Leave every matching observation open so the semantic gate
                // fails closed for reconciliation.
            }
            // A replay of an already-processed receipt is a strict no-op.
        }
        if let Some(previous) = folded.get(&attempt.assignment_id)
            && !attempt_material_eq(attempt, previous)
            && unresolved_evidence(previous)
            && !resolution_verified(attempt, previous)
        {
            if open_reconciliation_evidence(attempt)
                && !open_unresolved
                    .iter()
                    .any(|open| attempt_material_eq(open, attempt))
            {
                open_unresolved.push(attempt.clone());
            }
            continue;
        }
        if open_reconciliation_evidence(attempt)
            && !open_unresolved
                .iter()
                .any(|open| attempt_material_eq(open, attempt))
        {
            open_unresolved.push(attempt.clone());
        }
        if !folded.contains_key(&attempt.assignment_id) {
            order.push(attempt.assignment_id.clone());
        }
        let replace = match (
            folded.get(&attempt.assignment_id).and_then(attempt_time),
            attempt_time(attempt),
        ) {
            (Some(previous_time), Some(current_time)) => current_time >= previous_time,
            (Some(_), None) => false,
            (None, _) => true,
        };
        if replace {
            folded.insert(attempt.assignment_id.clone(), attempt.clone());
        }
    }
    let mut attempts: Vec<Attempt> = order
        .into_iter()
        .filter_map(|id| folded.get(&id).cloned())
        .collect();
    attempts.sort_by(compare_attempts_chronologically);
    Ok(FoldedAttempts {
        attempts,
        open_unresolved,
        ambiguous_receipt_assignments,
    })
}

fn worktree_state(attempt: &Attempt) -> WorktreeChanges {
    attempt.worktree_changes
}

fn evidence_bool(receipt: Option<&LaunchReceipt>, started: bool) -> EvidenceBool {
    receipt
        .map(|receipt| {
            if started {
                receipt.started
            } else {
                receipt.first_message_sent
            }
            .unwrap_or(EvidenceBool::Unknown)
        })
        .unwrap_or(EvidenceBool::Unknown)
}

fn classification_error(input: &RecoveryInput, attempts: &[Attempt]) -> Option<RecoveryDecision> {
    let contradictory = |reason: &str, assignment_id: &str| {
        let mut decision = base_decision(input, attempts, RecoveryAction::ReconcileRequired);
        decision.blockers.push(reason.into());
        decision.writer_reconciliation_required = true;
        decision.reservation_action = ReservationAction::ReconcileRequired;
        mark_reconciliation(&mut decision, assignment_id);
        decision
    };
    for attempt in attempts {
        let receipt = effective_launch_receipt(attempt);
        let started = evidence_bool(receipt, true);
        let first_message = evidence_bool(receipt, false);
        if started == EvidenceBool::False && first_message == EvidenceBool::True {
            return Some(contradictory(
                "first-message-sent-contradicts-unstarted-launch",
                &attempt.assignment_id,
            ));
        }
        match attempt.outcome {
            AttemptOutcome::ConfirmedNativeQuotaRefusal => {
                if attempt.evidence_source != EvidenceSource::NativeProviderRefusal {
                    return Some(contradictory(
                        "quota-classification-requires-native-provider-refusal",
                        &attempt.assignment_id,
                    ));
                }
                if receipt.is_none() {
                    return Some(contradictory(
                        "native-launch-delivery-state-unresolved",
                        &attempt.assignment_id,
                    ));
                }
                if started != EvidenceBool::True || first_message != EvidenceBool::True {
                    return Some(contradictory(
                        "dispatch-delivery-not-proven-for-quota-outcome",
                        &attempt.assignment_id,
                    ));
                }
            }
            AttemptOutcome::SettledWorkerFailure => {
                if attempt.evidence_source != EvidenceSource::NativeWorkerFailure {
                    return Some(contradictory(
                        "settled-worker-classification-requires-native-evidence",
                        &attempt.assignment_id,
                    ));
                }
                if receipt.is_none() {
                    return Some(contradictory(
                        "native-launch-delivery-state-unresolved",
                        &attempt.assignment_id,
                    ));
                }
                if started != EvidenceBool::True || first_message != EvidenceBool::True {
                    return Some(contradictory(
                        "dispatch-delivery-not-proven-for-settled-outcome",
                        &attempt.assignment_id,
                    ));
                }
            }
            AttemptOutcome::DefinitivePreLaunchFailure => {
                let state = worktree_state(attempt);
                if attempt.evidence_source != EvidenceSource::NativeLaunchError
                    || started != EvidenceBool::False
                    || first_message != EvidenceBool::False
                    || state != WorktreeChanges::ConfirmedNone
                {
                    return Some(contradictory(
                        "pre-launch-classification-contradicts-native-evidence",
                        &attempt.assignment_id,
                    ));
                }
            }
            _ => {}
        }
    }
    None
}

fn reservation_terminal(state: &ReservationState) -> bool {
    matches!(
        state,
        ReservationState::Released | ReservationState::Settled | ReservationState::Failed
    )
}

fn reservation_gate(input: &RecoveryInput, attempts: &[Attempt]) -> Option<RecoveryDecision> {
    let latest = attempts.last()?;
    let mut decision = base_decision(input, attempts, RecoveryAction::Blocked);
    if latest.outcome == AttemptOutcome::DefinitivePreLaunchFailure {
        if latest.unused_reservation_confirmed {
            match latest.reservation_state {
                Some(ReservationState::Reserved) => {
                    decision.reservation_action = ReservationAction::ReleaseAllowed;
                }
                Some(
                    ReservationState::Released
                    | ReservationState::Settled
                    | ReservationState::Failed,
                ) => {
                    decision.reservation_action = ReservationAction::None;
                }
                Some(ReservationState::Active | ReservationState::Uncertain) => {
                    decision.action = RecoveryAction::ReconcileRequired;
                    decision.reservation_action = ReservationAction::ReconcileRequired;
                    decision
                        .blockers
                        .push("reservation-active-or-uncertain-requires-reconciliation".into());
                    mark_reconciliation(&mut decision, &latest.assignment_id);
                    return Some(decision);
                }
                None => {}
            }
        } else if latest
            .reservation_state
            .as_ref()
            .is_some_and(|state| !reservation_terminal(state))
        {
            decision.action = RecoveryAction::ReconcileRequired;
            decision.reservation_action = ReservationAction::ReconcileRequired;
            decision
                .blockers
                .push("pre-launch-reservation-use-unconfirmed".into());
            mark_reconciliation(&mut decision, &latest.assignment_id);
            return Some(decision);
        }
    } else if latest
        .reservation_state
        .as_ref()
        .is_some_and(|state| !reservation_terminal(state))
    {
        decision.action = RecoveryAction::ReconcileRequired;
        decision.reservation_action = ReservationAction::ReconcileRequired;
        decision
            .blockers
            .push("reservation-not-reconciled-released".into());
        mark_reconciliation(&mut decision, &latest.assignment_id);
        return Some(decision);
    }
    if decision.reservation_action == ReservationAction::ReleaseAllowed {
        Some(decision)
    } else {
        None
    }
}

/// Evaluate semantic gates that do not require route inventory. `None` means a
/// replacement may be selected; `Some` is the final blocker/reconciliation
/// decision, except that a release-allowed marker may still accompany a later
/// retry-budget blocker.
fn preflight_inner(
    input: &RecoveryInput,
) -> Result<(Vec<Attempt>, Option<RecoveryDecision>), String> {
    validate_assignment_identity(input)?;
    if input.attempts.is_empty() {
        let attempts = Vec::new();
        let mut decision = base_decision(input, &attempts, RecoveryAction::Blocked);
        decision.blockers.push("no-attempt-outcome".into());
        return Ok((attempts, Some(decision)));
    }
    // Receipt validation is structural input validation and must precede every
    // semantic gate, including the partial-work erasure gate below.
    let FoldedAttempts {
        attempts,
        open_unresolved,
        ambiguous_receipt_assignments,
    } = fold_attempts(input)?;
    // A partial-work fact cannot be erased by a later clean-worktree claim for
    // the same assignment unless the exact prior state was reconciled.
    let ordered_input = chronological_attempts(&input.attempts);
    let mut partial_by_assignment: BTreeMap<&str, &Attempt> = BTreeMap::new();
    for attempt in &ordered_input {
        if let Some(previous) =
            partial_by_assignment.insert(attempt.assignment_id.as_str(), attempt)
            && previous.worktree_changes == WorktreeChanges::PartialWork
            && attempt.worktree_changes != WorktreeChanges::PartialWork
            && !(resolution_verified(attempt, previous)
                && matching_receipt_target_count(&ordered_input, attempt) == 1)
        {
            let canonical: Vec<Attempt> = ordered_input
                .iter()
                .map(|attempt| (*attempt).clone())
                .collect();
            let handoff_history =
                receipt_aware_handoff_history(&canonical, &ambiguous_receipt_assignments);
            let mut decision = base_decision_with_handoff(
                input,
                &canonical,
                RecoveryAction::ReconcileRequired,
                &handoff_history,
            );
            decision
                .blockers
                .push("partial-work-erased-without-reconciliation".into());
            decision.writer_reconciliation_required = true;
            decision.reservation_action = ReservationAction::ReconcileRequired;
            mark_reconciliation(&mut decision, &previous.assignment_id);
            return Ok((canonical, Some(decision)));
        }
    }

    // No possibly-live or unresolved earlier assignment may be hidden by a
    // later row. The decision names the actual assignments needing inspection,
    // not merely the latest assignment in first-seen order.
    let unresolved: Vec<&Attempt> = attempts
        .iter()
        .take(attempts.len().saturating_sub(1))
        .filter(|attempt| distinct_assignment_unresolved(attempt))
        .collect();
    if !unresolved.is_empty() {
        let mut decision = base_decision(input, &attempts, RecoveryAction::ReconcileRequired);
        decision
            .blockers
            .push("unresolved-launch-or-admission-record-requires-reconciliation".into());
        decision.writer_reconciliation_required = true;
        decision.reservation_action = ReservationAction::ReconcileRequired;
        for attempt in unresolved {
            if let Some(reservation_id) = &attempt.reservation_id {
                decision.reservation_id = Some(reservation_id.clone());
            }
            mark_reconciliation(&mut decision, &attempt.assignment_id);
        }
        return Ok((attempts, Some(decision)));
    }

    if let Some(decision) = classification_error(input, &attempts) {
        return Ok((attempts, Some(decision)));
    }

    for attempt in &attempts {
        let post_launch = attempt.outcome != AttemptOutcome::DefinitivePreLaunchFailure
            && !matches!(
                attempt.outcome,
                AttemptOutcome::UnavailableMeter | AttemptOutcome::AuthOrTrustProblem
            );
        if post_launch {
            if !attempt.writer_settled {
                let mut decision =
                    base_decision(input, &attempts, RecoveryAction::ReconcileRequired);
                decision
                    .blockers
                    .push("post-launch-writer-state-unreconciled".into());
                mark_reconciliation(&mut decision, &attempt.assignment_id);
                decision.writer_reconciliation_required = true;
                decision.reservation_action = ReservationAction::ReconcileRequired;
                return Ok((attempts, Some(decision)));
            }
            if !attempt.external_actions_rechecked {
                let mut decision =
                    base_decision(input, &attempts, RecoveryAction::ReconcileRequired);
                decision
                    .blockers
                    .push("externally-visible-actions-unrechecked".into());
                mark_reconciliation(&mut decision, &attempt.assignment_id);
                decision.external_action_recheck_required = true;
                decision.reservation_action = ReservationAction::ReconcileRequired;
                return Ok((attempts, Some(decision)));
            }
            if matches!(attempt.reservation_state, Some(ReservationState::Reserved)) {
                let mut decision =
                    base_decision(input, &attempts, RecoveryAction::ReconcileRequired);
                decision
                    .blockers
                    .push("reservation-not-reconciled-released".into());
                mark_reconciliation(&mut decision, &attempt.assignment_id);
                decision.reservation_action = ReservationAction::ReconcileRequired;
                return Ok((attempts, Some(decision)));
            }
        }
    }

    let latest = attempts.last().expect("nonempty attempts");
    let state = worktree_state(latest);
    let post_launch = latest.outcome != AttemptOutcome::DefinitivePreLaunchFailure;
    if state == WorktreeChanges::Unknown {
        let mut decision = base_decision(input, &attempts, RecoveryAction::ReconcileRequired);
        decision.blockers.push("worktree-state-uninspected".into());
        mark_reconciliation(&mut decision, &latest.assignment_id);
        decision.writer_reconciliation_required = true;
        return Ok((attempts, Some(decision)));
    }
    if state == WorktreeChanges::PartialWork {
        let missing = if !latest.writer_settled {
            Some("previous-writer-not-proven-settled")
        } else if latest
            .candidate_head
            .as_deref()
            .is_none_or(|head| !valid_commitish(head))
        {
            Some("partial-work-candidate-head-required")
        } else if latest
            .checkpoint_ref
            .as_deref()
            .is_none_or(|reference| reference.trim().is_empty())
        {
            Some("partial-work-checkpoint-ref-required")
        } else if !latest.external_actions_rechecked {
            Some("externally-visible-actions-unrechecked")
        } else {
            None
        };
        if let Some(reason) = missing {
            let mut decision = base_decision(input, &attempts, RecoveryAction::ReconcileRequired);
            decision.blockers.push(reason.into());
            mark_reconciliation(&mut decision, &latest.assignment_id);
            decision.checkpoint_required = reason == "partial-work-checkpoint-ref-required";
            decision.writer_reconciliation_required =
                reason == "previous-writer-not-proven-settled";
            decision.external_action_recheck_required =
                reason == "externally-visible-actions-unrechecked";
            decision.reservation_action = ReservationAction::ReconcileRequired;
            return Ok((attempts, Some(decision)));
        }
    } else if post_launch {
        if !latest.writer_settled {
            let mut decision = base_decision(input, &attempts, RecoveryAction::ReconcileRequired);
            decision
                .blockers
                .push("post-launch-writer-state-unreconciled".into());
            mark_reconciliation(&mut decision, &latest.assignment_id);
            decision.writer_reconciliation_required = true;
            decision.reservation_action = ReservationAction::ReconcileRequired;
            return Ok((attempts, Some(decision)));
        }
        if !latest.external_actions_rechecked {
            let mut decision = base_decision(input, &attempts, RecoveryAction::ReconcileRequired);
            decision
                .blockers
                .push("externally-visible-actions-unrechecked".into());
            mark_reconciliation(&mut decision, &latest.assignment_id);
            decision.external_action_recheck_required = true;
            return Ok((attempts, Some(decision)));
        }
    }

    for attempt in &attempts {
        if attempt.worktree_changes != WorktreeChanges::PartialWork {
            continue;
        }
        let missing = if !attempt.writer_settled {
            Some("previous-writer-not-proven-settled")
        } else if attempt
            .candidate_head
            .as_deref()
            .is_none_or(|head| !valid_commitish(head))
        {
            Some("partial-work-candidate-head-required")
        } else if attempt
            .checkpoint_ref
            .as_deref()
            .is_none_or(|reference| reference.trim().is_empty())
        {
            Some("partial-work-checkpoint-ref-required")
        } else if !attempt.external_actions_rechecked {
            Some("externally-visible-actions-unrechecked")
        } else {
            None
        };
        if let Some(reason) = missing {
            let mut decision = base_decision(input, &attempts, RecoveryAction::ReconcileRequired);
            decision.blockers.push(reason.into());
            mark_reconciliation(&mut decision, &attempt.assignment_id);
            decision.checkpoint_required = reason == "partial-work-checkpoint-ref-required";
            decision.writer_reconciliation_required =
                reason == "previous-writer-not-proven-settled";
            decision.external_action_recheck_required =
                reason == "externally-visible-actions-unrechecked";
            decision.reservation_action = ReservationAction::ReconcileRequired;
            if reason == "partial-work-checkpoint-ref-required" {
                decision.handoff.checkpoint_ref = None;
            }
            return Ok((attempts, Some(decision)));
        }
    }

    if !open_unresolved.is_empty() || !ambiguous_receipt_assignments.is_empty() {
        let mut decision = base_decision(input, &attempts, RecoveryAction::ReconcileRequired);
        decision
            .blockers
            .push("unresolved-launch-or-admission-record-requires-reconciliation".into());
        decision.writer_reconciliation_required = true;
        decision.reservation_action = ReservationAction::ReconcileRequired;
        for attempt in &open_unresolved {
            mark_reconciliation(&mut decision, &attempt.assignment_id);
        }
        for assignment_id in &ambiguous_receipt_assignments {
            mark_reconciliation(&mut decision, assignment_id);
        }
        return Ok((attempts, Some(decision)));
    }

    match latest.outcome {
        AttemptOutcome::UnavailableMeter => {
            let mut decision = base_decision(input, &attempts, RecoveryAction::Blocked);
            decision
                .blockers
                .push("meter-unavailable-not-quota-or-auth-evidence".into());
            return Ok((attempts, Some(decision)));
        }
        AttemptOutcome::AuthOrTrustProblem => {
            let mut decision = base_decision(input, &attempts, RecoveryAction::Blocked);
            decision
                .blockers
                .push("authentication-or-trust-requires-operator".into());
            return Ok((attempts, Some(decision)));
        }
        _ => {}
    }

    let release_marker = reservation_gate(input, &attempts);
    if let Some(marker) = &release_marker
        && marker.action == RecoveryAction::ReconcileRequired
    {
        return Ok((attempts, Some(marker.clone())));
    }

    if attempts.len() as u32 >= input.max_attempts {
        let mut decision = base_decision(input, &attempts, RecoveryAction::Blocked);
        decision.blockers.push("retry-budget-exhausted".into());
        if let Some(marker) = release_marker {
            decision.reservation_action = marker.reservation_action;
            decision.reservation_id = marker.reservation_id;
        }
        return Ok((attempts, Some(decision)));
    }

    if let Some(marker) = release_marker {
        // Carry release-allowed into the eventual selection decision. The pure
        // evaluator merges it after route selection; the CLI does the same.
        let mut decision = base_decision(input, &attempts, RecoveryAction::Select);
        decision.reservation_action = marker.reservation_action;
        decision.reservation_id = marker.reservation_id;
        return Ok((attempts, Some(decision)));
    }

    Ok((attempts, None))
}

pub fn preflight(
    input: &RecoveryInput,
) -> Result<(Vec<Attempt>, Option<RecoveryDecision>), String> {
    let (attempts, gate) = preflight_inner(input)?;
    if let Some(mut decision) = gate {
        if decision.action == RecoveryAction::ReconcileRequired {
            apply_sticky_reconciliation_scope(input, &mut decision);
        }
        if decision.action == RecoveryAction::ReconcileRequired
            && decision.reconciliation_assignment_ids.is_empty()
        {
            for attempt in &attempts {
                mark_reconciliation(&mut decision, &attempt.assignment_id);
            }
        }
        if decision.action == RecoveryAction::ReconcileRequired {
            finalize_reconciliation(&mut decision, &attempts);
        }
        return Ok((attempts, Some(decision)));
    }
    Ok((attempts, None))
}

/// Final reconciliation decision when recovery cannot inspect the admission
/// store for a reservation that may still be live or releasable.
pub fn reservation_store_unverified(input: &RecoveryInput) -> RecoveryDecision {
    let attempts = chronological_attempts(&input.attempts);
    let (handoff_history, _) = receipt_aware_scope(input);
    let mut decision = base_decision_with_handoff(
        input,
        &attempts,
        RecoveryAction::ReconcileRequired,
        &handoff_history,
    );
    decision
        .blockers
        .push("reservation-store-verification-required".into());
    decision.reservation_action = ReservationAction::ReconcileRequired;
    for attempt in attempts
        .iter()
        .filter(|attempt| attempt.reservation_id.is_some())
    {
        mark_reconciliation(&mut decision, &attempt.assignment_id);
    }
    apply_sticky_reconciliation_scope(input, &mut decision);
    finalize_reconciliation(&mut decision, &attempts);
    decision
}

/// Final reconciliation decision for reservation verification failures,
/// restricted to the exact reservation references that failed verification or
/// remain unsettled.
pub fn reservation_reconciliation(
    input: &RecoveryInput,
    blocker: &str,
    reservations: &[ReconciliationReservation],
) -> RecoveryDecision {
    let attempts = chronological_attempts(&input.attempts);
    let (handoff_history, _) = receipt_aware_scope(input);
    let mut decision = base_decision_with_handoff(
        input,
        &attempts,
        RecoveryAction::ReconcileRequired,
        &handoff_history,
    );
    decision.blockers.push(blocker.into());
    decision.reservation_action = ReservationAction::ReconcileRequired;
    let mut reservations = reservations.to_vec();
    reservations.sort_by(|left, right| {
        (&left.assignment_id, &left.reservation_id)
            .cmp(&(&right.assignment_id, &right.reservation_id))
    });
    reservations.dedup_by(|left, right| {
        left.assignment_id == right.assignment_id && left.reservation_id == right.reservation_id
    });
    let mut assignment_ids: Vec<String> = reservations
        .iter()
        .map(|reservation| reservation.assignment_id.clone())
        .collect();
    assignment_ids.sort();
    assignment_ids.dedup();
    decision.reconciliation_assignment_ids = assignment_ids;
    apply_sticky_reconciliation_scope(input, &mut decision);
    decision.reconciliation_reservations = reservations.clone();
    decision.reservation_id = if reservations.len() == 1 {
        Some(reservations[0].reservation_id.clone())
    } else {
        None
    };
    decision
}

/// Empty typed output shell for a caller that is replacing flattened route
/// selection with the inspected selector pipeline.
pub fn decision_shell(input: &RecoveryInput, attempts: &[Attempt]) -> RecoveryDecision {
    base_decision(input, attempts, RecoveryAction::Blocked)
}

pub fn rejected_templates(attempts: &[Attempt]) -> BTreeSet<String> {
    attempts
        .iter()
        .filter(|attempt| {
            matches!(
                attempt.outcome,
                AttemptOutcome::DefinitivePreLaunchFailure
                    | AttemptOutcome::ConfirmedNativeQuotaRefusal
                    | AttemptOutcome::SettledWorkerFailure
            )
        })
        .filter(|attempt| attempt_launch_kind(attempt) == LaunchKind::Named)
        .map(|attempt| attempt.template.clone())
        .collect()
}

pub fn rejected_argv_only(attempts: &[Attempt]) -> bool {
    attempts.iter().any(|attempt| {
        attempt_launch_kind(attempt) == LaunchKind::ArgvOnly
            && matches!(
                attempt.outcome,
                AttemptOutcome::DefinitivePreLaunchFailure
                    | AttemptOutcome::ConfirmedNativeQuotaRefusal
                    | AttemptOutcome::SettledWorkerFailure
            )
    })
}

/// Validated quota cooldown facts. Timing is usable only when it postdates the
/// observed refusal; a stale timestamp never clears and never waits validly.
pub fn pool_cooldowns(input: &RecoveryInput, attempts: &[Attempt]) -> Vec<PoolCooldown> {
    let now = parse_time_precise(&input.evaluated_at).unwrap_or((0, false, 0));
    let canonical_attempts = chronological_attempts(attempts);
    let mut cooldowns: Vec<PoolCooldown> = canonical_attempts
        .iter()
        .filter(|attempt| attempt.outcome == AttemptOutcome::ConfirmedNativeQuotaRefusal)
        .filter(|attempt| attempt.evidence_source == EvidenceSource::NativeProviderRefusal)
        .filter(|attempt| {
            evidence_bool(effective_launch_receipt(attempt), true) == EvidenceBool::True
                && evidence_bool(effective_launch_receipt(attempt), false) == EvidenceBool::True
        })
        .filter(|attempt| !attempt.pool_keys.is_empty())
        .map(|attempt| {
            let observed = attempt.observed_at.as_deref().and_then(parse_time_precise);
            let mut valid_times: Vec<PreciseInstant> = [&attempt.reset_at, &attempt.retry_at]
                .into_iter()
                .flatten()
                .filter_map(|time| {
                    let timing = parse_time_precise(time)?;
                    if observed.is_some_and(|seen| timing > seen) {
                        Some(timing)
                    } else {
                        None
                    }
                })
                .collect();
            valid_times.sort();
            valid_times.dedup();
            let wait_instant = valid_times
                .iter()
                .filter(|timing| **timing > now)
                .max()
                .copied();
            let wait_until = wait_instant.map(format_precise_instant);
            PoolCooldown {
                pool_keys: attempt.pool_keys.iter().cloned().collect(),
                usable_timing: !valid_times.is_empty(),
                wait_until,
                wait_instant,
            }
        })
        .collect();
    cooldowns.sort();
    cooldowns.dedup();
    cooldowns
}

/// Evaluate one frozen flattened recovery input. This pure path exists for
/// contract tests; the CLI replacement boundary uses the inspected selector.
pub fn evaluate(input: &RecoveryInput) -> RecoveryDecision {
    let Ok((attempts, gate)) = preflight(input) else {
        let canonical = chronological_attempts(&input.attempts);
        let mut decision = base_decision(input, &canonical, RecoveryAction::ReconcileRequired);
        decision
            .blockers
            .push("attempt-history-requires-reconciliation".into());
        for attempt in &canonical {
            mark_reconciliation(&mut decision, &attempt.assignment_id);
        }
        apply_sticky_reconciliation_scope(input, &mut decision);
        return decision;
    };
    if let Some(mut decision) = gate {
        if decision.action != RecoveryAction::Select {
            return decision;
        }
        // Release-allowed is a marker, not a final action; continue into route selection.
        decision.action = RecoveryAction::Blocked;
        return finish_flattened(input, attempts, decision);
    }
    let base_attempts = attempts.clone();
    finish_flattened(
        input,
        attempts,
        base_decision(input, &base_attempts, RecoveryAction::Blocked),
    )
}

fn finish_flattened(
    input: &RecoveryInput,
    attempts: Vec<Attempt>,
    mut decision: RecoveryDecision,
) -> RecoveryDecision {
    let latest = attempts.last().expect("nonempty attempts");
    let now = parse_time_precise(&input.evaluated_at).unwrap_or((0, false, 0));
    let failed = rejected_templates(&input.attempts);
    let cooldowns = pool_cooldowns(input, &input.attempts);

    let mut pin_allowed: Option<BTreeSet<String>> = None;
    if let Some(pin) = &input.pin {
        let mut allowed = BTreeSet::new();
        if let Some(template) = &pin.template {
            allowed.insert(template.clone());
        }
        allowed.extend(pin.authorized_fallbacks.iter().cloned());
        pin_allowed = Some(allowed);
    }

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
        if !input.authority.allowed_accounts.is_empty() {
            match &route.account_binding {
                Some(actual) if input.authority.allowed_accounts.contains(actual) => {}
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
            if let Some(instant) = parse_time_precise(time)
                && instant > now
            {
                until_values.push(instant);
            }
        }
        let route_pools: BTreeSet<&String> = route.pool_keys.iter().collect();
        for cooldown in &cooldowns {
            let shared = cooldown
                .pool_keys
                .iter()
                .any(|key| route_pools.contains(key));
            if shared {
                if !cooldown.usable_timing {
                    permanent.push("shared-pool-exhausted-no-reset".to_string());
                } else if let Some(wait) = cooldown.wait_instant {
                    until_values.push(wait);
                }
            }
        }

        if !permanent.is_empty() || !until_values.is_empty() {
            let until_instant = latest_instant(until_values);
            let until = until_instant.map(format_precise_instant);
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
                && let Some(instant) = until_instant
            {
                wait_candidates.push(instant);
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

    if input
        .pin
        .as_ref()
        .is_some_and(|pin| pin.template.is_some() && pin.authorized_fallbacks.is_empty())
    {
        decision
            .blockers
            .push("pin-has-no-explicit-authorized-fallback".into());
    }
    if let Some(instant) = earliest_instant(wait_candidates) {
        decision.action = RecoveryAction::Wait;
        decision.wait_until = Some(format_precise_instant(instant));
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
