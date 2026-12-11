//! `sum-route`: short-lived, read-only command interface over the routing library.

use std::collections::{BTreeMap, BTreeSet};
use std::fs::OpenOptions;
use std::io::Read;
use std::path::PathBuf;
use std::process::ExitCode;

use sum_route::admission::{
    Estimate, Limits, MAX_RESERVATION_RECORD_BYTES, Reservation, ReservationState, ReserveRequest,
    Store,
};
use sum_route::digest;
use sum_route::policy::{self, Facts, Policy};
use sum_route::recovery;
use sum_route::remainder;
use sum_route::select::{self, Decision, Inputs, Outcome, Request};
use sum_route::template;

type CredentialOverrides = Vec<(String, Option<String>)>;

const MAX_INPUT_BYTES: usize = 16 * 1024 * 1024;

const USAGE: &str = "\
usage:
  sum-route inspect <template> [--templates-dir DIR] [--private-command]
  sum-route explain --role ROLE [options] [--json]
  sum-route select  --role ROLE [options] [--previous DECISION.json]
  sum-route reserve --coordination-dir DIR [--policy PATH] --task-id ID --assignment-id ID --role ROLE [--template TEMPLATE] [--fixed-command] --policy-revision REV --template-revision REV [--pool-key KEY ...] [--template-limit N] [--total-limit N] [--repository NAME --repository-limit N] [--pool-limit N] [--checkout PATH [--checkout-limit N]]
  sum-route commit --coordination-dir DIR --reservation-id ID --policy-revision REV --template-revision REV [--policy PATH] [--expect-dispatch-id ATTEMPT] [limits]
  sum-route release --coordination-dir DIR --reservation-id ID --expect-state reserved|active|uncertain|settled|failed|released [--expect-assignment-id ID --expect-role ROLE --expect-template TEMPLATE [--expect-task-id ID]]
  sum-route reconcile --coordination-dir DIR --reservation-id ID --evidence live|settled|failed|uncertain [--policy PATH] [--expect-dispatch-id ATTEMPT] [--template-revision REV]
  sum-route qualify-reservation --coordination-dir DIR --reservation-id ID --policy PATH [--template-revision REV]
  sum-route reservations --coordination-dir DIR [--reservation-id ID] [--task-id ID] [--assignment-id ID] [--state STATE] [--limit N] [--after ID]
  sum-route check-reservations --coordination-dir DIR
  sum-route recover --input FILE|-
  sum-route contract

options:
  --policy FILE        private routing policy (version 1)
  --helpers FILE       factory helpers.json; fixed entries stay pins, {\"auto\": true} opts in
  --facts FILE         normalized capacity facts (version 1); absent means unknown
  --remainder-file FILE pre-captured Remainder JSON v1/v2 observation(s); repeatable
  --remainder-live PROVIDER collect one bounded one-shot codex, grok, or devin observation; repeatable
  --remainder-bin FILE  Remainder executable for --remainder-live (default: remainder)
  --pin TEMPLATE       the user's current explicit choice; overrides policy and helpers
  --prefer-template T  prefer an already eligible template as a tie-breaker only
  --prefer-machine M   prefer already eligible candidates restricted to M as a tie-breaker only
  --machine NAME       verified local hostname the launch will run on; remote names are refused
  --project NAME       target project/repository, for project-restricted candidates
  --context NAME       launch context, for example work or factory
  --task-id ID         bounded task identity for exact task-grant matching
  --launch-cwd DIR      trusted working directory used for inherited config inspection
  --account-evidence REF redacted launch account evidence for exact grant matching (repeatable)
  --operation NAME     bounded operation for exact task-grant/operation matching
  --require-technical-boundary B
                        require enforcement boundary B, for example read-only-fs (repeatable)
  --require CAP        required capability (repeatable)
  --min-quality N      quality floor for this assignment
  --templates-dir DIR  HC template directory (default: herdr-core config templates)

explain and select only read their inputs. The reservation subcommands maintain
caller-owned local admission files only when explicitly used. explain and select return
the same decision; select prints the JSON record for the task note. Exit 0 selected,
3 no eligible route, 2 invalid input.

recover evaluates a frozen recovery input without mutation and prints JSON.
Its exits are 0 select, 3 wait, 4 blocked, 5 reconciliation required, 2 invalid input.";

struct Args {
    command: String,
    template: Option<String>,
    request: Request,
    policy: Option<PathBuf>,
    helpers: Option<PathBuf>,
    facts: Option<PathBuf>,
    remainder_files: Vec<PathBuf>,
    remainder_live: Vec<String>,
    remainder_bin: PathBuf,
    previous: Option<PathBuf>,
    templates_dir: Option<PathBuf>,
    json: bool,
    private_command: bool,
}

fn valid_allowance_preference(value: String) -> Result<String, String> {
    match value.as_str() {
        "balance-included-capacity" | "use-before-reset" => Ok(value),
        _ => Err("invalid --allowance-preference".into()),
    }
}

fn parse_args(raw: Vec<String>) -> Result<Option<Args>, String> {
    let mut it = raw.into_iter();
    let command = it.next().ok_or("missing command")?;
    if command == "-h" || command == "--help" {
        return Ok(None);
    }
    if !matches!(command.as_str(), "inspect" | "explain" | "select") {
        return Err(format!("unknown command {command}"));
    }
    let mut args = Args {
        command,
        template: None,
        request: Request::default(),
        policy: None,
        helpers: None,
        facts: None,
        remainder_files: Vec::new(),
        remainder_live: Vec::new(),
        remainder_bin: "remainder".into(),
        previous: None,
        templates_dir: None,
        json: false,
        private_command: false,
    };
    let mut require = BTreeSet::new();
    let mut technical_boundaries = BTreeSet::new();
    let mut end_of_options = false;
    while let Some(flag) = it.next() {
        if end_of_options {
            if args.command == "inspect" && args.template.is_none() {
                args.template = Some(flag);
                continue;
            }
            return Err(format!("unexpected argument {flag}"));
        }
        if flag == "--" {
            end_of_options = true;
            continue;
        }
        if flag == "-h" || flag == "--help" {
            return Ok(None);
        }
        let mut value = |name: &str| it.next().ok_or(format!("{name} needs a value"));
        match flag.as_str() {
            "--role" => args.request.role = value("--role")?,
            "--policy" => args.policy = Some(value("--policy")?.into()),
            "--helpers" => args.helpers = Some(value("--helpers")?.into()),
            "--facts" => args.facts = Some(value("--facts")?.into()),
            "--remainder-file" => args.remainder_files.push(value("--remainder-file")?.into()),
            "--remainder-live" => args.remainder_live.push(value("--remainder-live")?),
            "--remainder-bin" => args.remainder_bin = value("--remainder-bin")?.into(),
            "--previous" if args.command == "select" => {
                args.previous = Some(value("--previous")?.into())
            }
            "--pin" => args.request.pin = Some(value("--pin")?),
            "--prefer-template" => args.request.prefer_template = Some(value("--prefer-template")?),
            "--allowance-preference" => {
                args.request.allowance_preference = Some(valid_allowance_preference(value(
                    "--allowance-preference",
                )?)?)
            }
            "--prefer-machine" => args.request.prefer_machine = Some(value("--prefer-machine")?),
            "--machine" => args.request.machine = Some(value("--machine")?),
            "--project" => args.request.project = Some(value("--project")?),
            "--context" => args.request.context = Some(value("--context")?),
            "--task-id" => args.request.task_id = Some(value("--task-id")?),
            "--launch-cwd" => args.request.launch_cwd = Some(value("--launch-cwd")?.into()),
            "--account-evidence" => {
                args.request
                    .account_evidence
                    .insert(value("--account-evidence")?);
            }
            "--operation" => args.request.operation = Some(value("--operation")?),
            "--require-technical-boundary" => {
                technical_boundaries.insert(value("--require-technical-boundary")?);
            }
            "--require" => {
                require.insert(value("--require")?);
            }
            "--min-quality" => {
                let raw = value("--min-quality")?;
                args.request.min_quality = Some(
                    raw.parse()
                        .map_err(|_| format!("invalid --min-quality {raw}"))?,
                );
            }
            "--templates-dir" => args.templates_dir = Some(value("--templates-dir")?.into()),
            "--json" if args.command == "explain" => args.json = true,
            "--private-command" if args.command == "inspect" => args.private_command = true,
            other
                if args.command == "inspect"
                    && args.template.is_none()
                    && !other.starts_with('-') =>
            {
                args.template = Some(other.to_string());
            }
            other => return Err(format!("unexpected argument {other}")),
        }
    }
    args.request.require = require;
    args.request.technical_boundaries = technical_boundaries;
    match args.command.as_str() {
        "inspect" if args.template.is_none() => Err("inspect needs a template name".into()),
        "explain" | "select" if args.request.role.is_empty() => Err("--role is required".into()),
        _ => Ok(Some(args)),
    }
}

fn read_io(path: &PathBuf) -> std::io::Result<Vec<u8>> {
    let mut options = OpenOptions::new();
    options.read(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        options.custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK | libc::O_NOCTTY);
    }
    let file = options.open(path)?;
    let metadata = file.metadata()?;
    if !metadata.file_type().is_file() {
        return Err(std::io::Error::new(
            std::io::ErrorKind::InvalidInput,
            "not a regular file",
        ));
    }
    let mut bytes = Vec::new();
    file.take(MAX_INPUT_BYTES as u64 + 1)
        .read_to_end(&mut bytes)?;
    if bytes.len() > MAX_INPUT_BYTES {
        return Err(std::io::Error::new(
            std::io::ErrorKind::InvalidData,
            format!("input exceeds {MAX_INPUT_BYTES} bytes"),
        ));
    }
    Ok(bytes)
}

