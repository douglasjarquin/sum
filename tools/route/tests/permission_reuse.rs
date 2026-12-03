//! Exact profile/task-authority reuse, inherited permission evidence, and technical boundaries.

use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::atomic::{AtomicUsize, Ordering};

use serde_json::{Value, json};
use sum_route::digest;
use sum_route::policy::{self, Policy};
use sum_route::select::{self, AuthorizationSource, Eligibility, Inputs, Outcome, Request, Source};
use sum_route::template::{self, PermissionPosture};

static NEXT: AtomicUsize = AtomicUsize::new(0);

struct Lab {
    root: PathBuf,
}

impl Lab {
    fn new() -> Self {
        let root = Path::new(env!("CARGO_TARGET_TMPDIR")).join(format!(
            "permission-reuse-{}-{}",
            std::process::id(),
            NEXT.fetch_add(1, Ordering::SeqCst)
        ));
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(root.join("templates")).unwrap();
        fs::create_dir_all(root.join("bin")).unwrap();
        let root = fs::canonicalize(&root).unwrap();
        let lab = Lab { root };
        for program in ["devin", "grok", "codex"] {
            let path = lab.root.join("bin").join(program);
            fs::write(&path, "#!/bin/sh\nexit 0\n").unwrap();
            fs::set_permissions(&path, fs::Permissions::from_mode(0o755)).unwrap();
        }
        lab
    }

    fn bin(&self, name: &str) -> String {
        self.root
            .join("bin")
            .join(name)
            .to_string_lossy()
            .into_owned()
    }

    fn template(&self, name: &str, command: &str) {
        fs::write(
            self.root.join("templates").join(format!("{name}.md")),
            format!("---\ncommand: {command}\nsubmit: enter\n---\nDo the assigned work.\n"),
        )
        .unwrap();
    }

    fn inventory(&self) {
        self.template(
            "devin-dangerous",
            &format!(
                "'{}' '--model' 'swe' '--permission-mode' 'dangerous'",
                self.bin("devin")
            ),
        );
        self.template(
            "grok-bypass",
            &format!(
                "'{}' '--permission-mode' 'bypassPermissions'",
                self.bin("grok")
            ),
        );
        self.template(
            "codex-read-only",
            &format!(
                "'{}' '--no-daemon' '-s' 'read-only' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'",
                self.bin("codex")
            ),
        );
    }

    fn facts(&self, name: &str) -> template::LaunchFacts {
        template::inspect(&template::load(&self.root.join("templates"), name).unwrap()).unwrap()
    }

    fn candidate(&self, name: &str) -> Value {
        let facts = self.facts(name);
        let mut approved = json!({
            "executable": facts.executable,
            "env_wrapper": facts.env_wrapper,
            "permission": facts.permission,
            "effective_permission": facts.effective_permission,
            "permission_posture": serde_json::to_value(facts.permission_posture).unwrap(),
            "permission_config_digest": facts.permission_config_digest,
            "launch_digest": facts.launch_digest,
        });
        if facts.env_wrapper.is_none() {
            approved.as_object_mut().unwrap().remove("env_wrapper");
        }
        if facts.permission_config_digest.is_none() {
            approved
                .as_object_mut()
                .unwrap()
                .remove("permission_config_digest");
        }
        json!({
            "capabilities": ["code"],
            "quality": 3,
            "operations": ["implement", "repair"],
            "approved": approved,
        })
    }

    fn policy(&self) -> Value {
        json!({
            "version": 1,
            "templates": {
                "grok-bypass": self.candidate("grok-bypass"),
                "devin-dangerous": self.candidate("devin-dangerous"),
                "codex-read-only": self.candidate("codex-read-only"),
            },
            "roles": {
                "build": {"preference": ["grok-bypass", "devin-dangerous", "codex-read-only"]}
            }
        })
    }

    fn decide(&self, request: &Request, policy: &Value) -> select::Decision {
        let text = serde_json::to_string(policy).unwrap();
        let parsed = Policy::parse(text.as_bytes()).unwrap();
        let revision = digest::bytes(text.as_bytes());
        let dir = self.root.join("templates");
        let inputs = Inputs {
            policy: Some((&parsed, revision)),
            helpers: None,
            facts: None,
            remainder: None,
            prequota: None,
            templates_dir: &dir,
            inspected_machine: Some("studio"),
        };
        select::decide(request, &inputs)
    }

