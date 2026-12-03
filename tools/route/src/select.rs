//! Deterministic selection: precedence, eligibility filtering, then ranking.
//!
//! `decide` only reads its inputs. Explain and select share it, so a preview and a
//! committed selection agree whenever the inspected inputs are unchanged.

use std::collections::BTreeSet;
use std::path::Path;

use serde::{Deserialize, Serialize};

use crate::digest;
use crate::policy::{Facts, Fallback, Helpers, Policy, Quota, QuotaUse, UnknownQuota};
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

pub struct Inputs<'a> {
    pub policy: Option<(&'a Policy, String)>,
    pub helpers: Option<&'a Helpers>,
    pub facts: Option<(&'a Facts, String)>,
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

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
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

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct CandidateResult {
    pub template: String,
    pub preference: usize,
    pub eligible: bool,
    pub quota: Quota,
    pub reasons: Vec<String>,
}

impl Decision {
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
        return pinned(request, inputs, Source::UserPin, pin, None);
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
                entry.argv.as_deref(),
            );
        }
        if let Some(argv) = &entry.argv {
            return argv_pin(request, inputs, argv);
        }
        if !entry.auto {
            return Decision::new(request, inputs, Source::None)
                .refuse(&["automatic-selection-disabled"]);
        }
    }
    by_policy(request, inputs)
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
) -> Decision {
    let mut decision = Decision::new(request, inputs, source);
    decision.requested_pin = Some(name.to_string());
    let label = match source {
        Source::UserPin => "user-pin",
        _ => "helpers-pin",
    };
    let loaded = template::load(inputs.templates_dir, name)
        .and_then(|t| template::inspect(&t).map(|f| (t, f)));
    let (tpl, facts) = match loaded {
        Ok(found) => found,
        Err(err) => return decision.refuse(&["pinned-template-unavailable", err.code()]),
    };
    observe_template(&mut decision, &facts);
    let mut problems = launch_problems(&facts);
    if let Some(argv) = argv {
        let command = template::split_command(&tpl.frontmatter["command"]).unwrap_or_default();
        if command != argv {
            problems.push("helpers-argv-mismatch".into());
        }
    }
    decision.template = Some(name.to_string());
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

fn argv_pin(request: &Request, inputs: &Inputs, argv: &[String]) -> Decision {
    let mut decision = Decision::new(request, inputs, Source::HelpersPin);
    let mut canonical = Vec::new();
    digest::append_length_prefixed(&mut canonical, b"sum-route-argv-v2");
    for part in argv {
        digest::append_length_prefixed(&mut canonical, part.as_bytes());
    }
    let revision = digest::bytes(&canonical);
    decision.argv_digest = Some(revision.clone());
    let inspected = template::inspect_argv("argv", &revision, &revision, argv, None);
    let facts = match inspected {
        Ok(facts) => facts,
        Err(err) => return decision.refuse(&["pinned-argv-unavailable", err.code()]),
    };
    decision.argv_executable = Some(facts.executable_spec.clone());
    decision
        .observations
        .push(format!("argv@{}", digest::short(&facts.template_revision)));
    let problems = launch_problems(&facts);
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

fn by_policy(request: &Request, inputs: &Inputs) -> Decision {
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

        let launch = template::load(inputs.templates_dir, name).and_then(|t| template::inspect(&t));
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
        match observed.quota {
            Quota::Exhausted => reasons.push("quota-exhausted".into()),
            Quota::Unknown if rule.unknown_quota == UnknownQuota::Deny => {
                reasons.push("quota-unknown-denied".into());
            }
            _ => {}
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
            quota: observed.quota,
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
    eligible.sort_by_key(|&i| (tier(decision.candidates[i].quota), !preferred(i), i));
    let Some(&winner) = eligible.first() else {
        return decision.refuse(&["no-eligible-candidate"]);
    };

    let chosen = &decision.candidates[winner];
    let mut reasons = vec![
        "policy".to_string(),
        format!("preference-{}", chosen.preference),
    ];
    if winner > 0 {
        reasons.push(
            if preferred(winner)
                && decision.candidates[..winner]
                    .iter()
                    .any(|c| c.eligible && tier(c.quota) == tier(chosen.quota))
            {
                "caller-preference".to_string()
            } else if decision.candidates[..winner].iter().any(|c| c.eligible) {
                "headroom".to_string()
            } else {
                "fallback".to_string()
            },
        );
    }
    reasons.push(format!("quota-{}", quota_label(chosen.quota)));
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
    }
    out
}
