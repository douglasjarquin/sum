//! Exact profile/task-authority reuse, inherited permission evidence, and technical boundaries.

use std::fs;
use std::os::unix::ffi::{OsStrExt, OsStringExt};
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::atomic::{AtomicUsize, Ordering};

use serde_json::{Value, json};
use sum_route::digest;
use sum_route::policy::{self, Policy};
use sum_route::remainder::EvidenceSet;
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
        fs::create_dir_all(root.join("empty-codex-home")).unwrap();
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
                "'/usr/bin/env' 'DEVIN_CREDENTIALS={}' '{}' '--model' 'swe' '--permission-mode' 'dangerous'",
                self.root.join("devin-credentials.json").display(),
                self.bin("devin")
            ),
        );
        self.template(
            "grok-bypass",
            &format!(
                "'/usr/bin/env' '-u' 'GROK_AUTH' '-u' 'GROK_AUTH_JSON' 'GROK_AUTH_PATH={}' '{}' '--permission-mode' 'bypassPermissions'",
                self.root.join("grok-auth.json").display(),
                self.bin("grok")
            ),
        );
        self.template(
            "codex-read-only",
            &format!(
                "'/usr/bin/env' 'CODEX_HOME={}' '{}' '--no-daemon' '-s' 'read-only' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'",
                self.root.join("empty-codex-home").display(),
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

    fn facts_boundary(&self, name: &str) -> template::LaunchFacts {
        template::inspect_with_cwd_and_enforcement(
            &template::load(&self.root.join("templates"), name).unwrap(),
            Some(&self.root.join("cwd")),
            true,
        )
        .unwrap()
    }

    fn candidate_boundary(&self, name: &str) -> Value {
        let facts = self.facts_boundary(name);
        self.candidate_from_facts(name, facts)
    }

    fn candidate(&self, name: &str) -> Value {
        let facts = self.facts(name);
        self.candidate_from_facts(name, facts)
    }

    fn candidate_from_facts(&self, _name: &str, facts: template::LaunchFacts) -> Value {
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
        let mut request = request.clone();
        if request.account_evidence.contains("account:test")
            && let Some(grants) = policy.get("task_grants").and_then(Value::as_object)
        {
            for grant in grants.values() {
                if let Some(reference) = grant.get("account_ref").and_then(Value::as_str)
                    && reference.ends_with(":account:test")
                {
                    request.account_evidence.remove("account:test");
                    request.account_evidence.insert(reference.to_string());
                    break;
                }
            }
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
            fixed_launch: None,
            templates_dir: &dir,
            inspected_machine: Some("studio"),
        };
        select::decide(request, &inputs)
    }

    fn grant_with_account_ref(&self, template_name: &str, account_ref: String) -> Value {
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
            "account_ref": account_ref,
            "account_context": "operator-account",
            "machine": "studio",
            "context": "work",
            "project": "example/app",
            "operation": "implement",
            "expires_at": 2_000,
            "revoked": false,
        })
    }

    fn grant(&self, template_name: &str) -> Value {
        let facts = self.facts(template_name);
        let account_ref =
            select::account_attestation(&facts, &self.root.join("cwd"), "account:test").unwrap();
        self.grant_with_account_ref(template_name, account_ref)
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

fn strings(values: &[&str]) -> Vec<String> {
    values.iter().map(|value| (*value).to_string()).collect()
}

#[test]
fn hc_named_template_argv_accepts_only_exact_direct_or_shell_wrapper_representations() {
    let command = "'/usr/bin/env' 'CODEX_HOME=/private/codex-home' '/opt/codex' '--no-daemon' '-s' 'read-only'";
    let parsed = template::split_command(command).unwrap();
    let wrapped = strings(&["sh", "-c", command]);

    assert!(template::verify_hc_named_launch_argv(
        "codex-read-only",
        command,
        Some("codex-read-only"),
        &wrapped
    ));
    assert!(template::verify_hc_named_launch_argv(
        "codex-read-only",
        command,
        Some("codex-read-only"),
        &parsed
    ));

    let tampered = command.replace("read-only", "workspace-write");
    assert!(!template::verify_hc_named_launch_argv(
        "codex-read-only",
        command,
        Some("codex-read-only"),
        &strings(&["sh", "-c", &tampered])
    ));
    let mut extra = wrapped.clone();
    extra.push("extra".into());
    assert!(!template::verify_hc_named_launch_argv(
        "codex-read-only",
        command,
        Some("codex-read-only"),
        &extra
    ));
    let mut mismatched = parsed.clone();
    *mismatched.last_mut().unwrap() = "workspace-write".into();
    assert!(!template::verify_hc_named_launch_argv(
        "codex-read-only",
        command,
        Some("codex-read-only"),
        &mismatched
    ));
    assert!(!template::verify_hc_named_launch_argv(
        "codex-read-only",
        command,
        Some("other-template"),
        &wrapped
    ));
    assert!(!template::verify_hc_named_launch_argv(
        "codex-read-only",
        command,
        Some("codex-read-only"),
        &strings(&["sh", "-c", "echo plausible"])
    ));
    assert!(!template::verify_hc_named_launch_argv(
        "codex-read-only",
        "codex; rm -rf /",
        Some("codex-read-only"),
        &strings(&["sh", "-c", "codex; rm -rf /"])
    ));
}

#[test]
fn hc_fixed_argv_requires_exact_unwrapped_elements() {
    let expected = strings(&[
        "/usr/bin/env",
        "CODEX_HOME=/private/codex-home",
        "/opt/codex",
        "--no-daemon",
    ]);
    assert!(template::verify_hc_fixed_launch_argv(&expected, &expected));

    let mut changed = expected.clone();
    *changed.last_mut().unwrap() = "--daemon".into();
    for returned in [
        strings(&[
            "sh",
            "-c",
            "/usr/bin/env CODEX_HOME=/private/codex-home /opt/codex --no-daemon",
        ]),
        changed,
        expected[..expected.len() - 1].to_vec(),
    ] {
        assert!(!template::verify_hc_fixed_launch_argv(&expected, &returned));
    }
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
    let evidence = fresh_evidence("account:test", "verified", "fresh", "complete");
    let mut req = request();
    req.account_evidence.clear();
    req.account_evidence.insert(
        policy["task_grants"]["g1"]["account_ref"]
            .as_str()
            .unwrap()
            .to_string(),
    );
    let decision = decide_with_evidence(&lab, &policy, &req, &evidence);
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
        fixed_launch: None,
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

    fs::set_permissions(
        unreadable.join("config.toml"),
        fs::Permissions::from_mode(0o644),
    )
    .unwrap();
    let authed = write_codex_home(&lab, Some(complete));
    fs::write(authed.join("auth.json"), "{}").unwrap();
    inherited_codex(&lab, &authed);
    assert_eq!(
        lab.facts("codex-inherited").permission_posture,
        PermissionPosture::Observed
    );

    fs::write(authed.join("cloud_config.toml"), "{}").unwrap();
    inherited_codex(&lab, &authed);
    assert_eq!(
        lab.facts("codex-inherited").permission_posture,
        PermissionPosture::Unknown
    );

    fs::remove_file(authed.join("cloud_config.toml")).unwrap();
    for cache in [
        "cloud-config-bundle-cache.json",
        "managed-config-local.json",
    ] {
        fs::write(authed.join(cache), "{}").unwrap();
        inherited_codex(&lab, &authed);
        assert_eq!(
            lab.facts("codex-inherited").permission_posture,
            PermissionPosture::Unknown,
            "{cache}"
        );
        fs::remove_file(authed.join(cache)).unwrap();
    }
    for store in ["auto", "ephemeral", "file", "keyring"] {
        fs::write(
            authed.join("config.toml"),
            format!("{complete}\ncli_auth_credentials_store = \"{store}\"\n"),
        )
        .unwrap();
        inherited_codex(&lab, &authed);
        assert_eq!(
            lab.facts("codex-inherited").permission_posture,
            PermissionPosture::Observed,
            "{store}"
        );
    }
    fs::write(
        authed.join("config.toml"),
        format!("{complete}\ncli_auth_credentials_store = 1\n"),
    )
    .unwrap();
    inherited_codex(&lab, &authed);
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
    policy["templates"]["codex-read-only"] = lab.candidate_boundary("codex-read-only");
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
    let facts = lab.facts("codex-inherited");
    assert_eq!(facts.permission_posture, PermissionPosture::Observed);
    let mut policy = lab.policy();
    policy["templates"]["codex-inherited"] = lab.candidate("codex-inherited");
    policy["roles"]["build"]["preference"] = json!(["codex-inherited"]);
    let mut req = request();
    req.task_id = None;
    req.operation = Some("repair".into());
    let decision = lab.decide(&req, &policy);
    assert_eq!(decision.outcome, Outcome::Selected);
    assert_eq!(
        decision.authorization.as_ref().unwrap().permission_posture,
        PermissionPosture::Observed
    );

    // Codex 0.173 profile selection is v2-only. A legacy [profiles] table is
    // never a silent fallback for a missing <name>.config.toml file.
    let facts = lab.facts("codex-profile");
    assert_eq!(facts.permission_posture, PermissionPosture::Unknown);
    fs::write(home.join("review.config.toml"), config).unwrap();
    let facts = lab.facts("codex-profile");
    assert_eq!(facts.permission_posture, PermissionPosture::Unknown);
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

fn write_fresh_remainder(lab: &Lab) -> PathBuf {
    let fake = lab.root.join("bin").join("remainder");
    fs::write(
        &fake,
        r#"#!/bin/sh
observed=$(/bin/date -u '+%Y-%m-%dT%H:%M:%SZ')
printf '%s\n' "{\"schema_version\":\"v1\",\"provider\":\"${2}\",\"profile\":\"default\",\"account\":{\"last_observed\":\"account:test\",\"binding\":\"verified\"},\"source\":{\"kind\":\"test\",\"name\":\"test\"},\"observed_at\":\"${observed}\",\"freshness\":\"fresh\",\"outcome\":\"complete\",\"windows\":[]}"
"#,
    )
    .unwrap();
    fs::set_permissions(&fake, fs::Permissions::from_mode(0o755)).unwrap();
    fake
}

fn legacy_account_attestation(
    facts: &template::LaunchFacts,
    launch_cwd: &Path,
    redacted_account: &str,
) -> String {
    let context = sum_route::remainder::collection_context_id(
        &facts.harness,
        sum_route::remainder::remainder_collection_profile(
            &facts.harness,
            facts.credential_profile.as_deref(),
        ),
        &facts.env_overrides,
    );
    let launch_cwd = fs::canonicalize(launch_cwd).unwrap();
    let mut canonical = Vec::new();
    digest::append_length_prefixed(&mut canonical, b"sum-route-account-evidence-v1");
    digest::append_length_prefixed(&mut canonical, facts.harness.as_bytes());
    digest::append_length_prefixed(&mut canonical, context.as_bytes());
    digest::append_length_prefixed(&mut canonical, launch_cwd.to_string_lossy().as_bytes());
    digest::append_length_prefixed(&mut canonical, redacted_account.as_bytes());
    let binding = digest::bytes(&canonical);
    let binding = binding.strip_prefix("sha256:").unwrap();
    format!("acct1:{binding}:{redacted_account}")
}

fn codex_exact_cli_args(
    lab: &Lab,
    template_name: &str,
    fixed: bool,
    legacy_ref: Option<String>,
) -> Vec<String> {
    let mut policy = lab.policy();
    policy["templates"][template_name] = lab.candidate(template_name);
    policy["roles"]["build"]["preference"] = json!([template_name]);
    let grant = match legacy_ref {
        Some(reference) => lab.grant_with_account_ref(template_name, reference),
        None => lab.grant(template_name),
    };
    policy["templates"][template_name]["account_context"] = json!("operator-account");
    policy
        .as_object_mut()
        .unwrap()
        .insert("task_grants".into(), json!({"g1": grant}));
    let now = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .unwrap()
        .as_secs();
    policy["task_grants"]["g1"]["machine"] = json!(local_machine());
    policy["task_grants"]["g1"]["expires_at"] = json!(now + 120);
    let attestation = policy["task_grants"]["g1"]["account_ref"]
        .as_str()
        .unwrap()
        .to_string();
    let policy_path = lab.root.join("routing.json");
    fs::write(&policy_path, serde_json::to_vec_pretty(&policy).unwrap()).unwrap();
    let mut args = vec![
        "select".to_string(),
        "--role".into(),
        "build".into(),
        "--policy".into(),
        policy_path.to_string_lossy().into_owned(),
        "--templates-dir".into(),
        lab.root.join("templates").to_string_lossy().into_owned(),
        "--machine".into(),
        local_machine(),
        "--project".into(),
        "example/app".into(),
        "--context".into(),
        "work".into(),
        "--task-id".into(),
        "sum-399".into(),
        "--operation".into(),
        "implement".into(),
        "--launch-cwd".into(),
        lab.root.join("cwd").to_string_lossy().into_owned(),
        "--account-evidence".into(),
        attestation,
    ];
    if fixed {
        let helpers = lab.root.join("helpers.json");
        fs::write(
            &helpers,
            format!(r#"{{"build":{{"template":"{template_name}"}}}}"#),
        )
        .unwrap();
        args.push("--helpers".into());
        args.push(helpers.to_string_lossy().into_owned());
    }
    args
}

fn logging_fresh_remainder(lab: &Lab) -> (PathBuf, PathBuf) {
    let bin = lab.root.join("remainder-logging");
    let log = lab.root.join("remainder-env.log");
    fs::write(
        &bin,
        format!(
            r#"#!/bin/sh
if [ "${{CODEX_HOME+set}}" = set ]; then codex_home=$CODEX_HOME; else codex_home=unset; fi
if [ "${{HOME+set}}" = set ]; then home=$HOME; else home=unset; fi
printf 'codex=%s home=%s\n' "$codex_home" "$home" > '{}'
observed=$(/bin/date -u '+%Y-%m-%dT%H:%M:%SZ')
printf '%s\n' "{{\"schema_version\":\"v1\",\"provider\":\"${{2}}\",\"profile\":\"default\",\"account\":{{\"last_observed\":\"account:test\",\"binding\":\"verified\"}},\"source\":{{\"kind\":\"test\",\"name\":\"test\"}},\"observed_at\":\"${{observed}}\",\"freshness\":\"fresh\",\"outcome\":\"complete\",\"windows\":[]}}"
"#,
            log.display()
        ),
    )
    .unwrap();
    fs::set_permissions(&bin, fs::Permissions::from_mode(0o755)).unwrap();
    (bin, log)
}

#[test]
fn credential_context_launch_bound_follows_remainder_selector_precedence() {
    use sum_route::remainder::credential_context_launch_bound;

    let env = |entries: &[(&str, Option<&str>)]| {
        entries
            .iter()
            .map(|(key, value)| ((*key).to_string(), value.map(str::to_string)))
            .collect::<Vec<_>>()
    };
    let absolute = if cfg!(windows) {
        "C:/creds"
    } else {
        "/tmp/creds"
    };
    let home = if cfg!(windows) {
        "C:/home"
    } else {
        "/tmp/home"
    };

    for entries in [
        &[("GROK_AUTH", Some("inline"))][..],
        &[("GROK_AUTH", Some(""))][..],
        &[("GROK_AUTH", None), ("GROK_AUTH_JSON", Some(""))][..],
        &[
            ("GROK_AUTH", None),
            ("GROK_AUTH_JSON", None),
            ("GROK_AUTH_PATH", Some("")),
        ][..],
        &[
            ("GROK_AUTH", None),
            ("GROK_AUTH_JSON", None),
            ("GROK_AUTH_PATH", None),
            ("GROK_HOME", Some("")),
        ][..],
    ] {
        assert!(
            !credential_context_launch_bound("grok", &env(entries)),
            "{entries:?}"
        );
    }
    assert!(credential_context_launch_bound(
        "grok",
        &env(&[("GROK_AUTH", None), ("GROK_AUTH_JSON", Some(absolute))])
    ));
    assert!(credential_context_launch_bound(
        "grok",
        &env(&[
            ("GROK_AUTH", None),
            ("GROK_AUTH_JSON", None),
            ("GROK_AUTH_PATH", Some(absolute)),
        ])
    ));
    assert!(credential_context_launch_bound(
        "grok",
        &env(&[
            ("GROK_AUTH", None),
            ("GROK_AUTH_JSON", None),
            ("GROK_AUTH_PATH", None),
            ("GROK_HOME", Some(absolute)),
        ])
    ));
    assert!(credential_context_launch_bound(
        "grok",
        &env(&[
            ("GROK_AUTH", None),
            ("GROK_AUTH_JSON", None),
            ("GROK_AUTH_PATH", None),
            ("GROK_HOME", None),
            ("HOME", Some(home)),
        ])
    ));

    assert!(credential_context_launch_bound(
        "devin",
        &env(&[("DEVIN_CREDENTIALS", Some(absolute))])
    ));
    for entries in [
        &[("DEVIN_CREDENTIALS", Some(""))][..],
        &[("DEVIN_CREDENTIALS", None), ("DEVIN_HOME", Some(absolute))][..],
        &[("DEVIN_CREDENTIALS", None), ("DEVIN_HOME", Some(""))][..],
    ] {
        assert!(
            !credential_context_launch_bound("devin", &env(entries)),
            "{entries:?}"
        );
    }
    assert!(credential_context_launch_bound(
        "devin",
        &env(&[
            ("DEVIN_CREDENTIALS", None),
            ("DEVIN_HOME", None),
            ("XDG_DATA_HOME", Some(absolute)),
        ])
    ));
    assert!(credential_context_launch_bound(
        "devin",
        &env(&[
            ("DEVIN_CREDENTIALS", None),
            ("DEVIN_HOME", None),
            ("XDG_DATA_HOME", Some("")),
            ("HOME", Some(home)),
        ])
    ));
    assert!(!credential_context_launch_bound("claude", &env(&[])));
}

#[test]
fn cli_unwrapped_codex_exact_account_grant_fails_closed_for_automatic_and_fixed() {
    for fixed in [false, true] {
        let lab = Lab::new();
        lab.inventory();
        lab.template(
            "codex-unbound-account",
            &format!(
                "'{}' '--no-daemon' '-s' 'read-only' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'",
                lab.bin("codex")
            ),
        );
        let facts = lab.facts("codex-unbound-account");
        let legacy_ref = legacy_account_attestation(&facts, &lab.root.join("cwd"), "account:test");
        let args = codex_exact_cli_args(&lab, "codex-unbound-account", fixed, Some(legacy_ref));
        let (bin, count) = counting_remainder(&lab, &fresh_account_script("account:test"));
        let ambient = lab.root.join("ambient-home");
        fs::create_dir_all(&ambient).unwrap();
        let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
            .args(args)
            .args([
                "--remainder-live",
                "codex",
                "--remainder-bin",
                bin.to_str().unwrap(),
            ])
            .env("CODEX_HOME", &ambient)
            .output()
            .unwrap();
        let stdout = String::from_utf8_lossy(&output.stdout);
        assert_eq!(
            output.status.code(),
            Some(3),
            "fixed={fixed}: {stdout} {}",
            String::from_utf8_lossy(&output.stderr)
        );
        assert!(
            stdout.contains("account-unverified"),
            "fixed={fixed}: {stdout}"
        );
        assert!(
            !count.exists(),
            "fixed={fixed}: unbound static context collected"
        );
    }
}

#[test]
fn cli_bound_codex_exact_account_grant_uses_launch_home_for_automatic_and_fixed() {
    for fixed in [false, true] {
        for (template_name, explicit) in [
            ("codex-account-explicit", true),
            ("codex-account-implicit", false),
        ] {
            let lab = Lab::new();
            lab.inventory();
            let home_a = lab.root.join("home-a");
            fs::create_dir_all(&home_a).unwrap();
            let env_prefix = if explicit {
                format!("'/usr/bin/env' 'CODEX_HOME={}'", home_a.display())
            } else {
                format!(
                    "'/usr/bin/env' '-u' 'CODEX_HOME' 'HOME={}'",
                    home_a.display()
                )
            };
            lab.template(
                template_name,
                &format!(
                    "{env_prefix} '{}' '--no-daemon' '-s' 'read-only' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'",
                    lab.bin("codex")
                ),
            );
            let args = codex_exact_cli_args(&lab, template_name, fixed, None);
            let (bin, log) = logging_fresh_remainder(&lab);
            let home_b = lab.root.join("home-b");
            fs::create_dir_all(&home_b).unwrap();
            let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
                .args(args)
                .args([
                    "--remainder-live",
                    "codex",
                    "--remainder-bin",
                    bin.to_str().unwrap(),
                ])
                .env("CODEX_HOME", &home_b)
                .env("HOME", &home_b)
                .output()
                .unwrap();
            let stdout = String::from_utf8_lossy(&output.stdout);
            assert_eq!(
                output.status.code(),
                Some(0),
                "fixed={fixed} explicit={explicit}: {stdout} {}",
                String::from_utf8_lossy(&output.stderr)
            );
            let collected = fs::read_to_string(&log).unwrap();
            let expected = if explicit {
                format!("codex={} home=unset\n", home_a.display())
            } else {
                format!("codex=unset home={}\n", home_a.display())
            };
            assert_eq!(collected, expected, "fixed={fixed} explicit={explicit}");
        }
    }
}

#[test]
fn cli_launch_bound_empty_clears_and_scrubbed_ambient_paths_collect_exact_live() {
    for fixed in [false, true] {
        for (case, expected) in [
            ("empty-codex-home", "codex= home={home}\n"),
            ("explicit-codex-home", "codex={home} home=unset\n"),
            ("unset-codex-home", "codex=unset home={home}\n"),
        ] {
            let lab = Lab::new();
            lab.inventory();
            let template_name = format!("codex-account-{case}");
            let home = lab.root.join(format!("home-{case}"));
            fs::create_dir_all(&home).unwrap();
            let prefix = match case {
                "empty-codex-home" => format!("'CODEX_HOME=' 'HOME={}'", home.display()),
                "explicit-codex-home" => format!("'CODEX_HOME={}'", home.display()),
                _ => format!("'-u' 'CODEX_HOME' 'HOME={}'", home.display()),
            };
            lab.template(
                &template_name,
                &format!(
                    "'/usr/bin/env' {prefix} '{}' '--no-daemon' '-s' 'read-only' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'",
                    lab.bin("codex")
                ),
            );
            let args = codex_exact_cli_args(&lab, &template_name, fixed, None);
            let (bin, log) = logging_fresh_remainder(&lab);
            let ambient = lab.root.join(format!("ambient-{case}"));
            fs::create_dir_all(&ambient).unwrap();
            let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
                .args(args)
                .args([
                    "--remainder-live",
                    "codex",
                    "--remainder-bin",
                    bin.to_str().unwrap(),
                ])
                .env("CODEX_HOME", &ambient)
                .env("HOME", "")
                .env("XDG_DATA_HOME", "relative/xdg")
                .output()
                .unwrap();
            let stdout = String::from_utf8_lossy(&output.stdout);
            assert_eq!(
                output.status.code(),
                Some(0),
                "fixed={fixed} case={case}: {stdout} {}",
                String::from_utf8_lossy(&output.stderr)
            );
            assert_eq!(
                fs::read_to_string(&log).unwrap(),
                expected.replace("{home}", &home.display().to_string()),
                "fixed={fixed} case={case}"
            );
        }
    }
}

#[test]
fn cli_grok_and_devin_explicit_unsets_collect_exact_live_for_automatic_and_fixed() {
    for fixed in [false, true] {
        for provider in ["grok", "devin"] {
            let lab = Lab::new();
            lab.inventory();
            let template_name = format!("{provider}-account-explicit-unset");
            let credential_home = lab.root.join(format!("{provider}-credentials"));
            fs::create_dir_all(&credential_home).unwrap();
            let command = if provider == "grok" {
                format!(
                    "'/usr/bin/env' '-u' 'GROK_AUTH' '-u' 'GROK_AUTH_JSON' 'GROK_AUTH_PATH={}' '{}' '--permission-mode' 'bypassPermissions'",
                    credential_home.join("auth.json").display(),
                    lab.bin("grok")
                )
            } else {
                format!(
                    "'/usr/bin/env' '-u' 'DEVIN_CREDENTIALS' '-u' 'DEVIN_HOME' 'XDG_DATA_HOME={}' '{}' '--model' 'swe' '--permission-mode' 'dangerous'",
                    credential_home.display(),
                    lab.bin("devin")
                )
            };
            lab.template(&template_name, &command);
            let args = codex_exact_cli_args(&lab, &template_name, fixed, None);
            let (bin, count) = counting_remainder(&lab, &fresh_account_script("account:test"));
            let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
                .args(args)
                .args([
                    "--remainder-live",
                    provider,
                    "--remainder-bin",
                    bin.to_str().unwrap(),
                ])
                .env("HOME", "")
                .env("GROK_HOME", "relative-grok-home")
                .env("DEVIN_HOME", "relative-devin-home")
                .output()
                .unwrap();
            let stdout = String::from_utf8_lossy(&output.stdout);
            assert_eq!(
                output.status.code(),
                Some(0),
                "fixed={fixed} provider={provider}: {stdout} {}",
                String::from_utf8_lossy(&output.stderr)
            );
            assert_eq!(
                fs::read_to_string(&count).unwrap().lines().count(),
                1,
                "fixed={fixed} provider={provider}"
            );
        }
    }
}

#[test]
fn cli_grok_and_devin_empty_clears_refuse_before_collection_for_automatic_and_fixed() {
    for fixed in [false, true] {
        for provider in ["grok", "devin"] {
            let lab = Lab::new();
            lab.inventory();
            let template_name = format!("{provider}-account-empty-clear");
            let credential_home = lab.root.join(format!("{provider}-credentials"));
            fs::create_dir_all(&credential_home).unwrap();
            let command = if provider == "grok" {
                format!(
                    "'/usr/bin/env' 'GROK_AUTH=' 'GROK_AUTH_JSON=' 'GROK_AUTH_PATH={}' '{}' '--permission-mode' 'bypassPermissions'",
                    credential_home.join("auth.json").display(),
                    lab.bin("grok")
                )
            } else {
                format!(
                    "'/usr/bin/env' '-u' 'DEVIN_HOME' 'DEVIN_CREDENTIALS=' 'XDG_DATA_HOME={}' '{}' '--model' 'swe' '--permission-mode' 'dangerous'",
                    credential_home.display(),
                    lab.bin("devin")
                )
            };
            lab.template(&template_name, &command);
            let invalid_ref = format!("acct1:{}:account:test", "0".repeat(64));
            let args = codex_exact_cli_args(&lab, &template_name, fixed, Some(invalid_ref));
            let (bin, count) = counting_remainder(&lab, &fresh_account_script("account:test"));
            let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
                .args(args)
                .args([
                    "--remainder-live",
                    provider,
                    "--remainder-bin",
                    bin.to_str().unwrap(),
                ])
                .env("HOME", "")
                .output()
                .unwrap();
            let stdout = String::from_utf8_lossy(&output.stdout);
            assert_eq!(
                output.status.code(),
                Some(3),
                "fixed={fixed} provider={provider}: {stdout} {}",
                String::from_utf8_lossy(&output.stderr)
            );
            assert!(
                stdout.contains("account-unverified"),
                "fixed={fixed} provider={provider}: {stdout}"
            );
            assert!(
                !count.exists(),
                "fixed={fixed} provider={provider}: invalid empty clear collected"
            );
        }
    }
}

#[test]
fn cli_codex_named_config_profile_uses_default_remainder_profile_for_automatic_and_fixed() {
    for fixed in [false, true] {
        let lab = Lab::new();
        lab.inventory();
        let config = r#"
sandbox_mode = "read-only"
approval_policy = "never"
approvals_reviewer = "user"
web_search = "disabled"
"#;
        let home = write_codex_home(&lab, Some(config));
        fs::write(home.join("restricted-fixture.config.toml"), config).unwrap();
        lab.template(
            "codex-restricted-profile",
            &format!(
                "'/usr/bin/env' 'CODEX_HOME={}' '{}' '--no-daemon' '--profile' 'restricted-fixture'",
                home.display(),
                lab.bin("codex")
            ),
        );
        let facts = lab.facts("codex-restricted-profile");
        assert_eq!(
            facts.credential_profile.as_deref(),
            Some("restricted-fixture")
        );
        assert_eq!(facts.permission_posture, PermissionPosture::Observed);
        let args = codex_exact_cli_args(&lab, "codex-restricted-profile", fixed, None);
        let log = lab.root.join("named-profile-collector.log");
        let bin = lab.root.join("remainder-profile-logging");
        fs::write(
            &bin,
            format!(
                r#"#!/bin/sh
printf 'profile=%s codex=%s
' "$4" "${{CODEX_HOME-unset}}" > '{}'
{}
"#,
                log.display(),
                fresh_account_script("account:test")
            ),
        )
        .unwrap();
        fs::set_permissions(&bin, fs::Permissions::from_mode(0o755)).unwrap();
        let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
            .args(args)
            .args([
                "--remainder-live",
                "codex",
                "--remainder-bin",
                bin.to_str().unwrap(),
            ])
            .env("CODEX_HOME", lab.root.join("ambient-codex"))
            .env("HOME", lab.root.join("ambient-home"))
            .output()
            .unwrap();
        let stdout = String::from_utf8_lossy(&output.stdout);
        assert_eq!(
            output.status.code(),
            Some(0),
            "fixed={fixed}: {stdout} {}",
            String::from_utf8_lossy(&output.stderr)
        );
        assert_eq!(
            fs::read_to_string(&log).unwrap(),
            format!(
                "profile=default codex={}
",
                home.display()
            ),
            "fixed={fixed}"
        );
    }
}

#[test]
fn cli_exact_account_file_even_with_producer_context_fails_closed_but_live_succeeds() {
    for fixed in [false, true] {
        let lab = Lab::new();
        lab.inventory();
        let template_name = "codex-account-file-context";
        let home = lab.root.join("file-context-home");
        fs::create_dir_all(&home).unwrap();
        lab.template(
            template_name,
            &format!(
                "'/usr/bin/env' 'CODEX_HOME={}' '{}' '--no-daemon' '-s' 'read-only' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'",
                home.display(),
                lab.bin("codex")
            ),
        );
        let args = codex_exact_cli_args(&lab, template_name, fixed, None);
        let facts = lab.facts(template_name);
        let context = sum_route::remainder::collection_context_id(
            "codex",
            sum_route::remainder::remainder_collection_profile(
                &facts.harness,
                facts.credential_profile.as_deref(),
            ),
            &facts.env_overrides,
        );
        let observed_at = sum_route::remainder::current_time();
        let captured = lab.root.join("producer-tagged.json");
        fs::write(&captured, format!(
            r#"{{"schema_version":"v1","provider":"codex","profile":"default","account":{{"last_observed":"account:test","binding":"verified"}},"source":{{"kind":"test","name":"test"}},"observed_at":"{observed_at}","freshness":"fresh","outcome":"complete","windows":[],"sum_route_collection_context":"{context}"}}"#
        )).unwrap();
        let output = run_cli(
            args.clone(),
            &[
                "--remainder-file".into(),
                captured.to_string_lossy().into_owned(),
            ],
        );
        let stdout = String::from_utf8_lossy(&output.stdout);
        assert_eq!(
            output.status.code(),
            Some(3),
            "fixed={fixed}: {stdout} {}",
            String::from_utf8_lossy(&output.stderr)
        );
        assert!(
            stdout.contains("account-unverified"),
            "fixed={fixed}: {stdout}"
        );

        let output = run_cli(
            args,
            &[
                "--remainder-live".into(),
                "codex".into(),
                "--remainder-bin".into(),
                write_fresh_remainder(&lab).to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(
            output.status.code(),
            Some(0),
            "fixed={fixed}: {} {}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr)
        );
    }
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
            policy["task_grants"]["g1"]["account_ref"].as_str().unwrap(),
            "--remainder-live",
            "devin",
            "--remainder-bin",
            write_fresh_remainder(&lab).to_str().unwrap(),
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
    if request.account_evidence.contains("account:test")
        && let Some(grants) = policy.get("task_grants").and_then(Value::as_object)
    {
        for grant in grants.values() {
            if let Some(reference) = grant.get("account_ref").and_then(Value::as_str)
                && reference.ends_with(":account:test")
            {
                request.account_evidence.remove("account:test");
                request.account_evidence.insert(reference.to_string());
                break;
            }
        }
    }
    let evidence = live_tagged_evidence(
        lab,
        "devin-dangerous",
        &fresh_evidence("account:test", "verified", "fresh", "complete"),
    );
    let inputs = Inputs {
        policy: Some((&parsed_policy, revision)),
        helpers: Some(&parsed_helpers),
        facts: None,
        remainder: Some(&evidence),
        prequota: None,
        fixed_launch: None,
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
fn codex_wrapper_home_is_effective_home_only_when_codex_home_is_explicitly_cleared() {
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
    for (name, cleared) in [
        ("codex-wrapped-home-unset", "'-u' 'CODEX_HOME'"),
        ("codex-wrapped-home-empty", "'CODEX_HOME='"),
    ] {
        lab.template(
            name,
            &format!(
                "'/usr/bin/env' {cleared} 'HOME={}' '{}' '--no-daemon'",
                home_parent.display(),
                lab.bin("codex")
            ),
        );
        let facts = lab.facts(name);
        assert_eq!(
            facts.permission_posture,
            PermissionPosture::Observed,
            "{name}: {}",
            facts.effective_permission
        );
        assert!(
            facts
                .effective_permission
                .contains("config:sandbox_mode=read-only")
        );
    }

    lab.template(
        "codex-ambient-home-only",
        &format!(
            "'/usr/bin/env' 'HOME={}' '{}' '--no-daemon'",
            home_parent.display(),
            lab.bin("codex")
        ),
    );
    assert_eq!(
        lab.facts("codex-ambient-home-only").permission_posture,
        PermissionPosture::Unknown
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
                "'/usr/bin/env' 'CODEX_HOME={}' '{}' '--no-daemon' '-s' 'read-only' '-a' '{}' '-c' 'approvals_reviewer=\"{}\"' '-c' 'web_search=\"disabled\"'",
                lab.root.join("empty-codex-home").display(),
                lab.bin("codex"),
                approval,
                reviewer
            ),
        );
        let mut policy = lab.policy();
        policy["templates"][&name] = lab.candidate_boundary(&name);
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
            "'/usr/bin/env' 'DEVIN_CREDENTIALS={}' '{}' '--model' 'swe' '--permission-mode' 'dangerous'",
            lab.root.join("devin-credentials.json").display(),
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

#[test]
fn codex_named_permission_profiles_and_requirements_fail_closed() {
    let lab = Lab::new();
    lab.inventory();
    let base = r#"
sandbox_mode = "read-only"
approval_policy = "never"
approvals_reviewer = "user"
web_search = "disabled"
"#;
    for marker in [
        "default_permissions = \"read-only\"\n",
        "[permissions.read-only]\n",
        "permission_profile = \"read-only\"\n",
    ] {
        let home = write_codex_home(&lab, Some(&format!("{base}\n{marker}")));
        inherited_codex(&lab, &home);
        assert_eq!(
            lab.facts("codex-inherited").permission_posture,
            PermissionPosture::Unknown,
            "{marker}"
        );
    }

    let home = write_codex_home(&lab, Some(base));
    fs::write(home.join("requirements.toml"), "").unwrap();
    inherited_codex(&lab, &home);
    assert_eq!(
        lab.facts("codex-inherited").permission_posture,
        PermissionPosture::Unknown
    );
}

#[test]
fn explicit_read_only_boundary_uses_rule_evidence_independent_of_permission_flags() {
    let lab = Lab::new();
    lab.inventory();
    let home = lab.root.join("empty-codex-home");
    fs::create_dir_all(home.join("rules")).unwrap();
    fs::write(
        home.join("rules").join("exec.rules"),
        "prefix_rule(pattern=[\"rm\"])\n",
    )
    .unwrap();
    let facts = lab.facts_boundary("codex-read-only");
    assert!(facts.exec_rules_present);
    assert_eq!(facts.permission_posture, PermissionPosture::Requested);

    let mut policy = lab.policy();
    policy["templates"]["codex-read-only"] = lab.candidate_boundary("codex-read-only");
    policy["roles"]["build"]["preference"] = json!(["codex-read-only"]);
    let mut req = request();
    req.task_id = None;
    req.operation = Some("repair".into());
    req.technical_boundaries.insert("read-only-fs".into());
    let decision = lab.decide(&req, &policy);
    assert_eq!(decision.outcome, Outcome::NoEligibleRoute);
    assert!(
        candidate(&decision, "codex-read-only")
            .reasons
            .contains(&"technical-boundary-unsupported:read-only-fs".into())
    );
}

#[test]
fn relative_workspace_writable_roots_are_launch_cwd_bound_or_unknown() {
    let lab = Lab::new();
    lab.inventory();
    let argv = vec![
        lab.bin("codex"),
        "--no-daemon".into(),
        "-s".into(),
        "workspace-write".into(),
        "-a".into(),
        "never".into(),
        "-c".into(),
        "approvals_reviewer=\"user\"".into(),
        "-c".into(),
        "web_search=\"disabled\"".into(),
        "-c".into(),
        "sandbox_workspace_write.network_access=false".into(),
        "-c".into(),
        "sandbox_workspace_write.writable_roots=[\"out\"]".into(),
        "-c".into(),
        "sandbox_workspace_write.exclude_tmpdir_env_var=false".into(),
        "-c".into(),
        "sandbox_workspace_write.exclude_slash_tmp=false".into(),
    ];
    let without_cwd = template::inspect_argv("argv", "rev", "launch", &argv, None).unwrap();
    assert_eq!(without_cwd.permission_posture, PermissionPosture::Unknown);
    assert!(
        without_cwd
            .effective_permission
            .contains("writable_roots=unresolved"),
        "{}",
        without_cwd.effective_permission
    );

    let cwd_a = lab.root.join("cwd");
    let cwd_b = lab.root.join("other-cwd");
    fs::create_dir_all(&cwd_b).unwrap();
    let a = template::inspect_argv_with_cwd("argv", "rev", "launch", &argv, None, Some(&cwd_a))
        .unwrap();
    let b = template::inspect_argv_with_cwd("argv", "rev", "launch", &argv, None, Some(&cwd_b))
        .unwrap();
    assert_eq!(a.permission_posture, PermissionPosture::Requested);
    assert_eq!(b.permission_posture, PermissionPosture::Requested);
    assert_ne!(a.effective_permission, b.effective_permission);
    assert!(!a.effective_permission.contains("[\"out\"]"));

    let file_cwd = lab.root.join("file-cwd");
    fs::write(&file_cwd, "not a directory\n").unwrap();
    let file =
        template::inspect_argv_with_cwd("argv", "rev", "launch", &argv, None, Some(&file_cwd))
            .unwrap();
    assert_eq!(file.permission_posture, PermissionPosture::Unknown);
    let missing_parent = cwd_a.join("missing/..");
    let missing = template::inspect_argv_with_cwd(
        "argv",
        "rev",
        "launch",
        &argv,
        None,
        Some(&missing_parent),
    )
    .unwrap();
    assert_eq!(missing.permission_posture, PermissionPosture::Unknown);

    let mut tilde_argv = argv.clone();
    tilde_argv[13] = "sandbox_workspace_write.writable_roots=[\"~/out\"]".into();
    let tilde =
        template::inspect_argv_with_cwd("argv", "rev", "launch", &tilde_argv, None, Some(&cwd_a))
            .unwrap();
    assert_eq!(tilde.permission_posture, PermissionPosture::Unknown);
}

#[test]
fn account_attestation_does_not_transfer_across_launch_workspaces_or_credential_homes() {
    let lab = Lab::new();
    lab.inventory();
    let mut policy = lab.policy();
    add_grant(&mut policy, &lab, "devin-dangerous");
    let attestation = policy["task_grants"]["g1"]["account_ref"]
        .as_str()
        .unwrap()
        .to_string();

    let other_cwd = lab.root.join("other-cwd");
    fs::create_dir_all(&other_cwd).unwrap();
    let mut moved = request();
    moved.launch_cwd = Some(other_cwd);
    moved.account_evidence = [attestation.clone()].into_iter().collect();
    let decision = lab.decide(&moved, &policy);
    assert!(
        candidate(&decision, "devin-dangerous")
            .reasons
            .contains(&"account-unverified".into())
    );
}

#[test]
fn missing_inherited_task_grant_config_is_missing_evidence_not_concrete_drift() {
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
    add_grant(&mut policy, &lab, "codex-inherited");
    policy["roles"]["build"]["preference"] = json!(["codex-inherited"]);
    fs::remove_file(home.join("config.toml")).unwrap();

    let decision = lab.decide(&request(), &policy);
    let result = candidate(&decision, "codex-inherited");
    assert_eq!(
        result.eligibility,
        Eligibility::MissingEvidence,
        "{:?}",
        result.reasons
    );
    assert!(
        result
            .reasons
            .contains(&"task-permission-evidence-missing".into()),
        "{:?}",
        result.reasons
    );
    for concrete in [
        "task-permission-config-changed",
        "task-effective-permission-changed",
        "task-permission-posture-changed",
    ] {
        assert!(!result.reasons.contains(&concrete.into()), "{concrete}");
    }

    policy["task_grants"]["g1"]["revoked"] = json!(true);
    let decision = lab.decide(&request(), &policy);
    let result = candidate(&decision, "codex-inherited");
    assert!(
        result
            .reasons
            .contains(&"task-permission-evidence-missing".into())
    );
    assert!(result.reasons.contains(&"task-grant-revoked".into()));
    assert_eq!(result.eligibility, Eligibility::Ineligible);
}

#[test]
fn cli_fixed_helper_with_malformed_policy_is_invalid_input() {
    let lab = Lab::new();
    lab.inventory();
    let helpers_path = lab.root.join("helpers.json");
    fs::write(&helpers_path, r#"{"build":{"template":"devin-dangerous"}}"#).unwrap();
    let policy_path = lab.root.join("routing.json");
    fs::write(&policy_path, b"{").unwrap();
    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args([
            "select",
            "--role",
            "build",
            "--helpers",
            helpers_path.to_str().unwrap(),
            "--policy",
            policy_path.to_str().unwrap(),
            "--templates-dir",
            lab.root.join("templates").to_str().unwrap(),
            "--machine",
            &local_machine(),
            "--launch-cwd",
            lab.root.join("cwd").to_str().unwrap(),
        ])
        .output()
        .unwrap();
    assert_eq!(output.status.code(), Some(2));
    assert!(
        String::from_utf8_lossy(&output.stderr).contains("routing policy"),
        "{}",
        String::from_utf8_lossy(&output.stderr)
    );
}

#[test]
fn cli_scoped_recheck_matches_unchanged_grant_and_detects_revocation_or_expiry() {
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
    policy["templates"]["codex-inherited"]["allowance"] = json!({"context": "custom"});
    add_grant(&mut policy, &lab, "codex-inherited");
    policy["roles"]["build"]["preference"] = json!(["codex-inherited"]);
    policy["task_grants"]["g1"]["machine"] = json!(local_machine());
    policy["task_grants"]["g1"]["expires_at"] = json!(4_000_000_000_u64);
    let attestation = policy["task_grants"]["g1"]["account_ref"]
        .as_str()
        .unwrap()
        .to_string();
    let remainder_bin = write_fresh_remainder(&lab);
    let policy_path = lab.root.join("routing.json");
    let previous_path = lab.root.join("previous.json");
    let run = |policy: &Value, previous: bool| {
        fs::write(&policy_path, serde_json::to_vec_pretty(policy).unwrap()).unwrap();
        let mut args = vec![
            "select".to_string(),
            "--role".into(),
            "build".into(),
            "--policy".into(),
            policy_path.to_string_lossy().into_owned(),
            "--templates-dir".into(),
            lab.root.join("templates").to_string_lossy().into_owned(),
            "--machine".into(),
            local_machine(),
            "--project".into(),
            "example/app".into(),
            "--context".into(),
            "work".into(),
            "--task-id".into(),
            "sum-399".into(),
            "--operation".into(),
            "implement".into(),
            "--launch-cwd".into(),
            lab.root.join("cwd").to_string_lossy().into_owned(),
            "--account-evidence".into(),
            attestation.clone(),
            "--remainder-live".into(),
            "codex".into(),
            "--remainder-bin".into(),
            remainder_bin.to_string_lossy().into_owned(),
        ];
        if previous {
            args.push("--previous".into());
            args.push(previous_path.to_string_lossy().into_owned());
        }
        let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
            .args(args)
            .output()
            .unwrap();
        (
            output.status.code(),
            String::from_utf8(output.stdout).unwrap(),
            String::from_utf8(output.stderr).unwrap(),
        )
    };

    let (code, stdout, stderr) = run(&policy, false);
    assert_eq!(code, Some(0), "{stderr}\n{stdout}");
    fs::write(&previous_path, &stdout).unwrap();
    let (code, stdout, stderr) = run(&policy, true);
    assert_eq!(code, Some(0), "{stderr}");
    let unchanged: Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(unchanged["changes"], json!([]));
    assert_eq!(unchanged["authorization"]["source"], "task-grant");
    assert_eq!(unchanged["authorization"]["task_scope"]["grant_id"], "g1");

    let inspect = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args([
            "inspect",
            "codex-inherited",
            "--templates-dir",
            lab.root.join("templates").to_str().unwrap(),
            "--launch-cwd",
            lab.root.join("cwd").to_str().unwrap(),
        ])
        .output()
        .unwrap();
    assert_eq!(inspect.status.code(), Some(0));
    let inspected: Value = serde_json::from_slice(&inspect.stdout).unwrap();
    for key in [
        "template_revision",
        "launch_digest",
        "executable",
        "env_wrapper",
        "effective_permission",
        "permission_posture",
        "permission_config_digest",
        "exec_rules_present",
    ] {
        assert_eq!(inspected[key], unchanged["launch"][key], "{key}");
    }

    let mut revoked = policy.clone();
    revoked["task_grants"]["g1"]["revoked"] = json!(true);
    let (code, stdout, _) = run(&revoked, true);
    assert_eq!(code, Some(3), "{stdout}");
    let revoked_decision: Value = serde_json::from_str(&stdout).unwrap();
    assert!(stdout.contains("task-grant-revoked"), "{revoked_decision}");
    assert!(
        revoked_decision["changes"]
            .as_array()
            .unwrap()
            .iter()
            .any(|change| {
                let change = change.as_str().unwrap();
                change.starts_with("outcome-changed:") || change.starts_with("selection-changed:")
            }),
        "{}",
        revoked_decision["changes"]
    );

    let mut expired = policy.clone();
    expired["task_grants"]["g1"]["expires_at"] = json!(1_u64);
    let (code, stdout, _) = run(&expired, true);
    assert_eq!(code, Some(3), "{stdout}");
    assert!(stdout.contains("task-grant-expired"), "{stdout}");
}

#[test]
fn fixed_helper_enforces_standing_approval_and_records_exact_grant_scope() {
    let lab = Lab::new();
    lab.inventory();
    let mut policy = lab.policy();
    add_grant(&mut policy, &lab, "devin-dangerous");
    let helpers = r#"{"build":{"template":"devin-dangerous"}}"#;
    let decision = decide_fixed_helper(&lab, &policy, helpers, &request());
    assert_eq!(decision.outcome, Outcome::Selected, "{decision:?}");
    let authorization = decision.authorization.as_ref().unwrap();
    assert_eq!(authorization.source, AuthorizationSource::HelpersPin);
    let scope = authorization.task_scope.as_ref().unwrap();
    assert_eq!(scope.grant_id.as_deref(), Some("g1"));
    assert_eq!(scope.expires_at, Some(2_000));

    let path = lab.root.join("templates").join("devin-dangerous.md");
    let mut text = fs::read_to_string(&path).unwrap();
    text.push_str("Operative scope changed.\n");
    fs::write(&path, text).unwrap();
    let decision = decide_fixed_helper(&lab, &policy, helpers, &request());
    assert_eq!(decision.outcome, Outcome::NoEligibleRoute);
    assert!(
        decision.reasons.contains(&"launch-changed".into()),
        "{:?}",
        decision.reasons
    );
}

#[test]
fn conflicting_valid_account_attestations_fail_closed() {
    let lab = Lab::new();
    lab.inventory();
    let mut policy = lab.policy();
    add_grant(&mut policy, &lab, "devin-dangerous");
    let facts = lab.facts("devin-dangerous");
    let expected = policy["task_grants"]["g1"]["account_ref"]
        .as_str()
        .unwrap()
        .to_string();
    let conflicting =
        select::account_attestation(&facts, &lab.root.join("cwd"), "account:other").unwrap();
    let mut req = request();
    req.account_evidence = [expected, conflicting].into_iter().collect();
    let decision = lab.decide(&req, &policy);
    assert!(
        candidate(&decision, "devin-dangerous")
            .reasons
            .contains(&"account-unverified".into())
    );
}

#[test]
fn codex_project_trust_can_come_from_selected_v2_profile() {
    let lab = Lab::new();
    lab.inventory();
    let base = r#"
sandbox_mode = "read-only"
approval_policy = "never"
approvals_reviewer = "user"
web_search = "disabled"
"#;
    let home = write_codex_home(&lab, Some(base));
    let cwd_key = fs::canonicalize(lab.root.join("cwd"))
        .unwrap()
        .to_string_lossy()
        .into_owned();
    fs::write(
        home.join("review.config.toml"),
        format!("{base}\n[projects.\"{cwd_key}\"]\ntrust_level = \"trusted\"\n"),
    )
    .unwrap();
    write_project_config(&lab, complete_workspace_config());
    lab.template(
        "codex-profile-trust",
        &format!(
            "'/usr/bin/env' 'CODEX_HOME={}' '{}' '--no-daemon' '--profile' 'review'",
            home.display(),
            lab.bin("codex")
        ),
    );
    let facts = lab.facts("codex-profile-trust");
    assert_eq!(facts.permission_posture, PermissionPosture::Observed);
    assert!(
        facts
            .effective_permission
            .contains("config:sandbox_mode=workspace-write"),
        "{}",
        facts.effective_permission
    );
}

#[test]
fn legacy_default_profile_selector_and_cross_directory_writable_root_grant_fail_closed() {
    let lab = Lab::new();
    lab.inventory();
    let base = "sandbox_mode = \"read-only\"\napproval_policy = \"never\"\napprovals_reviewer = \"user\"\nweb_search = \"disabled\"\n";
    let home = write_codex_home(&lab, Some(&format!("{base}\nprofile = \"review\"\n")));
    inherited_codex(&lab, &home);
    assert_eq!(
        lab.facts("codex-inherited").permission_posture,
        PermissionPosture::Unknown
    );

    let lab = Lab::new();
    lab.inventory();
    lab.template(
        "codex-relative-workspace",
        &format!(
            "'/usr/bin/env' 'CODEX_HOME={}' '{}' '--no-daemon' '-s' 'workspace-write' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"' '-c' 'sandbox_workspace_write.network_access=false' '-c' 'sandbox_workspace_write.writable_roots=[\"out\"]' '-c' 'sandbox_workspace_write.exclude_tmpdir_env_var=false' '-c' 'sandbox_workspace_write.exclude_slash_tmp=false'",
            lab.root.join("empty-codex-home").display(),
            lab.bin("codex")
        ),
    );
    let mut policy = lab.policy();
    policy["templates"]["codex-relative-workspace"] = lab.candidate("codex-relative-workspace");
    add_grant(&mut policy, &lab, "codex-relative-workspace");
    policy["roles"]["build"]["preference"] = json!(["codex-relative-workspace"]);
    let other_cwd = lab.root.join("other-cwd");
    fs::create_dir_all(&other_cwd).unwrap();
    let mut moved = request();
    moved.launch_cwd = Some(other_cwd);
    let decision = lab.decide(&moved, &policy);
    let reasons = &candidate(&decision, "codex-relative-workspace").reasons;
    assert!(
        reasons.contains(&"task-effective-permission-changed".into()),
        "{reasons:?}"
    );
    assert_eq!(decision.outcome, Outcome::NoEligibleRoute);
}

fn digest_strings(values: &[String]) -> String {
    let mut canonical = Vec::new();
    digest::append_length_prefixed(&mut canonical, b"sum-route-string-list-v1");
    for value in values {
        digest::append_length_prefixed(&mut canonical, value.as_bytes());
    }
    digest::bytes(&canonical)
}

fn inspect_at(lab: &Lab, name: &str, cwd: &Path) -> template::LaunchFacts {
    template::inspect_with_cwd(
        &template::load(&lab.root.join("templates"), name).unwrap(),
        Some(cwd),
    )
    .unwrap()
}

fn trusted_project_key_base(key: &Path) -> String {
    format!(
        "sandbox_mode = \"read-only\"\napproval_policy = \"never\"\napprovals_reviewer = \"user\"\nweb_search = \"disabled\"\n[projects.\"{}\"]\ntrust_level = \"trusted\"\n",
        key.display()
    )
}

fn trusted_project_base(repo: &Path) -> String {
    trusted_project_key_base(&fs::canonicalize(repo).unwrap())
}

fn write_layer_config(dir: &Path) {
    fs::create_dir_all(dir.join(".codex")).unwrap();
    fs::write(dir.join(".codex/config.toml"), complete_workspace_config()).unwrap();
}

fn write_read_only_layer_config(dir: &Path) {
    fs::create_dir_all(dir.join(".codex")).unwrap();
    fs::write(
        dir.join(".codex/config.toml"),
        "sandbox_mode = \"read-only\"\napproval_policy = \"never\"\napprovals_reviewer = \"user\"\nweb_search = \"disabled\"\n",
    )
    .unwrap();
}

fn write_danger_layer_config(dir: &Path) {
    write_read_only_layer_config(dir);
    let path = dir.join(".codex/config.toml");
    let config = fs::read_to_string(&path).unwrap();
    fs::write(
        path,
        config.replace(
            "sandbox_mode = \"read-only\"",
            "sandbox_mode = \"danger-full-access\"",
        ),
    )
    .unwrap();
}

fn danger_home_trusting(repo: &Path) -> String {
    trusted_project_base(repo).replace(
        "sandbox_mode = \"read-only\"",
        "sandbox_mode = \"danger-full-access\"",
    )
}

fn select_inherited_boundary(
    lab: &Lab,
    cwd: &Path,
    facts: &template::LaunchFacts,
) -> std::process::Output {
    select_inherited_boundary_with_args(lab, cwd, facts, &[])
}

fn select_inherited_boundary_with_args(
    lab: &Lab,
    cwd: &Path,
    facts: &template::LaunchFacts,
    extra_args: &[String],
) -> std::process::Output {
    select_inherited_boundary_with_spelling(lab, cwd.to_str().unwrap(), facts, extra_args, None)
}

fn select_inherited_boundary_command(
    lab: &Lab,
    cwd: &str,
    facts: &template::LaunchFacts,
    extra_args: &[String],
    process_cwd: Option<&Path>,
) -> Command {
    let mut policy = lab.policy();
    policy["templates"]["codex-inherited"] =
        lab.candidate_from_facts("codex-inherited", facts.clone());
    policy["roles"]["build"]["preference"] = json!(["codex-inherited"]);
    let policy_path = lab.root.join("boundary-routing.json");
    fs::write(&policy_path, serde_json::to_vec_pretty(&policy).unwrap()).unwrap();
    let machine = local_machine();
    let mut command = Command::new(env!("CARGO_BIN_EXE_sum-route"));
    command
        .args([
            "select",
            "--role",
            "build",
            "--policy",
            policy_path.to_str().unwrap(),
            "--templates-dir",
            lab.root.join("templates").to_str().unwrap(),
            "--machine",
            &machine,
            "--project",
            "example/app",
            "--context",
            "work",
            "--operation",
            "implement",
            "--launch-cwd",
            cwd,
            "--require-technical-boundary",
            "read-only-fs",
        ])
        .args(extra_args);
    if let Some(process_cwd) = process_cwd {
        command.current_dir(process_cwd);
    }
    command
}

fn select_inherited_boundary_with_spelling(
    lab: &Lab,
    cwd: &str,
    facts: &template::LaunchFacts,
    extra_args: &[String],
    process_cwd: Option<&Path>,
) -> std::process::Output {
    select_inherited_boundary_command(lab, cwd, facts, extra_args, process_cwd)
        .output()
        .unwrap()
}

fn public_inspect_codex_inherited(lab: &Lab, process_home: Option<&Path>) -> template::LaunchFacts {
    let mut command = Command::new(env!("CARGO_BIN_EXE_sum-route"));
    command
        .args([
            "inspect",
            "codex-inherited",
            "--templates-dir",
            lab.root.join("templates").to_str().unwrap(),
            "--launch-cwd",
            lab.root.join("cwd").to_str().unwrap(),
            "--require-technical-boundary",
            "read-only-fs",
        ])
        .env_remove("CODEX_HOME");
    if let Some(home) = process_home {
        command.env("HOME", home);
    }
    let output = command.output().unwrap();
    assert_eq!(
        output.status.code(),
        Some(0),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
    serde_json::from_slice(&output.stdout).unwrap()
}

fn select_inherited_boundary_with_home(
    lab: &Lab,
    facts: &template::LaunchFacts,
    process_home: Option<&Path>,
) -> std::process::Output {
    let mut command = select_inherited_boundary_command(
        lab,
        lab.root.join("cwd").to_str().unwrap(),
        facts,
        &[],
        None,
    );
    command.env_remove("CODEX_HOME");
    if let Some(home) = process_home {
        command.env("HOME", home);
    }
    command.output().unwrap()
}

#[test]
fn codex_project_markers_and_exact_layer_trust_follow_native_discovery() {
    let lab = Lab::new();
    lab.inventory();
    let outside = std::env::temp_dir().join(format!(
        "sum-route-project-discovery-{}",
        std::process::id()
    ));
    let _ = fs::remove_dir_all(&outside);
    let repo = outside.join("repo");
    let nested = repo.join("sub");
    fs::create_dir_all(repo.join(".git")).unwrap();
    fs::create_dir_all(&nested).unwrap();
    write_layer_config(&repo);
    let home = write_codex_home(&lab, Some(&trusted_project_base(&repo)));
    inherited_codex(&lab, &home);

    let before = inspect_at(&lab, "codex-inherited", &nested);
    assert!(
        !before
            .effective_permission
            .contains("sandbox_mode=workspace-write")
    );
    fs::write(repo.join(".git/HEAD"), "ref: refs/heads/main\n").unwrap();
    let after = inspect_at(&lab, "codex-inherited", &nested);
    assert!(
        after
            .effective_permission
            .contains("sandbox_mode=workspace-write")
    );

    let mid = repo.join("mid");
    let sub = mid.join("sub");
    fs::create_dir_all(&sub).unwrap();
    write_layer_config(&sub);
    let mid_key = fs::canonicalize(&mid).unwrap();
    fs::write(
        home.join("config.toml"),
        format!(
            "{}\n[projects.\"{}\"]\ntrust_level = \"untrusted\"\n",
            trusted_project_base(&repo),
            mid_key.display()
        ),
    )
    .unwrap();
    let facts = inspect_at(&lab, "codex-inherited", &sub);
    assert!(
        facts
            .effective_permission
            .contains("sandbox_mode=workspace-write")
    );
    let _ = fs::remove_dir_all(&outside);
}

#[test]
fn codex_linked_worktree_uses_resolved_repository_root_and_malformed_pointer_fails_closed() {
    let lab = Lab::new();
    lab.inventory();
    let main = lab.root.join("main-repo");
    let gitdir = main.join(".git/worktrees/wt");
    let worktree = lab.root.join("linked-worktree");
    let nested = worktree.join("sub");
    fs::create_dir_all(&gitdir).unwrap();
    fs::create_dir_all(&nested).unwrap();
    fs::write(main.join(".git/HEAD"), "ref: refs/heads/main\n").unwrap();
    fs::write(gitdir.join("HEAD"), "ref: refs/heads/wt\n").unwrap();
    fs::write(gitdir.join("commondir"), "../..\n").unwrap();
    fs::write(
        gitdir.join("gitdir"),
        format!("{}\n", worktree.join(".git").display()),
    )
    .unwrap();
    fs::write(
        worktree.join(".git"),
        format!("gitdir: {}\n", gitdir.display()),
    )
    .unwrap();
    write_layer_config(&nested);
    let home = write_codex_home(&lab, Some(&trusted_project_base(&main)));
    inherited_codex(&lab, &home);
    let facts = inspect_at(&lab, "codex-inherited", &nested);
    assert!(
        facts
            .effective_permission
            .contains("sandbox_mode=workspace-write")
    );

    fs::write(worktree.join(".git"), "not-a-gitdir\n").unwrap();
    let malformed = inspect_at(&lab, "codex-inherited", &nested);
    assert_eq!(malformed.permission_posture, PermissionPosture::Unknown);
}

#[test]
fn codex_real_worktree_registration_is_required_for_repository_trust() {
    let lab = Lab::new();
    lab.inventory();
    let main = lab.root.join("real-main");
    let linked = lab.root.join("real-linked");
    fs::create_dir_all(&main).unwrap();
    for args in [
        vec!["init", "--quiet"],
        vec![
            "-c",
            "user.name=Test",
            "-c",
            "user.email=test@example.invalid",
            "commit",
            "--quiet",
            "--allow-empty",
            "-m",
            "init",
        ],
    ] {
        let status = Command::new("git")
            .arg("-C")
            .arg(&main)
            .args(args)
            .status()
            .unwrap();
        assert!(status.success());
    }
    let status = Command::new("git")
        .arg("-C")
        .arg(&main)
        .args(["worktree", "add", "--quiet", "-b", "wt"])
        .arg(&linked)
        .status()
        .unwrap();
    assert!(status.success());
    write_layer_config(&linked);
    let home = write_codex_home(&lab, Some(&trusted_project_base(&main)));
    inherited_codex(&lab, &home);
    let genuine = inspect_at(&lab, "codex-inherited", &linked);
    assert!(
        genuine
            .effective_permission
            .contains("sandbox_mode=workspace-write"),
        "{}",
        genuine.effective_permission
    );

    let spoof = lab.root.join("spoofed-checkout");
    fs::create_dir_all(&spoof).unwrap();
    let metadata = fs::read_to_string(linked.join(".git")).unwrap();
    fs::write(spoof.join(".git"), metadata).unwrap();
    write_layer_config(&spoof);
    let spoofed = inspect_at(&lab, "codex-inherited", &spoof);
    assert_eq!(spoofed.permission_posture, PermissionPosture::Unknown);

    let symlinked = lab.root.join("symlinked-checkout");
    fs::create_dir_all(&symlinked).unwrap();
    std::os::unix::fs::symlink(linked.join(".git"), symlinked.join(".git")).unwrap();
    write_layer_config(&symlinked);
    let symlinked = inspect_at(&lab, "codex-inherited", &symlinked);
    assert_eq!(symlinked.permission_posture, PermissionPosture::Unknown);
}

#[test]
fn codex_linked_worktree_project_trust_preserves_configured_key_spelling() {
    let lab = Lab::new();
    lab.inventory();
    let main = lab.root.join("spelling-main");
    let linked = lab.root.join("spelling-linked");
    fs::create_dir_all(&main).unwrap();
    let status = Command::new("git")
        .arg("-C")
        .arg(&main)
        .args(["init", "--quiet"])
        .status()
        .unwrap();
    assert!(status.success());
    let status = Command::new("git")
        .arg("-C")
        .arg(&main)
        .args([
            "-c",
            "user.name=Test",
            "-c",
            "user.email=test@example.invalid",
            "commit",
            "--quiet",
            "--allow-empty",
            "-m",
            "init",
        ])
        .status()
        .unwrap();
    assert!(status.success());
    let status = Command::new("git")
        .arg("-C")
        .arg(&main)
        .args(["worktree", "add", "--quiet", "-b", "spelling-wt"])
        .arg(&linked)
        .status()
        .unwrap();
    assert!(status.success());
    write_read_only_layer_config(&linked);

    let alias = lab.root.join("spelling-alias-main");
    std::os::unix::fs::symlink(&main, &alias).unwrap();
    let aliased = trusted_project_key_base(&alias).replace(
        "sandbox_mode = \"read-only\"",
        "sandbox_mode = \"danger-full-access\"",
    );
    let home = write_codex_home(&lab, Some(&aliased));
    inherited_codex(&lab, &home);
    let facts = inspect_at(&lab, "codex-inherited", &linked);
    assert_eq!(
        facts.permission_posture,
        PermissionPosture::Unknown,
        "{}",
        facts.effective_permission
    );
    let output = select_inherited_boundary(&lab, &linked, &facts);
    assert_eq!(
        output.status.code(),
        Some(3),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
    assert!(
        String::from_utf8_lossy(&output.stdout).contains("technical-boundary-unknown:read-only-fs"),
        "{}",
        String::from_utf8_lossy(&output.stdout)
    );

    fs::write(home.join("config.toml"), danger_home_trusting(&main)).unwrap();
    let facts = inspect_at(&lab, "codex-inherited", &linked);
    assert_eq!(facts.permission_posture, PermissionPosture::Observed);
    assert!(
        facts
            .effective_permission
            .contains("config:sandbox_mode=read-only"),
        "{}",
        facts.effective_permission
    );
    let output = select_inherited_boundary(&lab, &linked, &facts);
    assert_eq!(
        output.status.code(),
        Some(0),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );

    let main_alias = lab.root.join("spelling-alias-main-root");
    std::os::unix::fs::symlink(&main, &main_alias).unwrap();
    let pointer = fs::read_to_string(linked.join(".git")).unwrap();
    let main_text = main.to_string_lossy().into_owned();
    let alias_pointer = pointer.replace(&main_text, main_alias.to_string_lossy().as_ref());
    assert_ne!(alias_pointer, pointer);
    fs::write(linked.join(".git"), alias_pointer).unwrap();
    let original_only = trusted_project_key_base(&main_alias).replace(
        "sandbox_mode = \"read-only\"",
        "sandbox_mode = \"danger-full-access\"",
    );
    fs::write(home.join("config.toml"), original_only).unwrap();
    let facts = inspect_at(&lab, "codex-inherited", &linked);
    assert_eq!(
        facts.permission_posture,
        PermissionPosture::Observed,
        "{}",
        facts.effective_permission
    );
    assert!(
        facts
            .effective_permission
            .contains("config:sandbox_mode=read-only"),
        "{}",
        facts.effective_permission
    );

    let canonical_main = fs::canonicalize(&main).unwrap();
    let precedence = format!(
        "sandbox_mode = \"danger-full-access\"\napproval_policy = \"never\"\napprovals_reviewer = \"user\"\nweb_search = \"live\"\n[projects.\"{}\"]\ntrust_level = \"untrusted\"\n[projects.\"{}\"]\ntrust_level = \"trusted\"\n",
        main_alias.display(),
        canonical_main.display()
    );
    fs::write(home.join("config.toml"), precedence).unwrap();
    let facts = inspect_at(&lab, "codex-inherited", &linked);
    assert_eq!(
        facts.permission_posture,
        PermissionPosture::Observed,
        "{}",
        facts.effective_permission
    );
    assert!(
        facts
            .effective_permission
            .contains("config:sandbox_mode=read-only"),
        "{}",
        facts.effective_permission
    );
}

#[test]
fn codex_symlink_launch_cwd_does_not_use_symlink_spelling_for_trust() {
    let lab = Lab::new();
    lab.inventory();
    let main = lab.root.join("physical-main");
    let linked = lab.root.join("physical-linked");
    fs::create_dir_all(&main).unwrap();
    for args in [
        vec!["init", "--quiet"],
        vec![
            "-c",
            "user.name=Test",
            "-c",
            "user.email=test@example.invalid",
            "commit",
            "--quiet",
            "--allow-empty",
            "-m",
            "init",
        ],
    ] {
        let status = Command::new("git")
            .arg("-C")
            .arg(&main)
            .args(args)
            .status()
            .unwrap();
        assert!(status.success());
    }
    let status = Command::new("git")
        .arg("-C")
        .arg(&main)
        .args(["worktree", "add", "--quiet", "-b", "physical-wt"])
        .arg(&linked)
        .status()
        .unwrap();
    assert!(status.success());
    write_read_only_layer_config(&linked);

    let launch_alias = lab.root.join("physical-launch-alias");
    std::os::unix::fs::symlink(&linked, &launch_alias).unwrap();
    let symlink_only_trust = trusted_project_key_base(&launch_alias).replace(
        "sandbox_mode = \"read-only\"",
        "sandbox_mode = \"danger-full-access\"",
    );
    let home = write_codex_home(&lab, Some(&symlink_only_trust));
    inherited_codex(&lab, &home);

    let facts = inspect_at(&lab, "codex-inherited", &launch_alias);
    assert_eq!(
        facts.permission_posture,
        PermissionPosture::Unknown,
        "{}",
        facts.effective_permission
    );
    let output = select_inherited_boundary(&lab, &launch_alias, &facts);
    assert_eq!(
        output.status.code(),
        Some(3),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
    assert!(
        String::from_utf8_lossy(&output.stdout).contains("technical-boundary-unknown:read-only-fs"),
        "{}",
        String::from_utf8_lossy(&output.stdout)
    );
}

#[test]
fn codex_symlinked_nested_launch_discovers_physical_checkout_root() {
    let lab = Lab::new();
    lab.inventory();
    let repo = lab.root.join("nested-physical-repo");
    let nested = repo.join("inner/leaf");
    fs::create_dir_all(repo.join(".git")).unwrap();
    fs::write(repo.join(".git/HEAD"), "ref: refs/heads/main\n").unwrap();
    fs::create_dir_all(&nested).unwrap();
    write_danger_layer_config(&repo);
    let home = write_codex_home(&lab, Some(&trusted_project_base(&repo)));
    inherited_codex(&lab, &home);
    let launch_alias = lab.root.join("nested-launch-alias");
    std::os::unix::fs::symlink(&nested, &launch_alias).unwrap();

    let facts = inspect_at(&lab, "codex-inherited", &launch_alias);
    assert_eq!(
        facts.permission_posture,
        PermissionPosture::Observed,
        "{}",
        facts.effective_permission
    );
    assert!(
        facts
            .effective_permission
            .contains("config:sandbox_mode=danger-full-access"),
        "{}",
        facts.effective_permission
    );

    let helpers = lab.root.join("nested-helpers.json");
    fs::write(&helpers, r#"{"build":{"template":"codex-inherited"}}"#).unwrap();
    let fixed_args = vec![
        "--helpers".to_string(),
        helpers.to_string_lossy().into_owned(),
    ];
    let pin_args = vec!["--pin".to_string(), "codex-inherited".to_string()];
    for (mode, extra_args) in [
        ("automatic", Vec::new()),
        ("fixed-helper", fixed_args),
        ("explicit-pin", pin_args),
    ] {
        let output = select_inherited_boundary_with_args(&lab, &launch_alias, &facts, &extra_args);
        assert_eq!(
            output.status.code(),
            Some(3),
            "{mode}: {} {}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr)
        );
        assert!(
            String::from_utf8_lossy(&output.stdout)
                .contains("technical-boundary-unsupported:read-only-fs"),
            "{mode}: {}",
            String::from_utf8_lossy(&output.stdout)
        );
    }
}

#[test]
fn codex_parent_traversal_through_symlink_uses_physical_checkout() {
    let lab = Lab::new();
    lab.inventory();
    let repo = lab.root.join("parent-physical-repo");
    let child = repo.join("child");
    fs::create_dir_all(repo.join(".git")).unwrap();
    fs::write(repo.join(".git/HEAD"), "ref: refs/heads/main\n").unwrap();
    fs::create_dir_all(&child).unwrap();
    write_read_only_layer_config(&repo);
    let home = write_codex_home(&lab, Some(&danger_home_trusting(&repo)));
    inherited_codex(&lab, &home);
    let lexical_parent = lab.root.join("parent-lexical-cwd");
    fs::create_dir_all(&lexical_parent).unwrap();
    std::os::unix::fs::symlink(&child, lexical_parent.join("checkout-child")).unwrap();
    let launch = lexical_parent.join("checkout-child/..");

    let facts = inspect_at(&lab, "codex-inherited", &launch);
    assert_eq!(
        facts.permission_posture,
        PermissionPosture::Observed,
        "{}",
        facts.effective_permission
    );
    assert!(
        facts
            .effective_permission
            .contains("config:sandbox_mode=read-only"),
        "{}",
        facts.effective_permission
    );

    let helpers = lab.root.join("parent-helpers.json");
    fs::write(&helpers, r#"{"build":{"template":"codex-inherited"}}"#).unwrap();
    let fixed_args = vec![
        "--helpers".to_string(),
        helpers.to_string_lossy().into_owned(),
    ];
    let pin_args = vec!["--pin".to_string(), "codex-inherited".to_string()];
    let spellings = [
        (launch.to_string_lossy().into_owned(), None),
        (
            "checkout-child/..".to_string(),
            Some(lexical_parent.as_path()),
        ),
    ];
    for (spelling, process_cwd) in spellings {
        for (mode, extra_args) in [
            ("automatic", Vec::new()),
            ("fixed-helper", fixed_args.clone()),
            ("explicit-pin", pin_args.clone()),
        ] {
            let output = select_inherited_boundary_with_spelling(
                &lab,
                &spelling,
                &facts,
                &extra_args,
                process_cwd,
            );
            assert_eq!(
                output.status.code(),
                Some(0),
                "{mode}/{spelling}: {} {}",
                String::from_utf8_lossy(&output.stdout),
                String::from_utf8_lossy(&output.stderr)
            );
        }
    }
}

#[test]
fn codex_parent_traversal_through_symlink_never_uses_lexical_parent_permissions() {
    let lab = Lab::new();
    lab.inventory();
    let danger_repo = lab.root.join("danger-physical-repo");
    let danger_child = danger_repo.join("child");
    fs::create_dir_all(danger_repo.join(".git")).unwrap();
    fs::write(danger_repo.join(".git/HEAD"), "ref: refs/heads/main\n").unwrap();
    fs::create_dir_all(&danger_child).unwrap();
    write_danger_layer_config(&danger_repo);
    let lexical_parent = lab.root.join("read-only-lexical-repo");
    fs::create_dir_all(lexical_parent.join(".git")).unwrap();
    fs::write(lexical_parent.join(".git/HEAD"), "ref: refs/heads/main\n").unwrap();
    write_read_only_layer_config(&lexical_parent);
    std::os::unix::fs::symlink(&danger_child, lexical_parent.join("danger-child")).unwrap();
    let launch = lexical_parent.join("danger-child/..");

    let mut config = danger_home_trusting(&danger_repo);
    let lexical_key = fs::canonicalize(&lexical_parent)
        .unwrap()
        .to_string_lossy()
        .into_owned();
    config.push_str(&format!(
        "[projects.\"{lexical_key}\"]\ntrust_level = \"trusted\"\n"
    ));
    let home = write_codex_home(&lab, Some(&config));
    inherited_codex(&lab, &home);

    let facts = inspect_at(&lab, "codex-inherited", &launch);
    assert_eq!(
        facts.permission_posture,
        PermissionPosture::Observed,
        "{}",
        facts.effective_permission
    );
    assert!(
        facts
            .effective_permission
            .contains("config:sandbox_mode=danger-full-access"),
        "{}",
        facts.effective_permission
    );

    let helpers = lab.root.join("danger-parent-helpers.json");
    fs::write(&helpers, r#"{"build":{"template":"codex-inherited"}}"#).unwrap();
    let fixed_args = vec![
        "--helpers".to_string(),
        helpers.to_string_lossy().into_owned(),
    ];
    let pin_args = vec!["--pin".to_string(), "codex-inherited".to_string()];
    let spellings = [
        (launch.to_string_lossy().into_owned(), None),
        (
            "danger-child/..".to_string(),
            Some(lexical_parent.as_path()),
        ),
    ];
    for (spelling, process_cwd) in spellings {
        for (mode, extra_args) in [
            ("automatic", Vec::new()),
            ("fixed-helper", fixed_args.clone()),
            ("explicit-pin", pin_args.clone()),
        ] {
            let output = select_inherited_boundary_with_spelling(
                &lab,
                &spelling,
                &facts,
                &extra_args,
                process_cwd,
            );
            assert_eq!(
                output.status.code(),
                Some(3),
                "{mode}/{spelling}: {} {}",
                String::from_utf8_lossy(&output.stdout),
                String::from_utf8_lossy(&output.stderr)
            );
            assert!(
                String::from_utf8_lossy(&output.stdout)
                    .contains("technical-boundary-unsupported:read-only-fs"),
                "{mode}/{spelling}: {}",
                String::from_utf8_lossy(&output.stdout)
            );
        }
    }
}

#[test]
fn codex_parent_traversal_through_nonexistent_child_fails_closed() {
    let lab = Lab::new();
    lab.inventory();
    let existing = lab.root.join("existing-launch-parent");
    fs::create_dir_all(&existing).unwrap();
    let launch = existing.join("missing/..");
    let repo = lab.root.join("nonexistent-control-repo");
    fs::create_dir_all(repo.join(".git")).unwrap();
    fs::write(repo.join(".git/HEAD"), "ref: refs/heads/main\n").unwrap();
    write_read_only_layer_config(&repo);
    let home = write_codex_home(&lab, Some(&danger_home_trusting(&repo)));
    inherited_codex(&lab, &home);

    let facts = inspect_at(&lab, "codex-inherited", &launch);
    assert_eq!(facts.permission_posture, PermissionPosture::Unknown);
    assert_eq!(facts.permission_config_digest, None);
    assert_eq!(facts.effective_permission, "inherited");

    let file_launch = existing.join("launch-file");
    fs::write(&file_launch, "not a directory\n").unwrap();
    let file_facts = inspect_at(&lab, "codex-inherited", &file_launch);
    assert_eq!(file_facts.permission_posture, PermissionPosture::Unknown);
    assert_eq!(file_facts.permission_config_digest, None);
    let output = select_inherited_boundary(&lab, &file_launch, &file_facts);
    assert_eq!(
        output.status.code(),
        Some(3),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
    assert!(
        String::from_utf8_lossy(&output.stdout).contains("technical-boundary-unknown:read-only-fs"),
        "{}",
        String::from_utf8_lossy(&output.stdout)
    );

    let helpers = lab.root.join("nonexistent-parent-helpers.json");
    fs::write(&helpers, r#"{"build":{"template":"codex-inherited"}}"#).unwrap();
    let fixed_args = vec![
        "--helpers".to_string(),
        helpers.to_string_lossy().into_owned(),
    ];
    let pin_args = vec!["--pin".to_string(), "codex-inherited".to_string()];
    let spellings = [
        (launch.to_string_lossy().into_owned(), None),
        ("missing/..".to_string(), Some(existing.as_path())),
    ];
    for (spelling, process_cwd) in spellings {
        for (mode, extra_args) in [
            ("automatic", Vec::new()),
            ("fixed-helper", fixed_args.clone()),
            ("explicit-pin", pin_args.clone()),
        ] {
            let output = select_inherited_boundary_with_spelling(
                &lab,
                &spelling,
                &facts,
                &extra_args,
                process_cwd,
            );
            assert_eq!(
                output.status.code(),
                Some(3),
                "{mode}/{spelling}: {} {}",
                String::from_utf8_lossy(&output.stdout),
                String::from_utf8_lossy(&output.stderr)
            );
            assert!(
                String::from_utf8_lossy(&output.stdout)
                    .contains("technical-boundary-unknown:read-only-fs"),
                "{mode}/{spelling}: {}",
                String::from_utf8_lossy(&output.stdout)
            );
        }
    }
}

#[test]
fn codex_separate_git_dir_linked_worktree_inherits_main_checkout_trust() {
    let lab = Lab::new();
    lab.inventory();
    let main = lab.root.join("separate-main");
    let gitdir = main.join("separate-gitdir");
    let linked = lab.root.join("separate-linked");
    let status = Command::new("git")
        .args(["init", "--quiet", "--separate-git-dir"])
        .arg(&gitdir)
        .arg(&main)
        .status()
        .unwrap();
    assert!(status.success());
    let status = Command::new("git")
        .arg("-C")
        .arg(&main)
        .args([
            "-c",
            "user.name=Test",
            "-c",
            "user.email=test@example.invalid",
            "commit",
            "--quiet",
            "--allow-empty",
            "-m",
            "init",
        ])
        .status()
        .unwrap();
    assert!(status.success());
    let status = Command::new("git")
        .arg("-C")
        .arg(&main)
        .args(["worktree", "add", "--quiet", "-b", "separate-wt"])
        .arg(&linked)
        .status()
        .unwrap();
    assert!(status.success());
    write_read_only_layer_config(&linked);
    let home = write_codex_home(&lab, Some(&danger_home_trusting(&main)));
    inherited_codex(&lab, &home);
    let facts = inspect_at(&lab, "codex-inherited", &linked);
    assert_eq!(facts.permission_posture, PermissionPosture::Observed);
    assert!(
        facts
            .effective_permission
            .contains("sandbox_mode=read-only"),
        "{}",
        facts.effective_permission
    );
    let output = select_inherited_boundary(&lab, &linked, &facts);
    assert_eq!(
        output.status.code(),
        Some(0),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
}

#[test]
fn codex_sibling_common_git_dir_never_inherits_core_worktree_trust() {
    let lab = Lab::new();
    lab.inventory();
    let gitdir = lab.root.join("sibling-gitdir");
    let main = lab.root.join("sibling-main");
    let linked = lab.root.join("sibling-linked");
    fs::create_dir_all(&main).unwrap();
    let status = Command::new("git")
        .args(["init", "--quiet", "--separate-git-dir"])
        .arg(&gitdir)
        .arg(&main)
        .status()
        .unwrap();
    assert!(status.success());
    let status = Command::new("git")
        .arg("-C")
        .arg(&main)
        .args(["config", "core.worktree", "../sibling-main"])
        .status()
        .unwrap();
    assert!(status.success());
    let status = Command::new("git")
        .arg("-C")
        .arg(&main)
        .args([
            "-c",
            "user.name=Test",
            "-c",
            "user.email=test@example.invalid",
            "commit",
            "--quiet",
            "--allow-empty",
            "-m",
            "init",
        ])
        .status()
        .unwrap();
    assert!(status.success());
    let status = Command::new("git")
        .arg("-C")
        .arg(&main)
        .args(["worktree", "add", "--quiet", "-b", "sibling-wt"])
        .arg(&linked)
        .status()
        .unwrap();
    assert!(status.success());
    write_read_only_layer_config(&linked);
    let home = write_codex_home(&lab, Some(&danger_home_trusting(&main)));
    inherited_codex(&lab, &home);
    let facts = inspect_at(&lab, "codex-inherited", &linked);
    assert_eq!(facts.permission_posture, PermissionPosture::Unknown);
    let output = select_inherited_boundary(&lab, &linked, &facts);
    assert_eq!(
        output.status.code(),
        Some(3),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
    assert!(
        String::from_utf8_lossy(&output.stdout).contains("technical-boundary-unknown:read-only-fs"),
        "{}",
        String::from_utf8_lossy(&output.stdout)
    );
}

#[test]
fn inherited_writable_roots_resolve_against_contributing_file_or_fail_closed() {
    let lab = Lab::new();
    lab.inventory();
    let config =
        complete_workspace_config().replace("writable_roots = []", "writable_roots = [\"out\"]");
    let home = write_codex_home(&lab, Some(&config));
    inherited_codex(&lab, &home);
    let facts = lab.facts("codex-inherited");
    assert_eq!(facts.permission_posture, PermissionPosture::Observed);
    let expected = digest_strings(&[fs::canonicalize(&home)
        .unwrap()
        .join("out")
        .to_string_lossy()
        .into_owned()]);
    assert!(
        facts.effective_permission.contains(&expected),
        "{} missing {expected}",
        facts.effective_permission
    );

    let tilde = write_codex_home(&lab, Some(&config.replace("\"out\"", "\"~/out\"")));
    inherited_codex(&lab, &tilde);
    assert_eq!(
        lab.facts("codex-inherited").permission_posture,
        PermissionPosture::Unknown
    );
}

#[test]
fn implicit_codex_home_preserves_lexical_symlink_base_for_parent_relative_roots() {
    let lab = Lab::new();
    lab.inventory();
    let separate_parent = lab.root.join("separate-parent");
    let config_store = separate_parent.join("config-store");
    fs::create_dir_all(&config_store).unwrap();
    let config =
        complete_workspace_config().replace("writable_roots = []", "writable_roots = [\"../out\"]");
    fs::write(config_store.join("config.toml"), config).unwrap();
    let physical_home = lab.root.join("physical-home");
    fs::create_dir_all(&physical_home).unwrap();
    std::os::unix::fs::symlink(&config_store, physical_home.join(".codex")).unwrap();
    let home_alias = lab.root.join("home-alias");
    std::os::unix::fs::symlink(&physical_home, &home_alias).unwrap();
    let implicit_codex_home = home_alias.join(".codex");

    lab.template(
        "codex-implicit-home",
        &format!(
            "'/usr/bin/env' '-u' 'CODEX_HOME' 'HOME={}' '{}' '--no-daemon'",
            home_alias.display(),
            lab.bin("codex")
        ),
    );
    lab.template(
        "codex-explicit-same-symlink",
        &format!(
            "'/usr/bin/env' 'CODEX_HOME={}' '{}' '--no-daemon'",
            implicit_codex_home.display(),
            lab.bin("codex")
        ),
    );

    let implicit = lab.facts("codex-implicit-home");
    let explicit = lab.facts("codex-explicit-same-symlink");
    assert_eq!(implicit.permission_posture, PermissionPosture::Observed);
    assert_eq!(explicit.permission_posture, PermissionPosture::Observed);
    let implicit_root = digest_strings(&[home_alias.join("out").to_string_lossy().into_owned()]);
    let explicit_root =
        digest_strings(&[separate_parent.join("out").to_string_lossy().into_owned()]);
    assert_ne!(implicit_root, explicit_root);
    assert!(
        implicit.effective_permission.contains(&implicit_root),
        "{} missing {implicit_root}",
        implicit.effective_permission
    );
    assert!(
        !implicit.effective_permission.contains(&explicit_root),
        "{} unexpectedly contains {explicit_root}",
        implicit.effective_permission
    );
    assert!(
        explicit.effective_permission.contains(&explicit_root),
        "{} missing {explicit_root}",
        explicit.effective_permission
    );
    assert!(
        !explicit.effective_permission.contains(&implicit_root),
        "{} unexpectedly contains {implicit_root}",
        explicit.effective_permission
    );
}

#[test]
fn missing_implicit_codex_home_is_an_absent_user_layer_not_invalid_config() {
    let lab = Lab::new();
    lab.inventory();
    let fresh_home = lab.root.join("fresh-home");
    fs::create_dir_all(&fresh_home).unwrap();
    lab.template(
        "codex-inherited",
        &format!(
            "'/usr/bin/env' '-u' 'CODEX_HOME' 'HOME={}' '{}' '--no-daemon' '-s' 'read-only' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'",
            fresh_home.display(),
            lab.bin("codex")
        ),
    );
    let facts = lab.facts_boundary("codex-inherited");
    assert_eq!(facts.permission_posture, PermissionPosture::Requested);

    let output = select_inherited_boundary(&lab, &lab.root.join("cwd"), &facts);
    assert_eq!(
        output.status.code(),
        Some(0),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
    assert!(
        String::from_utf8_lossy(&output.stdout).contains("\"outcome\": \"selected\""),
        "{}",
        String::from_utf8_lossy(&output.stdout)
    );
}

fn write_read_only_user_config(home: &Path) {
    fs::create_dir_all(home).unwrap();
    fs::write(
        home.join("config.toml"),
        "sandbox_mode = \"read-only\"\napproval_policy = \"never\"\napprovals_reviewer = \"user\"\nweb_search = \"disabled\"\n",
    )
    .unwrap();
}

fn write_read_only_implicit_config(home: &Path) {
    write_read_only_user_config(&home.join(".codex"));
}

fn implicit_read_only_template(lab: &Lab, home: &Path) {
    lab.template(
        "codex-inherited",
        &format!(
            "'/usr/bin/env' '-u' 'CODEX_HOME' 'HOME={}' '{}' '--no-daemon' '-s' 'read-only' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'",
            home.display(),
            lab.bin("codex")
        ),
    );
}

fn assert_boundary_selected(lab: &Lab, facts: &template::LaunchFacts) {
    let output = select_inherited_boundary(lab, &lab.root.join("cwd"), facts);
    assert_eq!(
        output.status.code(),
        Some(0),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
}

fn assert_boundary_unknown(lab: &Lab, facts: &template::LaunchFacts) {
    let output = select_inherited_boundary(lab, &lab.root.join("cwd"), facts);
    assert_eq!(
        output.status.code(),
        Some(3),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
    assert!(
        String::from_utf8_lossy(&output.stdout).contains("technical-boundary-unknown:read-only-fs"),
        "{}",
        String::from_utf8_lossy(&output.stdout)
    );
}

#[test]
fn relative_wrapper_codex_home_resolves_against_launch_cwd() {
    let lab = Lab::new();
    lab.inventory();
    let launch_cwd = lab.root.join("cwd");
    write_read_only_user_config(&launch_cwd.join("relative-home"));
    lab.template(
        "codex-inherited",
        &format!(
            "'/usr/bin/env' 'CODEX_HOME=relative-home' '{}' '--no-daemon'",
            lab.bin("codex")
        ),
    );
    let facts = lab.facts_boundary("codex-inherited");
    assert_eq!(
        facts.permission_posture,
        PermissionPosture::Observed,
        "{}",
        facts.effective_permission
    );
    assert!(
        facts
            .effective_permission
            .contains("config:sandbox_mode=read-only"),
        "{}",
        facts.effective_permission
    );
    assert_boundary_selected(&lab, &facts);
}

#[test]
fn wrapper_unset_and_empty_codex_home_use_implicit_home() {
    for prefix in ["'-u' 'CODEX_HOME'", "'CODEX_HOME='"] {
        let lab = Lab::new();
        lab.inventory();
        let home = lab.root.join("implicit-home");
        write_read_only_implicit_config(&home);
        lab.template(
            "codex-inherited",
            &format!(
                "'/usr/bin/env' {} 'HOME={}' '{}' '--no-daemon'",
                prefix,
                home.display(),
                lab.bin("codex")
            ),
        );
        let facts = lab.facts_boundary("codex-inherited");
        assert_eq!(
            facts.permission_posture,
            PermissionPosture::Observed,
            "{prefix}: {}",
            facts.effective_permission
        );
        assert!(
            facts
                .effective_permission
                .contains("config:sandbox_mode=read-only"),
            "{prefix}: {}",
            facts.effective_permission
        );
        assert_boundary_selected(&lab, &facts);
    }
}

#[test]
fn codex_boundary_requires_launch_bound_home_for_fixed_and_named_launches() {
    let lab = Lab::new();
    lab.inventory();
    let ambient_codex = lab.root.join("ambient-codex");
    let ambient_home = lab.root.join("ambient-home");
    fs::create_dir_all(&ambient_home).unwrap();
    write_read_only_user_config(&ambient_codex);
    let bin = lab.bin("codex");

    let select_with_helpers = |helpers: Value| {
        let helpers_path = lab.root.join("boundary-helpers.json");
        fs::write(&helpers_path, serde_json::to_vec(&helpers).unwrap()).unwrap();
        Command::new(env!("CARGO_BIN_EXE_sum-route"))
            .args([
                "select",
                "--role",
                "build",
                "--helpers",
                helpers_path.to_str().unwrap(),
                "--templates-dir",
                lab.root.join("templates").to_str().unwrap(),
                "--machine",
                &local_machine(),
                "--project",
                "example/app",
                "--context",
                "work",
                "--operation",
                "implement",
                "--launch-cwd",
                lab.root.join("cwd").to_str().unwrap(),
                "--require-technical-boundary",
                "read-only-fs",
            ])
            .env("CODEX_HOME", &ambient_codex)
            .env("HOME", &ambient_home)
            .output()
            .unwrap()
    };
    let assert_unknown = |case: &str, helpers: Value| {
        let output = select_with_helpers(helpers);
        assert_eq!(
            output.status.code(),
            Some(3),
            "{case}: {} {}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr)
        );
        assert!(
            String::from_utf8_lossy(&output.stdout)
                .contains("technical-boundary-unknown:read-only-fs"),
            "{case}: {}",
            String::from_utf8_lossy(&output.stdout)
        );
    };

    assert_unknown(
        "unwrapped fixed argv",
        json!({"build": {"argv": [bin.clone(), "--no-daemon"]}}),
    );
    lab.template("codex-unwrapped", &format!("'{bin}' '--no-daemon'"));
    assert_unknown(
        "unwrapped named template",
        json!({"build": {"template": "codex-unwrapped"}}),
    );
    lab.template(
        "codex-home-only",
        &format!(
            "'/usr/bin/env' 'HOME={}' '{}' '--no-daemon'",
            ambient_home.display(),
            bin
        ),
    );
    assert_unknown(
        "HOME without a CODEX_HOME operation",
        json!({"build": {"template": "codex-home-only"}}),
    );
    for (name, cleared) in [
        ("codex-unset-without-home", "'-u' 'CODEX_HOME'"),
        ("codex-empty-without-home", "'CODEX_HOME='"),
    ] {
        lab.template(
            name,
            &format!("'/usr/bin/env' {cleared} '{}' '--no-daemon'", bin),
        );
        assert_unknown(name, json!({"build": {"template": name}}));
    }

    let bound_codex = lab.root.join("bound-codex");
    write_read_only_user_config(&bound_codex);
    fs::write(
        ambient_codex.join("config.toml"),
        complete_workspace_config(),
    )
    .unwrap();
    let output = select_with_helpers(json!({"build": {"argv": [
        "/usr/bin/env",
        format!("CODEX_HOME={}", bound_codex.display()),
        bin.clone(),
        "--no-daemon",
    ]}}));
    assert_eq!(
        output.status.code(),
        Some(0),
        "bound explicit fixed argv: {} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );

    let implicit_home = lab.root.join("bound-implicit-home");
    write_read_only_implicit_config(&implicit_home);
    lab.template(
        "codex-bound-implicit",
        &format!(
            "'/usr/bin/env' '-u' 'CODEX_HOME' 'HOME={}' '{}' '--no-daemon'",
            implicit_home.display(),
            bin
        ),
    );
    let output = select_with_helpers(json!({"build": {"template": "codex-bound-implicit"}}));
    assert_eq!(
        output.status.code(),
        Some(0),
        "bound implicit named template: {} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
}

#[test]
fn ambient_relative_codex_home_is_not_launch_evidence() {
    let lab = Lab::new();
    lab.inventory();
    let launch_cwd = lab.root.join("cwd");
    write_read_only_user_config(&launch_cwd.join("relative-home"));
    lab.template(
        "codex-ambient-relative",
        &format!("'{}' '--no-daemon'", lab.bin("codex")),
    );
    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args([
            "inspect",
            "codex-ambient-relative",
            "--templates-dir",
            lab.root.join("templates").to_str().unwrap(),
            "--launch-cwd",
            launch_cwd.to_str().unwrap(),
        ])
        .env("CODEX_HOME", "relative-home")
        .output()
        .unwrap();
    assert_eq!(
        output.status.code(),
        Some(0),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
    let facts: template::LaunchFacts = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(facts.permission_posture, PermissionPosture::Unknown);
    assert_eq!(facts.effective_permission, "inherited");
    assert!(facts.permission_config_digest.is_none());
}

#[test]
fn launch_bound_implicit_home_ignores_ambient_non_utf8_codex_home() {
    let lab = Lab::new();
    lab.inventory();
    let home = lab.root.join("implicit-home");
    write_read_only_implicit_config(&home);
    lab.template(
        "codex-inherited",
        &format!(
            "'/usr/bin/env' '-u' 'CODEX_HOME' 'HOME={}' '{}' '--no-daemon'",
            home.display(),
            lab.bin("codex")
        ),
    );
    let mut invalid = lab.root.as_os_str().as_bytes().to_vec();
    invalid.extend_from_slice(b"/explicit-\xff");
    let invalid = std::ffi::OsString::from_vec(invalid);
    if fs::create_dir_all(PathBuf::from(invalid.clone())).is_ok() {
        write_read_only_user_config(Path::new(&invalid));
    }

    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args([
            "inspect",
            "codex-inherited",
            "--templates-dir",
            lab.root.join("templates").to_str().unwrap(),
            "--launch-cwd",
            lab.root.join("cwd").to_str().unwrap(),
            "--require-technical-boundary",
            "read-only-fs",
        ])
        .env("CODEX_HOME", &invalid)
        .output()
        .unwrap();
    assert_eq!(
        output.status.code(),
        Some(0),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
    let facts: template::LaunchFacts = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(
        facts.permission_posture,
        PermissionPosture::Observed,
        "{}",
        String::from_utf8_lossy(&output.stdout)
    );
    assert!(
        facts
            .effective_permission
            .contains("config:sandbox_mode=read-only"),
        "{}",
        facts.effective_permission
    );

    let output = select_inherited_boundary_command(
        &lab,
        lab.root.join("cwd").to_str().unwrap(),
        &facts,
        &[],
        None,
    )
    .env("CODEX_HOME", &invalid)
    .output()
    .unwrap();
    assert_eq!(
        output.status.code(),
        Some(0),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );

    fs::write(home.join(".codex/config.toml"), complete_workspace_config()).unwrap();
    let output = select_inherited_boundary_command(
        &lab,
        lab.root.join("cwd").to_str().unwrap(),
        &facts,
        &[],
        None,
    )
    .env("CODEX_HOME", &invalid)
    .output()
    .unwrap();
    assert_eq!(
        output.status.code(),
        Some(3),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
    assert!(
        String::from_utf8_lossy(&output.stdout)
            .contains("technical-boundary-unsupported:read-only-fs"),
        "{}",
        String::from_utf8_lossy(&output.stdout)
    );
}

#[test]
fn invalid_implicit_codex_home_entries_fail_closed_and_valid_symlinks_select() {
    let lab = Lab::new();
    lab.inventory();

    let dangling_entry_home = lab.root.join("dangling-entry-home");
    fs::create_dir_all(&dangling_entry_home).unwrap();
    std::os::unix::fs::symlink(
        lab.root.join("missing-codex-target"),
        dangling_entry_home.join(".codex"),
    )
    .unwrap();
    implicit_read_only_template(&lab, &dangling_entry_home);
    let facts = lab.facts_boundary("codex-inherited");
    assert_eq!(facts.permission_posture, PermissionPosture::Unknown);
    assert_boundary_unknown(&lab, &facts);

    let dangling_home = lab.root.join("dangling-home");
    std::os::unix::fs::symlink(lab.root.join("missing-home-target"), &dangling_home).unwrap();
    implicit_read_only_template(&lab, &dangling_home);
    let facts = lab.facts_boundary("codex-inherited");
    assert_eq!(facts.permission_posture, PermissionPosture::Unknown);
    assert_boundary_unknown(&lab, &facts);

    let config_store = lab.root.join("valid-config-store");
    fs::create_dir_all(&config_store).unwrap();
    let physical_home = lab.root.join("valid-physical-home");
    fs::create_dir_all(&physical_home).unwrap();
    std::os::unix::fs::symlink(&config_store, physical_home.join(".codex")).unwrap();
    let home_alias = lab.root.join("valid-home-alias");
    std::os::unix::fs::symlink(&physical_home, &home_alias).unwrap();
    implicit_read_only_template(&lab, &home_alias);
    let facts = lab.facts_boundary("codex-inherited");
    assert_eq!(facts.permission_posture, PermissionPosture::Requested);
    assert_boundary_selected(&lab, &facts);
}

#[test]
fn implicit_home_parent_spelling_tracks_lexical_user_layer_after_approval() {
    for wrapper in [false, true] {
        let lab = Lab::new();
        lab.inventory();
        let launch = lab.root.join("cwd");
        let physical = lab.root.join("physical");
        let jump_target = physical.join("jump-target");
        fs::create_dir_all(&jump_target).unwrap();
        std::os::unix::fs::symlink(&jump_target, launch.join("jump")).unwrap();
        let lexical_user = launch.join("user");
        let physical_user = physical.join("user");
        write_read_only_implicit_config(&lexical_user);
        write_read_only_implicit_config(&physical_user);
        let spelled = launch.join("jump").join("..").join("user");
        if wrapper {
            lab.template(
                "codex-inherited",
                &format!(
                    "'/usr/bin/env' '-u' 'CODEX_HOME' 'HOME={}' '{}' '--no-daemon'",
                    spelled.display(),
                    lab.bin("codex")
                ),
            );
        } else {
            lab.template(
                "codex-inherited",
                &format!("'{}' '--no-daemon'", lab.bin("codex")),
            );
        }
        let wrong_ambient = lab.root.join("wrong-ambient-home");
        fs::create_dir_all(&wrong_ambient).unwrap();
        let process_home = if wrapper {
            wrong_ambient.as_path()
        } else {
            spelled.as_path()
        };
        let facts = public_inspect_codex_inherited(&lab, Some(process_home));
        if !wrapper {
            assert_eq!(
                facts.permission_posture,
                PermissionPosture::Unknown,
                "ambient HOME must not be launch evidence: {}",
                facts.effective_permission
            );
            let refused = select_inherited_boundary_with_home(&lab, &facts, Some(process_home));
            assert_eq!(
                refused.status.code(),
                Some(3),
                "{} {}",
                String::from_utf8_lossy(&refused.stdout),
                String::from_utf8_lossy(&refused.stderr)
            );
            assert!(
                String::from_utf8_lossy(&refused.stdout)
                    .contains("technical-boundary-unknown:read-only-fs"),
                "{}",
                String::from_utf8_lossy(&refused.stdout)
            );
            continue;
        }
        assert_eq!(
            facts.permission_posture,
            PermissionPosture::Observed,
            "wrapper={wrapper}: {}",
            facts.effective_permission
        );
        assert!(
            facts
                .effective_permission
                .contains("config:sandbox_mode=read-only"),
            "wrapper={wrapper}: {}",
            facts.effective_permission
        );
        let before = select_inherited_boundary_with_home(&lab, &facts, Some(process_home));
        assert_eq!(
            before.status.code(),
            Some(0),
            "wrapper={wrapper}: {} {}",
            String::from_utf8_lossy(&before.stdout),
            String::from_utf8_lossy(&before.stderr)
        );

        fs::write(
            lexical_user.join(".codex/config.toml"),
            complete_workspace_config()
                .replace("writable_roots = []", "writable_roots = [\"out\"]"),
        )
        .unwrap();
        let after = select_inherited_boundary_with_home(&lab, &facts, Some(process_home));
        assert_eq!(
            after.status.code(),
            Some(3),
            "wrapper={wrapper}: {} {}",
            String::from_utf8_lossy(&after.stdout),
            String::from_utf8_lossy(&after.stderr)
        );
        assert!(
            String::from_utf8_lossy(&after.stdout)
                .contains("technical-boundary-unsupported:read-only-fs"),
            "wrapper={wrapper}: {}",
            String::from_utf8_lossy(&after.stdout)
        );
    }
}

#[test]
fn decorated_implicit_home_dangling_transition_fails_closed() {
    for suffix in ["/", "/.", "//"] {
        let lab = Lab::new();
        lab.inventory();
        let target = lab.root.join("home-target");
        let moved = lab.root.join("home-target-moved");
        fs::create_dir_all(&target).unwrap();
        let link = lab.root.join("home-link");
        std::os::unix::fs::symlink(&target, &link).unwrap();
        let spelling = format!("{}{suffix}", link.display());
        implicit_read_only_template(&lab, Path::new(&spelling));
        let facts = public_inspect_codex_inherited(&lab, None);
        assert_eq!(
            facts.permission_posture,
            PermissionPosture::Requested,
            "suffix={suffix:?}: {}",
            facts.effective_permission
        );
        assert!(
            facts.permission_config_digest.is_some(),
            "suffix={suffix:?}"
        );
        let before = select_inherited_boundary_with_home(&lab, &facts, None);
        assert_eq!(
            before.status.code(),
            Some(0),
            "suffix={suffix:?}: {} {}",
            String::from_utf8_lossy(&before.stdout),
            String::from_utf8_lossy(&before.stderr)
        );

        fs::rename(&target, &moved).unwrap();
        let invalid = public_inspect_codex_inherited(&lab, None);
        assert_eq!(
            invalid.permission_posture,
            PermissionPosture::Unknown,
            "suffix={suffix:?}: {}",
            invalid.effective_permission
        );
        let after = select_inherited_boundary_with_home(&lab, &facts, None);
        assert_eq!(
            after.status.code(),
            Some(3),
            "suffix={suffix:?}: {} {}",
            String::from_utf8_lossy(&after.stdout),
            String::from_utf8_lossy(&after.stderr)
        );
        assert!(
            String::from_utf8_lossy(&after.stdout)
                .contains("technical-boundary-unknown:read-only-fs"),
            "suffix={suffix:?}: {}",
            String::from_utf8_lossy(&after.stdout)
        );
    }
}

#[test]
fn implicit_home_invalid_ancestors_and_decorations_fail_closed_publicly() {
    let lab = Lab::new();
    lab.inventory();
    let dangling = lab.root.join("dangling-home-link");
    std::os::unix::fs::symlink(lab.root.join("missing-home-target"), &dangling).unwrap();
    let file = lab.root.join("home-file");
    fs::write(&file, "not a directory\n").unwrap();
    let spellings = vec![
        dangling.join("sub").to_string_lossy().into_owned(),
        file.to_string_lossy().into_owned(),
        format!("{}/", file.display()),
        format!("{}/.", file.display()),
        dangling.to_string_lossy().into_owned(),
        format!("{}/", dangling.display()),
        format!("{}/.", dangling.display()),
        format!("{}//", dangling.display()),
    ];
    for spelling in spellings {
        implicit_read_only_template(&lab, Path::new(&spelling));
        let facts = public_inspect_codex_inherited(&lab, None);
        assert_eq!(
            facts.permission_posture,
            PermissionPosture::Unknown,
            "{spelling}: {}",
            facts.effective_permission
        );
        let output = select_inherited_boundary_with_home(&lab, &facts, None);
        assert_eq!(
            output.status.code(),
            Some(3),
            "{spelling}: {} {}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr)
        );
        assert!(
            String::from_utf8_lossy(&output.stdout)
                .contains("technical-boundary-unknown:read-only-fs"),
            "{spelling}: {}",
            String::from_utf8_lossy(&output.stdout)
        );
    }
}

#[test]
fn inherited_writable_roots_use_physical_symlinked_codex_home() {
    let lab = Lab::new();
    lab.inventory();
    let physical_home = lab.root.join("physical-codex-home");
    fs::create_dir_all(&physical_home).unwrap();
    let config =
        complete_workspace_config().replace("writable_roots = []", "writable_roots = [\"out\"]");
    fs::write(physical_home.join("config.toml"), config).unwrap();
    let alias = lab.root.join("codex-home-alias");
    std::os::unix::fs::symlink(&physical_home, &alias).unwrap();
    inherited_codex(&lab, &alias);
    let facts = lab.facts("codex-inherited");
    assert_eq!(facts.permission_posture, PermissionPosture::Observed);

    let physical = digest_strings(&[fs::canonicalize(&physical_home)
        .unwrap()
        .join("out")
        .to_string_lossy()
        .into_owned()]);
    let symlink_spelling = digest_strings(&[alias.join("out").to_string_lossy().into_owned()]);
    assert_ne!(physical, symlink_spelling);
    assert!(
        facts.effective_permission.contains(&physical),
        "{} missing {physical}",
        facts.effective_permission
    );
    assert!(
        !facts.effective_permission.contains(&symlink_spelling),
        "{} unexpectedly contains {symlink_spelling}",
        facts.effective_permission
    );
}

#[test]
fn inherited_writable_roots_use_physical_parent_after_symlink_dotdot_codex_home() {
    let lab = Lab::new();
    lab.inventory();
    let container = lab.root.join("codex-home-container");
    let symlink_target = container.join("subdir");
    let physical_home = container.join("home");
    fs::create_dir_all(&symlink_target).unwrap();
    fs::create_dir_all(&physical_home).unwrap();
    let config =
        complete_workspace_config().replace("writable_roots = []", "writable_roots = [\"out\"]");
    fs::write(physical_home.join("config.toml"), config).unwrap();
    let link = lab.root.join("codex-home-parent-link");
    std::os::unix::fs::symlink(&symlink_target, &link).unwrap();
    let spelled_home = link.join("..").join("home");
    inherited_codex(&lab, &spelled_home);
    let facts = lab.facts("codex-inherited");
    assert_eq!(facts.permission_posture, PermissionPosture::Observed);

    let physical = digest_strings(&[physical_home.join("out").to_string_lossy().into_owned()]);
    let lexical_parent = digest_strings(&[lab
        .root
        .join("home")
        .join("out")
        .to_string_lossy()
        .into_owned()]);
    assert_ne!(physical, lexical_parent);
    assert!(
        facts.effective_permission.contains(&physical),
        "{} missing {physical}",
        facts.effective_permission
    );
    assert!(
        !facts.effective_permission.contains(&lexical_parent),
        "{} unexpectedly contains {lexical_parent}",
        facts.effective_permission
    );
}

#[test]
fn trusted_symlinked_project_codex_dir_preserves_project_layer_base() {
    let lab = Lab::new();
    lab.inventory();
    let checkout = lab.root.join("cwd");
    let sibling = lab.root.join("project-codex-sibling");
    fs::create_dir_all(&sibling).unwrap();
    let config = complete_workspace_config().replace(
        "writable_roots = []",
        "writable_roots = [\"../project-out\"]",
    );
    fs::write(sibling.join("config.toml"), config).unwrap();
    std::os::unix::fs::symlink(&sibling, checkout.join(".codex")).unwrap();
    let home = write_codex_home(&lab, Some(&trusted_project_base(&checkout)));
    inherited_codex(&lab, &home);

    let facts = lab.facts("codex-inherited");
    assert_eq!(facts.permission_posture, PermissionPosture::Observed);
    let expected = digest_strings(&[checkout.join("project-out").to_string_lossy().into_owned()]);
    let sibling_parent =
        digest_strings(&[lab.root.join("project-out").to_string_lossy().into_owned()]);
    assert_ne!(expected, sibling_parent);
    assert!(
        facts.effective_permission.contains(&expected),
        "{} missing {expected}",
        facts.effective_permission
    );
    assert!(
        !facts.effective_permission.contains(&sibling_parent),
        "{} unexpectedly contains {sibling_parent}",
        facts.effective_permission
    );
}

#[test]
fn writable_roots_resolve_symlink_dotdot_lexically() {
    let lab = Lab::new();
    lab.inventory();
    let target_parent = lab.root.join("writable-target-parent");
    let target = target_parent.join("target");
    fs::create_dir_all(&target).unwrap();

    let home = write_codex_home(&lab, None);
    std::os::unix::fs::symlink(&target, home.join("alias")).unwrap();
    let config = complete_workspace_config()
        .replace("writable_roots = []", "writable_roots = [\"alias/..\"]");
    fs::write(home.join("config.toml"), config).unwrap();
    inherited_codex(&lab, &home);
    let facts = lab.facts("codex-inherited");
    assert_eq!(facts.permission_posture, PermissionPosture::Observed);
    let lexical_inherited = digest_strings(&[home.to_string_lossy().into_owned()]);
    let physical = digest_strings(&[fs::canonicalize(home.join("alias/.."))
        .unwrap()
        .to_string_lossy()
        .into_owned()]);
    assert_ne!(lexical_inherited, physical);
    assert!(
        facts.effective_permission.contains(&lexical_inherited),
        "{} missing {lexical_inherited}",
        facts.effective_permission
    );
    assert!(
        !facts.effective_permission.contains(&physical),
        "{} unexpectedly contains {physical}",
        facts.effective_permission
    );

    let physical_cwd = lab.root.join("cwd");
    std::os::unix::fs::symlink(&target, physical_cwd.join("cli-alias")).unwrap();
    let launch_alias = lab.root.join("writable-launch-alias");
    std::os::unix::fs::symlink(&physical_cwd, &launch_alias).unwrap();
    let argv = vec![
        lab.bin("codex"),
        "--no-daemon".into(),
        "-s".into(),
        "workspace-write".into(),
        "-a".into(),
        "never".into(),
        "-c".into(),
        "approvals_reviewer=\"user\"".into(),
        "-c".into(),
        "web_search=\"disabled\"".into(),
        "-c".into(),
        "sandbox_workspace_write.network_access=false".into(),
        "-c".into(),
        "sandbox_workspace_write.writable_roots=[\"cli-alias/..\"]".into(),
        "-c".into(),
        "sandbox_workspace_write.exclude_tmpdir_env_var=false".into(),
        "-c".into(),
        "sandbox_workspace_write.exclude_slash_tmp=false".into(),
    ];
    let cli =
        template::inspect_argv_with_cwd("argv", "rev", "launch", &argv, None, Some(&launch_alias))
            .unwrap();
    assert_eq!(cli.permission_posture, PermissionPosture::Requested);
    let lexical_cli = digest_strings(&[physical_cwd.to_string_lossy().into_owned()]);
    let launch_spelling = digest_strings(&[launch_alias.to_string_lossy().into_owned()]);
    assert!(
        cli.effective_permission.contains(&lexical_cli),
        "{} missing {lexical_cli}",
        cli.effective_permission
    );
    assert!(
        !cli.effective_permission.contains(&physical),
        "{} unexpectedly contains {physical}",
        cli.effective_permission
    );
    assert!(
        !cli.effective_permission.contains(&launch_spelling),
        "{} unexpectedly contains {launch_spelling}",
        cli.effective_permission
    );
}

fn fresh_evidence(account: &str, binding: &str, freshness: &str, outcome: &str) -> EvidenceSet {
    let date = Command::new("/bin/date")
        .arg("-u")
        .arg("+%Y-%m-%dT%H:%M:%SZ")
        .output()
        .unwrap();
    let observed_at = String::from_utf8(date.stdout).unwrap().trim().to_string();
    let json = format!(
        r#"{{"schema_version":"v1","provider":"devin","profile":"default","account":{{"last_observed":"{account}","binding":"{binding}"}},"source":{{"kind":"test","name":"test"}},"observed_at":"{observed_at}","freshness":"{freshness}","outcome":"{outcome}","windows":[]}}"#
    );
    EvidenceSet::parse(json.as_bytes(), "test")
}

fn live_tagged_evidence(lab: &Lab, template_name: &str, evidence: &EvidenceSet) -> EvidenceSet {
    let facts = lab.facts(template_name);
    let context = sum_route::remainder::collection_context_id(
        &facts.harness,
        sum_route::remainder::remainder_collection_profile(
            &facts.harness,
            facts.credential_profile.as_deref(),
        ),
        &facts.env_overrides,
    );
    let mut tagged = evidence.clone();
    for observation in &mut tagged.observations {
        if observation.provider == facts.harness {
            observation.collection_context = Some(context.clone());
        }
    }
    tagged
}

fn decide_with_evidence(
    lab: &Lab,
    policy: &Value,
    request: &Request,
    evidence: &EvidenceSet,
) -> select::Decision {
    let policy_text = serde_json::to_string(policy).unwrap();
    let parsed = Policy::parse(policy_text.as_bytes()).unwrap();
    let revision = digest::bytes(policy_text.as_bytes());
    let mut request = request.clone();
    if request.launch_cwd.is_none() {
        request.launch_cwd = Some(lab.root.join("cwd"));
    }
    let evidence = live_tagged_evidence(lab, "devin-dangerous", evidence);
    let inputs = Inputs {
        policy: Some((&parsed, revision)),
        helpers: None,
        facts: None,
        remainder: Some(&evidence),
        prequota: None,
        fixed_launch: None,
        templates_dir: &lab.root.join("templates"),
        inspected_machine: Some("studio"),
    };
    select::decide(&request, &inputs)
}

#[test]
fn fresh_same_context_remainder_identity_authorizes_and_contradiction_fails_closed() {
    let lab = Lab::new();
    lab.inventory();
    let mut policy = lab.policy();
    add_grant(&mut policy, &lab, "devin-dangerous");
    let mut req = request();
    req.account_evidence.clear();
    let fresh = fresh_evidence("account:test", "verified", "fresh", "complete");
    let decision = decide_with_evidence(&lab, &policy, &req, &fresh);
    assert_eq!(decision.outcome, Outcome::Selected, "{decision:?}");

    let grant_ref = policy["task_grants"]["g1"]["account_ref"]
        .as_str()
        .unwrap()
        .to_string();
    req.account_evidence.insert(grant_ref);
    let contradicting = fresh_evidence("account:other", "verified", "fresh", "complete");
    let decision = decide_with_evidence(&lab, &policy, &req, &contradicting);
    assert!(
        candidate(&decision, "devin-dangerous")
            .reasons
            .contains(&"account-unverified".into())
    );

    req.account_evidence.clear();
    for evidence in [
        fresh_evidence("account:test", "historical", "fresh", "complete"),
        fresh_evidence("account:test", "verified", "stale", "complete"),
        fresh_evidence("account:test", "verified", "fresh", "partial"),
    ] {
        let decision = decide_with_evidence(&lab, &policy, &req, &evidence);
        assert!(
            candidate(&decision, "devin-dangerous")
                .reasons
                .contains(&"account-unverified".into())
        );
    }
}

#[test]
fn cli_copied_attestation_never_substitutes_for_current_remainder_evidence() {
    for fixed in [false, true] {
        let lab = Lab::new();
        lab.inventory();
        let mut policy = lab.policy();
        add_grant(&mut policy, &lab, "devin-dangerous");
        policy["roles"]["build"]["preference"] = json!(["devin-dangerous"]);
        policy["task_grants"]["g1"]["expires_at"] = json!(4_000_000_000_u64);
        policy["task_grants"]["g1"]["machine"] = json!(local_machine());
        let attestation = policy["task_grants"]["g1"]["account_ref"]
            .as_str()
            .unwrap()
            .to_string();
        let policy_path = lab.root.join("routing.json");
        fs::write(&policy_path, serde_json::to_vec_pretty(&policy).unwrap()).unwrap();
        let mut base = vec![
            "select".to_string(),
            "--role".into(),
            "build".into(),
            "--policy".into(),
            policy_path.to_string_lossy().into_owned(),
            "--templates-dir".into(),
            lab.root.join("templates").to_string_lossy().into_owned(),
            "--machine".into(),
            local_machine(),
            "--project".into(),
            "example/app".into(),
            "--context".into(),
            "work".into(),
            "--task-id".into(),
            "sum-399".into(),
            "--operation".into(),
            "implement".into(),
            "--launch-cwd".into(),
            lab.root.join("cwd").to_string_lossy().into_owned(),
            "--account-evidence".into(),
            attestation,
        ];
        if fixed {
            let helpers = lab.root.join("helpers.json");
            fs::write(&helpers, r#"{"build":{"template":"devin-dangerous"}}"#).unwrap();
            base.push("--helpers".into());
            base.push(helpers.to_string_lossy().into_owned());
        }
        let run = |extra: &[String]| {
            let mut args = base.clone();
            args.extend(extra.iter().cloned());
            Command::new(env!("CARGO_BIN_EXE_sum-route"))
                .args(args)
                .output()
                .unwrap()
        };
        let output = run(&[]);
        assert_eq!(output.status.code(), Some(3), "fixed={fixed}");
        assert!(
            String::from_utf8_lossy(&output.stdout).contains("account-unverified"),
            "fixed={fixed}"
        );

        let date = Command::new("/bin/date")
            .arg("-u")
            .arg("+%Y-%m-%dT%H:%M:%SZ")
            .output()
            .unwrap();
        let observed_at = String::from_utf8(date.stdout).unwrap().trim().to_string();
        let mismatch = lab.root.join("mismatch.json");
        fs::write(&mismatch, format!(
            r#"{{"schema_version":"v1","provider":"devin","profile":"default","account":{{"last_observed":"account:test","binding":"mismatch"}},"source":{{"kind":"test","name":"test"}},"observed_at":"{observed_at}","freshness":"fresh","outcome":"complete","windows":[]}}"#
        )).unwrap();
        for evidence in [mismatch.clone(), {
            let unavailable = lab.root.join("unavailable.json");
            fs::write(&unavailable, r#"{"schema_version":"v2","outcome":"unavailable","observations":[],"observation_metadata":[],"diagnostics":[{"category":"quota_collection_failure","origin":"producer","scope":"collection","provider":"devin","profile":"default","message":"bounded collection failed"}]}"#).unwrap();
            unavailable
        }] {
            let output = run(&[
                "--remainder-file".into(),
                evidence.to_string_lossy().into_owned(),
            ]);
            assert_eq!(output.status.code(), Some(3), "fixed={fixed}");
            assert!(
                String::from_utf8_lossy(&output.stdout).contains("account-unverified"),
                "fixed={fixed}: {}",
                String::from_utf8_lossy(&output.stdout)
            );
        }

        let fresh = lab.root.join("fresh.json");
        fs::write(&fresh, format!(
            r#"{{"schema_version":"v1","provider":"devin","profile":"default","account":{{"last_observed":"account:test","binding":"verified"}},"source":{{"kind":"test","name":"test"}},"observed_at":"{observed_at}","freshness":"fresh","outcome":"complete","windows":[]}}"#
        )).unwrap();
        let output = run(&[
            "--remainder-file".into(),
            fresh.to_string_lossy().into_owned(),
        ]);
        assert_eq!(
            output.status.code(),
            Some(3),
            "fixed={fixed}: {} {}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr)
        );
        assert!(
            String::from_utf8_lossy(&output.stdout).contains("account-unverified"),
            "fixed={fixed}: {}",
            String::from_utf8_lossy(&output.stdout)
        );

        let output = run(&[
            "--remainder-live".into(),
            "devin".into(),
            "--remainder-bin".into(),
            write_fresh_remainder(&lab).to_string_lossy().into_owned(),
        ]);
        assert_eq!(
            output.status.code(),
            Some(0),
            "fixed={fixed}: {} {}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr)
        );
    }
}

#[test]
fn cli_current_pin_tolerates_missing_policy_but_fixed_helper_fails_closed() {
    let lab = Lab::new();
    lab.inventory();
    let missing = lab.root.join("missing-policy.json");
    let base_args = |pin: bool| {
        let mut args = vec![
            "select".to_string(),
            "--role".into(),
            "build".into(),
            "--policy".into(),
            missing.to_string_lossy().into_owned(),
            "--templates-dir".into(),
            lab.root.join("templates").to_string_lossy().into_owned(),
            "--machine".into(),
            local_machine(),
            "--launch-cwd".into(),
            lab.root.join("cwd").to_string_lossy().into_owned(),
        ];
        if pin {
            args.push("--pin".into());
            args.push("devin-dangerous".into());
        } else {
            let helpers = lab.root.join("helpers.json");
            fs::write(&helpers, r#"{"build":{"template":"devin-dangerous"}}"#).unwrap();
            args.push("--helpers".into());
            args.push(helpers.to_string_lossy().into_owned());
        }
        args
    };
    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args(base_args(true))
        .output()
        .unwrap();
    assert_eq!(
        output.status.code(),
        Some(0),
        "{}",
        String::from_utf8_lossy(&output.stderr)
    );
    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args(base_args(false))
        .output()
        .unwrap();
    assert_eq!(output.status.code(), Some(2));
}

#[test]
fn cli_boundary_inspect_digest_matches_select_digest() {
    let lab = Lab::new();
    lab.inventory();
    let mut policy = lab.policy();
    policy["templates"]["codex-read-only"] = lab.candidate_boundary("codex-read-only");
    policy["roles"]["build"]["preference"] = json!(["codex-read-only"]);
    let policy_path = lab.root.join("routing.json");
    fs::write(&policy_path, serde_json::to_vec_pretty(&policy).unwrap()).unwrap();
    let templates = lab.root.join("templates").to_string_lossy().into_owned();
    let cwd = lab.root.join("cwd").to_string_lossy().into_owned();
    let shared = [
        "--templates-dir",
        templates.as_str(),
        "--launch-cwd",
        cwd.as_str(),
        "--require-technical-boundary",
        "read-only-fs",
    ];
    let mut select_args = vec![
        "select".to_string(),
        "--role".into(),
        "build".into(),
        "--policy".into(),
        policy_path.to_string_lossy().into_owned(),
        "--machine".into(),
        local_machine(),
    ];
    select_args.extend(shared.iter().map(|v| v.to_string()));
    let select = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args(select_args)
        .output()
        .unwrap();
    assert!(
        matches!(select.status.code(), Some(0) | Some(3)),
        "{}",
        String::from_utf8_lossy(&select.stderr)
    );
    let decision: Value = serde_json::from_slice(&select.stdout).unwrap();
    let mut inspect_args = vec!["inspect".to_string(), "codex-read-only".into()];
    inspect_args.extend(shared.iter().map(|v| v.to_string()));
    let inspect = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args(inspect_args)
        .output()
        .unwrap();
    assert_eq!(inspect.status.code(), Some(0));
    let inspected: Value = serde_json::from_slice(&inspect.stdout).unwrap();
    assert_eq!(
        inspected["permission_config_digest"],
        decision["candidates"][0]["authorization"]["permission_config_digest"]
    );
}

fn exact_cli_args(lab: &Lab, fixed: bool) -> (Vec<String>, PathBuf) {
    let mut policy = lab.policy();
    add_grant(&mut policy, lab, "devin-dangerous");
    policy["roles"]["build"]["preference"] = json!(["devin-dangerous"]);
    policy["task_grants"]["g1"]["machine"] = json!(local_machine());
    let now = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .unwrap()
        .as_secs();
    policy["task_grants"]["g1"]["expires_at"] = json!(now + 120);
    let attestation = policy["task_grants"]["g1"]["account_ref"]
        .as_str()
        .unwrap()
        .to_string();
    let policy_path = lab.root.join("routing.json");
    fs::write(&policy_path, serde_json::to_vec_pretty(&policy).unwrap()).unwrap();
    let mut args = vec![
        "select".to_string(),
        "--role".into(),
        "build".into(),
        "--policy".into(),
        policy_path.to_string_lossy().into_owned(),
        "--templates-dir".into(),
        lab.root.join("templates").to_string_lossy().into_owned(),
        "--machine".into(),
        local_machine(),
        "--project".into(),
        "example/app".into(),
        "--context".into(),
        "work".into(),
        "--task-id".into(),
        "sum-399".into(),
        "--operation".into(),
        "implement".into(),
        "--launch-cwd".into(),
        lab.root.join("cwd").to_string_lossy().into_owned(),
        "--account-evidence".into(),
        attestation,
    ];
    if fixed {
        let helpers = lab.root.join("helpers.json");
        fs::write(&helpers, r#"{"build":{"template":"devin-dangerous"}}"#).unwrap();
        args.push("--helpers".into());
        args.push(helpers.to_string_lossy().into_owned());
    }
    (args, policy_path)
}

fn capture_file_at(
    lab: &Lab,
    name: &str,
    provider: &str,
    account: &str,
    observed_at: &str,
) -> PathBuf {
    let path = lab.root.join(name);
    fs::write(
        &path,
        format!(
            r#"{{"schema_version":"v1","provider":"{provider}","profile":"default","account":{{"last_observed":"{account}","binding":"verified"}},"source":{{"kind":"test","name":"test"}},"observed_at":"{observed_at}","freshness":"fresh","outcome":"complete","windows":[]}}"#
        ),
    )
    .unwrap();
    path
}

fn capture_file(lab: &Lab, name: &str, provider: &str, account: &str) -> PathBuf {
    capture_file_at(
        lab,
        name,
        provider,
        account,
        &sum_route::remainder::current_time(),
    )
}

fn unavailable_file(lab: &Lab, name: &str, provider: &str) -> PathBuf {
    lab.root.join(name).tap_write(format!(
        r#"{{"schema_version":"v2","outcome":"unavailable","observations":[],"observation_metadata":[],"diagnostics":[{{"category":"quota_collection_failure","origin":"producer","scope":"collection","provider":"{provider}","profile":"default","message":"bounded collection failed"}}]}}"#
    ))
}

trait TapWrite {
    fn tap_write(&self, contents: String) -> PathBuf;
}
impl TapWrite for PathBuf {
    fn tap_write(&self, contents: String) -> PathBuf {
        fs::write(self, contents).unwrap();
        self.clone()
    }
}

fn counting_remainder(lab: &Lab, body: &str) -> (PathBuf, PathBuf) {
    let count = lab.root.join("collector-count");
    let bin = lab.root.join("remainder-counting");
    fs::write(
        &bin,
        format!("#!/bin/sh\necho x >> '{}'\n{}", count.display(), body),
    )
    .unwrap();
    fs::set_permissions(&bin, fs::Permissions::from_mode(0o755)).unwrap();
    (bin, count)
}

fn run_cli(mut base: Vec<String>, extra: &[String]) -> std::process::Output {
    base.extend(extra.iter().cloned());
    Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args(base)
        .output()
        .unwrap()
}

#[test]
fn cli_fixed_matching_capture_still_refreshes_and_newer_account_refuses() {
    let lab = Lab::new();
    lab.inventory();
    let (base, _) = exact_cli_args(&lab, true);
    let captured = capture_file(&lab, "captured.json", "devin", "account:test");
    let body = r#"observed=$(/bin/date -u '+%Y-%m-%dT%H:%M:%SZ')
printf '%s\n' "{\"schema_version\":\"v1\",\"provider\":\"devin\",\"profile\":\"default\",\"account\":{\"last_observed\":\"account:other\",\"binding\":\"verified\"},\"source\":{\"kind\":\"test\",\"name\":\"test\"},\"observed_at\":\"${observed}\",\"freshness\":\"fresh\",\"outcome\":\"complete\",\"windows\":[]}"
"#;
    let (bin, count) = counting_remainder(&lab, body);
    let output = run_cli(
        base,
        &[
            "--remainder-file".into(),
            captured.to_string_lossy().into_owned(),
            "--remainder-live".into(),
            "devin".into(),
            "--remainder-bin".into(),
            bin.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(
        output.status.code(),
        Some(3),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
    assert_eq!(fs::read_to_string(count).unwrap().lines().count(), 1);
}

fn live_v2_script(provider: &str, account: &str, observed_at: &str) -> String {
    live_v2_script_observations(provider, &[(account, observed_at)])
}

fn live_v2_script_observations(provider: &str, entries: &[(&str, &str)]) -> String {
    let entries: Vec<_> = entries
        .iter()
        .map(|(account, observed_at)| (*account, *observed_at, None))
        .collect();
    live_v2_script_observations_with_source_at(provider, &entries)
}

fn live_v2_script_observations_with_source_at(
    provider: &str,
    entries: &[(&str, &str, Option<&str>)],
) -> String {
    let observations: Vec<Value> = entries
        .iter()
        .map(|(account, observed_at, source_at)| {
            let mut observation = json!({
                "schema_version": "v1",
                "provider": provider,
                "profile": "default",
                "account": {"last_observed": account, "binding": "verified"},
                "source": {"kind": "test", "name": "test"},
                "observed_at": observed_at,
                "freshness": "fresh",
                "outcome": "complete",
                "windows": []
            });
            if let Some(source_at) = source_at {
                observation["source_at"] = json!(source_at);
            }
            observation
        })
        .collect();
    let metadata: Vec<Value> = observations
        .iter()
        .map(|observation| {
            json!({
                "provider": observation["provider"],
                "profile": observation["profile"],
                "observed_at": observation["observed_at"],
                "source_binding": {
                    "status": "established",
                    "reference": "sbv1_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
                },
                "windows": {}
            })
        })
        .collect();
    let envelope = json!({
        "schema_version": "v2",
        "outcome": "complete",
        "observations": observations,
        "observation_metadata": metadata,
        "diagnostics": []
    });
    format!("printf '%s\\n' '{}'\n", envelope)
}

fn legacy_fallback_account_script(account: &str) -> String {
    format!(
        r#"format=""
while [ "$#" -gt 0 ]; do
    if [ "$1" = "--format" ]; then
        format="$2"
        shift 2
    else
        shift
    fi
done
if [ "$format" = "json-v2" ]; then
    echo 'unsupported format "json-v2"' >&2
    exit 2
fi
observed=$(/bin/date -u '+%Y-%m-%dT%H:%M:%SZ')
printf '%s\n' "{{\"schema_version\":\"v1\",\"provider\":\"devin\",\"profile\":\"default\",\"account\":{{\"last_observed\":\"{account}\",\"binding\":\"verified\"}},\"source\":{{\"kind\":\"test\",\"name\":\"test\"}},\"observed_at\":\"${{observed}}\",\"freshness\":\"fresh\",\"outcome\":\"complete\",\"windows\":[]}}"
"#
    )
}

#[test]
fn cli_attempted_live_v2_refresh_supersedes_same_scope_capture() {
    for fixed in [false, true] {
        for seconds_older in [600_i64, 2_i64] {
            let lab = Lab::new();
            lab.inventory();
            let (base, _) = exact_cli_args(&lab, fixed);
            let captured_at = sum_route::remainder::current_time();
            let captured =
                capture_file_at(&lab, "captured.json", "devin", "account:test", &captured_at);
            let live_at = sum_route::remainder::format_time(
                sum_route::remainder::parse_time(&captured_at).unwrap() - seconds_older,
            );
            let body = live_v2_script("devin", "account:other", &live_at);
            let (bin, count) = counting_remainder(&lab, &body);
            let output = run_cli(
                base,
                &[
                    "--remainder-file".into(),
                    captured.to_string_lossy().into_owned(),
                    "--remainder-live".into(),
                    "devin".into(),
                    "--remainder-bin".into(),
                    bin.to_string_lossy().into_owned(),
                ],
            );
            assert_eq!(
                output.status.code(),
                Some(3),
                "fixed={fixed} seconds_older={seconds_older}: {} {}",
                String::from_utf8_lossy(&output.stdout),
                String::from_utf8_lossy(&output.stderr)
            );
            assert_eq!(
                fs::read_to_string(&count).unwrap().lines().count(),
                1,
                "fixed={fixed} seconds_older={seconds_older}"
            );
        }
    }
}

#[test]
fn cli_live_v2_matching_account_authorizes() {
    for fixed in [false, true] {
        let lab = Lab::new();
        lab.inventory();
        let (base, _) = exact_cli_args(&lab, fixed);
        let body = live_v2_script(
            "devin",
            "account:test",
            &sum_route::remainder::current_time(),
        );
        let (bin, count) = counting_remainder(&lab, &body);
        let output = run_cli(
            base,
            &[
                "--remainder-live".into(),
                "devin".into(),
                "--remainder-bin".into(),
                bin.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(
            output.status.code(),
            Some(0),
            "fixed={fixed}: {} {}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr)
        );
        assert_eq!(
            fs::read_to_string(&count).unwrap().lines().count(),
            1,
            "fixed={fixed}"
        );
    }
}

#[test]
fn cli_legacy_fallback_live_refresh_supersedes_pre_refresh_unavailable_capture() {
    for fixed in [false, true] {
        let lab = Lab::new();
        lab.inventory();
        let (base, _) = exact_cli_args(&lab, fixed);
        let unavailable = unavailable_file(&lab, "pre-refresh-unavailable.json", "devin");
        let (bin, count) =
            counting_remainder(&lab, &legacy_fallback_account_script("account:test"));
        let output = run_cli(
            base,
            &[
                "--remainder-file".into(),
                unavailable.to_string_lossy().into_owned(),
                "--remainder-live".into(),
                "devin".into(),
                "--remainder-bin".into(),
                bin.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(
            output.status.code(),
            Some(0),
            "fixed={fixed}: {} {}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr)
        );
        assert_eq!(
            fs::read_to_string(&count).unwrap().lines().count(),
            2,
            "fixed={fixed}"
        );
    }
}

#[test]
fn cli_live_v2_expired_rows_do_not_veto_current_matching_account() {
    for fixed in [false, true] {
        for expired_source in [false, true] {
            let lab = Lab::new();
            lab.inventory();
            let (base, _) = exact_cli_args(&lab, fixed);
            let current_at = sum_route::remainder::current_time();
            let current_seconds = sum_route::remainder::parse_time(&current_at).unwrap();
            let old_at = sum_route::remainder::format_time(current_seconds - 600);
            let older_observed_at = sum_route::remainder::format_time(current_seconds - 2);
            let entries = if expired_source {
                vec![
                    ("account:test", current_at.as_str(), None),
                    (
                        "account:other",
                        older_observed_at.as_str(),
                        Some(old_at.as_str()),
                    ),
                ]
            } else {
                vec![
                    ("account:test", current_at.as_str(), None),
                    ("account:other", old_at.as_str(), None),
                ]
            };
            let body = live_v2_script_observations_with_source_at("devin", &entries);
            let (bin, count) = counting_remainder(&lab, &body);
            let output = run_cli(
                base,
                &[
                    "--remainder-live".into(),
                    "devin".into(),
                    "--remainder-bin".into(),
                    bin.to_string_lossy().into_owned(),
                ],
            );
            assert_eq!(
                output.status.code(),
                Some(0),
                "fixed={fixed} expired_source={expired_source}: {} {}",
                String::from_utf8_lossy(&output.stdout),
                String::from_utf8_lossy(&output.stderr)
            );
            assert_eq!(
                fs::read_to_string(&count).unwrap().lines().count(),
                1,
                "fixed={fixed} expired_source={expired_source}"
            );
        }
    }
}

#[test]
fn cli_live_v2_conflicting_accounts_across_timestamps_refuse() {
    for fixed in [false, true] {
        let lab = Lab::new();
        lab.inventory();
        let (base, _) = exact_cli_args(&lab, fixed);
        let newer_at = sum_route::remainder::current_time();
        let older_at = sum_route::remainder::format_time(
            sum_route::remainder::parse_time(&newer_at).unwrap() - 2,
        );
        let body = live_v2_script_observations(
            "devin",
            &[("account:other", &older_at), ("account:test", &newer_at)],
        );
        let (bin, count) = counting_remainder(&lab, &body);
        let output = run_cli(
            base,
            &[
                "--remainder-live".into(),
                "devin".into(),
                "--remainder-bin".into(),
                bin.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(
            output.status.code(),
            Some(3),
            "fixed={fixed}: {} {}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr)
        );
        assert!(
            String::from_utf8_lossy(&output.stdout).contains("account-unverified"),
            "fixed={fixed}: {}",
            String::from_utf8_lossy(&output.stdout)
        );
        assert_eq!(
            fs::read_to_string(&count).unwrap().lines().count(),
            1,
            "fixed={fixed}"
        );
    }
}

#[test]
fn cli_attempted_live_scope_does_not_poison_unrelated_live_account() {
    let lab = Lab::new();
    lab.inventory();
    let (base, policy_path) = exact_cli_args(&lab, false);
    let base = without_option(base, "--account-evidence");
    let mut policy: Value = serde_json::from_slice(&fs::read(&policy_path).unwrap()).unwrap();
    let now = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .unwrap()
        .as_secs();
    let mut grok_grant = lab.grant("grok-bypass");
    grok_grant["machine"] = json!(local_machine());
    grok_grant["expires_at"] = json!(now + 120);
    policy["task_grants"]["g2"] = grok_grant;
    policy["templates"]["grok-bypass"]["account_context"] = json!("operator-account");
    policy["roles"]["build"]["preference"] = json!(["devin-dangerous", "grok-bypass"]);
    fs::write(&policy_path, serde_json::to_vec_pretty(&policy).unwrap()).unwrap();
    let body = r#"observed=$(/bin/date -u '+%Y-%m-%dT%H:%M:%SZ')
account=account:other
if [ "$2" = grok ]; then account=account:test; fi
printf '%s\n' "{\"schema_version\":\"v1\",\"provider\":\"${2}\",\"profile\":\"default\",\"account\":{\"last_observed\":\"${account}\",\"binding\":\"verified\"},\"source\":{\"kind\":\"test\",\"name\":\"test\"},\"observed_at\":\"${observed}\",\"freshness\":\"fresh\",\"outcome\":\"complete\",\"windows\":[]}"
"#;
    let (bin, count) = counting_remainder(&lab, body);
    let output = run_cli(
        base,
        &[
            "--remainder-live".into(),
            "devin".into(),
            "--remainder-live".into(),
            "grok".into(),
            "--remainder-bin".into(),
            bin.to_string_lossy().into_owned(),
        ],
    );
    let stdout = String::from_utf8_lossy(&output.stdout);
    assert_eq!(
        output.status.code(),
        Some(0),
        "{} {}",
        stdout,
        String::from_utf8_lossy(&output.stderr)
    );
    let decision: Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(decision["template"], "grok-bypass");
    assert_eq!(fs::read_to_string(&count).unwrap().lines().count(), 2);
}

#[test]
fn cli_fixed_foreign_allowance_provider_refuses_before_live_collection() {
    let lab = Lab::new();
    lab.inventory();
    let (base, policy_path) = exact_cli_args(&lab, true);
    let mut policy: Value = serde_json::from_slice(&fs::read(&policy_path).unwrap()).unwrap();
    policy["templates"]["devin-dangerous"]["allowance"] = json!({"provider": "codex"});
    fs::write(&policy_path, serde_json::to_vec_pretty(&policy).unwrap()).unwrap();
    let (bin, count) = counting_remainder(&lab, "exit 0\n");
    let output = run_cli(
        base,
        &[
            "--remainder-live".into(),
            "devin".into(),
            "--remainder-bin".into(),
            bin.to_string_lossy().into_owned(),
        ],
    );
    let stdout = String::from_utf8_lossy(&output.stdout);
    assert_eq!(output.status.code(), Some(3), "{stdout}");
    assert!(stdout.contains("allowance-provider-foreign"), "{stdout}");
    assert!(!count.exists());
}

#[test]
fn cli_fixed_revoked_grant_refuses_before_opening_missing_capture() {
    let lab = Lab::new();
    lab.inventory();
    let (base, policy_path) = exact_cli_args(&lab, true);
    let mut policy: Value = serde_json::from_slice(&fs::read(&policy_path).unwrap()).unwrap();
    policy["task_grants"]["g1"]["revoked"] = json!(true);
    fs::write(&policy_path, serde_json::to_vec_pretty(&policy).unwrap()).unwrap();
    let output = run_cli(
        base,
        &[
            "--remainder-file".into(),
            lab.root
                .join("missing-capture.json")
                .to_string_lossy()
                .into_owned(),
        ],
    );
    let stdout = String::from_utf8_lossy(&output.stdout);
    assert_eq!(
        output.status.code(),
        Some(3),
        "{} {}",
        stdout,
        String::from_utf8_lossy(&output.stderr)
    );
    assert!(stdout.contains("task-grant-revoked"), "{stdout}");
}

#[test]
fn cli_untagged_captured_account_never_authorizes_launch_bound_context() {
    for fixed in [false, true] {
        let lab = Lab::new();
        lab.inventory();
        let (base, _) = exact_cli_args(&lab, fixed);
        let captured = capture_file(&lab, "captured.json", "devin", "account:test");
        let output = run_cli(
            base,
            &[
                "--remainder-file".into(),
                captured.to_string_lossy().into_owned(),
            ],
        );
        let stdout = String::from_utf8_lossy(&output.stdout);
        assert_eq!(output.status.code(), Some(3), "fixed={fixed}: {stdout}");
        assert!(
            stdout.contains("account-unverified"),
            "fixed={fixed}: {stdout}"
        );
    }
}

#[test]
fn cli_live_unavailable_refresh_poisons_prior_capture() {
    for fixed in [false, true] {
        let lab = Lab::new();
        lab.inventory();
        let (base, _) = exact_cli_args(&lab, fixed);
        let captured = capture_file(&lab, "captured.json", "devin", "account:test");
        let body = r#"printf '%s\n' '{"schema_version":"v2","outcome":"unavailable","observations":[],"observation_metadata":[],"diagnostics":[{"category":"quota_collection_failure","origin":"producer","scope":"collection","provider":"devin","profile":"default","message":"bounded collection failed"}]}'
"#;
        let (bin, count) = counting_remainder(&lab, body);
        let output = run_cli(
            base,
            &[
                "--remainder-file".into(),
                captured.to_string_lossy().into_owned(),
                "--remainder-live".into(),
                "devin".into(),
                "--remainder-bin".into(),
                bin.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(
            output.status.code(),
            Some(3),
            "fixed={fixed}: {}",
            String::from_utf8_lossy(&output.stdout)
        );
        assert_eq!(
            fs::read_to_string(count).unwrap().lines().count(),
            1,
            "fixed={fixed}"
        );
    }
}

#[test]
fn cli_static_account_context_mismatch_never_invokes_live_collection() {
    for fixed in [false, true] {
        let lab = Lab::new();
        lab.inventory();
        let (mut base, _) = exact_cli_args(&lab, fixed);
        let other = lab.root.join("other-cwd");
        fs::create_dir_all(&other).unwrap();
        let index = base.iter().position(|arg| arg == "--launch-cwd").unwrap();
        base[index + 1] = other.to_string_lossy().into_owned();
        let (bin, count) = counting_remainder(&lab, "exit 0\n");
        let output = run_cli(
            base,
            &[
                "--remainder-live".into(),
                "devin".into(),
                "--remainder-bin".into(),
                bin.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(output.status.code(), Some(3), "fixed={fixed}");
        assert!(!count.exists(), "fixed={fixed}");
    }
}

#[test]
fn cli_post_collection_clock_rejects_grant_expired_during_refresh() {
    for fixed in [false, true] {
        let lab = Lab::new();
        lab.inventory();
        let (base, policy_path) = exact_cli_args(&lab, fixed);
        let mut policy: Value = serde_json::from_slice(&fs::read(&policy_path).unwrap()).unwrap();
        let now = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .unwrap()
            .as_secs();
        policy["task_grants"]["g1"]["expires_at"] = json!(now + 2);
        fs::write(&policy_path, serde_json::to_vec_pretty(&policy).unwrap()).unwrap();
        let body = r#"sleep 3
observed=$(/bin/date -u '+%Y-%m-%dT%H:%M:%SZ')
printf '%s\n' "{\"schema_version\":\"v1\",\"provider\":\"devin\",\"profile\":\"default\",\"account\":{\"last_observed\":\"account:test\",\"binding\":\"verified\"},\"source\":{\"kind\":\"test\",\"name\":\"test\"},\"observed_at\":\"${observed}\",\"freshness\":\"fresh\",\"outcome\":\"complete\",\"windows\":[]}"
"#;
        let (bin, count) = counting_remainder(&lab, body);
        let output = run_cli(
            base,
            &[
                "--remainder-live".into(),
                "devin".into(),
                "--remainder-bin".into(),
                bin.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(
            output.status.code(),
            Some(3),
            "fixed={fixed}: {}",
            String::from_utf8_lossy(&output.stdout)
        );
        assert!(
            String::from_utf8_lossy(&output.stdout).contains("task-grant-expired"),
            "fixed={fixed}"
        );
        assert_eq!(
            fs::read_to_string(count).unwrap().lines().count(),
            1,
            "fixed={fixed}"
        );
    }
}

#[test]
fn cli_fifo_remainder_never_blocks_pin_or_automatic_input() {
    let lab = Lab::new();
    lab.inventory();
    let fifo = lab.root.join("evidence.fifo");
    let status = Command::new("mkfifo").arg(&fifo).status().unwrap();
    assert!(status.success());
    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args([
            "select",
            "--role",
            "build",
            "--templates-dir",
            lab.root.join("templates").to_str().unwrap(),
            "--machine",
            &local_machine(),
            "--pin",
            "devin-dangerous",
            "--remainder-file",
            fifo.to_str().unwrap(),
        ])
        .output()
        .unwrap();
    assert_eq!(
        output.status.code(),
        Some(0),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );

    let mut policy = lab.policy();
    policy["roles"]["build"]["preference"] = json!(["devin-dangerous"]);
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
            "--remainder-file",
            fifo.to_str().unwrap(),
        ])
        .output()
        .unwrap();
    assert_eq!(output.status.code(), Some(2));
}

#[test]
fn cli_previous_base_decision_without_permission_evidence_is_accepted() {
    let lab = Lab::new();
    lab.inventory();
    let facts = lab.facts("devin-dangerous");
    let previous = json!({
        "schema": "sum-route-decision-v1",
        "role": "build",
        "outcome": "selected",
        "source": "user-pin",
        "template": "devin-dangerous",
        "argv_executable": null,
        "reasons": ["user-pin"],
        "observations": [],
        "machine": local_machine(),
        "project": null,
        "context": null,
        "require": [],
        "min_quality": null,
        "task_id": null,
        "operation": null,
        "effective_require": [],
        "effective_min_quality": 0,
        "argv_digest": null,
        "policy_revision": null,
        "facts_revision": null,
        "launch": {
            "template": facts.template,
            "template_revision": facts.template_revision,
            "launch_digest": facts.launch_digest,
            "executable_spec": facts.executable_spec,
            "executable": facts.executable,
            "launch_executable": facts.launch_executable,
            "executable_source": facts.executable_source,
            "env_wrapper": facts.env_wrapper,
            "harness": facts.harness,
            "env_keys": facts.env_keys,
            "permission": facts.permission,
            "no_daemon": facts.no_daemon,
            "submit": facts.submit,
        },
        "candidates": [],
    });
    let previous_path = lab.root.join("previous.json");
    fs::write(
        &previous_path,
        serde_json::to_vec_pretty(&previous).unwrap(),
    )
    .unwrap();
    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args([
            "select",
            "--role",
            "build",
            "--templates-dir",
            lab.root.join("templates").to_str().unwrap(),
            "--machine",
            &local_machine(),
            "--pin",
            "devin-dangerous",
            "--previous",
            previous_path.to_str().unwrap(),
        ])
        .output()
        .unwrap();
    assert_eq!(
        output.status.code(),
        Some(0),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
}

fn without_option(mut args: Vec<String>, flag: &str) -> Vec<String> {
    let index = args.iter().position(|arg| arg == flag).unwrap();
    args.drain(index..index + 2).for_each(drop);
    args
}

fn replace_option(mut args: Vec<String>, flag: &str, value: String) -> Vec<String> {
    let index = args.iter().position(|arg| arg == flag).unwrap();
    args[index + 1] = value;
    args
}

fn fresh_account_script(account: &str) -> String {
    format!(
        r#"observed=$(/bin/date -u '+%Y-%m-%dT%H:%M:%SZ')
printf '%s\n' "{{\"schema_version\":\"v1\",\"provider\":\"${{2}}\",\"profile\":\"default\",\"account\":{{\"last_observed\":\"{account}\",\"binding\":\"verified\"}},\"source\":{{\"kind\":\"test\",\"name\":\"test\"}},\"observed_at\":\"${{observed}}\",\"freshness\":\"fresh\",\"outcome\":\"complete\",\"windows\":[]}}"
"#
    )
}

#[test]
fn cli_fixed_omitted_machine_refreshes_instead_of_reusing_capture() {
    let lab = Lab::new();
    lab.inventory();
    let (base, _) = exact_cli_args(&lab, true);
    let base = without_option(base, "--machine");
    let captured = capture_file(&lab, "captured.json", "devin", "account:test");
    let (bin, count) = counting_remainder(&lab, &fresh_account_script("account:other"));
    let output = run_cli(
        base,
        &[
            "--remainder-file".into(),
            captured.to_string_lossy().into_owned(),
            "--remainder-live".into(),
            "devin".into(),
            "--remainder-bin".into(),
            bin.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(
        output.status.code(),
        Some(3),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
    assert_eq!(fs::read_to_string(count).unwrap().lines().count(), 1);
}

#[test]
fn cli_fixed_omitted_machine_live_only_can_authorize() {
    let lab = Lab::new();
    lab.inventory();
    let (base, _) = exact_cli_args(&lab, true);
    let base = without_option(base, "--machine");
    let (bin, count) = counting_remainder(&lab, &fresh_account_script("account:test"));
    let output = run_cli(
        base,
        &[
            "--remainder-live".into(),
            "devin".into(),
            "--remainder-bin".into(),
            bin.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(
        output.status.code(),
        Some(0),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
    assert_eq!(fs::read_to_string(count).unwrap().lines().count(), 1);
}

#[test]
fn cli_fixed_nonaccount_failures_never_invoke_live_collection() {
    for argv_mismatch in [true, false] {
        let lab = Lab::new();
        lab.inventory();
        let (mut base, _) = exact_cli_args(&lab, true);
        if argv_mismatch {
            fs::write(
                lab.root.join("helpers.json"),
                r#"{"build":{"template":"devin-dangerous","argv":["/definitely/wrong"]}}"#,
            )
            .unwrap();
        } else {
            base.push("--require-technical-boundary".into());
            base.push("read-only-fs".into());
        }
        let (bin, count) = counting_remainder(&lab, "exit 0\n");
        let output = run_cli(
            base,
            &[
                "--remainder-live".into(),
                "devin".into(),
                "--remainder-bin".into(),
                bin.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(
            output.status.code(),
            Some(3),
            "argv_mismatch={argv_mismatch}: {}",
            String::from_utf8_lossy(&output.stdout)
        );
        assert!(!count.exists(), "argv_mismatch={argv_mismatch}");
    }
}

#[test]
fn cli_static_launch_directory_binding_is_checked_before_live_collection() {
    for fixed in [false, true] {
        for nonexistent in [true, false] {
            let lab = Lab::new();
            lab.inventory();
            let (mut base, _) = exact_cli_args(&lab, fixed);
            base = without_option(base, "--account-evidence");
            let cwd = if nonexistent {
                lab.root.join("missing-cwd")
            } else {
                let wrong = lab.root.join("wrong-cwd");
                fs::create_dir_all(&wrong).unwrap();
                wrong
            };
            base = replace_option(base, "--launch-cwd", cwd.to_string_lossy().into_owned());
            let (bin, count) = counting_remainder(&lab, "exit 0\n");
            let output = run_cli(
                base,
                &[
                    "--remainder-live".into(),
                    "devin".into(),
                    "--remainder-bin".into(),
                    bin.to_string_lossy().into_owned(),
                ],
            );
            assert_eq!(
                output.status.code(),
                Some(3),
                "fixed={fixed} nonexistent={nonexistent}: {} {}",
                String::from_utf8_lossy(&output.stdout),
                String::from_utf8_lossy(&output.stderr)
            );
            assert!(!count.exists(), "fixed={fixed} nonexistent={nonexistent}");
        }
    }
}

#[test]
fn cli_live_partial_without_verified_account_poisons_prior_capture() {
    for fixed in [false, true] {
        let lab = Lab::new();
        lab.inventory();
        let (base, _) = exact_cli_args(&lab, fixed);
        let captured = capture_file(&lab, "captured.json", "devin", "account:test");
        let body = r#"printf '%s\n' '{"schema_version":"v2","outcome":"partial","observations":[],"observation_metadata":[],"diagnostics":[{"category":"quota_collection_failure","origin":"producer","scope":"collection","provider":"devin","profile":"default","message":"partial collection failed"}]}'
"#;
        let (bin, count) = counting_remainder(&lab, body);
        let output = run_cli(
            base,
            &[
                "--remainder-file".into(),
                captured.to_string_lossy().into_owned(),
                "--remainder-live".into(),
                "devin".into(),
                "--remainder-bin".into(),
                bin.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(
            output.status.code(),
            Some(3),
            "fixed={fixed}: {}",
            String::from_utf8_lossy(&output.stdout)
        );
        assert_eq!(fs::read_to_string(count).unwrap().lines().count(), 1);
    }
}

#[test]
fn cli_legacy_unavailable_fallback_poisons_prior_capture() {
    for fixed in [false, true] {
        let lab = Lab::new();
        lab.inventory();
        let (base, _) = exact_cli_args(&lab, fixed);
        let captured = capture_file(&lab, "captured.json", "devin", "account:test");
        let body = r#"case " $* " in
*" json-v2 "*)
    echo 'unsupported format "json-v2"' >&2
    exit 2
    ;;
esac
printf '%s\n' '{"schema_version":"v1","provider":"devin","profile":"default","account":{"last_observed":"","binding":"unknown"},"source":{"kind":"test","name":"test"},"observed_at":"2020-01-01T00:00:00Z","freshness":"fresh","outcome":"unavailable","windows":[]}'
"#;
        let (bin, count) = counting_remainder(&lab, body);
        let output = run_cli(
            base,
            &[
                "--remainder-file".into(),
                captured.to_string_lossy().into_owned(),
                "--remainder-live".into(),
                "devin".into(),
                "--remainder-bin".into(),
                bin.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(
            output.status.code(),
            Some(3),
            "fixed={fixed}: {} {}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr)
        );
        assert!(count.exists(), "fixed={fixed}");
    }
}

#[test]
fn cli_fixed_without_applicable_grant_skips_missing_optional_capture() {
    let lab = Lab::new();
    lab.inventory();
    let (base, policy_path) = exact_cli_args(&lab, true);
    let mut policy: Value = serde_json::from_slice(&fs::read(&policy_path).unwrap()).unwrap();
    policy.as_object_mut().unwrap().remove("task_grants");
    fs::write(&policy_path, serde_json::to_vec_pretty(&policy).unwrap()).unwrap();
    let output = run_cli(
        base,
        &[
            "--remainder-file".into(),
            lab.root
                .join("nonexistent-capture.json")
                .to_string_lossy()
                .into_owned(),
        ],
    );
    assert_eq!(
        output.status.code(),
        Some(0),
        "{} {}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    );
}

#[test]
fn codex_symlinked_worktree_admin_directory_rejects_decorated_spellings() {
    for suffix in ["", "/", "/.", "///."] {
        let lab = Lab::new();
        lab.inventory();
        let main = lab.root.join("decorated-main");
        let linked = lab.root.join("decorated-linked");
        fs::create_dir_all(&main).unwrap();
        for args in [
            vec!["init", "--quiet"],
            vec![
                "-c",
                "user.name=Test",
                "-c",
                "user.email=test@example.invalid",
                "commit",
                "--quiet",
                "--allow-empty",
                "-m",
                "init",
            ],
        ] {
            let status = Command::new("git")
                .arg("-C")
                .arg(&main)
                .args(args)
                .status()
                .unwrap();
            assert!(status.success());
        }
        let status = Command::new("git")
            .arg("-C")
            .arg(&main)
            .args(["worktree", "add", "--quiet", "-b", "decorated-wt"])
            .arg(&linked)
            .status()
            .unwrap();
        assert!(status.success());
        let pointer = fs::read_to_string(linked.join(".git")).unwrap();
        let raw_gitdir = PathBuf::from(pointer.strip_prefix("gitdir:").unwrap().trim());
        let alias = lab.root.join("decorated-admin-alias");
        std::os::unix::fs::symlink(&raw_gitdir, &alias).unwrap();
        fs::write(
            linked.join(".git"),
            format!("gitdir: {}{suffix}\n", alias.display()),
        )
        .unwrap();
        write_read_only_layer_config(&linked);
        let home = write_codex_home(&lab, Some(&danger_home_trusting(&main)));
        inherited_codex(&lab, &home);
        let facts = inspect_at(&lab, "codex-inherited", &linked);
        assert_eq!(
            facts.permission_posture,
            PermissionPosture::Unknown,
            "suffix={suffix:?}: {}",
            facts.effective_permission
        );
        let output = select_inherited_boundary(&lab, &linked, &facts);
        assert_eq!(
            output.status.code(),
            Some(3),
            "suffix={suffix:?}: {} {}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr)
        );
        assert!(
            String::from_utf8_lossy(&output.stdout)
                .contains("technical-boundary-unknown:read-only-fs"),
            "suffix={suffix:?}: {}",
            String::from_utf8_lossy(&output.stdout)
        );
    }
}

#[test]
fn codex_symlinked_worktree_registration_metadata_never_inherits_trust() {
    for mutation in 0..3 {
        let lab = Lab::new();
        lab.inventory();
        let main = lab.root.join("real-main");
        let linked = lab.root.join("real-linked");
        fs::create_dir_all(&main).unwrap();
        for args in [
            vec!["init", "--quiet"],
            vec![
                "-c",
                "user.name=Test",
                "-c",
                "user.email=test@example.invalid",
                "commit",
                "--quiet",
                "--allow-empty",
                "-m",
                "init",
            ],
        ] {
            let status = Command::new("git")
                .arg("-C")
                .arg(&main)
                .args(args)
                .status()
                .unwrap();
            assert!(status.success());
        }
        let status = Command::new("git")
            .arg("-C")
            .arg(&main)
            .args(["worktree", "add", "--quiet", "-b", "wt"])
            .arg(&linked)
            .status()
            .unwrap();
        assert!(status.success());
        let pointer = fs::read_to_string(linked.join(".git")).unwrap();
        let raw_gitdir = pointer.strip_prefix("gitdir:").unwrap().trim();
        let gitdir = PathBuf::from(raw_gitdir);
        match mutation {
            0 => {
                let alias = lab.root.join("worktree-admin-alias");
                std::os::unix::fs::symlink(&gitdir, &alias).unwrap();
                fs::write(
                    linked.join(".git"),
                    format!("gitdir: {}\n", alias.display()),
                )
                .unwrap();
            }
            1 => {
                fs::rename(gitdir.join("gitdir"), gitdir.join("gitdir-real")).unwrap();
                std::os::unix::fs::symlink(gitdir.join("gitdir-real"), gitdir.join("gitdir"))
                    .unwrap();
            }
            _ => {
                fs::rename(gitdir.join("commondir"), gitdir.join("commondir-real")).unwrap();
                std::os::unix::fs::symlink(gitdir.join("commondir-real"), gitdir.join("commondir"))
                    .unwrap();
            }
        }
        write_layer_config(&linked);
        let home = write_codex_home(&lab, Some(&trusted_project_base(&main)));
        inherited_codex(&lab, &home);
        let facts = inspect_at(&lab, "codex-inherited", &linked);
        assert_eq!(
            facts.permission_posture,
            PermissionPosture::Unknown,
            "mutation={mutation}: {}",
            facts.effective_permission
        );
    }
}

fn write_recovery_input(lab: &Lab, permission_profile: &str) -> PathBuf {
    let path = lab.root.join("recovery-input.json");
    fs::write(
        &path,
        serde_json::to_string_pretty(&json!({
            "schema": "sum-route-recovery-input-v1",
            "role": "build",
            "task_id": "sum-399",
            "max_attempts": 2,
            "evaluated_at": "2026-12-03T02:00:00Z",
            "authority": {
                "permission_profiles": [permission_profile],
                "contexts": ["work"],
                "paid_authorization": "denied"
            },
            "attempts": [{
                "assignment_id": "assignment-1",
                "template": "previous-worker",
                "outcome": "definitive-pre-launch-failure",
                "evidence_source": "native-launch-error",
                "observed_at": "2026-12-03T01:59:00Z",
                "launch_receipt": {"started": false, "first_message_sent": false},
                "worktree_changes": "confirmed-none"
            }]
        }))
        .unwrap(),
    )
    .unwrap();
    path
}

fn exact_recovery_args(select_args: Vec<String>, input: &Path) -> Vec<String> {
    let mut args = vec![
        "recover".to_string(),
        "--input".into(),
        input.to_string_lossy().into_owned(),
    ];
    let mut iter = select_args.into_iter().skip(1);
    while let Some(arg) = iter.next() {
        if arg == "--task-id" {
            // Recovery input supplies the same task identity; this proves that the
            // recovery boundary wires it into exact grant matching.
            let _ = iter.next();
            continue;
        }
        args.push(arg);
    }
    args
}

fn run_exact_recovery(
    _lab: &Lab,
    mut args: Vec<String>,
    evidence: &[String],
) -> (i32, Value, String) {
    args.extend(evidence.iter().cloned());
    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args(args)
        .output()
        .unwrap();
    (
        output.status.code().unwrap(),
        serde_json::from_str(&String::from_utf8(output.stdout).unwrap()).unwrap_or(Value::Null),
        String::from_utf8(output.stderr).unwrap(),
    )
}

#[test]
fn recovery_reuses_exact_devin_task_grant_with_launch_bound_account_evidence() {
    for mode in ["automatic", "named-fixed", "explicit-pin"] {
        let lab = Lab::new();
        lab.inventory();
        let (mut select_args, _) = exact_cli_args(&lab, mode == "named-fixed");
        if mode == "explicit-pin" {
            select_args.push("--pin".into());
            select_args.push("devin-dangerous".into());
        }
        let input = write_recovery_input(&lab, "permission-mode=dangerous");
        let args = exact_recovery_args(select_args, &input);
        let (bin, count) = counting_remainder(&lab, &fresh_account_script("account:test"));
        let evidence = vec![
            "--remainder-live".into(),
            "devin".into(),
            "--remainder-bin".into(),
            bin.to_string_lossy().into_owned(),
        ];
        let (code, decision, stderr) = run_exact_recovery(&lab, args, &evidence);
        assert_eq!(code, 0, "{mode}: {stderr}; {decision}");
        assert_eq!(decision["action"], "select");
        assert_eq!(decision["selected_template"], "devin-dangerous");
        let launch_decision = &decision["launch_decision"];
        assert_eq!(launch_decision["task_id"], "sum-399");
        assert_eq!(launch_decision["operation"], "implement");
        let expected_source = match mode {
            "automatic" => "task-grant",
            "named-fixed" => "helpers-pin",
            "explicit-pin" => "user-pin",
            _ => unreachable!(),
        };
        assert_eq!(launch_decision["authorization"]["source"], expected_source);
        assert_eq!(
            launch_decision["authorization"]["task_scope"]["grant_id"], "g1",
            "{mode}: {decision}"
        );
        assert_eq!(
            launch_decision["authorization"]["permission_posture"],
            "requested"
        );
        let candidate = launch_decision["candidates"]
            .as_array()
            .unwrap()
            .iter()
            .find(|candidate| candidate["template"] == "devin-dangerous")
            .unwrap();
        assert_eq!(candidate["authorization"]["source"], expected_source);
        assert_eq!(
            candidate["authorization"]["task_scope"]["grant_id"], "g1",
            "{mode}: candidate grant scope missing: {decision}"
        );
        assert_eq!(candidate["eligibility"], "eligible");
        assert!(
            !decision.to_string().contains("operator-account"),
            "{mode}: redacted account context leaked into recovery output"
        );
        assert_eq!(
            fs::read_to_string(count).unwrap().lines().count(),
            1,
            "{mode}: live collection count"
        );
    }
}

#[test]
fn recovery_applies_exact_grant_scope_and_technical_boundaries() {
    for mutation in ["operation", "launch-cwd", "boundary"] {
        let lab = Lab::new();
        lab.inventory();
        let (select_args, _) = exact_cli_args(&lab, false);
        let input = write_recovery_input(&lab, "permission-mode=dangerous");
        let mut args = exact_recovery_args(select_args, &input);
        match mutation {
            "operation" => {
                let index = args.iter().position(|arg| arg == "--operation").unwrap();
                args.drain(index..=index + 1);
            }
            "launch-cwd" => {
                let other = lab.root.join("other-cwd");
                fs::create_dir_all(&other).unwrap();
                let index = args.iter().position(|arg| arg == "--launch-cwd").unwrap();
                args[index + 1] = other.to_string_lossy().into_owned();
            }
            "boundary" => {
                args.push("--require-technical-boundary".into());
                args.push("read-only-fs".into());
            }
            _ => unreachable!(),
        }
        let capture = capture_file(&lab, "recovery-remainder.json", "devin", "account:test");
        let evidence = vec![
            "--remainder-file".into(),
            capture.to_string_lossy().into_owned(),
        ];
        let (code, decision, stderr) = run_exact_recovery(&lab, args, &evidence);
        assert_eq!(code, 4, "{mutation}: {stderr}; {decision}");
        let reasons = decision["launch_decision"]["candidates"][0]["reasons"]
            .as_array()
            .unwrap()
            .iter()
            .filter_map(Value::as_str)
            .collect::<Vec<_>>();
        let expected = match mutation {
            "operation" => "operation-unknown",
            "launch-cwd" => "account-unverified",
            "boundary" => "technical-boundary-unsupported:read-only-fs",
            _ => unreachable!(),
        };
        assert!(
            reasons.contains(&expected),
            "{mutation}: missing {expected} in {reasons:?}; {decision}"
        );
    }
}

#[test]
fn recovery_reuses_observed_inherited_codex_permission_grant() {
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
    let select_args = codex_exact_cli_args(&lab, "codex-inherited", false, None);
    let input = write_recovery_input(&lab, "inherited");
    let mut args = exact_recovery_args(select_args, &input);
    args.push("--require-technical-boundary".into());
    args.push("read-only-fs".into());
    let (bin, count) = counting_remainder(&lab, &fresh_account_script("account:test"));
    let evidence = vec![
        "--remainder-live".into(),
        "codex".into(),
        "--remainder-bin".into(),
        bin.to_string_lossy().into_owned(),
    ];
    let (code, decision, stderr) = run_exact_recovery(&lab, args, &evidence);
    assert_eq!(code, 0, "{stderr}; {decision}");
    assert_eq!(fs::read_to_string(count).unwrap().lines().count(), 1);
    assert_eq!(decision["selected_template"], "codex-inherited");
    let authorization = &decision["launch_decision"]["authorization"];
    assert_eq!(authorization["source"], "task-grant");
    assert_eq!(authorization["permission_posture"], "observed");
    assert!(
        authorization["permission_config_digest"]
            .as_str()
            .is_some_and(|digest| digest.starts_with("sha256:")),
        "{decision}"
    );
    assert!(
        decision["launch_decision"]["launch"]["effective_permission"]
            .as_str()
            .unwrap()
            .contains("config:sandbox_mode=read-only"),
        "{decision}"
    );
}

fn mutate_exact_recovery_policy(policy_path: &Path, mutation: &str) {
    let mut policy: Value = serde_json::from_slice(&fs::read(policy_path).unwrap()).unwrap();
    let grant = &mut policy["task_grants"]["g1"];
    match mutation {
        "expired" => grant["expires_at"] = json!(1_u64),
        "missing-expiry" => {
            grant.as_object_mut().unwrap().remove("expires_at");
        }
        "template-identity" => grant["template"] = json!("grok-bypass"),
        "template-revision" => {
            grant["template_revision"] =
                json!("sha256:1111111111111111111111111111111111111111111111111111111111111111")
        }
        "launch-digest" => {
            grant["launch_digest"] =
                json!("sha256:1111111111111111111111111111111111111111111111111111111111111111")
        }
        "config-digest" => {
            grant["permission_config_digest"] =
                json!("sha256:1111111111111111111111111111111111111111111111111111111111111111")
        }
        "effective-permission" => grant["effective_permission"] = json!("bogus-permission"),
        "posture" => grant["permission_posture"] = json!("observed"),
        "executable" => grant["executable"] = json!("/bogus/executable"),
        "env-wrapper" => grant["env_wrapper"] = json!(null),
        _ => {}
    }
    fs::write(policy_path, serde_json::to_vec_pretty(&policy).unwrap()).unwrap();
}

fn write_input_named_pin(input: &Path, template: &str) {
    let mut value: Value = serde_json::from_slice(&fs::read(input).unwrap()).unwrap();
    value["pin"] = json!({"template": template, "authorized_fallbacks": []});
    fs::write(input, serde_json::to_vec_pretty(&value).unwrap()).unwrap();
}

fn pinned_recovery_negative_case(mode: &str, mutation: &str) -> (i32, Value, String) {
    let lab = Lab::new();
    lab.inventory();
    let fixed = mode == "helpers-fixed";
    let (mut select_args, policy_path) = exact_cli_args(&lab, fixed);
    mutate_exact_recovery_policy(&policy_path, mutation);
    if mode == "explicit-pin" {
        select_args.push("--pin".into());
        select_args.push("devin-dangerous".into());
    }
    match mutation {
        "operation-omitted" => {
            let index = select_args
                .iter()
                .position(|arg| arg == "--operation")
                .unwrap();
            select_args.drain(index..=index + 1);
        }
        "operation-exceeds" => {
            let index = select_args
                .iter()
                .position(|arg| arg == "--operation")
                .unwrap();
            select_args[index + 1] = "repair".into();
        }
        "launch-cwd" => {
            let other = lab.root.join("other-cwd");
            fs::create_dir_all(&other).unwrap();
            let index = select_args
                .iter()
                .position(|arg| arg == "--launch-cwd")
                .unwrap();
            select_args[index + 1] = other.to_string_lossy().into_owned();
        }
        _ => {}
    }
    let input = write_recovery_input(&lab, "permission-mode=dangerous");
    if mode == "input-pin" {
        write_input_named_pin(&input, "devin-dangerous");
    }
    let mut args = exact_recovery_args(select_args, &input);
    if mutation == "boundary" {
        args.push("--require-technical-boundary".into());
        args.push("read-only-fs".into());
    }
    let (bin, _) = counting_remainder(&lab, &fresh_account_script("account:test"));
    let evidence = vec![
        "--remainder-live".into(),
        "devin".into(),
        "--remainder-bin".into(),
        bin.to_string_lossy().into_owned(),
    ];
    run_exact_recovery(&lab, args, &evidence)
}

fn recovery_candidate_reasons(decision: &Value, template: &str) -> Vec<String> {
    decision["launch_decision"]["candidates"]
        .as_array()
        .unwrap()
        .iter()
        .find(|candidate| candidate["template"] == template)
        .unwrap()["reasons"]
        .as_array()
        .unwrap()
        .iter()
        .filter_map(Value::as_str)
        .map(str::to_string)
        .collect()
}

#[test]
fn recovery_named_pins_fail_closed_on_exact_grant_and_operation_scope() {
    let cases = [
        ("operation-omitted", "operation-unknown"),
        ("operation-exceeds", "operation-scope-exceeded"),
        ("launch-cwd", "account-unverified"),
        ("expired", "task-grant-expired"),
        ("missing-expiry", "task-grant-expiry-unknown"),
        ("template-identity", "task-grant-required"),
        ("template-revision", "task-template-revised"),
        ("launch-digest", "task-profile-revised"),
        ("config-digest", "task-permission-config-changed"),
        ("effective-permission", "task-effective-permission-changed"),
        ("posture", "task-permission-posture-changed"),
        ("executable", "task-executable-changed"),
        ("env-wrapper", "task-env-wrapper-changed"),
        ("boundary", "technical-boundary-unsupported:read-only-fs"),
    ];
    for mode in ["explicit-pin", "input-pin", "helpers-fixed"] {
        for (mutation, expected) in cases {
            let (code, decision, stderr) = pinned_recovery_negative_case(mode, mutation);
            assert_eq!(
                code, 4,
                "{mode}/{mutation}: expected blocked recovery: {stderr}; {decision}"
            );
            assert_ne!(
                decision["action"], "select",
                "{mode}/{mutation}: mismatched exact authority selected: {decision}"
            );
            let reasons = recovery_candidate_reasons(&decision, "devin-dangerous");
            assert!(
                reasons.iter().any(|reason| reason == expected),
                "{mode}/{mutation}: missing {expected} in {reasons:?}; {decision}"
            );
        }
    }
}

#[test]
fn recovery_named_pins_fail_closed_on_inherited_codex_config_digest() {
    for mode in ["explicit-pin", "input-pin", "helpers-fixed"] {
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
        let fixed = mode == "helpers-fixed";
        let mut select_args = codex_exact_cli_args(&lab, "codex-inherited", fixed, None);
        let policy_path = lab.root.join("routing.json");
        mutate_exact_recovery_policy(&policy_path, "config-digest");
        if mode == "explicit-pin" {
            select_args.push("--pin".into());
            select_args.push("codex-inherited".into());
        }
        let input = write_recovery_input(&lab, "inherited");
        if mode == "input-pin" {
            write_input_named_pin(&input, "codex-inherited");
        }
        let args = exact_recovery_args(select_args, &input);
        let (bin, _) = counting_remainder(&lab, &fresh_account_script("account:test"));
        let evidence = vec![
            "--remainder-live".into(),
            "codex".into(),
            "--remainder-bin".into(),
            bin.to_string_lossy().into_owned(),
        ];
        let (code, decision, stderr) = run_exact_recovery(&lab, args, &evidence);
        assert_eq!(code, 4, "{mode}: {stderr}; {decision}");
        assert_ne!(decision["action"], "select", "{mode}: {decision}");
        let reasons = recovery_candidate_reasons(&decision, "codex-inherited");
        assert!(
            reasons
                .iter()
                .any(|reason| reason == "task-permission-config-changed"),
            "{mode}: missing digest mismatch in {reasons:?}; {decision}"
        );
    }
}
