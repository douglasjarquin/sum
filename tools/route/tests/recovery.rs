//! Recovery policy transitions against frozen structured evidence.

use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::atomic::{AtomicUsize, Ordering};

use serde_json::{Value, json};
use sum_route::recovery::{self, AttemptOutcome, RecoveryAction, ReservationAction};

static NEXT: AtomicUsize = AtomicUsize::new(0);

fn input() -> Value {
    json!({
        "schema": "sum-route-recovery-input-v1",
        "role": "build",
        "max_attempts": 3,
        "evaluated_at": "2026-12-03T02:00:00Z",
        "authority": {
            "allowed_accounts": ["acct-primary"],
            "permission_profiles": ["permission-mode=dangerous"],
            "contexts": ["work"],
            "paid_authorization": "denied",
            "future_permission_contract": {"opaque": true}
        },
        "routes": [
            {
                "template": "first",
                "eligible": true,
                "constraints_match": true,
                "account_binding": "acct-primary",
                "permission_profile": "permission-mode=dangerous",
                "context": "work",
                "spend_route": "included-allowance",
                "pool_keys": ["pool-a"],
                "forward_compatible_route_field": "opaque"
            },
            {
                "template": "second",
                "eligible": true,
                "constraints_match": true,
                "account_binding": "acct-primary",
                "permission_profile": "permission-mode=dangerous",
                "context": "work",
                "spend_route": "included-allowance",
                "pool_keys": ["pool-b"]
            },
            {
                "template": "paid",
                "eligible": true,
                "constraints_match": true,
                "account_binding": "acct-primary",
                "permission_profile": "permission-mode=dangerous",
                "context": "work",
                "spend_route": "paid"
            }
        ],
        "attempts": [],
        "future_input_extension": {"do-not-interpret": "quota-exhausted"}
    })
}

fn typed_attempt(attempt: &mut Value, index: usize) {
    if attempt.get("assignment_id").is_none() {
        attempt["assignment_id"] = json!(format!("assignment-{}", index + 1));
    }
    if attempt.get("reservation_state").is_some() && attempt.get("reservation_id").is_none() {
        attempt["reservation_id"] = json!(format!("rsv-witness-{}", index + 1));
    }
    if attempt.get("evidence_source").is_none() {
        let outcome = attempt["outcome"].as_str().unwrap_or_default();
        attempt["evidence_source"] = json!(match outcome {
            "definitive-pre-launch-failure" => "native-launch-error",
            "confirmed-native-quota-refusal" => "native-provider-refusal",
            "auth-or-trust-problem" => "native-auth-or-trust",
            "unavailable-meter" => "missing",
            "settled-worker-failure" => "native-worker-failure",
            _ => "terminal-prose",
        });
    }
    if attempt.get("observed_at").is_none() {
        attempt["observed_at"] = json!("2026-12-03T01:59:00Z");
    }
    if attempt.get("worktree_changes").is_none() {
        attempt["worktree_changes"] =
            json!(if attempt["partial_work"].as_bool().unwrap_or(false) {
                "partial-work"
            } else {
                "confirmed-none"
            });
    }
    if attempt.get("launch_receipt").is_none() {
        let outcome = attempt["outcome"].as_str().unwrap_or_default();
        attempt["launch_receipt"] = if outcome == "definitive-pre-launch-failure" {
            json!({"started": false, "first_message_sent": false})
        } else {
            json!({"started": true, "first_message_sent": true})
        };
    }
    if attempt["outcome"] == "settled-worker-failure"
        && attempt["partial_work"].as_bool().unwrap_or(false)
        && attempt.get("checkpoint_ref").is_none()
        && attempt["checkpoint_saved"].as_bool().unwrap_or(false)
    {
        attempt["checkpoint_ref"] = json!("checkpoint-1");
    }
}

fn typed_input(value: &mut Value) {
    if let Some(attempts) = value["attempts"].as_array_mut() {
        for (index, attempt) in attempts.iter_mut().enumerate() {
            typed_attempt(attempt, index);
        }
    }
}

fn evaluate(value: &Value) -> recovery::RecoveryDecision {
    let mut value = value.clone();
    typed_input(&mut value);
    let input = recovery::parse_input(&serde_json::to_vec(&value).unwrap()).unwrap();
    recovery::evaluate(&input)
}

