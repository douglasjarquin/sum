//! Policy behavior against synthetic HC templates and fake executables.

#[path = "common/mod.rs"]
mod common;

use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::process::Command;

use sum_route::digest;
use sum_route::policy::{self, Facts, Policy};
use sum_route::select::{self, Decision, Inputs, Outcome, Request, Source};
use sum_route::template;

/// A disposable machine: HC template directory plus fake agent programs.
struct Lab {
    root: PathBuf,
}

impl Lab {
    fn new() -> Self {
        let root = common::canonical_fixture_root("lab");
        fs::create_dir_all(root.join("templates")).unwrap();
        fs::create_dir_all(root.join("bin")).unwrap();
        let lab = Lab { root };
        for program in ["devin", "grok", "codex", "claude"] {
            lab.program(program);
        }
        lab
    }

    fn program(&self, name: &str) -> String {
        let path = self.root.join("bin").join(name);
        fs::write(&path, "#!/bin/sh\nexit 0\n").unwrap();
        fs::set_permissions(&path, fs::Permissions::from_mode(0o755)).unwrap();
        path.to_string_lossy().into_owned()
    }

    fn bin(&self, name: &str) -> String {
        self.root
            .join("bin")
            .join(name)
            .to_string_lossy()
            .into_owned()
    }

    fn template(&self, name: &str, description: &str, command: &str, submit: &str) {
        let text = format!(
            "---\ndescription: {description}\ncommand: {command}\nsubmit: {submit}\n---\nFollow the assigned brief.\n"
        );
        fs::write(self.root.join("templates").join(format!("{name}.md")), text).unwrap();
    }

    fn template_body(&self, name: &str, command: &str, body: &str) {
        let text = format!("---\ncommand: {command}\nsubmit: enter\n---\n{body}\n");
        fs::write(self.root.join("templates").join(format!("{name}.md")), text).unwrap();
    }

    /// The issue's initial operator inventory, with synthetic local paths.
    fn inventory(&self) {
        let devin = self.bin("devin");
        let grok = self.bin("grok");
        let codex = self.bin("codex");
        self.template(
            "devin-swe2-high",
            "SWE-2 High",
            &format!("'{devin}' '--model' 'swe-2' '--permission-mode' 'dangerous'"),
            "enter",
        );
        self.template(
            "devin-swe21-high",
            "SWE-2.1 High",
            &format!("'{devin}' '--model' 'swe-2.1' '--permission-mode' 'dangerous'"),
            "enter",
        );
        self.template(
            "grok-4-7-high-worker",
            "Grok 4.7 high worker",
            &format!("'/usr/bin/env' 'GROK_HOME=/synthetic' '{grok}' '--permission-mode' 'bypassPermissions'"),
            "enter",
        );
        self.template(
            "codex-astra-62-med-fast",
            "GPT-6.2-Astra medium",
            &format!(
                "'{codex}' '--no-daemon' '--model' 'gpt-6.2-astra' '-s' 'read-only' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'"
            ),
            "tab",
        );
        self.template(
            "grok-4-7-high",
            "Grok 4.7 high reviewer",
            &format!("'{grok}' '--permission-mode' 'bypassPermissions'"),
            "enter",
        );
    }

    fn launch_digest(&self, name: &str) -> String {
        let dir = self.root.join("templates");
        template::launch_digest(&template::load(&dir, name).unwrap()).unwrap()
    }

    fn policy_json(&self) -> String {
        let digests = [
            "devin-swe2-high",
            "devin-swe21-high",
            "grok-4-7-high-worker",
            "codex-astra-62-med-fast",
            "grok-4-7-high",
        ]
        .map(|name| self.launch_digest(name));
        format!(
            r#"{{
  "version": 1,
  "templates": {{
    "devin-swe2-high": {{"capabilities": ["code"], "quality": 2, "contexts": ["work", "factory"],
      "approved": {{"executable": "{devin}", "permission": "permission-mode=dangerous", "launch_digest": "{d0}"}}}},
    "devin-swe21-high": {{"capabilities": ["code"], "quality": 3,
      "approved": {{"executable": "{devin}", "permission": "permission-mode=dangerous", "launch_digest": "{d1}"}}}},
    "grok-4-7-high-worker": {{"capabilities": ["code"], "quality": 3, "machines": ["studio"], "allowance": {{"context": "synthetic-grok-home"}},
      "approved": {{"executable": "{grok}", "env_wrapper": "/usr/bin/env", "permission": "permission-mode=bypassPermissions", "launch_digest": "{d2}"}}}},
    "codex-astra-62-med-fast": {{"capabilities": ["review"], "quality": 3,
      "approved": {{"executable": "{codex}", "permission": "ask-for-approval=never,config:approvals_reviewer=user,config:web_search=disabled,sandbox=read-only", "launch_digest": "{d3}"}}}},
    "grok-4-7-high": {{"capabilities": ["review"], "quality": 3, "projects": ["example/app"],
      "approved": {{"executable": "{grok}", "permission": "permission-mode=bypassPermissions", "launch_digest": "{d4}"}}}}
  }},
  "roles": {{
    "build": {{"preference": ["devin-swe21-high", "grok-4-7-high-worker", "devin-swe2-high"], "min_quality": 2}},
    "repair": {{"preference": ["devin-swe21-high", "devin-swe2-high"], "fallback": "none"}},
    "review": {{"preference": ["codex-astra-62-med-fast", "grok-4-7-high"], "require": ["review"],
      "unknown_quota": "deny"}}
  }}
}}"#,
            devin = self.bin("devin"),
            grok = self.bin("grok"),
            codex = self.bin("codex"),
            d0 = digests[0],
            d1 = digests[1],
            d2 = digests[2],
            d3 = digests[3],
            d4 = digests[4],
        )
    }

    fn limited_policy_json(&self) -> String {
        self.policy_json().replacen(
            r#""capabilities": ["code"], "quality": 3,"#,
            r#""capabilities": ["code"], "quality": 3, "max_concurrent": 1,"#,
            1,
        )
    }

    fn path_var(&self) -> String {
        self.root.join("bin").to_string_lossy().into_owned()
    }

    fn decide(&self, request: &Request, policy: Option<&str>, facts: Option<&str>) -> Decision {
        self.decide_with(request, policy, None, facts)
    }

    fn decide_with(
        &self,
        request: &Request,
        policy: Option<&str>,
        helpers: Option<&str>,
        facts: Option<&str>,
    ) -> Decision {
        let policy = policy.map(|p| {
            (
                Policy::parse(p.as_bytes()).unwrap(),
                digest::bytes(p.as_bytes()),
            )
        });
        let helpers = helpers.map(|h| policy::parse_helpers(h.as_bytes()).unwrap());
        let facts = facts.map(|f| {
            (
                Facts::parse(f.as_bytes()).unwrap(),
                digest::bytes(f.as_bytes()),
            )
        });
        let dir = self.root.join("templates");
        let inputs = Inputs {
            policy: policy.as_ref().map(|(p, r)| (p, r.clone())),
            helpers: helpers.as_ref(),
            facts: facts.as_ref().map(|(f, r)| (f, r.clone())),
            remainder: None,
            prequota: None,
            fixed_launch: None,
            templates_dir: &dir,
            inspected_machine: Some("studio"),
        };
        select::decide(request, &inputs)
    }
}

impl Drop for Lab {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.root);
    }
}

fn request(role: &str) -> Request {
    Request {
        role: role.into(),
        machine: Some("studio".into()),
        project: Some("example/app".into()),
        context: Some("work".into()),
        ..Request::default()
    }
}

fn reasons_for<'a>(decision: &'a Decision, template: &str) -> &'a [String] {
    &decision
        .candidates
        .iter()
        .find(|c| c.template == template)
        .unwrap()
        .reasons
}

#[test]
fn caller_preferences_only_order_already_eligible_candidates() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy_json();

    let mut preferred = request("build");
    preferred.prefer_template = Some("grok-4-7-high-worker".into());
    let decision = lab.decide(&preferred, Some(&policy), None);
    assert_eq!(decision.outcome, Outcome::Selected);
    assert_eq!(decision.template.as_deref(), Some("grok-4-7-high-worker"));
    assert!(decision.reasons.contains(&"caller-preference".to_string()));

    let mut machine_preferred = request("build");
    machine_preferred.prefer_machine = Some("studio".into());
    let decision = lab.decide(&machine_preferred, Some(&policy), None);
    assert_eq!(decision.template.as_deref(), Some("grok-4-7-high-worker"));

    let mut ineligible = request("build");
    ineligible.min_quality = Some(3);
    ineligible.prefer_template = Some("devin-swe2-high".into());
    let decision = lab.decide(&ineligible, Some(&policy), None);
    assert_eq!(decision.template.as_deref(), Some("devin-swe21-high"));
    assert!(reasons_for(&decision, "devin-swe2-high").contains(&"below-quality-floor".to_string()));

    let mut pinned = request("build");
    pinned.pin = Some("devin-swe2-high".into());
    pinned.prefer_template = Some("grok-4-7-high-worker".into());
    let decision = lab.decide(&pinned, Some(&policy), None);
    assert_eq!(decision.source, Source::UserPin);
    assert_eq!(decision.template.as_deref(), Some("devin-swe2-high"));
}

#[test]
fn foreign_prefer_machine_does_not_reorder_local_templates() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy_json().replacen(
        r#""machines": ["studio"]"#,
        r#""machines": ["studio", "other-host"]"#,
        1,
    );

    let mut foreign = request("build");
    foreign.prefer_machine = Some("other-host".into());
    let decision = lab.decide(&foreign, Some(&policy), None);
    assert_eq!(decision.outcome, Outcome::Selected);
    assert_eq!(decision.template.as_deref(), Some("devin-swe21-high"));
    assert!(!decision.reasons.contains(&"caller-preference".to_string()));

    let mut local = request("build");
    local.prefer_machine = Some("studio".into());
    let decision = lab.decide(&local, Some(&policy), None);
    assert_eq!(decision.template.as_deref(), Some("grok-4-7-high-worker"));
    assert!(decision.reasons.contains(&"caller-preference".to_string()));
}

#[test]
fn select_and_explain_ignore_foreign_prefer_machine_identically() {
    let lab = Lab::new();
    lab.inventory();
    let machine = local_machine();
    let policy_json = lab.policy_json().replacen(
        r#""machines": ["studio"]"#,
        &format!(r#""machines": ["{machine}", "other-host"]"#),
        1,
    );
    let policy = lab.root.join("routing.json");
    fs::write(&policy, policy_json).unwrap();
    let templates = lab.root.join("templates");
    let base = [
        "--role",
        "build",
        "--policy",
        policy.to_str().unwrap(),
        "--templates-dir",
        templates.to_str().unwrap(),
        "--machine",
        &machine,
        "--prefer-machine",
        "other-host",
    ];

    let (code, explained) = cli(&lab, &[&["explain"], &base[..], &["--json"]].concat());
    assert_eq!(code, 0, "{explained}");
    let (code, selected) = cli(&lab, &[&["select"], &base[..]].concat());
    assert_eq!(code, 0, "{selected}");
    assert_eq!(explained, selected);
    let decision: serde_json::Value = serde_json::from_str(&selected).unwrap();
    assert_eq!(decision["template"], "devin-swe21-high");
    assert!(
        !decision["reasons"]
            .as_array()
            .unwrap()
            .contains(&serde_json::json!("caller-preference")),
        "foreign machine affinity reordered local templates: {decision}"
    );
}

#[test]
fn select_cli_accepts_preference_hints_without_weakening_eligibility() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.root.join("routing.json");
    fs::write(&policy, lab.policy_json()).unwrap();
    let templates = lab.root.join("templates");
    let machine = local_machine();
    let (code, stdout, stderr) = cli_full(
        &lab,
        &[
            "select",
            "--role",
            "build",
            "--policy",
            policy.to_str().unwrap(),
            "--machine",
            &machine,
            "--prefer-template",
            "devin-swe2-high",
            "--min-quality",
            "3",
            "--templates-dir",
            templates.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 0, "{stderr}");
    let decision: serde_json::Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(decision["template"], "devin-swe21-high");
    assert_eq!(decision["prefer_template"], "devin-swe2-high");
}

#[test]
fn unpinned_role_selects_most_preferred_eligible_template() {
    let lab = Lab::new();
    lab.inventory();
    let decision = lab.decide(&request("build"), Some(&lab.policy_json()), None);
    assert_eq!(decision.outcome, Outcome::Selected);
    assert_eq!(decision.source, Source::Policy);
    assert_eq!(decision.template.as_deref(), Some("devin-swe21-high"));
    assert_eq!(
        decision.reasons,
        ["policy", "preference-1", "quota-unknown"]
    );
    let launch = decision.launch.as_ref().unwrap();
    assert_eq!(launch.permission, "permission-mode=dangerous");
    assert!(
        decision
            .observations
            .iter()
            .any(|o| o.starts_with("template:devin-swe21-high@"))
    );
}

#[test]
fn policy_preference_missing_template_fails_closed_without_panicking() {
    let lab = Lab::new();
    lab.inventory();
    let mut policy = Policy::parse(lab.policy_json().as_bytes()).unwrap();
    policy.templates.remove("devin-swe21-high");
    let revision = digest::bytes(b"mutated policy");
    let dir = lab.root.join("templates");
    let inputs = Inputs {
        policy: Some((&policy, revision)),
        helpers: None,
        facts: None,
        remainder: None,
        prequota: None,
        fixed_launch: None,
        templates_dir: &dir,
        inspected_machine: Some("studio"),
    };
    let decision = select::decide(&request("build"), &inputs);
    assert_eq!(decision.outcome, Outcome::NoEligibleRoute);
    assert_eq!(decision.reasons, ["policy-invalid"]);
    assert_eq!(
        reasons_for(&decision, "devin-swe21-high"),
        ["policy-template-missing"]
    );
}

#[test]
fn current_user_pin_beats_helpers_and_policy_without_substitution() {
    let lab = Lab::new();
    lab.inventory();
    let helpers = r#"{"build": {"template": "devin-swe2-high"}}"#;
    let mut pinned = request("build");
    pinned.pin = Some("grok-4-7-high-worker".into());
    let decision = lab.decide_with(&pinned, Some(&lab.policy_json()), Some(helpers), None);
    assert_eq!(decision.source, Source::UserPin);
    assert_eq!(decision.template.as_deref(), Some("grok-4-7-high-worker"));
    assert_eq!(decision.reasons, ["user-pin"]);

    pinned.pin = Some("not-installed".into());
    let missing = lab.decide_with(&pinned, Some(&lab.policy_json()), Some(helpers), None);
    assert_eq!(missing.outcome, Outcome::NoEligibleRoute);
    assert_eq!(missing.template, None);
    assert_eq!(
        missing.reasons,
        ["pinned-template-unavailable", "template-missing"]
    );
}

#[test]
fn legacy_helpers_entries_stay_pins_and_auto_opts_in() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy_json();
    let helpers = format!(
        r#"{{"build": {{"template": "devin-swe2-high"}},
            "repair": {{"auto": true}},
            "review": {{"argv": ["{}", "--no-daemon"]}}}}"#,
        lab.bin("codex")
    );
    let build = lab.decide_with(&request("build"), Some(&policy), Some(&helpers), None);
    assert_eq!(
        (build.source, build.template.as_deref()),
        (Source::HelpersPin, Some("devin-swe2-high"))
    );
    let review = lab.decide_with(&request("review"), Some(&policy), Some(&helpers), None);
    assert_eq!(review.source, Source::HelpersPin);
    assert_eq!(
        review.argv_executable.as_deref(),
        Some(lab.bin("codex").as_str())
    );
    let repair = lab.decide_with(&request("repair"), Some(&policy), Some(&helpers), None);
    assert_eq!(
        (repair.source, repair.template.as_deref()),
        (Source::Policy, Some("devin-swe21-high"))
    );

    let without_role = lab.decide_with(&request("research"), Some(&policy), Some(&helpers), None);
    assert_eq!(without_role.reasons, ["role-not-configured"]);

    let mismatched = format!(
        r#"{{"build": {{"template": "devin-swe2-high", "argv": ["{}"]}}}}"#,
        lab.bin("devin")
    );
    // The same-name argv consistency assertion is recovery-only. Ordinary
    // fixed helper selection still uses the exact named template.
    let ordinary = lab.decide_with(&request("build"), Some(&policy), Some(&mismatched), None);
    assert_eq!(ordinary.outcome, Outcome::Selected);
    assert!(
        !ordinary
            .reasons
            .contains(&"helpers-argv-mismatch".to_string())
    );
}