fn read(path: &PathBuf) -> Result<Vec<u8>, String> {
    read_io(path).map_err(|e| format!("{}: {e}", path.display()))
}

fn exact_grant_consumes_remainder(request: &Request, policy: &Policy, template: &str) -> bool {
    let Some(task_id) = request.task_id.as_deref() else {
        return false;
    };
    policy.task_grants.values().any(|grant| {
        grant.task_id == task_id
            && grant.role == request.role
            && grant.template == template
            && grant.account_ref.is_some()
    })
}

fn explicit_pin_consumes_remainder(request: &Request, policy: &Policy) -> bool {
    request
        .pin
        .as_deref()
        .is_some_and(|pin| exact_grant_consumes_remainder(request, policy, pin))
}

fn local_machine() -> Option<String> {
    for program in ["/bin/hostname", "/usr/bin/hostname"] {
        if let Ok(output) = std::process::Command::new(program).output()
            && output.status.success()
        {
            let name = String::from_utf8_lossy(&output.stdout).trim().to_string();
            if !name.is_empty() {
                return Some(name);
            }
        }
    }
    None
}

fn argv_revision(argv: &[String]) -> String {
    let mut canonical = Vec::new();
    digest::append_length_prefixed(&mut canonical, b"sum-route-argv-v2");
    for part in argv {
        digest::append_length_prefixed(&mut canonical, part.as_bytes());
    }
    digest::bytes(&canonical)
}

fn fixed_launch_facts(
    args: &Args,
    templates_dir: &std::path::Path,
    helpers: Option<&policy::Helpers>,
) -> Option<template::LaunchFacts> {
    let launch_cwd = args.request.launch_cwd.as_deref();
    let enforce = !args.request.technical_boundaries.is_empty();
    if let Some(pin) = &args.request.pin {
        return template::load(templates_dir, pin)
            .and_then(|template| {
                template::inspect_with_cwd_and_enforcement(&template, launch_cwd, enforce)
            })
            .ok();
    }
    let entry = helpers?.get(&args.request.role)?;
    if let Some(name) = &entry.template {
        return template::load(templates_dir, name)
            .and_then(|template| {
                template::inspect_with_cwd_and_enforcement(&template, launch_cwd, enforce)
            })
            .ok();
    }
    let argv = entry.argv.as_ref()?;
    let revision = argv_revision(argv);
    template::inspect_argv_with_cwd_and_enforcement(
        "argv", &revision, &revision, argv, None, launch_cwd, enforce,
    )
    .ok()
}

fn fixed_permanently_ineligible(
    args: &Args,
    helpers: Option<&policy::Helpers>,
    policy: Option<&Policy>,
    capacity_facts: Option<&Facts>,
    facts: &template::LaunchFacts,
    recovery_filter: Option<&select::SelectionFilter>,
    inspected_machine: Option<&str>,
) -> bool {
    if facts.executable.is_none() || (facts.harness == "codex" && !facts.no_daemon) {
        return true;
    }
    if inspected_machine.is_none_or(|local| args.request.machine.as_deref() != Some(local)) {
        return true;
    }
    if let Some(authority) = recovery_filter.and_then(|filter| filter.authority.as_ref()) {
        if !authority.allowed_permissions.is_empty()
            && !authority.allowed_permissions.contains(&facts.permission)
        {
            return true;
        }
        if !authority.allowed_contexts.is_empty()
            && args
                .request
                .context
                .as_ref()
                .is_none_or(|context| !authority.allowed_contexts.contains(context))
        {
            return true;
        }
    }
    let helper_entry = helpers.and_then(|helpers| helpers.get(&args.request.role));
    let argv_only = args.request.pin.is_none()
        && helper_entry.is_some_and(|entry| entry.template.is_none() && entry.argv.is_some());
    if !argv_only
        && let Some(policy) = policy
        && let Some(candidate) = policy.templates.get(&facts.template)
    {
        if let Some(limit) = candidate.max_concurrent {
            let observed = capacity_facts
                .and_then(|observed_facts| observed_facts.templates.get(&facts.template))
                .cloned()
                .unwrap_or_default();
            match observed.active {
                _ if limit == 0 => return true,
                Some(active) if active >= limit => return true,
                None => return true,
                _ => {}
            }
        }
        let approved = &candidate.approved;
        if facts.executable.as_ref() != Some(&approved.executable)
            || facts.env_wrapper != approved.env_wrapper
            || facts.permission != approved.permission
            || Some(&facts.effective_permission) != approved.effective_permission.as_ref()
            || facts.permission_posture
                != approved
                    .permission_posture
                    .unwrap_or(template::PermissionPosture::Requested)
            || facts.permission_config_digest != approved.permission_config_digest
            || facts.launch_digest != approved.launch_digest
        {
            return true;
        }
        if let Some(rule) = policy.roles.get(&args.request.role) {
            let floor = rule.min_quality.max(args.request.min_quality.unwrap_or(0));
            if candidate.quality < floor
                || rule
                    .require
                    .iter()
                    .chain(&args.request.require)
                    .any(|required| !candidate.capabilities.contains(required))
            {
                return true;
            }
        }
        let restricted = |allowed: &Option<BTreeSet<String>>, actual: &Option<String>| {
            allowed
                .as_ref()
                .is_some_and(|allowed| actual.as_ref().is_none_or(|value| !allowed.contains(value)))
        };
        if restricted(&candidate.machines, &args.request.machine)
            || restricted(&candidate.projects, &args.request.project)
            || restricted(&candidate.contexts, &args.request.context)
        {
            return true;
        }
    }
    let configured_provider = if argv_only {
        helper_entry.and_then(|entry| entry.allowance.as_ref())
    } else {
        policy.and_then(|policy| {
            policy
                .templates
                .get(&facts.template)
                .and_then(|candidate| candidate.allowance.as_ref())
        })
    }
    .and_then(|allowance| allowance.provider.as_deref());
    if configured_provider.is_some_and(|provider| provider != facts.harness) {
        return true;
    }
    if !argv_only
        && let Some(entry) = helper_entry
        && entry.template.as_deref() == Some(facts.template.as_str())
        && let Some(argv) = &entry.argv
        && facts.command_argv != *argv
    {
        return true;
    }
    false
}

fn compute_decision(
    args: &Args,
    recovery_filter: Option<&select::SelectionFilter>,
) -> Result<Decision, String> {
    let inspected_machine = local_machine();
    compute_decision_with_machine(args, recovery_filter, inspected_machine.as_deref())
}