#[test]
fn definitive_prelaunch_failure_selects_next_route_and_allows_only_confirmed_unused_release() {
    let mut value = input();
    value["attempts"] = json!([{
        "template": "first",
        "outcome": "definitive-pre-launch-failure",
        "observed_at": "2026-12-03T01:59:00Z",
        "evidence": "native-exit-before-start",
        "reservation_id": "rsv-one",
        "reservation_state": "reserved",
        "unused_reservation_confirmed": true
    }]);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::Select);
    assert_eq!(decision.selected_template.as_deref(), Some("second"));
    assert_eq!(
        decision.reservation_action,
        ReservationAction::ReleaseAllowed
    );
    assert_eq!(decision.reservation_id.as_deref(), Some("rsv-one"));
    assert_eq!(decision.attempts_used, 1);
    assert!(decision.excluded_routes.iter().any(|route| {
        route.template == "first"
            && route
                .reasons
                .contains(&"route-rejected-in-attempt-chain".to_string())
    }));
    assert!(decision.permission_boundary.account_preserved);
    assert!(decision.permission_boundary.permission_profile_preserved);
    assert!(
        decision
            .permission_boundary
            .paid_route_within_standing_authorization
    );
}

#[test]
fn unconfirmed_prelaunch_reservation_and_ambiguous_launch_require_reconciliation() {
    for (confirmed, outcome, evidence) in [
        (false, "definitive-pre-launch-failure", "launch-api-error"),
        (true, "ambiguous-launch", "lost-launch-response"),
    ] {
        let mut value = input();
        value["attempts"] = json!([{
            "template": "first",
            "outcome": outcome,
            "evidence": evidence,
            "reservation_id": "rsv-one",
            "reservation_state": "uncertain",
            "unused_reservation_confirmed": confirmed
        }]);
        let decision = evaluate(&value);
        assert_eq!(decision.action, RecoveryAction::ReconcileRequired);
        assert_eq!(decision.selected_template, None);
        assert_eq!(
            decision.reservation_action,
            ReservationAction::ReconcileRequired
        );
    }
}

#[test]
fn unavailable_meter_and_auth_or_trust_never_trigger_replacement() {
    for (outcome, blocker) in [
        (
            "unavailable-meter",
            "meter-unavailable-not-quota-or-auth-evidence",
        ),
        (
            "auth-or-trust-problem",
            "authentication-or-trust-requires-operator",
        ),
    ] {
        let mut value = input();
        value["attempts"] = json!([{"template":"first", "outcome": outcome}]);
        let decision = evaluate(&value);
        assert_eq!(decision.action, RecoveryAction::Blocked);
        assert_eq!(decision.selected_template, None);
        assert!(decision.blockers.contains(&blocker.to_string()));
    }
}

#[test]
fn quota_refusal_uses_pool_cooldown_without_inventing_unknown_identity() {
    let mut value = input();
    value["attempts"] = json!([{
        "template": "first",
        "outcome": "confirmed-native-quota-refusal",
        "pool_keys": ["pool-a", "shared"],
        "reset_at": "2026-12-03T03:00:00Z",
        "writer_settled": true,
        "external_actions_rechecked": true,
        "reservation_state": "released"
    }]);
    value["routes"][1]["pool_keys"] = json!(["shared"]);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::Wait);
    assert_eq!(decision.wait_until.as_deref(), Some("2026-12-03T03:00:00Z"));
    assert!(
        decision
            .blockers
            .contains(&"eligible-routes-waiting-for-reset-or-backoff".into())
    );

    // External effects must be rechecked even when no file-changing partial work is recorded.
    value["attempts"][0]["external_actions_rechecked"] = json!(false);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::ReconcileRequired);
    assert!(decision.external_action_recheck_required);
    value["attempts"][0]["external_actions_rechecked"] = json!(true);

    // An unrelated pool remains selectable; no shared identity is fabricated.
    value["routes"][1]["pool_keys"] = json!(["pool-b"]);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::Select);
    assert_eq!(decision.selected_template.as_deref(), Some("second"));

    // A shared pool with no reset or retry evidence stays excluded for this chain.
    value["routes"][1]["pool_keys"] = json!(["shared"]);
    value["attempts"][0]["reset_at"] = Value::Null;
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::Blocked);
    assert!(decision.excluded_routes.iter().any(|route| {
        route.template == "second"
            && route
                .reasons
                .contains(&"shared-pool-exhausted-no-reset".to_string())
    }));
}

