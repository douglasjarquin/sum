//! Deterministic selection: precedence, eligibility filtering, then ranking.
//!
//! `decide` only reads its inputs. Explain and select share it, so a preview and a
//! committed selection agree whenever the inspected inputs are unchanged.

use std::collections::{BTreeMap, BTreeSet};
use std::path::{Path, PathBuf};

use serde::{Deserialize, Serialize};

use crate::digest;
use crate::policy::{
    Facts, Fallback, Helpers, PaidSpend, Policy, Quota, QuotaUse, SavedResetCapability,
    SavedResetSpend, SpendAuthorization, SpendEnforcement, UnknownQuota,
};
use crate::remainder::{self, AllowanceAssessment, AllowanceStatus, EvidenceSet, PreciseInstant};
use crate::template::{self, LaunchFacts, PermissionPosture};

pub const DECISION_SCHEMA: &str = "sum-route-decision-v1";

/// What the assignment needs. Task content never enters the selector.
#[derive(Debug, Clone, Default)]
pub struct Request {
    pub role: String,
    pub machine: Option<String>,
    pub project: Option<String>,
    pub context: Option<String>,
    /// Bounded task identity used only for exact task-grant matching.
    pub task_id: Option<String>,
    /// Bounded operation used only for exact task-grant/operation-scope matching.
    pub operation: Option<String>,
    /// Explicit technical enforcement requirements such as `read-only-fs`.
    pub technical_boundaries: BTreeSet<String>,
    /// Unix seconds used to evaluate task-grant expiry; callers normally supply now.
    pub now_unix: Option<u64>,
    /// Trusted working directory the launch will run in.
    pub launch_cwd: Option<PathBuf>,
    /// Explicit redacted account evidence available for exact grant matching.
    pub account_evidence: BTreeSet<String>,
    pub require: BTreeSet<String>,
    pub min_quality: Option<u32>,
    /// The user's current explicit template choice.
    pub pin: Option<String>,
    /// Optional caller preference used only to order already eligible candidates.
    pub prefer_template: Option<String>,
    /// Optional machine affinity used only to order already eligible candidates.
    pub prefer_machine: Option<String>,
    /// Allowance preference used only to order already eligible candidates.
    pub allowance_preference: Option<String>,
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

/// Pre-ranking eligibility state. Missing evidence is distinct from a concrete denial.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Eligibility {
    Eligible,
    Ineligible,
    MissingEvidence,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum AuthorizationSource {
    UserPin,
    HelpersPin,
    StandingPolicy,
    TaskGrant,
    None,
}

/// Non-secret task scope echoed back for audit. Optional fields are absent when
/// they were outside the authorizing grant or standing profile.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct TaskScope {
    pub grant_id: Option<String>,
    pub task_id: Option<String>,
    pub role: String,
    pub project: Option<String>,
    pub operation: Option<String>,
    pub expires_at: Option<u64>,
}