fn compute_decision_with_machine(
    args: &Args,
    recovery_filter: Option<&select::SelectionFilter>,
    inspected_machine: Option<&str>,
) -> Result<Decision, String> {
    let inspected_machine = inspected_machine.map(str::to_string);
    let normalized_args = if (args.request.machine.is_none() && inspected_machine.is_some())
        || args.request.now_unix.is_none()
    {
        let mut normalized = clone_args(args);
        if normalized.request.machine.is_none() {
            normalized.request.machine = inspected_machine.clone();
        }
        normalized.request.now_unix = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .ok()
            .map(|duration| duration.as_secs());
        Some(normalized)
    } else {
        None
    };
    let args = normalized_args.as_ref().unwrap_or(args);
    let templates_dir = args
        .templates_dir
        .clone()
        .or_else(template::default_dir)
        .ok_or("cannot locate the HC template directory; pass --templates-dir")?;
    // Lower-priority automatic inputs are read only when automatic selection is
    // actually reachable. A malformed routing policy or facts file must not
    // disable a higher-precedence explicit pin or fixed helper entry.
    let helpers = if args.request.pin.is_some() {
        // An ordinary explicit pin is higher precedence than helpers.json. Do
        // not even read the lower-precedence file, so a missing, malformed, or
        // mismatched helper cannot invalidate the explicit choice.
        None
    } else {
        match &args.helpers {
            Some(path) => {
                let document = policy::HelpersDocument::parse(&read(path)?)?;
                let entry = document.helper_for_role(&args.request.role)?;
                let mut helpers = BTreeMap::new();
                if let Some(entry) = entry {
                    helpers.insert(args.request.role.clone(), entry);
                }
                Some(helpers)
            }
            None => None,
        }
    };
    let fixed_helper = args.request.pin.is_none()
        && args.helpers.is_some()
        && helpers
            .as_ref()
            .and_then(|helpers| helpers.get(&args.request.role))
            .is_some_and(|entry| !entry.auto);
    let automatic = if args.request.pin.is_some() {
        false
    } else if args.helpers.is_some() {
        helpers
            .as_ref()
            .and_then(|helpers| helpers.get(&args.request.role))
            .is_some_and(|entry| entry.auto)
    } else {
        true
    };
    let policy = match &args.policy {
        Some(path) => {
            let bytes = match read(path) {
                Ok(bytes) => bytes,
                // Outside recovery, a genuine current-turn user pin outranks optional
                // lower-priority automatic inputs. Persistent fixed helpers and every
                // recovery pin remain constrained by the enrolled policy file, so
                // their missing input fails closed.
                Err(err) if args.request.pin.is_some() => {
                    if recovery_filter.is_some() {
                        return Err(err);
                    }
                    Vec::new()
                }
                Err(err) => return Err(format!("{}: {err}", path.display())),
            };
            if bytes.is_empty() && args.request.pin.is_some() {
                None
            } else {
                match Policy::parse(&bytes) {
                    Ok(parsed) => Some((parsed, digest::bytes(&bytes))),
                    // Fixed helpers and recovery pins are still constrained by scoped
                    // policy and exact task grants, so malformed policy can never be
                    // discarded on those paths. Only an ordinary explicit user pin
                    // outranks malformed automatic input.
                    Err(err) if automatic || fixed_helper || recovery_filter.is_some() => {
                        return Err(err);
                    }
                    Err(_) => None,
                }
            }
        }
        None => None,
    };
    let inspect_policy = automatic || recovery_filter.is_some();
    let facts = if inspect_policy {
        match &args.facts {
            Some(path) => match read_io(path) {
                Ok(bytes) => Some((Facts::parse(&bytes)?, digest::bytes(&bytes))),
                // The documented capacity contract treats a missing facts file as unknown,
                // not invalid input. Other read failures remain configuration errors.
                Err(err) if err.kind() == std::io::ErrorKind::NotFound => None,
                Err(err) => return Err(format!("{}: {err}", path.display())),
            },
            None => None,
        }
    } else {
        None
    };
    let capacity_facts = facts.as_ref().map(|(facts, _)| facts);
    let _previous: Option<Decision> = match &args.previous {
        Some(path) => Some(
            serde_json::from_slice(&read(path)?).map_err(|e| format!("{}: {e}", path.display()))?,
        ),
        None => None,
    };
    let pin_needs_remainder = policy
        .as_ref()
        .is_some_and(|(policy, _)| explicit_pin_consumes_remainder(&args.request, policy));
    let fixed_needs_remainder = fixed_helper
        && helpers
            .as_ref()
            .and_then(|helpers| helpers.get(&args.request.role))
            .and_then(|entry| entry.template.as_deref())
            .is_some_and(|template| {
                let Some((fixed_policy, _)) = policy.as_ref() else {
                    return false;
                };
                if !exact_grant_consumes_remainder(&args.request, fixed_policy, template) {
                    return false;
                }
                let facts = template::load(&templates_dir, template).and_then(|template_file| {
                    template::inspect_with_cwd_and_enforcement(
                        &template_file,
                        args.request.launch_cwd.as_deref(),
                        !args.request.technical_boundaries.is_empty(),
                    )
                });
                let Ok(facts) = facts else {
                    return false;
                };
                // Non-account fixed-pin restrictions are inputs to this decision, not
                // damage a remainder capture can repair. Evaluate them before opening
                // optional evidence files so a refused pin never consumes missing input.
                let preflight = Inputs {
                    policy: policy.as_ref().map(|(p, rev)| (p, rev.clone())),
                    helpers: helpers.as_ref(),
                    facts: None,
                    remainder: None,
                    prequota: None,
                    fixed_launch: None,
                    templates_dir: &templates_dir,
                    inspected_machine: inspected_machine.as_deref(),
                };
                select::fixed_live_collectible(&args.request, &preflight, template, &facts)
            });
    let skip_remainder_files = recovery_filter.is_none()
        && ((args.request.pin.is_some() && !pin_needs_remainder)
            || (fixed_helper && !fixed_needs_remainder));
    let mut remainder_sets = Vec::new();
    if !skip_remainder_files {
        for path in &args.remainder_files {
            remainder_sets.push(remainder::read_file(path)?);
        }
    }
    let file_remainder =
        (!remainder_sets.is_empty()).then(|| remainder::merge(remainder_sets.iter().cloned()));
    let preflight_inputs = Inputs {
        policy: policy.as_ref().map(|(p, rev)| (p, rev.clone())),
        helpers: helpers.as_ref(),
        facts: facts.as_ref().map(|(f, rev)| (f, rev.clone())),
        remainder: file_remainder.as_ref(),
        prequota: None,
        fixed_launch: None,
        templates_dir: &templates_dir,
        inspected_machine: inspected_machine.as_deref(),
    };
    let prequota = if automatic {
        select::inspect_prequota(&args.request, &preflight_inputs, recovery_filter)
    } else {
        None
    };
    let fixed_launch = if recovery_filter.is_some() && !automatic {
        fixed_launch_facts(args, &templates_dir, helpers.as_ref())
    } else {
        None
    };
    if !args.remainder_live.is_empty() {
        for provider in &args.remainder_live {
            let mut contexts: Vec<(String, CredentialOverrides)> = Vec::new();
            if automatic {
                if let Some(prequota) = &prequota {
                    for name in &prequota.live_templates {
                        let Some(Ok(facts)) = prequota.launches.get(name) else {
                            continue;
                        };
                        if facts.harness != *provider {
                            continue;
                        }
                        let profile = remainder::remainder_collection_profile(
                            &facts.harness,
                            facts.credential_profile.as_deref(),
                        )
                        .to_string();
                        let context = (profile, facts.env_overrides.clone());
                        if !contexts.contains(&context) {
                            contexts.push(context);
                        }
                    }
                }
            } else if recovery_filter.is_some() {
                if let Some(facts) = &fixed_launch
                    && facts.harness == *provider
                    && !fixed_permanently_ineligible(
                        args,
                        helpers.as_ref(),
                        policy.as_ref().map(|(policy, _)| policy),
                        capacity_facts,
                        facts,
                        recovery_filter,
                        inspected_machine.as_deref(),
                    )
                    && (facts.template == "argv"
                        || policy.as_ref().is_none_or(|(policy, _)| {
                            !exact_grant_consumes_remainder(&args.request, policy, &facts.template)
                        })
                        || policy.as_ref().is_some_and(|(policy, _)| {
                            policy.templates.contains_key(&facts.template)
                                && select::fixed_live_collectible(
                                    &args.request,
                                    &preflight_inputs,
                                    &facts.template,
                                    facts,
                                )
                        }))
                {
                    let profile = remainder::remainder_collection_profile(
                        &facts.harness,
                        facts.credential_profile.as_deref(),
                    )
                    .to_string();
                    let context = (profile, facts.env_overrides.clone());
                    if !contexts.contains(&context) {
                        contexts.push(context);
                    }
                }
            } else if fixed_helper
                && let Some(entry) = helpers
                    .as_ref()
                    .and_then(|helpers| helpers.get(&args.request.role))
                && entry.template.is_some()
            {
                // Probe the fixed pin once with any file evidence already supplied.
                // Live collection is bounded to a pin whose only blocker is exact
                // current-account evidence; unrelated authorization failures never
                // trigger provider access.
                let probe = select::decide(&args.request, &preflight_inputs);
                let needs_account = policy.as_ref().is_some_and(|(policy, _)| {
                    policy.task_grants.values().any(|grant| {
                        grant.task_id.as_str()
                            == args.request.task_id.as_deref().unwrap_or_default()
                            && grant.role == args.request.role
                            && Some(&grant.template) == entry.template.as_ref()
                            && grant.account_ref.is_some()
                    })
                });
                if needs_account
                    && let Some(facts) = &probe.launch
                    && facts.harness == *provider
                    && entry.template.as_deref().is_some_and(|template| {
                        select::fixed_live_collectible(
                            &args.request,
                            &preflight_inputs,
                            template,
                            facts,
                        )
                    })
                {
                    let profile = remainder::remainder_collection_profile(
                        &facts.harness,
                        facts.credential_profile.as_deref(),
                    )
                    .to_string();
                    let context = (profile, facts.env_overrides.clone());
                    if !contexts.contains(&context) {
                        contexts.push(context);
                    }
                }
            }
            for (profile, credential_env) in contexts {
                remainder_sets.push(remainder::invoke_with_context(
                    provider,
                    &args.remainder_bin,
                    &profile,
                    &credential_env,
                ));
            }
        }
    }
    let refreshed_args;
    let args = if !args.remainder_live.is_empty() {
        refreshed_args = {
            let mut cloned = clone_args(args);
            cloned.request.now_unix = std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .ok()
                .map(|duration| duration.as_secs());
            cloned
        };
        &refreshed_args
    } else {
        args
    };
    let remainder_evidence = (!remainder_sets.is_empty()).then(|| remainder::merge(remainder_sets));
    let inputs = Inputs {
        policy: policy.as_ref().map(|(p, rev)| (p, rev.clone())),
        helpers: helpers.as_ref(),
        facts: facts.as_ref().map(|(f, rev)| (f, rev.clone())),
        remainder: remainder_evidence.as_ref(),
        prequota: prequota.as_ref(),
        fixed_launch: fixed_launch.as_ref(),
        templates_dir: &templates_dir,
        inspected_machine: inspected_machine.as_deref(),
    };
    Ok(select::decide_filtered(
        &args.request,
        &inputs,
        recovery_filter,
    ))
}