#[test]
fn library_decide_enforces_helpers_auto_opt_in() {
    let lab = Lab::new();
    lab.inventory();
    let policy_text = lab.policy_json();
    let policy = Policy::parse(policy_text.as_bytes()).unwrap();
    let revision = digest::bytes(policy_text.as_bytes());
    let dir = lab.root.join("templates");
    let mut helpers = BTreeMap::new();
    helpers.insert(
        "build".to_string(),
        policy::HelperEntry {
            template: None,
            argv: None,
            auto: false,
            allowance: None,
        },
    );
    let disabled_inputs = Inputs {
        policy: Some((&policy, revision.clone())),
        helpers: Some(&helpers),
        facts: None,
        remainder: None,
        prequota: None,
        fixed_launch: None,
        templates_dir: &dir,
        inspected_machine: Some("studio"),
    };
    let disabled = select::decide(&request("build"), &disabled_inputs);
    assert_eq!(disabled.outcome, Outcome::NoEligibleRoute);
    assert_eq!(disabled.reasons, ["automatic-selection-disabled"]);
    assert_eq!(disabled.source, Source::None);

    helpers.get_mut("build").unwrap().auto = true;
    let enabled_inputs = Inputs {
        policy: Some((&policy, revision.clone())),
        helpers: Some(&helpers),
        facts: None,
        remainder: None,
        prequota: None,
        fixed_launch: None,
        templates_dir: &dir,
        inspected_machine: Some("studio"),
    };
    let enabled = select::decide(&request("build"), &enabled_inputs);
    assert_eq!(enabled.outcome, Outcome::Selected);
    assert_eq!(enabled.source, Source::Policy);
    assert_eq!(enabled.template.as_deref(), Some("devin-swe21-high"));

    let ordinary = Inputs {
        policy: Some((&policy, revision)),
        helpers: None,
        facts: None,
        remainder: None,
        prequota: None,
        fixed_launch: None,
        templates_dir: &dir,
        inspected_machine: Some("studio"),
    };
    let ordinary = select::decide(&request("build"), &ordinary);
    assert_eq!(ordinary.outcome, Outcome::Selected);
    assert_eq!(ordinary.source, Source::Policy);
    assert_eq!(ordinary.template.as_deref(), Some("devin-swe21-high"));
}

#[test]
fn eligibility_filters_run_before_ranking() {
    let lab = Lab::new();
    lab.inventory();
    let mut req = request("build");
    req.context = Some("factory".into());
    req.require.insert("code".into());
    req.min_quality = Some(3);
    let facts =
        r#"{"version": 1, "templates": {"devin-swe21-high": {"active": 1, "quota": "available"}}}"#;
    let limited = lab
        .limited_policy_json()
        .replace(r#""machines": ["studio"]"#, r#""machines": ["laptop"]"#);
    let decision = lab.decide(&req, Some(&limited), Some(facts));
    assert_eq!(decision.outcome, Outcome::NoEligibleRoute);
    assert_eq!(decision.reasons, ["no-eligible-candidate"]);
    assert_eq!(
        reasons_for(&decision, "devin-swe21-high"),
        ["concurrency-full"]
    );
    assert_eq!(
        reasons_for(&decision, "grok-4-7-high-worker"),
        ["machine-not-allowed"]
    );
    assert_eq!(
        reasons_for(&decision, "devin-swe2-high"),
        ["below-quality-floor"]
    );

    let mut review = request("review");
    review.project = Some("example/other".into());
    let facts = r#"{"version": 1, "templates": {
        "codex-astra-62-med-fast": {"quota": "exhausted", "ref": "obs-17"},
        "grok-4-7-high": {"quota": "available"}}}"#;
    let decision = lab.decide(&review, Some(&lab.policy_json()), Some(facts));
    assert_eq!(
        reasons_for(&decision, "codex-astra-62-med-fast"),
        ["quota-exhausted"]
    );
    assert_eq!(
        reasons_for(&decision, "grok-4-7-high"),
        ["project-not-allowed"]
    );
    assert!(
        decision
            .observations
            .contains(&"facts:codex-astra-62-med-fast:obs-17".to_string())
    );

    let mut unknown_machine = request("build");
    unknown_machine.machine = None;
    unknown_machine.pin = None;
    let decision = lab.decide(&unknown_machine, Some(&lab.policy_json()), None);
    assert_eq!(decision.template.as_deref(), Some("devin-swe21-high"));
    assert_eq!(decision.machine.as_deref(), Some("studio"));
    assert_eq!(
        reasons_for(&decision, "grok-4-7-high-worker"),
        Vec::<String>::new()
    );
}

#[test]
fn allowance_never_rescues_a_disallowed_candidate() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy_json().replace(
        r#""min_quality": 2}"#,
        r#""min_quality": 2, "quota": "prefer-headroom"}"#,
    );
    let policy = policy.replace(r#""machines": ["studio"]"#, r#""machines": ["laptop"]"#);
    let req = request("build");
    let facts = r#"{"version": 1, "templates": {
        "grok-4-7-high-worker": {"quota": "available"},
        "devin-swe21-high": {"quota": "low"},
        "devin-swe2-high": {"quota": "available"}}}"#;
    let decision = lab.decide(&req, Some(&policy), Some(facts));
    assert_eq!(decision.template.as_deref(), Some("devin-swe2-high"));
    assert_eq!(
        decision.reasons,
        ["policy", "preference-3", "headroom", "quota-available"]
    );
    assert_eq!(
        reasons_for(&decision, "grok-4-7-high-worker"),
        ["machine-not-allowed"]
    );
}

#[test]
fn ordering_is_deterministic_and_ignores_quota_by_default() {
    let lab = Lab::new();
    lab.inventory();
    let facts = r#"{"version": 1, "templates": {
        "devin-swe21-high": {"quota": "low"}, "devin-swe2-high": {"quota": "available"}}}"#;
    let first = lab.decide(&request("build"), Some(&lab.policy_json()), Some(facts));
    for _ in 0..5 {
        assert_eq!(
            lab.decide(&request("build"), Some(&lab.policy_json()), Some(facts)),
            first
        );
    }
    assert_eq!(first.template.as_deref(), Some("devin-swe21-high"));
    assert_eq!(first.reasons, ["policy", "preference-1", "quota-low"]);
}

#[test]
fn unknown_quota_follows_configured_policy() {
    let lab = Lab::new();
    lab.inventory();
    let allowed = lab.decide(&request("build"), Some(&lab.policy_json()), None);
    assert_eq!(allowed.outcome, Outcome::Selected);

    let denied = lab.decide(&request("review"), Some(&lab.policy_json()), None);
    assert_eq!(denied.outcome, Outcome::NoEligibleRoute);
    assert_eq!(
        reasons_for(&denied, "codex-astra-62-med-fast"),
        ["quota-unknown-denied"]
    );

    let facts =
        r#"{"version": 1, "templates": {"codex-astra-62-med-fast": {"quota": "available"}}}"#;
    let known = lab.decide(&request("review"), Some(&lab.policy_json()), Some(facts));
    assert_eq!(known.template.as_deref(), Some("codex-astra-62-med-fast"));
}

#[test]
fn fallback_none_keeps_the_first_preference_only() {
    let lab = Lab::new();
    lab.inventory();
    let facts = r#"{"version": 1, "templates": {"devin-swe21-high": {"active": 1}}}"#;
    let limited = lab.limited_policy_json();
    let decision = lab.decide(&request("repair"), Some(&limited), Some(facts));
    assert_eq!(decision.outcome, Outcome::NoEligibleRoute);
    assert_eq!(
        decision.reasons,
        ["no-eligible-candidate", "fallback-not-permitted"]
    );

    let build = lab.decide(&request("build"), Some(&limited), Some(facts));
    assert_eq!(build.template.as_deref(), Some("grok-4-7-high-worker"));
    assert_eq!(
        build.reasons,
        ["policy", "preference-2", "fallback", "quota-unknown"]
    );
}

#[test]
fn changed_templates_lose_approval_but_harmless_edits_do_not() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy_json();
    let before = lab.decide(&request("build"), Some(&policy), None);

    // Description/body edit: still approved, explained as a harmless revision.
    lab.template(
        "devin-swe21-high",
        "SWE-2.1 High (renamed label)",
        &format!(
            "'{}' '--model' 'swe-2.1' '--permission-mode' 'dangerous'",
            lab.bin("devin")
        ),
        "enter",
    );
    let relabeled = lab.decide(&request("build"), Some(&policy), None);
    assert_eq!(relabeled.template, before.template);
    assert_eq!(select::changes(&before, &relabeled), ["template-revised"]);

    // Renamed binary: the old executable approval does not carry over.
    let renamed = lab.program("devin-1.2.3");
    lab.template(
        "devin-swe21-high",
        "SWE-2.1 High",
        &format!("'{renamed}' '--model' 'swe-2.1' '--permission-mode' 'dangerous'"),
        "enter",
    );
    let moved = lab.decide(&request("build"), Some(&policy), None);
    assert_eq!(
        reasons_for(&moved, "devin-swe21-high"),
        ["executable-changed"]
    );
    assert_eq!(moved.template.as_deref(), Some("grok-4-7-high-worker"));
    assert_eq!(
        select::changes(&before, &moved),
        ["selection-changed:devin-swe21-high->grok-4-7-high-worker"]
    );

    // Changed permission mode: ineligible until the policy approves it.
    lab.template(
        "devin-swe21-high",
        "SWE-2.1 High",
        &format!(
            "'{}' '--model' 'swe-2.1' '--permission-mode' 'smart'",
            lab.bin("devin")
        ),
        "enter",
    );
    let loosened = lab.decide(&request("build"), Some(&policy), None);
    assert_eq!(
        reasons_for(&loosened, "devin-swe21-high"),
        ["permission-unverifiable", "permission-changed"]
    );

    // A strict launch digest pin catches any launch-relevant edit, such as submit behavior.
    lab.template(
        "devin-swe21-high",
        "SWE-2.1 High",
        &format!(
            "'{}' '--model' 'swe-2.1' '--permission-mode' 'dangerous'",
            lab.bin("devin")
        ),
        "enter",
    );
    let digest = lab
        .decide(&request("build"), Some(&policy), None)
        .launch
        .unwrap()
        .launch_digest;
    let strict = policy.clone();
    assert!(strict.contains(&digest));
    assert_eq!(
        lab.decide(&request("build"), Some(&strict), None)
            .template
            .as_deref(),
        Some("devin-swe21-high")
    );
    lab.template(
        "devin-swe21-high",
        "SWE-2.1 High",
        &format!(
            "'{}' '--model' 'swe-2.1' '--permission-mode' 'dangerous'",
            lab.bin("devin")
        ),
        "tab",
    );
    let resubmitted = lab.decide(&request("build"), Some(&strict), None);
    assert_eq!(
        reasons_for(&resubmitted, "devin-swe21-high"),
        ["launch-changed"]
    );
}

#[test]
fn codex_without_no_daemon_is_never_selected() {
    let lab = Lab::new();
    lab.inventory();
    lab.template(
        "codex-astra-62-med-fast",
        "no daemon flag",
        &format!("'{}' '-s' 'read-only' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'", lab.bin("codex")),
        "tab",
    );
    let facts =
        r#"{"version": 1, "templates": {"codex-astra-62-med-fast": {"quota": "available"}}}"#;
    let decision = lab.decide(&request("review"), Some(&lab.policy_json()), Some(facts));
    assert_eq!(
        reasons_for(&decision, "codex-astra-62-med-fast"),
        ["codex-missing-no-daemon"]
    );

    let mut pinned = request("review");
    pinned.pin = Some("codex-astra-62-med-fast".into());
    let refused = lab.decide(&pinned, None, None);
    assert_eq!(
        refused.reasons,
        ["pinned-template-unavailable", "codex-missing-no-daemon"]
    );
}

#[test]
fn missing_policy_or_role_is_a_precise_no_route() {
    let lab = Lab::new();
    lab.inventory();
    assert_eq!(
        lab.decide(&request("build"), None, None).reasons,
        ["policy-absent"]
    );
    let other = lab.decide(&request("research"), Some(&lab.policy_json()), None);
    assert_eq!(other.reasons, ["role-not-in-policy"]);
    // A blocked role does not affect an independent role's selection.
    assert_eq!(
        lab.decide(&request("build"), Some(&lab.policy_json()), None)
            .outcome,
        Outcome::Selected
    );
}

#[test]
fn operative_body_edits_require_new_approval_but_cosmetic_edits_do_not() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy_json();
    let before = lab.decide(&request("build"), Some(&policy), None);
    lab.template_body(
        "devin-swe21-high",
        &format!(
            "'{}' '--model' 'swe-2.1' '--permission-mode' 'dangerous'",
            lab.bin("devin")
        ),
        "Use the operator-approved account and opening instructions.",
    );
    let changed = lab.decide(&request("build"), Some(&policy), None);
    assert_eq!(
        reasons_for(&changed, "devin-swe21-high"),
        ["launch-changed"]
    );

    let digest = changed
        .candidates
        .iter()
        .find(|c| c.template == "devin-swe21-high")
        .map(|_| lab.launch_digest("devin-swe21-high"))
        .unwrap();
    let reapproved = policy.replacen(&before.launch.as_ref().unwrap().launch_digest, &digest, 1);
    let cosmetic = template::parse(
        "devin-swe21-high",
        format!(
            "---\nname: operator label\ndescription: cosmetic\ncommand: '{}' '--model' 'swe-2.1' '--permission-mode' 'dangerous'\nsubmit: enter\n---\nUse the operator-approved account and opening instructions.\n",
            lab.bin("devin")
        )
        .as_bytes(),
    )
    .unwrap();
    assert_eq!(
        template::launch_digest(&cosmetic).unwrap(),
        digest,
        "frontmatter name and description stay cosmetic"
    );
    assert_eq!(
        lab.decide(&request("build"), Some(&reapproved), None)
            .template
            .as_deref(),
        Some("devin-swe21-high")
    );
}

#[test]
fn delimiter_spoofing_operative_fields_invalidate_standing_approval() {
    let lab = Lab::new();
    lab.inventory();
    let path = lab.root.join("templates/devin-swe21-high.md");
    let write_template = |operative: &str, body: &str| {
        fs::write(
            &path,
            format!(
                "---\ndescription: SWE-2.1 High\ncommand: '{}' '--model' 'swe-2.1' '--permission-mode' 'dangerous'\n{}---\n{}\n",
                lab.bin("devin"),
                operative,
                body
            ),
        )
        .unwrap();
    };

    write_template("submit: a\nstop: b\n", "Follow the assigned brief.");
    let policy = lab.policy_json();
    assert_eq!(
        lab.decide(&request("build"), Some(&policy), None)
            .template
            .as_deref(),
        Some("devin-swe21-high")
    );

    write_template("submit: a\0stop\0b\n", "Follow the assigned brief.");
    let spoofed = lab.decide(&request("build"), Some(&policy), None);
    assert_eq!(
        reasons_for(&spoofed, "devin-swe21-high"),
        ["launch-changed"]
    );

    write_template(
        "submit: a\nstop: b\n",
        "Follow the assigned brief.\0stop\0boundary",
    );
    let bounded_body = lab.decide(&request("build"), Some(&policy), None);
    assert_eq!(
        reasons_for(&bounded_body, "devin-swe21-high"),
        ["launch-changed"]
    );
}

#[test]
fn unverified_machine_never_uses_local_executable_facts() {
    let lab = Lab::new();
    lab.inventory();
    let mut req = request("build");
    req.machine = Some("laptop".into());
    let decision = lab.decide(&req, Some(&lab.policy_json()), None);
    assert_eq!(decision.outcome, Outcome::NoEligibleRoute);
    assert_eq!(decision.reasons, ["machine-unverified"]);
    assert!(decision.candidates.is_empty());
}

