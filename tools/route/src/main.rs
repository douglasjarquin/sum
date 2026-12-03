//! `sum-route`: short-lived, read-only command interface over the routing library.

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::path::PathBuf;
use std::process::ExitCode;

use sum_route::digest;
use sum_route::policy::{self, Facts, Policy};
use sum_route::select::{self, Decision, Inputs, Outcome, Request};
use sum_route::template;

const USAGE: &str = "\
usage:
  sum-route inspect <template> [--templates-dir DIR]
  sum-route explain --role ROLE [options] [--json]
  sum-route select  --role ROLE [options] [--previous DECISION.json]

options:
  --policy FILE        private routing policy (version 1)
  --helpers FILE       factory helpers.json; fixed entries stay pins, {\"auto\": true} opts in
  --facts FILE         normalized capacity facts (version 1); absent means unknown
  --pin TEMPLATE       the user's current explicit choice; overrides policy and helpers
  --prefer-template T  prefer an already eligible template as a tie-breaker only
  --prefer-machine M   prefer already eligible candidates restricted to M as a tie-breaker only
  --machine NAME       verified local hostname the launch will run on; remote names are refused
  --project NAME       target project, for project-restricted candidates
  --context NAME       launch context, for example work or factory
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

fn read(path: &PathBuf) -> Result<Vec<u8>, String> {
    fs::read(path).map_err(|e| format!("{}: {e}", path.display()))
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
            Some(path) => match fs::read(path) {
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
    let inputs = Inputs {
        policy: policy.as_ref().map(|(p, rev)| (p, rev.clone())),
        helpers: helpers.as_ref(),
        facts: facts.as_ref().map(|(f, rev)| (f, rev.clone())),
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

fn main() -> ExitCode {
    let raw: Vec<String> = std::env::args().skip(1).collect();
    if raw.is_empty() {
        println!("{USAGE}");
        return ExitCode::from(2);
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