/// Non-secret authorization evidence for a candidate or selected launch.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct AuthorizationAssessment {
    pub source: AuthorizationSource,
    pub policy_revision: Option<String>,
    pub template_revision: Option<String>,
    pub launch_digest: Option<String>,
    pub permission_config_digest: Option<String>,
    pub permission_posture: PermissionPosture,
    /// Presence only: local account/credential references are deliberately redacted.
    pub account_context_redacted: bool,
    /// Non-secret provenance boundary for offline managed-policy evidence.
    #[serde(default)]
    pub managed_policy_scope: Option<String>,
    #[serde(default)]
    pub task_scope: Option<TaskScope>,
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
    pub task_id: Option<String>,
    pub operation: Option<String>,
    #[serde(default)]
    pub technical_boundaries: BTreeSet<String>,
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
    /// Authorization evidence for the selected route, when one was selected.
    #[serde(default)]
    pub authorization: Option<AuthorizationAssessment>,
    pub candidates: Vec<CandidateResult>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct CandidateResult {
    pub template: String,
    pub preference: usize,
    pub eligible: bool,
    #[serde(default = "default_eligibility")]
    pub eligibility: Eligibility,
    #[serde(default)]
    pub authorization: Option<AuthorizationAssessment>,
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

fn default_eligibility() -> Eligibility {
    Eligibility::Ineligible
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
            task_id: request.task_id.clone(),
            operation: request.operation.clone(),
            technical_boundaries: request.technical_boundaries.clone(),
            prefer_template: request.prefer_template.clone(),
            prefer_machine: request.prefer_machine.clone(),
            effective_require: request.require.clone(),
            effective_min_quality: request.min_quality.unwrap_or(0),
            argv_digest: None,
            policy_revision: None,
            facts_revision: None,
            launch: None,
            authorization: None,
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
            task_id: request.task_id.clone(),
            operation: request.operation.clone(),
            technical_boundaries: request.technical_boundaries.clone(),
            prefer_template: request.prefer_template.clone(),
            prefer_machine: request.prefer_machine.clone(),
            effective_require: request.require.clone(),
            effective_min_quality: request.min_quality.unwrap_or(0),
            argv_digest: None,
            policy_revision: inputs.policy.as_ref().map(|(_, rev)| rev.clone()),
            facts_revision: inputs.facts.as_ref().map(|(_, rev)| rev.clone()),
            launch: None,
            authorization: None,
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
        let launch = template::load(inputs.templates_dir, name).and_then(|template| {
            template::inspect_with_cwd_and_enforcement(
                &template,
                request.launch_cwd.as_deref(),
                !request.technical_boundaries.is_empty(),
            )
        });
        let Some(candidate) = policy.templates.get(name) else {
            launches.insert(name.clone(), launch);
            continue;
        };
        if let Ok(facts) = &launch {
            let approved_launch = approved_launch(candidate, facts);
            let capabilities = required
                .iter()
                .all(|capability| candidate.capabilities.contains(*capability))
                && candidate.quality >= floor;
            let grants = task_grants(policy, request);
            let (grant, grant_reasons) =
                task_grant_assessment(&grants, name, candidate, facts, request, None);
            let non_account_grant_failure = grant_reasons
                .iter()
                .any(|reason| reason != "account-unverified");
            let grant_authorized =
                grants.is_empty() || grant.is_some() || !non_account_grant_failure;
            let live_grant_collectible = grants.is_empty()
                || task_grant_live_collectible(&grants, name, candidate, facts, request);
            let unrestricted = restricted(&candidate.machines, &request.machine, "machine")
                .is_none()
                && restricted(&candidate.projects, &request.project, "project").is_none()
                && restricted(&candidate.contexts, &request.context, "context").is_none()
                && operation_restriction(&candidate.operations, &request.operation).is_none()
                && !non_account_grant_failure
                && request
                    .technical_boundaries
                    .iter()
                    .all(|boundary| boundary_problem(facts, boundary).is_none());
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
                && grant_authorized
                && live_grant_collectible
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

/// Builds the strict redacted account attestation expected for one exact launch.
///
/// The attestation carries no secret or raw path. Its digest binds the harness,
/// credential selector context (including credential-home overrides), canonical
/// launch working directory, and the redacted account identity supplied by the
/// verifying authority.
pub fn account_attestation(
    facts: &LaunchFacts,
    launch_cwd: &Path,
    redacted_account: &str,
) -> Option<String> {
    if redacted_account.is_empty() || redacted_account.contains('\0') {
        return None;
    }
    if !remainder::credential_context_launch_bound(&facts.harness, &facts.env_overrides) {
        return None;
    }
    let launch_cwd = std::fs::canonicalize(launch_cwd).ok()?;
    let context = remainder::collection_context_id(
        &facts.harness,
        remainder::remainder_collection_profile(
            &facts.harness,
            facts.credential_profile.as_deref(),
        ),
        &facts.env_overrides,
    );
    let mut canonical = Vec::new();
    digest::append_length_prefixed(&mut canonical, b"sum-route-account-evidence-v1");
    digest::append_length_prefixed(&mut canonical, facts.harness.as_bytes());
    digest::append_length_prefixed(&mut canonical, context.as_bytes());
    digest::append_length_prefixed(&mut canonical, launch_cwd.to_string_lossy().as_bytes());
    digest::append_length_prefixed(&mut canonical, redacted_account.as_bytes());
    let binding = digest::bytes(&canonical);
    let binding = binding.strip_prefix("sha256:").unwrap_or(&binding);
    Some(format!("acct1:{binding}:{redacted_account}"))
}

fn valid_account_attestation(attestation: &str, facts: &LaunchFacts, request: &Request) -> bool {
    let Some(launch_cwd) = request.launch_cwd.as_deref() else {
        return false;
    };
    let mut parts = attestation.splitn(3, ':');
    if parts.next() != Some("acct1") {
        return false;
    }
    let Some(binding) = parts.next() else {
        return false;
    };
    let Some(account) = parts.next() else {
        return false;
    };
    if binding.len() != 64 || !binding.chars().all(|c| c.is_ascii_hexdigit()) {
        return false;
    }
    account_attestation(facts, launch_cwd, account).as_deref() == Some(attestation)
}

fn static_account_context_valid(
    grant: &crate::policy::TaskGrant,
    facts: &LaunchFacts,
    request: &Request,
) -> bool {
    let Some(reference) = grant.account_ref.as_ref() else {
        return true;
    };
    let Some(launch_cwd) = request.launch_cwd.as_deref() else {
        return false;
    };
    let Ok(canonical_cwd) = std::fs::canonicalize(launch_cwd) else {
        return false;
    };
    if !canonical_cwd.is_dir() || !valid_account_attestation(reference, facts, request) {
        return false;
    }
    request.account_evidence.iter().all(|evidence| {
        evidence == reference && valid_account_attestation(evidence, facts, request)
    })
}

/// Whether exact-grant state permits one requested live account refresh.
/// Missing fresh Remainder evidence is collectible; contradictory static
/// corroboration, a missing launch directory, or any other authorization
/// failure cannot be repaired by invoking the provider.
fn task_grant_live_collectible(
    grants: &[&crate::policy::TaskGrant],
    template: &str,
    candidate: &crate::policy::Candidate,
    facts: &LaunchFacts,
    request: &Request,
) -> bool {
    grants
        .iter()
        .copied()
        .filter(|grant| grant.template == template)
        .any(|grant| {
            let mismatches = grant_mismatches(grant, candidate, facts, request, None);
            mismatches
                .iter()
                .all(|reason| reason == "account-unverified")
                && static_account_context_valid(grant, facts, request)
        })
}

/// Structured fixed-helper live-collection eligibility. Selection result
/// markers such as `helpers-pin` are outcomes, not authorization failures.
pub fn fixed_live_collectible(
    request: &Request,
    inputs: &Inputs,
    template: &str,
    facts: &LaunchFacts,
) -> bool {
    let Some((policy, _)) = inputs.policy else {
        return false;
    };
    let Some(candidate) = policy.templates.get(template) else {
        return false;
    };
    let grants = task_grants(policy, request);
    if grants.is_empty() {
        return false;
    }
    if !launch_problems(facts).is_empty() {
        return false;
    }
    if let Some(entry) = inputs
        .helpers
        .and_then(|helpers| helpers.get(&request.role))
        && entry.template.as_deref() == Some(template)
        && let Some(argv) = entry.argv.as_deref()
    {
        let Ok(template_file) = template::load(inputs.templates_dir, template) else {
            return false;
        };
        if template::split_command(&template_file.frontmatter["command"]).unwrap_or_default()
            != argv
        {
            return false;
        }
    }
    if request
        .technical_boundaries
        .iter()
        .any(|boundary| boundary_problem(facts, boundary).is_some())
    {
        return false;
    }
    let problems =
        fixed_template_problems(request, inputs, Source::HelpersPin, false, template, facts);
    if problems.iter().any(|reason| reason != "account-unverified") {
        return false;
    }
    task_grant_live_collectible(&grants, template, candidate, facts, request)
}

fn authorization(
    source: AuthorizationSource,
    policy_revision: Option<String>,
    facts: &LaunchFacts,
    account_context: Option<&String>,
    request: &Request,
    grant: Option<&crate::policy::TaskGrant>,
) -> AuthorizationAssessment {
    AuthorizationAssessment {
        source,
        policy_revision,
        template_revision: Some(facts.template_revision.clone()),
        launch_digest: Some(facts.launch_digest.clone()),
        permission_config_digest: facts.permission_config_digest.clone(),
        permission_posture: facts.permission_posture,
        account_context_redacted: account_context.is_some(),
        managed_policy_scope: facts
            .permission_config_digest
            .as_ref()
            .map(|_| "local-files-only".to_string()),
        task_scope: grant
            .map(|grant| TaskScope {
                grant_id: Some(grant.grant_id.clone()),
                task_id: Some(grant.task_id.clone()),
                role: grant.role.clone(),
                project: grant.project.clone(),
                operation: Some(grant.operation.clone()),
                expires_at: grant.expires_at,
            })
            .or_else(|| {
                (request.task_id.is_some() || request.operation.is_some()).then(|| TaskScope {
                    grant_id: None,
                    task_id: request.task_id.clone(),
                    role: request.role.clone(),
                    project: request.project.clone(),
                    operation: request.operation.clone(),
                    expires_at: None,
                })
            }),
    }
}

fn permission_part_value<'a>(parts: &'a BTreeSet<&str>, key: &str) -> Option<&'a str> {
    parts.iter().find_map(|part| match key {
        "sandbox_mode" => part
            .strip_prefix("sandbox=")
            .or_else(|| part.strip_prefix("config:sandbox_mode=")),
        "approval_policy" => part
            .strip_prefix("ask-for-approval=")
            .or_else(|| part.strip_prefix("config:approval_policy=")),
        "approvals_reviewer" => part.strip_prefix("config:approvals_reviewer="),
        _ => None,
    })
}

fn boundary_problem(facts: &LaunchFacts, boundary: &str) -> Option<&'static str> {
    match boundary {
        "read-only-fs" => {
            let parts: BTreeSet<&str> = facts.effective_permission.split(',').collect();
            if facts.harness != "codex" {
                return Some("technical-boundary-unsupported:read-only-fs");
            }
            if facts.permission_posture == PermissionPosture::Unknown {
                return Some("technical-boundary-unknown:read-only-fs");
            }
            let non_escalating = permission_part_value(&parts, "sandbox_mode") == Some("read-only")
                && permission_part_value(&parts, "approval_policy") == Some("never")
                && permission_part_value(&parts, "approvals_reviewer") == Some("user")
                && !parts.contains("approve-for-me")
                && !parts.contains("dangerously-bypass-approvals-and-sandbox")
                && !facts.exec_rules_present;
            if non_escalating {
                None
            } else {
                Some("technical-boundary-unsupported:read-only-fs")
            }
        }
        _ => Some("technical-boundary-unsupported"),
    }
}

