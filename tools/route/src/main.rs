//! `sum-route`: short-lived, read-only command interface over the routing library.

use std::collections::{BTreeMap, BTreeSet};
use std::fs::OpenOptions;
use std::io::Read;
use std::path::PathBuf;
use std::process::ExitCode;

use sum_route::admission::{Estimate, Limits, ReserveRequest, Store};
use sum_route::digest;
use sum_route::policy::{self, Facts, Policy};
use sum_route::remainder;
use sum_route::select::{self, Decision, Inputs, Outcome, Request};
use sum_route::template;

type CredentialOverrides = Vec<(String, Option<String>)>;

const USAGE: &str = "\
usage:
  sum-route inspect <template> [--templates-dir DIR]
  sum-route explain --role ROLE [options] [--json]
  sum-route select  --role ROLE [options] [--previous DECISION.json]
  sum-route reserve --coordination-dir DIR --task-id ID --assignment-id ID --role ROLE --template TEMPLATE --policy-revision REV --template-revision REV [--pool-key KEY ...] [--total-limit N] [--repository NAME --repository-limit N] [--pool-limit N] [--checkout PATH [--checkout-limit N]]
  sum-route commit --coordination-dir DIR --reservation-id ID --policy-revision REV --template-revision REV [limits]
  sum-route release --coordination-dir DIR --reservation-id ID
  sum-route reconcile --coordination-dir DIR --reservation-id ID --evidence live|settled|failed|uncertain
  sum-route reservations --coordination-dir DIR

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

All commands only read their inputs. explain and select return the same decision;
select prints the JSON record for the task note. Exit 0 selected, 3 no eligible route,
2 invalid input.";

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
    const MAX_INPUT_BYTES: u64 = 2 * 1024 * 1024;
    let mut options = OpenOptions::new();
    options.read(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        options.custom_flags(libc::O_NONBLOCK | libc::O_NOCTTY);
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
    file.take(MAX_INPUT_BYTES + 1).read_to_end(&mut bytes)?;
    if bytes.len() as u64 > MAX_INPUT_BYTES {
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

fn run(mut args: Args) -> Result<ExitCode, String> {
    if args.request.now_unix.is_none() {
        args.request.now_unix = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .ok()
            .map(|duration| duration.as_secs());
    }
    let templates_dir = args
        .templates_dir
        .clone()
        .or_else(template::default_dir)
        .ok_or("cannot locate the HC template directory; pass --templates-dir")?;
    if args.command == "inspect" {
        let name = args.template.as_deref().unwrap_or_default();
        let facts = template::load(&templates_dir, name)
            .and_then(|t| {
                template::inspect_with_cwd_and_enforcement(
                    &t,
                    args.request.launch_cwd.as_deref(),
                    !args.request.technical_boundaries.is_empty(),
                )
            })
            .map_err(|e| e.to_string())?;
        println!(
            "{}",
            serde_json::to_string_pretty(&facts).expect("facts serialize")
        );
        return Ok(ExitCode::SUCCESS);
    }

    let inspected_machine = local_machine();
    if args.request.machine.is_none() {
        args.request.machine = inspected_machine.clone();
    }

    // Lower-priority automatic inputs are read only when automatic selection is
    // actually reachable. A malformed routing policy or facts file must not
    // disable a higher-precedence explicit pin or fixed helper entry.
    let helpers = if args.request.pin.is_none() {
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
    } else {
        None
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
                // A genuine current-turn user pin outranks optional lower-priority
                // automatic inputs. Persistent fixed helpers remain constrained by
                // the enrolled policy file, so their missing input fails closed.
                Err(_) if args.request.pin.is_some() => Vec::new(),
                Err(err) => return Err(format!("{}: {err}", path.display())),
            };
            if bytes.is_empty() && args.request.pin.is_some() {
                None
            } else {
                match Policy::parse(&bytes) {
                    Ok(parsed) => Some((parsed, digest::bytes(&bytes))),
                    // A fixed helper is still constrained by scoped policy and exact
                    // task grants, so malformed policy can never be discarded on that
                    // path. Only an explicit user pin outranks malformed automatic input.
                    Err(err) if automatic || fixed_helper => return Err(err),
                    Err(_) => None,
                }
            }
        }
        None => None,
    };
    let facts = if automatic {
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
    let previous: Option<Decision> = match &args.previous {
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
                    templates_dir: &templates_dir,
                    inspected_machine: inspected_machine.as_deref(),
                };
                select::fixed_live_collectible(&args.request, &preflight, template, &facts)
            });
    let skip_remainder_files = (args.request.pin.is_some() && !pin_needs_remainder)
        || (fixed_helper && !fixed_needs_remainder);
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
        templates_dir: &templates_dir,
        inspected_machine: inspected_machine.as_deref(),
    };
    let prequota = if automatic {
        select::inspect_prequota(&args.request, &preflight_inputs)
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
    if !args.remainder_live.is_empty() {
        args.request.now_unix = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .ok()
            .map(|duration| duration.as_secs());
    }
    let remainder_evidence = (!remainder_sets.is_empty()).then(|| remainder::merge(remainder_sets));
    let inputs = Inputs {
        policy: policy.as_ref().map(|(p, rev)| (p, rev.clone())),
        helpers: helpers.as_ref(),
        facts: facts.as_ref().map(|(f, rev)| (f, rev.clone())),
        remainder: remainder_evidence.as_ref(),
        prequota: prequota.as_ref(),
        templates_dir: &templates_dir,
        inspected_machine: inspected_machine.as_deref(),
    };
    let decision = select::decide(&args.request, &inputs);

    if args.command == "explain" && !args.json {
        print!("{}", select::render(&decision));
    } else {
        let mut value = serde_json::to_value(&decision).expect("decision serializes");
        if let Some(previous) = &previous {
            value["changes"] = serde_json::json!(select::changes(previous, &decision));
        }
        println!("{}", serde_json::to_string_pretty(&value).expect("json"));
    }
    Ok(match decision.outcome {
        Outcome::Selected => ExitCode::SUCCESS,
        Outcome::NoEligibleRoute => ExitCode::from(3),
    })
}