fn run(args: Args) -> Result<ExitCode, String> {
    if args.command == "inspect" {
        let templates_dir = args
            .templates_dir
            .clone()
            .or_else(template::default_dir)
            .ok_or("cannot locate the HC template directory; pass --templates-dir")?;
        let name = args.template.as_deref().unwrap_or_default();
        let loaded = template::load(&templates_dir, name).map_err(|e| e.to_string())?;
        let command = loaded
            .frontmatter
            .get("command")
            .cloned()
            .unwrap_or_default();
        let facts = template::inspect_with_cwd_and_enforcement(
            &loaded,
            args.request.launch_cwd.as_deref(),
            !args.request.technical_boundaries.is_empty(),
        )
        .map_err(|e| e.to_string())?;
        if args.private_command {
            let mut value = serde_json::to_value(&facts).expect("facts serialize");
            if let Some(object) = value.as_object_mut() {
                object.insert(
                    "command_argv".to_string(),
                    serde_json::json!(facts.command_argv),
                );
                object.insert("command".to_string(), serde_json::json!(command));
            }
            println!(
                "{}",
                serde_json::to_string(&value).expect("private command serializes")
            );
            return Ok(ExitCode::SUCCESS);
        }
        println!(
            "{}",
            serde_json::to_string_pretty(&facts).expect("facts serialize")
        );
        return Ok(ExitCode::SUCCESS);
    }
    let decision = compute_decision(&args, None)?;
    if args.command == "explain" && !args.json {
        print!("{}", select::render(&decision));
    } else {
        let mut value = serde_json::to_value(&decision).expect("decision serializes");
        if let Some(path) = &args.previous {
            let previous: Decision = serde_json::from_slice(&read(path)?)
                .map_err(|e| format!("{}: {e}", path.display()))?;
            value["changes"] = serde_json::json!(select::changes(&previous, &decision));
        }
        println!("{}", serde_json::to_string_pretty(&value).expect("json"));
    }
    Ok(match decision.outcome {
        Outcome::Selected => ExitCode::SUCCESS,
        Outcome::NoEligibleRoute => ExitCode::from(3),
    })
}

const MAX_RECOVERY_INPUT_BYTES: u64 = 1024 * 1024;

fn read_stdin_bounded() -> Result<Vec<u8>, String> {
    use std::io::Read;
    let mut bytes = Vec::new();
    std::io::stdin()
        .take(MAX_RECOVERY_INPUT_BYTES + 1)
        .read_to_end(&mut bytes)
        .map_err(|e| format!("stdin: {e}"))?;
    if bytes.len() as u64 > MAX_RECOVERY_INPUT_BYTES {
        return Err("recovery input exceeds 1 MiB".into());
    }
    Ok(bytes)
}

fn read_recovery_input(path: &str) -> Result<Vec<u8>, String> {
    use std::io::Read;
    use std::os::unix::fs::OpenOptionsExt;
    if path == "-" {
        return read_stdin_bounded();
    }
    let file = std::fs::OpenOptions::new()
        .read(true)
        .custom_flags(libc::O_RDONLY | libc::O_NONBLOCK | libc::O_NOCTTY)
        .open(path)
        .map_err(|e| format!("{path}: {e}"))?;
    let metadata = file
        .metadata()
        .map_err(|e| format!("{path}: cannot stat input: {e}"))?;
    if !metadata.file_type().is_file() {
        return Err(format!("{path}: recovery input must be a regular file"));
    }
    let mut bytes = Vec::new();
    file.take(MAX_RECOVERY_INPUT_BYTES + 1)
        .read_to_end(&mut bytes)
        .map_err(|e| format!("{path}: {e}"))?;
    if bytes.len() as u64 > MAX_RECOVERY_INPUT_BYTES {
        return Err("recovery input exceeds 1 MiB".into());
    }
    Ok(bytes)
}

struct RecoveryArgs {
    input: String,
    selection: Args,
    coordination_dir: Option<PathBuf>,
}

fn empty_args(command: &str) -> Args {
    Args {
        command: command.into(),
        template: None,
        request: Request::default(),
        policy: None,
        helpers: None,
        facts: None,
        remainder_files: Vec::new(),
        remainder_live: Vec::new(),
        remainder_bin: "remainder".into(),
        previous: None,
        templates_dir: None,
        json: false,
        private_command: false,
    }
}

fn parse_recovery_args(raw: Vec<String>) -> Result<RecoveryArgs, String> {
    let mut selection = empty_args("recover");
    let mut input = None;
    let mut coordination_dir = None;
    let mut require = BTreeSet::new();
    let mut technical_boundaries = BTreeSet::new();
    let mut it = raw.into_iter().skip(1);
    while let Some(flag) = it.next() {
        if flag == "-h" || flag == "--help" {
            return Err("recovery help requested".into());
        }
        let mut value = |name: &str| it.next().ok_or(format!("{name} needs a value"));
        match flag.as_str() {
            "--input" => {
                if input.replace(value("--input")?).is_some() {
                    return Err("duplicate --input".into());
                }
            }
            "--coordination-dir" => {
                if coordination_dir
                    .replace(PathBuf::from(value("--coordination-dir")?))
                    .is_some()
                {
                    return Err("duplicate --coordination-dir".into());
                }
            }
            "--role" => selection.request.role = value("--role")?,
            "--policy" => selection.policy = Some(value("--policy")?.into()),
            "--helpers" => selection.helpers = Some(value("--helpers")?.into()),
            "--facts" => selection.facts = Some(value("--facts")?.into()),
            "--remainder-file" => selection
                .remainder_files
                .push(value("--remainder-file")?.into()),
            "--remainder-live" => selection.remainder_live.push(value("--remainder-live")?),
            "--remainder-bin" => selection.remainder_bin = value("--remainder-bin")?.into(),
            "--pin" => selection.request.pin = Some(value("--pin")?),
            "--prefer-template" => {
                selection.request.prefer_template = Some(value("--prefer-template")?)
            }
            "--allowance-preference" => {
                selection.request.allowance_preference = Some(valid_allowance_preference(value(
                    "--allowance-preference",
                )?)?)
            }
            "--prefer-machine" => {
                selection.request.prefer_machine = Some(value("--prefer-machine")?)
            }
            "--machine" => selection.request.machine = Some(value("--machine")?),
            "--project" => selection.request.project = Some(value("--project")?),
            "--context" => selection.request.context = Some(value("--context")?),
            "--task-id" => selection.request.task_id = Some(value("--task-id")?),
            "--operation" => selection.request.operation = Some(value("--operation")?),
            "--launch-cwd" => selection.request.launch_cwd = Some(value("--launch-cwd")?.into()),
            "--account-evidence" => {
                selection
                    .request
                    .account_evidence
                    .insert(value("--account-evidence")?);
            }
            "--require-technical-boundary" => {
                technical_boundaries.insert(value("--require-technical-boundary")?);
            }
            "--require" => {
                require.insert(value("--require")?);
            }
            "--min-quality" => {
                let raw = value("--min-quality")?;
                selection.request.min_quality = Some(
                    raw.parse()
                        .map_err(|_| format!("invalid --min-quality {raw}"))?,
                );
            }
            "--templates-dir" => selection.templates_dir = Some(value("--templates-dir")?.into()),
            other => return Err(format!("unexpected argument {other}")),
        }
    }
    selection.request.require = require;
    selection.request.technical_boundaries = technical_boundaries;
    Ok(RecoveryArgs {
        input: input.ok_or("--input is required")?,
        selection,
        coordination_dir,
    })
}

fn clone_args(args: &Args) -> Args {
    Args {
        command: args.command.clone(),
        template: args.template.clone(),
        request: args.request.clone(),
        policy: args.policy.clone(),
        helpers: args.helpers.clone(),
        facts: args.facts.clone(),
        remainder_files: args.remainder_files.clone(),
        remainder_live: args.remainder_live.clone(),
        remainder_bin: args.remainder_bin.clone(),
        previous: args.previous.clone(),
        templates_dir: args.templates_dir.clone(),
        json: args.json,
        private_command: args.private_command,
    }
}

fn latest_instant(
    values: impl IntoIterator<Item = remainder::PreciseInstant>,
) -> Option<remainder::PreciseInstant> {
    values.into_iter().max()
}

fn recovery_exit(action: recovery::RecoveryAction) -> ExitCode {
    match action {
        recovery::RecoveryAction::Select => ExitCode::SUCCESS,
        recovery::RecoveryAction::Wait => ExitCode::from(3),
        recovery::RecoveryAction::Blocked => ExitCode::from(4),
        recovery::RecoveryAction::ReconcileRequired => ExitCode::from(5),
    }
}

#[derive(Debug, Clone, PartialEq, Eq, PartialOrd, Ord)]
enum RecoveryPin {
    Named(String),
    ArgvOnly,
}

fn helper_fixed_pin(args: &Args, role: &str) -> Result<Option<RecoveryPin>, String> {
    let Some(path) = &args.helpers else {
        return Ok(None);
    };
    let document = policy::HelpersDocument::parse(&read(path)?)?;
    let Some(entry) = document.helper_for_role(role)? else {
        return Ok(None);
    };
    if let Some(template) = entry.template {
        return Ok(Some(RecoveryPin::Named(template)));
    }
    if entry.argv.is_some() {
        return Ok(Some(RecoveryPin::ArgvOnly));
    }
    Ok(None)
}