fn eligibility_state(reasons: &[String], permission_evidence_missing: bool) -> Eligibility {
    const MISSING: &[&str] = &[
        "machine-unknown",
        "project-unknown",
        "context-unknown",
        "operation-unknown",
        "concurrency-unknown",
        "task-grant-expiry-unknown",
        "account-unverified",
        "permission-posture-unknown",
        "permission-evidence-missing",
        "task-permission-evidence-missing",
        "permission-config-unreadable",
    ];
    if reasons.is_empty() {
        Eligibility::Eligible
    } else if reasons.iter().all(|reason| {
        MISSING.contains(&reason.as_str())
            || reason.starts_with("technical-boundary-unknown:")
            || (permission_evidence_missing && reason == "permission-unverifiable")
    }) {
        Eligibility::MissingEvidence
    } else {
        Eligibility::Ineligible
    }
}

fn approved_launch(candidate: &crate::policy::Candidate, facts: &LaunchFacts) -> bool {
    let approved = &candidate.approved;
    facts
        .executable
        .as_ref()
        .is_some_and(|executable| *executable == approved.executable)
        && facts.env_wrapper == approved.env_wrapper
        && facts.permission == approved.permission
        && facts.effective_permission
            == *approved
                .effective_permission
                .as_ref()
                .unwrap_or(&approved.permission)
        && facts.permission_config_digest == approved.permission_config_digest
        && approved
            .permission_posture
            .is_none_or(|posture| posture == facts.permission_posture)
        && approved.launch_digest == facts.launch_digest
}