#[test]
fn retry_budget_is_finite_and_prevents_cycling() {
    let mut value = input();
    value["max_attempts"] = json!(2);
    value["attempts"] = json!([
        {"template":"first", "outcome":"definitive-pre-launch-failure", "unused_reservation_confirmed": true},
        {"template":"second", "outcome":"definitive-pre-launch-failure", "unused_reservation_confirmed": true}
    ]);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::Blocked);
    assert!(
        decision
            .blockers
            .contains(&"retry-budget-exhausted".to_string())
    );
}

#[test]
fn partial_work_requires_checkpoint_settled_writer_and_external_recheck_before_handoff() {
    let attempt = |checkpoint: bool, writer: bool, external: bool| {
        json!([{
            "template": "first",
            "outcome": "settled-worker-failure",
            "partial_work": true,
            "writer_settled": writer,
            "checkpoint_saved": checkpoint,
            "external_actions_rechecked": external,
            "candidate_head": "0123456789abcdef",
            "reservation_state": "released"
        }])
    };

    let mut value = input();
    value["attempts"] = attempt(false, true, true);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::ReconcileRequired);
    assert!(decision.checkpoint_required);

    value["attempts"] = attempt(true, false, true);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::ReconcileRequired);
    assert!(decision.writer_reconciliation_required);

    value["attempts"] = attempt(true, true, false);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::ReconcileRequired);
    assert!(decision.external_action_recheck_required);

    value["attempts"] = attempt(true, true, true);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::Select);
    assert_eq!(decision.selected_template.as_deref(), Some("second"));
    assert_eq!(
        decision.preserved_candidate_head.as_deref(),
        Some("0123456789abcdef")
    );
    assert_eq!(
        decision.replacement_reason.as_deref(),
        Some("settled-worker-failure")
    );
}

#[test]
fn pins_and_authority_boundaries_do_not_expand_on_quota() {
    let mut value = input();
    value["pin"] = json!({"template":"first", "authorized_fallbacks": []});
    value["attempts"] = json!([{
        "template":"first",
        "outcome":"confirmed-native-quota-refusal",
        "writer_settled": true,
        "external_actions_rechecked": true,
        "reservation_state":"released"
    }]);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::Blocked);
    assert!(
        decision
            .blockers
            .contains(&"pin-has-no-explicit-authorized-fallback".to_string())
    );

    value["pin"]["authorized_fallbacks"] = json!(["second"]);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::Select);
    assert_eq!(decision.selected_template.as_deref(), Some("second"));
    assert!(decision.permission_boundary.pin_preserved);

    value["authority"]["allowed_accounts"] = json!(["acct-primary", "acct-other"]);
    value["routes"][1]["account_binding"] = json!("acct-other");
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::Select);
    assert_eq!(
        decision.selected_account_binding.as_deref(),
        Some("acct-other")
    );
    assert!(decision.permission_boundary.account_preserved);

    value["authority"]["allowed_accounts"] = json!(["acct-primary"]);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::Blocked);
    assert!(decision.excluded_routes.iter().any(|route| {
        route.template == "second"
            && route
                .reasons
                .contains(&"account-binding-changed".to_string())
    }));

    // Paid replacement is denied without standing paid authorization even when
    // it is otherwise the only remaining candidate.
    value["routes"][1]["account_binding"] = json!("acct-primary");
    value["routes"][1]["spend_route"] = json!("paid");
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::Blocked);
    assert!(decision.excluded_routes.iter().any(|route| {
        route.template == "second"
            && route
                .reasons
                .contains(&"paid-route-not-within-standing-authorization".to_string())
    }));
}

#[test]
fn unpinned_build_repair_and_review_roles_use_same_bounded_alternative_rule() {
    for role in ["build", "repair", "review"] {
        let mut value = input();
        value["role"] = json!(role);
        value["attempts"] = json!([{
            "template":"first",
            "outcome":"definitive-pre-launch-failure",
            "unused_reservation_confirmed": true
        }]);
        let decision = evaluate(&value);
        assert_eq!(decision.action, RecoveryAction::Select, "{role}");
        assert_eq!(decision.role, role);
        assert_eq!(decision.selected_template.as_deref(), Some("second"));
    }
}

#[test]
fn elapsed_time_never_settles_an_ambiguous_or_uncertain_attempt() {
    let mut value = input();
    value["attempts"] = json!([{
        "template":"first",
        "outcome":"ambiguous-launch",
        "observed_at":"2025-01-01T00:00:00Z",
        "reservation_state":"uncertain",
        "extension_note":"very old but still unresolved"
    }]);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::ReconcileRequired);
    assert!(decision.writer_reconciliation_required);
}