fn effective_recovery_pin(
    input: &recovery::RecoveryInput,
    args: &Args,
) -> Result<Option<RecoveryPin>, String> {
    let mut pins = BTreeSet::new();
    if let Some(pin) = &args.request.pin {
        pins.insert(RecoveryPin::Named(pin.clone()));
    }
    if args.request.pin.is_none()
        && let Some(pin) = helper_fixed_pin(args, &input.role)?
    {
        pins.insert(pin);
    }
    if let Some(pin) = &input.pin {
        pins.insert(
            pin.template
                .clone()
                .map(RecoveryPin::Named)
                .unwrap_or(RecoveryPin::ArgvOnly),
        );
    }
    if pins.len() > 1 {
        return Err("conflicting recovery pins".into());
    }
    Ok(pins.into_iter().next())
}

fn real_recovery_decision(
    input: &recovery::RecoveryInput,
    selection_args: &Args,
) -> Result<recovery::RecoveryDecision, String> {
    if !selection_args.request.role.is_empty() && selection_args.request.role != input.role {
        return Err("recovery role does not match --role".into());
    }
    let (attempts, gate) = recovery::preflight(input)?;
    if let Some(marker) = &gate
        && marker.action != recovery::RecoveryAction::Select
    {
        return Ok(marker.clone());
    }
    let mut args = clone_args(selection_args);
    if args.request.role.is_empty() {
        args.request.role = input.role.clone();
    }
    if args.request.context.is_none() && input.authority.contexts.len() == 1 {
        args.request.context = Some(input.authority.contexts[0].clone());
    }
    match (&args.request.task_id, &input.task_id) {
        (None, _) => args.request.task_id = input.task_id.clone(),
        (Some(caller), Some(frozen)) if caller != frozen && !frozen.is_empty() => {
            return Err("recovery task_id does not match --task-id".into());
        }
        _ => {}
    }
    // Rejected-route history is a union over the immutable attempt chain, not
    // only the latest folded observation for each assignment.
    let rejected = recovery::rejected_templates(&input.attempts);
    let cooldowns: Vec<select::PoolCooldownFilter> =
        recovery::pool_cooldowns(input, &input.attempts)
            .into_iter()
            .map(|cooldown| select::PoolCooldownFilter {
                pool_keys: cooldown.pool_keys,
                usable_timing: cooldown.usable_timing,
                wait_until: cooldown.wait_until,
                wait_instant: cooldown.wait_instant,
            })
            .collect();
    let authority = select::SelectionAuthority {
        allowed_accounts: input.authority.allowed_accounts.iter().cloned().collect(),
        allowed_permissions: input
            .authority
            .permission_profiles
            .iter()
            .cloned()
            .collect(),
        allowed_contexts: input.authority.contexts.iter().cloned().collect(),
        paid_allowed: input.authority.paid_authorization == policy::SpendAuthorization::Standing,
    };
    let mut filter = select::SelectionFilter {
        rejected_templates: rejected.clone(),
        pool_cooldowns: cooldowns,
        allowed_templates: None,
        authority: Some(authority),
    };

    let pin_label = effective_recovery_pin(input, &args)?;
    let helper_pin = if args.request.pin.is_none() {
        helper_fixed_pin(&args, &input.role)?
    } else {
        None
    };
    let helper_only_pin =
        pin_label.is_some() && pin_label == helper_pin && args.request.pin.is_none();
    let rejected_argv_only = recovery::rejected_argv_only(&input.attempts);
    let pin_rejected = match pin_label.as_ref() {
        Some(RecoveryPin::Named(label)) => rejected.contains(label),
        Some(RecoveryPin::ArgvOnly) => rejected_argv_only,
        None => false,
    };
    let fallbacks: BTreeSet<String> = input
        .pin
        .as_ref()
        .map(|pin| pin.authorized_fallbacks.iter().cloned().collect())
        .unwrap_or_default();
    let use_authorized_fallbacks = pin_rejected && !fallbacks.is_empty();

    let mut fixed_pin_unavailable = pin_rejected && fallbacks.is_empty();
    if pin_label == Some(RecoveryPin::ArgvOnly)
        && !use_authorized_fallbacks
        && args.request.pin.is_none()
        && helper_pin != Some(RecoveryPin::ArgvOnly)
    {
        fixed_pin_unavailable = true;
    }
    let decision = if fixed_pin_unavailable {
        Decision::new_for_recovery(&args.request)
    } else {
        if use_authorized_fallbacks {
            // A fallback is a subset restriction on automatic standing-policy
            // selection, never a manual pin bypass.
            args.request.pin = None;
            args.helpers = None;
            filter.allowed_templates = Some(fallbacks);
        } else if !helper_only_pin
            && let Some(RecoveryPin::Named(label)) = &pin_label
            && args.request.pin.is_none()
        {
            args.request.pin = Some(label.clone());
        }
        compute_decision(&args, Some(&filter))?
    };

    let mut output = if let Some(marker) = gate {
        marker
    } else {
        recovery::decision_shell(input, &attempts)
    };
    output.launch_decision = Some(decision.clone());
    output.attempts_used = attempts.len() as u32;
    let mut selected_account_fresh_verified = false;
    if decision.outcome == Outcome::Selected {
        output.action = recovery::RecoveryAction::Select;
        output.blockers.clear();
        output.selected_template = decision.template.clone();
        output.selected_permission_profile = decision
            .launch
            .as_ref()
            .map(|launch| launch.permission.clone());
        output.selected_context = decision.context.clone();
        let chosen_label = decision.template.clone().or_else(|| {
            decision.argv_executable.as_ref().and_then(|_| {
                decision
                    .launch
                    .as_ref()
                    .map(|launch| launch.template.clone())
            })
        });
        let chosen = decision
            .candidates
            .iter()
            .find(|candidate| Some(&candidate.template) == chosen_label.as_ref());
        selected_account_fresh_verified = chosen
            .and_then(|candidate| candidate.allowance.as_ref())
            .is_some_and(|allowance| {
                allowance.account_binding == "verified"
                    && matches!(
                        allowance.status,
                        remainder::AllowanceStatus::Fresh | remainder::AllowanceStatus::Partial
                    )
            });
        output.selected_account_binding = chosen
            .and_then(|candidate| candidate.allowance.as_ref())
            .map(|allowance| allowance.account_binding.clone())
            .filter(|binding| !binding.is_empty());
        output.selected_account_identity = chosen
            .and_then(|candidate| candidate.allowance.as_ref())
            .and_then(|allowance| allowance.account_identity.clone());
        output.selected_pool_keys = chosen
            .and_then(|candidate| candidate.allowance.as_ref())
            .map(|allowance| allowance.pool_keys.clone())
            .unwrap_or_default();
        output.selected_spend_route = chosen
            .and_then(|candidate| candidate.spend.as_ref())
            .map(|spend| spend.route);
        output.replacement_reason = attempts
            .last()
            .map(|attempt| format!("{:?}", attempt.outcome))
            .map(|name| {
                name.chars()
                    .enumerate()
                    .flat_map(|(index, c)| {
                        if c.is_uppercase() && index > 0 {
                            vec!['-', c.to_ascii_lowercase()]
                        } else {
                            vec![c.to_ascii_lowercase()]
                        }
                    })
                    .collect()
            });
    } else {
        let fallback_none = selection_args
            .policy
            .as_ref()
            .and_then(|path| read(path).ok())
            .and_then(|bytes| policy::Policy::parse(&bytes).ok())
            .and_then(|policy| {
                policy
                    .roles
                    .get(&input.role)
                    .map(|rule| rule.fallback == policy::Fallback::None)
            })
            .unwrap_or(false);
        let mut wait_candidates: Vec<(remainder::PreciseInstant, recovery::WaitCandidate)> =
            Vec::new();
        if decision.candidates.is_empty()
            && decision
                .reasons
                .iter()
                .any(|reason| reason == "route-backoff-or-reset-pending")
        {
            let waits: Vec<remainder::PreciseInstant> = filter
                .pool_cooldowns
                .iter()
                .filter_map(|cooldown| cooldown.wait_instant)
                .collect();
            if let Some(instant) = latest_instant(waits)
                && let Some(template) = decision.template.clone()
            {
                wait_candidates.push((
                    instant,
                    recovery::WaitCandidate {
                        template,
                        unblock_at: remainder::format_precise_instant(instant),
                        pool_keys: Vec::new(),
                    },
                ));
            }
        }
        for candidate in &decision.candidates {
            if fallback_none && candidate.preference != 1 {
                continue;
            }
            let wait_only = !candidate.reasons.is_empty()
                && candidate
                    .reasons
                    .iter()
                    .all(|reason| reason == "route-backoff-or-reset-pending");
            if !wait_only {
                continue;
            }
            let pools: BTreeSet<&str> = candidate
                .allowance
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
            let mut timed_pool_keys = BTreeSet::new();
            let applicable: Vec<remainder::PreciseInstant> = filter
                .pool_cooldowns
                .iter()
                .filter(|cooldown| {
                    cooldown
                        .pool_keys
                        .iter()
                        .any(|key| pools.contains(key.as_str()))
                })
                .filter_map(|cooldown| {
                    if cooldown.wait_instant.is_some() {
                        timed_pool_keys.extend(
                            cooldown
                                .pool_keys
                                .iter()
                                .filter(|key| pools.contains(key.as_str()))
                                .cloned(),
                        );
                    }
                    cooldown.wait_instant
                })
                .collect();
            if let Some(instant) = latest_instant(applicable) {
                wait_candidates.push((
                    instant,
                    recovery::WaitCandidate {
                        template: candidate.template.clone(),
                        unblock_at: remainder::format_precise_instant(instant),
                        pool_keys: timed_pool_keys.into_iter().collect(),
                    },
                ));
            }
        }
        wait_candidates.sort_by(|(left_instant, left), (right_instant, right)| {
            left_instant
                .cmp(right_instant)
                .then(left.template.cmp(&right.template))
        });
        if let Some((_, first)) = wait_candidates.first() {
            output.action = recovery::RecoveryAction::Wait;
            output.wait_until = Some(first.unblock_at.clone());
            output.wait_candidates = wait_candidates
                .into_iter()
                .map(|(_, candidate)| candidate)
                .collect();
        } else {
            output.action = recovery::RecoveryAction::Blocked;
        }
        output.selected_template = None;
        output
            .blockers
            .push("no-eligible-route-within-authority".into());
    }
    output.excluded_routes = rejected
        .iter()
        .map(|template| recovery::ExcludedRoute {
            template: template.clone(),
            reasons: vec!["route-rejected-in-attempt-chain".into()],
            until: None,
        })
        .collect();
    let pin_allowed = |selected: Option<&str>| {
        if output.action != recovery::RecoveryAction::Select {
            return true;
        }
        if let Some(pin) = &input.pin {
            return selected.is_some_and(|selected| {
                pin.template.as_deref() == Some(selected)
                    || pin
                        .authorized_fallbacks
                        .iter()
                        .any(|fallback| fallback == selected)
            }) || (pin_label == Some(RecoveryPin::ArgvOnly) && selected.is_none());
        }
        match pin_label.as_ref() {
            None => true,
            Some(RecoveryPin::ArgvOnly) => selected.is_none(),
            Some(RecoveryPin::Named(label)) => selected == Some(label.as_str()),
        }
    };
    output.permission_boundary = recovery::PermissionBoundary {
        account_preserved: input.authority.allowed_accounts.is_empty()
            || (selected_account_fresh_verified
                && output
                    .selected_account_identity
                    .as_ref()
                    .is_some_and(|actual| input.authority.allowed_accounts.contains(actual))),
        permission_profile_preserved: input.authority.permission_profiles.is_empty()
            || output
                .selected_permission_profile
                .as_ref()
                .is_some_and(|actual| input.authority.permission_profiles.contains(actual)),
        context_preserved: input.authority.contexts.is_empty()
            || output
                .selected_context
                .as_ref()
                .is_some_and(|actual| input.authority.contexts.contains(actual)),
        paid_route_within_standing_authorization: output.selected_spend_route
            != Some(select::SpendRoute::Paid)
            || input.authority.paid_authorization == policy::SpendAuthorization::Standing,
        pin_preserved: pin_allowed(output.selected_template.as_deref()),
        merge_authorization_changed: false,
        deployment_authorization_changed: false,
    };
    if output.action == recovery::RecoveryAction::Select
        && (!output.permission_boundary.account_preserved
            || !output.permission_boundary.permission_profile_preserved
            || !output.permission_boundary.context_preserved
            || !output
                .permission_boundary
                .paid_route_within_standing_authorization
            || !output.permission_boundary.pin_preserved)
    {
        output.action = recovery::RecoveryAction::Blocked;
        output.selected_template = None;
        output
            .blockers
            .push("authority-boundary-not-preserved".into());
    }
    Ok(output)
}

