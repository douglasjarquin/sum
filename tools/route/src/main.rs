//! `sum-route`: short-lived, read-only command interface over the routing library.

use std::collections::{BTreeMap, BTreeSet};
use std::fs::OpenOptions;
use std::io::Read;
use std::os::unix::fs::OpenOptionsExt;
use std::path::PathBuf;
use std::process::ExitCode;

use sum_route::admission::{
    Estimate, Limits, MAX_RESERVATION_RECORD_BYTES, Reservation, ReserveRequest, Store,
};
use sum_route::digest;
use sum_route::policy::{self, Facts, Policy};
use sum_route::remainder;
use sum_route::select::{self, Decision, Inputs, Outcome, Request};
use sum_route::template;

type CredentialOverrides = Vec<(String, Option<String>)>;

const MAX_INPUT_BYTES: usize = 16 * 1024 * 1024;

const USAGE: &str = "\
usage:
  sum-route contract
  sum-route inspect <template> [--templates-dir DIR]
  sum-route explain --role ROLE [options] [--json]
  sum-route select  --role ROLE [options] [--previous DECISION.json]
  sum-route reserve --coordination-dir DIR --task-id ID --assignment-id ID --role ROLE --template TEMPLATE --policy-revision REV --template-revision REV [--pool-key KEY ...] [--total-limit N] [--repository NAME --repository-limit N] [--pool-limit N] [--checkout PATH [--checkout-limit N]]
  sum-route commit --coordination-dir DIR --reservation-id ID --policy-revision REV --template-revision REV [limits]
  sum-route release --coordination-dir DIR --reservation-id ID
  sum-route reconcile --coordination-dir DIR --reservation-id ID --evidence live|settled|failed|uncertain
  sum-route reservations --coordination-dir DIR [--reservation-id ID | --task-id ID | --assignment-id ID | --state STATE] [--limit N] [--after ID]
  sum-route check-reservations --coordination-dir DIR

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
  --project NAME       target project, for project-restricted candidates
  --context NAME       launch context, for example work or factory
  --require CAP        required capability (repeatable)
  --min-quality N      quality floor for this assignment
  --templates-dir DIR  HC template directory (default: herdr-core config templates)

contract and inspect are read-only. explain and select write no routing state and
return the same decision; explicit --remainder-live collection uses Remainder's
own cache contract. The explicit reservation subcommands maintain caller-owned
local admission files. select prints the JSON record for the task note.
Exit 0 selected, 3 no eligible route, 2 invalid input.";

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
    match args.command.as_str() {
        "inspect" if args.template.is_none() => Err("inspect needs a template name".into()),
        "explain" | "select" if args.request.role.is_empty() => Err("--role is required".into()),
        _ => Ok(Some(args)),
    }
}

fn read_input_file(path: &PathBuf) -> std::io::Result<Vec<u8>> {
    let file = OpenOptions::new()
        .read(true)
        .custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK | libc::O_NOCTTY)
        .open(path)?;
    if !file.metadata()?.is_file() {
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
            "input file is too large",
        ));
    }
    Ok(bytes)
}

fn read(path: &PathBuf) -> Result<Vec<u8>, String> {
    read_input_file(path).map_err(|e| format!("{}: {e}", path.display()))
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

fn run(args: Args) -> Result<ExitCode, String> {
    let templates_dir = args
        .templates_dir
        .clone()
        .or_else(template::default_dir)
        .ok_or("cannot locate the HC template directory; pass --templates-dir")?;
    if args.command == "inspect" {
        let name = args.template.as_deref().unwrap_or_default();
        let facts = template::load(&templates_dir, name)
            .and_then(|t| template::inspect(&t))
            .map_err(|e| e.to_string())?;
        println!(
            "{}",
            serde_json::to_string_pretty(&facts).expect("facts serialize")
        );
        return Ok(ExitCode::SUCCESS);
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
    let policy = if automatic {
        match &args.policy {
            Some(path) => {
                let bytes = read(path)?;
                Some((Policy::parse(&bytes)?, digest::bytes(&bytes)))
            }
            None => None,
        }
    } else {
        None
    };
    let facts = if automatic {
        match &args.facts {
            Some(path) => match read_input_file(path) {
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
    let inspected_machine = local_machine();
    let preflight_inputs = Inputs {
        policy: policy.as_ref().map(|(p, rev)| (p, rev.clone())),
        helpers: helpers.as_ref(),
        facts: facts.as_ref().map(|(f, rev)| (f, rev.clone())),
        remainder: None,
        prequota: None,
        templates_dir: &templates_dir,
        inspected_machine: inspected_machine.as_deref(),
    };
    let prequota = if automatic {
        select::inspect_prequota(&args.request, &preflight_inputs)
    } else {
        None
    };
    let remainder_evidence =
        if automatic && (!args.remainder_files.is_empty() || !args.remainder_live.is_empty()) {
            let mut sets = Vec::new();
            for path in &args.remainder_files {
                sets.push(remainder::read_file(path));
            }
            for provider in &args.remainder_live {
                let mut contexts: Vec<(String, CredentialOverrides)> = Vec::new();
                if let Some(prequota) = &prequota {
                    for name in &prequota.live_templates {
                        let Some(Ok(facts)) = prequota.launches.get(name) else {
                            continue;
                        };
                        if facts.harness != *provider {
                            continue;
                        }
                        let profile = facts
                            .credential_profile
                            .clone()
                            .unwrap_or_else(|| "default".into());
                        let context = (profile, facts.env_overrides.clone());
                        if !contexts.contains(&context) {
                            contexts.push(context);
                        }
                    }
                }
                for (profile, credential_env) in contexts {
                    sets.push(remainder::invoke_with_context(
                        provider,
                        &args.remainder_bin,
                        &profile,
                        &credential_env,
                    ));
                }
            }
            Some(remainder::merge(sets))
        } else {
            None
        };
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

fn reservation_state_name(reservation: &sum_route::admission::Reservation) -> &'static str {
    match reservation.state {
        sum_route::admission::ReservationState::Reserved => "reserved",
        sum_route::admission::ReservationState::Active => "active",
        sum_route::admission::ReservationState::Uncertain => "uncertain",
        sum_route::admission::ReservationState::Settled => "settled",
        sum_route::admission::ReservationState::Failed => "failed",
        sum_route::admission::ReservationState::Released => "released",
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
            reservation_output(&reservation)
        }
        "commit" => reservation_output(&store.commit(
            required(&options, "--reservation-id")?,
            required(&options, "--policy-revision")?,
            required(&options, "--template-revision")?,
            &admission_limits(&options)?,
        )?),
        "release" => reservation_output(&store.release(required(&options, "--reservation-id")?)?),
        "reconcile" => reservation_output(&store.reconcile(
            required(&options, "--reservation-id")?,
            required(&options, "--evidence")?,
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
    if matches!(
        raw.first().map(String::as_str),
        Some(
            "reserve" | "commit" | "release" | "reconcile" | "reservations" | "check-reservations"
        )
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