fn operation_restriction(
    allowed: &Option<BTreeSet<String>>,
    actual: &Option<String>,
) -> Option<String> {
    let allowed = allowed.as_ref()?;
    match actual {
        None => Some("operation-unknown".into()),
        Some(operation) if !allowed.contains(operation) => Some("operation-not-allowed".into()),
        Some(_) => None,
    }
}

fn task_grants<'a>(
    policy: &'a crate::policy::Policy,
    request: &Request,
) -> Vec<&'a crate::policy::TaskGrant> {
    let Some(task_id) = &request.task_id else {
        return Vec::new();
    };
    policy
        .task_grants
        .values()
        .filter(|grant| grant.task_id == *task_id && grant.role == request.role)
        .collect()
}

fn fresh_remainder_account(
    inputs: &Inputs,
    facts: &LaunchFacts,
    allowance: Option<&crate::remainder::AllowancePolicy>,
) -> Option<Option<String>> {
    let evidence = inputs.remainder?;
    if !remainder::credential_paths_absolute(&facts.harness, &facts.env_overrides)
        || !remainder::credential_context_launch_bound(&facts.harness, &facts.env_overrides)
    {
        return None;
    }
    let mut env_keys = facts.env_keys.clone();
    for (key, value) in &facts.env_overrides {
        if value.is_none() && !env_keys.contains(key) {
            env_keys.push(key.clone());
        }
    }
    let config_profile = facts.credential_profile.as_deref();
    let profile = remainder::remainder_collection_profile(&facts.harness, config_profile);
    let context = remainder::collection_context_id(&facts.harness, profile, &facts.env_overrides);
    match remainder::verified_fresh_account_for_launch(
        evidence,
        &facts.harness,
        allowance,
        (&env_keys, Some(profile), Some(&context)),
    ) {
        remainder::LaunchAccountEvidence::Absent => None,
        remainder::LaunchAccountEvidence::Unusable => Some(None),
        remainder::LaunchAccountEvidence::Fresh(account) => Some(Some(account)),
    }
}