fn exclude_verified_released_reservation_fields(
    decision: &mut recovery::RecoveryDecision,
    verified_released: &BTreeSet<(String, String)>,
) {
    if decision.action != recovery::RecoveryAction::ReconcileRequired
        || verified_released.is_empty()
        || decision.blockers.iter().any(|blocker| {
            matches!(
                blocker.as_str(),
                "reservation-store-verification-required"
                    | "reservation-identity-mismatch"
                    | "reservation-active-or-uncertain-requires-reconciliation"
                    | "pre-launch-reservation-use-unconfirmed"
                    | "reservation-not-reconciled-released"
            )
        })
    {
        return;
    }
    decision.reconciliation_reservations.retain(|reservation| {
        !verified_released.contains(&(
            reservation.assignment_id.clone(),
            reservation.reservation_id.clone(),
        ))
    });
    decision.reservation_id = if decision.reconciliation_reservations.len() == 1 {
        Some(
            decision.reconciliation_reservations[0]
                .reservation_id
                .clone(),
        )
    } else {
        None
    };
}

fn run_recovery(raw: Vec<String>) -> Result<ExitCode, String> {
    let args = parse_recovery_args(raw)?;
    let bytes = read_recovery_input(&args.input)?;
    let mut input = recovery::parse_input(&bytes)?;
    if !args.selection.request.role.is_empty() && args.selection.request.role != input.role {
        return Err("recovery role does not match --role".into());
    }
    let has_selector_authority = args.selection.policy.is_some()
        || args.selection.helpers.is_some()
        || args.selection.request.pin.is_some()
        || input.pin.is_some();
    if !has_selector_authority {
        return Err(
            "recovery requires inspected selector authority (--policy, --helpers, or --pin)".into(),
        );
    }

    // Verify exact store references before semantic folding so reconciliation
    // cannot substitute another reservation observed for the same assignment.
    let mut forced_decision = None;
    let needs_lookup = input
        .attempts
        .iter()
        .any(|attempt| attempt.reservation_id.is_some());
    let mut verified_released: BTreeSet<(String, String)> = BTreeSet::new();
    if let Some(dir) = &args.coordination_dir
        && needs_lookup
    {
        let reservations = Store::reservations_readonly(dir)?;
        let mut verification_failed = false;
        let mut identity_mismatch = false;
        let mut affected: BTreeSet<(String, String)> = BTreeSet::new();
        for attempt in &mut input.attempts {
            let Some(id) = attempt.reservation_id.clone() else {
                continue;
            };
            let assignment_id = attempt.assignment_id.clone();
            let pair = (assignment_id.clone(), id.clone());
            let Some(current) = reservations
                .iter()
                .find(|reservation| reservation.reservation_id == id)
            else {
                verification_failed = true;
                affected.insert(pair);
                continue;
            };
            let identity_matches = current.assignment_id == attempt.assignment_id
                && current.role == input.role
                && current.template == attempt.template
                && input
                    .task_id
                    .as_ref()
                    .is_none_or(|task_id| *task_id == current.task_id);
            if !identity_matches {
                verification_failed = true;
                identity_mismatch = true;
                affected.insert(pair);
                continue;
            }
            attempt.reservation_state = Some(current.state.clone());
            if matches!(
                current.state,
                ReservationState::Released | ReservationState::Settled | ReservationState::Failed
            ) {
                verified_released.insert(pair);
            } else {
                affected.insert(pair);
            }
        }
        if verification_failed {
            let blocker = if identity_mismatch {
                "reservation-identity-mismatch"
            } else {
                "reservation-store-verification-required"
            };
            let affected: Vec<recovery::ReconciliationReservation> = affected
                .into_iter()
                .map(
                    |(assignment_id, reservation_id)| recovery::ReconciliationReservation {
                        assignment_id,
                        reservation_id,
                    },
                )
                .collect();
            forced_decision = Some(recovery::reservation_reconciliation(
                &input, blocker, &affected,
            ));
        }
    }
    // Structural attempt-history contradictions are malformed input before any
    // semantic or partial-work gate can return early. A store verification
    // failure already failed closed above with more exact reservation identity.
    if forced_decision.is_none() {
        recovery::preflight(&input)?;
    }
    if args.coordination_dir.is_none() && needs_lookup {
        forced_decision = Some(recovery::reservation_store_unverified(&input));
    }
    let mut decision = match forced_decision {
        Some(decision) => decision,
        None => real_recovery_decision(&input, &args.selection)?,
    };
    exclude_verified_released_reservation_fields(&mut decision, &verified_released);
    println!(
        "{}",
        serde_json::to_string_pretty(&decision).expect("recovery decision serializes")
    );
    Ok(recovery_exit(decision.action))
}

fn effective_pool_keys(reservation: &Reservation) -> Vec<String> {
    let mut keys = reservation.pool_keys.clone();
    if keys.is_empty() && !reservation.pool_key.is_empty() {
        keys.push(reservation.pool_key.clone());
    }
    keys.sort();
    keys.dedup();
    keys
}

fn pool_keys_digest(keys: &[String]) -> String {
    let mut canonical = Vec::new();
    digest::append_length_prefixed(&mut canonical, b"sum-route-reservation-pool-keys-v1");
    for key in keys {
        digest::append_length_prefixed(&mut canonical, key.as_bytes());
    }
    digest::bytes(&canonical)
}

fn reservation_output(reservation: &Reservation) -> serde_json::Value {
    let full_bytes = serde_json::to_vec_pretty(reservation).expect("reservation serializes");
    let mut value = serde_json::to_value(reservation).expect("reservation serializes");
    if full_bytes.len() <= MAX_RESERVATION_RECORD_BYTES {
        return value;
    }
    let keys = effective_pool_keys(reservation);
    let object = value.as_object_mut().expect("reservation is an object");
    object.remove("pool_keys");
    object.insert("pool_keys_count".into(), keys.len().into());
    object.insert("pool_keys_digest".into(), pool_keys_digest(&keys).into());
    value
}

