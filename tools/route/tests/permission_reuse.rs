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
        fs::create_dir_all(root.join("cwd")).unwrap();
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
        template::inspect_with_cwd(
            &template::load(&self.root.join("templates"), name).unwrap(),
            Some(&self.root.join("cwd")),
        )
        .unwrap()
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
        let mut request = request.clone();
        if request.launch_cwd.is_none() {
            request.launch_cwd = Some(self.root.join("cwd"));
        }
        let request = &request;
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
            "executable": facts.executable,
            "env_wrapper": facts.env_wrapper,
            "effective_permission": facts.effective_permission,
            "permission_posture": serde_json::to_value(facts.permission_posture).unwrap(),
            "account_ref": "account:test",
            "account_context": "operator-account",
            "machine": "studio",
            "context": "work",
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
        account_evidence: ["account:test".to_string()].into_iter().collect(),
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
fn grant_expiry_at_the_current_second_or_missing_expiry_fails_closed() {
    for expiry in [json!(1_000), Value::Null] {
        let lab = Lab::new();
        lab.inventory();
        let mut policy = lab.policy();
        add_grant(&mut policy, &lab, "devin-dangerous");
        policy["task_grants"]["g1"]["expires_at"] = expiry.clone();
        let decision = lab.decide(&request(), &policy);
        let reasons = &candidate(&decision, "devin-dangerous").reasons;
        let expected = if expiry.is_null() {
            "task-grant-expiry-unknown"
        } else {
            "task-grant-expired"
        };
        assert!(
            reasons.contains(&expected.into()),
            "{expected}: {reasons:?}"
        );
        assert_eq!(decision.outcome, Outcome::NoEligibleRoute);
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
        "sandbox_mode = \"read-only\"\napproval_policy = \"never\"\napprovals_reviewer = \"user\"\nweb_search = \"live\"\n",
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
    policy["task_grants"]["g1"]["machine"] = json!(local_machine());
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
            "--context",
            "work",
            "--task-id",
            "sum-399",
            "--operation",
            "implement",
            "--launch-cwd",
            lab.root.join("cwd").to_str().unwrap(),
            "--account-evidence",
            "account:test",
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

fn decide_fixed_helper(
    lab: &Lab,
    policy: &Value,
    helpers: &str,
    request: &Request,
) -> select::Decision {
    let policy_text = serde_json::to_string(policy).unwrap();
    let parsed_policy = Policy::parse(policy_text.as_bytes()).unwrap();
    let parsed_helpers = policy::parse_helpers(helpers.as_bytes()).unwrap();
    let revision = digest::bytes(policy_text.as_bytes());
    let dir = lab.root.join("templates");
    let mut request = request.clone();
    if request.launch_cwd.is_none() {
        request.launch_cwd = Some(lab.root.join("cwd"));
    }
    let inputs = Inputs {
        policy: Some((&parsed_policy, revision)),
        helpers: Some(&parsed_helpers),
        facts: None,
        remainder: None,
        prequota: None,
        templates_dir: &dir,
        inspected_machine: Some("studio"),
    };
    select::decide(&request, &inputs)
}

fn write_project_config(lab: &Lab, contents: &str) {
    let config_dir = lab.root.join("cwd").join(".codex");
    fs::create_dir_all(&config_dir).unwrap();
    fs::write(config_dir.join("config.toml"), contents).unwrap();
}

fn complete_workspace_config() -> &'static str {
    r#"
sandbox_mode = "workspace-write"
approval_policy = "never"
approvals_reviewer = "user"
web_search = "disabled"

[sandbox_workspace_write]
network_access = false
writable_roots = []
exclude_tmpdir_env_var = false
exclude_slash_tmp = false
"#
}

#[test]
fn codex_config_layers_profiles_project_overrides_and_cli_precedence_are_observed() {
    let lab = Lab::new();
    lab.inventory();
    let base = r#"
model = "private#chunk"
sandbox_mode = "read-only"
approval_policy = "never"
approvals_reviewer = "user"
web_search = "disabled"
"#;
    let cwd_key = fs::canonicalize(lab.root.join("cwd"))
        .unwrap()
        .to_string_lossy()
        .into_owned();
    let trusted_base = format!("{base}\n[projects.\"{cwd_key}\"]\ntrust_level = \"trusted\"\n");
    let home = write_codex_home(&lab, Some(&trusted_base));
    inherited_codex(&lab, &home);
    let facts = lab.facts("codex-inherited");
    assert_eq!(facts.permission_posture, PermissionPosture::Observed);
    assert!(
        facts
            .effective_permission
            .contains("config:sandbox_mode=read-only")
    );

    write_project_config(&lab, complete_workspace_config());
    let project = lab.facts("codex-inherited");
    assert_eq!(project.permission_posture, PermissionPosture::Observed);
    assert!(
        project
            .effective_permission
            .contains("config:sandbox_mode=workspace-write"),
        "{}",
        project.effective_permission
    );

    let untrusted =
        trusted_base.replace("trust_level = \"trusted\"", "trust_level = \"untrusted\"");
    fs::write(home.join("config.toml"), untrusted).unwrap();
    let disabled = lab.facts("codex-inherited");
    assert_eq!(disabled.permission_posture, PermissionPosture::Observed);
    assert!(
        disabled
            .effective_permission
            .contains("config:sandbox_mode=read-only"),
        "{}",
        disabled.effective_permission
    );

    fs::write(home.join("config.toml"), base).unwrap();
    let ambiguous = lab.facts("codex-inherited");
    assert_eq!(ambiguous.permission_posture, PermissionPosture::Unknown);
    fs::write(home.join("config.toml"), trusted_base).unwrap();

    lab.template(
        "codex-cli-wins",
        &format!(
            "'/usr/bin/env' 'CODEX_HOME={}' '{}' '--no-daemon' '-c' 'sandbox_mode=\"danger-full-access\"'",
            home.display(),
            lab.bin("codex")
        ),
    );
    let cli = lab.facts("codex-cli-wins");
    assert!(
        cli.effective_permission
            .contains("config:sandbox_mode=danger-full-access"),
        "{}",
        cli.effective_permission
    );
    assert!(
        !cli.effective_permission
            .contains("config:sandbox_mode=workspace-write")
    );

    let without_cwd =
        template::inspect(&template::load(&lab.root.join("templates"), "codex-inherited").unwrap())
            .unwrap();
    assert_eq!(without_cwd.permission_posture, PermissionPosture::Unknown);
}

#[test]
fn codex_profile_v2_and_legacy_conflicts_are_exact_and_fail_closed() {
    let lab = Lab::new();
    lab.inventory();
    let base = r#"
sandbox_mode = "read-only"
approval_policy = "never"
approvals_reviewer = "user"
web_search = "disabled"
"#;
    let home = write_codex_home(&lab, Some(base));
    fs::write(home.join("review.config.toml"), complete_workspace_config()).unwrap();
    lab.template(
        "codex-profile-v2",
        &format!(
            "'/usr/bin/env' 'CODEX_HOME={}' '{}' '--no-daemon' '--profile' 'review'",
            home.display(),
            lab.bin("codex")
        ),
    );
    let facts = lab.facts("codex-profile-v2");
    assert_eq!(facts.permission_posture, PermissionPosture::Observed);
    assert!(
        facts
            .effective_permission
            .contains("config:sandbox_mode=workspace-write"),
        "{}",
        facts.effective_permission
    );
    let first_digest = facts.permission_config_digest.unwrap();
    fs::write(
        home.join("review.config.toml"),
        complete_workspace_config().replace("network_access = false", "network_access = true"),
    )
    .unwrap();
    let changed = lab.facts("codex-profile-v2");
    assert_ne!(
        changed.permission_config_digest.as_ref(),
        Some(&first_digest)
    );

    fs::remove_file(home.join("review.config.toml")).unwrap();
    let missing = lab.facts("codex-profile-v2");
    assert_eq!(missing.permission_posture, PermissionPosture::Unknown);

    fs::write(home.join("review.config.toml"), complete_workspace_config()).unwrap();
    fs::write(
        home.join("config.toml"),
        format!("{base}\n[profiles.review]\nsandbox_mode = \"read-only\"\n"),
    )
    .unwrap();
    let conflict = lab.facts("codex-profile-v2");
    assert_eq!(conflict.permission_posture, PermissionPosture::Unknown);
}

#[test]
fn codex_wrapper_home_is_effective_home_for_config_resolution() {
    let lab = Lab::new();
    lab.inventory();
    let home_parent = lab.root.join("wrapped-home");
    let codex_home = home_parent.join(".codex");
    fs::create_dir_all(&codex_home).unwrap();
    fs::write(
        codex_home.join("config.toml"),
        "sandbox_mode = \"read-only\"\napproval_policy = \"never\"\napprovals_reviewer = \"user\"\nweb_search = \"disabled\"\n",
    )
    .unwrap();
    lab.template(
        "codex-wrapped-home",
        &format!(
            "'/usr/bin/env' 'HOME={}' '{}' '--no-daemon'",
            home_parent.display(),
            lab.bin("codex")
        ),
    );
    let facts = lab.facts("codex-wrapped-home");
    assert_eq!(facts.permission_posture, PermissionPosture::Observed);
    assert!(
        facts
            .effective_permission
            .contains("config:sandbox_mode=read-only")
    );
}

#[test]
fn invalid_codex_config_is_redacted_and_fifo_does_not_block() {
    let lab = Lab::new();
    lab.inventory();
    let marker = "PRIVATE_MARKER_NEVER_LEAK";
    let home = write_codex_home(
        &lab,
        Some(&format!(
            "sandbox_mode = \"read-only\"\napproval_policy = \"{marker}\"\napprovals_reviewer = \"user\"\nweb_search = \"disabled\"\n"
        )),
    );
    inherited_codex(&lab, &home);
    let facts = lab.facts("codex-inherited");
    assert_eq!(facts.permission_posture, PermissionPosture::Unknown);
    let encoded = serde_json::to_string(&facts).unwrap();
    assert!(!encoded.contains(marker), "{encoded}");

    let fifo_home = lab.root.join("fifo-codex-home");
    fs::create_dir_all(&fifo_home).unwrap();
    let fifo = fifo_home.join("config.toml");
    Command::new("/usr/bin/mkfifo").arg(&fifo).status().unwrap();
    inherited_codex(&lab, &fifo_home);
    let started = std::time::Instant::now();
    let facts = lab.facts("codex-inherited");
    assert_eq!(facts.permission_posture, PermissionPosture::Unknown);
    assert!(started.elapsed() < std::time::Duration::from_secs(2));
}

#[test]
fn read_only_fs_requires_non_escalating_approval_evidence() {
    for (approval, reviewer, accepted) in [
        ("never", "user", true),
        ("on-request", "user", false),
        ("on-failure", "user", false),
        ("never", "auto_review", false),
        ("on-request", "auto_review", false),
    ] {
        let lab = Lab::new();
        lab.inventory();
        let name = format!("codex-{approval}-{reviewer}");
        lab.template(
            &name,
            &format!(
                "'{}' '--no-daemon' '-s' 'read-only' '-a' '{}' '-c' 'approvals_reviewer=\"{}\"' '-c' 'web_search=\"disabled\"'",
                lab.bin("codex"),
                approval,
                reviewer
            ),
        );
        let mut policy = lab.policy();
        policy["templates"][&name] = lab.candidate(&name);
        policy["roles"]["build"]["preference"] = json!([name]);
        let mut req = request();
        req.task_id = None;
        req.operation = Some("repair".into());
        req.technical_boundaries.insert("read-only-fs".into());
        let decision = lab.decide(&req, &policy);
        assert_eq!(
            decision.outcome == Outcome::Selected,
            accepted,
            "{approval}/{reviewer}: {decision:?}"
        );
    }
}

#[test]
fn old_task_grant_does_not_cover_retargeted_executable_or_changed_context() {
    let lab = Lab::new();
    lab.inventory();
    let link_dir = lab.root.join("linked-bin");
    fs::create_dir_all(&link_dir).unwrap();
    let link = link_dir.join("devin");
    std::os::unix::fs::symlink(lab.bin("devin"), &link).unwrap();
    lab.template(
        "devin-linked",
        &format!(
            "'{}' '--model' 'swe' '--permission-mode' 'dangerous'",
            link.display()
        ),
    );
    let mut policy = lab.policy();
    policy["templates"]["devin-linked"] = lab.candidate("devin-linked");
    policy["roles"]["build"]["preference"] = json!(["devin-linked"]);
    add_grant(&mut policy, &lab, "devin-linked");

    let alternate_dir = lab.root.join("alternate-bin");
    fs::create_dir_all(&alternate_dir).unwrap();
    let alternate = alternate_dir.join("devin");
    fs::write(&alternate, "#!/bin/sh\nexit 0\n").unwrap();
    fs::set_permissions(&alternate, fs::Permissions::from_mode(0o755)).unwrap();
    fs::remove_file(&link).unwrap();
    std::os::unix::fs::symlink(&alternate, &link).unwrap();
    policy["templates"]["devin-linked"] = lab.candidate("devin-linked");
    let decision = lab.decide(&request(), &policy);
    let reasons = &candidate(&decision, "devin-linked").reasons;
    assert!(
        reasons.contains(&"task-executable-changed".into()),
        "{reasons:?}"
    );
    assert_eq!(decision.outcome, Outcome::NoEligibleRoute);

    let lab = Lab::new();
    lab.inventory();
    let mut policy = lab.policy();
    add_grant(&mut policy, &lab, "devin-dangerous");
    let mut changed = request();
    changed.context = Some("factory".into());
    let decision = lab.decide(&changed, &policy);
    let reasons = &candidate(&decision, "devin-dangerous").reasons;
    assert!(
        reasons.contains(&"context-scope-exceeded".into()),
        "{reasons:?}"
    );

    let mut missing_account = request();
    missing_account.account_evidence.clear();
    let decision = lab.decide(&missing_account, &policy);
    let result = candidate(&decision, "devin-dangerous");
    assert_eq!(result.eligibility, Eligibility::MissingEvidence);
    assert!(result.reasons.contains(&"account-unverified".into()));
}

#[test]
fn fixed_helper_pin_enforces_revocation_operation_and_boundary_restrictions() {
    let lab = Lab::new();
    lab.inventory();
    let mut policy = lab.policy();
    add_grant(&mut policy, &lab, "devin-dangerous");
    policy["task_grants"]["g1"]["revoked"] = json!(true);
    let helpers = r#"{"build":{"template":"devin-dangerous"}}"#;
    let decision = decide_fixed_helper(&lab, &policy, helpers, &request());
    assert_eq!(decision.outcome, Outcome::NoEligibleRoute);
    assert!(
        decision.reasons.contains(&"task-grant-revoked".into()),
        "{:?}",
        decision.reasons
    );

    let policy = lab.policy();
    let mut broader = request();
    broader.task_id = None;
    broader.operation = Some("delete".into());
    let decision = decide_fixed_helper(&lab, &policy, helpers, &broader);
    assert_eq!(decision.outcome, Outcome::NoEligibleRoute);
    assert!(
        decision.reasons.contains(&"operation-not-allowed".into()),
        "{:?}",
        decision.reasons
    );

    let mut bounded = request();
    bounded.task_id = None;
    bounded.operation = Some("repair".into());
    bounded.technical_boundaries.insert("read-only-fs".into());
    let decision = decide_fixed_helper(&lab, &policy, helpers, &bounded);
    assert_eq!(decision.outcome, Outcome::NoEligibleRoute);
    assert!(
        decision
            .reasons
            .contains(&"technical-boundary-unsupported:read-only-fs".into()),
        "{:?}",
        decision.reasons
    );
}

#[test]
fn previous_comparison_surfaces_boundary_permission_and_authority_changes() {
    let lab = Lab::new();
    lab.inventory();
    let policy = lab.policy();
    let mut req = request();
    req.task_id = None;
    req.operation = Some("repair".into());
    let before = lab.decide(&req, &policy);
    req.technical_boundaries.insert("read-only-fs".into());
    let after = lab.decide(&req, &policy);
    let changes = select::changes(&before, &after);
    assert!(
        changes.contains(&"technical-boundaries-changed".into()),
        "{changes:?}"
    );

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
    let mut req = request();
    req.task_id = None;
    req.operation = Some("repair".into());
    let before = lab.decide(&req, &policy);
    fs::write(
        home.join("config.toml"),
        "sandbox_mode = \"read-only\"\napproval_policy = \"never\"\napprovals_reviewer = \"user\"\nweb_search = \"live\"\n",
    )
    .unwrap();
    policy["templates"]["codex-inherited"] = lab.candidate("codex-inherited");
    let after = lab.decide(&req, &policy);
    assert_eq!(after.outcome, Outcome::Selected);
    let changes = select::changes(&before, &after);
    assert!(
        changes.contains(&"permission-changed".into()),
        "{changes:?}"
    );
    assert!(
        changes.contains(&"authorization-changed".into()),
        "{changes:?}"
    );
}

#[test]
fn removed_config_is_missing_evidence_and_partial_workspace_argv_observes_inherited_keys() {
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
    fs::remove_file(home.join("config.toml")).unwrap();
    let mut req = request();
    req.task_id = None;
    req.operation = Some("repair".into());
    let decision = lab.decide(&req, &policy);
    let result = candidate(&decision, "codex-inherited");
    assert_eq!(result.eligibility, Eligibility::MissingEvidence);
    assert!(
        result
            .reasons
            .contains(&"permission-evidence-missing".into()),
        "{:?}",
        result.reasons
    );
    assert!(!result.reasons.contains(&"permission-config-changed".into()));

    let lab = Lab::new();
    lab.inventory();
    let home = write_codex_home(&lab, Some(complete_workspace_config()));
    lab.template(
        "codex-workspace-partial",
        &format!(
            "'/usr/bin/env' 'CODEX_HOME={}' '{}' '--no-daemon' '-s' 'workspace-write' '-a' 'never'",
            home.display(),
            lab.bin("codex")
        ),
    );
    let facts = lab.facts("codex-workspace-partial");
    assert_eq!(facts.permission_posture, PermissionPosture::Observed);
    assert!(facts.permission_config_digest.is_some());
    for key in [
        "config:sandbox_workspace_write.network_access=false",
        "config:sandbox_workspace_write.writable_roots=[]",
        "config:sandbox_workspace_write.exclude_tmpdir_env_var=false",
        "config:sandbox_workspace_write.exclude_slash_tmp=false",
    ] {
        assert!(
            facts.effective_permission.contains(key),
            "{} missing {key}",
            facts.effective_permission
        );
    }
}