fn grant_mismatches(
    grant: &crate::policy::TaskGrant,
    candidate: &crate::policy::Candidate,
    facts: &LaunchFacts,
    request: &Request,
    fresh_account: Option<Option<&str>>,
) -> Vec<String> {
    let mut reasons = Vec::new();
    if grant.revoked {
        reasons.push("task-grant-revoked".into());
    }
    match grant.expires_at {
        None => reasons.push("task-grant-expiry-unknown".into()),
        Some(expires_at) => match request.now_unix {
            None => reasons.push("task-grant-expiry-unknown".into()),
            Some(now) if now >= expires_at => reasons.push("task-grant-expired".into()),
            Some(_) => {}
        },
    }
    if grant.template_revision != facts.template_revision {
        reasons.push("task-template-revised".into());
    }
    if grant.launch_digest != facts.launch_digest {
        reasons.push("task-profile-revised".into());
    }
    let permission_evidence_missing = facts.permission_posture == PermissionPosture::Unknown
        && (grant.permission_config_digest.is_some()
            || grant
                .permission_posture
                .is_some_and(|posture| posture != PermissionPosture::Unknown));
    if permission_evidence_missing {
        reasons.push("task-permission-evidence-missing".into());
    } else {
        if grant.permission_config_digest != facts.permission_config_digest {
            reasons.push("task-permission-config-changed".into());
        }
        if grant.effective_permission.as_deref() != Some(facts.effective_permission.as_str()) {
            reasons.push("task-effective-permission-changed".into());
        }
        if grant.permission_posture != Some(facts.permission_posture) {
            reasons.push("task-permission-posture-changed".into());
        }
    }
    if grant.executable.as_ref() != facts.executable.as_ref() {
        reasons.push("task-executable-changed".into());
    }
    if grant.env_wrapper != facts.env_wrapper {
        reasons.push("task-env-wrapper-changed".into());
    }
    if grant.machine != request.machine {
        reasons.push("machine-scope-exceeded".into());
    }
    if grant.context != request.context {
        reasons.push("context-scope-exceeded".into());
    }
    let freshly_verified = fresh_account
        .and_then(|account| account)
        .is_some_and(|account| {
            grant.account_ref.as_deref().is_some_and(|expected| {
                request
                    .launch_cwd
                    .as_deref()
                    .and_then(|cwd| account_attestation(facts, cwd, account))
                    .as_deref()
                    == Some(expected)
            })
        });
    // A copied attestation is only corroborating input. Exact account-bound
    // grants always require fresh verified same-context Remainder evidence, and
    // every supplied static token must be a valid non-contradicting copy of the
    // grant reference for this exact launch.
    let static_corroborated = request.account_evidence.iter().all(|evidence| {
        Some(evidence) == grant.account_ref.as_ref()
            && valid_account_attestation(evidence, facts, request)
    });
    let account_verified = freshly_verified && static_corroborated;
    if !account_verified {
        reasons.push("account-unverified".into());
    }
    if grant.account_context.as_ref() != candidate.account_context.as_ref() {
        reasons.push("account-context-changed".into());
    }
    if grant.project != request.project {
        reasons.push("project-scope-exceeded".into());
    }
    match &request.operation {
        None => reasons.push("operation-unknown".into()),
        Some(operation) if *operation != grant.operation => {
            reasons.push("operation-scope-exceeded".into())
        }
        Some(_) => {}
    }
    reasons
}

fn task_grant_assessment<'a>(
    grants: &[&'a crate::policy::TaskGrant],
    template: &str,
    candidate: &crate::policy::Candidate,
    facts: &LaunchFacts,
    request: &Request,
    fresh_account: Option<Option<&str>>,
) -> (Option<&'a crate::policy::TaskGrant>, Vec<String>) {
    if grants.is_empty() {
        return (None, Vec::new());
    }
    let candidates: Vec<_> = grants
        .iter()
        .copied()
        .filter(|grant| grant.template == template)
        .collect();
    if candidates.is_empty() {
        return (None, vec!["task-grant-required".into()]);
    }
    let mut best: Option<(&crate::policy::TaskGrant, Vec<String>)> = None;
    for grant in candidates {
        let mismatches = grant_mismatches(grant, candidate, facts, request, fresh_account);
        if mismatches.is_empty() {
            return (Some(grant), Vec::new());
        }
        if best
            .as_ref()
            .is_none_or(|(_, old)| mismatches.len() < old.len())
        {
            best = Some((grant, mismatches));
        }
    }
    let (_, reasons) = best.expect("at least one grant for template");
    (None, reasons)
}

fn observe_template(decision: &mut Decision, facts: &LaunchFacts) {
    decision.observations.push(format!(
        "template:{}@{}",
        facts.template,
        digest::short(&facts.template_revision)
    ));
}

