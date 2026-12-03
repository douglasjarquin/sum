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
            "account_bindings": ["acct-primary"],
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

fn evaluate(value: &Value) -> recovery::RecoveryDecision {
    let input = recovery::parse_input(&serde_json::to_vec(value).unwrap()).unwrap();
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
    assert_eq!(decision.action, RecoveryAction::Blocked);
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
                .contains(&"shared-pool-quota-refusal-without-reset".to_string())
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
    assert_eq!(decision.action, RecoveryAction::Blocked);
    assert!(decision.checkpoint_required);

    value["attempts"] = attempt(true, false, true);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::ReconcileRequired);
    assert!(decision.writer_reconciliation_required);

    value["attempts"] = attempt(true, true, false);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::Blocked);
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
    value["pin"] = json!({"template":"first", "fallback_templates": []});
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

    value["pin"]["fallback_templates"] = json!(["second"]);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::Select);
    assert_eq!(decision.selected_template.as_deref(), Some("second"));
    assert!(decision.permission_boundary.pin_preserved);

    value["authority"]["account_bindings"] = json!(["acct-primary", "acct-other"]);
    value["routes"][1]["account_binding"] = json!("acct-other");
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::Select);
    assert_eq!(
        decision.selected_account_binding.as_deref(),
        Some("acct-other")
    );
    assert!(decision.permission_boundary.account_preserved);

    value["authority"]["account_bindings"] = json!(["acct-primary"]);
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
    let path = lab_file(&serde_json::to_string_pretty(&value).unwrap());
    let (code, stdout, stderr) = run_recover(&[
        "recover".into(),
        "--input".into(),
        path.to_string_lossy().into_owned(),
    ]);
    assert_eq!(code, 0, "{stderr}");
    let output: Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(output["schema"], "sum-route-recovery-decision-v1");
    assert_eq!(output["action"], "select");
    assert_eq!(output["selected_template"], "second");

    value["attempts"] = json!([{"template":"first", "outcome":"ambiguous-launch"}]);
    let path = lab_file(&serde_json::to_string(&value).unwrap());
    let (code, _, _) = run_recover(&[
        "recover".into(),
        "--input".into(),
        path.to_string_lossy().into_owned(),
    ]);
    assert_eq!(code, 5);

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
    let input_path = lab_file(&serde_json::to_string(&value).unwrap());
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
    release.extend(["--reservation-id".into(), reservation_id.into()]);
    let (code, _, stderr) = run_recover(&release);
    assert_eq!(code, 0, "{stderr}");

    let (code, stdout, stderr) = run_recover(&duplicate);
    assert_eq!(code, 0, "{stderr}");
    let replacement: Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(replacement["template"], "second");
}