#[test]
fn fractional_future_backoff_is_honored() {
    let mut value = input();
    value["attempts"] = json!([{
        "template":"first",
        "outcome":"confirmed-native-quota-refusal",
        "pool_keys":["pool-b"],
        "retry_at":"2026-12-03T02:00:00.500Z",
        "writer_settled": true,
        "external_actions_rechecked": true,
        "reservation_state":"released"
    }]);
    // The failed first route is permanently excluded in this chain, while the
    // untried second route shares the metered pool and waits subsecond backoff.
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::Wait);
    assert_eq!(
        decision.wait_until.as_deref(),
        Some("2026-12-03T02:00:00.500Z")
    );
}

#[test]
fn missing_route_eligibility_attestation_is_invalid_and_multiple_waits_use_latest_unblock_time() {
    let mut value = input();
    value["routes"][0]
        .as_object_mut()
        .unwrap()
        .remove("eligible");
    let bytes = serde_json::to_vec(&value).unwrap();
    assert!(recovery::parse_input(&bytes).is_err());

    let mut value = input();
    value["attempts"] = json!([{
        "template":"first",
        "outcome":"confirmed-native-quota-refusal",
        "pool_keys":["pool-b"],
        "reset_at":"2026-12-03T02:30:00Z",
        "retry_at":"2026-12-03T02:15:00Z",
        "writer_settled": true,
        "external_actions_rechecked": true,
        "reservation_state":"released"
    }]);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::Wait);
    assert_eq!(decision.wait_until.as_deref(), Some("2026-12-03T02:30:00Z"));
}

fn lab_file(contents: &str) -> PathBuf {
    let path = PathBuf::from(env!("CARGO_TARGET_TMPDIR")).join(format!(
        "recovery-{}-{}.json",
        std::process::id(),
        NEXT.fetch_add(1, Ordering::SeqCst)
    ));
    fs::write(&path, contents).unwrap();
    path
}

fn run_recover(args: &[String]) -> (i32, String, String) {
    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args(args)
        .output()
        .unwrap();
    (
        output.status.code().unwrap(),
        String::from_utf8(output.stdout).unwrap(),
        String::from_utf8(output.stderr).unwrap(),
    )
}

#[test]
fn cli_prints_structured_json_and_precise_exit_codes() {
    let mut value = input();
    value["attempts"] = json!([{
        "template":"first",
        "outcome":"definitive-pre-launch-failure",
        "unused_reservation_confirmed": true
    }]);
    let mut typed = value.clone();
    typed_input(&mut typed);
    let path = lab_file(&serde_json::to_string_pretty(&typed).unwrap());
    let (code, stdout, stderr) = run_recover(&[
        "recover".into(),
        "--input".into(),
        path.to_string_lossy().into_owned(),
    ]);
    assert_eq!(code, 2);
    assert!(stderr.contains("inspected selector authority"));
    assert!(stdout.trim().is_empty());

    value["attempts"] = json!([{"template":"first", "outcome":"ambiguous-launch"}]);
    let mut typed = value.clone();
    typed_input(&mut typed);
    let path = lab_file(&serde_json::to_string(&typed).unwrap());
    let (code, _, _) = run_recover(&[
        "recover".into(),
        "--input".into(),
        path.to_string_lossy().into_owned(),
    ]);
    assert_eq!(code, 2);

    let bad = lab_file("{}");
    let (code, _, stderr) = run_recover(&[
        "recover".into(),
        "--input".into(),
        bad.to_string_lossy().into_owned(),
    ]);
    assert_eq!(code, 2);
    assert!(stderr.contains("sum-route:"));
}

#[test]
fn outcome_names_are_typed_kebab_case() {
    let encoded = serde_json::to_value(AttemptOutcome::ConfirmedNativeQuotaRefusal).unwrap();
    assert_eq!(encoded, "confirmed-native-quota-refusal");
}

fn git_init(path: &Path) {
    fs::create_dir_all(path).unwrap();
    let status = Command::new("git")
        .args(["init", "-q"])
        .arg(path)
        .env("GIT_CONFIG_NOSYSTEM", "1")
        .env("GIT_CONFIG_GLOBAL", "/dev/null")
        .status()
        .unwrap();
    assert!(status.success());
}

fn admission_args(dir: &Path, subcommand: &str) -> Vec<String> {
    vec![
        subcommand.into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
    ]
}