fn standing_approval_problems(
    candidate: &crate::policy::Candidate,
    facts: &LaunchFacts,
) -> Vec<String> {
    let approved = &candidate.approved;
    let mut reasons = Vec::new();
    if facts
        .executable
        .as_ref()
        .is_some_and(|executable| *executable != approved.executable)
        || facts.executable.is_none()
    {
        reasons.push("executable-changed".into());
    }
    if facts.env_wrapper != approved.env_wrapper {
        reasons.push("env-wrapper-changed".into());
    }
    if facts.permission != approved.permission {
        reasons.push("permission-changed".into());
    }
    let permission_evidence_missing = facts.permission_posture == PermissionPosture::Unknown
        && (approved.permission_config_digest.is_some()
            || approved.permission_posture == Some(PermissionPosture::Observed));
    if permission_evidence_missing {
        reasons.push("permission-evidence-missing".into());
    } else {
        let approved_effective = approved
            .effective_permission
            .as_ref()
            .unwrap_or(&approved.permission);
        if facts.effective_permission != *approved_effective {
            reasons.push("effective-permission-changed".into());
        }
        if facts.permission_config_digest != approved.permission_config_digest {
            reasons.push("permission-config-changed".into());
        }
        if let Some(posture) = approved.permission_posture
            && facts.permission_posture != posture
        {
            reasons.push("permission-posture-changed".into());
        }
    }
    if approved.launch_digest != facts.launch_digest {
        reasons.push("launch-changed".into());
    }
    reasons
}

