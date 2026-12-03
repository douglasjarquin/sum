//! Deterministic selection: precedence, eligibility filtering, then ranking.
//!
//! `decide` only reads its inputs. Explain and select share it, so a preview and a
//! committed selection agree whenever the inspected inputs are unchanged.

use std::collections::{BTreeMap, BTreeSet};
use std::path::Path;

use serde::{Deserialize, Serialize};

use crate::digest;
use crate::policy::{
    Facts, Fallback, Helpers, PaidSpend, Policy, Quota, QuotaUse, SavedResetCapability,
    SavedResetSpend, SpendAuthorization, SpendEnforcement, UnknownQuota,
};
use crate::remainder::{self, AllowanceAssessment, AllowanceStatus, EvidenceSet, PreciseInstant};
use crate::template::{self, LaunchFacts};

pub const DECISION_SCHEMA: &str = "sum-route-decision-v1";

/// What the assignment needs. Task content never enters the selector.
#[derive(Debug, Clone, Default)]
pub struct Request {
    pub role: String,
    pub machine: Option<String>,
    pub project: Option<String>,
    pub context: Option<String>,
    pub require: BTreeSet<String>,
    pub min_quality: Option<u32>,
    /// The user's current explicit template choice.
    pub pin: Option<String>,
    /// Optional caller preference used only to order already eligible candidates.
    pub prefer_template: Option<String>,
    /// Optional machine affinity used only to order already eligible candidates.
    pub prefer_machine: Option<String>,
}

/// Recovery exclusions applied after inspected eligibility evidence is known but
/// before ranking. They never create eligibility; they only remove candidates.
#[derive(Debug, Clone, Default)]
pub struct SelectionFilter {
    pub rejected_templates: BTreeSet<String>,
    pub pool_cooldowns: Vec<PoolCooldownFilter>,
    /// Explicit authorized fallback subset. Absent means no subset restriction.
    pub allowed_templates: Option<BTreeSet<String>>,
    pub authority: Option<SelectionAuthority>,
}