#[test]
#[ignore = "being converted to the inspected recovery CLI path"]
fn recovery_release_decision_composes_with_explicit_admission_release_and_single_writer() {
    let root = PathBuf::from(env!("CARGO_TARGET_TMPDIR")).join(format!(
        "recovery-admission-{}-{}",
        std::process::id(),
        NEXT.fetch_add(1, Ordering::SeqCst)
    ));
    let coordination = root.join("coordination");
    fs::create_dir_all(&coordination).unwrap();
    fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
    let checkout = root.join("checkout");
    git_init(&checkout);

    let mut reserve = admission_args(&coordination, "reserve");
    reserve.extend([
        "--task-id".into(),
        "task".into(),
        "--assignment-id".into(),
        "attempt-1".into(),
        "--role".into(),
        "build".into(),
        "--template".into(),
        "first".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
        "--checkout".into(),
        checkout.to_string_lossy().into_owned(),
    ]);
    let (code, stdout, stderr) = run_recover(&reserve);
    assert_eq!(code, 0, "{stderr}");
    let reservation: Value = serde_json::from_str(&stdout).unwrap();
    let reservation_id = reservation["reservation_id"].as_str().unwrap();

    let mut value = input();
    value["attempts"] = json!([{
        "template":"first",
        "outcome":"definitive-pre-launch-failure",
        "reservation_id": reservation_id,
        "reservation_state":"reserved",
        "unused_reservation_confirmed": true
    }]);
    let mut typed = value.clone();
    typed_input(&mut typed);
    let input_path = lab_file(&serde_json::to_string(&typed).unwrap());
    let (code, stdout, stderr) = run_recover(&[
        "recover".into(),
        "--input".into(),
        input_path.to_string_lossy().into_owned(),
    ]);
    assert_eq!(code, 0, "{stderr}");
    let decision: Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(decision["reservation_action"], "release-allowed");

    // Before the explicit admission release, the original still owns the checkout.
    let mut duplicate = admission_args(&coordination, "reserve");
    duplicate.extend([
        "--task-id".into(),
        "task".into(),
        "--assignment-id".into(),
        "attempt-2".into(),
        "--role".into(),
        "build".into(),
        "--template".into(),
        "second".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
        "--checkout".into(),
        checkout.to_string_lossy().into_owned(),
    ]);
    let (code, _, stderr) = run_recover(&duplicate);
    assert_eq!(code, 2);
    assert!(stderr.contains("checkout-writer-active"));

    let mut release = admission_args(&coordination, "release");
    release.extend([
        "--reservation-id".into(),
        reservation_id.into(),
        "--expect-state".into(),
        "reserved".into(),
    ]);
    let (code, _, stderr) = run_recover(&release);
    assert_eq!(code, 0, "{stderr}");

    let (code, stdout, stderr) = run_recover(&duplicate);
    assert_eq!(code, 0, "{stderr}");
    let replacement: Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(replacement["template"], "second");
}

struct SelectorLab {
    root: PathBuf,
}

impl SelectorLab {
    fn new() -> Self {
        let root = PathBuf::from(env!("CARGO_TARGET_TMPDIR")).join(format!(
            "recovery-selector-{}-{}",
            std::process::id(),
            NEXT.fetch_add(1, Ordering::SeqCst)
        ));
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(root.join("templates")).unwrap();
        fs::create_dir_all(root.join("bin")).unwrap();
        let root = fs::canonicalize(root).unwrap();
        let devin = root.join("bin/devin");
        fs::write(&devin, "#!/bin/sh\nexit 0\n").unwrap();
        fs::set_permissions(&devin, fs::Permissions::from_mode(0o755)).unwrap();
        let lab = Self { root };
        for name in ["first", "second"] {
            lab.write_template(name, "Task body.\n");
        }
        lab
    }

    fn devin(&self) -> String {
        self.root.join("bin/devin").to_string_lossy().into_owned()
    }

    fn write_template(&self, name: &str, body: &str) {
        fs::write(
            self.root.join("templates").join(format!("{name}.md")),
            format!(
                "---\ncommand: '{}' '--permission-mode' 'dangerous'\nsubmit: enter\n---\n{body}",
                self.devin()
            ),
        )
        .unwrap();
    }