    fn grant(&self, template_name: &str) -> Value {
        let facts = self.facts(template_name);
        json!({
            "task_id": "sum-399",
            "role": "build",
            "template": template_name,
            "template_revision": facts.template_revision,
            "launch_digest": facts.launch_digest,
            "permission_config_digest": facts.permission_config_digest,
            "account_context": "operator-account",
            "project": "example/app",
            "operation": "implement",
            "expires_at": 2_000,
            "revoked": false,
        })
    }
}

impl Drop for Lab {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.root);
    }
}

fn request() -> Request {
    Request {
        role: "build".into(),
        machine: Some("studio".into()),
        project: Some("example/app".into()),
        context: Some("work".into()),
        task_id: Some("sum-399".into()),
        operation: Some("implement".into()),
        now_unix: Some(1_000),
        ..Request::default()
    }
}

fn add_grant(policy: &mut Value, lab: &Lab, template: &str) {
    let grant = lab.grant(template);
    policy["templates"][template]["account_context"] = json!("operator-account");
    policy
        .as_object_mut()
        .unwrap()
        .insert("task_grants".into(), json!({"g1": grant}));
}

fn candidate<'a>(
    decision: &'a select::Decision,
    template_name: &str,
) -> &'a select::CandidateResult {
    decision
        .candidates
        .iter()
        .find(|candidate| candidate.template == template_name)
        .unwrap()
}

#[test]
fn standing_policy_reuses_complete_unattended_profiles_without_reprompting() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy();
    let mut ordinary = request();
    ordinary.task_id = None;
    ordinary.operation = Some("repair".into());
    let decision = lab.decide(&ordinary, &policy);
    assert_eq!(decision.outcome, Outcome::Selected);
    assert_eq!(decision.template.as_deref(), Some("grok-bypass"));
    let authorization = decision.authorization.as_ref().unwrap();
    assert_eq!(authorization.source, AuthorizationSource::StandingPolicy);
    assert_eq!(
        authorization.permission_posture,
        PermissionPosture::Requested
    );
    assert!(authorization.policy_revision.is_some());
    assert!(authorization.template_revision.is_some());
    assert!(authorization.launch_digest.is_some());
}

#[test]
fn exact_task_grant_narrows_standing_policy_and_is_recorded_redacted() {
    let lab = Lab::new();
    lab.inventory();
    let mut policy = lab.policy();
    add_grant(&mut policy, &lab, "devin-dangerous");
    let decision = lab.decide(&request(), &policy);
    assert_eq!(decision.outcome, Outcome::Selected);
    assert_eq!(decision.template.as_deref(), Some("devin-dangerous"));
    let authorization = decision.authorization.as_ref().unwrap();
    assert_eq!(authorization.source, AuthorizationSource::TaskGrant);
    assert!(authorization.account_context_redacted);
    let scope = authorization.task_scope.as_ref().unwrap();
    assert_eq!(scope.task_id.as_deref(), Some("sum-399"));
    assert_eq!(scope.operation.as_deref(), Some("implement"));
    assert_eq!(scope.expires_at, Some(2_000));
    assert!(
        candidate(&decision, "grok-bypass")
            .reasons
            .contains(&"task-grant-required".into())
    );

    let encoded = serde_json::to_string(&decision).unwrap();
    assert!(!encoded.contains("operator-account"), "{encoded}");
}

#[test]
fn revoked_expired_and_scope_mismatched_grants_fail_closed_with_reasons() {
    for (edit, expected) in [
        ("revoked", "task-grant-revoked"),
        ("expired", "task-grant-expired"),
        ("project", "project-scope-exceeded"),
        ("operation", "operation-scope-exceeded"),
        ("account", "account-context-changed"),
    ] {
        let lab = Lab::new();
        lab.inventory();
        let mut policy = lab.policy();
        add_grant(&mut policy, &lab, "devin-dangerous");
        match edit {
            "revoked" => policy["task_grants"]["g1"]["revoked"] = json!(true),
            "expired" => policy["task_grants"]["g1"]["expires_at"] = json!(999),
            "account" => {
                policy["templates"]["devin-dangerous"]["account_context"] = json!("other-account")
            }
            _ => {}
        }
        let mut req = request();
        if edit == "project" {
            req.project = Some("example/other".into());
        }
        if edit == "operation" {
            req.operation = Some("deploy-production".into());
        }
        let decision = lab.decide(&req, &policy);
        assert_eq!(decision.outcome, Outcome::NoEligibleRoute, "{edit}");
        assert!(
            candidate(&decision, "devin-dangerous")
                .reasons
                .contains(&expected.into()),
            "{edit}: {:?}",
            candidate(&decision, "devin-dangerous").reasons
        );
    }
}