fn admission_options(raw: &[String]) -> Result<BTreeMap<String, String>, String> {
    let mut options = BTreeMap::new();
    let mut index = 0;
    while index < raw.len() {
        let key = &raw[index];
        if !key.starts_with("--") {
            return Err(format!("unexpected argument {key}"));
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
            ])
            .collect(),
        "release" => common.iter().copied().chain(["--reservation-id"]).collect(),
        "reconcile" => common
            .iter()
            .copied()
            .chain(["--reservation-id", "--evidence"])
            .collect(),
        "reservations" => common.to_vec(),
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
    let store = admission_store(&options)?;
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
                template: required(&options, "--template")?.into(),
                pool_key: pool_keys.first().cloned().unwrap_or_default(),
                pool_keys,
                policy_revision: required(&options, "--policy-revision")?.into(),
                template_revision: required(&options, "--template-revision")?.into(),
                estimate,
                repository: options.get("--repository").cloned(),
                checkout: options.get("--checkout").cloned(),
                limits: admission_limits(&options)?,
            })?;
            serde_json::to_value(reservation).expect("reservation serializes")
        }
        "commit" => serde_json::to_value(store.commit(
            required(&options, "--reservation-id")?,
            required(&options, "--policy-revision")?,
            required(&options, "--template-revision")?,
            &admission_limits(&options)?,
        )?)
        .expect("reservation serializes"),
        "release" => serde_json::to_value(store.release(required(&options, "--reservation-id")?)?)
            .expect("reservation serializes"),
        "reconcile" => serde_json::to_value(store.reconcile(
            required(&options, "--reservation-id")?,
            required(&options, "--evidence")?,
        )?)
        .expect("reservation serializes"),
        "reservations" => {
            serde_json::to_value(store.reservations()?).expect("reservations serialize")
        }
        _ => return Err(format!("unknown command {command}")),
    };
    println!("{}", serde_json::to_string_pretty(&result).expect("json"));
    Ok(ExitCode::SUCCESS)
}

fn main() -> ExitCode {
    let raw: Vec<String> = std::env::args().skip(1).collect();
    if raw.is_empty() {
        println!("{USAGE}");
        return ExitCode::from(2);
    }
    if matches!(
        raw.first().map(String::as_str),
        Some("reserve" | "commit" | "release" | "reconcile" | "reservations")
    ) {
        return match run_admission(raw) {
            Ok(code) => code,
            Err(message) => {
                eprintln!("sum-route: {message}");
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