    fn launch_digest(&self, name: &str) -> String {
        let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
            .args([
                "inspect",
                "--templates-dir",
                self.root.join("templates").to_str().unwrap(),
                "--",
                name,
            ])
            .output()
            .unwrap();
        assert!(output.status.success());
        serde_json::from_str::<Value>(&String::from_utf8(output.stdout).unwrap()).unwrap()
            ["launch_digest"]
            .as_str()
            .unwrap()
            .to_string()
    }

    fn write_policy(&self) -> PathBuf {
        let path = self.root.join("policy.json");
        if path.exists() {
            return path;
        }
        let first = self.launch_digest("first");
        let second = self.launch_digest("second");
        let devin = self.devin();
        fs::write(
            &path,
            format!(
                r#"{{"version":1,"templates":{{"first":{{"quality":1,"approved":{{"executable":"{devin}","permission":"permission-mode=dangerous","launch_digest":"{first}"}}}},"second":{{"quality":1,"approved":{{"executable":"{devin}","permission":"permission-mode=dangerous","launch_digest":"{second}"}}}}}},"roles":{{"build":{{"preference":["first","second"]}}}}}}"#
            ),
        )
        .unwrap();
        path
    }

    fn recovery_input(&self, attempts: Value) -> PathBuf {
        let path = self.root.join(format!(
            "input-{}.json",
            NEXT.fetch_add(1, Ordering::SeqCst)
        ));
        fs::write(
            &path,
            serde_json::to_string(&json!({
                "schema":"sum-route-recovery-input-v1",
                "role":"build",
                "max_attempts":3,
                "evaluated_at":"2026-12-03T02:00:00Z",
                "attempts":attempts
            }))
            .unwrap(),
        )
        .unwrap();
        path
    }

    fn recover(&self, input: &Path) -> (i32, Value, String) {
        let policy = self.write_policy();
        let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
            .args([
                "recover",
                "--input",
                input.to_str().unwrap(),
                "--role",
                "build",
                "--policy",
                policy.to_str().unwrap(),
                "--templates-dir",
                self.root.join("templates").to_str().unwrap(),
            ])
            .output()
            .unwrap();
        (
            output.status.code().unwrap(),
            serde_json::from_str(&String::from_utf8(output.stdout).unwrap()).unwrap_or(Value::Null),
            String::from_utf8(output.stderr).unwrap(),
        )
    }
}

fn prelaunch_attempt() -> Value {
    json!({
        "assignment_id":"assignment-1",
        "template":"first",
        "outcome":"definitive-pre-launch-failure",
        "evidence_source":"native-launch-error",
        "observed_at":"2026-12-03T01:59:00Z",
        "launch_receipt":{"started":false,"first_message_sent":false},
        "worktree_changes":"confirmed-none"
    })
}

#[test]
fn recover_uses_real_inspected_selector_and_reselects_after_failure() {
    let lab = SelectorLab::new();
    let input = lab.recovery_input(json!([prelaunch_attempt()]));
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 0, "{stderr}");
    assert_eq!(decision["action"], "select");
    assert_eq!(decision["selected_template"], "second");
    assert_eq!(decision["launch_decision"]["outcome"], "selected");
    assert_eq!(decision["launch_decision"]["template"], "second");
    assert!(
        decision["launch_decision"]["policy_revision"]
            .as_str()
            .is_some_and(|revision| revision.starts_with("sha256:"))
    );
    assert!(
        decision["launch_decision"]["launch"]["launch_digest"]
            .as_str()
            .is_some_and(|digest| !digest.is_empty())
    );
    let first = decision["launch_decision"]["candidates"]
        .as_array()
        .unwrap()
        .iter()
        .find(|candidate| candidate["template"] == "first")
        .unwrap();
    assert!(
        first["reasons"]
            .as_array()
            .unwrap()
            .contains(&json!("route-rejected-in-attempt-chain"))
    );
}

#[test]
fn recover_fail_closed_when_replacement_template_or_authorization_changed() {
    let lab = SelectorLab::new();
    let input = lab.recovery_input(json!([prelaunch_attempt()]));
    let _approved_policy = lab.write_policy();
    lab.write_template("second", "Changed operative body.\n");
    let (code, decision, _) = lab.recover(&input);
    assert_eq!(code, 4);
    assert_eq!(decision["action"], "blocked");
    let second = decision["launch_decision"]["candidates"]
        .as_array()
        .unwrap()
        .iter()
        .find(|candidate| candidate["template"] == "second")
        .unwrap();
    assert!(
        second["reasons"]
            .as_array()
            .unwrap()
            .contains(&json!("launch-changed"))
    );
}