#[test]
fn occupancy_limits_fail_closed_when_unverifiable() {
    let lab = Lab::new();
    lab.inventory();
    let limited = lab.limited_policy_json();
    let unknown = lab.decide(&request("build"), Some(&limited), None);
    assert_eq!(
        reasons_for(&unknown, "devin-swe21-high"),
        ["concurrency-unknown"]
    );

    let zero = limited.replacen(r#""max_concurrent": 1"#, r#""max_concurrent": 0"#, 1);
    let facts = r#"{"version": 1, "templates": {"devin-swe21-high": {"active": 0}}}"#;
    let blocked = lab.decide(&request("build"), Some(&zero), Some(facts));
    assert_eq!(
        reasons_for(&blocked, "devin-swe21-high"),
        ["concurrency-full"]
    );
}

#[test]
fn argv_pins_are_inspected_and_digest_compared() {
    let lab = Lab::new();
    lab.inventory();
    let codex = lab.bin("codex");
    let helpers = format!(r#"{{"review": {{"argv": ["{codex}", "--no-daemon"]}}}}"#);
    let selected = lab.decide_with(&request("review"), None, Some(&helpers), None);
    assert_eq!(selected.outcome, Outcome::Selected);
    assert!(selected.argv_digest.is_some());
    assert_eq!(selected.launch.as_ref().unwrap().permission, "inherited");

    let changed_helpers =
        format!(r#"{{"review": {{"argv": ["{codex}", "--no-daemon", "--model", "x"]}}}}"#);
    let changed = lab.decide_with(&request("review"), None, Some(&changed_helpers), None);
    assert_eq!(select::changes(&selected, &changed), ["launch-changed"]);

    let no_daemon_missing = format!(r#"{{"review": {{"argv": ["{codex}"]}}}}"#);
    let refused = lab.decide_with(&request("review"), None, Some(&no_daemon_missing), None);
    assert_eq!(
        refused.reasons,
        ["pinned-argv-unavailable", "codex-missing-no-daemon"]
    );

    let unexecutable = lab.root.join("bin/claude");
    fs::write(&unexecutable, "#!/bin/sh\n").unwrap();
    fs::set_permissions(&unexecutable, fs::Permissions::from_mode(0o644)).unwrap();
    let bad = format!(
        r#"{{"review": {{"argv": ["{}"]}}}}"#,
        unexecutable.to_string_lossy()
    );
    let refused = lab.decide_with(&request("review"), None, Some(&bad), None);
    assert_eq!(
        refused.reasons,
        ["pinned-argv-unavailable", "executable-missing"]
    );
}

#[test]
fn decision_records_request_context_for_audit() {
    let lab = Lab::new();
    lab.inventory();
    let mut req = request("build");
    req.require.insert("code".into());
    req.min_quality = Some(3);
    let decision = lab.decide(&req, Some(&lab.policy_json()), None);
    assert_eq!(decision.project.as_deref(), Some("example/app"));
    assert_eq!(decision.context.as_deref(), Some("work"));
    assert!(decision.require.contains("code"));
    assert_eq!(decision.min_quality, Some(3));
    assert_eq!(decision.effective_min_quality, 3);
    assert!(decision.effective_require.contains("code"));
    assert!(decision.policy_revision.is_some());

    let mut review = request("review");
    review.require.insert("trace".into());
    let decision = lab.decide(&review, Some(&lab.policy_json()), None);
    assert!(decision.effective_require.contains("review"));
    assert!(decision.effective_require.contains("trace"));
}

#[test]
fn positional_and_end_of_options_arguments_fail_closed_in_selection() {
    let lab = Lab::new();
    lab.inventory();
    for (name, suffix, diagnostic) in [
        (
            "codex-positional",
            "'prompt' '--sandbox' 'read-only'",
            "positional arguments are not interactive",
        ),
        (
            "codex-end-of-options",
            "'--' '--sandbox' 'read-only'",
            "literal arguments after end-of-options are not interactive",
        ),
    ] {
        lab.template(
            name,
            "invalid interactive form",
            &format!("'{}' '--no-daemon' {suffix}", lab.bin("codex")),
            "tab",
        );
        let err = template::inspect(&template::load(&lab.root.join("templates"), name).unwrap())
            .unwrap_err()
            .to_string();
        assert!(err.contains(diagnostic), "{err}");

        let mut pinned = request("review");
        pinned.pin = Some(name.into());
        let decision = lab.decide(&pinned, None, None);
        assert_eq!(decision.outcome, Outcome::NoEligibleRoute);
        assert_eq!(
            decision.reasons,
            ["pinned-template-unavailable", "template-malformed"]
        );
    }
}

#[test]
fn noninteractive_and_incomplete_codex_commands_are_never_selected() {
    let lab = Lab::new();
    lab.inventory();
    for (name, suffix) in [
        ("codex-exec-help", "'exec' '--help'"),
        ("codex-exec", "'exec'"),
        ("codex-missing-model-value", "'--model'"),
    ] {
        lab.template(
            name,
            "cannot receive an interactive assignment",
            &format!("'{}' '--no-daemon' {suffix}", lab.bin("codex")),
            "tab",
        );
        let mut pinned = request("review");
        pinned.pin = Some(name.into());
        let refused = lab.decide(&pinned, None, None);
        assert_eq!(refused.outcome, Outcome::NoEligibleRoute);
        assert_eq!(
            refused.reasons,
            ["pinned-template-unavailable", "template-malformed"],
            "{name}"
        );

        let role = format!(
            r#"{{"version":1,"templates":{{"{name}":{{"approved":{{"executable":"{}","permission":"inherited","launch_digest":"{}"}}}}}},"roles":{{"review":{{"preference":["{name}"]}}}}}}"#,
            fs::canonicalize(lab.bin("codex"))
                .unwrap()
                .to_string_lossy(),
            lab.launch_digest(name),
        );
        let automatic = lab.decide(&request("review"), Some(&role), None);
        assert_eq!(automatic.outcome, Outcome::NoEligibleRoute, "{name}");
        assert_eq!(
            reasons_for(&automatic, name),
            ["template-malformed"],
            "{name}"
        );
    }
}

#[test]
fn fixed_argv_interactive_form_and_option_arity_fail_closed() {
    let lab = Lab::new();
    lab.inventory();
    let codex = lab.bin("codex");
    for argv in [
        format!(r#"{{"review": {{"argv": ["{codex}", "--no-daemon", "exec"]}}}}"#),
        format!(r#"{{"review": {{"argv": ["{codex}", "--no-daemon", "--model"]}}}}"#),
        format!(
            r#"{{"review": {{"argv": ["{codex}", "--no-daemon", "--", "--sandbox", "read-only"]}}}}"#
        ),
    ] {
        let decision = lab.decide_with(&request("review"), None, Some(&argv), None);
        assert_eq!(decision.outcome, Outcome::NoEligibleRoute);
        assert_eq!(
            decision.reasons,
            ["pinned-argv-unavailable", "template-malformed"]
        );
    }
}

#[test]
fn codex_symlink_identity_and_retargeting_are_bound() {
    use std::os::unix::fs::symlink;

    let lab = Lab::new();
    lab.inventory();
    let codex = lab.bin("codex");
    let worker = lab.root.join("bin/worker");
    symlink(&codex, &worker).unwrap();
    lab.template(
        "codex-astra-62-med-fast",
        "aliased codex",
        &format!(
            "'{}' '--model' 'gpt-6.2-astra' '-s' 'read-only' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'",
            worker.to_string_lossy()
        ),
        "tab",
    );
    let facts =
        r#"{"version": 1, "templates": {"codex-astra-62-med-fast": {"quota": "available"}}}"#;
    let decision = lab.decide(&request("review"), Some(&lab.policy_json()), Some(facts));
    assert_eq!(
        reasons_for(&decision, "codex-astra-62-med-fast"),
        ["codex-missing-no-daemon"]
    );

    lab.template(
        "codex-astra-62-med-fast",
        "aliased codex",
        &format!(
            "'{}' '--no-daemon' '--model' 'gpt-6.2-astra' '-s' 'read-only' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'",
            worker.to_string_lossy()
        ),
        "tab",
    );
    let policy = lab.policy_json();
    let selected = lab.decide(&request("review"), Some(&policy), Some(facts));
    assert_eq!(
        selected.template.as_deref(),
        Some("codex-astra-62-med-fast")
    );
    let launch = selected.launch.as_ref().unwrap();
    assert_eq!(launch.launch_executable.as_deref(), worker.to_str());
    assert_eq!(
        launch.executable.as_deref(),
        fs::canonicalize(&codex).unwrap().to_str()
    );

    let retarget = lab.bin("codex-1.2.3");
    fs::copy(&codex, &retarget).unwrap();
    fs::remove_file(&worker).unwrap();
    symlink(&retarget, &worker).unwrap();
    let retargeted = lab.decide(&request("review"), Some(&policy), Some(facts));
    assert_eq!(
        reasons_for(&retargeted, "codex-astra-62-med-fast"),
        ["executable-changed"]
    );
}

#[test]
fn conflicting_or_unknown_symlink_harness_identity_fails_closed() {
    use std::os::unix::fs::symlink;

    let lab = Lab::new();
    lab.inventory();
    let alias_dir = lab.root.join("aliases");
    fs::create_dir_all(&alias_dir).unwrap();
    let conflict = alias_dir.join("grok");
    symlink(lab.bin("codex"), &conflict).unwrap();
    lab.template_body(
        "conflicted-alias",
        &format!("'{}'", conflict.to_string_lossy()),
        "Conflicting harness identity.",
    );
    let mut pinned = request("build");
    pinned.pin = Some("conflicted-alias".into());
    let decision = lab.decide(&pinned, None, None);
    assert_eq!(
        decision.reasons,
        ["pinned-template-unavailable", "template-malformed"]
    );

    let unknown_target = lab.bin("agent-host");
    fs::copy(lab.bin("codex"), &unknown_target).unwrap();
    let unknown = alias_dir.join("worker");
    symlink(&unknown_target, &unknown).unwrap();
    lab.template_body(
        "unknown-alias",
        &format!("'{}'", unknown.to_string_lossy()),
        "Unknown harness identity.",
    );
    pinned.pin = Some("unknown-alias".into());
    let decision = lab.decide(&pinned, None, None);
    assert_eq!(
        decision.reasons,
        ["pinned-template-unavailable", "template-malformed"]
    );
}

#[test]
fn failed_requested_pins_are_recorded_and_compared() {
    let lab = Lab::new();
    lab.inventory();
    let mut first = request("build");
    first.pin = Some("missing-one".into());
    let first = lab.decide(&first, None, None);
    assert_eq!(first.outcome, Outcome::NoEligibleRoute);
    assert_eq!(first.template, None);
    assert_eq!(first.requested_pin.as_deref(), Some("missing-one"));

    let mut second = request("build");
    second.pin = Some("missing-two".into());
    let second = lab.decide(&second, None, None);
    assert_eq!(second.requested_pin.as_deref(), Some("missing-two"));
    assert_eq!(
        select::changes(&first, &second),
        ["pin-changed:missing-one->missing-two"]
    );

    let helpers = r#"{"build":{"template":"missing-fixed"}}"#;
    let fixed = lab.decide_with(&request("build"), None, Some(helpers), None);
    assert_eq!(fixed.requested_pin.as_deref(), Some("missing-fixed"));
}

fn local_machine() -> String {
    let output = Command::new("/bin/hostname").output().unwrap();
    String::from_utf8(output.stdout).unwrap().trim().to_string()
}

fn cli_full(lab: &Lab, args: &[&str]) -> (i32, String, String) {
    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args(args)
        .env("PATH", lab.path_var())
        .output()
        .unwrap();
    (
        output.status.code().unwrap(),
        String::from_utf8(output.stdout).unwrap(),
        String::from_utf8(output.stderr).unwrap(),
    )
}

fn cli(lab: &Lab, args: &[&str]) -> (i32, String) {
    let (code, stdout, _) = cli_full(lab, args);
    (code, stdout)
}

fn snapshot(root: &Path) -> BTreeMap<PathBuf, (Vec<u8>, std::time::SystemTime)> {
    let mut files = BTreeMap::new();
    let mut stack = vec![root.to_path_buf()];
    while let Some(dir) = stack.pop() {
        for entry in fs::read_dir(dir).unwrap() {
            let path = entry.unwrap().path();
            if path.is_dir() {
                stack.push(path);
            } else {
                let modified = fs::metadata(&path).unwrap().modified().unwrap();
                files.insert(path.clone(), (fs::read(&path).unwrap(), modified));
            }
        }
    }
    files
}

#[test]
fn cli_preview_is_side_effect_free_and_agrees_with_select() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.root.join("routing.json");
    let machine = local_machine();
    fs::write(
        &policy,
        lab.policy_json()
            .replace("\"studio\"", &format!("\"{machine}\"")),
    )
    .unwrap();
    let previous = lab.root.join("previous.json");
    let before = snapshot(&lab.root);
    let templates = lab.root.join("templates");
    let base = [
        "--role",
        "build",
        "--policy",
        policy.to_str().unwrap(),
        "--templates-dir",
        templates.to_str().unwrap(),
        "--machine",
        &machine,
        "--context",
        "work",
    ];

    let (code, preview) = cli(&lab, &[&["explain"], &base[..], &["--json"]].concat());
    assert_eq!(code, 0);
    let (code, selected) = cli(&lab, &[&["select"], &base[..]].concat());
    assert_eq!(code, 0);
    assert_eq!(preview, selected);
    assert_eq!(
        snapshot(&lab.root),
        before,
        "explain/select must not write anything"
    );

    let (code, text) = cli(&lab, &[&["explain"], &base[..]].concat());
    assert_eq!(code, 0);
    assert!(
        text.starts_with("role build: selected devin-swe21-high\n"),
        "{text}"
    );

    fs::write(&previous, &selected).unwrap();
    let with_previous = [
        &["select"],
        &base[..],
        &["--previous", previous.to_str().unwrap()],
    ]
    .concat();
    let (_, unchanged) = cli(&lab, &with_previous);
    let unchanged: serde_json::Value = serde_json::from_str(&unchanged).unwrap();
    assert_eq!(unchanged["changes"], serde_json::json!([]));

    fs::remove_file(lab.root.join("bin/devin")).unwrap();
    let (code, changed) = cli(&lab, &with_previous);
    assert_eq!(code, 0);
    let changed: serde_json::Value = serde_json::from_str(&changed).unwrap();
    assert_eq!(changed["template"], "grok-4-7-high-worker");
    assert_eq!(
        changed["changes"],
        serde_json::json!(["selection-changed:devin-swe21-high->grok-4-7-high-worker"])
    );
}

#[test]
fn unavailable_pin_comparison_does_not_invent_a_same_template_selection() {
    let lab = Lab::new();
    lab.inventory();
    let templates = lab.root.join("templates");
    let machine = local_machine();
    let base = [
        "select",
        "--role",
        "build",
        "--pin",
        "devin-swe21-high",
        "--templates-dir",
        templates.to_str().unwrap(),
        "--machine",
        &machine,
    ];
    let (code, first) = cli(&lab, &base);
    assert_eq!(code, 0, "{first}");
    let previous = lab.root.join("previous.json");
    fs::write(&previous, &first).unwrap();

    fs::set_permissions(
        lab.root.join("bin/devin"),
        fs::Permissions::from_mode(0o644),
    )
    .unwrap();
    let mut args = base.to_vec();
    args.push("--previous");
    args.push(previous.to_str().unwrap());
    let (code, output) = cli(&lab, &args);
    assert_eq!(code, 3, "{output}");
    let value: serde_json::Value = serde_json::from_str(&output).unwrap();
    assert_eq!(value["outcome"], "no-eligible-route");
    assert_eq!(value["requested_pin"], "devin-swe21-high");
    assert_eq!(
        value["changes"],
        serde_json::json!(["selection-changed:devin-swe21-high->none"])
    );
    assert!(
        !output.contains("selection-changed:devin-swe21-high->devin-swe21-high"),
        "{output}"
    );
}

#[test]
fn missing_facts_file_means_unknown_capacity_not_invalid_input() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.root.join("routing.json");
    fs::write(&policy, lab.policy_json()).unwrap();
    let missing = lab.root.join("absent-facts.json");
    let templates = lab.root.join("templates");
    let (code, stdout, stderr) = cli_full(
        &lab,
        &[
            "select",
            "--role",
            "build",
            "--policy",
            policy.to_str().unwrap(),
            "--facts",
            missing.to_str().unwrap(),
            "--templates-dir",
            templates.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 0, "{stderr}");
    let decision: serde_json::Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(decision["facts_revision"], serde_json::Value::Null);
    assert_eq!(decision["template"], "devin-swe21-high");
}

#[test]
fn diagnostics_never_echo_private_env_values_or_option_arguments() {
    let lab = Lab::new();
    let sentinel = "sum-route-test-sentinel-secret";
    lab.template(
        "secret-bearing",
        "secret bearing",
        &format!("'/usr/bin/env' '--unsupported={sentinel}' 'TOKEN={sentinel}' 'sh'"),
        "enter",
    );
    let templates = lab.root.join("templates");
    let (code, stdout, stderr) = cli_full(
        &lab,
        &[
            "inspect",
            "secret-bearing",
            "--templates-dir",
            templates.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 2);
    assert!(!stdout.contains(sentinel), "stdout leaked secret: {stdout}");
    assert!(!stderr.contains(sentinel), "stderr leaked secret: {stderr}");
    assert!(stderr.contains("unsupported env wrapper option"));

    lab.template(
        "secret-bearing",
        "secret bearing",
        &format!(
            "'/usr/bin/env' 'TOKEN={sentinel}' 'PATH={}' 'grok'",
            lab.root.join("bin").to_string_lossy()
        ),
        "enter",
    );
    let (code, stdout, stderr) = cli_full(
        &lab,
        &[
            "inspect",
            "secret-bearing",
            "--templates-dir",
            templates.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 0, "{stderr}");
    assert!(!stdout.contains(sentinel), "stdout leaked secret: {stdout}");
    assert!(!stderr.contains(sentinel), "stderr leaked secret: {stderr}");
}

#[test]
fn cli_reports_no_route_and_invalid_input_distinctly() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.root.join("routing.json");
    fs::write(&policy, lab.policy_json()).unwrap();
    let templates = lab.root.join("templates");
    let (code, out) = cli(
        &lab,
        &[
            "select",
            "--role",
            "review",
            "--policy",
            policy.to_str().unwrap(),
            "--templates-dir",
            templates.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 3);
    let value: serde_json::Value = serde_json::from_str(&out).unwrap();
    assert_eq!(value["outcome"], "no-eligible-route");
    assert_eq!(
        value["reasons"],
        serde_json::json!(["no-eligible-candidate"])
    );

    fs::write(&policy, r#"{"version": 9, "templates": {}, "roles": {}}"#).unwrap();
    let (code, _) = cli(
        &lab,
        &[
            "select",
            "--role",
            "build",
            "--policy",
            policy.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 2);
    let (code, _) = cli(&lab, &["select"]);
    assert_eq!(code, 2);

    let (code, inspected) = cli(
        &lab,
        &[
            "inspect",
            "grok-4-7-high-worker",
            "--templates-dir",
            templates.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 0);
    let facts: serde_json::Value = serde_json::from_str(&inspected).unwrap();
    assert_eq!(facts["env_keys"], serde_json::json!(["GROK_HOME"]));
    assert!(
        !inspected.contains("/synthetic"),
        "env values must not be reported"
    );
}

#[test]
fn help_is_only_an_option_and_end_of_options_allows_hyphen_template_names() {
    let lab = Lab::new();
    lab.inventory();
    lab.template_body(
        "-nightly",
        &format!("'{}'", lab.bin("claude")),
        "A hyphen-prefixed template name.",
    );
    let templates = lab.root.join("templates");

    let (code, stdout, stderr) = cli_full(
        &lab,
        &[
            "select",
            "--role",
            "build",
            "--pin",
            "-h",
            "--templates-dir",
            templates.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 3, "{stderr}");
    let decision: serde_json::Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(decision["requested_pin"], "-h");
    assert_eq!(
        decision["reasons"],
        serde_json::json!(["pinned-template-unavailable", "template-missing"])
    );
    assert!(
        !stdout.contains("usage:"),
        "pin operand printed usage: {stdout}"
    );

    let (code, stdout, stderr) = cli_full(
        &lab,
        &[
            "inspect",
            "--templates-dir",
            templates.to_str().unwrap(),
            "--",
            "-nightly",
        ],
    );
    assert_eq!(code, 0, "{stderr}");
    let facts: serde_json::Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(facts["template"], "-nightly");

    let (code, stdout, _) = cli_full(&lab, &["select", "--role", "build", "--help"]);
    assert_eq!(code, 0);
    assert!(stdout.contains("usage:"), "{stdout}");
}

fn template_policy_json(template_name: &str, executable: &str, wrapper: Option<&str>) -> String {
    let wrapper = wrapper
        .map(|path| format!(r#", "env_wrapper": "{path}""#))
        .unwrap_or_default();
    format!(
        r#"{{"version":1,"templates":{{"{template_name}":{{"approved":{{"executable":"{executable}"{wrapper},"permission":"inherited","launch_digest":"sha256:0000000000000000000000000000000000000000000000000000000000000000"}}}}}},"roles":{{"build":{{"preference":["{template_name}"]}}}}}}"#
    )
}

#[test]
fn hc_template_rejections_are_never_selected() {
    let lab = Lab::new();
    lab.inventory();
    let hidden = format!(
        "---\ncommand: '{}' '--model' 'swe-2'\nsubmit: enter\n---\nHidden.\n",
        lab.bin("devin")
    );
    fs::write(lab.root.join("templates/.hidden.md"), hidden).unwrap();
    let mut pinned = request("build");
    pinned.pin = Some(".hidden".into());
    let decision = lab.decide(&pinned, None, None);
    assert_eq!(
        decision.reasons,
        ["pinned-template-unavailable", "template-name-invalid"]
    );

    // Even if a caller bypasses policy validation, automatic selection applies
    // the same HC hidden-name lookup rule instead of selecting the file.
    let hidden_policy = template_policy_json(".hidden", &lab.bin("devin"), None);
    let policy: Policy = serde_json::from_str(&hidden_policy).unwrap();
    let dir = lab.root.join("templates");
    let revision = digest::bytes(hidden_policy.as_bytes());
    let inputs = Inputs {
        policy: Some((&policy, revision)),
        helpers: None,
        facts: None,
        remainder: None,
        prequota: None,
        fixed_launch: None,
        templates_dir: &dir,
        inspected_machine: Some("studio"),
    };
    let automatic = select::decide(&request("build"), &inputs);
    assert_eq!(automatic.outcome, Outcome::NoEligibleRoute);
    assert_eq!(
        reasons_for(&automatic, ".hidden"),
        ["template-name-invalid"]
    );

    // An invalid earlier paste_gap_ms duplicate still makes the template malformed.
    fs::write(
        lab.root.join("templates/bad-gap.md"),
        format!(
            "---\ncommand: '{}'\npaste_gap_ms: nope\npaste_gap_ms: 10\nsubmit: enter\n---\nBody.\n",
            lab.bin("devin")
        ),
    )
    .unwrap();
    pinned.pin = Some("bad-gap".into());
    let decision = lab.decide(&pinned, None, None);
    assert_eq!(
        decision.reasons,
        ["pinned-template-unavailable", "template-malformed"]
    );
    let policy = template_policy_json("bad-gap", &lab.bin("devin"), None);
    let automatic = lab.decide(&request("build"), Some(&policy), None);
    assert_eq!(automatic.outcome, Outcome::NoEligibleRoute);
    assert_eq!(reasons_for(&automatic, "bad-gap"), ["template-malformed"]);
}

#[test]
fn portable_env_form_selects_and_platform_options_fail_closed() {
    let lab = Lab::new();
    lab.inventory();
    let path_dir = lab.root.join("bin").to_string_lossy().into_owned();
    let grok = lab.bin("grok");
    lab.template_body(
        "portable-env",
        &format!("'/usr/bin/env' 'PATH={path_dir}' 'grok' '--permission-mode' 'bypassPermissions'"),
        "Use the portable wrapper.",
    );
    let mut pinned = request("build");
    pinned.pin = Some("portable-env".into());
    let decision = lab.decide(&pinned, None, None);
    assert_eq!(decision.outcome, Outcome::Selected);
    let launch = decision.launch.as_ref().unwrap();
    assert_eq!(launch.launch_executable.as_deref(), Some(grok.as_str()));
    assert_eq!(
        launch.executable.as_deref(),
        fs::canonicalize(&grok).unwrap().to_str()
    );
    assert_eq!(launch.executable_source, "path");
    assert_eq!(launch.env_wrapper.as_deref(), Some("/usr/bin/env"));

    lab.template_body(
        "portable-env-absolute",
        &format!("'/usr/bin/env' 'GROK_HOME=/synthetic' '{grok}'"),
        "Use the portable wrapper with an absolute program.",
    );
    pinned.pin = Some("portable-env-absolute".into());
    let decision = lab.decide(&pinned, None, None);
    assert_eq!(decision.outcome, Outcome::Selected);
    assert_eq!(
        decision
            .launch
            .as_ref()
            .unwrap()
            .launch_executable
            .as_deref(),
        Some(grok.as_str())
    );

    let digest = lab.launch_digest("portable-env");
    let canonical_grok = fs::canonicalize(&grok)
        .unwrap()
        .to_string_lossy()
        .into_owned();
    let mut policy = template_policy_json("portable-env", &canonical_grok, Some("/usr/bin/env"));
    policy = policy.replace(&"0".repeat(64), digest.trim_start_matches("sha256:"));
    policy = policy.replace(
        r#""permission":"inherited""#,
        r#""permission":"permission-mode=bypassPermissions""#,
    );
    let automatic = lab.decide(&request("build"), Some(&policy), None);
    assert_eq!(automatic.outcome, Outcome::Selected, "{:?}", automatic);
    assert_eq!(automatic.template.as_deref(), Some("portable-env"));

    let wrong_wrapper = policy.replace(
        r#""env_wrapper": "/usr/bin/env""#,
        r#""env_wrapper": "/other/env""#,
    );
    let changed = lab.decide(&request("build"), Some(&wrong_wrapper), None);
    assert_eq!(
        reasons_for(&changed, "portable-env"),
        ["env-wrapper-changed"]
    );

    for (name, command) in [
        (
            "gnu-only-env",
            "'/usr/bin/env' '--ignore-environment' 'PATH=/bin' 'sh'",
        ),
        ("clear-env", "'/usr/bin/env' '-i' 'PATH=/bin' 'sh'"),
        (
            "unset-identity",
            "'/usr/bin/env' '-u' 'HC_TERMINAL_SOCKET' '/bin/sh'",
        ),
        (
            "late-option-env",
            "'/usr/bin/env' 'PATH=/bin' '-u' 'HOME' 'sh'",
        ),
    ] {
        lab.template_body(name, command, "Unsupported wrapper.");
        pinned.pin = Some(name.into());
        let decision = lab.decide(&pinned, None, None);
        assert_eq!(
            decision.reasons,
            ["pinned-template-unavailable", "template-malformed"],
            "{name}"
        );
    }
}

#[test]
fn invalid_env_wrapper_operands_fail_closed_and_policy_selection_falls_back() {
    let lab = Lab::new();
    lab.inventory();
    let codex = lab.bin("codex");
    for (name, operands) in [
        ("env-unset-name-with-value", "'-u' 'REVIEW_MODE=old'"),
        ("env-unset-empty-name", "'-u' ''"),
        ("env-empty-assignment-name", "'=value'"),
    ] {
        lab.template_body(
            name,
            &format!("'/usr/bin/env' {operands} '{codex}' '--no-daemon'"),
            "Invalid env wrapper operands.",
        );
        assert_malformed_falls_back_to_standing_policy(&lab, name, &codex);
    }
}

#[test]
fn nul_bytes_in_argv_fail_closed_redacted_and_policy_selection_falls_back() {
    let lab = Lab::new();
    lab.inventory();
    let codex = lab.bin("codex");
    let sentinel = "sum-route-nul-sentinel";

    let mut assignment = format!("TOKEN={sentinel}");
    assignment.push('\0');
    lab.template_body(
        "env-nul-assignment-value",
        &format!("'/usr/bin/env' '{assignment}' '{codex}' '--no-daemon'"),
        "An environment value cannot contain a NUL byte.",
    );
    assert_malformed_falls_back_to_standing_policy(&lab, "env-nul-assignment-value", &codex);

    let mut model = "gpt-test".to_string();
    model.push('\0');
    lab.template_body(
        "codex-nul-option-value",
        &format!("'{codex}' '--no-daemon' '--model' '{model}'"),
        "An option value cannot contain a NUL byte.",
    );
    assert_malformed_falls_back_to_standing_policy(&lab, "codex-nul-option-value", &codex);

    let helpers = format!(
        r#"{{"build":{{"argv":["/usr/bin/env","TOKEN={sentinel}\u0000tail","{codex}","--no-daemon"]}}}}"#
    );
    let fixed = lab.decide_with(&request("build"), None, Some(&helpers), None);
    assert_eq!(
        fixed.reasons,
        ["pinned-argv-unavailable", "template-malformed"]
    );
    let serialized = serde_json::to_string(&fixed).unwrap();
    assert!(
        !serialized.contains(sentinel),
        "decision echoed fixed argv value: {serialized}"
    );

    let templates = lab.root.join("templates");
    let (code, stdout, stderr) = cli_full(
        &lab,
        &[
            "inspect",
            "env-nul-assignment-value",
            "--templates-dir",
            templates.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 2);
    assert!(
        stderr.contains("argv element contains a NUL byte"),
        "{stderr}"
    );
    assert!(!stdout.contains(sentinel), "stdout leaked value: {stdout}");
    assert!(!stderr.contains(sentinel), "stderr leaked value: {stderr}");
}

#[test]
fn user_pins_ignore_malformed_automatic_inputs_but_fixed_helpers_do_not() {
    let lab = Lab::new();
    lab.inventory();
    let bad_policy = lab.root.join("routing.json");
    let bad_facts = lab.root.join("facts.json");
    fs::write(&bad_policy, "not json").unwrap();
    fs::write(&bad_facts, "not json").unwrap();
    let templates = lab.root.join("templates");
    let common = [
        "select",
        "--role",
        "build",
        "--policy",
        bad_policy.to_str().unwrap(),
        "--facts",
        bad_facts.to_str().unwrap(),
        "--templates-dir",
        templates.to_str().unwrap(),
    ];

    let (code, stdout, stderr) = cli_full(
        &lab,
        &[&common[..], &["--pin", "devin-swe21-high"]].concat(),
    );
    assert_eq!(code, 0, "{stderr}");
    let decision: serde_json::Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(decision["source"], "user-pin");

    let helpers = lab.root.join("helpers.json");
    fs::write(&helpers, r#"{"build":{"template":"devin-swe2-high"}}"#).unwrap();
    let (code, stdout, stderr) = cli_full(
        &lab,
        &[&common[..], &["--helpers", helpers.to_str().unwrap()]].concat(),
    );
    assert_eq!(code, 2, "{stdout}");
    assert!(stderr.contains("routing policy"), "{stderr}");

    let good_policy = lab.root.join("good-routing.json");
    fs::write(&good_policy, lab.policy_json()).unwrap();
    let (code, _, _) = cli_full(
        &lab,
        &[
            "select",
            "--role",
            "build",
            "--policy",
            good_policy.to_str().unwrap(),
            "--facts",
            bad_facts.to_str().unwrap(),
            "--templates-dir",
            templates.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 2, "malformed facts must fail automatic selection");
}

#[test]
fn omitted_machine_is_recorded_as_the_inspected_hostname() {
    let lab = Lab::new();
    lab.inventory();
    let templates = lab.root.join("templates");
    let (code, stdout, stderr) = cli_full(
        &lab,
        &[
            "select",
            "--role",
            "build",
            "--pin",
            "devin-swe21-high",
            "--templates-dir",
            templates.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 0, "{stderr}");
    let decision: serde_json::Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(decision["machine"], serde_json::json!(local_machine()));
}

#[test]
fn permission_fail_closed_diagnostics_never_echo_values() {
    let lab = Lab::new();
    let sentinel = "sum-route-permission-sentinel";
    let templates = lab.root.join("templates");
    for (name, command) in [
        (
            "bad-mode",
            &format!("'{}' '--permission-mode' '{sentinel}'", lab.bin("grok")),
        ),
        (
            "bad-option",
            &format!("'{}' '--private={sentinel}'", lab.bin("grok")),
        ),
        (
            "bad-config",
            &format!(
                "'{}' '--no-daemon' '-c' 'operator_defined_key = \"{sentinel}\"'",
                lab.bin("codex")
            ),
        ),
    ] {
        lab.template_body(name, command, "Body.");
        let (code, stdout, stderr) = cli_full(
            &lab,
            &[
                "inspect",
                name,
                "--templates-dir",
                templates.to_str().unwrap(),
            ],
        );
        assert_eq!(code, 2, "{name}");
        assert!(!stdout.contains(sentinel), "stdout leaked secret: {stdout}");
        assert!(!stderr.contains(sentinel), "stderr leaked secret: {stderr}");
    }

    lab.template_body(
        "positional-permission-text",
        &format!(
            "'{}' 'prompt' '--permission-mode' '{sentinel}'",
            lab.bin("grok")
        ),
        "Body.",
    );
    let (code, stdout, stderr) = cli_full(
        &lab,
        &[
            "inspect",
            "positional-permission-text",
            "--templates-dir",
            templates.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 2, "positional arguments must fail closed: {stdout}");
    assert!(
        stderr.contains("positional arguments are not interactive"),
        "{stderr}"
    );
    assert!(!stdout.contains(sentinel));
    assert!(!stderr.contains(sentinel));
}

#[test]
fn execute_access_is_effective_not_just_any_execute_bit() {
    if unsafe { libc::geteuid() } == 0 {
        return;
    }
    let lab = Lab::new();
    lab.inventory();
    let program = lab.root.join("bin/devin-1.2.3");
    fs::write(&program, "#!/bin/sh\nexit 0\n").unwrap();
    // The owner class has no execute permission even though another class does.
    fs::set_permissions(&program, fs::Permissions::from_mode(0o001)).unwrap();
    lab.template_body(
        "execute-access",
        &format!("'{}'", program.to_string_lossy()),
        "Body.",
    );
    let mut pinned = request("build");
    pinned.pin = Some("execute-access".into());
    let decision = lab.decide(&pinned, None, None);
    assert_eq!(
        decision.reasons,
        ["pinned-template-unavailable", "executable-missing"]
    );
}

fn assert_malformed_under_pin_and_policy(lab: &Lab, name: &str) {
    let mut pinned = request("build");
    pinned.pin = Some(name.into());
    let decision = lab.decide(&pinned, None, None);
    assert_eq!(
        decision.reasons,
        ["pinned-template-unavailable", "template-malformed"],
        "{name} pin"
    );

    let executable = fs::canonicalize(lab.bin("codex"))
        .unwrap()
        .to_string_lossy()
        .into_owned();
    let policy = template_policy_json(name, &executable, None);
    let automatic = lab.decide(&request("build"), Some(&policy), None);
    assert_eq!(automatic.outcome, Outcome::NoEligibleRoute, "{name} policy");
    assert_eq!(
        reasons_for(&automatic, name),
        ["template-malformed"],
        "{name} policy"
    );
}

fn assert_malformed_falls_back_to_standing_policy(lab: &Lab, name: &str, executable: &str) {
    let mut pinned = request("build");
    pinned.pin = Some(name.into());
    let decision = lab.decide(&pinned, None, None);
    assert_eq!(
        decision.reasons,
        ["pinned-template-unavailable", "template-malformed"],
        "{name} pin"
    );

    let fallback = "devin-swe21-high";
    let fallback_executable = fs::canonicalize(lab.bin("devin"))
        .unwrap()
        .to_string_lossy()
        .into_owned();
    let bad_executable = fs::canonicalize(executable)
        .unwrap()
        .to_string_lossy()
        .into_owned();
    let policy = serde_json::json!({
        "version": 1,
        "templates": {
            name: {
                "approved": {
                    "executable": bad_executable,
                    "permission": "inherited",
                    "launch_digest": "sha256:0000000000000000000000000000000000000000000000000000000000000000"
                }
            },
            fallback: {
                "capabilities": ["code"],
                "quality": 3,
                "approved": {
                    "executable": fallback_executable,
                    "permission": "permission-mode=dangerous",
                    "launch_digest": lab.launch_digest(fallback)
                }
            }
        },
        "roles": {
            "build": {"preference": [name, fallback]}
        }
    })
    .to_string();
    let automatic = lab.decide(&request("build"), Some(&policy), None);
    assert_eq!(automatic.outcome, Outcome::Selected, "{name} policy");
    assert_eq!(
        automatic.template.as_deref(),
        Some(fallback),
        "{name} policy"
    );
    assert_eq!(
        reasons_for(&automatic, name),
        ["template-malformed"],
        "{name} policy"
    );
}

fn assert_permission_gate_case(
    lab: &Lab,
    name: &str,
    harness: &str,
    suffix: &str,
    expected_permission: &str,
    automatic_selectable: bool,
) {
    lab.template_body(
        name,
        &format!("'{}' {suffix}", lab.bin(harness)),
        "Permission posture fixture.",
    );

    let templates = lab.root.join("templates");
    let (code, stdout, stderr) = cli_full(
        lab,
        &[
            "inspect",
            name,
            "--templates-dir",
            templates.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 0, "{name} inspect: {stderr}");
    let inspected: serde_json::Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(
        inspected["permission"].as_str().unwrap(),
        expected_permission,
        "{name} inspect"
    );

    let machine = local_machine();
    let (code, stdout, stderr) = cli_full(
        lab,
        &[
            "select",
            "--role",
            "build",
            "--pin",
            name,
            "--templates-dir",
            templates.to_str().unwrap(),
            "--machine",
            &machine,
        ],
    );
    assert_eq!(code, 0, "{name} pin: {stderr}");
    let pinned: serde_json::Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(
        pinned["launch"]["permission"].as_str().unwrap(),
        expected_permission,
        "{name} pin"
    );

    let canonical = fs::canonicalize(lab.bin(harness))
        .unwrap()
        .to_string_lossy()
        .into_owned();
    let mut policy = template_policy_json(name, &canonical, None);
    policy = policy.replace(
        &"0".repeat(64),
        lab.launch_digest(name).trim_start_matches("sha256:"),
    );
    policy = policy.replace(
        r#""permission":"inherited""#,
        &format!(r#""permission":"{expected_permission}""#),
    );
    let policy_path = lab.root.join(format!("{name}-routing.json"));
    fs::write(&policy_path, policy).unwrap();
    let (code, stdout, stderr) = cli_full(
        lab,
        &[
            "select",
            "--role",
            "build",
            "--policy",
            policy_path.to_str().unwrap(),
            "--templates-dir",
            templates.to_str().unwrap(),
            "--machine",
            &machine,
        ],
    );
    let automatic: serde_json::Value = serde_json::from_str(&stdout).unwrap();
    if automatic_selectable {
        assert_eq!(code, 0, "{name} policy: {stderr}");
        assert_eq!(
            automatic["template"].as_str().unwrap(),
            name,
            "{name} policy"
        );
    } else {
        assert_eq!(code, 3, "{name} policy: {stderr}");
        assert_eq!(
            automatic["candidates"][0]["reasons"],
            serde_json::json!(["permission-unverifiable"]),
            "{name} policy"
        );
    }
}

#[test]
fn partial_or_secondary_permissions_are_not_automatically_selected() {
    let lab = Lab::new();
    lab.inventory();
    for (name, harness, suffix, expected) in [
        (
            "codex-sandbox-only",
            "codex",
            "'--no-daemon' '--sandbox' 'read-only'",
            "sandbox=read-only",
        ),
        (
            "codex-approval-only",
            "codex",
            "'--no-daemon' '-a' 'on-request'",
            "ask-for-approval=on-request",
        ),
        (
            "codex-config-sandbox-only",
            "codex",
            "'--no-daemon' '-c' 'sandbox_mode=\"read-only\"'",
            "config:sandbox_mode=read-only",
        ),
        (
            "codex-config-approval-only",
            "codex",
            "'--no-daemon' '-c' 'approval_policy=\"on-request\"'",
            "config:approval_policy=on-request",
        ),
        (
            "codex-search-only",
            "codex",
            "'--no-daemon' '--search'",
            "search",
        ),
        (
            "codex-web-search-only",
            "codex",
            "'--no-daemon' '-c' 'web_search=\"live\"'",
            "config:web_search=live",
        ),
        (
            "codex-hook-trust-only",
            "codex",
            "'--no-daemon' '--dangerously-bypass-hook-trust'",
            "dangerously-bypass-hook-trust",
        ),
        (
            "codex-approve-for-me-unbound",
            "codex",
            "'--no-daemon' '--approve-for-me'",
            "approve-for-me",
        ),
        (
            "codex-bypass-search-unbound",
            "codex",
            "'--no-daemon' '--dangerously-bypass-approvals-and-sandbox'",
            "dangerously-bypass-approvals-and-sandbox",
        ),
        (
            "codex-yolo-search-unbound",
            "codex",
            "'--no-daemon' '--yolo'",
            "dangerously-bypass-approvals-and-sandbox",
        ),
        (
            "codex-workspace-write-unbound",
            "codex",
            "'--no-daemon' '-s' 'workspace-write' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'",
            "ask-for-approval=never,config:approvals_reviewer=user,config:web_search=disabled,sandbox=workspace-write",
        ),
        (
            "codex-read-only-reviewer-unbound",
            "codex",
            "'--no-daemon' '-s' 'read-only' '-a' 'never' '-c' 'web_search=\"disabled\"'",
            "ask-for-approval=never,config:web_search=disabled,sandbox=read-only",
        ),
        (
            "codex-read-only-search-unbound",
            "codex",
            "'--no-daemon' '-s' 'read-only' '-a' 'never' '-c' 'approvals_reviewer=\"user\"'",
            "ask-for-approval=never,config:approvals_reviewer=user,sandbox=read-only",
        ),
        (
            "claude-allow-skip-only",
            "claude",
            "'--allow-dangerously-skip-permissions'",
            "allow-dangerously-skip-permissions",
        ),
        ("devin-sandbox-only", "devin", "'--sandbox'", "sandbox"),
    ] {
        assert_permission_gate_case(&lab, name, harness, suffix, expected, false);
    }
}

#[test]
fn complete_permission_postures_are_automatically_selected() {
    let lab = Lab::new();
    lab.inventory();
    for (name, harness, suffix, expected, selectable) in [
        (
            "codex-direct-complete",
            "codex",
            "'--no-daemon' '-s' 'read-only' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'",
            "ask-for-approval=never,config:approvals_reviewer=user,config:web_search=disabled,sandbox=read-only",
            true,
        ),
        (
            "codex-config-complete",
            "codex",
            "'--no-daemon' '-c' 'sandbox_mode=\"read-only\"' '-c' 'approval_policy=\"never\"' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'",
            "config:approval_policy=never,config:approvals_reviewer=user,config:sandbox_mode=read-only,config:web_search=disabled",
            true,
        ),
        (
            "codex-direct-sandbox-config-approval",
            "codex",
            "'--no-daemon' '-s' 'read-only' '-c' 'approval_policy=\"never\"' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'",
            "config:approval_policy=never,config:approvals_reviewer=user,config:web_search=disabled,sandbox=read-only",
            true,
        ),
        (
            "codex-config-sandbox-direct-approval",
            "codex",
            "'--no-daemon' '-c' 'sandbox_mode=\"read-only\"' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'",
            "ask-for-approval=never,config:approvals_reviewer=user,config:sandbox_mode=read-only,config:web_search=disabled",
            true,
        ),
        (
            "codex-workspace-write-bound",
            "codex",
            "'--no-daemon' '-s' 'workspace-write' '-a' 'on-request' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"' '-c' 'sandbox_workspace_write.network_access=false' '-c' 'sandbox_workspace_write.writable_roots=[]' '-c' 'sandbox_workspace_write.exclude_tmpdir_env_var=false' '-c' 'sandbox_workspace_write.exclude_slash_tmp=false'",
            "ask-for-approval=on-request,config:approvals_reviewer=user,config:sandbox_workspace_write.exclude_slash_tmp=false,config:sandbox_workspace_write.exclude_tmpdir_env_var=false,config:sandbox_workspace_write.network_access=false,config:sandbox_workspace_write.writable_roots=[],config:web_search=disabled,sandbox=workspace-write",
            true,
        ),
        (
            "codex-approve-for-me-bound",
            "codex",
            "'--no-daemon' '--approve-for-me' '-c' 'web_search=\"disabled\"' '-c' 'sandbox_workspace_write.network_access=false' '-c' 'sandbox_workspace_write.writable_roots=[]' '-c' 'sandbox_workspace_write.exclude_tmpdir_env_var=false' '-c' 'sandbox_workspace_write.exclude_slash_tmp=false'",
            "approve-for-me,config:sandbox_workspace_write.exclude_slash_tmp=false,config:sandbox_workspace_write.exclude_tmpdir_env_var=false,config:sandbox_workspace_write.network_access=false,config:sandbox_workspace_write.writable_roots=[],config:web_search=disabled",
            true,
        ),
        (
            "codex-bypass-complete",
            "codex",
            "'--no-daemon' '--dangerously-bypass-approvals-and-sandbox' '-c' 'web_search=\"disabled\"'",
            "config:web_search=disabled,dangerously-bypass-approvals-and-sandbox",
            true,
        ),
        (
            "codex-yolo-complete",
            "codex",
            "'--no-daemon' '--yolo' '--search'",
            "dangerously-bypass-approvals-and-sandbox,search",
            true,
        ),
        (
            "codex-complete-with-search",
            "codex",
            "'--no-daemon' '-s' 'read-only' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '--search'",
            "ask-for-approval=never,config:approvals_reviewer=user,sandbox=read-only,search",
            true,
        ),
        (
            "claude-permission-mode-complete",
            "claude",
            "'--permission-mode' 'bypassPermissions'",
            "permission-mode=bypassPermissions",
            true,
        ),
        (
            "claude-accept-edits-ambient-unverifiable",
            "claude",
            "'--permission-mode' 'acceptEdits'",
            "permission-mode=acceptEdits",
            false,
        ),
        (
            "claude-skip-permissions-complete",
            "claude",
            "'--dangerously-skip-permissions'",
            "dangerously-skip-permissions",
            true,
        ),
        (
            "claude-allow-with-mode-complete",
            "claude",
            "'--allow-dangerously-skip-permissions' '--permission-mode' 'bypassPermissions'",
            "allow-dangerously-skip-permissions,permission-mode=bypassPermissions",
            true,
        ),
        (
            "grok-permission-mode-complete",
            "grok",
            "'--permission-mode' 'bypassPermissions'",
            "permission-mode=bypassPermissions",
            true,
        ),
        (
            "grok-accept-edits-ambient-unverifiable",
            "grok",
            "'--permission-mode' 'acceptEdits'",
            "permission-mode=acceptEdits",
            false,
        ),
        (
            "grok-always-approve-complete",
            "grok",
            "'--always-approve'",
            "always-approve",
            true,
        ),
        (
            "grok-always-approve-trust-complete",
            "grok",
            "'--always-approve' '--trust'",
            "always-approve,trust",
            true,
        ),
        (
            "devin-permission-mode-complete",
            "devin",
            "'--permission-mode' 'dangerous'",
            "permission-mode=dangerous",
            true,
        ),
        (
            "devin-permission-mode-trust-complete",
            "devin",
            "'--permission-mode' 'dangerous' '--respect-workspace-trust' 'false'",
            "permission-mode=dangerous,respect-workspace-trust=false",
            true,
        ),
        (
            "devin-smart-ambient-unverifiable",
            "devin",
            "'--permission-mode' 'smart'",
            "permission-mode=smart",
            false,
        ),
        (
            "devin-sandbox-with-mode-complete",
            "devin",
            "'--permission-mode' 'dangerous' '--sandbox'",
            "permission-mode=dangerous,sandbox",
            false,
        ),
    ] {
        assert_permission_gate_case(&lab, name, harness, suffix, expected, selectable);
    }
}

#[test]
fn codex_maximum_shell_requires_a_launch_bound_hosted_search_choice() {
    let lab = Lab::new();
    lab.inventory();
    for (alias, switch) in [
        ("bypass", "--dangerously-bypass-approvals-and-sandbox"),
        ("yolo", "--yolo"),
    ] {
        for (binding, suffix, expected, selectable) in [
            (
                "unbound",
                "",
                "dangerously-bypass-approvals-and-sandbox",
                false,
            ),
            (
                "config-bound",
                "'-c' 'web_search=\"disabled\"'",
                "config:web_search=disabled,dangerously-bypass-approvals-and-sandbox",
                true,
            ),
            (
                "search-flag-bound",
                "'--search'",
                "dangerously-bypass-approvals-and-sandbox,search",
                true,
            ),
        ] {
            let name = format!("codex-{alias}-hosted-search-{binding}");
            let suffix = format!("'--no-daemon' '{switch}' {suffix}");
            assert_permission_gate_case(
                &lab,
                &name,
                "codex",
                suffix.trim_end(),
                expected,
                selectable,
            );
        }
    }
}

#[test]
fn spaced_codex_config_permissions_are_bound_under_pin_and_policy() {
    let lab = Lab::new();
    lab.inventory();
    let codex = lab.bin("codex");
    lab.template_body(
        "codex-spaced-config",
        &format!(
            "'{codex}' '--no-daemon' '--config' 'sandbox_mode = \"read-only\"' '--config' 'approval_policy = \"never\"' '--config' 'approvals_reviewer = \"user\"' '--config' 'web_search = \"disabled\"' '--config' 'model_reasoning_effort = \"high\"'"
        ),
        "Use explicit bounded Codex settings.",
    );
    let expected = "config:approval_policy=never,config:approvals_reviewer=user,config:sandbox_mode=read-only,config:web_search=disabled";
    let mut pinned = request("build");
    pinned.pin = Some("codex-spaced-config".into());
    let decision = lab.decide(&pinned, None, None);
    assert_eq!(decision.outcome, Outcome::Selected, "{:?}", decision);
    assert_eq!(
        decision.launch.as_ref().unwrap().permission,
        expected,
        "spaced keys must be classified rather than inherited"
    );

    let canonical = fs::canonicalize(&codex)
        .unwrap()
        .to_string_lossy()
        .into_owned();
    let mut policy = template_policy_json("codex-spaced-config", &canonical, None);
    policy = policy.replace(
        &"0".repeat(64),
        lab.launch_digest("codex-spaced-config")
            .trim_start_matches("sha256:"),
    );
    policy = policy.replace(
        r#""permission":"inherited""#,
        &format!(r#""permission":"{expected}""#),
    );
    let automatic = lab.decide(&request("build"), Some(&policy), None);
    assert_eq!(automatic.outcome, Outcome::Selected, "{:?}", automatic);
    assert_eq!(automatic.template.as_deref(), Some("codex-spaced-config"));
    assert_eq!(automatic.launch.as_ref().unwrap().permission, expected);
}

#[test]
fn malformed_duplicate_and_unrecognized_codex_options_fail_closed_in_selection() {
    let lab = Lab::new();
    lab.inventory();
    let codex = lab.bin("codex");
    for (name, suffix) in [
        ("codex-duplicate-model", "'--model' 'one' '--model' 'two'"),
        ("codex-alias-model-collision", "'-m' 'one' '--model' 'two'"),
        ("codex-lone-config", "'-c' 'model'"),
        ("codex-empty-config-key", "'-c' '=x'"),
        ("codex-empty-config-value", "'-c' 'model='"),
        (
            "codex-duplicate-config-key",
            "'-c' 'model=\"one\"' '-c' 'model = \"two\"'",
        ),
        (
            "codex-unrecognized-config",
            "'-c' 'operator_defined_key = \"secret\"'",
        ),
        (
            "codex-unclassified-permission-config",
            "'-c' 'custom.sandbox_mode = \"read-only\"'",
        ),
        ("codex-duplicate-no-daemon", "'--no-daemon'"),
        (
            "codex-yolo-alias-collision",
            "'--yolo' '--dangerously-bypass-approvals-and-sandbox'",
        ),
        (
            "codex-granular-rules",
            "'-c' 'approval_policy.granular.rules=true'",
        ),
        ("codex-bare-integer-model", "'-c' 'model=123'"),
        ("codex-quoted-direct-sandbox", "'--sandbox' '\"read-only\"'"),
    ] {
        lab.template_body(
            name,
            &format!("'{codex}' '--no-daemon' {suffix}"),
            "Invalid Codex argv.",
        );
        assert_malformed_under_pin_and_policy(&lab, name);
    }

    lab.template_body(
        "codex-repeatable-config",
        &format!(
            "'{codex}' '--no-daemon' '-c' 'model=\"gpt-test\"' '--config' 'model_reasoning_effort = \"high\"'"
        ),
        "Distinct benign config keys remain repeatable.",
    );
    let mut pinned = request("build");
    pinned.pin = Some("codex-repeatable-config".into());
    let decision = lab.decide(&pinned, None, None);
    assert_eq!(decision.outcome, Outcome::Selected, "{:?}", decision);
    assert_eq!(decision.launch.as_ref().unwrap().permission, "inherited");

    let canonical = fs::canonicalize(&codex)
        .unwrap()
        .to_string_lossy()
        .into_owned();
    let mut policy = template_policy_json("codex-repeatable-config", &canonical, None);
    policy = policy.replace(
        &"0".repeat(64),
        lab.launch_digest("codex-repeatable-config")
            .trim_start_matches("sha256:"),
    );
    let automatic = lab.decide(&request("build"), Some(&policy), None);
    assert_eq!(
        automatic.outcome,
        Outcome::NoEligibleRoute,
        "{:?}",
        automatic
    );
    assert_eq!(
        reasons_for(&automatic, "codex-repeatable-config"),
        ["permission-unverifiable"]
    );
}

#[test]
fn codex_profile_permissions_are_not_automatically_selected() {
    let lab = Lab::new();
    lab.inventory();
    let codex = lab.bin("codex");
    let canonical = fs::canonicalize(&codex)
        .unwrap()
        .to_string_lossy()
        .into_owned();
    for (name, args, expected) in [
        ("codex-profile-only", "'--profile' 'tuned'", "profile"),
        (
            "codex-profile-with-explicit-modes",
            "'--profile' 'tuned' '-s' 'read-only' '-a' 'never'",
            "ask-for-approval=never,profile,sandbox=read-only",
        ),
    ] {
        lab.template_body(
            name,
            &format!("'{codex}' '--no-daemon' {args}"),
            "Use an externally defined Codex profile.",
        );
        let mut pinned = request("build");
        pinned.pin = Some(name.into());
        let decision = lab.decide(&pinned, None, None);
        assert_eq!(decision.outcome, Outcome::Selected, "{name}: {decision:?}");
        assert_eq!(decision.launch.as_ref().unwrap().permission, expected);

        let mut policy = template_policy_json(name, &canonical, None);
        policy = policy.replace(
            &"0".repeat(64),
            lab.launch_digest(name).trim_start_matches("sha256:"),
        );
        policy = policy.replace(
            r#""permission":"inherited""#,
            &format!(r#""permission":"{expected}""#),
        );
        let automatic = lab.decide(&request("build"), Some(&policy), None);
        assert_eq!(
            automatic.outcome,
            Outcome::NoEligibleRoute,
            "{name}: {automatic:?}"
        );
        assert_eq!(
            reasons_for(&automatic, name),
            ["permission-unverifiable"],
            "{name}"
        );
    }
}

#[test]
fn conflicting_permission_combinations_fail_closed_and_policy_selection_falls_back() {
    let lab = Lab::new();
    lab.inventory();
    for (name, harness, suffix) in [
        (
            "codex-approve-sandbox-conflict",
            "codex",
            "'--no-daemon' '--approve-for-me' '--sandbox' 'read-only'",
        ),
        (
            "codex-approve-approval-conflict",
            "codex",
            "'--no-daemon' '--approve-for-me' '-a' 'never'",
        ),
        (
            "codex-yolo-sandbox-conflict",
            "codex",
            "'--no-daemon' '--yolo' '--sandbox' 'read-only'",
        ),
        (
            "codex-yolo-approval-conflict",
            "codex",
            "'--no-daemon' '--yolo' '-a' 'never'",
        ),
        (
            "codex-bypass-config-approval-conflict",
            "codex",
            "'--no-daemon' '--dangerously-bypass-approvals-and-sandbox' '-c' 'approval_policy=\"never\"'",
        ),
        (
            "codex-direct-config-sandbox-conflict",
            "codex",
            "'--no-daemon' '--sandbox' 'read-only' '-c' 'sandbox_mode=\"workspace-write\"'",
        ),
        (
            "codex-direct-config-model-conflict",
            "codex",
            "'--no-daemon' '--model' 'one' '-c' 'model=\"two\"'",
        ),
        (
            "codex-search-disabled-conflict",
            "codex",
            "'--no-daemon' '--search' '-c' 'web_search=\"disabled\"'",
        ),
        (
            "claude-skip-plan-conflict",
            "claude",
            "'--dangerously-skip-permissions' '--permission-mode' 'plan'",
        ),
        (
            "grok-approve-plan-conflict",
            "grok",
            "'--always-approve' '--permission-mode' 'plan'",
        ),
        (
            "devin-autonomous-without-sandbox",
            "devin",
            "'--permission-mode' 'autonomous'",
        ),
    ] {
        lab.template_body(
            name,
            &format!("'{}' {suffix}", lab.bin(harness)),
            "Conflicting permission controls.",
        );
        assert_malformed_falls_back_to_standing_policy(&lab, name, &lab.bin(harness));
    }
}

#[test]
fn invalid_claude_effort_fails_closed_and_policy_selection_falls_back() {
    let lab = Lab::new();
    lab.inventory();
    lab.template_body(
        "claude-bogus-effort",
        &format!("'{}' '--effort' 'bogus'", lab.bin("claude")),
        "Unsupported Claude effort.",
    );
    assert_malformed_falls_back_to_standing_policy(&lab, "claude-bogus-effort", &lab.bin("claude"));
}

#[test]
fn every_supported_claude_effort_remains_pin_selectable() {
    let lab = Lab::new();
    lab.inventory();
    for effort in ["low", "medium", "high", "xhigh", "max"] {
        let name = format!("claude-effort-{effort}");
        lab.template_body(
            &name,
            &format!("'{}' '--effort' '{effort}'", lab.bin("claude")),
            "Supported Claude effort.",
        );
        let mut pinned = request("build");
        pinned.pin = Some(name.clone());
        let decision = lab.decide(&pinned, None, None);
        assert_eq!(
            decision.outcome,
            Outcome::Selected,
            "{effort}: {decision:?}"
        );
        assert_eq!(decision.template.as_deref(), Some(name.as_str()));
    }
}

#[test]
fn unsupported_claude_full_auto_fails_closed_in_selection() {
    let lab = Lab::new();
    lab.inventory();
    lab.template_body(
        "claude-full-auto",
        &format!("'{}' '--full-auto'", lab.bin("claude")),
        "The installed Claude parser rejects this removed option.",
    );
    assert_malformed_under_pin_and_policy(&lab, "claude-full-auto");
}

#[test]
fn codex_companion_binary_never_qualifies_through_a_supported_symlink_name() {
    use std::os::unix::fs::symlink;

    let lab = Lab::new();
    lab.inventory();
    let companion = lab.bin("codex-code-mode-host");
    fs::copy(lab.bin("codex"), &companion).unwrap();
    let aliases = lab.root.join("aliases");
    fs::create_dir_all(&aliases).unwrap();
    let supported_name = aliases.join("codex");
    symlink(&companion, &supported_name).unwrap();
    lab.template_body(
        "codex-companion-target",
        &format!("'{}' '--no-daemon'", supported_name.to_string_lossy()),
        "A companion binary is not the interactive Codex harness.",
    );
    assert_malformed_under_pin_and_policy(&lab, "codex-companion-target");
}

#[test]
fn malformed_codex_config_values_fail_closed_and_policy_selection_falls_back() {
    let lab = Lab::new();
    lab.inventory();
    let codex = lab.bin("codex");
    for (name, config) in [
        (
            "codex-minimal-reasoning",
            r#"model_reasoning_effort="minimal""#,
        ),
        ("codex-none-reasoning", r#"model_reasoning_effort="none""#),
        ("codex-legacy-profile-config", r#"profile="x""#),
        ("codex-unicode-config", "model=é"),
        ("codex-unicode-emoji-config", "sandbox_mode=🔒"),
    ] {
        lab.template_body(
            name,
            &format!("'{codex}' '--no-daemon' '-c' '{config}'"),
            "Invalid Codex config.",
        );
        assert_malformed_falls_back_to_standing_policy(&lab, name, &codex);
    }
}

#[test]
fn versioned_grok_companion_suffixes_fail_closed_in_selection() {
    let lab = Lab::new();
    for (name, relative) in [
        ("grok-helper-proxy", "bin/grok-1.2.3-helper-proxy"),
        (
            "grok-agent-host-mcp-server",
            ".grok/downloads/agent-host-1.2.3-mcp-server",
        ),
    ] {
        let executable = lab.root.join(relative);
        fs::create_dir_all(executable.parent().unwrap()).unwrap();
        fs::write(&executable, "#!/bin/sh\nexit 0\n").unwrap();
        fs::set_permissions(&executable, fs::Permissions::from_mode(0o755)).unwrap();
        lab.template_body(
            name,
            &format!(
                "'{}' '--permission-mode' 'bypassPermissions'",
                executable.to_string_lossy()
            ),
            "A versioned companion suffix is not a platform package.",
        );
        let mut pinned = request("build");
        pinned.pin = Some(name.into());
        let decision = lab.decide(&pinned, None, None);
        assert_eq!(
            decision.reasons,
            ["pinned-template-unavailable", "template-malformed"],
            "{name} pin"
        );

        let canonical = fs::canonicalize(&executable)
            .unwrap()
            .to_string_lossy()
            .into_owned();
        let policy = template_policy_json(name, &canonical, None);
        let automatic = lab.decide(&request("build"), Some(&policy), None);
        assert_eq!(automatic.outcome, Outcome::NoEligibleRoute, "{name} policy");
        assert_eq!(
            reasons_for(&automatic, name),
            ["template-malformed"],
            "{name} policy"
        );
    }
}

#[test]
fn same_pin_comparison_reports_request_constraint_changes() {
    let lab = Lab::new();
    lab.inventory();
    let mut before = request("build");
    before.pin = Some("devin-swe21-high".into());
    let before = lab.decide(&before, None, None);
    assert_eq!(before.outcome, Outcome::Selected);

    let mut changed_request = request("build");
    changed_request.pin = Some("devin-swe21-high".into());
    changed_request.project = Some("example/other".into());
    changed_request.context = Some("factory".into());
    changed_request.require.insert("review".into());
    changed_request.min_quality = Some(3);
    let after = lab.decide(&changed_request, None, None);
    assert_eq!(after.outcome, Outcome::Selected);
    assert_eq!(before.template, after.template);

    let changes = select::changes(&before, &after);
    assert_eq!(
        changes,
        ["project-changed", "context-changed", "filters-changed"]
    );
}

#[test]
fn known_launch_symlink_to_unrelated_target_fails_closed_in_selection() {
    use std::os::unix::fs::symlink;

    let lab = Lab::new();
    lab.inventory();
    let aliases = lab.root.join("aliases");
    fs::create_dir_all(&aliases).unwrap();
    let fake_grok = aliases.join("grok");
    symlink("/usr/bin/true", &fake_grok).unwrap();
    lab.template_body(
        "grok-unrelated-target",
        &format!("'{}'", fake_grok.to_string_lossy()),
        "A supported name cannot qualify an unrelated target.",
    );

    let mut pinned = request("build");
    pinned.pin = Some("grok-unrelated-target".into());
    let decision = lab.decide(&pinned, None, None);
    assert_eq!(
        decision.reasons,
        ["pinned-template-unavailable", "template-malformed"]
    );

    let canonical_true = fs::canonicalize("/usr/bin/true")
        .unwrap()
        .to_string_lossy()
        .into_owned();
    let policy = template_policy_json("grok-unrelated-target", &canonical_true, None);
    let automatic = lab.decide(&request("build"), Some(&policy), None);
    assert_eq!(automatic.outcome, Outcome::NoEligibleRoute);
    assert_eq!(
        reasons_for(&automatic, "grok-unrelated-target"),
        ["template-malformed"]
    );
}

#[test]
fn env_wrapper_retargeting_invalidates_selection_and_previous_revalidation() {
    use std::os::unix::fs::symlink;

    let lab = Lab::new();
    lab.inventory();
    let wrappers = lab.root.join("wrappers");
    fs::create_dir_all(&wrappers).unwrap();
    let wrapper = wrappers.join("env");
    symlink("/usr/bin/env", &wrapper).unwrap();
    let path_dir = lab.root.join("bin").to_string_lossy().into_owned();
    lab.template_body(
        "wrapped-grok",
        &format!(
            "'{}' 'PATH={path_dir}' 'grok' '--permission-mode' 'bypassPermissions'",
            wrapper.to_string_lossy()
        ),
        "Use the wrapped Grok executable.",
    );

    let mut pinned = request("build");
    pinned.pin = Some("wrapped-grok".into());
    let decision = lab.decide(&pinned, None, None);
    assert_eq!(decision.outcome, Outcome::Selected, "{:?}", decision);
    assert_eq!(
        decision.launch.as_ref().unwrap().env_wrapper.as_deref(),
        Some("/usr/bin/env")
    );

    let canonical_grok = fs::canonicalize(lab.bin("grok"))
        .unwrap()
        .to_string_lossy()
        .into_owned();
    let canonical_env = fs::canonicalize("/usr/bin/env")
        .unwrap()
        .to_string_lossy()
        .into_owned();
    let mut policy = template_policy_json("wrapped-grok", &canonical_grok, Some(&canonical_env));
    policy = policy.replace(
        &"0".repeat(64),
        lab.launch_digest("wrapped-grok")
            .trim_start_matches("sha256:"),
    );
    policy = policy.replace(
        r#""permission":"inherited""#,
        r#""permission":"permission-mode=bypassPermissions""#,
    );
    let automatic = lab.decide(&request("build"), Some(&policy), None);
    assert_eq!(automatic.outcome, Outcome::Selected, "{:?}", automatic);

    let policy_path = lab.root.join("routing.json");
    fs::write(&policy_path, &policy).unwrap();
    let templates = lab.root.join("templates");
    let machine = local_machine();
    let base = [
        "select",
        "--role",
        "build",
        "--policy",
        policy_path.to_str().unwrap(),
        "--templates-dir",
        templates.to_str().unwrap(),
        "--machine",
        &machine,
    ];
    let (code, first) = cli(&lab, &base);
    assert_eq!(code, 0, "{first}");
    let previous = lab.root.join("previous.json");
    fs::write(&previous, &first).unwrap();

    fs::remove_file(&wrapper).unwrap();
    symlink("/usr/bin/true", &wrapper).unwrap();
    let mut args = base.to_vec();
    args.push("--previous");
    args.push(previous.to_str().unwrap());
    let (code, revalidated) = cli(&lab, &args);
    assert_eq!(code, 3, "{revalidated}");
    let value: serde_json::Value = serde_json::from_str(&revalidated).unwrap();
    assert_eq!(value["outcome"], "no-eligible-route");
    assert!(
        value["changes"]
            .as_array()
            .unwrap()
            .iter()
            .any(|change| change.as_str().unwrap().starts_with("selection-changed:")),
        "retargeting the wrapper must produce a change: {value}"
    );
    assert!(
        revalidated.contains("template-malformed"),
        "non-env canonical target must fail closed: {revalidated}"
    );
}

#[test]
fn unverified_machine_preserves_explicit_pin_identity() {
    let lab = Lab::new();
    lab.inventory();
    let mut first = request("build");
    first.machine = Some("laptop".into());
    first.pin = Some("missing-one".into());
    let first = lab.decide(&first, None, None);
    assert_eq!(first.reasons, ["machine-unverified"]);
    assert_eq!(first.requested_pin.as_deref(), Some("missing-one"));

    let mut second = request("build");
    second.machine = Some("laptop".into());
    second.pin = Some("missing-two".into());
    let second = lab.decide(&second, None, None);
    assert_eq!(second.requested_pin.as_deref(), Some("missing-two"));
    assert_eq!(
        select::changes(&first, &second),
        ["pin-changed:missing-one->missing-two"]
    );
}

#[test]
fn helper_role_validation_is_role_local() {
    let lab = Lab::new();
    lab.inventory();
    let templates = lab.root.join("templates");
    let helpers = lab.root.join("helpers.json");

    for invalid_review in [r#"{}"#, r#"{"auto":true,"template":"devin-swe2-high"}"#] {
        for document in [
            format!(r#"{{"build":{{"template":"devin-swe2-high"}},"review":{invalid_review}}}"#),
            format!(
                r#"{{"version":1,"roles":{{"build":{{"template":"devin-swe2-high"}},"review":{invalid_review}}}}}"#
            ),
        ] {
            fs::write(&helpers, document).unwrap();
            let (code, stdout, stderr) = cli_full(
                &lab,
                &[
                    "select",
                    "--role",
                    "build",
                    "--helpers",
                    helpers.to_str().unwrap(),
                    "--templates-dir",
                    templates.to_str().unwrap(),
                ],
            );
            assert_eq!(code, 0, "sibling review blocked build: {stderr}");
            let decision: serde_json::Value = serde_json::from_str(&stdout).unwrap();
            assert_eq!(decision["template"], "devin-swe2-high");

            let (code, _, stderr) = cli_full(
                &lab,
                &[
                    "select",
                    "--role",
                    "review",
                    "--helpers",
                    helpers.to_str().unwrap(),
                    "--templates-dir",
                    templates.to_str().unwrap(),
                ],
            );
            assert_eq!(code, 2, "invalid requested review accepted");
            assert!(stderr.contains("helpers.json: role review"), "{stderr}");
        }
    }
}

#[test]
fn malformed_helpers_document_structure_fails_before_role_validation() {
    let lab = Lab::new();
    lab.inventory();
    let templates = lab.root.join("templates");
    let helpers = lab.root.join("helpers.json");
    let cases = [
        ("not json", "helpers.json:"),
        (
            r#"{"version":2,"roles":{"build":{"template":"devin-swe2-high"}}}"#,
            "unsupported version",
        ),
        (
            r#"{"version":1,"roles":{"build":{"template":"devin-swe2-high"}},"extra":{}}"#,
            "allows only version and roles",
        ),
        (r#"{"version":1,"roles":[]}"#, "roles must be an object"),
    ];
    for (contents, diagnostic) in cases {
        fs::write(&helpers, contents).unwrap();
        let (code, _, stderr) = cli_full(
            &lab,
            &[
                "select",
                "--role",
                "build",
                "--helpers",
                helpers.to_str().unwrap(),
                "--templates-dir",
                templates.to_str().unwrap(),
            ],
        );
        assert_eq!(code, 2, "malformed helpers accepted");
        assert!(stderr.contains(diagnostic), "{stderr}");
    }
}

#[test]
fn duplicate_helper_keys_are_rejected_in_both_formats() {
    let lab = Lab::new();
    lab.inventory();
    let templates = lab.root.join("templates");
    let helpers = lab.root.join("helpers.json");
    let documents = [
        r#"{"build":{"template":"devin-swe2-high","template":"devin-swe21-high"}}"#,
        r#"{"version":1,"roles":{"build":{"template":"devin-swe2-high","template":"devin-swe21-high"}}}"#,
        r#"{"version":2,"version":1,"roles":{"build":{"template":"devin-swe2-high"}}}"#,
        r#"{"version":1,"roles":{"build":{"template":"devin-swe2-high"},"build":{"template":"devin-swe21-high"}}}"#,
        r#"{"build":{"template":"devin-swe2-high"},"build":{"template":"devin-swe21-high"}}"#,
    ];
    for document in documents {
        fs::write(&helpers, document).unwrap();
        let (code, _, stderr) = cli_full(
            &lab,
            &[
                "select",
                "--role",
                "build",
                "--helpers",
                helpers.to_str().unwrap(),
                "--templates-dir",
                templates.to_str().unwrap(),
            ],
        );
        assert_eq!(code, 2, "duplicate keys accepted in {document}");
        assert!(stderr.contains("helpers.json:"), "{stderr}");
        assert!(stderr.contains("duplicate"), "{stderr}");
    }
}

#[test]
fn malformed_helper_values_are_redacted_in_cli_diagnostics() {
    let lab = Lab::new();
    lab.inventory();
    let templates = lab.root.join("templates");
    let helpers = lab.root.join("helpers.json");
    let marker = "PRIVATE_ENV_SECRET_MARKER_991";
    let cases = [
        (
            r#"{"version":1,"roles":{"build":{"argv":"env SECRET=MARKER devin"}}}"#,
            "role build field argv must be an array of strings",
        ),
        (
            r#"{"version":1,"roles":{"build":{"template":{"secret":"MARKER"}}}}"#,
            "role build field template must be a string",
        ),
        (
            r#"{"version":1,"roles":{"build":{"auto":"MARKER"}}}"#,
            "role build field auto must be a boolean",
        ),
        (
            r#"{"version":1,"roles":{"build":{"argv":["/bin/sh",{"secret":"MARKER"}]}}}"#,
            "role build field argv must be an array of strings",
        ),
        (
            r#"{"version":1,"roles":{"build":[{"secret":"MARKER"}]}}"#,
            "role build must be an object",
        ),
        (
            r#"{"version":"MARKER","roles":{"build":{"template":"devin-swe2-high"}}}"#,
            "version must be a number",
        ),
        (
            r#"{"version":1,"roles":"MARKER"}"#,
            "roles must be an object",
        ),
    ];
    for (template, expected) in cases {
        fs::write(&helpers, template.replace("MARKER", marker)).unwrap();
        let (code, stdout, stderr) = cli_full(
            &lab,
            &[
                "select",
                "--role",
                "build",
                "--helpers",
                helpers.to_str().unwrap(),
                "--templates-dir",
                templates.to_str().unwrap(),
            ],
        );
        assert_eq!(code, 2, "malformed helper accepted: {template}");
        assert!(stderr.contains("helpers.json:"), "{stderr}");
        assert!(stderr.contains(expected), "{stderr}");
        assert!(!stdout.contains(marker), "stdout leaked secret: {stdout}");
        assert!(!stderr.contains(marker), "stderr leaked secret: {stderr}");
    }
}

#[test]
fn delimiter_safe_fixed_template_selection_supports_hyphen_names() {
    let lab = Lab::new();
    let program = lab.bin("devin");
    fs::create_dir_all(lab.root.join("bin")).unwrap();
    fs::write(&program, "#!/bin/sh\nexit 0\n").unwrap();
    lab.template_body(
        "-build",
        &format!("'{}' '--permission-mode' 'dangerous'", program),
        "Hyphen-leading template.",
    );
    let templates = lab.root.join("templates");
    let (code, stdout, stderr) = cli_full(
        &lab,
        &[
            "select",
            "--role",
            "build",
            "--pin",
            "-build",
            "--templates-dir",
            templates.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 0, "{stderr}");
    let decision: serde_json::Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(decision["template"], "-build");

    let (code, _, stderr) = cli_full(
        &lab,
        &[
            "inspect",
            "--templates-dir",
            templates.to_str().unwrap(),
            "--",
            "-build",
        ],
    );
    assert_eq!(code, 0, "{stderr}");
}

fn evidence_set(json: &str) -> sum_route::remainder::EvidenceSet {
    sum_route::remainder::EvidenceSet::parse(json.as_bytes(), "fixture")
}

fn live_evidence_set(
    json: &str,
    provider: &str,
    context: &str,
) -> sum_route::remainder::EvidenceSet {
    let mut set = evidence_set(json);
    for observation in &mut set.observations {
        if observation.provider == provider {
            observation
                .extra
                .remove(sum_route::remainder::COLLECTION_CONTEXT_KEY);
            observation.collection_context = Some(context.to_string());
        }
    }
    set
}

fn approved_grok_context() -> String {
    sum_route::remainder::collection_context_id(
        "grok",
        "default",
        &[("GROK_HOME".to_string(), Some("/synthetic".to_string()))],
    )
}

fn decide_with_evidence(
    lab: &Lab,
    policy_text: &str,
    evidence: &sum_route::remainder::EvidenceSet,
) -> Decision {
    decide_request_with_evidence(lab, policy_text, &request("build"), evidence)
}

fn decide_request_with_evidence(
    lab: &Lab,
    policy_text: &str,
    request: &Request,
    evidence: &sum_route::remainder::EvidenceSet,
) -> Decision {
    let policy = Policy::parse(policy_text.as_bytes()).unwrap();
    let revision = digest::bytes(policy_text.as_bytes());
    let dir = lab.root.join("templates");
    let inputs = Inputs {
        policy: Some((&policy, revision)),
        helpers: None,
        facts: None,
        remainder: Some(evidence),
        prequota: None,
        fixed_launch: None,
        templates_dir: &dir,
        inspected_machine: Some("studio"),
    };
    select::decide(request, &inputs)
}

fn remainder_fixture(
    provider: &str,
    binding: &str,
    account: &str,
    state: &str,
    amount: Option<f64>,
    reset: &str,
) -> String {
    let mut limit =
        serde_json::json!({"id":"remaining","field":"remaining","state":state,"reset_at":reset});
    if let Some(amount) = amount {
        limit["amount"] = amount.into();
    }
    serde_json::json!({
        "schema_version":"v1","provider":provider,"profile":"default",
        "account":{"binding":binding,"last_observed":account},
        "source":{"kind":"fixture","name":format!("{provider}-context")},
        "observed_at":sum_route::remainder::current_time(),"freshness":"fresh","outcome":"complete",
        "windows":[{"id":if provider=="devin"{"daily"}else if provider=="grok"{"credits"}else{"weekly"},"scope":"account","unit":"percent","limits":[limit]}]
    }).to_string()
}

fn approved_grok_collection_fixture(
    binding: &str,
    state: &str,
    amount: Option<f64>,
    reset: &str,
) -> String {
    let raw = remainder_fixture("grok", binding, "acct", state, amount, reset);
    let mut value: serde_json::Value = serde_json::from_str(&raw).unwrap();
    value[sum_route::remainder::COLLECTION_CONTEXT_KEY] =
        serde_json::json!(sum_route::remainder::collection_context_id(
            "grok",
            "default",
            &[("GROK_HOME".to_string(), Some("/synthetic".to_string()))],
        ));
    value.to_string()
}

#[test]
fn remainder_zero_unknown_stale_unavailable_and_historical_binding_have_distinct_behavior() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy_json();
    for (state, amount, expected_template, expected_reason) in [
        ("zero", Some(0.0), "grok-4-7-high-worker", "allowance-fresh"),
        (
            "defined",
            Some(20.0),
            "devin-swe21-high",
            "allowance-fresh-historical-binding",
        ),
    ] {
        let devin = remainder_fixture(
            "devin",
            "historical",
            "acct",
            state,
            amount,
            "2999-03-09T00:00:00Z",
        );
        let grok = approved_grok_collection_fixture(
            "verified",
            "defined",
            Some(50.0),
            "2999-03-10T00:00:00Z",
        );
        let evidence = live_evidence_set(
            &format!("{{\"observations\":[{devin},{grok}]}}"),
            "grok",
            &approved_grok_context(),
        );
        assert!(
            evidence.diagnostics.is_empty(),
            "{:?}",
            evidence.diagnostics
        );
        let decision = decide_with_evidence(&lab, &policy, &evidence);
        assert_eq!(
            decision.template.as_deref(),
            Some(expected_template),
            "state {state}: {:?}",
            decision.candidates
        );
        assert!(
            decision
                .reasons
                .iter()
                .any(|reason| reason == expected_reason),
            "{:?}",
            decision.reasons
        );
    }
    let stale = remainder_fixture(
        "devin",
        "verified",
        "acct",
        "defined",
        Some(90.0),
        "2999-03-09T00:00:00Z",
    )
    .replace(r#""freshness":"fresh""#, r#""freshness":"stale""#);
    let evidence = evidence_set(&stale);
    let decision = decide_with_evidence(&lab, &policy, &evidence);
    let devin_candidate = decision
        .candidates
        .iter()
        .find(|c| c.template == "devin-swe21-high")
        .unwrap();
    assert_eq!(
        devin_candidate.allowance.as_ref().unwrap().status,
        sum_route::remainder::AllowanceStatus::Stale
    );
    let malformed = evidence_set("not json");
    assert!(malformed.observations.is_empty());
    assert_eq!(malformed.diagnostics.len(), 1);
}

#[test]
fn caller_preference_orders_but_never_promotes_remainder_ineligible_candidates() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy_json();
    let devin = remainder_fixture(
        "devin",
        "historical",
        "acct",
        "defined",
        Some(20.0),
        "2999-03-09T00:00:00Z",
    );
    let usable_grok =
        approved_grok_collection_fixture("verified", "defined", Some(50.0), "2999-03-10T00:00:00Z");
    let evidence = live_evidence_set(
        &format!("{{\"observations\":[{devin},{usable_grok}]}}"),
        "grok",
        &approved_grok_context(),
    );
    let mut preferred = request("build");
    preferred.prefer_template = Some("grok-4-7-high-worker".into());
    let decision = decide_request_with_evidence(&lab, &policy, &preferred, &evidence);
    assert_eq!(decision.template.as_deref(), Some("grok-4-7-high-worker"));
    assert!(decision.reasons.contains(&"caller-preference".to_string()));

    let zero_grok =
        approved_grok_collection_fixture("verified", "zero", Some(0.0), "2999-03-10T00:00:00Z");
    let evidence = live_evidence_set(
        &format!("{{\"observations\":[{devin},{zero_grok}]}}"),
        "grok",
        &approved_grok_context(),
    );
    let decision = decide_request_with_evidence(&lab, &policy, &preferred, &evidence);
    assert_eq!(decision.template.as_deref(), Some("devin-swe21-high"));
    assert!(reasons_for(&decision, "grok-4-7-high-worker").contains(&"allowance-zero".to_string()));
}

#[test]
fn remainder_expiring_included_allowance_and_shared_pool_are_explained() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy_json();
    let devin = remainder_fixture(
        "devin",
        "verified",
        "shared-acct",
        "defined",
        Some(30.0),
        "2999-03-08T08:00:00Z",
    );
    let grok = remainder_fixture(
        "grok",
        "verified",
        "shared-acct",
        "defined",
        Some(80.0),
        "2999-03-10T00:00:00Z",
    );
    let evidence = live_evidence_set(
        &format!("{{\"observations\":[{devin},{grok}]}}"),
        "grok",
        &approved_grok_context(),
    );
    let decision = decide_with_evidence(&lab, &policy, &evidence);
    assert_eq!(decision.template.as_deref(), Some("devin-swe21-high"));
    let devin_result = decision
        .candidates
        .iter()
        .find(|c| c.template == "devin-swe21-high")
        .unwrap();
    let devin2_result = decision
        .candidates
        .iter()
        .find(|c| c.template == "devin-swe2-high")
        .unwrap();
    assert_eq!(
        devin_result.allowance.as_ref().unwrap().pool_key,
        devin2_result.allowance.as_ref().unwrap().pool_key
    );
    assert!(
        devin_result
            .allowance
            .as_ref()
            .unwrap()
            .windows
            .iter()
            .any(|w| w == "daily")
    );
}

#[test]
fn paid_and_saved_reset_are_separate_explicit_routes_never_inferred() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy_json().replacen(
        r#""capabilities": ["code"], "quality": 3,"#,
        r#""capabilities": ["code"], "quality": 3, "spend": {"prefer_included": true, "paid": {"authorization": "standing", "enforcement": "estimate-only", "estimate": {"amount": 2, "unit": "credits"}}, "saved_reset": {"capability": "supported", "authorization": "denied"}},"#,
        1,
    );
    let devin = remainder_fixture(
        "devin",
        "verified",
        "acct",
        "zero",
        Some(0.0),
        "2999-03-08T08:00:00Z",
    );
    let evidence = evidence_set(&devin);
    let decision = decide_with_evidence(&lab, &policy, &evidence);
    assert_eq!(decision.template.as_deref(), Some("devin-swe21-high"));
    assert!(
        decision.reasons.iter().any(|r| r == "spend-paid"),
        "{:?}",
        decision.reasons
    );
    let spend = decision.candidates[0].spend.as_ref().unwrap();
    assert_eq!(
        spend.paid_enforcement,
        sum_route::policy::SpendEnforcement::EstimateOnly
    );
}

#[test]
fn fresh_unknown_effective_quota_is_denied_after_spend_evaluation() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy_json();
    let codex = remainder_fixture(
        "codex",
        "verified",
        "acct",
        "unknown",
        None,
        "2999-03-09T00:00:00Z",
    );
    let evidence = evidence_set(&codex);
    let decision = {
        let policy_value = Policy::parse(policy.as_bytes()).unwrap();
        let revision = digest::bytes(policy.as_bytes());
        let dir = lab.root.join("templates");
        let inputs = Inputs {
            policy: Some((&policy_value, revision)),
            helpers: None,
            facts: None,
            remainder: Some(&evidence),
            prequota: None,
            fixed_launch: None,
            templates_dir: &dir,
            inspected_machine: Some("studio"),
        };
        select::decide(&request("review"), &inputs)
    };
    let codex_candidate = decision
        .candidates
        .iter()
        .find(|candidate| candidate.template == "codex-astra-62-med-fast")
        .unwrap();
    assert!(!codex_candidate.eligible);
    assert_eq!(codex_candidate.quota, sum_route::policy::Quota::Unknown);
    assert_eq!(
        codex_candidate.spend.as_ref().unwrap().route,
        select::SpendRoute::None
    );
    assert!(
        codex_candidate
            .reasons
            .iter()
            .any(|reason| reason == "quota-unknown-denied"),
        "{:?}",
        codex_candidate.reasons
    );
}

#[test]
fn fresh_non_default_profile_cannot_admit_default_template() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy_json();
    let codex = remainder_fixture(
        "codex",
        "verified",
        "acct",
        "defined",
        Some(80.0),
        "2999-03-09T00:00:00Z",
    )
    .replace(r#""profile":"default""#, r#""profile":"other-profile""#);
    let evidence = evidence_set(&codex);
    let decision = {
        let policy_value = Policy::parse(policy.as_bytes()).unwrap();
        let revision = digest::bytes(policy.as_bytes());
        let dir = lab.root.join("templates");
        let inputs = Inputs {
            policy: Some((&policy_value, revision)),
            helpers: None,
            facts: None,
            remainder: Some(&evidence),
            prequota: None,
            fixed_launch: None,
            templates_dir: &dir,
            inspected_machine: Some("studio"),
        };
        select::decide(&request("review"), &inputs)
    };
    let codex_candidate = decision
        .candidates
        .iter()
        .find(|candidate| candidate.template == "codex-astra-62-med-fast")
        .unwrap();
    assert!(!codex_candidate.eligible);
    let allowance = codex_candidate.allowance.as_ref().unwrap();
    assert_eq!(
        allowance.status,
        sum_route::remainder::AllowanceStatus::Unknown
    );
    assert!(allowance.windows.is_empty());
}

#[test]
fn usable_partial_included_route_outranks_fresh_zero_paid_fallback() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy_json().replacen(
        r#""capabilities": ["code"], "quality": 3,"#,
        r#""capabilities": ["code"], "quality": 3, "spend": {"prefer_included": true, "paid": {"authorization": "standing", "enforcement": "estimate-only"}, "saved_reset": {"capability": "unsupported", "authorization": "denied"}},"#,
        1,
    );
    let mut policy_json: serde_json::Value = serde_json::from_str(&policy).unwrap();
    policy_json["roles"]["build"]["quota"] = "prefer-headroom".into();
    let policy = serde_json::to_string(&policy_json).unwrap();
    let devin = remainder_fixture(
        "devin",
        "verified",
        "acct",
        "zero",
        Some(0.0),
        "2999-03-08T08:00:00Z",
    );
    let grok =
        approved_grok_collection_fixture("verified", "defined", Some(50.0), "2999-03-10T00:00:00Z")
            .replace(r#""outcome":"complete""#, r#""outcome":"partial""#);
    let evidence = live_evidence_set(
        &format!("{{\"observations\":[{devin},{grok}]}}"),
        "grok",
        &approved_grok_context(),
    );
    let decision = decide_with_evidence(&lab, &policy, &evidence);
    assert_eq!(
        decision.template.as_deref(),
        Some("grok-4-7-high-worker"),
        "{:?}",
        decision.candidates
    );
}

fn remainder_cli_files(lab: &Lab, evidence: &str) -> (PathBuf, PathBuf, PathBuf) {
    let policy_path = lab.root.join("routing-remainder.json");
    let evidence_path = lab.root.join("remainder.json");
    let templates = lab.root.join("templates");
    fs::write(&policy_path, lab.policy_json()).unwrap();
    fs::write(&evidence_path, evidence).unwrap();
    (policy_path, evidence_path, templates)
}

#[test]
fn cli_redacts_opaque_window_identity_and_malformed_time_fails_cleanly() {
    let lab = Lab::new();
    lab.inventory();
    let marker = "/Users/example/secret-path";
    let mut policy: serde_json::Value = serde_json::from_str(&lab.policy_json()).unwrap();
    policy["templates"]["devin-swe21-high"]["allowance"] = serde_json::json!({
        "windows": [marker]
    });
    let policy_path = lab.root.join("routing-redaction.json");
    fs::write(&policy_path, serde_json::to_string_pretty(&policy).unwrap()).unwrap();
    let evidence = remainder_fixture(
        "devin",
        "verified",
        "acct",
        "defined",
        Some(80.0),
        "2999-03-09T00:00:00Z",
    )
    .replace(r#""id":"daily""#, &format!(r#""id":"{marker}""#));
    let evidence_path = lab.root.join("remainder-redaction.json");
    fs::write(&evidence_path, evidence).unwrap();
    let templates = lab.root.join("templates");
    for command in ["select", "explain"] {
        let (code, stdout, stderr) = cli_full(
            &lab,
            &[
                command,
                "--role",
                "build",
                "--policy",
                policy_path.to_str().unwrap(),
                "--remainder-file",
                evidence_path.to_str().unwrap(),
                "--templates-dir",
                templates.to_str().unwrap(),
            ],
        );
        assert_eq!(code, 0, "{command}: {stderr}");
        assert!(
            !stdout.contains(marker),
            "{command} leaked marker: {stdout}"
        );
        assert!(
            !stderr.contains(marker),
            "{command} leaked marker: {stderr}"
        );
    }

    let malformed = remainder_fixture(
        "devin",
        "verified",
        "acct",
        "defined",
        Some(80.0),
        "2999-03-09T00:00:00Z",
    )
    .replace(
        &format!(
            r#""observed_at":"{}""#,
            sum_route::remainder::current_time()
        ),
        r#""observed_at":"2026-01-01T00:00:0\nZ""#,
    );
    let (policy_path, evidence_path, templates) = remainder_cli_files(&lab, &malformed);
    for command in ["select", "explain"] {
        let (code, stdout, _) = cli_full(
            &lab,
            &[
                command,
                "--role",
                "build",
                "--policy",
                policy_path.to_str().unwrap(),
                "--remainder-file",
                evidence_path.to_str().unwrap(),
                "--templates-dir",
                templates.to_str().unwrap(),
            ],
        );
        assert_ne!(code, 101);
        assert!(stdout.contains("unknown"), "{command}: {stdout}");
    }
}

#[test]
fn live_collection_uses_the_selected_role_template_credential_context() {
    let lab = Lab::new();
    lab.inventory();
    let (policy_path, _, templates) = remainder_cli_files(&lab, "{}");
    let unrestricted = fs::read_to_string(&policy_path)
        .unwrap()
        .replace(r#""machines": ["studio"], "#, "");
    fs::write(&policy_path, unrestricted).unwrap();
    let fake = lab.root.join("bin").join("remainder");
    let capture = lab.root.join("remainder-capture");
    let envelope = r#"{"schema_version":"v2","outcome":"unavailable","observations":[],"observation_metadata":[],"diagnostics":[]}"#;
    fs::write(
        &fake,
        format!(
            "#!/bin/sh\nprintf 'profile=%s home=%s\\n' \"$4\" \"$GROK_HOME\" > '{}'\nprintf '%s' '{}'\n",
            capture.display(),
            envelope
        ),
    )
    .unwrap();
    fs::set_permissions(&fake, fs::Permissions::from_mode(0o755)).unwrap();
    let (code, _, stderr) = cli_full(
        &lab,
        &[
            "select",
            "--role",
            "build",
            "--policy",
            policy_path.to_str().unwrap(),
            "--remainder-live",
            "grok",
            "--remainder-bin",
            fake.to_str().unwrap(),
            "--templates-dir",
            templates.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 0, "{stderr}");
    let capture = fs::read_to_string(capture).unwrap();
    assert!(capture.contains("profile=default"), "{capture}");
    assert!(capture.contains("home=/synthetic"), "{capture}");
}

#[test]
fn changed_unapproved_home_never_reaches_live_remainder_and_env_unset_is_enforced() {
    let lab = Lab::new();
    lab.inventory();
    let (policy_path, _, templates) = remainder_cli_files(&lab, "{}");
    let unrestricted = fs::read_to_string(&policy_path)
        .unwrap()
        .replace(r#""machines": ["studio"], "#, "");
    fs::write(&policy_path, unrestricted).unwrap();
    let grok_template = templates.join("grok-4-7-high-worker.md");
    let changed = fs::read_to_string(&grok_template)
        .unwrap()
        .replace("GROK_HOME=/synthetic", "GROK_HOME=/unapproved");
    fs::write(&grok_template, changed).unwrap();
    let fake = lab.root.join("bin").join("remainder");
    let capture = lab.root.join("capture");
    fs::write(
        &fake,
        format!(
            "#!/bin/sh\necho invoked > '{}'\nprintf '%s' '{{}}'\n",
            capture.display()
        ),
    )
    .unwrap();
    fs::set_permissions(&fake, fs::Permissions::from_mode(0o755)).unwrap();
    let (code, _, _) = cli_full(
        &lab,
        &[
            "select",
            "--role",
            "build",
            "--policy",
            policy_path.to_str().unwrap(),
            "--remainder-live",
            "grok",
            "--remainder-bin",
            fake.to_str().unwrap(),
            "--templates-dir",
            templates.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 0);
    assert!(!capture.exists(), "unapproved home reached remainder");

    let lab = Lab::new();
    lab.inventory();
    let devin = lab.bin("devin");
    lab.template(
        "devin-swe21-high",
        "SWE-2.1 High",
        &format!("'/usr/bin/env' '-u' 'DEVIN_HOME' '{devin}' '--model' 'swe-2.1' '--permission-mode' 'dangerous'"),
        "enter",
    );
    let (policy_path, _, templates) = remainder_cli_files(&lab, "{}");
    let mut approved_env: serde_json::Value =
        serde_json::from_str(&fs::read_to_string(&policy_path).unwrap()).unwrap();
    approved_env["templates"]["devin-swe21-high"]["approved"]["env_wrapper"] =
        serde_json::json!("/usr/bin/env");
    fs::write(&policy_path, serde_json::to_string(&approved_env).unwrap()).unwrap();
    let fake = lab.root.join("bin").join("remainder");
    let capture = lab.root.join("capture");
    let envelope = r#"{"schema_version":"v2","outcome":"unavailable","observations":[],"observation_metadata":[],"diagnostics":[]}"#;
    fs::write(
        &fake,
        format!(
            "#!/bin/sh\nprintf 'home=%s\\n' \"${{DEVIN_HOME+set}}\" > '{}'\nprintf '%s' '{}'\n",
            capture.display(),
            envelope
        ),
    )
    .unwrap();
    fs::set_permissions(&fake, fs::Permissions::from_mode(0o755)).unwrap();
    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args([
            "select",
            "--role",
            "build",
            "--policy",
            policy_path.to_str().unwrap(),
            "--remainder-live",
            "devin",
            "--remainder-bin",
            fake.to_str().unwrap(),
            "--templates-dir",
            templates.to_str().unwrap(),
        ])
        .env("PATH", lab.path_var())
        .env("DEVIN_HOME", "/ambient")
        .output()
        .unwrap();
    assert!(
        output.status.success(),
        "stdout {} stderr {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
    assert_eq!(fs::read_to_string(capture).unwrap(), "home=\n");
}

#[test]
fn custom_home_requires_exact_approved_collection_context_and_profile() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy_json();
    let correct = sum_route::remainder::collection_context_id(
        "grok",
        "default",
        &[("GROK_HOME".to_string(), Some("/synthetic".to_string()))],
    );
    let wrong = sum_route::remainder::collection_context_id(
        "grok",
        "default",
        &[("GROK_HOME".to_string(), Some("/other".to_string()))],
    );
    for (tag, profile, admitted) in [
        (correct.clone(), "default", true),
        (correct.clone(), "profile-b", false),
        (wrong, "default", false),
    ] {
        let grok = approved_grok_collection_fixture(
            "verified",
            "defined",
            Some(50.0),
            "2999-03-10T00:00:00Z",
        );
        let mut value: serde_json::Value = serde_json::from_str(&grok).unwrap();
        value[sum_route::remainder::COLLECTION_CONTEXT_KEY] = tag.clone().into();
        value["profile"] = profile.into();
        let evidence = live_evidence_set(&value.to_string(), "grok", &tag);
        let decision = decide_with_evidence(&lab, &policy, &evidence);
        let candidate = decision
            .candidates
            .iter()
            .find(|c| c.template == "grok-4-7-high-worker")
            .unwrap();
        assert_eq!(
            candidate.allowance.as_ref().unwrap().status
                == sum_route::remainder::AllowanceStatus::Fresh,
            admitted,
            "{profile}: {:?}",
            candidate.allowance
        );
    }
}

#[test]
fn direct_library_user_pin_ignores_same_name_recovery_helper_argv() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy_json();
    let devin = lab.bin("devin");
    let helpers = format!(
        r#"{{"build":{{"template":"devin-swe2-high","argv":["{}","--permission-mode","full-auto"]}}}}"#,
        devin
    );
    let mut pinned = request("build");
    pinned.pin = Some("devin-swe2-high".into());
    let decision = lab.decide_with(&pinned, Some(&policy), Some(&helpers), None);
    assert_eq!(decision.outcome, Outcome::Selected);
    assert_eq!(decision.template.as_deref(), Some("devin-swe2-high"));
}

fn cli_bounded(
    lab: &Lab,
    args: &[&str],
    timeout: std::time::Duration,
) -> (Option<i32>, String, String, std::time::Duration) {
    let started = std::time::Instant::now();
    let mut child = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args(args)
        .env("PATH", lab.path_var())
        .stdin(std::process::Stdio::null())
        .stdout(std::process::Stdio::piped())
        .stderr(std::process::Stdio::piped())
        .spawn()
        .unwrap();
    let mut timed_out = false;
    loop {
        match child.try_wait().unwrap() {
            Some(_) => break,
            None if started.elapsed() >= timeout => {
                timed_out = true;
                let _ = child.kill();
                break;
            }
            None => std::thread::sleep(std::time::Duration::from_millis(5)),
        }
    }
    let output = child.wait_with_output().unwrap();
    (
        if timed_out {
            None
        } else {
            output.status.code()
        },
        String::from_utf8_lossy(&output.stdout).into_owned(),
        String::from_utf8_lossy(&output.stderr).into_owned(),
        started.elapsed(),
    )
}

#[test]
fn helper_file_inputs_reject_fifos_and_symlinks_without_blocking() {
    let lab = Lab::new();
    lab.inventory();
    let templates = lab.root.join("templates");
    let templates_arg = templates.to_string_lossy().into_owned();
    let fifo = lab.root.join("input.fifo");
    assert!(
        Command::new("mkfifo")
            .arg(&fifo)
            .status()
            .unwrap()
            .success()
    );
    let fifo_arg = fifo.to_string_lossy().into_owned();
    let timeout = std::time::Duration::from_secs(2);
    let cases: Vec<(Vec<&str>, Vec<i32>)> = vec![
        (
            vec![
                "select",
                "--role",
                "build",
                "--policy",
                &fifo_arg,
                "--templates-dir",
                &templates_arg,
            ],
            vec![2],
        ),
        (
            vec![
                "select",
                "--role",
                "build",
                "--helpers",
                &fifo_arg,
                "--templates-dir",
                &templates_arg,
            ],
            vec![2],
        ),
        (
            vec![
                "select",
                "--role",
                "build",
                "--facts",
                &fifo_arg,
                "--templates-dir",
                &templates_arg,
            ],
            vec![2],
        ),
        (
            vec![
                "select",
                "--role",
                "build",
                "--previous",
                &fifo_arg,
                "--templates-dir",
                &templates_arg,
            ],
            vec![2],
        ),
        (
            vec![
                "select",
                "--role",
                "build",
                "--remainder-file",
                &fifo_arg,
                "--templates-dir",
                &templates_arg,
            ],
            vec![2, 3],
        ),
    ];
    for (args, expected) in cases {
        let (code, _stdout, stderr, elapsed) = cli_bounded(&lab, &args, timeout);
        assert!(
            code.is_some_and(|code| expected.contains(&code)),
            "args {args:?}: unexpected code {code:?}, stderr {stderr}"
        );
        assert!(elapsed < timeout, "args {args:?} blocked on FIFO input");
    }

    let template_fifo = templates.join("fifo.md");
    assert!(
        Command::new("mkfifo")
            .arg(&template_fifo)
            .status()
            .unwrap()
            .success()
    );
    let args = [
        "select",
        "--role",
        "build",
        "--pin",
        "fifo",
        "--templates-dir",
        &templates_arg,
    ];
    let (code, _stdout, _stderr, elapsed) = cli_bounded(&lab, &args, timeout);
    assert_eq!(code, Some(3));
    assert!(elapsed < timeout, "template FIFO blocked selection");

    let real_policy = lab.root.join("real-policy.json");
    fs::write(&real_policy, "{}\n").unwrap();
    let policy_link = lab.root.join("policy-link.json");
    std::os::unix::fs::symlink(&real_policy, &policy_link).unwrap();
    let link_arg = policy_link.to_string_lossy().into_owned();
    let args = [
        "select",
        "--role",
        "build",
        "--policy",
        &link_arg,
        "--templates-dir",
        &templates_arg,
    ];
    let (code, _stdout, stderr, elapsed) = cli_bounded(&lab, &args, timeout);
    assert_eq!(code, Some(2), "stderr: {stderr}");
    assert!(elapsed < timeout, "symlinked input blocked selection");
}

#[test]
fn cli_rejects_unknown_allowance_preference() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.root.join("routing.json");
    fs::write(&policy, lab.policy_json()).unwrap();
    let (code, _stdout, stderr) = cli_full(
        &lab,
        &[
            "select",
            "--role",
            "build",
            "--policy",
            policy.to_str().unwrap(),
            "--allowance-preference",
            "invented",
        ],
    );
    assert_eq!(code, 2);
    assert!(
        stderr.contains("invalid --allowance-preference"),
        "{stderr}"
    );
}