#[test]
fn unrelated_task_does_not_borrow_grant_and_covered_operations_keep_standing_authority() {
    let lab = Lab::new();
    lab.inventory();
    let mut policy = lab.policy();
    add_grant(&mut policy, &lab, "devin-dangerous");

    let mut unrelated = request();
    unrelated.task_id = Some("sum-400".into());
    unrelated.operation = Some("repair".into());
    let decision = lab.decide(&unrelated, &policy);
    assert_eq!(decision.template.as_deref(), Some("grok-bypass"));
    assert_eq!(
        decision.authorization.as_ref().unwrap().source,
        AuthorizationSource::StandingPolicy
    );

    let mut covered = request();
    covered.task_id = None;
    covered.operation = Some("repair".into());
    let decision = lab.decide(&covered, &policy);
    assert_eq!(decision.outcome, Outcome::Selected);
    assert_eq!(
        decision.authorization.as_ref().unwrap().source,
        AuthorizationSource::StandingPolicy
    );
}

#[test]
fn current_task_pin_and_fixed_helper_pin_override_standing_defaults() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy();
    let mut pinned = request();
    pinned.pin = Some("devin-dangerous".into());
    let decision = lab.decide(&pinned, &policy);
    assert_eq!(decision.source, Source::UserPin);
    assert_eq!(decision.template.as_deref(), Some("devin-dangerous"));
    assert_eq!(
        decision.authorization.as_ref().unwrap().source,
        AuthorizationSource::UserPin
    );

    let text = serde_json::to_string(&policy).unwrap();
    let parsed = Policy::parse(text.as_bytes()).unwrap();
    let revision = digest::bytes(text.as_bytes());
    let helpers = policy::parse_helpers(br#"{"build":{"template":"devin-dangerous"}}"#).unwrap();
    let dir = lab.root.join("templates");
    let inputs = Inputs {
        policy: Some((&parsed, revision)),
        helpers: Some(&helpers),
        facts: None,
        remainder: None,
        prequota: None,
        templates_dir: &dir,
        inspected_machine: Some("studio"),
    };
    let fixed = select::decide(&request(), &inputs);
    assert_eq!(fixed.source, Source::HelpersPin);
    assert_eq!(fixed.template.as_deref(), Some("devin-dangerous"));
    assert_eq!(
        fixed.authorization.as_ref().unwrap().source,
        AuthorizationSource::HelpersPin
    );
}

#[test]
fn template_command_drift_invalidates_both_standing_approval_and_task_grant() {
    let lab = Lab::new();
    lab.inventory();
    let mut policy = lab.policy();
    add_grant(&mut policy, &lab, "devin-dangerous");
    lab.template(
        "devin-dangerous",
        &format!(
            "'{}' '--model' 'other-model' '--permission-mode' 'dangerous'",
            lab.bin("devin")
        ),
    );
    let decision = lab.decide(&request(), &policy);
    assert_eq!(decision.outcome, Outcome::NoEligibleRoute);
    let reasons = &candidate(&decision, "devin-dangerous").reasons;
    assert!(reasons.contains(&"launch-changed".into()), "{reasons:?}");
    assert!(
        reasons.contains(&"task-profile-revised".into()),
        "{reasons:?}"
    );
    assert!(
        reasons.contains(&"task-template-revised".into()),
        "{reasons:?}"
    );
}

fn write_codex_home(lab: &Lab, contents: Option<&str>) -> PathBuf {
    let home = lab.root.join("codex-home");
    fs::create_dir_all(&home).unwrap();
    if let Some(contents) = contents {
        fs::write(home.join("config.toml"), contents).unwrap();
    }
    home
}

fn inherited_codex(lab: &Lab, home: &Path) {
    lab.template(
        "codex-inherited",
        &format!(
            "'/usr/bin/env' 'CODEX_HOME={}' '{}' '--no-daemon'",
            home.display(),
            lab.bin("codex")
        ),
    );
}