#[test]
fn repeated_assignment_observations_fold_into_one_retry_budget_entry() {
    let lab = SelectorLab::new();
    let input = lab.recovery_input(json!([prelaunch_attempt(), prelaunch_attempt()]));
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 0, "{stderr}");
    assert_eq!(decision["attempts_used"], 1);
    assert_eq!(decision["selected_template"], "second");
}

#[test]
fn dispatchable_quota_label_contradicted_by_native_receipt_requires_reconciliation() {
    let lab = SelectorLab::new();
    let input = lab.recovery_input(json!([{
        "assignment_id":"assignment-1",
        "template":"first",
        "outcome":"confirmed-native-quota-refusal",
        "evidence_source":"native-provider-refusal",
        "observed_at":"2026-12-03T01:59:00Z",
        "launch_receipt":{"started":true,"first_message_sent":false},
        "worktree_changes":"confirmed-none",
        "writer_settled":true,
        "external_actions_rechecked":true
    }]));
    let (code, decision, _) = lab.recover(&input);
    assert_eq!(code, 5);
    assert_eq!(decision["action"], "reconcile-required");
    assert!(
        decision["blockers"]
            .as_array()
            .unwrap()
            .contains(&json!("dispatch-delivery-not-proven-for-quota-outcome"))
    );
}

#[test]
fn recovery_input_requires_attempts_rejects_fifo_and_oversize() {
    let lab = SelectorLab::new();
    let missing = lab.root.join("missing-attempts.json");
    fs::write(
        &missing,
        r#"{"schema":"sum-route-recovery-input-v1","role":"build","max_attempts":1,"evaluated_at":"2026-12-03T02:00:00Z"}"#,
    )
    .unwrap();
    let (code, _, stderr) = lab.recover(&missing);
    assert_eq!(code, 2);
    assert!(stderr.contains("sum-route:"));

    let fifo = lab.root.join("input.fifo");
    Command::new("mkfifo").arg(&fifo).status().unwrap();
    let (code, _, stderr) = lab.recover(&fifo);
    assert_eq!(code, 2);
    assert!(stderr.contains("regular file"), "{stderr}");

    let oversized = lab.root.join("oversized.json");
    fs::write(&oversized, vec![b'x'; 1024 * 1024 + 1]).unwrap();
    let (code, _, stderr) = lab.recover(&oversized);
    assert_eq!(code, 2);
    assert!(stderr.contains("exceeds 1 MiB"), "{stderr}");
}