#[derive(Debug, Clone, Default)]
pub struct SelectionAuthority {
    pub allowed_accounts: BTreeSet<String>,
    pub allowed_permissions: BTreeSet<String>,
    pub allowed_contexts: BTreeSet<String>,
    pub paid_allowed: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PoolCooldownFilter {
    pub pool_keys: BTreeSet<String>,
    pub usable_timing: bool,
    pub wait_until: Option<String>,
    pub wait_instant: Option<PreciseInstant>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum FixedLaunchKind {
    Named,
    ArgvOnly,
}

pub struct Inputs<'a> {
    pub policy: Option<(&'a Policy, String)>,
    pub helpers: Option<&'a Helpers>,
    pub facts: Option<(&'a Facts, String)>,
    /// Pre-captured or freshly collected Remainder evidence. This optional input
    /// supersedes coarse quota facts for allowance ranking when present.
    pub remainder: Option<&'a EvidenceSet>,
    /// Frozen pre-quota template inspections used for both live collection and
    /// final assessment when automatic selection collected or consumed evidence.
    pub prequota: Option<&'a PrequotaInspection>,
    /// Frozen fixed-pin inspection captured before any live evidence collection.
    pub fixed_launch: Option<&'a LaunchFacts>,
    pub templates_dir: &'a Path,
    /// Machine whose templates and executable search path were inspected.
    /// A named remote machine is never treated as locally verified.
    pub inspected_machine: Option<&'a str>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum Outcome {
    Selected,
    NoEligibleRoute,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum Source {
    UserPin,
    HelpersPin,
    Policy,
    None,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Decision {
    pub schema: String,
    pub role: String,
    pub outcome: Outcome,
    pub source: Source,
    pub template: Option<String>,
    /// Explicit or fixed helper template requested for this decision, even when unavailable.
    #[serde(default)]
    pub requested_pin: Option<String>,
    /// Program of a fixed `helpers.json` argv pin, which launches without a template.
    pub argv_executable: Option<String>,
    pub reasons: Vec<String>,
    pub observations: Vec<String>,
    pub machine: Option<String>,
    pub project: Option<String>,
    pub context: Option<String>,
    pub require: BTreeSet<String>,
    pub min_quality: Option<u32>,
    /// Caller-supplied preference hints considered only after eligibility filtering.
    #[serde(default)]
    pub prefer_template: Option<String>,
    #[serde(default)]
    pub prefer_machine: Option<String>,
    /// Requested plus standing-policy capabilities used for this decision.
    pub effective_require: BTreeSet<String>,
    /// Higher of the requested and standing-policy quality floors.
    pub effective_min_quality: u32,
    /// Non-secret digest of a fixed helpers.json argv pin.
    pub argv_digest: Option<String>,
    pub policy_revision: Option<String>,
    pub facts_revision: Option<String>,
    pub launch: Option<LaunchFacts>,
    pub candidates: Vec<CandidateResult>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct CandidateResult {
    pub template: String,
    pub preference: usize,
    pub eligible: bool,
    pub quota: Quota,
    #[serde(default)]
    pub allowance: Option<AllowanceAssessment>,
    #[serde(default)]
    pub spend: Option<SpendDecision>,
    pub reasons: Vec<String>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct SpendDecision {
    pub route: SpendRoute,
    pub included_preferred: bool,
    pub paid_authorization: SpendAuthorization,
    pub paid_enforcement: SpendEnforcement,
    pub paid_estimate: Option<crate::policy::SpendEstimate>,
    pub saved_reset_capability: SavedResetCapability,
    pub saved_reset_authorization: SpendAuthorization,
    /// Non-dispatchable spend work that must be completed before launch.
    #[serde(default)]
    pub pending_action: Option<String>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum SpendRoute {
    IncludedAllowance,
    Paid,
    SavedReset,
    None,
}

impl Decision {
    /// Empty refused decision used when recovery excludes a fixed pin before launch inspection.
    pub fn new_for_recovery(request: &Request) -> Self {
        Decision {
            schema: DECISION_SCHEMA.to_string(),
            role: request.role.clone(),
            outcome: Outcome::NoEligibleRoute,
            source: Source::None,
            template: None,
            requested_pin: request.pin.clone(),
            argv_executable: None,
            reasons: vec!["route-rejected-in-attempt-chain".into()],
            observations: Vec::new(),
            machine: request.machine.clone(),
            project: request.project.clone(),
            context: request.context.clone(),
            require: request.require.clone(),
            min_quality: request.min_quality,
            prefer_template: request.prefer_template.clone(),
            prefer_machine: request.prefer_machine.clone(),
            effective_require: request.require.clone(),
            effective_min_quality: request.min_quality.unwrap_or(0),
            argv_digest: None,
            policy_revision: None,
            facts_revision: None,
            launch: None,
            candidates: Vec::new(),
        }
    }

    fn new(request: &Request, inputs: &Inputs, source: Source) -> Self {
        Decision {
            schema: DECISION_SCHEMA.to_string(),
            role: request.role.clone(),
            outcome: Outcome::NoEligibleRoute,
            source,
            template: None,
            requested_pin: None,
            argv_executable: None,
            reasons: Vec::new(),
            observations: Vec::new(),
            machine: request.machine.clone(),
            project: request.project.clone(),
            context: request.context.clone(),
            require: request.require.clone(),
            min_quality: request.min_quality,
            prefer_template: request.prefer_template.clone(),
            prefer_machine: request.prefer_machine.clone(),
            effective_require: request.require.clone(),
            effective_min_quality: request.min_quality.unwrap_or(0),
            argv_digest: None,
            policy_revision: inputs.policy.as_ref().map(|(_, rev)| rev.clone()),
            facts_revision: inputs.facts.as_ref().map(|(_, rev)| rev.clone()),
            launch: None,
            candidates: Vec::new(),
        }
    }

    fn refuse(mut self, reasons: &[&str]) -> Self {
        self.outcome = Outcome::NoEligibleRoute;
        self.reasons.extend(reasons.iter().map(|r| r.to_string()));
        self
    }
}

fn machine_verified(request: &Request, inputs: &Inputs) -> bool {
    request
        .machine
        .as_deref()
        .is_some_and(|machine| inputs.inspected_machine == Some(machine))
}

/// Selects a launch route for one role. Reads only the named inputs.
pub fn decide(request: &Request, inputs: &Inputs) -> Decision {
    decide_filtered(request, inputs, None)
}

/// Selects with additional pre-ranking exclusions while using the same
/// inspection, authorization, policy, remainder, and ranking pipeline.
pub fn decide_filtered(
    request: &Request,
    inputs: &Inputs,
    recovery_filter: Option<&SelectionFilter>,
) -> Decision {
    let mut effective = request.clone();
    if effective.machine.is_none() {
        effective.machine = inputs.inspected_machine.map(str::to_string);
    }
    let request = &effective;
    if !machine_verified(request, inputs) {
        let mut decision = Decision::new(request, inputs, Source::None);
        decision.requested_pin = request.pin.clone();
        return decision.refuse(&["machine-unverified"]);
    }
    if let Some(pin) = &request.pin {
        let helper_argv = if recovery_filter.is_some() {
            inputs
                .helpers
                .and_then(|helpers| helpers.get(&request.role))
                .filter(|entry| entry.template.as_deref() == Some(pin.as_str()))
                .and_then(|entry| entry.argv.as_deref())
        } else {
            None
        };
        return pinned(
            request,
            inputs,
            Source::UserPin,
            pin,
            helper_argv,
            recovery_filter,
        );
    }
    if let Some(helpers) = inputs.helpers {
        let Some(entry) = helpers.get(&request.role) else {
            return Decision::new(request, inputs, Source::None).refuse(&["role-not-configured"]);
        };
        if let Some(name) = &entry.template {
            return pinned(
                request,
                inputs,
                Source::HelpersPin,
                name,
                recovery_filter.and(entry.argv.as_deref()),
                recovery_filter,
            );
        }
        if let Some(argv) = &entry.argv {
            return argv_pin(request, inputs, argv, recovery_filter);
        }
        if !entry.auto {
            return Decision::new(request, inputs, Source::None)
                .refuse(&["automatic-selection-disabled"]);
        }
    }
    by_policy(request, inputs, recovery_filter)
}

/// Frozen template inspections and the pre-quota-approved live collection set.
pub struct PrequotaInspection {
    pub launches: BTreeMap<String, Result<LaunchFacts, template::TemplateError>>,
    pub live_templates: BTreeSet<String>,
}

/// Inspect every policy template once and determine which approved candidates
/// may collect live allowance evidence. Quota state is deliberately excluded;
/// `fallback: none` never permits later preferences into the live set.
pub fn inspect_prequota(
    request: &Request,
    inputs: &Inputs,
    recovery_filter: Option<&SelectionFilter>,
) -> Option<PrequotaInspection> {
    let mut effective = request.clone();
    if effective.machine.is_none() {
        effective.machine = inputs.inspected_machine.map(str::to_string);
    }
    let request = &effective;
    if !machine_verified(request, inputs) {
        return None;
    }
    let (policy, _) = inputs.policy.as_ref()?;
    let rule = policy.roles.get(&request.role)?;
    let floor = rule.min_quality.max(request.min_quality.unwrap_or(0));
    let required: BTreeSet<&String> = rule.require.iter().chain(&request.require).collect();
    let mut launches = BTreeMap::new();
    let mut live_templates = BTreeSet::new();
    for (index, name) in rule.preference.iter().enumerate() {
        let launch = template::load(inputs.templates_dir, name)
            .and_then(|template| template::inspect(&template));
        let Some(candidate) = policy.templates.get(name) else {
            launches.insert(name.clone(), launch);
            continue;
        };
        if let Ok(facts) = &launch {
            let approved = &candidate.approved;
            let approved_launch = facts
                .executable
                .as_ref()
                .is_some_and(|executable| *executable == approved.executable)
                && facts.env_wrapper == approved.env_wrapper
                && facts.permission == approved.permission
                && approved.launch_digest == facts.launch_digest;
            let capabilities = required
                .iter()
                .all(|capability| candidate.capabilities.contains(*capability))
                && candidate.quality >= floor;
            let unrestricted = restricted(&candidate.machines, &request.machine, "machine")
                .is_none()
                && restricted(&candidate.projects, &request.project, "project").is_none()
                && restricted(&candidate.contexts, &request.context, "context").is_none();
            let observed = inputs
                .facts
                .as_ref()
                .and_then(|(facts, _)| facts.templates.get(name))
                .cloned()
                .unwrap_or_default();
            let concurrency = match candidate.max_concurrent {
                None => true,
                Some(0) => false,
                Some(limit) => observed.active.is_some_and(|active| active < limit),
            };
            let foreign_provider = candidate
                .allowance
                .as_ref()
                .and_then(|allowance| allowance.provider.as_deref())
                .is_some_and(|provider| provider != facts.harness);
            let fallback_permitted = rule.fallback != crate::policy::Fallback::None || index == 0;
            let recovery_excluded = recovery_filter.is_some_and(|filter| {
                filter
                    .allowed_templates
                    .as_ref()
                    .is_some_and(|allowed| !allowed.contains(name))
                    || filter.rejected_templates.contains(name)
                    || filter.authority.as_ref().is_some_and(|authority| {
                        (!authority.allowed_permissions.is_empty()
                            && !authority.allowed_permissions.contains(&facts.permission))
                            || (!authority.allowed_contexts.is_empty()
                                && request.context.as_ref().is_none_or(|context| {
                                    !authority.allowed_contexts.contains(context)
                                }))
                    })
            });
            if fallback_permitted
                && !recovery_excluded
                && launch_problems(facts).is_empty()
                && !permission_unverifiable(facts)
                && approved_launch
                && capabilities
                && unrestricted
                && concurrency
                && !foreign_provider
            {
                live_templates.insert(name.clone());
            }
        }
        launches.insert(name.clone(), launch);
    }
    Some(PrequotaInspection {
        launches,
        live_templates,
    })
}

fn observe_template(decision: &mut Decision, facts: &LaunchFacts) {
    decision.observations.push(format!(
        "template:{}@{}",
        facts.template,
        digest::short(&facts.template_revision)
    ));
}

/// A fixed choice keeps its exact template; it is inspected but never substituted.
fn pinned(
    request: &Request,
    inputs: &Inputs,
    source: Source,
    name: &str,
    argv: Option<&[String]>,
    recovery_filter: Option<&SelectionFilter>,
) -> Decision {
    let mut decision = Decision::new(request, inputs, source);
    decision.requested_pin = Some(name.to_string());
    let label = match source {
        Source::UserPin => "user-pin",
        _ => "helpers-pin",
    };
    let facts = match inputs
        .fixed_launch
        .filter(|facts| facts.template == name)
        .cloned()
    {
        Some(facts) => facts,
        None => match template::load(inputs.templates_dir, name)
            .and_then(|template| template::inspect(&template))
        {
            Ok(facts) => facts,
            Err(err) => return decision.refuse(&["pinned-template-unavailable", err.code()]),
        },
    };
    observe_template(&mut decision, &facts);
    let mut problems = launch_problems(&facts);
    if let Some(argv) = argv
        && facts.command_argv != argv
    {
        problems.push("helpers-argv-mismatch".into());
    }
    decision.template = Some(name.to_string());
    problems.extend(fixed_authority_problems(
        inputs,
        request,
        &facts,
        recovery_filter,
        FixedLaunchKind::Named,
    ));
    problems.extend(fixed_recovery_problems(
        inputs,
        &facts,
        request,
        recovery_filter,
        FixedLaunchKind::Named,
    ));
    if recovery_filter.is_some() {
        let allowance = fixed_allowance_assessment(inputs, &facts, request, FixedLaunchKind::Named);
        decision.candidates.push(CandidateResult {
            template: name.to_string(),
            preference: 1,
            eligible: problems.is_empty(),
            quota: fixed_effective_quota(inputs, &facts.template, allowance.as_ref()),
            allowance: allowance.clone(),
            spend: fixed_spend_decision(inputs, &facts, allowance.as_ref(), FixedLaunchKind::Named),
            reasons: problems.clone(),
        });
    }
    decision.launch = Some(facts);
    if !problems.is_empty() {
        decision.reasons.push("pinned-template-unavailable".into());
        decision.reasons.extend(problems);
        return decision;
    }
    decision.outcome = Outcome::Selected;
    decision.reasons.push(label.into());
    decision
}

fn argv_pin(
    request: &Request,
    inputs: &Inputs,
    argv: &[String],
    recovery_filter: Option<&SelectionFilter>,
) -> Decision {
    let mut decision = Decision::new(request, inputs, Source::HelpersPin);
    let mut canonical = Vec::new();
    digest::append_length_prefixed(&mut canonical, b"sum-route-argv-v2");
    for part in argv {
        digest::append_length_prefixed(&mut canonical, part.as_bytes());
    }
    let revision = digest::bytes(&canonical);
    decision.argv_digest = Some(revision.clone());
    let inspected = match inputs.fixed_launch {
        Some(facts) => Ok(facts.clone()),
        None => template::inspect_argv("argv", &revision, &revision, argv, None),
    };
    let facts = match inspected {
        Ok(facts) => facts,
        Err(err) => return decision.refuse(&["pinned-argv-unavailable", err.code()]),
    };
    decision.argv_executable = Some(facts.executable_spec.clone());
    decision
        .observations
        .push(format!("argv@{}", digest::short(&facts.template_revision)));
    let mut problems = launch_problems(&facts);
    problems.extend(fixed_authority_problems(
        inputs,
        request,
        &facts,
        recovery_filter,
        FixedLaunchKind::ArgvOnly,
    ));
    problems.extend(fixed_recovery_problems(
        inputs,
        &facts,
        request,
        recovery_filter,
        FixedLaunchKind::ArgvOnly,
    ));
    if recovery_filter.is_some() {
        let allowance =
            fixed_allowance_assessment(inputs, &facts, request, FixedLaunchKind::ArgvOnly);
        decision.candidates.push(CandidateResult {
            template: facts.template.clone(),
            preference: 1,
            eligible: problems.is_empty(),
            quota: effective_quota_with_allowance(
                crate::policy::Quota::Unknown,
                allowance.as_ref(),
            ),
            allowance,
            spend: None,
            reasons: problems.clone(),
        });
    }
    decision.launch = Some(facts);
    if !problems.is_empty() {
        decision.reasons.push("pinned-argv-unavailable".into());
        decision.reasons.extend(problems);
        return decision;
    }
    decision.outcome = Outcome::Selected;
    decision
        .reasons
        .extend(["helpers-pin".into(), "argv".into()]);
    decision
}

fn effective_quota_with_allowance(
    observed: Quota,
    assessment: Option<&AllowanceAssessment>,
) -> Quota {
    let Some(assessment) = assessment else {
        return observed;
    };
    match (assessment.status, assessment.value) {
        _ if assessment.current_zero => Quota::Exhausted,
        (
            AllowanceStatus::Fresh
            | AllowanceStatus::FreshHistoricalBinding
            | AllowanceStatus::Partial,
            remainder::AllowanceValue::Zero,
        ) => Quota::Exhausted,
        (
            AllowanceStatus::Fresh
            | AllowanceStatus::FreshHistoricalBinding
            | AllowanceStatus::Partial,
            remainder::AllowanceValue::Defined | remainder::AllowanceValue::Unlimited,
        ) => Quota::Available,
        _ => Quota::Unknown,
    }
}

fn fixed_effective_quota(
    inputs: &Inputs,
    template: &str,
    allowance: Option<&AllowanceAssessment>,
) -> Quota {
    let observed = inputs
        .facts
        .as_ref()
        .and_then(|(facts, _)| facts.templates.get(template))
        .map(|observed| observed.quota)
        .unwrap_or(Quota::Unknown);
    effective_quota_with_allowance(observed, allowance)
}

fn fixed_spend_decision(
    inputs: &Inputs,
    facts: &LaunchFacts,
    allowance: Option<&AllowanceAssessment>,
    launch_kind: FixedLaunchKind,
) -> Option<SpendDecision> {
    if launch_kind != FixedLaunchKind::Named {
        return None;
    }
    let spend_policy = inputs
        .policy
        .as_ref()
        .and_then(|(policy, _)| policy.templates.get(&facts.template))
        .map(|candidate| candidate.spend.clone())
        .unwrap_or_default();
    let quota = fixed_effective_quota(inputs, &facts.template, allowance);
    Some(spend_decision(
        quota,
        allowance,
        spend_policy.prefer_included,
        &spend_policy.paid,
        &spend_policy.saved_reset,
    ))
}

fn fixed_allowance_assessment<'a>(
    inputs: &Inputs<'a>,
    facts: &LaunchFacts,
    request: &Request,
    launch_kind: FixedLaunchKind,
) -> Option<AllowanceAssessment> {
    let evidence = inputs.remainder?;
    let mut env_keys: Vec<String> = facts.env_keys.clone();
    for (key, value) in &facts.env_overrides {
        if value.is_none() && !env_keys.contains(key) {
            env_keys.push(key.clone());
        }
    }
    let profile = facts.credential_profile.as_deref();
    let context = remainder::collection_context_id(
        &facts.harness,
        profile.unwrap_or("default"),
        &facts.env_overrides,
    );
    let empty = remainder::EvidenceSet::default();
    let evidence = if remainder::credential_paths_absolute(&facts.harness, &facts.env_overrides) {
        evidence
    } else {
        &empty
    };
    let role = &request.role;
    let allowance_policy = match launch_kind {
        FixedLaunchKind::Named => inputs
            .policy
            .as_ref()
            .and_then(|(policy, _)| policy.templates.get(&facts.template))
            .and_then(|candidate| candidate.allowance.as_ref()),
        FixedLaunchKind::ArgvOnly => inputs
            .helpers
            .and_then(|helpers| helpers.get(role))
            .and_then(|entry| entry.allowance.as_ref()),
    };
    let mut require = request.require.clone();
    if let Some((policy, _)) = inputs.policy.as_ref()
        && let Some(rule) = policy.roles.get(role)
    {
        require.extend(rule.require.iter().cloned());
    }
    Some(remainder::assess_for_launch(
        evidence,
        &facts.harness,
        allowance_policy,
        role,
        &require,
        (&env_keys, profile, Some(context.as_str())),
    ))
}

fn fixed_recovery_problems(
    inputs: &Inputs,
    facts: &LaunchFacts,
    request: &Request,
    filter: Option<&SelectionFilter>,
    launch_kind: FixedLaunchKind,
) -> Vec<String> {
    let mut problems = Vec::new();
    let Some(filter) = filter else {
        return problems;
    };
    if launch_kind == FixedLaunchKind::Named
        && let Some((policy, _)) = inputs.policy.as_ref()
        && let Some(candidate) = policy.templates.get(&facts.template)
    {
        let approved = &candidate.approved;
        if facts
            .executable
            .as_ref()
            .is_some_and(|executable| *executable != approved.executable)
        {
            problems.push("executable-changed".into());
        }
        if facts.env_wrapper != approved.env_wrapper {
            problems.push("env-wrapper-changed".into());
        }
        if facts.permission != approved.permission {
            problems.push("permission-changed".into());
        }
        if approved.launch_digest != facts.launch_digest
            && !problems
                .iter()
                .any(|reason| reason == "executable-changed" || reason == "permission-changed")
        {
            problems.push("launch-changed".into());
        }
        if let Some(rule) = policy.roles.get(&request.role) {
            let floor = rule.min_quality.max(request.min_quality.unwrap_or(0));
            if candidate.quality < floor {
                problems.push("below-quality-floor".into());
            }
            for required in rule.require.iter().chain(&request.require) {
                if !candidate.capabilities.contains(required) {
                    problems.push(format!("capability-missing:{required}"));
                }
            }
        }
        problems.extend(restricted(&candidate.machines, &request.machine, "machine"));
        problems.extend(restricted(&candidate.projects, &request.project, "project"));
        problems.extend(restricted(&candidate.contexts, &request.context, "context"));
        if let Some(limit) = candidate.max_concurrent {
            let observed = inputs
                .facts
                .as_ref()
                .and_then(|(observed_facts, _)| observed_facts.templates.get(&facts.template))
                .cloned()
                .unwrap_or_default();
            match observed.active {
                _ if limit == 0 => problems.push("concurrency-full".into()),
                Some(active) if active >= limit => problems.push("concurrency-full".into()),
                None => problems.push("concurrency-unknown".into()),
                _ => {}
            }
        }
    }
    let configured_provider = match launch_kind {
        FixedLaunchKind::Named => inputs
            .policy
            .as_ref()
            .and_then(|(policy, _)| policy.templates.get(&facts.template))
            .and_then(|candidate| candidate.allowance.as_ref()),
        FixedLaunchKind::ArgvOnly => inputs
            .helpers
            .and_then(|helpers| helpers.get(&request.role))
            .and_then(|entry| entry.allowance.as_ref()),
    }
    .and_then(|allowance| allowance.provider.as_deref());
    if configured_provider.is_some_and(|provider| provider != facts.harness) {
        problems.push("allowance-provider-foreign".into());
    }
    let fixed_allowance = fixed_allowance_assessment(inputs, facts, request, launch_kind);
    let pools: BTreeSet<&str> = fixed_allowance
        .as_ref()
        .map(|assessment| {
            assessment
                .pool_keys
                .iter()
                .map(String::as_str)
                .chain(assessment.pool_key.as_deref())
                .collect()
        })
        .unwrap_or_default();
    let mut untimed_shared_cooldown = false;
    let mut timed_shared_cooldown = false;
    for cooldown in &filter.pool_cooldowns {
        let shared = cooldown
            .pool_keys
            .iter()
            .any(|key| pools.contains(key.as_str()));
        untimed_shared_cooldown |= shared && !cooldown.usable_timing;
        timed_shared_cooldown |= shared && cooldown.wait_until.is_some();
    }
    if untimed_shared_cooldown {
        problems.push("shared-pool-exhausted-no-reset".into());
    }
    if timed_shared_cooldown {
        problems.push("route-backoff-or-reset-pending".into());
    }
    if launch_kind == FixedLaunchKind::ArgvOnly
        && let Some(assessment) = fixed_allowance.as_ref()
    {
        if assessment.reserve_blocked {
            problems.push("allowance-reserve-blocked".into());
        }
        if assessment.current_zero
            || matches!(
                (assessment.status, assessment.value),
                (
                    crate::remainder::AllowanceStatus::Fresh
                        | crate::remainder::AllowanceStatus::FreshHistoricalBinding
                        | crate::remainder::AllowanceStatus::Partial,
                    crate::remainder::AllowanceValue::Zero
                )
            )
        {
            problems.push("allowance-zero".into());
        }
    }
    if let Some(spend) = fixed_spend_decision(inputs, facts, fixed_allowance.as_ref(), launch_kind)
    {
        if spend.route == SpendRoute::SavedReset {
            problems.push("saved-reset-redemption-pending".into());
        }
        if spend.route == SpendRoute::Paid
            && filter
                .authority
                .as_ref()
                .is_some_and(|authority| !authority.paid_allowed)
        {
            problems.push("paid-route-not-within-standing-authorization".into());
        }
        if spend.route == SpendRoute::None {
            if let Some(assessment) = fixed_allowance.as_ref() {
                if assessment.reserve_blocked {
                    problems.push("allowance-reserve-blocked".into());
                }
                if assessment.current_zero
                    || matches!(
                        (assessment.status, assessment.value),
                        (
                            crate::remainder::AllowanceStatus::Fresh
                                | crate::remainder::AllowanceStatus::FreshHistoricalBinding
                                | crate::remainder::AllowanceStatus::Partial,
                            crate::remainder::AllowanceValue::Zero
                        )
                    )
                {
                    problems.push("allowance-zero".into());
                }
            }
            if fixed_effective_quota(inputs, &facts.template, fixed_allowance.as_ref())
                == crate::policy::Quota::Exhausted
                && !problems.iter().any(|reason| reason == "allowance-zero")
            {
                problems.push("quota-exhausted".into());
            }
        }
    }
    problems
}

fn fixed_authority_problems(
    inputs: &Inputs,
    request: &Request,
    facts: &LaunchFacts,
    filter: Option<&SelectionFilter>,
    launch_kind: FixedLaunchKind,
) -> Vec<String> {
    let mut problems = Vec::new();
    let Some(authority) = filter.and_then(|filter| filter.authority.as_ref()) else {
        return problems;
    };
    if !authority.allowed_permissions.is_empty()
        && !authority.allowed_permissions.contains(&facts.permission)
    {
        problems.push("permission-profile-changed".into());
    }
    if !authority.allowed_contexts.is_empty() {
        match &request.context {
            Some(context) if authority.allowed_contexts.contains(context) => {}
            Some(_) => problems.push("context-changed".into()),
            None => problems.push("context-unknown".into()),
        }
    }
    if !authority.allowed_accounts.is_empty() {
        match fixed_allowance_assessment(inputs, facts, request, launch_kind) {
            Some(assessment)
                if assessment
                    .account_identity
                    .as_ref()
                    .is_some_and(|account| authority.allowed_accounts.contains(account))
                    && assessment.account_binding == "verified"
                    && matches!(
                        assessment.status,
                        crate::remainder::AllowanceStatus::Fresh
                            | crate::remainder::AllowanceStatus::Partial
                    ) => {}
            Some(assessment)
                if assessment
                    .account_identity
                    .as_ref()
                    .is_some_and(|account| authority.allowed_accounts.contains(account)) =>
            {
                problems.push("account-identity-not-fresh-verified".into());
            }
            Some(assessment) if assessment.account_identity.is_some() => {
                problems.push("account-identity-changed".into());
            }
            _ => problems.push("account-identity-unknown".into()),
        }
    }
    problems
}

/// Problems that make a template unusable regardless of policy.
fn launch_problems(facts: &LaunchFacts) -> Vec<String> {
    let mut problems = Vec::new();
    if facts.executable.is_none() {
        problems.push("executable-missing".into());
    }
    if facts.harness == "codex" && !facts.no_daemon {
        problems.push("codex-missing-no-daemon".into());
    }
    problems
}

fn restricted(
    allowed: &Option<BTreeSet<String>>,
    actual: &Option<String>,
    what: &str,
) -> Option<String> {
    let allowed = allowed.as_ref()?;
    match actual {
        None => Some(format!("{what}-unknown")),
        Some(value) if !allowed.contains(value) => Some(format!("{what}-not-allowed")),
        Some(_) => None,
    }
}

fn by_policy(
    request: &Request,
    inputs: &Inputs,
    recovery_filter: Option<&SelectionFilter>,
) -> Decision {
    let mut decision = Decision::new(request, inputs, Source::Policy);
    let Some((policy, revision)) = &inputs.policy else {
        return decision.refuse(&["policy-absent"]);
    };
    let Some(rule) = policy.roles.get(&request.role) else {
        return decision.refuse(&["role-not-in-policy"]);
    };
    decision
        .observations
        .push(format!("policy@{}", digest::short(revision)));
    if let Some((_, facts_revision)) = &inputs.facts {
        decision
            .observations
            .push(format!("facts@{}", digest::short(facts_revision)));
    }
    if let Some(evidence) = inputs.remainder {
        for observation in &evidence.observations {
            decision.observations.push(format!(
                "remainder:{}:{}:{}:{}",
                observation.provider,
                observation.outcome,
                observation.freshness,
                observation.account.binding
            ));
        }
        if !evidence.diagnostics.is_empty() {
            decision.observations.push(format!(
                "remainder-diagnostics:{}",
                evidence.diagnostics.len()
            ));
        }
    }
    let floor = rule.min_quality.max(request.min_quality.unwrap_or(0));
    let required: BTreeSet<&String> = rule.require.iter().chain(&request.require).collect();
    decision.effective_require = required
        .iter()
        .map(|capability| (*capability).clone())
        .collect();
    decision.effective_min_quality = floor;
    let mut launches = Vec::new();

    for (index, name) in rule.preference.iter().enumerate() {
        let Some(candidate) = policy.templates.get(name) else {
            decision.candidates.push(CandidateResult {
                template: name.clone(),
                preference: index + 1,
                eligible: false,
                quota: Quota::Unknown,
                allowance: None,
                spend: None,
                reasons: vec!["policy-template-missing".into()],
            });
            return decision.refuse(&["policy-invalid"]);
        };
        let observed = inputs
            .facts
            .as_ref()
            .and_then(|(facts, _)| facts.templates.get(name))
            .cloned()
            .unwrap_or_default();
        let mut reasons = Vec::new();

        let launch = inputs
            .prequota
            .and_then(|prequota| prequota.launches.get(name))
            .cloned()
            .unwrap_or_else(|| {
                template::load(inputs.templates_dir, name).and_then(|t| template::inspect(&t))
            });
        match &launch {
            Err(err) => reasons.push(err.code().to_string()),
            Ok(facts) => {
                reasons.extend(launch_problems(facts));
                if permission_unverifiable(facts) {
                    reasons.push("permission-unverifiable".into());
                }
                let approved = &candidate.approved;
                if facts
                    .executable
                    .as_ref()
                    .is_some_and(|e| *e != approved.executable)
                {
                    reasons.push("executable-changed".into());
                }
                if facts.env_wrapper != approved.env_wrapper {
                    reasons.push("env-wrapper-changed".into());
                }
                if facts.permission != approved.permission {
                    reasons.push("permission-changed".into());
                }
                if approved.launch_digest != facts.launch_digest
                    && !reasons
                        .iter()
                        .any(|r| r == "executable-changed" || r == "permission-changed")
                {
                    reasons.push("launch-changed".into());
                }
            }
        }
        if let Ok(facts) = &launch
            && candidate
                .allowance
                .as_ref()
                .and_then(|allowance| allowance.provider.as_deref())
                .is_some_and(|provider| provider != facts.harness)
        {
            reasons.push("allowance-provider-foreign".into());
        }
        for capability in &required {
            if !candidate.capabilities.contains(*capability) {
                reasons.push(format!("capability-missing:{capability}"));
            }
        }
        if candidate.quality < floor {
            reasons.push("below-quality-floor".into());
        }
        reasons.extend(restricted(&candidate.machines, &request.machine, "machine"));
        reasons.extend(restricted(&candidate.projects, &request.project, "project"));
        reasons.extend(restricted(&candidate.contexts, &request.context, "context"));
        if let Some(limit) = candidate.max_concurrent {
            match observed.active {
                _ if limit == 0 => reasons.push("concurrency-full".into()),
                Some(active) if active >= limit => reasons.push("concurrency-full".into()),
                None => reasons.push("concurrency-unknown".into()),
                _ => {}
            }
        }
        let harness = launch
            .as_ref()
            .ok()
            .map(|facts| facts.harness.clone())
            .unwrap_or_else(|| name.clone());
        let allowance_assessment = inputs.remainder.map(|evidence| {
            let facts = launch.as_ref().ok();
            let mut env_keys: Vec<String> =
                facts.map_or_else(Vec::new, |facts| facts.env_keys.clone());
            if let Some(facts) = facts {
                for (key, value) in &facts.env_overrides {
                    if value.is_none() && !env_keys.contains(key) {
                        env_keys.push(key.clone());
                    }
                }
            }
            let profile = facts.and_then(|facts| facts.credential_profile.as_deref());
            let context = facts.map(|facts| {
                remainder::collection_context_id(
                    &harness,
                    profile.unwrap_or("default"),
                    &facts.env_overrides,
                )
            });
            let empty = remainder::EvidenceSet::default();
            let selector_paths_absolute = facts.is_some_and(|facts| {
                remainder::credential_paths_absolute(&harness, &facts.env_overrides)
            });
            // Captured ambient evidence is authorized only for the exact launch
            // credential selectors. A relative inherited path is unresolved in
            // the same way for file evidence as it is for live collection.
            let evidence = if selector_paths_absolute {
                evidence
            } else {
                &empty
            };
            remainder::assess_for_launch(
                evidence,
                &harness,
                candidate.allowance.as_ref(),
                &request.role,
                &decision.effective_require,
                (&env_keys, profile, context.as_deref()),
            )
        });
        let mut effective_quota = observed.quota;
        if let Some(assessment) = &allowance_assessment {
            effective_quota = match (assessment.status, assessment.value) {
                _ if assessment.current_zero => Quota::Exhausted,
                (
                    AllowanceStatus::Fresh
                    | AllowanceStatus::FreshHistoricalBinding
                    | AllowanceStatus::Partial,
                    remainder::AllowanceValue::Zero,
                ) => Quota::Exhausted,
                (
                    AllowanceStatus::Fresh
                    | AllowanceStatus::FreshHistoricalBinding
                    | AllowanceStatus::Partial,
                    remainder::AllowanceValue::Defined | remainder::AllowanceValue::Unlimited,
                ) => Quota::Available,
                _ => Quota::Unknown,
            };
        }
        let spend = Some(spend_decision(
            effective_quota,
            allowance_assessment.as_ref(),
            candidate.spend.prefer_included,
            &candidate.spend.paid,
            &candidate.spend.saved_reset,
        ));
        let spend_route = spend.as_ref().expect("spend decision").route;
        let alternate_spend = matches!(spend_route, SpendRoute::Paid | SpendRoute::SavedReset);
        if let Some(assessment) = &allowance_assessment {
            if assessment.reserve_blocked && !alternate_spend {
                reasons.push("allowance-reserve-blocked".into());
            }
            match (assessment.status, assessment.value) {
                _ if assessment.current_zero && !alternate_spend => {
                    reasons.push("allowance-zero".into())
                }
                (
                    AllowanceStatus::Fresh
                    | AllowanceStatus::FreshHistoricalBinding
                    | AllowanceStatus::Partial,
                    remainder::AllowanceValue::Zero,
                ) if !alternate_spend => reasons.push("allowance-zero".into()),
                (AllowanceStatus::Stale, _)
                    if rule.unknown_quota == UnknownQuota::Deny && !alternate_spend =>
                {
                    reasons.push("allowance-stale-denied".into());
                }
                (AllowanceStatus::Unavailable, _)
                    if rule.unknown_quota == UnknownQuota::Deny && !alternate_spend =>
                {
                    reasons.push("allowance-unavailable-denied".into());
                }
                (AllowanceStatus::Unknown, _)
                    if rule.unknown_quota == UnknownQuota::Deny && !alternate_spend =>
                {
                    reasons.push("allowance-unknown-denied".into());
                }
                _ => {}
            }
        } else {
            match effective_quota {
                Quota::Exhausted if !alternate_spend => reasons.push("quota-exhausted".into()),
                Quota::Unknown if rule.unknown_quota == UnknownQuota::Deny && !alternate_spend => {
                    reasons.push("quota-unknown-denied".into());
                }
                _ => {}
            }
        }
        if effective_quota == Quota::Unknown
            && rule.unknown_quota == UnknownQuota::Deny
            && !alternate_spend
            && !reasons
                .iter()
                .any(|reason| reason.ends_with("-unknown-denied"))
        {
            reasons.push("quota-unknown-denied".into());
        }
        if matches!(spend_route, SpendRoute::SavedReset) {
            reasons.push("saved-reset-redemption-pending".into());
        }
        if let Some(filter) = recovery_filter {
            if let Some(allowed) = &filter.allowed_templates
                && !allowed.contains(name)
            {
                reasons.push("not-authorized-pin-or-explicit-pin-fallback".into());
            }
            if let Some(authority) = &filter.authority {
                if !authority.allowed_permissions.is_empty() {
                    match launch.as_ref().ok().map(|facts| &facts.permission) {
                        Some(permission) if authority.allowed_permissions.contains(permission) => {}
                        Some(_) => reasons.push("permission-profile-changed".into()),
                        None => reasons.push("permission-profile-unknown".into()),
                    }
                }
                if !authority.allowed_contexts.is_empty() {
                    match &request.context {
                        Some(context) if authority.allowed_contexts.contains(context) => {}
                        Some(_) => reasons.push("context-changed".into()),
                        None => reasons.push("context-unknown".into()),
                    }
                }
                if !authority.allowed_accounts.is_empty() {
                    match allowance_assessment.as_ref() {
                        Some(assessment)
                            if assessment.account_identity.as_ref().is_some_and(|account| {
                                authority.allowed_accounts.contains(account)
                            }) && assessment.account_binding == "verified"
                                && matches!(
                                    assessment.status,
                                    AllowanceStatus::Fresh | AllowanceStatus::Partial
                                ) => {}
                        Some(assessment)
                            if assessment.account_identity.as_ref().is_some_and(|account| {
                                authority.allowed_accounts.contains(account)
                            }) =>
                        {
                            reasons.push("account-identity-not-fresh-verified".into());
                        }
                        Some(assessment) if assessment.account_identity.is_some() => {
                            reasons.push("account-identity-changed".into());
                        }
                        _ => reasons.push("account-identity-unknown".into()),
                    }
                }
                if !authority.paid_allowed && spend_route == SpendRoute::Paid {
                    reasons.push("paid-route-not-within-standing-authorization".into());
                }
            }
            if filter.rejected_templates.contains(name) {
                reasons.push("route-rejected-in-attempt-chain".into());
            }
            let candidate_pools: BTreeSet<&str> = allowance_assessment
                .as_ref()
                .map(|assessment| {
                    assessment
                        .pool_keys
                        .iter()
                        .map(String::as_str)
                        .chain(assessment.pool_key.as_deref())
                        .collect()
                })
                .unwrap_or_default();
            let mut untimed_shared_cooldown = false;
            let mut timed_shared_cooldown = false;
            for cooldown in &filter.pool_cooldowns {
                let shared = cooldown
                    .pool_keys
                    .iter()
                    .any(|key| candidate_pools.contains(key.as_str()));
                untimed_shared_cooldown |= shared && !cooldown.usable_timing;
                timed_shared_cooldown |= shared && cooldown.wait_until.is_some();
            }
            if untimed_shared_cooldown {
                reasons.push("shared-pool-exhausted-no-reset".into());
            }
            if timed_shared_cooldown {
                reasons.push("route-backoff-or-reset-pending".into());
            }
        }
        if let Some(reference) = &observed.reference {
            decision
                .observations
                .push(format!("facts:{name}:{reference}"));
        }
        decision.candidates.push(CandidateResult {
            template: name.clone(),
            preference: index + 1,
            eligible: reasons.is_empty(),
            quota: effective_quota,
            allowance: allowance_assessment.clone(),
            spend,
            reasons,
        });
        launches.push(launch.ok());
    }

    let tier = |quota: Quota| match (rule.quota, quota) {
        (QuotaUse::Ignore, _) => 0,
        (QuotaUse::PreferHeadroom, Quota::Available) => 0,
        (QuotaUse::PreferHeadroom, Quota::Unknown) => 1,
        (QuotaUse::PreferHeadroom, _) => 2,
    };
    let mut eligible: Vec<usize> = (0..decision.candidates.len())
        .filter(|&i| decision.candidates[i].eligible)
        .collect();
    if rule.fallback == Fallback::None {
        eligible.retain(|&i| i == 0);
        if eligible.is_empty() && decision.candidates.iter().any(|c| c.eligible) {
            return decision.refuse(&["no-eligible-candidate", "fallback-not-permitted"]);
        }
    }
    let preferred = |i: usize| {
        let name = &decision.candidates[i].template;
        request.prefer_template.as_deref() == Some(name.as_str())
            || request.prefer_machine.as_deref().is_some_and(|machine| {
                inputs.inspected_machine == Some(machine)
                    && policy
                        .templates
                        .get(name)
                        .and_then(|candidate| candidate.machines.as_ref())
                        .is_some_and(|machines| machines.contains(machine))
            })
    };
    let allowance_rank =
        |candidate: &CandidateResult| {
            let mut allowance = candidate
                .allowance
                .as_ref()
                .map(remainder::rank_key)
                .unwrap_or((9, 9, String::new(), String::new(), 9, 9));
            let blocked_with_alternate = candidate
                .allowance
                .as_ref()
                .is_some_and(|assessment| assessment.reserve_blocked)
                && candidate.spend.as_ref().is_some_and(|spend| {
                    matches!(spend.route, SpendRoute::Paid | SpendRoute::SavedReset)
                });
            if candidate.spend.as_ref().is_some_and(|spend| {
                matches!(spend.route, SpendRoute::Paid | SpendRoute::SavedReset)
            }) && (allowance.1 >= 3
                || blocked_with_alternate
                || !matches!(allowance.0, 0 | 1)
                || matches!(
                    candidate.allowance.as_ref().map(|a| a.value),
                    Some(remainder::AllowanceValue::Zero)
                ))
            {
                allowance = (2, 1, String::new(), String::new(), 0, 1_000_000_000);
            }
            allowance
        };
    let remainder_ranking = inputs.remainder.is_some() && rule.quota != QuotaUse::Ignore;
    let pre_hint_rank = |i: usize| {
        if remainder_ranking {
            let allowance = allowance_rank(&decision.candidates[i]);
            (allowance.0, allowance.1)
        } else {
            (tier(decision.candidates[i].quota), 0)
        }
    };
    if remainder_ranking {
        // Numeric constraint details are meaningful only inside one unit. When
        // eligible evidence mixes units or incomparable pools, explicit caller
        // preference and configured preference are the only safe tie-breaks.
        let units: BTreeSet<_> = eligible
            .iter()
            .filter_map(|&i| {
                decision.candidates[i]
                    .allowance
                    .as_ref()
                    .and_then(|assessment| assessment.unit.clone())
            })
            .collect();
        let comparable_units = units.len() <= 1;
        eligible.sort_by_key(|&i| {
            let candidate = &decision.candidates[i];
            let allowance = allowance_rank(candidate);
            let pre_hint = pre_hint_rank(i);
            if !comparable_units {
                (
                    pre_hint.0,
                    pre_hint.1,
                    !preferred(i),
                    String::new(),
                    String::new(),
                    0,
                    1_000_000_000,
                    tier(candidate.quota),
                    i,
                )
            } else {
                (
                    pre_hint.0,
                    pre_hint.1,
                    !preferred(i),
                    allowance.2,
                    allowance.3,
                    allowance.4,
                    allowance.5,
                    tier(candidate.quota),
                    i,
                )
            }
        });
    } else {
        eligible.sort_by_key(|&i| (pre_hint_rank(i).0, !preferred(i), i));
    }
    let Some(&winner) = eligible.first() else {
        return decision.refuse(&["no-eligible-candidate"]);
    };

    let chosen = &decision.candidates[winner];
    let mut reasons = vec![
        "policy".to_string(),
        format!("preference-{}", chosen.preference),
    ];
    if winner > 0 {
        let hint_decided = preferred(winner) && {
            let winner_pre_hint = pre_hint_rank(winner);
            (0..winner)
                .any(|i| decision.candidates[i].eligible && pre_hint_rank(i) == winner_pre_hint)
        };
        reasons.push(if hint_decided {
            "caller-preference".to_string()
        } else if decision.candidates[..winner].iter().any(|c| c.eligible) {
            "headroom".to_string()
        } else {
            "fallback".to_string()
        });
    }
    reasons.push(format!("quota-{}", quota_label(chosen.quota)));
    if let Some(assessment) = &chosen.allowance {
        reasons.push(format!(
            "allowance-{}",
            remainder::status_label(assessment.status)
        ));
        if assessment.reserve_blocked {
            reasons.push("allowance-reserved".into());
        }
    }
    if let Some(spend) = &chosen.spend
        && matches!(spend.route, SpendRoute::Paid | SpendRoute::SavedReset)
    {
        reasons.push(format!("spend-{}", spend_route_label(spend.route)));
    }
    decision.template = Some(chosen.template.clone());
    let facts = launches[winner]
        .clone()
        .expect("eligible candidate was inspected");
    observe_template(&mut decision, &facts);
    decision.launch = Some(facts);
    decision.reasons = reasons;
    decision.outcome = Outcome::Selected;
    decision
}

fn spend_decision(
    quota: Quota,
    allowance: Option<&AllowanceAssessment>,
    prefer_included: bool,
    paid: &PaidSpend,
    saved_reset: &SavedResetSpend,
) -> SpendDecision {
    let included_usable = match allowance {
        Some(assessment) => {
            matches!(
                assessment.status,
                AllowanceStatus::Fresh
                    | AllowanceStatus::FreshHistoricalBinding
                    | AllowanceStatus::Partial
            ) && matches!(
                assessment.value,
                remainder::AllowanceValue::Defined | remainder::AllowanceValue::Unlimited
            ) && !assessment.reserve_blocked
        }
        None => quota != Quota::Exhausted,
    };
    let route = if prefer_included && included_usable {
        SpendRoute::IncludedAllowance
    } else if paid.authorization == SpendAuthorization::Standing {
        SpendRoute::Paid
    } else if saved_reset.capability == SavedResetCapability::Supported
        && saved_reset.authorization == SpendAuthorization::Standing
    {
        SpendRoute::SavedReset
    } else if included_usable {
        SpendRoute::IncludedAllowance
    } else {
        SpendRoute::None
    };
    SpendDecision {
        route,
        included_preferred: prefer_included,
        paid_authorization: paid.authorization,
        paid_enforcement: paid.enforcement,
        paid_estimate: paid.estimate.clone(),
        saved_reset_capability: saved_reset.capability,
        saved_reset_authorization: saved_reset.authorization,
        pending_action: (route == SpendRoute::SavedReset)
            .then(|| "saved-reset-redemption-required".to_string()),
    }
}

fn spend_route_label(route: SpendRoute) -> &'static str {
    match route {
        SpendRoute::IncludedAllowance => "included-allowance",
        SpendRoute::Paid => "paid",
        SpendRoute::SavedReset => "saved-reset",
        SpendRoute::None => "none",
    }
}

/// Whether the launch leaves any part of the effective permission posture to
/// harness or profile state outside the launch-bound argv.
fn permission_unverifiable(facts: &LaunchFacts) -> bool {
    if facts.permission == "inherited" {
        return true;
    }
    let parts: BTreeSet<&str> = facts.permission.split(',').collect();
    if facts.harness == "codex" && parts.contains("profile") {
        return true;
    }
    match facts.harness.as_str() {
        "codex" => {
            let web_search = parts.contains("search")
                || parts
                    .iter()
                    .any(|part| part.starts_with("config:web_search="));
            let workspace_grants = [
                "config:sandbox_workspace_write.network_access=",
                "config:sandbox_workspace_write.writable_roots=",
                "config:sandbox_workspace_write.exclude_tmpdir_env_var=",
                "config:sandbox_workspace_write.exclude_slash_tmp=",
            ]
            .iter()
            .all(|prefix| parts.iter().any(|part| part.starts_with(prefix)));
            if parts.contains("dangerously-bypass-approvals-and-sandbox") {
                return !web_search;
            }
            if parts.contains("approve-for-me") {
                return !(web_search && workspace_grants);
            }
            let sandbox = parts.iter().find_map(|part| {
                part.strip_prefix("sandbox=")
                    .or_else(|| part.strip_prefix("config:sandbox_mode="))
            });
            let approval = parts.iter().any(|part| {
                part.starts_with("ask-for-approval=") || part.starts_with("config:approval_policy=")
            });
            let reviewer = parts
                .iter()
                .any(|part| part.starts_with("config:approvals_reviewer="));
            let needs_workspace_grants = sandbox == Some("workspace-write");
            !(sandbox.is_some()
                && approval
                && reviewer
                && web_search
                && (!needs_workspace_grants || workspace_grants))
        }
        "claude" => {
            !(parts.contains("dangerously-skip-permissions")
                || parts.contains("permission-mode=bypassPermissions"))
        }
        "grok" => {
            !(parts.contains("always-approve")
                || parts.contains("permission-mode=bypassPermissions"))
        }
        "devin" => !(parts.contains("permission-mode=dangerous") && !parts.contains("sandbox")),
        _ => true,
    }
}

fn outcome_label(outcome: Outcome) -> &'static str {
    match outcome {
        Outcome::Selected => "selected",
        Outcome::NoEligibleRoute => "refused",
    }
}

fn quota_label(quota: Quota) -> &'static str {
    match quota {
        Quota::Available => "available",
        Quota::Low => "low",
        Quota::Exhausted => "exhausted",
        Quota::Unknown => "unknown",
    }
}

/// Explains how the current decision differs from an earlier preview or selection.
pub fn changes(previous: &Decision, current: &Decision) -> Vec<String> {
    let mut changes = Vec::new();
    if previous.role != current.role {
        changes.push("role-changed".into());
    }
    if previous.machine != current.machine {
        changes.push("machine-changed".into());
    }
    if previous.project != current.project {
        changes.push("project-changed".into());
    }
    if previous.context != current.context {
        changes.push("context-changed".into());
    }
    if previous.require != current.require
        || previous.min_quality != current.min_quality
        || previous.effective_require != current.effective_require
        || previous.effective_min_quality != current.effective_min_quality
    {
        changes.push("filters-changed".into());
    }
    if previous.policy_revision != current.policy_revision {
        changes.push("policy-revised".into());
    }
    if previous.facts_revision != current.facts_revision {
        changes.push("facts-revised".into());
    }
    if previous.source != current.source {
        changes.push("source-changed".into());
    }
    if previous.requested_pin != current.requested_pin {
        changes.push(format!(
            "pin-changed:{}->{}",
            previous.requested_pin.as_deref().unwrap_or("none"),
            current.requested_pin.as_deref().unwrap_or("none")
        ));
    }
    let previous_selection = (previous.outcome == Outcome::Selected)
        .then_some(previous.template.as_deref())
        .flatten();
    let current_selection = (current.outcome == Outcome::Selected)
        .then_some(current.template.as_deref())
        .flatten();
    if previous_selection != current_selection {
        changes.push(format!(
            "selection-changed:{}->{}",
            previous_selection.unwrap_or("none"),
            current_selection.unwrap_or("none")
        ));
    } else if previous.outcome != current.outcome {
        changes.push(format!(
            "outcome-changed:{}->{}",
            outcome_label(previous.outcome),
            outcome_label(current.outcome)
        ));
    } else if previous.argv_digest != current.argv_digest {
        changes.push("launch-changed".into());
    } else if let (Some(before), Some(after)) = (&previous.launch, &current.launch) {
        if before.launch_digest != after.launch_digest
            || before.executable != after.executable
            || before.env_wrapper != after.env_wrapper
            || before.permission != after.permission
        {
            changes.push("launch-changed".into());
        } else if before.template_revision != after.template_revision {
            changes.push("template-revised".into());
        }
    }
    changes
}

/// Concise human explanation; the JSON form carries the same decision.
pub fn render(decision: &Decision) -> String {
    let mut out = String::new();
    match decision.outcome {
        Outcome::Selected => {
            let target = decision
                .template
                .clone()
                .or_else(|| {
                    decision
                        .argv_executable
                        .as_ref()
                        .map(|p| format!("argv {p}"))
                })
                .unwrap_or_default();
            out.push_str(&format!("role {}: selected {target}\n", decision.role));
        }
        Outcome::NoEligibleRoute => {
            out.push_str(&format!("role {}: no eligible route\n", decision.role));
        }
    }
    out.push_str(&format!("  reasons: {}\n", decision.reasons.join(", ")));
    if !decision.observations.is_empty() {
        out.push_str(&format!(
            "  observed: {}\n",
            decision.observations.join(", ")
        ));
    }
    if let Some(launch) = &decision.launch {
        out.push_str(&format!(
            "  launch: {} via {} ({}), permission {}, submit {}\n",
            launch.harness,
            launch
                .launch_executable
                .as_deref()
                .or(launch.executable.as_deref())
                .unwrap_or("unresolved"),
            launch.executable_source,
            launch.permission,
            launch.submit.as_deref().unwrap_or("default"),
        ));
    }
    for c in &decision.candidates {
        let status = if c.eligible {
            "eligible".to_string()
        } else {
            c.reasons.join(", ")
        };
        out.push_str(&format!(
            "  {}. {} [quota {}]: {status}\n",
            c.preference,
            c.template,
            quota_label(c.quota)
        ));
        if let Some(allowance) = &c.allowance {
            out.push_str(&format!(
                "     allowance {} ({}) windows {} pool {} applicability {}\n",
                remainder::status_label(allowance.status),
                allowance.account_binding,
                if allowance.windows.is_empty() {
                    "none".into()
                } else {
                    allowance.windows.join("+")
                },
                allowance.pool_key.as_deref().unwrap_or("none"),
                allowance.applicability,
            ));
        }
        if let Some(spend) = &c.spend {
            out.push_str(&format!(
                "     spend {}: paid={}/{} saved-reset={}/{}\n",
                spend_route_label(spend.route),
                serde_json::to_string(&spend.paid_authorization)
                    .expect("enum")
                    .trim_matches('"'),
                serde_json::to_string(&spend.paid_enforcement)
                    .expect("enum")
                    .trim_matches('"'),
                serde_json::to_string(&spend.saved_reset_authorization)
                    .expect("enum")
                    .trim_matches('"'),
                serde_json::to_string(&spend.saved_reset_capability)
                    .expect("enum")
                    .trim_matches('"'),
            ));
        }
    }
    out
}