#[test]
fn codex_inherited_settings_are_observed_requested_or_unknown_honestly() {
    let lab = Lab::new();
    lab.inventory();
    let complete = r#"
sandbox_mode = "read-only"
approval_policy = "never"
approvals_reviewer = "user"
web_search = "disabled"
"#;
    let home = write_codex_home(&lab, Some(complete));
    inherited_codex(&lab, &home);
    let facts = lab.facts("codex-inherited");
    assert_eq!(facts.permission, "inherited");
    assert_eq!(facts.permission_posture, PermissionPosture::Observed);
    assert!(facts.permission_config_digest.is_some());
    assert!(
        facts
            .effective_permission
            .contains("config:sandbox_mode=read-only")
    );

    let explicit = lab.facts("codex-read-only");
    assert_eq!(explicit.permission_posture, PermissionPosture::Requested);
    assert!(explicit.permission_config_digest.is_none());

    let missing_home = lab.root.join("missing-codex-home");
    inherited_codex(&lab, &missing_home);
    let unknown = lab.facts("codex-inherited");
    assert_eq!(unknown.permission_posture, PermissionPosture::Unknown);
    assert_eq!(unknown.effective_permission, "inherited");

    let ambiguous = write_codex_home(
        &lab,
        Some(
            "sandbox_mode = \"read-only\"
sandbox_mode = \"read-only\"
",
        ),
    );
    inherited_codex(&lab, &ambiguous);
    assert_eq!(
        lab.facts("codex-inherited").permission_posture,
        PermissionPosture::Unknown
    );

    let unreadable = write_codex_home(&lab, Some(complete));
    fs::set_permissions(
        unreadable.join("config.toml"),
        fs::Permissions::from_mode(0o0),
    )
    .unwrap();
    inherited_codex(&lab, &unreadable);
    assert_eq!(
        lab.facts("codex-inherited").permission_posture,
        PermissionPosture::Unknown
    );
}

#[test]
fn read_only_fs_boundary_excludes_unattended_profiles_and_selects_enforcing_codex() {
    let lab = Lab::new();
    lab.inventory();
    let mut policy = lab.policy();
    policy["roles"]["build"]["preference"] =
        json!(["devin-dangerous", "grok-bypass", "codex-read-only"]);
    let mut req = request();
    req.task_id = None;
    req.operation = Some("repair".into());
    req.technical_boundaries.insert("read-only-fs".into());
    let decision = lab.decide(&req, &policy);
    assert_eq!(decision.outcome, Outcome::Selected);
    assert_eq!(decision.template.as_deref(), Some("codex-read-only"));
    assert!(
        candidate(&decision, "devin-dangerous")
            .reasons
            .contains(&"technical-boundary-unsupported:read-only-fs".into())
    );
    assert!(
        candidate(&decision, "grok-bypass")
            .reasons
            .contains(&"technical-boundary-unsupported:read-only-fs".into())
    );
}

#[test]
fn missing_inherited_enforcement_is_missing_evidence_not_fallback_authority() {
    let lab = Lab::new();
    lab.inventory();
    let home = write_codex_home(&lab, None);
    inherited_codex(&lab, &home);
    let mut policy = lab.policy();
    policy["templates"]["codex-inherited"] = lab.candidate("codex-inherited");
    policy["roles"]["build"]["preference"] = json!(["codex-inherited"]);
    let mut req = request();
    req.task_id = None;
    req.operation = Some("repair".into());
    req.technical_boundaries.insert("read-only-fs".into());
    let decision = lab.decide(&req, &policy);
    assert_eq!(decision.outcome, Outcome::NoEligibleRoute);
    let result = candidate(&decision, "codex-inherited");
    assert_eq!(result.eligibility, Eligibility::MissingEvidence);
    assert!(result.reasons.contains(&"permission-unverifiable".into()));
}

#[test]
fn observed_codex_inherited_and_profile_settings_can_satisfy_exact_standing_approval() {
    let lab = Lab::new();
    lab.inventory();
    let config = r#"
sandbox_mode = "read-only"
approval_policy = "never"
approvals_reviewer = "user"
web_search = "disabled"

[profiles.review]
sandbox_mode = "read-only"
approval_policy = "never"
approvals_reviewer = "user"
web_search = "disabled"
"#;
    let home = write_codex_home(&lab, Some(config));
    inherited_codex(&lab, &home);
    lab.template(
        "codex-profile",
        &format!(
            "'/usr/bin/env' 'CODEX_HOME={}' '{}' '--no-daemon' '--profile' 'review'",
            home.display(),
            lab.bin("codex")
        ),
    );
    for name in ["codex-inherited", "codex-profile"] {
        let facts = lab.facts(name);
        assert_eq!(
            facts.permission_posture,
            PermissionPosture::Observed,
            "{name}"
        );
        let mut policy = lab.policy();
        policy["templates"][name] = lab.candidate(name);
        policy["roles"]["build"]["preference"] = json!([name]);
        let mut req = request();
        req.task_id = None;
        req.operation = Some("repair".into());
        let decision = lab.decide(&req, &policy);
        assert_eq!(decision.outcome, Outcome::Selected, "{name}: {decision:?}");
        assert_eq!(decision.template.as_deref(), Some(name));
        assert_eq!(
            decision.authorization.as_ref().unwrap().permission_posture,
            PermissionPosture::Observed
        );
    }
}