fn fixed_template_problems(
    request: &Request,
    inputs: &Inputs,
    source: Source,
    enforce_scoped_authority: bool,
    name: &str,
    facts: &LaunchFacts,
) -> Vec<String> {
    let mut problems = Vec::new();
    let Some((policy, _)) = inputs.policy else {
        return problems;
    };
    let grants = task_grants(policy, request);
    let exact_revoked = grants
        .iter()
        .any(|grant| grant.template == name && grant.revoked);
    if exact_revoked {
        problems.push("task-grant-revoked".into());
    }
    if source != Source::HelpersPin && !enforce_scoped_authority {
        return problems;
    }
    let Some(candidate) = policy.templates.get(name) else {
        if !grants.is_empty() {
            problems.push("task-grant-required".into());
        }
        return problems;
    };
    problems.extend(restricted(&candidate.machines, &request.machine, "machine"));
    problems.extend(restricted(&candidate.projects, &request.project, "project"));
    problems.extend(restricted(&candidate.contexts, &request.context, "context"));
    problems.extend(operation_restriction(
        &candidate.operations,
        &request.operation,
    ));
    if candidate
        .allowance
        .as_ref()
        .and_then(|allowance| allowance.provider.as_deref())
        .is_some_and(|provider| provider != facts.harness)
    {
        problems.push("allowance-provider-foreign".into());
    }
    if !grants.is_empty() {
        // A task grant narrows standing approval; it never widens or bypasses
        // the approved launch facts for a persistent fixed helper default.
        problems.extend(standing_approval_problems(candidate, facts));
        let fresh_account = fresh_remainder_account(inputs, facts, candidate.allowance.as_ref());
        let (_, grant_reasons) = task_grant_assessment(
            &grants,
            name,
            candidate,
            facts,
            request,
            fresh_account.as_ref().map(|account| account.as_deref()),
        );
        problems.extend(grant_reasons);
    }
    problems.sort();
    problems.dedup();
    problems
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
        None => match template::load(inputs.templates_dir, name).and_then(|t| {
            template::inspect_with_cwd_and_enforcement(
                &t,
                request.launch_cwd.as_deref(),
                !request.technical_boundaries.is_empty(),
            )
        }) {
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
    for boundary in &request.technical_boundaries {
        if let Some(problem) = boundary_problem(&facts, boundary) {
            problems.push(problem.into());
        }
    }
    problems.extend(fixed_template_problems(
        request,
        inputs,
        source,
        recovery_filter.is_some(),
        name,
        &facts,
    ));
    problems.sort();
    problems.dedup();
    let mut candidate_account = None;
    let mut matching_grant = None;
    if let Some((policy, _)) = inputs.policy
        && let Some(candidate) = policy.templates.get(name)
    {
        let grants = task_grants(policy, request);
        let fresh_account = fresh_remainder_account(inputs, &facts, candidate.allowance.as_ref());
        let (grant, grant_reasons) = task_grant_assessment(
            &grants,
            name,
            candidate,
            &facts,
            request,
            fresh_account.as_ref().map(|account| account.as_deref()),
        );
        if recovery_filter.is_some() {
            problems.extend(grant_reasons);
            problems.sort();
            problems.dedup();
        }
        candidate_account = candidate.account_context.as_ref();
        matching_grant = grant;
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
    let authorization_record = authorization(
        match source {
            Source::UserPin => AuthorizationSource::UserPin,
            _ => AuthorizationSource::HelpersPin,
        },
        inputs.policy.as_ref().map(|(_, rev)| rev.clone()),
        &facts,
        candidate_account,
        request,
        matching_grant,
    );
    if recovery_filter.is_some() {
        let allowance = fixed_allowance_assessment(inputs, &facts, request, FixedLaunchKind::Named);
        decision.candidates.push(CandidateResult {
            template: name.to_string(),
            preference: 1,
            eligible: problems.is_empty(),
            eligibility: eligibility_state(
                &problems,
                facts.permission_posture == PermissionPosture::Unknown,
            ),
            authorization: Some(authorization_record.clone()),
            quota: fixed_effective_quota(inputs, &facts.template, allowance.as_ref()),
            allowance: allowance.clone(),
            spend: fixed_spend_decision(inputs, &facts, allowance.as_ref(), FixedLaunchKind::Named),
            reasons: problems.clone(),
        });
    }
    decision.authorization = Some(authorization_record);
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
        None => template::inspect_argv_with_cwd_and_enforcement(
            "argv",
            &revision,
            &revision,
            argv,
            None,
            request.launch_cwd.as_deref(),
            !request.technical_boundaries.is_empty(),
        ),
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
    let authorization_record = authorization(
        AuthorizationSource::HelpersPin,
        inputs.policy.as_ref().map(|(_, rev)| rev.clone()),
        &facts,
        None,
        request,
        None,
    );
    for boundary in &request.technical_boundaries {
        if let Some(problem) = boundary_problem(&facts, boundary) {
            problems.push(problem.into());
        }
    }
    if let Some((policy, _)) = inputs.policy
        && !task_grants(policy, request).is_empty()
    {
        problems.push("task-grant-required".into());
    }
    problems.sort();
    problems.dedup();
    if recovery_filter.is_some() {
        let allowance =
            fixed_allowance_assessment(inputs, &facts, request, FixedLaunchKind::ArgvOnly);
        decision.candidates.push(CandidateResult {
            template: facts.template.clone(),
            preference: 1,
            eligible: problems.is_empty(),
            eligibility: eligibility_state(
                &problems,
                facts.permission_posture == PermissionPosture::Unknown,
            ),
            authorization: Some(authorization_record.clone()),
            quota: effective_quota_with_allowance(
                crate::policy::Quota::Unknown,
                allowance.as_ref(),
            ),
            allowance,
            spend: None,
            reasons: problems.clone(),
        });
    }
    decision.authorization = Some(authorization_record);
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
                eligibility: Eligibility::Ineligible,
                authorization: None,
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
                template::load(inputs.templates_dir, name).and_then(|t| {
                    template::inspect_with_cwd_and_enforcement(
                        &t,
                        request.launch_cwd.as_deref(),
                        !request.technical_boundaries.is_empty(),
                    )
                })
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
                let permission_evidence_missing = facts.permission_posture
                    == PermissionPosture::Unknown
                    && (approved.permission_config_digest.is_some()
                        || approved.permission_posture == Some(PermissionPosture::Observed));
                if permission_evidence_missing {
                    reasons.push("permission-evidence-missing".into());
                } else {
                    let approved_effective = approved
                        .effective_permission
                        .as_ref()
                        .unwrap_or(&approved.permission);
                    if facts.effective_permission != *approved_effective
                        && (approved.effective_permission.is_some()
                            || facts.permission == approved.permission)
                    {
                        reasons.push("effective-permission-changed".into());
                    }
                    if facts.permission_config_digest != approved.permission_config_digest {
                        reasons.push("permission-config-changed".into());
                    }
                    if let Some(posture) = approved.permission_posture
                        && facts.permission_posture != posture
                    {
                        reasons.push("permission-posture-changed".into());
                    }
                }
                for boundary in &request.technical_boundaries {
                    if let Some(problem) = boundary_problem(facts, boundary) {
                        reasons.push(problem.into());
                    }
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
        reasons.extend(operation_restriction(
            &candidate.operations,
            &request.operation,
        ));
        let grants = task_grants(policy, request);
        let (matching_grant, grant_reasons) = match &launch {
            Ok(facts) => {
                let fresh_account =
                    fresh_remainder_account(inputs, facts, candidate.allowance.as_ref());
                task_grant_assessment(
                    &grants,
                    name,
                    candidate,
                    facts,
                    request,
                    fresh_account.as_ref().map(|account| account.as_deref()),
                )
            }
            Err(_) if grants.is_empty() => (None, Vec::new()),
            Err(_) => (None, vec!["task-grant-evidence-missing".into()]),
        };
        reasons.extend(grant_reasons);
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
            let config_profile = facts.and_then(|facts| facts.credential_profile.as_deref());
            let profile = remainder::remainder_collection_profile(&harness, config_profile);
            let context = facts.map(|facts| {
                remainder::collection_context_id(&harness, profile, &facts.env_overrides)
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
                (&env_keys, Some(profile), context.as_deref()),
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
        let permission_evidence_missing = launch
            .as_ref()
            .ok()
            .is_some_and(|facts| facts.permission_posture == PermissionPosture::Unknown);
        let eligibility = eligibility_state(&reasons, permission_evidence_missing);
        let authorization_record = launch.as_ref().ok().map(|facts| {
            authorization(
                if matching_grant.is_some() {
                    AuthorizationSource::TaskGrant
                } else if grants.is_empty() {
                    AuthorizationSource::StandingPolicy
                } else {
                    AuthorizationSource::None
                },
                inputs.policy.as_ref().map(|(_, rev)| rev.clone()),
                facts,
                candidate.account_context.as_ref(),
                request,
                matching_grant,
            )
        });
        decision.candidates.push(CandidateResult {
            template: name.clone(),
            preference: index + 1,
            eligible: reasons.is_empty(),
            eligibility,
            authorization: authorization_record,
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
    let allowance_preferred = |i: usize| match request.allowance_preference.as_deref() {
        Some("balance-included-capacity") => decision.candidates[i]
            .spend
            .as_ref()
            .is_some_and(|spend| matches!(spend.route, SpendRoute::IncludedAllowance)),
        Some("use-before-reset") => {
            decision.candidates[i]
                .spend
                .as_ref()
                .is_some_and(|spend| matches!(spend.route, SpendRoute::IncludedAllowance))
                && decision.candidates[i]
                    .allowance
                    .as_ref()
                    .is_some_and(|assessment| assessment.reset_at.is_some())
        }
        _ => false,
    };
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
    // Numeric constraint details are meaningful only inside one unit. When
    // eligible evidence mixes units or incomparable pools, explicit caller
    // preference and configured preference are the only safe tie-breaks.
    let comparable_units = {
        let units: BTreeSet<_> = eligible
            .iter()
            .filter_map(|&i| {
                decision.candidates[i]
                    .allowance
                    .as_ref()
                    .and_then(|assessment| assessment.unit.clone())
            })
            .collect::<BTreeSet<_>>();
        units.len() <= 1
    };
    let ranking_key = |i: usize, use_allowance: bool| {
        let candidate = &decision.candidates[i];
        let allowance = allowance_rank(candidate);
        let pre_hint = pre_hint_rank(i);
        let allowance_term = if use_allowance {
            !allowance_preferred(i)
        } else {
            false
        };
        if remainder_ranking && comparable_units {
            (
                pre_hint.0,
                pre_hint.1,
                !preferred(i),
                allowance_term,
                allowance.2.clone(),
                allowance.3.clone(),
                allowance.4,
                allowance.5,
                tier(candidate.quota),
                i,
            )
        } else if remainder_ranking {
            (
                pre_hint.0,
                pre_hint.1,
                !preferred(i),
                allowance_term,
                String::new(),
                String::new(),
                0,
                1_000_000_000,
                tier(candidate.quota),
                i,
            )
        } else {
            (
                tier(candidate.quota),
                0,
                !preferred(i),
                allowance_term,
                String::new(),
                String::new(),
                0,
                0,
                tier(candidate.quota),
                i,
            )
        }
    };
    eligible.sort_by_key(|&i| ranking_key(i, true));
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
    let mut without_preference = eligible.clone();
    without_preference.sort_by_key(|&i| ranking_key(i, false));
    if without_preference.first().copied() != Some(winner) {
        reasons.push("allowance-preference".to_string());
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
    let selected_authorization = chosen.authorization.clone();
    observe_template(&mut decision, &facts);
    decision.authorization = selected_authorization;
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
    if facts.permission_posture == PermissionPosture::Unknown
        || facts.effective_permission == "inherited"
    {
        return true;
    }
    let parts: BTreeSet<&str> = facts.effective_permission.split(',').collect();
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
    if previous.technical_boundaries != current.technical_boundaries {
        changes.push("technical-boundaries-changed".into());
    }
    if previous.task_id != current.task_id || previous.operation != current.operation {
        changes.push("task-scope-changed".into());
    }
    let authorization_changed = match (&previous.authorization, &current.authorization) {
        (None, None) => false,
        (None, Some(_)) | (Some(_), None) => true,
        (Some(before), Some(after)) => {
            before.source != after.source
                || before.permission_posture != after.permission_posture
                || before.permission_config_digest != after.permission_config_digest
                || before.task_scope != after.task_scope
                || before.account_context_redacted != after.account_context_redacted
        }
    };
    if authorization_changed {
        changes.push("authorization-changed".into());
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
        } else if before.effective_permission != after.effective_permission
            || before.permission_posture != after.permission_posture
            || before.permission_config_digest != after.permission_config_digest
        {
            changes.push("permission-changed".into());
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