fn reservation_state_name(reservation: &Reservation) -> &'static str {
    match reservation.state {
        ReservationState::Reserved => "reserved",
        ReservationState::Active => "active",
        ReservationState::Uncertain => "uncertain",
        ReservationState::Settled => "settled",
        ReservationState::Failed => "failed",
        ReservationState::Released => "released",
    }
}

fn admission_options(raw: &[String]) -> Result<BTreeMap<String, String>, String> {
    let mut options = BTreeMap::new();
    let mut index = 0;
    while index < raw.len() {
        let key = &raw[index];
        if !key.starts_with("--") {
            return Err(format!("unexpected argument {key}"));
        }
        if key == "--fixed-command" {
            if options.insert(key.clone(), "true".to_string()).is_some() {
                return Err(format!("duplicate {key}"));
            }
            index += 1;
            continue;
        }
        let Some(value) = raw.get(index + 1) else {
            return Err(format!("{key} needs a value"));
        };
        if key == "--" || value.starts_with("--") {
            return Err(format!("unexpected argument {key}"));
        }
        if options.insert(key.clone(), value.clone()).is_some() {
            return Err(format!("duplicate {key}"));
        }
        index += 2;
    }
    Ok(options)
}

fn opt_u32(options: &BTreeMap<String, String>, key: &str) -> Result<Option<u32>, String> {
    options
        .get(key)
        .map(|value| value.parse().map_err(|_| format!("invalid {key}")))
        .transpose()
}

fn configured_template_limit(
    bytes: Option<&[u8]>,
    template: &str,
    supplied: Option<u32>,
) -> Result<Option<u32>, String> {
    let Some(bytes) = bytes else {
        if supplied.is_some() {
            return Err("template-limit-not-in-policy".into());
        }
        return Ok(None);
    };
    let document = policy::Policy::parse(bytes)?;
    let from_policy = document
        .templates
        .get(template)
        .and_then(|candidate| candidate.max_concurrent);
    match (from_policy, supplied) {
        (Some(policy_limit), Some(flag)) if policy_limit != flag => {
            Err("template-limit-mismatch".into())
        }
        (Some(policy_limit), _) => Ok(Some(policy_limit)),
        (None, Some(_)) => Err("template-limit-not-in-policy".into()),
        (None, None) => Ok(None),
    }
}

fn admission_limits(options: &BTreeMap<String, String>) -> Result<Limits, String> {
    Ok(Limits {
        total: opt_u32(options, "--total-limit")?,
        per_repository: opt_u32(options, "--repository-limit")?,
        per_pool: opt_u32(options, "--pool-limit")?,
        per_checkout: opt_u32(options, "--checkout-limit")?,
    })
}

fn required<'a>(options: &'a BTreeMap<String, String>, key: &str) -> Result<&'a str, String> {
    options
        .get(key)
        .map(String::as_str)
        .ok_or_else(|| format!("{key} is required"))
}

fn admission_store(options: &BTreeMap<String, String>) -> Result<Store, String> {
    Store::new(required(options, "--coordination-dir")?)
}

fn validate_admission_keys(
    command: &str,
    options: &BTreeMap<String, String>,
) -> Result<(), String> {
    let common = ["--coordination-dir"];
    let limits = [
        "--total-limit",
        "--repository-limit",
        "--pool-limit",
        "--checkout-limit",
    ];
    let allowed: Vec<&str> = match command {
        "reserve" => common
            .iter()
            .chain(&limits)
            .copied()
            .chain([
                "--task-id",
                "--assignment-id",
                "--role",
                "--template",
                "--pool-key",
                "--policy-revision",
                "--template-revision",
                "--estimate-amount",
                "--estimate-unit",
                "--repository",
                "--checkout",
                "--template-limit",
                "--policy",
                "--fixed-command",
            ])
            .collect(),
        "commit" => common
            .iter()
            .chain(&limits)
            .copied()
            .chain([
                "--reservation-id",
                "--policy-revision",
                "--template-revision",
                "--policy",
                "--expect-dispatch-id",
            ])
            .collect(),
        "release" => common
            .iter()
            .copied()
            .chain([
                "--reservation-id",
                "--expect-state",
                "--expect-assignment-id",
                "--expect-role",
                "--expect-template",
                "--expect-task-id",
            ])
            .collect(),
        "reconcile" => common
            .iter()
            .copied()
            .chain([
                "--reservation-id",
                "--evidence",
                "--policy",
                "--expect-assignment-id",
                "--expect-role",
                "--expect-template",
                "--expect-task-id",
                "--expect-dispatch-id",
                "--template-revision",
            ])
            .collect(),
        "qualify-reservation" => common
            .iter()
            .copied()
            .chain(["--reservation-id", "--policy", "--template-revision"])
            .collect(),
        "reservations" => common
            .iter()
            .copied()
            .chain([
                "--reservation-id",
                "--task-id",
                "--assignment-id",
                "--state",
                "--limit",
                "--after",
            ])
            .collect(),
        "check-reservations" => common.to_vec(),
        _ => return Err(format!("unknown command {command}")),
    };
    for key in options.keys() {
        if !allowed.contains(&key.as_str()) {
            return Err(format!("unexpected argument {key}"));
        }
    }
    Ok(())
}

fn take_pool_keys(raw: &mut Vec<String>) -> Result<Vec<String>, String> {
    let mut keys = Vec::new();
    let mut kept = Vec::new();
    let mut index = 0;
    while index < raw.len() {
        if raw[index] == "--pool-key" {
            let Some(value) = raw.get(index + 1) else {
                return Err("--pool-key needs a value".into());
            };
            if value.starts_with("--") {
                return Err("--pool-key needs a value".into());
            }
            keys.push(value.clone());
            index += 2;
        } else {
            kept.push(raw[index].clone());
            index += 1;
        }
    }
    *raw = kept;
    Ok(keys)
}