fn recover_with_extra(lab: &SelectorLab, input: &Path, extra: &[&str]) -> (i32, Value, String) {
    let policy = lab.write_policy();
    let mut args = vec![
        "recover".to_string(),
        "--input".into(),
        input.to_string_lossy().into_owned(),
        "--role".into(),
        "build".into(),
        "--policy".into(),
        policy.to_string_lossy().into_owned(),
        "--templates-dir".into(),
        lab.root.join("templates").to_string_lossy().into_owned(),
    ];
    args.extend(extra.iter().map(|arg| (*arg).to_string()));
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
fn public_recovery_rejects_post_launch_classification_counterexamples() {
    let lab = SelectorLab::new();
    for attempt in [
        json!({"assignment_id":"a1","template":"first","outcome":"settled-worker-failure","evidence_source":"missing","observed_at":"2026-12-03T01:59:00Z","launch_receipt":{"started":false,"first_message_sent":false},"worktree_changes":"confirmed-none","writer_settled":true,"external_actions_rechecked":true}),
        json!({"assignment_id":"a1","template":"first","outcome":"confirmed-native-quota-refusal","evidence_source":"native-provider-refusal","observed_at":"2026-12-03T01:59:00Z","launch_receipt":{"started":false,"first_message_sent":true},"worktree_changes":"confirmed-none","writer_settled":true,"external_actions_rechecked":true}),
        json!({"assignment_id":"a1","template":"first","outcome":"confirmed-native-quota-refusal","evidence_source":"native-provider-refusal","observed_at":"2026-12-03T01:59:00Z","worktree_changes":"confirmed-none","writer_settled":true,"external_actions_rechecked":true}),
    ] {
        let input = lab.recovery_input(json!([attempt]));
        let (code, decision, _) = lab.recover(&input);
        assert_eq!(code, 5, "{decision}");
        assert_eq!(decision["action"], "reconcile-required");
    }
}

#[test]
fn public_recovery_fails_closed_on_history_and_checkpoint_counterexamples() {
    let lab = SelectorLab::new();
    let valid = prelaunch_attempt();
    let mut downgrade = valid.clone();
    downgrade["outcome"] = json!("ambiguous-launch");
    downgrade["evidence_source"] = json!("native-launch-error");
    downgrade["reservation_id"] = json!("rsv-a");
    downgrade["reservation_state"] = json!("active");
    let mut claimed = valid.clone();
    claimed["reservation_id"] = json!("rsv-a");
    claimed["reservation_state"] = json!("released");
    for attempts in [
        json!([downgrade, claimed]),
        json!([valid, {
            "assignment_id":"assignment-1","template":"third","outcome":"definitive-pre-launch-failure","evidence_source":"native-launch-error","observed_at":"2026-12-03T01:59:30Z","launch_receipt":{"started":false,"first_message_sent":false},"worktree_changes":"confirmed-none"
        }]),
    ] {
        let input = lab.recovery_input(attempts);
        let (code, _, _) = lab.recover(&input);
        assert_eq!(code, 2);
    }

    let mut partial = valid.clone();
    partial["outcome"] = json!("settled-worker-failure");
    partial["evidence_source"] = json!("native-worker-failure");
    partial["launch_receipt"] = json!({"started":true,"first_message_sent":true});
    partial["worktree_changes"] = json!("partial-work");
    partial["writer_settled"] = json!(true);
    partial["external_actions_rechecked"] = json!(true);
    partial["candidate_head"] = json!("0123456789abcdef");
    partial["checkpoint_ref"] = json!("   ");
    let input = lab.recovery_input(json!([partial]));
    let (code, decision, _) = lab.recover(&input);
    assert_eq!(code, 5);
    assert_eq!(decision["action"], "reconcile-required");
}

#[test]
fn public_recovery_requires_matching_role_and_never_retries_rejected_fixed_named_pin() {
    let lab = SelectorLab::new();
    let input = lab.recovery_input(json!([prelaunch_attempt()]));
    let policy = lab.write_policy();
    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args([
            "recover",
            "--input",
            input.to_str().unwrap(),
            "--role",
            "review",
            "--policy",
            policy.to_str().unwrap(),
            "--templates-dir",
            lab.root.join("templates").to_str().unwrap(),
        ])
        .output()
        .unwrap();
    assert_eq!(output.status.code(), Some(2));

    let helpers = lab.root.join("helpers.json");
    fs::write(&helpers, r#"{"build":{"template":"first"}}"#).unwrap();
    let (code, decision, stderr) =
        recover_with_extra(&lab, &input, &["--helpers", helpers.to_str().unwrap()]);
    assert_eq!(code, 4, "{stderr}");
    assert_eq!(decision["action"], "blocked");
    assert_eq!(decision["permission_boundary"]["pin_preserved"], true);
    assert_ne!(decision["selected_template"], "first");
}

#[test]
fn public_recovery_respects_json_pin_and_runs_explicit_fallback_through_policy() {
    let lab = SelectorLab::new();
    let mut input_value: Value = serde_json::from_str(
        &fs::read_to_string(lab.recovery_input(json!([prelaunch_attempt()]))).unwrap(),
    )
    .unwrap();
    input_value["pin"] = json!({"template":"second"});
    let pinned = lab.root.join("pinned-input.json");
    fs::write(&pinned, serde_json::to_string(&input_value).unwrap()).unwrap();
    let (code, decision, stderr) = lab.recover(&pinned);
    assert_eq!(code, 0, "{stderr}");
    assert_eq!(decision["selected_template"], "second");
    assert_eq!(decision["permission_boundary"]["pin_preserved"], true);

    input_value["pin"] = json!({"template":"first","authorized_fallbacks":["second"]});
    let fallback = lab.root.join("fallback-input.json");
    fs::write(&fallback, serde_json::to_string(&input_value).unwrap()).unwrap();
    let _policy = lab.write_policy();
    lab.write_template("second", "Changed body.\n");
    let (code, decision, _) = lab.recover(&fallback);
    assert_eq!(code, 4);
    assert_eq!(decision["action"], "blocked");
    assert!(
        decision["launch_decision"]["candidates"]
            .as_array()
            .unwrap()
            .iter()
            .any(|candidate| candidate["template"] == "second"
                && candidate["reasons"]
                    .as_array()
                    .unwrap()
                    .contains(&json!("launch-changed")))
    );
}