#[test]
fn inherited_config_drift_loses_standing_approval() {
    let lab = Lab::new();
    lab.inventory();
    let home = write_codex_home(
        &lab,
        Some(
            "sandbox_mode = \"read-only\"\napproval_policy = \"never\"\napprovals_reviewer = \"user\"\nweb_search = \"disabled\"\n",
        ),
    );
    inherited_codex(&lab, &home);
    let mut policy = lab.policy();
    policy["templates"]["codex-inherited"] = lab.candidate("codex-inherited");
    policy["roles"]["build"]["preference"] = json!(["codex-inherited"]);
    fs::write(
        home.join("config.toml"),
        "sandbox_mode = \"workspace-write\"\napproval_policy = \"never\"\napprovals_reviewer = \"user\"\nweb_search = \"disabled\"\n",
    )
    .unwrap();
    let mut req = request();
    req.task_id = None;
    req.operation = Some("repair".into());
    let decision = lab.decide(&req, &policy);
    assert_eq!(decision.outcome, Outcome::NoEligibleRoute);
    let reasons = &candidate(&decision, "codex-inherited").reasons;
    assert!(
        reasons.contains(&"effective-permission-changed".into()),
        "{reasons:?}"
    );
    assert!(
        reasons.contains(&"permission-config-changed".into()),
        "{reasons:?}"
    );
}

fn local_machine() -> String {
    let output = Command::new("/bin/hostname").output().unwrap();
    String::from_utf8(output.stdout).unwrap().trim().to_string()
}

#[test]
fn cli_no_route_is_precise_nonzero_and_redacts_account_context() {
    let lab = Lab::new();
    lab.inventory();
    let mut policy = lab.policy();
    policy["templates"]["devin-dangerous"]["account_context"] = json!("PRIVATE_ACCOUNT_REFERENCE");
    policy["roles"]["build"]["preference"] = json!(["devin-dangerous", "grok-bypass"]);
    let policy_path = lab.root.join("routing.json");
    fs::write(&policy_path, serde_json::to_vec_pretty(&policy).unwrap()).unwrap();
    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args([
            "select",
            "--role",
            "build",
            "--policy",
            policy_path.to_str().unwrap(),
            "--templates-dir",
            lab.root.join("templates").to_str().unwrap(),
            "--machine",
            &local_machine(),
            "--project",
            "example/app",
            "--operation",
            "repair",
            "--require-technical-boundary",
            "read-only-fs",
        ])
        .output()
        .unwrap();
    assert_eq!(output.status.code(), Some(3));
    let stdout = String::from_utf8(output.stdout).unwrap();
    let decision: Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(decision["outcome"], "no-eligible-route");
    assert_eq!(decision["candidates"][0]["eligibility"], "ineligible");
    assert!(stdout.contains("technical-boundary-unsupported:read-only-fs"));
    assert!(!stdout.contains("PRIVATE_ACCOUNT_REFERENCE"), "{stdout}");
}

#[test]
fn cli_exact_task_grant_reuse_reports_authorization_without_secret_context() {
    let lab = Lab::new();
    lab.inventory();
    let mut policy = lab.policy();
    add_grant(&mut policy, &lab, "devin-dangerous");
    policy["task_grants"]["g1"]["expires_at"] = json!(4_000_000_000_u64);
    policy["templates"]["devin-dangerous"]["account_context"] = json!("PRIVATE_ACCOUNT_REFERENCE");
    policy["task_grants"]["g1"]["account_context"] = json!("PRIVATE_ACCOUNT_REFERENCE");
    let policy_path = lab.root.join("routing.json");
    fs::write(&policy_path, serde_json::to_vec_pretty(&policy).unwrap()).unwrap();
    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args([
            "select",
            "--role",
            "build",
            "--policy",
            policy_path.to_str().unwrap(),
            "--templates-dir",
            lab.root.join("templates").to_str().unwrap(),
            "--machine",
            &local_machine(),
            "--project",
            "example/app",
            "--task-id",
            "sum-399",
            "--operation",
            "implement",
        ])
        .output()
        .unwrap();
    let stdout = String::from_utf8(output.stdout).unwrap();
    assert_eq!(
        output.status.code(),
        Some(0),
        "stderr={} stdout={stdout}",
        String::from_utf8_lossy(&output.stderr)
    );
    let decision: Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(decision["template"], "devin-dangerous");
    assert_eq!(decision["authorization"]["source"], "task-grant");
    assert_eq!(
        decision["authorization"]["task_scope"]["task_id"],
        "sum-399"
    );
    assert!(!stdout.contains("PRIVATE_ACCOUNT_REFERENCE"), "{stdout}");
}