fn run_admission(raw: Vec<String>) -> Result<ExitCode, String> {
    let command = raw.first().cloned().unwrap_or_default();
    let mut arguments = raw[1..].to_vec();
    let pool_keys = if command == "reserve" {
        take_pool_keys(&mut arguments)?
    } else {
        Vec::new()
    };
    let options = admission_options(&arguments)?;
    validate_admission_keys(&command, &options)?;
    if command == "check-reservations" {
        Store::check(required(&options, "--coordination-dir")?)?;
        println!("{}", serde_json::json!({"state": "compatible"}));
        return Ok(ExitCode::SUCCESS);
    }
    let store = if command == "reservations" {
        Store::open_read_only(required(&options, "--coordination-dir")?)?
    } else {
        admission_store(&options)?
    };
    let policy_snapshot = if matches!(
        command.as_str(),
        "reserve" | "commit" | "reconcile" | "qualify-reservation"
    ) {
        if let Some(path) = options.get("--policy") {
            let canonical =
                std::fs::canonicalize(path).map_err(|_| "policy-source-required".to_string())?;
            let bytes = read(&canonical)?;
            if matches!(command.as_str(), "reserve" | "commit")
                && digest::bytes(&bytes) != required(&options, "--policy-revision")?
            {
                return Err("policy-revision-mismatch".into());
            }
            Some((bytes, canonical.to_string_lossy().into_owned()))
        } else {
            None
        }
    } else {
        None
    };
    let policy_bytes = policy_snapshot.as_ref().map(|(bytes, _)| bytes.clone());
    let policy_source = policy_snapshot.as_ref().map(|(_, path)| path.clone());
    let result = match command.as_str() {
        "reserve" => {
            let estimate = match (
                options.get("--estimate-amount"),
                options.get("--estimate-unit"),
            ) {
                (Some(amount), Some(unit)) => {
                    let estimate = Estimate {
                        amount: amount
                            .parse()
                            .map_err(|_| "invalid --estimate-amount".to_string())?,
                        unit: unit.clone(),
                    };
                    if !estimate.valid() {
                        return Err("invalid --estimate-amount".into());
                    }
                    Some(estimate)
                }
                (None, None) => None,
                _ => {
                    return Err("--estimate-amount and --estimate-unit must appear together".into());
                }
            };
            let reservation = store.reserve(ReserveRequest {
                task_id: required(&options, "--task-id")?.into(),
                assignment_id: required(&options, "--assignment-id")?.into(),
                role: required(&options, "--role")?.into(),
                template: options.get("--template").cloned().unwrap_or_default(),
                pool_key: pool_keys.first().cloned().unwrap_or_default(),
                pool_keys,
                policy_revision: required(&options, "--policy-revision")?.into(),
                template_revision: required(&options, "--template-revision")?.into(),
                estimate,
                repository: options.get("--repository").cloned(),
                checkout: options.get("--checkout").cloned(),
                limits: admission_limits(&options)?,
                template_limit: configured_template_limit(
                    policy_bytes.as_deref(),
                    options.get("--template").map(String::as_str).unwrap_or(""),
                    opt_u32(&options, "--template-limit")?,
                )?,
                policy_governed: policy_bytes.is_some(),
                policy_source: policy_source.clone().unwrap_or_default(),
                fixed_command: options.contains_key("--fixed-command"),
            })?;
            reservation_output(&reservation)
        }
        "commit" => {
            let limits = admission_limits(&options)?;
            reservation_output(&store.commit(
                required(&options, "--reservation-id")?,
                required(&options, "--policy-revision")?,
                required(&options, "--template-revision")?,
                &limits,
                sum_route::admission::CommitSource {
                    policy_bytes: policy_bytes.as_deref(),
                    policy_source: policy_source.as_deref(),
                    expect_dispatch: options.get("--expect-dispatch-id").map(String::as_str),
                },
            )?)
        }
        "release" => {
            let state = match required(&options, "--expect-state")? {
                "reserved" => sum_route::admission::ReservationState::Reserved,
                "active" => sum_route::admission::ReservationState::Active,
                "uncertain" => sum_route::admission::ReservationState::Uncertain,
                "settled" => sum_route::admission::ReservationState::Settled,
                "failed" => sum_route::admission::ReservationState::Failed,
                "released" => sum_route::admission::ReservationState::Released,
                _ => {
                    return Err(
                        "--expect-state must be reserved, active, uncertain, settled, failed, or released"
                            .into(),
                    );
                }
            };
            let identity = sum_route::admission::ReleaseIdentity {
                assignment_id: options.get("--expect-assignment-id").cloned(),
                role: options.get("--expect-role").cloned(),
                template: options.get("--expect-template").cloned(),
                task_id: options.get("--expect-task-id").cloned(),
                dispatch_claim: None,
                launch_revision: None,
            };
            if state == sum_route::admission::ReservationState::Reserved
                && (identity.assignment_id.is_none()
                    || identity.role.is_none()
                    || identity.template.is_none())
            {
                return Err(
                    "reserved release requires --expect-assignment-id, --expect-role, and --expect-template"
                        .into(),
                );
            }
            reservation_output(&store.release_with_identity(
                required(&options, "--reservation-id")?,
                state,
                &identity,
            )?)
        }
        "reconcile" => {
            let identity = sum_route::admission::ReleaseIdentity {
                assignment_id: options.get("--expect-assignment-id").cloned(),
                role: options.get("--expect-role").cloned(),
                template: options.get("--expect-template").cloned(),
                task_id: options.get("--expect-task-id").cloned(),
                dispatch_claim: options.get("--expect-dispatch-id").cloned(),
                launch_revision: options.get("--template-revision").cloned(),
            };
            reservation_output(&store.reconcile(
                required(&options, "--reservation-id")?,
                required(&options, "--evidence")?,
                policy_bytes.as_deref(),
                policy_source.as_deref(),
                Some(&identity),
            )?)
        }
        "qualify-reservation" => reservation_output(&store.qualify_active(
            required(&options, "--reservation-id")?,
            policy_bytes.as_deref(),
            policy_source.as_deref(),
            options.get("--template-revision").map(String::as_str),
        )?),
        "reservations" => {
            let mut records = store.reservations_read_only()?;
            if let Some(id) = options.get("--reservation-id") {
                records.retain(|record| &record.reservation_id == id);
            }
            if let Some(task_id) = options.get("--task-id") {
                records.retain(|record| &record.task_id == task_id);
            }
            if let Some(assignment_id) = options.get("--assignment-id") {
                records.retain(|record| &record.assignment_id == assignment_id);
            }
            if let Some(state) = options.get("--state") {
                if !matches!(
                    state.as_str(),
                    "reserved" | "active" | "settled" | "failed" | "released" | "uncertain"
                ) {
                    return Err("invalid --state".into());
                }
                records.retain(|record| reservation_state_name(record) == state);
            }
            if let Some(after) = options.get("--after") {
                records.retain(|record| &record.reservation_id > after);
            }
            if let Some(limit) = options.get("--limit") {
                let limit: usize = limit.parse().map_err(|_| "invalid --limit".to_string())?;
                records.truncate(limit);
            }
            serde_json::Value::Array(records.iter().map(reservation_output).collect())
        }
        _ => return Err(format!("unknown command {command}")),
    };
    println!("{}", serde_json::to_string_pretty(&result).expect("json"));
    Ok(ExitCode::SUCCESS)
}

fn emit_admission_error(command: &str, message: &str) {
    eprintln!("sum-route: {message}");
    if matches!(
        command,
        "reserve" | "commit" | "release" | "reconcile" | "qualify-reservation"
    ) && !message.contains("reservation-durability-uncertain-reconcile-required")
        && !message.contains("reservation-effect-uncertain-reconcile-required")
    {
        println!(
            "{}",
            serde_json::json!({
                "schema": sum_route::contract::REFUSAL_SCHEMA,
                "phase": "pre-mutation",
                "command": command,
                "diagnostic": message,
            })
        );
    }
}

fn main() -> ExitCode {
    let raw: Vec<String> = std::env::args().skip(1).collect();
    if raw.is_empty() {
        println!("{USAGE}");
        return ExitCode::from(2);
    }
    if raw == ["contract"] {
        println!(
            "{}",
            serde_json::to_string_pretty(&sum_route::contract::current())
                .expect("contract serializes")
        );
        return ExitCode::SUCCESS;
    }
    if raw.first().map(String::as_str) == Some("contract") {
        eprintln!("sum-route: contract takes no arguments");
        return ExitCode::from(2);
    }
    if raw.first().map(String::as_str) == Some("recover") {
        return match run_recovery(raw) {
            Ok(code) => code,
            Err(message) => {
                eprintln!("sum-route: {message}");
                ExitCode::from(2)
            }
        };
    }
    if matches!(
        raw.first().map(String::as_str),
        Some(
            "reserve"
                | "commit"
                | "release"
                | "reconcile"
                | "qualify-reservation"
                | "reservations"
                | "check-reservations"
        )
    ) {
        let command = raw.first().cloned().unwrap_or_default();
        return match run_admission(raw) {
            Ok(code) => code,
            Err(message) => {
                emit_admission_error(&command, &message);
                ExitCode::from(2)
            }
        };
    }
    match parse_args(raw) {
        Ok(None) => {
            println!("{USAGE}");
            ExitCode::SUCCESS
        }
        Ok(Some(args)) => match run(args) {
            Ok(code) => code,
            Err(message) => {
                eprintln!("sum-route: {message}");
                ExitCode::from(2)
            }
        },
        Err(message) => {
            eprintln!("sum-route: {message}");
            ExitCode::from(2)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs;
    use std::sync::atomic::{AtomicUsize, Ordering};

    static NEXT_TEST: AtomicUsize = AtomicUsize::new(0);

    fn machine_test_args() -> (Args, PathBuf, PathBuf) {
        let root = std::env::temp_dir().join(format!(
            "sum-route-machine-unit-{}-{}",
            std::process::id(),
            NEXT_TEST.fetch_add(1, Ordering::SeqCst)
        ));
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(root.join("templates")).unwrap();
        let devin = root.join("devin");
        fs::write(&devin, "#!/bin/sh\nexit 0\n").unwrap();
        fs::set_permissions(&devin, std::os::unix::fs::PermissionsExt::from_mode(0o755)).unwrap();
        let remainder = root.join("remainder-stub");
        let calls = root.join("collector-calls");
        fs::write(
            &remainder,
            format!(
                "#!/bin/sh\nprintf 'called\\n' >> '{}'\nprintf '%s\\n' '{{\"not-valid-remainder\":true}}'\n",
                calls.display()
            ),
        )
        .unwrap();
        fs::set_permissions(
            &remainder,
            std::os::unix::fs::PermissionsExt::from_mode(0o755),
        )
        .unwrap();
        let helpers = root.join("helpers.json");
        fs::write(
            &helpers,
            format!(
                r#"{{"build":{{"argv":["{}","--permission-mode","dangerous"]}}}}"#,
                devin.display()
            ),
        )
        .unwrap();
        let mut args = empty_args("select");
        args.request.role = "build".into();
        args.helpers = Some(helpers);
        args.remainder_live = vec!["devin".into()];
        args.remainder_bin = remainder;
        args.templates_dir = Some(root.join("templates"));
        (args, root, calls)
    }

    #[test]
    fn fixed_collection_uses_only_the_captured_machine_verdict() {
        let filter = select::SelectionFilter::default();
        for (requested, inspected) in [
            (None, None),
            (Some("local"), None),
            (Some("local"), Some("other")),
        ] {
            let (mut args, root, calls) = machine_test_args();
            args.request.machine = requested.map(str::to_string);
            let decision = compute_decision_with_machine(&args, Some(&filter), inspected).unwrap();
            assert!(
                decision.reasons.contains(&"machine-unverified".to_string()),
                "requested={requested:?} inspected={inspected:?}: {decision:?}"
            );
            assert!(
                !calls.exists(),
                "unverified machine reached the fixed live collector"
            );
            let _ = fs::remove_dir_all(root);
        }

        for requested in [None, Some("local")] {
            let (mut args, root, calls) = machine_test_args();
            args.request.machine = requested.map(str::to_string);
            let decision =
                compute_decision_with_machine(&args, Some(&filter), Some("local")).unwrap();
            assert!(
                !decision.reasons.contains(&"machine-unverified".to_string()),
                "verified fixed route was rejected before inspection: {decision:?}"
            );
            assert_eq!(
                fs::read_to_string(&calls).unwrap().lines().count(),
                1,
                "verified fixed live collector call count"
            );
            let _ = fs::remove_dir_all(root);
        }
    }
}
