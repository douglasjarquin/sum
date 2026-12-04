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
        value["attempts"] = json!([{
            "template":"first",
            "outcome": outcome,
            "writer_settled": true,
            "external_actions_rechecked": true
        }]);
        let decision = evaluate(&value);
        assert_eq!(decision.action, RecoveryAction::Blocked);
        assert_eq!(decision.selected_template, None);
        assert!(decision.blockers.contains(&blocker.to_string()));
    }
}

#[test]
fn cli_confirmed_nonstart_auth_and_meter_block_while_unknown_receipts_reconcile() {
    let lab = SelectorLab::new();
    for (outcome, source, blocker) in [
        (
            "auth-or-trust-problem",
            "native-auth-or-trust",
            "authentication-or-trust-requires-operator",
        ),
        (
            "unavailable-meter",
            "missing",
            "meter-unavailable-not-quota-or-auth-evidence",
        ),
    ] {
        let mut attempt = prelaunch_attempt();
        attempt["outcome"] = json!(outcome);
        attempt["evidence_source"] = json!(source);
        attempt["writer_settled"] = json!(true);
        attempt["external_actions_rechecked"] = json!(true);
        let input = lab.recovery_input(json!([attempt]));
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 4, "{stderr}; {decision}");
        assert_eq!(decision["action"], "blocked");
        assert!(
            decision["blockers"]
                .as_array()
                .unwrap()
                .contains(&json!(blocker)),
            "{decision}"
        );
        assert_eq!(decision["writer_reconciliation_required"], false);

        for receipt in [
            json!({"started":"unknown","first_message_sent":"unknown"}),
            json!({"started":true,"first_message_sent":false}),
        ] {
            let mut attempt = prelaunch_attempt();
            attempt["outcome"] = json!(outcome);
            attempt["evidence_source"] = json!(source);
            attempt["launch_receipt"] = receipt;
            attempt["writer_settled"] = json!(true);
            attempt["external_actions_rechecked"] = json!(true);
            let input = lab.recovery_input(json!([attempt]));
            let (code, decision, stderr) = lab.recover(&input);
            assert_eq!(code, 5, "{stderr}; {decision}");
            assert_eq!(decision["writer_reconciliation_required"], true);
            assert_eq!(
                decision["reconciliation_assignment_ids"],
                json!(["assignment-1"])
            );
        }

        let mut attempt = prelaunch_attempt();
        attempt["outcome"] = json!(outcome);
        attempt["evidence_source"] = json!(source);
        attempt.as_object_mut().unwrap().remove("launch_receipt");
        attempt["writer_settled"] = json!(true);
        attempt["external_actions_rechecked"] = json!(true);
        let input = lab.recovery_input(json!([attempt]));
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 5, "missing receipt: {stderr}; {decision}");
        assert_eq!(decision["writer_reconciliation_required"], true);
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
        Some("2026-12-03T02:00:00.5Z")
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
fn recovery_release_decision_composes_with_explicit_admission_release_and_single_writer() {
    let lab = SelectorLab::new();
    let root = lab.root.join("admission-composition");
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
        "assignment-1".into(),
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

    let mut attempt = prelaunch_attempt();
    attempt["reservation_id"] = json!(reservation_id);
    attempt["reservation_state"] = json!("reserved");
    attempt["unused_reservation_confirmed"] = json!(true);
    let input_path = lab.recovery_input(json!([attempt]));
    let mut typed: Value = serde_json::from_str(&fs::read_to_string(&input_path).unwrap()).unwrap();
    typed["task_id"] = json!("task");
    fs::write(&input_path, serde_json::to_string(&typed).unwrap()).unwrap();
    let coordination_arg = coordination.to_string_lossy().into_owned();
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input_path,
        &["--coordination-dir", coordination_arg.as_str()],
    );
    assert_eq!(code, 0, "{stderr}; {decision}");
    assert_eq!(decision["action"], "select");
    assert_eq!(decision["selected_template"], "second");
    assert_eq!(decision["reservation_action"], "release-allowed");
    assert_eq!(decision["reservation_id"], reservation_id);

    let mut duplicate = admission_args(&coordination, "reserve");
    duplicate.extend([
        "--task-id".into(),
        "task".into(),
        "--assignment-id".into(),
        "assignment-2".into(),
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
        "--expect-assignment-id".into(),
        "assignment-1".into(),
        "--expect-role".into(),
        "build".into(),
        "--expect-template".into(),
        "first".into(),
        "--expect-task-id".into(),
        "task".into(),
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
                r#"{{"version":1,"templates":{{"first":{{"quality":1,"approved":{{"executable":"{devin}","permission":"permission-mode=dangerous","effective_permission":"permission-mode=dangerous","permission_posture":"requested","launch_digest":"{first}"}}}},"second":{{"quality":1,"approved":{{"executable":"{devin}","permission":"permission-mode=dangerous","effective_permission":"permission-mode=dangerous","permission_posture":"requested","launch_digest":"{second}"}}}}}},"roles":{{"build":{{"preference":["first","second"]}}}}}}"#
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

    fn recover_raw(&self, input: &Path) -> (i32, String, String) {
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
            String::from_utf8(output.stdout).unwrap(),
            String::from_utf8(output.stderr).unwrap(),
        )
    }

    fn recover(&self, input: &Path) -> (i32, Value, String) {
        let (code, stdout, stderr) = self.recover_raw(input);
        (
            code,
            serde_json::from_str(&stdout).unwrap_or(Value::Null),
            stderr,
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
    for (attempts, expected) in [
        (json!([downgrade, claimed]), 5),
        (
            json!([valid, {
                "assignment_id":"assignment-1","template":"third","outcome":"definitive-pre-launch-failure","evidence_source":"native-launch-error","observed_at":"2026-12-03T01:59:30Z","launch_receipt":{"started":false,"first_message_sent":false},"worktree_changes":"confirmed-none"
            }]),
            2,
        ),
    ] {
        let input = lab.recovery_input(attempts);
        let (code, _, _) = lab.recover(&input);
        assert_eq!(code, expected);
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

fn devin_remainder_evidence(binding: &str, freshness: &str, observed_at: Option<&str>) -> String {
    json!({
        "schema_version":"v1",
        "provider":"devin",
        "profile":"default",
        "account":{"binding":binding,"last_observed":"acct-primary"},
        "source":{"kind":"fixture","name":"devin-context"},
        "observed_at":observed_at.map(str::to_string).unwrap_or_else(sum_route::remainder::current_time),
        "freshness":freshness,
        "outcome":"complete",
        "windows":[{"id":"daily","scope":"account","unit":"percent","limits":[{"id":"remaining","field":"remaining","state":"defined","amount":80.0,"reset_at":"2999-03-09T00:00:00Z"}]}]
    })
    .to_string()
}

fn assessed_devin(evidence: &str) -> sum_route::remainder::AllowanceAssessment {
    let path = lab_file(evidence);
    let set = sum_route::remainder::read_file(&path).expect("remainder evidence");
    sum_route::remainder::assess(
        &set,
        "devin",
        None,
        "build",
        &std::collections::BTreeSet::new(),
    )
}

fn quota_attempt_with_pool(pool: &str, reset: &str) -> Value {
    json!({
        "assignment_id":"assignment-1",
        "template":"first",
        "outcome":"confirmed-native-quota-refusal",
        "evidence_source":"native-provider-refusal",
        "observed_at":"2026-12-03T01:59:00Z",
        "launch_receipt":{"started":true,"first_message_sent":true},
        "worktree_changes":"confirmed-none",
        "writer_settled":true,
        "external_actions_rechecked":true,
        "pool_keys":[pool],
        "reset_at":reset
    })
}

#[test]
fn public_recovery_account_allowlist_requires_verified_fresh_binding() {
    for (binding, freshness, stale, expected_code) in [
        ("verified", "fresh", false, 0),
        ("unknown", "fresh", false, 4),
        ("historical", "fresh", false, 4),
        ("verified", "stale", false, 4),
        ("verified", "fresh", true, 4),
    ] {
        let lab = SelectorLab::new();
        let observed = stale.then_some("2020-01-01T00:00:00Z");
        let evidence = devin_remainder_evidence(binding, freshness, observed);
        let assessment = assessed_devin(&evidence);
        let account = assessment
            .account_identity
            .clone()
            .expect("account identity");
        let evidence_path = lab.root.join("remainder-account.json");
        fs::write(&evidence_path, evidence).unwrap();
        let input_path = lab.recovery_input(json!([prelaunch_attempt()]));
        let mut input_value: Value =
            serde_json::from_str(&fs::read_to_string(&input_path).unwrap()).unwrap();
        input_value["authority"] = json!({"allowed_accounts":[account]});
        fs::write(&input_path, serde_json::to_string(&input_value).unwrap()).unwrap();
        let (code, decision, stderr) = recover_with_extra(
            &lab,
            &input_path,
            &["--remainder-file", evidence_path.to_str().unwrap()],
        );
        assert_eq!(
            code, expected_code,
            "{binding}/{freshness}/{stale}: {stderr}; {decision}"
        );
        if expected_code == 0 {
            assert_eq!(decision["permission_boundary"]["account_preserved"], true);
        } else {
            assert_ne!(decision["permission_boundary"]["account_preserved"], true);
        }
    }
}

#[test]
fn public_recovery_fallback_none_does_not_wait_on_prohibited_cooldown_candidates() {
    let lab = SelectorLab::new();
    let policy = lab.write_policy();
    let mut policy_value: Value =
        serde_json::from_str(&fs::read_to_string(&policy).unwrap()).unwrap();
    policy_value["roles"]["build"]["fallback"] = json!("none");
    fs::write(&policy, serde_json::to_string(&policy_value).unwrap()).unwrap();
    let evidence = devin_remainder_evidence("verified", "fresh", None);
    let assessment = assessed_devin(&evidence);
    let pool = assessment.pool_keys.first().expect("pool key").clone();
    let evidence_path = lab.root.join("remainder-cooldown.json");
    fs::write(&evidence_path, evidence).unwrap();
    let input = lab.recovery_input(json!([quota_attempt_with_pool(
        &pool,
        "2026-12-03T03:00:00Z"
    )]));
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &["--remainder-file", evidence_path.to_str().unwrap()],
    );
    assert_eq!(code, 4, "{stderr}; {decision}");
    assert_eq!(decision["action"], "blocked");
    assert_eq!(decision["wait_candidates"], json!([]));
}

#[test]
fn public_recovery_without_coordination_store_never_allows_reserved_release() {
    let lab = SelectorLab::new();
    let mut attempt = prelaunch_attempt();
    attempt["reservation_id"] = json!("rsv-unverified");
    attempt["reservation_state"] = json!("reserved");
    attempt["unused_reservation_confirmed"] = json!(true);
    let input = lab.recovery_input(json!([attempt]));
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 5, "{stderr}; {decision}");
    assert_eq!(decision["reservation_action"], "reconcile-required");
    assert_ne!(decision["reservation_action"], "release-allowed");
}

#[test]
fn reserved_release_requires_complete_identity_assertions() {
    let root = PathBuf::from(env!("CARGO_TARGET_TMPDIR")).join(format!(
        "release-identity-{}-{}",
        std::process::id(),
        NEXT.fetch_add(1, Ordering::SeqCst)
    ));
    let coordination = root.join("coordination");
    fs::create_dir_all(&coordination).unwrap();
    fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
    for missing in [
        Vec::<(&str, &str)>::new(),
        vec![("--expect-assignment-id", "assignment-1")],
        vec![
            ("--expect-assignment-id", "assignment-1"),
            ("--expect-role", "build"),
        ],
    ] {
        let mut release = admission_args(&coordination, "release");
        release.extend([
            "--reservation-id".into(),
            "rsv-missing".into(),
            "--expect-state".into(),
            "reserved".into(),
        ]);
        release.extend(
            missing
                .into_iter()
                .flat_map(|(key, value)| [key.to_string(), value.to_string()]),
        );
        let (code, _, _) = run_recover(&release);
        assert_eq!(code, 2);
    }
}

fn settled_partial_attempt(assignment: &str, observed: &str) -> Value {
    json!({
        "assignment_id":assignment,
        "template":"first",
        "outcome":"settled-worker-failure",
        "evidence_source":"native-worker-failure",
        "observed_at":observed,
        "launch_receipt":{"started":true,"first_message_sent":true},
        "worktree_changes":"partial-work",
        "writer_settled":true,
        "external_actions_rechecked":true,
        "candidate_head":"0123456789abcdef",
        "checkpoint_ref":"checkpoint-1"
    })
}

fn settled_tie_attempt(
    checkpoint: Option<&str>,
    candidate_head: Option<&str>,
    worktree_changes: &str,
) -> Value {
    json!({
        "assignment_id":"assignment-1",
        "template":"first",
        "outcome":"settled-worker-failure",
        "evidence_source":"native-worker-failure",
        "observed_at":"2026-12-03T01:59:00Z",
        "launch_receipt":{"started":true,"first_message_sent":true},
        "worktree_changes":worktree_changes,
        "writer_settled":true,
        "external_actions_rechecked":true,
        "candidate_head":candidate_head,
        "checkpoint_ref":checkpoint
    })
}

fn add_opaque_tie_extensions(attempt: &mut Value) {
    attempt["future_attempt_extension"] = json!({
        "partial_work_detail": {"producer_note":"opaque attempt metadata"}
    });
    attempt["launch_receipt"]["producer_note"] = json!("opaque receipt metadata");
}

#[test]
fn public_recovery_carries_valid_partial_handoff_across_intervening_prelaunch_failure() {
    let lab = SelectorLab::new();
    let mut prelaunch = prelaunch_attempt();
    prelaunch["assignment_id"] = json!("assignment-2");
    prelaunch["observed_at"] = json!("2026-12-03T01:59:30Z");
    let input = lab.recovery_input(json!([
        settled_partial_attempt("assignment-1", "2026-12-03T01:58:00Z"),
        prelaunch
    ]));
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 0, "{stderr}; {decision}");
    assert_eq!(decision["selected_template"], "second");
    assert_eq!(decision["handoff"]["source_assignment_id"], "assignment-1");
    assert_eq!(decision["handoff"]["checkpoint_ref"], "checkpoint-1");
    assert_eq!(
        decision["handoff"]["preserved_candidate_head"],
        "0123456789abcdef"
    );
}

#[test]
fn opaque_extensions_never_change_equal_time_partial_handoff_tie_breaks() {
    let lab = SelectorLab::new();
    for opaque_a in [false, true] {
        for opaque_b in [false, true] {
            let mut checkpoint_a =
                settled_tie_attempt(Some("checkpoint-a"), Some("1111111"), "partial-work");
            let mut checkpoint_b =
                settled_tie_attempt(Some("checkpoint-b"), Some("2222222"), "partial-work");
            if opaque_a {
                add_opaque_tie_extensions(&mut checkpoint_a);
            }
            if opaque_b {
                add_opaque_tie_extensions(&mut checkpoint_b);
            }
            for reversed in [false, true] {
                let attempts = if reversed {
                    json!([checkpoint_b.clone(), checkpoint_a.clone()])
                } else {
                    json!([checkpoint_a.clone(), checkpoint_b.clone()])
                };
                let input = lab.recovery_input(attempts);
                let (code, decision, stderr) = lab.recover(&input);
                assert_eq!(code, 0, "{stderr}; {decision}");
                assert_eq!(decision["action"], "select");
                assert_eq!(decision["handoff"]["checkpoint_ref"], "checkpoint-b");
                assert_eq!(decision["handoff"]["preserved_candidate_head"], "2222222");
            }
        }
    }
}

#[test]
fn opaque_extensions_never_change_equal_time_clean_partial_reconciliation() {
    let lab = SelectorLab::new();
    for opaque in [false, true] {
        let clean = settled_tie_attempt(None, None, "confirmed-none");
        let mut partial =
            settled_tie_attempt(Some("checkpoint-b"), Some("2222222"), "partial-work");
        if opaque {
            add_opaque_tie_extensions(&mut partial);
        }
        for reversed in [false, true] {
            let attempts = if reversed {
                json!([partial.clone(), clean.clone()])
            } else {
                json!([clean.clone(), partial.clone()])
            };
            let input = lab.recovery_input(attempts);
            let (code, decision, stderr) = lab.recover(&input);
            assert_eq!(code, 0, "{stderr}; {decision}");
            assert_eq!(decision["action"], "select");
            assert_eq!(decision["reconciliation_assignment_ids"], json!([]));
            assert!(
                !decision["blockers"]
                    .as_array()
                    .unwrap()
                    .contains(&json!("partial-work-erased-without-reconciliation")),
                "{decision}"
            );
        }
    }
}

#[test]
fn public_recovery_partial_work_erasure_requires_reconciliation_and_blank_checkpoint_is_null() {
    let lab = SelectorLab::new();
    let mut erased = prelaunch_attempt();
    erased["observed_at"] = json!("2026-12-03T01:59:30Z");
    let input = lab.recovery_input(json!([
        settled_partial_attempt("assignment-1", "2026-12-03T01:58:00Z"),
        erased
    ]));
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 5, "{stderr}; {decision}");
    assert_eq!(decision["action"], "reconcile-required");
    assert_eq!(
        decision["reconciliation_assignment_ids"],
        json!(["assignment-1"])
    );

    let input = lab.recovery_input(json!([
        erased,
        settled_partial_attempt("assignment-1", "2026-12-03T01:58:00Z")
    ]));
    let (reverse_code, reverse_decision, reverse_stderr) = lab.recover(&input);
    assert_eq!(reverse_code, 5, "{reverse_stderr}; {reverse_decision}");
    assert_eq!(reverse_decision["outcome"], "definitive-pre-launch-failure");
    assert_eq!(
        reverse_decision["reconciliation_assignment_ids"],
        json!(["assignment-1"])
    );

    let mut invalid = settled_partial_attempt("assignment-1", "2026-12-03T01:58:00Z");
    invalid["checkpoint_ref"] = json!("   ");
    let input = lab.recovery_input(json!([invalid]));
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 5, "{stderr}; {decision}");
    assert_eq!(decision["handoff"]["checkpoint_ref"], Value::Null);
    assert_eq!(
        decision["reconciliation_assignment_ids"],
        json!(["assignment-1"])
    );
}

fn partial_collision_attempt(
    writer_settled: bool,
    checkpoint: &str,
    candidate_head: &str,
) -> Value {
    json!({
        "assignment_id":"assignment-1",
        "template":"first",
        "outcome":"settled-worker-failure",
        "evidence_source":"native-worker-failure",
        "observed_at":"2026-12-03T01:51:00Z",
        "launch_receipt":{"started":true,"first_message_sent":true},
        "worktree_changes":"partial-work",
        "writer_settled":writer_settled,
        "external_actions_rechecked":true,
        "candidate_head":candidate_head,
        "checkpoint_ref":checkpoint
    })
}

fn partial_collision_receipt() -> Value {
    let mut clean = prelaunch_attempt();
    clean["observed_at"] = json!("2026-12-03T01:52:00Z");
    clean["reconciliation_receipt"] = json!({
        "assignment_id":"assignment-1",
        "disposition":"verified",
        "prior_outcome":"settled-worker-failure",
        "prior_observed_at":"2026-12-03T01:51:00Z"
    });
    clean
}

fn assert_partial_collision_blocked(lab: &SelectorLab, attempts: Value, context: &str) -> Value {
    let input = lab.recovery_input(attempts);
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 5, "{context}: {stderr}; {decision}");
    assert_eq!(decision["action"], "reconcile-required");
    assert!(
        decision["blockers"]
            .as_array()
            .unwrap()
            .contains(&json!("partial-work-erased-without-reconciliation")),
        "{context}: {decision}"
    );
    assert_eq!(
        decision["handoff"]["source_assignment_id"], "assignment-1",
        "{context}: {decision}"
    );
    decision
}

fn assert_collision_preserves_handoff(
    decision: &Value,
    checkpoint: &str,
    head: &str,
    context: &str,
) {
    assert_eq!(
        decision["handoff"]["checkpoint_ref"], checkpoint,
        "{context}: {decision}"
    );
    assert_eq!(
        decision["handoff"]["preserved_candidate_head"], head,
        "{context}: {decision}"
    );
    assert_eq!(
        decision["preserved_candidate_head"], head,
        "{context}: {decision}"
    );
}

fn three_row_permutations(rows: &[Value; 3]) -> Vec<Vec<Value>> {
    permuted_rows(rows)
}

#[test]
fn mixed_settled_unsettled_partial_collision_makes_receipt_target_ambiguous() {
    let lab = SelectorLab::new();
    let rows = [
        partial_collision_attempt(false, "checkpoint-b", "2222222"),
        partial_collision_attempt(true, "different-checkpoint", "3333333"),
        partial_collision_receipt(),
    ];
    for (index, permutation) in three_row_permutations(&rows).into_iter().enumerate() {
        let decision = assert_partial_collision_blocked(
            &lab,
            Value::Array(permutation),
            &format!("permutation-{index}"),
        );
        assert_collision_preserves_handoff(
            &decision,
            "different-checkpoint",
            "3333333",
            &format!("permutation-{index}"),
        );
    }
}

#[test]
fn distinct_settled_partial_collision_makes_receipt_target_ambiguous() {
    let lab = SelectorLab::new();
    let first = partial_collision_attempt(true, "checkpoint-a", "1111111");
    let second = partial_collision_attempt(true, "different-checkpoint", "3333333");
    let receipt = partial_collision_receipt();
    for reversed in [false, true] {
        let attempts = if reversed {
            Value::Array(vec![second.clone(), first.clone(), receipt.clone()])
        } else {
            Value::Array(vec![first.clone(), second.clone(), receipt.clone()])
        };
        let decision =
            assert_partial_collision_blocked(&lab, attempts, &format!("reversed={reversed}"));
        let checkpoint = decision["handoff"]["checkpoint_ref"].as_str().unwrap();
        let handoff_head = decision["handoff"]["preserved_candidate_head"]
            .as_str()
            .unwrap();
        let preserved_head = decision["preserved_candidate_head"].as_str().unwrap();
        assert!(
            (checkpoint == "checkpoint-a" && handoff_head == "1111111")
                || (checkpoint == "different-checkpoint" && handoff_head == "3333333"),
            "reversed={reversed}: {decision}"
        );
        assert_eq!(
            handoff_head, preserved_head,
            "reversed={reversed}: {decision}"
        );
    }
}

#[test]
fn unique_and_duplicate_settled_partial_targets_remain_reconciled() {
    let lab = SelectorLab::new();
    let partial = partial_collision_attempt(true, "checkpoint-b", "2222222");
    let receipt = partial_collision_receipt();
    for (label, rows) in [
        ("single", vec![partial.clone(), receipt.clone()]),
        (
            "duplicate",
            vec![partial.clone(), partial.clone(), receipt.clone()],
        ),
    ] {
        let input = lab.recovery_input(Value::Array(rows));
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 0, "{label}: {stderr}; {decision}");
        assert_eq!(decision["action"], "select", "{label}: {decision}");
        assert_eq!(
            decision["selected_template"], "second",
            "{label}: {decision}"
        );
    }
}

fn permutation_orders(len: usize) -> Vec<Vec<usize>> {
    let mut permutations = vec![Vec::new()];
    for index in 0..len {
        let mut next = Vec::new();
        for prefix in permutations {
            for position in 0..=prefix.len() {
                let mut permutation = prefix.clone();
                permutation.insert(position, index);
                next.push(permutation);
            }
        }
        permutations = next;
    }
    permutations
}

fn permuted_rows(rows: &[Value]) -> Vec<Vec<Value>> {
    permutation_orders(rows.len())
        .into_iter()
        .map(|order| order.into_iter().map(|index| rows[index].clone()).collect())
        .collect()
}

fn intermediate_partial_observation(
    observed_at: &str,
    checkpoint_ref: &str,
    candidate_head: &str,
) -> Value {
    let mut attempt = partial_collision_attempt(true, checkpoint_ref, candidate_head);
    attempt["assignment_id"] = json!("attempt-b");
    attempt["observed_at"] = json!(observed_at);
    attempt
}

fn settled_receipt_observation(
    observed_at: &str,
    target_observed_at: &str,
    worktree_changes: &str,
    checkpoint_ref: Option<&str>,
    candidate_head: Option<&str>,
) -> Value {
    let mut attempt = json!({
        "assignment_id":"attempt-b",
        "template":"first",
        "outcome":"settled-worker-failure",
        "evidence_source":"native-worker-failure",
        "observed_at":observed_at,
        "launch_receipt":{"started":true,"first_message_sent":true},
        "worktree_changes":worktree_changes,
        "writer_settled":true,
        "external_actions_rechecked":true,
        "reconciliation_receipt":{
            "assignment_id":"attempt-b",
            "disposition":"verified",
            "prior_outcome":"settled-worker-failure",
            "prior_observed_at":target_observed_at
        }
    });
    if let Some(checkpoint_ref) = checkpoint_ref {
        attempt["checkpoint_ref"] = json!(checkpoint_ref);
    }
    if let Some(candidate_head) = candidate_head {
        attempt["candidate_head"] = json!(candidate_head);
    }
    attempt
}

fn intermediate_receipt_history(identical_targets: bool, include_clean_row: bool) -> Vec<Value> {
    let first = intermediate_partial_observation("2026-12-03T01:51:00Z", "checkpoint-b", "2222222");
    let second = if identical_targets {
        first.clone()
    } else {
        intermediate_partial_observation("2026-12-03T01:51:00Z", "different-checkpoint", "3333333")
    };
    let mut rows = vec![
        first,
        second,
        settled_receipt_observation(
            "2026-12-03T01:52:00Z",
            "2026-12-03T01:51:00Z",
            "partial-work",
            Some("later-checkpoint"),
            Some("4444444"),
        ),
    ];
    if include_clean_row {
        rows.push(settled_receipt_observation(
            "2026-12-03T01:53:00Z",
            "2026-12-03T01:52:00Z",
            "confirmed-none",
            None,
            None,
        ));
    }
    rows
}

fn assert_intermediate_receipt_requires_reconciliation(
    lab: &SelectorLab,
    rows: Vec<Value>,
    context: &str,
) {
    let input = lab.recovery_input(Value::Array(rows));
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 5, "{context}: {stderr}; {decision}");
    assert_eq!(
        decision["action"], "reconcile-required",
        "{context}: {decision}"
    );
    assert!(
        decision["blockers"].as_array().unwrap().contains(&json!(
            "unresolved-launch-or-admission-record-requires-reconciliation"
        )),
        "{context}: {decision}"
    );
    assert_eq!(
        decision["reconciliation_assignment_ids"],
        json!(["attempt-b"]),
        "{context}: {decision}"
    );
    assert_eq!(
        decision["selected_template"],
        Value::Null,
        "{context}: {decision}"
    );
    assert_eq!(
        decision["handoff"]["source_assignment_id"], "attempt-b",
        "{context}: {decision}"
    );
    assert_eq!(
        decision["handoff"]["checkpoint_ref"], "later-checkpoint",
        "{context}: {decision}"
    );
    assert_eq!(
        decision["handoff"]["preserved_candidate_head"], "4444444",
        "{context}: {decision}"
    );
    assert_eq!(
        decision["preserved_candidate_head"], "4444444",
        "{context}: {decision}"
    );
}

#[test]
fn ambiguous_receipt_on_intermediate_partial_requires_reconciliation_in_three_row_permutations() {
    let lab = SelectorLab::new();
    let rows = intermediate_receipt_history(false, false);
    let permutations = permuted_rows(&rows);
    assert_eq!(permutations.len(), 6);
    for (index, permutation) in permutations.into_iter().enumerate() {
        assert_intermediate_receipt_requires_reconciliation(
            &lab,
            permutation,
            &format!("three-row-permutation-{index}"),
        );
    }
}

#[test]
fn ambiguous_receipt_on_intermediate_partial_requires_reconciliation_in_four_row_permutations() {
    let lab = SelectorLab::new();
    let rows = intermediate_receipt_history(false, true);
    let permutations = permuted_rows(&rows);
    assert_eq!(permutations.len(), 24);
    for (index, permutation) in permutations.into_iter().enumerate() {
        assert_intermediate_receipt_requires_reconciliation(
            &lab,
            permutation,
            &format!("four-row-permutation-{index}"),
        );
    }
}

#[test]
fn identical_intermediate_receipt_targets_remain_unambiguous_controls() {
    let lab = SelectorLab::new();
    for (label, include_clean_row) in [("three-row", false), ("four-row", true)] {
        let rows = intermediate_receipt_history(true, include_clean_row);
        let input = lab.recovery_input(Value::Array(rows));
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 0, "{label}: {stderr}; {decision}");
        assert_eq!(decision["action"], "select", "{label}: {decision}");
        assert_eq!(
            decision["selected_template"], "second",
            "{label}: {decision}"
        );
    }
}

fn uniquely_cleared_attempt_c_history() -> Vec<Value> {
    let partial = json!({
        "assignment_id":"attempt-c",
        "template":"first",
        "outcome":"settled-worker-failure",
        "evidence_source":"native-worker-failure",
        "observed_at":"2026-12-03T01:54:00Z",
        "launch_receipt":{"started":true,"first_message_sent":true},
        "worktree_changes":"partial-work",
        "writer_settled":true,
        "external_actions_rechecked":true,
        "checkpoint_ref":"checkpoint-c",
        "candidate_head":"5555555"
    });
    let clean = json!({
        "assignment_id":"attempt-c",
        "template":"first",
        "outcome":"settled-worker-failure",
        "evidence_source":"native-worker-failure",
        "observed_at":"2026-12-03T01:55:00Z",
        "launch_receipt":{"started":true,"first_message_sent":true},
        "worktree_changes":"confirmed-none",
        "writer_settled":true,
        "external_actions_rechecked":true,
        "reconciliation_receipt":{
            "assignment_id":"attempt-c",
            "disposition":"verified",
            "prior_outcome":"settled-worker-failure",
            "prior_observed_at":"2026-12-03T01:54:00Z"
        }
    });
    vec![partial, clean]
}

fn uniquely_cleared_attempt_c_history_with_carried_metadata() -> Vec<Value> {
    let mut rows = uniquely_cleared_attempt_c_history();
    rows[1]["checkpoint_ref"] = json!("checkpoint-c");
    rows[1]["candidate_head"] = json!("5555555");
    rows
}

fn checkpointless_partial_attempt(assignment: &str, observed_at: &str) -> Value {
    json!({
        "assignment_id":assignment,
        "template":"first",
        "outcome":"settled-worker-failure",
        "evidence_source":"native-worker-failure",
        "observed_at":observed_at,
        "launch_receipt":{"started":true,"first_message_sent":true},
        "worktree_changes":"partial-work",
        "writer_settled":true,
        "external_actions_rechecked":true,
        "candidate_head":"5555555"
    })
}

fn unknown_worktree_attempt_c_observation() -> Value {
    json!({
        "assignment_id":"attempt-c",
        "template":"first",
        "outcome":"settled-worker-failure",
        "evidence_source":"native-worker-failure",
        "observed_at":"2026-12-03T01:50:00Z",
        "launch_receipt":{"started":true,"first_message_sent":true},
        "worktree_changes":"unknown",
        "writer_settled":true,
        "external_actions_rechecked":true
    })
}

fn assert_attempt_b_handoff(decision: &Value, context: &str) {
    assert_eq!(
        decision["handoff"]["source_assignment_id"], "attempt-b",
        "{context}: {decision}"
    );
    assert_eq!(
        decision["handoff"]["checkpoint_ref"], "later-checkpoint",
        "{context}: {decision}"
    );
    assert_eq!(
        decision["handoff"]["preserved_candidate_head"], "4444444",
        "{context}: {decision}"
    );
    assert_eq!(
        decision["preserved_candidate_head"], "4444444",
        "{context}: {decision}"
    );
}

#[test]
fn mixed_assignment_cleared_partial_never_supplies_ambiguous_handoff_in_all_permutations() {
    let lab = SelectorLab::new();
    let mut rows = intermediate_receipt_history(false, true);
    rows.extend(uniquely_cleared_attempt_c_history());
    let permutations = permuted_rows(&rows);
    assert_eq!(permutations.len(), 720);
    for (index, permutation) in permutations.into_iter().enumerate() {
        let context = format!("mixed-cleared-permutation-{index}");
        let input = lab.recovery_input(Value::Array(permutation));
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 5, "{context}: {stderr}; {decision}");
        assert_eq!(
            decision["action"], "reconcile-required",
            "{context}: {decision}"
        );
        assert_eq!(
            decision["reconciliation_assignment_ids"],
            json!(["attempt-b"]),
            "{context}: {decision}"
        );
        assert_attempt_b_handoff(&decision, &context);
    }
}

#[test]
fn mixed_assignment_unresolved_gate_includes_sticky_ambiguous_handoff_in_all_permutations() {
    let lab = SelectorLab::new();
    let mut rows = intermediate_receipt_history(false, true);
    rows.push(unknown_worktree_attempt_c_observation());
    let permutations = permuted_rows(&rows);
    assert_eq!(permutations.len(), 120);
    for (index, permutation) in permutations.into_iter().enumerate() {
        let context = format!("mixed-unresolved-permutation-{index}");
        let input = lab.recovery_input(Value::Array(permutation));
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 5, "{context}: {stderr}; {decision}");
        assert_eq!(
            decision["action"], "reconcile-required",
            "{context}: {decision}"
        );
        assert_eq!(
            decision["reconciliation_assignment_ids"],
            json!(["attempt-b", "attempt-c"]),
            "{context}: {decision}"
        );
        assert_attempt_b_handoff(&decision, &context);
    }
}

#[test]
fn uniquely_cleared_and_identical_target_controls_select_with_null_handoff() {
    let lab = SelectorLab::new();
    let mut identical_mixed_rows = intermediate_receipt_history(true, true);
    identical_mixed_rows.extend(uniquely_cleared_attempt_c_history());
    for (label, rows) in [
        ("cleared-alone", uniquely_cleared_attempt_c_history()),
        ("identical-targets-mixed", identical_mixed_rows),
    ] {
        let input = lab.recovery_input(Value::Array(rows));
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 0, "{label}: {stderr}; {decision}");
        assert_eq!(decision["action"], "select", "{label}: {decision}");
        assert_eq!(
            decision["selected_template"], "second",
            "{label}: {decision}"
        );
        assert_eq!(
            decision["handoff"]["source_assignment_id"],
            Value::Null,
            "{label}: {decision}"
        );
        assert_eq!(
            decision["handoff"]["checkpoint_ref"],
            Value::Null,
            "{label}: {decision}"
        );
        assert_eq!(
            decision["handoff"]["preserved_candidate_head"],
            Value::Null,
            "{label}: {decision}"
        );
        assert_eq!(
            decision["preserved_candidate_head"],
            Value::Null,
            "{label}: {decision}"
        );
    }
}

fn unreceipted_erased_attempt_c_history() -> Vec<Value> {
    let mut rows = uniquely_cleared_attempt_c_history();
    rows[1]
        .as_object_mut()
        .unwrap()
        .remove("reconciliation_receipt");
    rows
}

fn checkpointless_intermediate_receipt_history() -> Vec<Value> {
    let mut rows = intermediate_receipt_history(false, true);
    for row in &mut rows {
        row.as_object_mut().unwrap().remove("checkpoint_ref");
    }
    rows
}

fn assert_attempt_c_handoff(decision: &Value, context: &str) {
    assert_eq!(
        decision["handoff"]["source_assignment_id"], "attempt-c",
        "{context}: {decision}"
    );
    assert_eq!(
        decision["handoff"]["checkpoint_ref"], "checkpoint-c",
        "{context}: {decision}"
    );
    assert_eq!(
        decision["handoff"]["preserved_candidate_head"], "5555555",
        "{context}: {decision}"
    );
    assert_eq!(
        decision["preserved_candidate_head"], "5555555",
        "{context}: {decision}"
    );
}

fn assert_sticky_unreceipted_attempt_c_handoff(rows: Vec<Value>, context: &str) {
    let lab = SelectorLab::new();
    let permutations = permuted_rows(&rows);
    assert_eq!(permutations.len(), 720);
    for (index, permutation) in permutations.into_iter().enumerate() {
        let context = format!("{context}-permutation-{index}");
        let input = lab.recovery_input(Value::Array(permutation));
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 5, "{context}: {stderr}; {decision}");
        assert_eq!(
            decision["reconciliation_assignment_ids"],
            json!(["attempt-b", "attempt-c"]),
            "{context}: {decision}"
        );
        assert_attempt_c_handoff(&decision, &context);
    }
}

#[test]
fn checkpointless_sticky_ambiguity_preserves_unreceipted_partial_in_all_permutations() {
    let mut rows = checkpointless_intermediate_receipt_history();
    rows.extend(unreceipted_erased_attempt_c_history());
    assert_sticky_unreceipted_attempt_c_handoff(rows, "checkpointless-sticky");
}

#[test]
fn checkpointed_sticky_ambiguity_preserves_newest_unreceipted_partial_in_all_permutations() {
    let mut rows = intermediate_receipt_history(false, true);
    rows.extend(unreceipted_erased_attempt_c_history());
    assert_sticky_unreceipted_attempt_c_handoff(rows, "checkpointed-sticky");
}

fn reservation_attempt_d() -> Value {
    let mut attempt = prelaunch_attempt();
    attempt["assignment_id"] = json!("attempt-d");
    attempt["observed_at"] = json!("2026-12-03T01:56:00Z");
    attempt["reservation_id"] = json!("rsv-attempt-d");
    attempt["reservation_state"] = json!("reserved");
    attempt
}

fn assert_null_handoff(decision: &Value, context: &str) {
    for key in [
        "source_assignment_id",
        "checkpoint_ref",
        "preserved_candidate_head",
    ] {
        assert_eq!(
            decision["handoff"][key],
            Value::Null,
            "{context}: handoff.{key}: {decision}"
        );
    }
    assert_eq!(
        decision["preserved_candidate_head"],
        Value::Null,
        "{context}: {decision}"
    );
}

fn assert_reservation_reconciliation_decision(decision: &Value, context: &str) {
    assert_eq!(
        decision["reconciliation_assignment_ids"],
        json!(["attempt-d"]),
        "{context}: {decision}"
    );
    assert_eq!(
        decision["reconciliation_reservations"],
        json!([{"assignment_id":"attempt-d","reservation_id":"rsv-attempt-d"}]),
        "{context}: {decision}"
    );
    assert_eq!(
        decision["reservation_id"], "rsv-attempt-d",
        "{context}: {decision}"
    );
}

#[test]
fn unverified_reservation_store_never_leaks_cleared_partial_in_all_permutations() {
    let lab = SelectorLab::new();
    let mut rows = uniquely_cleared_attempt_c_history();
    rows.push(reservation_attempt_d());
    let permutations = permuted_rows(&rows);
    assert_eq!(permutations.len(), 6);
    for (index, permutation) in permutations.into_iter().enumerate() {
        let context = format!("unverified-store-permutation-{index}");
        let input = lab.recovery_input(Value::Array(permutation));
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 5, "{context}: {stderr}; {decision}");
        assert_reservation_reconciliation_decision(&decision, &context);
        assert_null_handoff(&decision, &context);
    }
}

#[test]
fn missing_reservation_store_never_leaks_cleared_partial_in_all_permutations() {
    let lab = SelectorLab::new();
    let coordination = lab.root.join("missing-reservation-coordination");
    fs::create_dir_all(coordination.join("reservations")).unwrap();
    fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
    fs::set_permissions(
        coordination.join("reservations"),
        fs::Permissions::from_mode(0o700),
    )
    .unwrap();
    let mut rows = uniquely_cleared_attempt_c_history();
    rows.push(reservation_attempt_d());
    let permutations = permuted_rows(&rows);
    assert_eq!(permutations.len(), 6);
    for (index, permutation) in permutations.into_iter().enumerate() {
        let context = format!("missing-store-permutation-{index}");
        let input = lab.recovery_input(Value::Array(permutation));
        let coordination_arg = coordination.to_string_lossy().into_owned();
        let (code, decision, stderr) = recover_with_extra(
            &lab,
            &input,
            &["--coordination-dir", coordination_arg.as_str()],
        );
        assert_eq!(code, 5, "{context}: {stderr}; {decision}");
        assert_reservation_reconciliation_decision(&decision, &context);
        assert_null_handoff(&decision, &context);
    }
}

#[test]
fn unverified_reservation_store_preserves_unreceipted_partial_control() {
    let lab = SelectorLab::new();
    let mut rows = unreceipted_erased_attempt_c_history();
    rows.push(reservation_attempt_d());
    for (index, permutation) in permuted_rows(&rows).into_iter().enumerate() {
        let context = format!("unverified-unreceipted-control-{index}");
        let input = lab.recovery_input(Value::Array(permutation));
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 5, "{context}: {stderr}; {decision}");
        assert_attempt_c_handoff(&decision, &context);
    }
}

#[test]
fn checkpointless_partial_never_borrows_newer_confirmed_none_checkpoint_in_both_input_orders() {
    let lab = SelectorLab::new();
    let mut clean = prelaunch_attempt();
    clean["assignment_id"] = json!("attempt-d");
    clean["observed_at"] = json!("2026-12-03T01:56:00Z");
    clean["checkpoint_ref"] = json!("unrelated-clean-checkpoint");
    clean["candidate_head"] = json!("9999999");
    let rows = vec![
        checkpointless_partial_attempt("attempt-c", "2026-12-03T01:54:00Z"),
        clean,
    ];
    let permutations = permuted_rows(&rows);
    assert_eq!(permutations.len(), 2);
    for (index, permutation) in permutations.into_iter().enumerate() {
        let context = format!("confirmed-none-checkpoint-permutation-{index}");
        let input = lab.recovery_input(Value::Array(permutation));
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 5, "{context}: {stderr}; {decision}");
        assert_eq!(
            decision["blockers"],
            json!(["partial-work-checkpoint-ref-required"]),
            "{context}: {decision}"
        );
        assert_eq!(
            decision["checkpoint_required"],
            json!(true),
            "{context}: {decision}"
        );
        assert_null_handoff(&decision, &context);
    }
}

#[test]
fn metadata_carrying_confirmed_none_receipt_never_restores_cleared_checkpoint_in_all_permutations()
{
    let lab = SelectorLab::new();
    let mut rows = vec![checkpointless_partial_attempt(
        "attempt-b",
        "2026-12-03T01:50:00Z",
    )];
    rows.extend(uniquely_cleared_attempt_c_history_with_carried_metadata());
    let permutations = permuted_rows(&rows);
    assert_eq!(permutations.len(), 6);
    for (index, permutation) in permutations.into_iter().enumerate() {
        let context = format!("cleared-metadata-permutation-{index}");
        let input = lab.recovery_input(Value::Array(permutation));
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 5, "{context}: {stderr}; {decision}");
        assert_eq!(
            decision["blockers"],
            json!(["partial-work-checkpoint-ref-required"]),
            "{context}: {decision}"
        );
        assert_eq!(
            decision["checkpoint_required"],
            json!(true),
            "{context}: {decision}"
        );
        assert_eq!(
            decision["reconciliation_assignment_ids"],
            json!(["attempt-b"]),
            "{context}: {decision}"
        );
        assert_null_handoff(&decision, &context);
    }
}

#[test]
fn unverified_reservation_store_never_leaks_metadata_from_confirmed_none_receipt_in_all_permutations()
 {
    let lab = SelectorLab::new();
    let mut rows = uniquely_cleared_attempt_c_history_with_carried_metadata();
    rows.push(reservation_attempt_d());
    let permutations = permuted_rows(&rows);
    assert_eq!(permutations.len(), 6);
    for (index, permutation) in permutations.into_iter().enumerate() {
        let context = format!("unverified-store-metadata-permutation-{index}");
        let input = lab.recovery_input(Value::Array(permutation));
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 5, "{context}: {stderr}; {decision}");
        assert_reservation_reconciliation_decision(&decision, &context);
        assert_null_handoff(&decision, &context);
    }
}

#[test]
fn missing_reservation_store_never_leaks_metadata_from_confirmed_none_receipt_in_all_permutations()
{
    let lab = SelectorLab::new();
    let coordination = lab.root.join("missing-reservation-metadata-coordination");
    fs::create_dir_all(coordination.join("reservations")).unwrap();
    fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
    fs::set_permissions(
        coordination.join("reservations"),
        fs::Permissions::from_mode(0o700),
    )
    .unwrap();
    let mut rows = uniquely_cleared_attempt_c_history_with_carried_metadata();
    rows.push(reservation_attempt_d());
    let permutations = permuted_rows(&rows);
    assert_eq!(permutations.len(), 6);
    for (index, permutation) in permutations.into_iter().enumerate() {
        let context = format!("missing-store-metadata-permutation-{index}");
        let input = lab.recovery_input(Value::Array(permutation));
        let coordination_arg = coordination.to_string_lossy().into_owned();
        let (code, decision, stderr) = recover_with_extra(
            &lab,
            &input,
            &["--coordination-dir", coordination_arg.as_str()],
        );
        assert_eq!(code, 5, "{context}: {stderr}; {decision}");
        assert_reservation_reconciliation_decision(&decision, &context);
        assert_null_handoff(&decision, &context);
    }
}

#[test]
fn missing_reservation_store_preserves_unreceipted_partial_control() {
    let lab = SelectorLab::new();
    let coordination = lab
        .root
        .join("missing-reservation-unreceipted-control-coordination");
    fs::create_dir_all(coordination.join("reservations")).unwrap();
    fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
    fs::set_permissions(
        coordination.join("reservations"),
        fs::Permissions::from_mode(0o700),
    )
    .unwrap();
    let mut rows = unreceipted_erased_attempt_c_history();
    rows.push(reservation_attempt_d());
    for (index, permutation) in permuted_rows(&rows).into_iter().enumerate() {
        let context = format!("missing-store-unreceipted-control-{index}");
        let input = lab.recovery_input(Value::Array(permutation));
        let coordination_arg = coordination.to_string_lossy().into_owned();
        let (code, decision, stderr) = recover_with_extra(
            &lab,
            &input,
            &["--coordination-dir", coordination_arg.as_str()],
        );
        assert_eq!(code, 5, "{context}: {stderr}; {decision}");
        assert_attempt_c_handoff(&decision, &context);
    }
}

#[test]
fn public_recovery_fixed_named_pin_respects_shared_pool_cooldown() {
    let lab = SelectorLab::new();
    let evidence = devin_remainder_evidence("verified", "fresh", None);
    let assessment = assessed_devin(&evidence);
    let pool = assessment.pool_keys.first().expect("pool key").clone();
    let evidence_path = lab.root.join("remainder-fixed-cooldown.json");
    fs::write(&evidence_path, evidence).unwrap();
    let mut quota = quota_attempt_with_pool(&pool, "2026-12-03T03:00:00Z");
    quota["template"] = json!("second");
    let input = lab.recovery_input(json!([quota]));
    let helpers = lab.root.join("helpers-fixed.json");
    fs::write(&helpers, r#"{"build":{"template":"first"}}"#).unwrap();
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            helpers.to_str().unwrap(),
            "--remainder-file",
            evidence_path.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 3, "{stderr}; {decision}");
    assert_eq!(decision["action"], "wait");
    assert_eq!(decision["wait_until"], "2026-12-03T03:00:00Z");
}

fn ambiguous_attempt(assignment: &str, observed: &str) -> Value {
    json!({
        "assignment_id":assignment,
        "template":"first",
        "outcome":"ambiguous-launch",
        "evidence_source":"terminal-prose",
        "observed_at":observed,
        "launch_receipt":{"started":"unknown","first_message_sent":"unknown"},
        "worktree_changes":"unknown"
    })
}

#[test]
fn recovery_sorts_same_assignment_observations_before_reconciled_folding() {
    let lab = SelectorLab::new();
    let older = ambiguous_attempt("assignment-1", "2026-12-03T01:59:00Z");
    let mut newer = prelaunch_attempt();
    newer["observed_at"] = json!("2026-12-03T01:59:30Z");
    newer["reconciliation_receipt"] = json!({
        "assignment_id":"assignment-1",
        "disposition":"verified",
        "prior_outcome":"ambiguous-launch",
        "prior_observed_at":"2026-12-03T01:59:00Z"
    });
    let forward = lab.recovery_input(json!([older, newer.clone()]));
    let reverse = lab.recovery_input(json!([newer, older]));
    let (forward_code, forward_decision, forward_stderr) = lab.recover(&forward);
    let (reverse_code, reverse_decision, reverse_stderr) = lab.recover(&reverse);
    assert_eq!(forward_code, 0, "{forward_stderr}; {forward_decision}");
    assert_eq!(reverse_code, 0, "{reverse_stderr}; {reverse_decision}");
    assert_eq!(forward_decision, reverse_decision);
}

#[test]
fn unknown_worktree_and_receipt_shaped_extensions_never_resolve_silently() {
    let lab = SelectorLab::new();
    let unknown = ambiguous_attempt("assignment-1", "2026-12-03T01:58:00Z");
    let mut newer = prelaunch_attempt();
    newer["assignment_id"] = json!("assignment-2");
    newer["observed_at"] = json!("2026-12-03T01:59:30Z");
    let input = lab.recovery_input(json!([unknown, newer]));
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 5, "{stderr}; {decision}");
    assert!(
        decision["reconciliation_assignment_ids"]
            .as_array()
            .unwrap()
            .contains(&json!("assignment-1")),
        "{decision}"
    );

    let older = ambiguous_attempt("assignment-1", "2026-12-03T01:59:00Z");
    let mut newer = prelaunch_attempt();
    newer["observed_at"] = json!("2026-12-03T01:59:30Z");
    newer["reconciliation_receipt"] = json!({
        "assignment_id":"assignment-1",
        "disposition":"verified",
        "outcome":"ambiguous-launch",
        "observed_at":"2026-12-03T01:59:00Z",
        "resolved_outcome":"ambiguous-launch",
        "resolved_observed_at":"2026-12-03T01:59:00Z"
    });
    let input = lab.recovery_input(json!([older, newer]));
    let (code, _, stderr) = lab.recover(&input);
    assert_eq!(code, 2, "{stderr}");
    assert!(
        stderr.contains("contradicts-unresolved-history"),
        "{stderr}"
    );
}

#[test]
fn released_claim_without_coordination_store_is_reconciliation_with_assignment_ids() {
    let lab = SelectorLab::new();
    let mut attempt = prelaunch_attempt();
    attempt["reservation_id"] = json!("rsv-json-only");
    attempt["reservation_state"] = json!("released");
    attempt["unused_reservation_confirmed"] = json!(true);
    let input = lab.recovery_input(json!([attempt]));
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 5, "{stderr}; {decision}");
    assert_eq!(decision["reservation_action"], "reconcile-required");
    assert_eq!(
        decision["reconciliation_assignment_ids"],
        json!(["assignment-1"])
    );
}

#[test]
fn fixed_recovery_argv_rejection_never_retries_argv_and_never_rejects_named_argv() {
    let lab = SelectorLab::new();
    let mut argv_attempt = prelaunch_attempt();
    argv_attempt["template"] = json!("argv");
    let input = lab.recovery_input(json!([argv_attempt]));
    let helpers = lab.root.join("helpers-argv.json");
    fs::write(
        &helpers,
        format!(
            r#"{{"build":{{"argv":["{}","--permission-mode","dangerous"]}}}}"#,
            lab.devin()
        ),
    )
    .unwrap();
    let (code, decision, stderr) =
        recover_with_extra(&lab, &input, &["--helpers", helpers.to_str().unwrap()]);
    assert_eq!(code, 4, "{stderr}; {decision}");
    assert_eq!(decision["action"], "blocked");
    assert_ne!(decision["selected_template"], "argv");

    lab.write_template("argv", "Named argv template.\n");
    let named_helpers = lab.root.join("helpers-named-argv.json");
    fs::write(&named_helpers, r#"{"build":{"template":"argv"}}"#).unwrap();
    let input = lab.recovery_input(json!([argv_attempt]));
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &["--helpers", named_helpers.to_str().unwrap()],
    );
    assert_eq!(code, 0, "{stderr}; {decision}");
    assert_eq!(decision["selected_template"], "argv");
    assert_eq!(decision["launch_decision"]["source"], "helpers-pin");
}

#[test]
fn fixed_named_zero_capacity_matches_automatic_concurrency_and_skips_collection() {
    for fixed in [false, true] {
        let lab = SelectorLab::new();
        let policy = lab.write_policy();
        let mut policy_value: Value =
            serde_json::from_str(&fs::read_to_string(&policy).unwrap()).unwrap();
        policy_value["templates"]["second"]["max_concurrent"] = json!(0);
        fs::write(&policy, serde_json::to_string(&policy_value).unwrap()).unwrap();
        let evidence = devin_remainder_evidence("verified", "fresh", None);
        let calls = lab.root.join("capacity-collector-calls");
        let stub = lab.root.join("remainder-capacity-stub");
        fs::write(
            &stub,
            format!(
                "#!/bin/sh\necho called >> '{}'\ncat <<'EOF'\n{evidence}\nEOF\n",
                calls.display()
            ),
        )
        .unwrap();
        fs::set_permissions(&stub, fs::Permissions::from_mode(0o755)).unwrap();
        let helpers = lab.root.join("helpers-zero-capacity.json");
        if fixed {
            fs::write(&helpers, r#"{"build":{"template":"second"}}"#).unwrap();
        }
        let input = lab.recovery_input(json!([prelaunch_attempt()]));
        let mut extra = vec![
            "--remainder-live",
            "devin",
            "--remainder-bin",
            stub.to_str().unwrap(),
        ];
        if fixed {
            extra.push("--helpers");
            extra.push(helpers.to_str().unwrap());
        }
        let (code, decision, stderr) = recover_with_extra(&lab, &input, &extra);
        assert_eq!(code, 4, "fixed={fixed}: {stderr}; {decision}");
        assert!(
            decision["launch_decision"]["candidates"]
                .as_array()
                .unwrap()
                .iter()
                .any(|candidate| candidate["template"] == "second"
                    && candidate["reasons"]
                        .as_array()
                        .unwrap()
                        .contains(&json!("concurrency-full"))),
            "{decision}"
        );
        if fixed {
            assert!(
                !calls.exists(),
                "fixed zero-capacity route reached live collection: {decision}"
            );
        }
    }
}

#[test]
fn fixed_argv_zero_allowance_blocks_without_named_policy_or_borrowed_argv_policy() {
    for unrelated_named_policy in [false, true] {
        let lab = SelectorLab::new();
        if unrelated_named_policy {
            let policy = lab.write_policy();
            let mut policy_value: Value =
                serde_json::from_str(&fs::read_to_string(&policy).unwrap()).unwrap();
            policy_value["templates"]["argv"] = json!({
                "quality": 1,
                "approved": policy_value["templates"]["second"]["approved"].clone(),
                "allowance": {"provider": "grok"}
            });
            fs::write(&policy, serde_json::to_string(&policy_value).unwrap()).unwrap();
        }
        let mut evidence_value: Value =
            serde_json::from_str(&devin_remainder_evidence("verified", "fresh", None)).unwrap();
        evidence_value["windows"][0]["limits"][0]["amount"] = json!(0.0);
        let evidence = evidence_value.to_string();
        let stub = lab.root.join("remainder-zero-stub");
        fs::write(&stub, format!("#!/bin/sh\ncat <<'EOF'\n{evidence}\nEOF\n")).unwrap();
        fs::set_permissions(&stub, fs::Permissions::from_mode(0o755)).unwrap();
        let helpers = lab.root.join("helpers-argv-zero.json");
        fs::write(
            &helpers,
            format!(
                r#"{{"build":{{"argv":["{}","--permission-mode","dangerous"]}}}}"#,
                lab.devin()
            ),
        )
        .unwrap();
        let input = lab.recovery_input(json!([prelaunch_attempt()]));
        let (code, decision, stderr) = recover_with_extra(
            &lab,
            &input,
            &[
                "--helpers",
                helpers.to_str().unwrap(),
                "--remainder-live",
                "devin",
                "--remainder-bin",
                stub.to_str().unwrap(),
            ],
        );
        assert_eq!(code, 4, "{unrelated_named_policy}: {stderr}; {decision}");
        assert_eq!(decision["action"], "blocked");
        assert!(
            decision["launch_decision"]["candidates"]
                .as_array()
                .unwrap()
                .iter()
                .any(|candidate| candidate["template"] == "argv"
                    && candidate["reasons"]
                        .as_array()
                        .unwrap()
                        .contains(&json!("allowance-zero"))),
            "{decision}"
        );
    }

    let lab = SelectorLab::new();
    let mut evidence_value: Value =
        serde_json::from_str(&devin_remainder_evidence("verified", "fresh", None)).unwrap();
    evidence_value["windows"][0]["limits"][0]["amount"] = json!(0.0);
    let evidence = evidence_value.to_string();
    let stub = lab.root.join("remainder-named-zero-stub");
    fs::write(&stub, format!("#!/bin/sh\ncat <<'EOF'\n{evidence}\nEOF\n")).unwrap();
    fs::set_permissions(&stub, fs::Permissions::from_mode(0o755)).unwrap();
    let helpers = lab.root.join("helpers-named-zero.json");
    fs::write(&helpers, r#"{"build":{"template":"second"}}"#).unwrap();
    let input = lab.recovery_input(json!([prelaunch_attempt()]));
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            helpers.to_str().unwrap(),
            "--remainder-live",
            "devin",
            "--remainder-bin",
            stub.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 4, "named control: {stderr}; {decision}");
    assert!(
        decision["launch_decision"]["candidates"]
            .as_array()
            .unwrap()
            .iter()
            .any(|candidate| candidate["template"] == "second"
                && candidate["reasons"]
                    .as_array()
                    .unwrap()
                    .contains(&json!("allowance-zero"))),
        "{decision}"
    );

    let available = devin_remainder_evidence("verified", "fresh", None);
    let available_stub = lab.root.join("remainder-argv-available-stub");
    fs::write(
        &available_stub,
        format!("#!/bin/sh\ncat <<'EOF'\n{available}\nEOF\n"),
    )
    .unwrap();
    fs::set_permissions(&available_stub, fs::Permissions::from_mode(0o755)).unwrap();
    let argv_helpers = lab.root.join("helpers-argv-available.json");
    fs::write(
        &argv_helpers,
        format!(
            r#"{{"build":{{"argv":["{}","--permission-mode","dangerous"]}}}}"#,
            lab.devin()
        ),
    )
    .unwrap();
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            argv_helpers.to_str().unwrap(),
            "--remainder-live",
            "devin",
            "--remainder-bin",
            available_stub.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 0, "available argv control: {stderr}; {decision}");
    assert_eq!(decision["action"], "select");
}

#[test]
fn fixed_product_pool_cooldown_and_mixed_untimed_exhaustion_block_or_wait_correctly() {
    let lab = SelectorLab::new();
    let mut evidence_value: Value =
        serde_json::from_str(&devin_remainder_evidence("verified", "fresh", None)).unwrap();
    evidence_value["windows"][0]["scope"] = json!("product");
    let evidence = evidence_value.to_string();
    let evidence_path = lab.root.join("remainder-fixed-pool.json");
    fs::write(&evidence_path, &evidence).unwrap();
    let set = sum_route::remainder::read_file(&evidence_path).expect("remainder evidence");
    let allowance_policy = sum_route::remainder::AllowancePolicy {
        product: Some("api".into()),
        windows: vec!["daily".into()],
        ..Default::default()
    };
    let assessment = sum_route::remainder::assess(
        &set,
        "devin",
        Some(&allowance_policy),
        "build",
        &std::collections::BTreeSet::new(),
    );
    let pool = assessment.pool_keys.first().expect("pool key").clone();
    let policy = lab.write_policy();
    let mut policy_value: Value =
        serde_json::from_str(&fs::read_to_string(&policy).unwrap()).unwrap();
    policy_value["templates"]["second"]["allowance"] = json!({"product":"api","windows":["daily"]});
    fs::write(&policy, serde_json::to_string(&policy_value).unwrap()).unwrap();
    let helpers = lab.root.join("helpers-fixed-pool.json");
    fs::write(&helpers, r#"{"build":{"template":"second"}}"#).unwrap();

    let timed = quota_attempt_with_pool(&pool, "2026-12-03T03:00:00Z");
    let input = lab.recovery_input(json!([timed]));
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            helpers.to_str().unwrap(),
            "--remainder-file",
            evidence_path.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 3, "{stderr}; {decision}");
    assert_eq!(decision["action"], "wait");
    assert_eq!(decision["wait_until"], "2026-12-03T03:00:00Z");
    assert!(
        decision["wait_candidates"][0]["pool_keys"]
            .as_array()
            .unwrap()
            .contains(&json!(pool)),
        "{decision}"
    );

    let mut untimed = quota_attempt_with_pool(&pool, "2026-12-03T01:00:00Z");
    untimed["reset_at"] = Value::Null;
    let input = lab.recovery_input(json!([untimed]));
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            helpers.to_str().unwrap(),
            "--remainder-file",
            evidence_path.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 4, "{stderr}; {decision}");
    assert_eq!(decision["action"], "blocked");

    let mut first = quota_attempt_with_pool(&pool, "2026-12-03T03:00:00Z");
    first["template"] = json!("second");
    let mut second = quota_attempt_with_pool(&pool, "2026-12-03T01:00:00Z");
    second["assignment_id"] = json!("assignment-2");
    second["observed_at"] = json!("2026-12-03T01:59:30Z");
    second["reset_at"] = Value::Null;
    let input = lab.recovery_input(json!([first, second]));
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            helpers.to_str().unwrap(),
            "--remainder-file",
            evidence_path.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 4, "{stderr}; {decision}");
    assert_eq!(decision["action"], "blocked");
}

#[test]
fn recovery_fixed_pin_unknown_or_partial_freshness_never_preserves_account_boundary() {
    for outcome in ["complete", "partial"] {
        let lab = SelectorLab::new();
        let mut evidence_value: Value =
            serde_json::from_str(&devin_remainder_evidence("verified", "unknown", None)).unwrap();
        evidence_value["outcome"] = json!(outcome);
        let evidence = evidence_value.to_string();
        let evidence_path = lab.root.join("remainder-unknown-freshness.json");
        fs::write(&evidence_path, evidence).unwrap();
        let input_path = lab.recovery_input(json!([prelaunch_attempt()]));
        let mut input_value: Value =
            serde_json::from_str(&fs::read_to_string(&input_path).unwrap()).unwrap();
        input_value["authority"] = json!({"allowed_accounts":["acct-primary"]});
        fs::write(&input_path, serde_json::to_string(&input_value).unwrap()).unwrap();
        let helpers = lab.root.join("helpers-fixed-account.json");
        fs::write(&helpers, r#"{"build":{"template":"second"}}"#).unwrap();
        let (code, decision, stderr) = recover_with_extra(
            &lab,
            &input_path,
            &[
                "--helpers",
                helpers.to_str().unwrap(),
                "--remainder-file",
                evidence_path.to_str().unwrap(),
            ],
        );
        assert_eq!(code, 4, "{outcome}: {stderr}; {decision}");
        assert_ne!(decision["permission_boundary"]["account_preserved"], true);
    }
}

#[test]
fn ordinary_pin_never_reads_lower_precedence_helpers() {
    let lab = SelectorLab::new();
    let missing = lab.root.join("missing-helpers.json");
    for helpers in [
        missing.clone(),
        {
            let path = lab.root.join("malformed-helpers.json");
            fs::write(&path, "not json").unwrap();
            path
        },
        {
            let path = lab.root.join("mismatched-helpers.json");
            fs::write(
                &path,
                r#"{"build":{"template":"second","argv":["/definitely/not/the/template argv"]}}"#
                    .replace("template argv", "template-argv"),
            )
            .unwrap();
            path
        },
    ] {
        let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
            .args([
                "select",
                "--role",
                "build",
                "--pin",
                "second",
                "--helpers",
                helpers.to_str().unwrap(),
                "--templates-dir",
                lab.root.join("templates").to_str().unwrap(),
            ])
            .output()
            .unwrap();
        assert_eq!(output.status.code(), Some(0), "{output:?}");
    }
}

#[test]
fn finding1_public_cli_regressions_cover_unknown_delivery_writer_and_ids() {
    let lab = SelectorLab::new();
    let mut trust = prelaunch_attempt();
    trust["outcome"] = json!("auth-or-trust-problem");
    trust["evidence_source"] = json!("native-auth-or-trust");
    trust["launch_receipt"] = json!({"started":true,"first_message_sent":"unknown"});
    trust["writer_settled"] = json!(false);
    trust["observed_at"] = json!("2026-12-03T01:58:00Z");
    let mut replacement = prelaunch_attempt();
    replacement["assignment_id"] = json!("assignment-2");
    replacement["observed_at"] = json!("2026-12-03T01:59:30Z");
    let input = lab.recovery_input(json!([trust.clone(), replacement]));
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 5, "{stderr}; {decision}");
    assert!(
        decision["reconciliation_assignment_ids"]
            .as_array()
            .unwrap()
            .contains(&json!("assignment-1")),
        "{decision}"
    );

    let mut newer_same = prelaunch_attempt();
    newer_same["observed_at"] = json!("2026-12-03T01:59:30Z");
    let input = lab.recovery_input(json!([trust, newer_same]));
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 5, "{stderr}; {decision}");
    assert_eq!(decision["action"], "reconcile-required");

    let mut unknown = prelaunch_attempt();
    unknown["worktree_changes"] = json!("unknown");
    unknown["outcome"] = json!("settled-worker-failure");
    unknown["evidence_source"] = json!("native-worker-failure");
    unknown["writer_settled"] = json!(true);
    unknown["external_actions_rechecked"] = json!(true);
    unknown["observed_at"] = json!("2026-12-03T01:58:00Z");
    let mut clean_same = prelaunch_attempt();
    clean_same["observed_at"] = json!("2026-12-03T01:59:30Z");
    let input = lab.recovery_input(json!([unknown, clean_same]));
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 5, "{stderr}; {decision}");
    assert_eq!(
        decision["reconciliation_assignment_ids"],
        json!(["assignment-1"])
    );

    let mut quota = quota_attempt_with_pool("pool-a", "2026-12-03T03:00:00Z");
    quota.as_object_mut().unwrap().remove("launch_receipt");
    quota["observed_at"] = json!("2026-12-03T01:58:00Z");
    let mut next = prelaunch_attempt();
    next["assignment_id"] = json!("assignment-2");
    next["observed_at"] = json!("2026-12-03T01:59:30Z");
    let input = lab.recovery_input(json!([quota, next]));
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 5, "{stderr}; {decision}");
    assert!(
        decision["reconciliation_assignment_ids"]
            .as_array()
            .unwrap()
            .contains(&json!("assignment-1")),
        "{decision}"
    );
}

#[test]
fn rejected_argv_only_uses_only_explicit_authorized_fallbacks() {
    let lab = SelectorLab::new();
    let mut argv_attempt = prelaunch_attempt();
    argv_attempt["template"] = json!("argv");
    let input_path = lab.recovery_input(json!([argv_attempt]));
    let mut input_value: Value =
        serde_json::from_str(&fs::read_to_string(&input_path).unwrap()).unwrap();
    input_value["pin"] = json!({"authorized_fallbacks":["second"]});
    fs::write(&input_path, serde_json::to_string(&input_value).unwrap()).unwrap();
    let helpers = lab.root.join("helpers-argv-fallback.json");
    fs::write(
        &helpers,
        format!(
            r#"{{"build":{{"argv":["{}","--permission-mode","dangerous"]}}}}"#,
            lab.devin()
        ),
    )
    .unwrap();
    let (code, decision, stderr) =
        recover_with_extra(&lab, &input_path, &["--helpers", helpers.to_str().unwrap()]);
    assert_eq!(code, 0, "{stderr}; {decision}");
    assert_eq!(decision["selected_template"], "second");
    assert_eq!(decision["permission_boundary"]["pin_preserved"], true);
}

#[test]
fn fixed_wait_uses_only_applicable_pools_and_permanent_blockers_block() {
    let lab = SelectorLab::new();
    let evidence = devin_remainder_evidence("verified", "fresh", None);
    let assessment = assessed_devin(&evidence);
    let applicable = assessment.pool_keys.first().expect("pool key").clone();
    let evidence_path = lab.root.join("remainder-fixed-wait.json");
    fs::write(&evidence_path, evidence).unwrap();
    let mut first = quota_attempt_with_pool(&applicable, "2026-12-03T03:00:00Z");
    first["template"] = json!("first");
    let mut unrelated = quota_attempt_with_pool("pool-unrelated", "2026-12-03T05:00:00Z");
    unrelated["assignment_id"] = json!("assignment-2");
    unrelated["observed_at"] = json!("2026-12-03T01:59:30Z");
    unrelated["template"] = json!("first");
    let input = lab.recovery_input(json!([first, unrelated]));
    let helpers = lab.root.join("helpers-fixed-wait.json");
    fs::write(&helpers, r#"{"build":{"template":"second"}}"#).unwrap();
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            helpers.to_str().unwrap(),
            "--remainder-file",
            evidence_path.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 3, "{stderr}; {decision}");
    assert_eq!(decision["wait_until"], "2026-12-03T03:00:00Z");
    assert!(
        decision["wait_candidates"][0]["pool_keys"]
            .as_array()
            .unwrap()
            .contains(&json!(applicable)),
        "{decision}"
    );
    assert!(
        !decision["wait_candidates"][0]["pool_keys"]
            .as_array()
            .unwrap()
            .contains(&json!("pool-unrelated")),
        "{decision}"
    );

    fs::write(
        &helpers,
        format!(
            r#"{{"build":{{"template":"second","argv":["{}","--permission-mode","full-auto"]}}}}"#,
            lab.devin()
        ),
    )
    .unwrap();
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            helpers.to_str().unwrap(),
            "--remainder-file",
            evidence_path.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 4, "{stderr}; {decision}");
    assert_eq!(decision["action"], "blocked");
}

#[test]
fn active_reservation_claimed_released_requires_store_and_verified_release_proceeds() {
    let lab = SelectorLab::new();
    let root = lab.root.join("reservation-release-repair");
    let coordination = root.join("coordination");
    fs::create_dir_all(&coordination).unwrap();
    fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
    let mut reserve = admission_args(&coordination, "reserve");
    reserve.extend([
        "--task-id".into(),
        "task".into(),
        "--assignment-id".into(),
        "assignment-1".into(),
        "--role".into(),
        "build".into(),
        "--template".into(),
        "first".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
    ]);
    let (code, stdout, stderr) = run_recover(&reserve);
    assert_eq!(code, 0, "{stderr}");
    let reservation_id = serde_json::from_str::<Value>(&stdout).unwrap()["reservation_id"]
        .as_str()
        .unwrap()
        .to_string();
    let mut commit = admission_args(&coordination, "commit");
    commit.extend([
        "--reservation-id".into(),
        reservation_id.clone(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
    ]);
    let (code, _, stderr) = run_recover(&commit);
    assert_eq!(code, 0, "{stderr}");

    let mut attempt = prelaunch_attempt();
    attempt["reservation_id"] = json!(reservation_id);
    attempt["reservation_state"] = json!("released");
    attempt["unused_reservation_confirmed"] = json!(true);
    let input_path = lab.recovery_input(json!([attempt]));
    let mut typed: Value = serde_json::from_str(&fs::read_to_string(&input_path).unwrap()).unwrap();
    typed["task_id"] = json!("task");
    fs::write(&input_path, serde_json::to_string(&typed).unwrap()).unwrap();

    let (code, decision, stderr) = lab.recover(&input_path);
    assert_eq!(code, 5, "{stderr}; {decision}");
    assert_eq!(
        decision["reconciliation_assignment_ids"],
        json!(["assignment-1"])
    );

    let coordination_arg = coordination.to_string_lossy().into_owned();
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input_path,
        &["--coordination-dir", coordination_arg.as_str()],
    );
    assert_eq!(code, 5, "{stderr}; {decision}");
    assert_eq!(decision["reservation_action"], "reconcile-required");

    let mut reconcile = admission_args(&coordination, "reconcile");
    reconcile.extend([
        "--reservation-id".into(),
        reservation_id,
        "--evidence".into(),
        "settled".into(),
    ]);
    let (code, _, stderr) = run_recover(&reconcile);
    assert_eq!(code, 0, "{stderr}");
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input_path,
        &["--coordination-dir", coordination_arg.as_str()],
    );
    assert_eq!(code, 0, "{stderr}; {decision}");
    assert_eq!(decision["action"], "select");
    assert_eq!(decision["selected_template"], "second");
}

fn contradictory_prelaunch(assignment: &str, observed: &str) -> Value {
    json!({
        "assignment_id":assignment,
        "template":"first",
        "outcome":"definitive-pre-launch-failure",
        "evidence_source":"native-launch-error",
        "observed_at":observed,
        "launch_receipt":{"started":true,"first_message_sent":"unknown"},
        "worktree_changes":"confirmed-none"
    })
}

#[test]
fn contradictory_prelaunch_evidence_cannot_be_folded_away() {
    let lab = SelectorLab::new();
    let older = contradictory_prelaunch("assignment-1", "2026-12-03T01:59:00Z");
    let mut newer = prelaunch_attempt();
    newer["observed_at"] = json!("2026-12-03T01:59:30Z");
    for attempts in [
        json!([older.clone()]),
        json!([older.clone(), newer.clone()]),
        json!([newer.clone(), older.clone()]),
    ] {
        let input = lab.recovery_input(attempts);
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 5, "{stderr}; {decision}");
        assert_eq!(decision["action"], "reconcile-required");
        assert_eq!(
            decision["reconciliation_assignment_ids"],
            json!(["assignment-1"]),
            "{decision}"
        );
    }
}

#[test]
fn earlier_reserved_checkout_remains_in_recovery_gate() {
    let mut value = input();
    let mut older = prelaunch_attempt();
    older["reservation_id"] = json!("rsv-earlier");
    older["reservation_state"] = json!("reserved");
    older["unused_reservation_confirmed"] = json!(true);
    let mut newer = prelaunch_attempt();
    newer["assignment_id"] = json!("assignment-2");
    newer["template"] = json!("second");
    newer["observed_at"] = json!("2026-12-03T01:59:30Z");
    value["attempts"] = json!([older, newer]);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::ReconcileRequired);
    assert_eq!(
        decision.reconciliation_assignment_ids,
        vec!["assignment-1".to_string()]
    );
    assert_eq!(decision.reservation_id.as_deref(), Some("rsv-earlier"));
}

#[test]
fn opaque_extensions_do_not_change_duplicate_observation_equality() {
    let lab = SelectorLab::new();
    let mut first = contradictory_prelaunch("assignment-1", "2026-12-03T01:59:00Z");
    first["future_attempt_extension"] = json!({"opaque": true});
    first["launch_receipt"]["future_receipt_extension"] = json!({"opaque": true});
    let second = contradictory_prelaunch("assignment-1", "2026-12-03T01:59:00Z");
    let input = lab.recovery_input(json!([first, second]));
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 5, "{stderr}; {decision}");
    assert_eq!(decision["action"], "reconcile-required");
    assert_eq!(
        decision["reconciliation_assignment_ids"],
        json!(["assignment-1"])
    );
}

#[test]
fn fixed_recovery_collects_live_allowance_for_fixed_context() {
    let lab = SelectorLab::new();
    let fixture = fs::read_to_string("tests/fixtures/json-v2-complete.json")
        .unwrap()
        .replace("\"provider\":\"codex\"", "\"provider\":\"devin\"")
        .replace("\"provider\": \"codex\"", "\"provider\": \"devin\"");
    let stub = lab.root.join("remainder-stub");
    let calls = lab.root.join("remainder-calls");
    fs::write(
        &stub,
        format!(
            "#!/bin/sh\necho \"$@\" >> '{}'\ncat <<'EOF'\n{}\nEOF\n",
            calls.display(),
            fixture
        ),
    )
    .unwrap();
    fs::set_permissions(&stub, fs::Permissions::from_mode(0o755)).unwrap();
    let helpers = lab.root.join("helpers-fixed-live.json");
    fs::write(&helpers, r#"{"build":{"template":"second"}}"#).unwrap();
    let input = lab.recovery_input(json!([prelaunch_attempt()]));
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            helpers.to_str().unwrap(),
            "--remainder-live",
            "devin",
            "--remainder-bin",
            stub.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 0, "{stderr}; {decision}");
    assert_eq!(decision["action"], "select");
    assert!(
        calls.exists(),
        "fixed recovery never invoked live collection"
    );
}

#[test]
fn rejected_argv_only_explicit_fallback_does_not_require_helper_file() {
    let lab = SelectorLab::new();
    let mut argv_attempt = prelaunch_attempt();
    argv_attempt["template"] = json!("argv");
    let input_path = lab.recovery_input(json!([argv_attempt]));
    let mut input_value: Value =
        serde_json::from_str(&fs::read_to_string(&input_path).unwrap()).unwrap();
    input_value["pin"] = json!({"authorized_fallbacks":["second"]});
    fs::write(&input_path, serde_json::to_string(&input_value).unwrap()).unwrap();
    let (code, decision, stderr) = lab.recover(&input_path);
    assert_eq!(code, 0, "{stderr}; {decision}");
    assert_eq!(decision["selected_template"], "second");
}

#[test]
fn fixed_recovery_rejects_foreign_allowance_provider_mapping() {
    let lab = SelectorLab::new();
    let evidence_path = lab.root.join("remainder-devin-foreign.json");
    fs::write(
        &evidence_path,
        devin_remainder_evidence("verified", "fresh", None),
    )
    .unwrap();
    let policy = lab.write_policy();
    let mut policy_value: Value =
        serde_json::from_str(&fs::read_to_string(&policy).unwrap()).unwrap();
    policy_value["templates"]["second"]["allowance"] = json!({"provider":"grok"});
    fs::write(&policy, serde_json::to_string(&policy_value).unwrap()).unwrap();
    let helpers = lab.root.join("helpers-foreign-provider.json");
    fs::write(&helpers, r#"{"build":{"template":"second"}}"#).unwrap();
    let input = lab.recovery_input(json!([prelaunch_attempt()]));
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            helpers.to_str().unwrap(),
            "--remainder-file",
            evidence_path.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 4, "{stderr}; {decision}");
    assert!(
        decision["launch_decision"]["candidates"][0]["reasons"]
            .as_array()
            .unwrap()
            .contains(&json!("allowance-provider-foreign")),
        "{decision}"
    );
}

fn unresolved_attempt(assignment: &str, observed: &str, terminal: &str) -> Value {
    json!({
        "assignment_id":assignment,
        "template":"first",
        "outcome":"definitive-pre-launch-failure",
        "evidence_source":"native-launch-error",
        "observed_at":observed,
        "launch_receipt":{"started":true,"first_message_sent":"unknown","native_address":terminal},
        "worktree_changes":"confirmed-none"
    })
}

#[test]
fn older_receipt_resolves_only_matching_observation_in_either_input_order() {
    let lab = SelectorLab::new();
    let older = unresolved_attempt("assignment-1", "2026-12-03T01:59:10Z", "t900");
    let middle = unresolved_attempt("assignment-1", "2026-12-03T01:59:20Z", "t901");
    let mut clean = prelaunch_attempt();
    clean["observed_at"] = json!("2026-12-03T01:59:30Z");
    clean["reconciliation_receipt"] = json!({
        "assignment_id":"assignment-1",
        "disposition":"verified",
        "prior_outcome":"definitive-pre-launch-failure",
        "prior_observed_at":"2026-12-03T01:59:10Z"
    });
    for attempts in [
        json!([older.clone(), middle.clone(), clean.clone()]),
        json!([clean, middle, older]),
    ] {
        let input = lab.recovery_input(attempts);
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 5, "{stderr}; {decision}");
        assert_eq!(decision["action"], "reconcile-required");
        assert_eq!(
            decision["reconciliation_assignment_ids"],
            json!(["assignment-1"])
        );
    }
}

#[test]
fn fixed_paid_route_requires_recovery_paid_authorization() {
    let lab = SelectorLab::new();
    let policy = lab.write_policy();
    let mut value: Value = serde_json::from_str(&fs::read_to_string(&policy).unwrap()).unwrap();
    value["templates"]["second"]["spend"] = json!({
        "prefer_included":false,
        "paid":{"authorization":"standing","enforcement":"estimate-only"}
    });
    fs::write(&policy, serde_json::to_string(&value).unwrap()).unwrap();
    let helpers = lab.root.join("helpers-paid.json");
    fs::write(&helpers, r#"{"build":{"template":"second"}}"#).unwrap();
    for (authorization, expected, spend) in
        [("denied", 4, Value::Null), ("standing", 0, json!("paid"))]
    {
        let input_path = lab.recovery_input(json!([prelaunch_attempt()]));
        let mut input: Value =
            serde_json::from_str(&fs::read_to_string(&input_path).unwrap()).unwrap();
        input["authority"] = json!({"paid_authorization":authorization});
        fs::write(&input_path, serde_json::to_string(&input).unwrap()).unwrap();
        let (code, decision, stderr) =
            recover_with_extra(&lab, &input_path, &["--helpers", helpers.to_str().unwrap()]);
        assert_eq!(code, expected, "{authorization}: {stderr}; {decision}");
        if expected == 0 {
            assert_eq!(decision["selected_spend_route"], spend);
        } else {
            assert!(
                decision["launch_decision"]["candidates"][0]["reasons"]
                    .as_array()
                    .unwrap()
                    .contains(&json!("paid-route-not-within-standing-authorization"))
            );
        }
    }
}

#[test]
fn reconciled_non_native_quota_label_creates_no_shared_pool_cooldown() {
    let lab = SelectorLab::new();
    let evidence_path = lab.root.join("remainder-reconciled-quota.json");
    fs::write(
        &evidence_path,
        devin_remainder_evidence("verified", "fresh", None),
    )
    .unwrap();
    let helpers = lab.root.join("helpers-reconciled-quota.json");
    fs::write(&helpers, r#"{"build":{"template":"second"}}"#).unwrap();
    let assessment = assessed_devin(&fs::read_to_string(&evidence_path).unwrap());
    let pool = assessment.pool_keys.first().unwrap();
    let mut quota = quota_attempt_with_pool(pool, "2026-12-03T03:00:00Z");
    quota["evidence_source"] = json!("terminal-prose");
    quota["launch_receipt"] = json!({"started":false,"first_message_sent":false});
    let mut reconciled = settled_partial_attempt("assignment-1", "2026-12-03T01:59:30Z");
    reconciled["worktree_changes"] = json!("confirmed-none");
    reconciled.as_object_mut().unwrap().remove("checkpoint_ref");
    reconciled.as_object_mut().unwrap().remove("candidate_head");
    reconciled["reconciliation_receipt"] = json!({
        "assignment_id":"assignment-1",
        "disposition":"verified",
        "prior_outcome":"confirmed-native-quota-refusal",
        "prior_observed_at":"2026-12-03T01:59:00Z"
    });
    let input = lab.recovery_input(json!([quota, reconciled]));
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            helpers.to_str().unwrap(),
            "--remainder-file",
            evidence_path.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 0, "{stderr}; {decision}");
    assert_ne!(decision["action"], "wait");
    assert!(
        !decision["launch_decision"]["candidates"][0]["reasons"]
            .as_array()
            .unwrap()
            .contains(&json!("route-backoff-or-reset-pending"))
    );
}

#[test]
fn store_gated_reconciliation_is_canonical_and_typed_across_input_order() {
    let lab = SelectorLab::new();
    let mut reserved = prelaunch_attempt();
    reserved["assignment_id"] = json!("assignment-reserved");
    reserved["observed_at"] = json!("2026-12-03T01:59:10Z");
    reserved["reservation_id"] = json!("rsv-earlier");
    reserved["reservation_state"] = json!("reserved");
    reserved["unused_reservation_confirmed"] = json!(true);
    let mut settled = settled_partial_attempt("assignment-next", "2026-12-03T01:59:30Z");
    settled["template"] = json!("second");
    settled["worktree_changes"] = json!("confirmed-none");
    settled.as_object_mut().unwrap().remove("checkpoint_ref");
    settled.as_object_mut().unwrap().remove("candidate_head");
    let forward = lab.recovery_input(json!([reserved.clone(), settled.clone()]));
    let reverse = lab.recovery_input(json!([settled, reserved]));
    let (forward_code, forward, forward_stderr) = lab.recover(&forward);
    let (reverse_code, reverse, reverse_stderr) = lab.recover(&reverse);
    assert_eq!(forward_code, 5, "{forward_stderr}; {forward}");
    assert_eq!(reverse_code, 5, "{reverse_stderr}; {reverse}");
    assert_eq!(forward, reverse);
    assert_eq!(forward["outcome"], "settled-worker-failure");
    assert_eq!(forward["reservation_id"], "rsv-earlier");
    assert_eq!(
        forward["reconciliation_reservations"],
        json!([{"assignment_id":"assignment-reserved","reservation_id":"rsv-earlier"}])
    );
}

#[test]
fn fixed_live_collection_uses_frozen_launch_and_skips_permanent_foreign_mapping() {
    let lab = SelectorLab::new();
    let before = lab.launch_digest("second");
    let fixture = fs::read_to_string("tests/fixtures/json-v2-complete.json")
        .unwrap()
        .replace("\"provider\":\"codex\"", "\"provider\":\"devin\"")
        .replace("\"provider\": \"codex\"", "\"provider\": \"devin\"");
    let mutating = lab.root.join("remainder-mutating");
    fs::write(
        &mutating,
        format!(
            "#!/bin/sh\necho mutation >> '{}'\ncat <<'EOF'\n{}\nEOF\n",
            lab.root.join("templates/second.md").display(),
            fixture
        ),
    )
    .unwrap();
    fs::set_permissions(&mutating, fs::Permissions::from_mode(0o755)).unwrap();
    let helpers = lab.root.join("helpers-frozen.json");
    fs::write(&helpers, r#"{"build":{"template":"second"}}"#).unwrap();
    let input = lab.recovery_input(json!([prelaunch_attempt()]));
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            helpers.to_str().unwrap(),
            "--remainder-live",
            "devin",
            "--remainder-bin",
            mutating.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 0, "{stderr}; {decision}");
    assert_eq!(
        decision["launch_decision"]["launch"]["launch_digest"],
        before
    );

    let lab = SelectorLab::new();
    let policy = lab.write_policy();
    let mut value: Value = serde_json::from_str(&fs::read_to_string(&policy).unwrap()).unwrap();
    value["templates"]["second"]["allowance"] = json!({"provider":"grok"});
    fs::write(&policy, serde_json::to_string(&value).unwrap()).unwrap();
    let calls = lab.root.join("foreign-calls");
    let stub = lab.root.join("remainder-foreign-stub");
    fs::write(
        &stub,
        format!("#!/bin/sh\necho called >> '{}'\nexit 1\n", calls.display()),
    )
    .unwrap();
    fs::set_permissions(&stub, fs::Permissions::from_mode(0o755)).unwrap();
    let helpers = lab.root.join("helpers-foreign-live.json");
    fs::write(&helpers, r#"{"build":{"template":"second"}}"#).unwrap();
    let input = lab.recovery_input(json!([prelaunch_attempt()]));
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            helpers.to_str().unwrap(),
            "--remainder-live",
            "devin",
            "--remainder-bin",
            stub.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 4, "{stderr}; {decision}");
    assert!(
        !calls.exists(),
        "permanently foreign fixed launch reached live collection"
    );
}

#[test]
fn equal_time_distinct_observations_make_receipt_target_ambiguous() {
    let lab = SelectorLab::new();
    let first = unresolved_attempt("assignment-1", "2026-12-03T01:59:10Z", "t900");
    let second = unresolved_attempt("assignment-1", "2026-12-03T01:59:10Z", "t901");
    let mut receipt = prelaunch_attempt();
    receipt["assignment_id"] = json!("assignment-1");
    receipt["observed_at"] = json!("2026-12-03T01:59:30Z");
    receipt["reconciliation_receipt"] = json!({
        "assignment_id":"assignment-1",
        "disposition":"verified",
        "prior_outcome":"definitive-pre-launch-failure",
        "prior_observed_at":"2026-12-03T01:59:10Z"
    });
    for attempts in [
        json!([first.clone(), second.clone(), receipt.clone()]),
        json!([receipt.clone(), second, first]),
    ] {
        let input = lab.recovery_input(attempts);
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 5, "{stderr}; {decision}");
        assert_eq!(
            decision["reconciliation_assignment_ids"],
            json!(["assignment-1"])
        );
    }
}

#[test]
fn duplicate_processed_receipt_preserves_intervening_unresolved_decision() {
    let lab = SelectorLab::new();
    let older = unresolved_attempt("assignment-1", "2026-12-03T01:59:10Z", "t900");
    let mut intervening_auth = unresolved_attempt("assignment-1", "2026-12-03T01:59:20Z", "t901");
    intervening_auth["outcome"] = json!("auth-or-trust-problem");
    intervening_auth["evidence_source"] = json!("native-auth-or-trust");
    intervening_auth["writer_settled"] = json!(false);
    intervening_auth["external_actions_rechecked"] = json!(false);
    let mut receipt = prelaunch_attempt();
    receipt["assignment_id"] = json!("assignment-1");
    receipt["observed_at"] = json!("2026-12-03T01:59:30Z");
    receipt["reconciliation_receipt"] = json!({
        "assignment_id":"assignment-1",
        "disposition":"verified",
        "prior_outcome":"definitive-pre-launch-failure",
        "prior_observed_at":"2026-12-03T01:59:10Z"
    });
    let single = lab.recovery_input(json!([
        older.clone(),
        intervening_auth.clone(),
        receipt.clone()
    ]));
    let duplicate = lab.recovery_input(json!([older, intervening_auth, receipt.clone(), receipt]));
    let (single_code, single, single_stderr) = lab.recover(&single);
    let (duplicate_code, duplicate, duplicate_stderr) = lab.recover(&duplicate);
    assert_eq!(single_code, 5, "{single_stderr}; {single}");
    assert_eq!(duplicate_code, 5, "{duplicate_stderr}; {duplicate}");
    assert_eq!(single, duplicate);
}

#[test]
fn fixed_facts_exhaustion_uses_spend_evaluation_instead_of_unknown_quota() {
    let lab = SelectorLab::new();
    let facts = lab.root.join("facts-exhausted.json");
    fs::write(
        &facts,
        r#"{"version":1,"templates":{"second":{"quota":"exhausted"}}}"#,
    )
    .unwrap();
    let helpers = lab.root.join("helpers-fixed-exhausted.json");
    fs::write(&helpers, r#"{"build":{"template":"second"}}"#).unwrap();
    let input = lab.recovery_input(json!([prelaunch_attempt()]));
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            helpers.to_str().unwrap(),
            "--facts",
            facts.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 4, "{stderr}; {decision}");
    let candidate = &decision["launch_decision"]["candidates"][0];
    assert_eq!(candidate["quota"], "exhausted");
    assert!(
        candidate["reasons"]
            .as_array()
            .unwrap()
            .contains(&json!("quota-exhausted")),
        "{decision}"
    );

    let policy = lab.write_policy();
    let mut value: Value = serde_json::from_str(&fs::read_to_string(&policy).unwrap()).unwrap();
    value["templates"]["second"]["spend"] = json!({
        "prefer_included":true,
        "saved_reset":{"capability":"supported","authorization":"standing"}
    });
    fs::write(&policy, serde_json::to_string(&value).unwrap()).unwrap();
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            helpers.to_str().unwrap(),
            "--facts",
            facts.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 4, "{stderr}; {decision}");
    let candidate = &decision["launch_decision"]["candidates"][0];
    assert_eq!(candidate["spend"]["route"], "saved-reset");
    assert!(
        candidate["reasons"]
            .as_array()
            .unwrap()
            .contains(&json!("saved-reset-redemption-pending")),
        "{decision}"
    );
}

#[test]
fn folded_native_quota_cooldown_still_applies_from_raw_attempt_history() {
    let mut value = input();
    value["routes"][1]["pool_keys"] = json!(["pool-a"]);
    let mut quota = json!({
        "template":"first",
        "outcome":"confirmed-native-quota-refusal",
        "observed_at":"2026-12-03T01:58:00Z",
        "writer_settled":true,
        "external_actions_rechecked":true,
        "pool_keys":["pool-a"],
        "reset_at":"2026-12-03T02:30:00Z"
    });
    quota["assignment_id"] = json!("assignment-1");
    let later = json!({
        "assignment_id":"assignment-1",
        "template":"first",
        "outcome":"settled-worker-failure",
        "observed_at":"2026-12-03T01:59:00Z",
        "writer_settled":true,
        "external_actions_rechecked":true
    });
    value["attempts"] = json!([quota, later]);
    let decision = evaluate(&value);
    assert_eq!(decision.action, RecoveryAction::Wait, "{decision:?}");
    assert_eq!(decision.wait_until.as_deref(), Some("2026-12-03T02:30:00Z"));
}

#[test]
fn fixed_live_collection_skips_static_ineligibility_but_not_argv_only() {
    let lab = SelectorLab::new();
    let fixture = fs::read_to_string("tests/fixtures/json-v2-complete.json")
        .unwrap()
        .replace("\"provider\":\"codex\"", "\"provider\":\"devin\"")
        .replace("\"provider\": \"codex\"", "\"provider\": \"devin\"");
    let stub = lab.root.join("remainder-static-stub");
    let calls = lab.root.join("remainder-static-calls");
    fs::write(
        &stub,
        format!(
            "#!/bin/sh\necho \"$@\" >> '{}'\ncat <<'EOF'\n{}\nEOF\n",
            calls.display(),
            fixture
        ),
    )
    .unwrap();
    fs::set_permissions(&stub, fs::Permissions::from_mode(0o755)).unwrap();
    let helpers = lab.root.join("helpers-static-fixed.json");
    fs::write(&helpers, r#"{"build":{"template":"second"}}"#).unwrap();
    let input = lab.recovery_input(json!([prelaunch_attempt()]));
    let common = |input: &Path, extra: &[&str]| {
        let mut args = vec![
            "--helpers",
            helpers.to_str().unwrap(),
            "--remainder-live",
            "devin",
            "--remainder-bin",
            stub.to_str().unwrap(),
        ];
        args.extend_from_slice(extra);
        recover_with_extra(&lab, input, &args)
    };
    let _ = fs::remove_file(&calls);
    let (code, _, _) = common(&input, &["--machine", "definitely-not-this-machine"]);
    assert_eq!(code, 4);
    assert!(
        !calls.exists(),
        "remote fixed machine still collected live evidence"
    );

    let mut typed: Value = serde_json::from_str(&fs::read_to_string(&input).unwrap()).unwrap();
    typed["authority"] = json!({"permission_profiles":["unrelated"],"paid_authorization":"denied"});
    fs::write(&input, serde_json::to_string(&typed).unwrap()).unwrap();
    let (code, _, _) = common(&input, &["--context", "disallowed-context"]);
    assert_eq!(code, 4);
    assert!(
        !calls.exists(),
        "disallowed fixed context still collected live evidence"
    );
    let (code, _, _) = common(&input, &[]);
    assert_eq!(code, 4);
    assert!(
        !calls.exists(),
        "disallowed fixed permission still collected live evidence"
    );
}

#[test]
fn missing_store_reconciliation_is_deterministic_across_input_order() {
    let lab = SelectorLab::new();
    let mut pre = prelaunch_attempt();
    pre["assignment_id"] = json!("a-pre");
    pre["reservation_id"] = json!("rsv-pre");
    pre["reservation_state"] = json!("reserved");
    let mut settled = settled_partial_attempt("a-settled", "2026-12-03T01:59:00Z");
    settled["reservation_id"] = json!("rsv-settled");
    settled["reservation_state"] = json!("active");
    for timestamps in [true, false] {
        let mut a = pre.clone();
        let mut b = settled.clone();
        if !timestamps {
            a.as_object_mut().unwrap().remove("observed_at");
            b.as_object_mut().unwrap().remove("observed_at");
        }
        let forward = lab.recovery_input(json!([a.clone(), b.clone()]));
        let reverse = lab.recovery_input(json!([b, a]));
        let (fc, fd, fe) = lab.recover(&forward);
        let (rc, rd, re) = lab.recover(&reverse);
        assert_eq!((fc, fd), (rc, rd), "{fe}; {re}");
        assert_eq!(fc, 5);
    }
}

#[test]
fn reservation_reconciliation_excludes_verified_released_reservation() {
    let lab = SelectorLab::new();
    let root = lab.root.join("admission-mixed-reconciliation");
    let coordination = root.join("coordination");
    fs::create_dir_all(&coordination).unwrap();
    fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
    let reserve = |assignment: &str, checkout_name: &str| {
        let checkout = root.join(checkout_name);
        git_init(&checkout);
        let mut args = admission_args(&coordination, "reserve");
        args.extend([
            "--task-id".into(),
            "task".into(),
            "--assignment-id".into(),
            assignment.into(),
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
        let (code, stdout, stderr) = run_recover(&args);
        assert_eq!(code, 0, "{stderr}");
        serde_json::from_str::<Value>(&stdout).unwrap()["reservation_id"]
            .as_str()
            .unwrap()
            .to_string()
    };
    let mismatched = reserve("assignment-other", "checkout-other");
    let released = reserve("assignment-released", "checkout-released");
    let mut release = admission_args(&coordination, "release");
    release.extend([
        "--reservation-id".into(),
        released.clone(),
        "--expect-state".into(),
        "reserved".into(),
        "--expect-assignment-id".into(),
        "assignment-released".into(),
        "--expect-role".into(),
        "build".into(),
        "--expect-template".into(),
        "first".into(),
        "--expect-task-id".into(),
        "task".into(),
    ]);
    let (code, _, stderr) = run_recover(&release);
    assert_eq!(code, 0, "{stderr}");

    let mut a1 = prelaunch_attempt();
    a1["assignment_id"] = json!("assignment-mismatch");
    a1["reservation_id"] = json!(mismatched);
    a1["reservation_state"] = json!("reserved");
    let mut a2 = prelaunch_attempt();
    a2["assignment_id"] = json!("assignment-released");
    a2["observed_at"] = json!("2026-12-03T01:59:00Z");
    a2["reservation_id"] = json!(released);
    a2["reservation_state"] = json!("released");
    a2["unused_reservation_confirmed"] = json!(true);
    let input_path = lab.recovery_input(json!([a1.clone(), a2.clone()]));
    let reverse_path = lab.recovery_input(json!([a2, a1]));
    for path in [&input_path, &reverse_path] {
        let mut typed: Value = serde_json::from_str(&fs::read_to_string(path).unwrap()).unwrap();
        typed["task_id"] = json!("task");
        fs::write(path, serde_json::to_string(&typed).unwrap()).unwrap();
    }
    let coordination_arg = coordination.to_string_lossy().into_owned();
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input_path,
        &["--coordination-dir", coordination_arg.as_str()],
    );
    let (reverse_code, reverse_decision, reverse_stderr) = recover_with_extra(
        &lab,
        &reverse_path,
        &["--coordination-dir", coordination_arg.as_str()],
    );
    assert_eq!(code, 5, "{stderr}; {decision}");
    assert_eq!(reverse_code, 5, "{reverse_stderr}; {reverse_decision}");
    assert_eq!(decision, reverse_decision);
    assert_eq!(
        decision["reconciliation_assignment_ids"],
        json!(["assignment-mismatch"])
    );
    assert_eq!(
        decision["reconciliation_reservations"]
            .as_array()
            .unwrap()
            .len(),
        1
    );
    assert_eq!(
        decision["reconciliation_reservations"][0]["assignment_id"],
        "assignment-mismatch"
    );
    assert!(decision["reservation_id"].is_string(), "{decision}");
}

#[test]
fn argv_only_fixed_recovery_ignores_unrelated_named_argv_policy_for_live_collection() {
    let lab = SelectorLab::new();
    let fixture = fs::read_to_string("tests/fixtures/json-v2-complete.json")
        .unwrap()
        .replace("\"provider\":\"codex\"", "\"provider\":\"devin\"")
        .replace("\"provider\": \"codex\"", "\"provider\": \"devin\"");
    let stub = lab.root.join("remainder-argv-stub");
    let calls = lab.root.join("remainder-argv-calls");
    fs::write(
        &stub,
        format!(
            "#!/bin/sh\necho \"$@\" >> '{}'\ncat <<'EOF'\n{}\nEOF\n",
            calls.display(),
            fixture
        ),
    )
    .unwrap();
    fs::set_permissions(&stub, fs::Permissions::from_mode(0o755)).unwrap();
    let policy = lab.write_policy();
    let mut policy_value: Value =
        serde_json::from_str(&fs::read_to_string(&policy).unwrap()).unwrap();
    policy_value["templates"]["argv"] = policy_value["templates"]["second"].clone();
    fs::write(&policy, serde_json::to_string(&policy_value).unwrap()).unwrap();
    let helpers = lab.root.join("helpers-argv-only-live.json");
    fs::write(
        &helpers,
        json!({"build":{"argv":[lab.devin(),"--permission-mode","dangerous"]}}).to_string(),
    )
    .unwrap();
    let input = lab.recovery_input(json!([prelaunch_attempt()]));
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            helpers.to_str().unwrap(),
            "--remainder-live",
            "devin",
            "--remainder-bin",
            stub.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 0, "{stderr}; {decision}");
    assert_eq!(decision["action"], "select");
    assert!(
        calls.exists(),
        "argv-only fixed helper never invoked live collection"
    );
}

#[test]
fn public_cli_native_quota_cooldown_survives_later_same_assignment_settlement() {
    let lab = SelectorLab::new();
    let evidence = devin_remainder_evidence("verified", "fresh", None);
    let assessment = assessed_devin(&evidence);
    let pool = assessment.pool_keys.first().expect("pool key").clone();
    let evidence_path = lab.root.join("remainder-native-cooldown-fold.json");
    fs::write(&evidence_path, evidence).unwrap();
    let mut quota = quota_attempt_with_pool(&pool, "2026-12-03T03:00:00Z");
    quota["observed_at"] = json!("2026-12-03T01:58:00Z");
    let mut settled = json!({
        "assignment_id":"assignment-1",
        "template":"first",
        "outcome":"settled-worker-failure",
        "evidence_source":"native-worker-failure",
        "observed_at":"2026-12-03T01:59:00Z",
        "launch_receipt":{"started":true,"first_message_sent":true},
        "worktree_changes":"confirmed-none",
        "writer_settled":true,
        "external_actions_rechecked":true
    });
    let helpers = lab.root.join("helpers-native-cooldown-fold.json");
    fs::write(&helpers, r#"{"build":{"template":"second"}}"#).unwrap();
    for reverse in [false, true] {
        for with_receipt in [false, true] {
            let mut settled_row = settled.clone();
            if with_receipt {
                settled_row["reconciliation_receipt"] = json!({
                    "assignment_id":"assignment-1",
                    "disposition":"verified",
                    "prior_outcome":"confirmed-native-quota-refusal",
                    "prior_observed_at":"2026-12-03T01:58:00Z"
                });
            }
            let rows = if reverse {
                json!([settled_row, quota.clone()])
            } else {
                json!([quota.clone(), settled_row])
            };
            let input = lab.recovery_input(rows);
            let (code, decision, stderr) = recover_with_extra(
                &lab,
                &input,
                &[
                    "--helpers",
                    helpers.to_str().unwrap(),
                    "--remainder-file",
                    evidence_path.to_str().unwrap(),
                ],
            );
            assert_eq!(
                code, 3,
                "reverse={reverse} receipt={with_receipt}: {stderr}; {decision}"
            );
            assert_eq!(decision["action"], "wait");
            assert_eq!(decision["wait_until"], "2026-12-03T03:00:00Z");
        }
    }
    settled
        .as_object_mut()
        .unwrap()
        .remove("reconciliation_receipt");
}

fn equal_time_auth_observation(first_message: Value, native_address: &str) -> Value {
    json!({
        "assignment_id":"assignment-1",
        "template":"first",
        "outcome":"auth-or-trust-problem",
        "evidence_source":"native-auth-or-trust",
        "observed_at":"2026-12-03T01:59:10Z",
        "launch_receipt":{
            "started":true,
            "first_message_sent":first_message,
            "native_address":native_address
        },
        "worktree_changes":"confirmed-none"
    })
}

fn equal_time_receipt() -> Value {
    json!({
        "assignment_id":"assignment-1",
        "disposition":"verified",
        "prior_outcome":"auth-or-trust-problem",
        "prior_observed_at":"2026-12-03T01:59:10Z"
    })
}

fn equal_time_receipt_rows(with_equal_time_receipt: bool) -> (Value, Value, Value, Value) {
    let unresolved_false = equal_time_auth_observation(json!(false), "t900");
    let mut settled = equal_time_auth_observation(json!(true), "t900");
    settled["writer_settled"] = json!(true);
    settled["external_actions_rechecked"] = json!(true);
    if with_equal_time_receipt {
        settled["reconciliation_receipt"] = equal_time_receipt();
    }
    let unresolved_unknown = equal_time_auth_observation(json!("unknown"), "t901");
    let mut later = prelaunch_attempt();
    later["observed_at"] = json!("2026-12-03T01:59:30Z");
    later["reconciliation_receipt"] = equal_time_receipt();
    (unresolved_false, settled, unresolved_unknown, later)
}

#[test]
fn equal_time_receipt_applied_once() {
    let lab = SelectorLab::new();
    let (unresolved_false, settled, unresolved_unknown, later) = equal_time_receipt_rows(false);
    for attempts in [
        json!([
            unresolved_false.clone(),
            settled.clone(),
            unresolved_unknown.clone(),
            later.clone()
        ]),
        json!([later, unresolved_unknown, settled, unresolved_false]),
    ] {
        let input = lab.recovery_input(attempts);
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 5, "{stderr}; {decision}");
        assert_eq!(
            decision["reconciliation_assignment_ids"],
            json!(["assignment-1"]),
            "{decision}"
        );
    }
}

#[test]
fn equal_time_receipt_replay() {
    let lab = SelectorLab::new();
    let (unresolved_false, settled, unresolved_unknown, later) = equal_time_receipt_rows(true);
    for attempts in [
        json!([
            unresolved_false.clone(),
            settled.clone(),
            unresolved_unknown.clone(),
            later.clone()
        ]),
        json!([later, unresolved_unknown, settled, unresolved_false]),
    ] {
        let input = lab.recovery_input(attempts);
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 5, "{stderr}; {decision}");
        assert_eq!(
            decision["reconciliation_assignment_ids"],
            json!(["assignment-1"]),
            "{decision}"
        );
    }
}

fn local_hostname() -> String {
    for program in ["/bin/hostname", "/usr/bin/hostname"] {
        if let Ok(output) = Command::new(program).output()
            && output.status.success()
        {
            let hostname = String::from_utf8_lossy(&output.stdout).trim().to_string();
            if !hostname.is_empty() {
                return hostname;
            }
        }
    }
    panic!("local hostname unavailable");
}

fn machine_live_fixture(lab: &SelectorLab) -> (PathBuf, PathBuf, Vec<String>) {
    let hostname = local_hostname();
    let policy = lab.write_policy();
    let mut policy_value: Value =
        serde_json::from_str(&fs::read_to_string(&policy).unwrap()).unwrap();
    policy_value["templates"]["second"]["machines"] = json!([hostname]);
    fs::write(&policy, serde_json::to_string(&policy_value).unwrap()).unwrap();

    let evidence = devin_remainder_evidence("verified", "fresh", None);
    let assessment = assessed_devin(&evidence);
    let account = assessment
        .account_identity
        .clone()
        .expect("verified account identity");
    let stub = lab.root.join("remainder-machine-stub");
    let calls = lab.root.join("remainder-machine-calls");
    fs::write(
        &stub,
        format!(
            "#!/bin/sh\nprintf 'called\\n' >> '{}'\ncat <<'EOF'\n{}\nEOF\n",
            calls.display(),
            evidence
        ),
    )
    .unwrap();
    fs::set_permissions(&stub, fs::Permissions::from_mode(0o755)).unwrap();
    let helpers = lab.root.join("helpers-machine-allowlisted.json");
    fs::write(&helpers, r#"{"build":{"template":"second"}}"#).unwrap();
    let input_path = lab.recovery_input(json!([prelaunch_attempt()]));
    let mut input: Value = serde_json::from_str(&fs::read_to_string(&input_path).unwrap()).unwrap();
    input["authority"] = json!({"allowed_accounts":[account]});
    fs::write(&input_path, serde_json::to_string(&input).unwrap()).unwrap();

    (
        input_path,
        calls,
        vec![
            "--helpers".into(),
            helpers.to_string_lossy().into_owned(),
            "--remainder-live".into(),
            "devin".into(),
            "--remainder-bin".into(),
            stub.to_string_lossy().into_owned(),
        ],
    )
}

fn machine_allowlisted_live_fresh(explicit_machine: bool) {
    let lab = SelectorLab::new();
    let hostname = local_hostname();
    let (input_path, calls, mut extra) = machine_live_fixture(&lab);
    if explicit_machine {
        extra.push("--machine".into());
        extra.push(hostname.clone());
    }
    let extra: Vec<&str> = extra.iter().map(String::as_str).collect();
    let (code, decision, stderr) = recover_with_extra(&lab, &input_path, &extra);
    assert_eq!(code, 0, "{stderr}; {decision}");
    assert_eq!(decision["action"], "select");
    assert_eq!(decision["selected_template"], "second");
    assert_eq!(decision["launch_decision"]["machine"], json!(hostname));
    assert_eq!(
        fs::read_to_string(&calls).unwrap().lines().count(),
        1,
        "fixed live collector call count"
    );
}

#[test]
fn machine_default_allowlisted_live_fresh() {
    machine_allowlisted_live_fresh(false);
}

#[test]
fn machine_explicit_allowlisted_live_fresh() {
    machine_allowlisted_live_fresh(true);
}

#[test]
fn omitted_and_explicit_matching_machine_decisions_are_identical_when_verified() {
    let lab = SelectorLab::new();
    let hostname = local_hostname();
    let (input_path, calls, base) = machine_live_fixture(&lab);
    let omitted: Vec<&str> = base.iter().map(String::as_str).collect();
    let mut explicit_values = base.clone();
    explicit_values.push("--machine".into());
    explicit_values.push(hostname);
    let explicit: Vec<&str> = explicit_values.iter().map(String::as_str).collect();

    let omitted_result = recover_with_extra(&lab, &input_path, &omitted);
    let explicit_result = recover_with_extra(&lab, &input_path, &explicit);
    assert_eq!(omitted_result, explicit_result);
    assert_eq!(omitted_result.0, 0, "{omitted_result:?}");
    assert_eq!(
        fs::read_to_string(&calls).unwrap().lines().count(),
        2,
        "verified omitted and explicit fixed collections"
    );
}

fn reserve_test_reservation(coordination: &Path, assignment: &str) -> String {
    let mut reserve = admission_args(coordination, "reserve");
    reserve.extend([
        "--task-id".into(),
        "task".into(),
        "--assignment-id".into(),
        assignment.into(),
        "--role".into(),
        "build".into(),
        "--template".into(),
        "first".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
    ]);
    let (code, stdout, stderr) = run_recover(&reserve);
    assert_eq!(code, 0, "{stderr}");
    serde_json::from_str::<Value>(&stdout).unwrap()["reservation_id"]
        .as_str()
        .unwrap()
        .to_string()
}

fn reconcile_test_reservation(coordination: &Path, reservation_id: &str) {
    let mut reconcile = admission_args(coordination, "reconcile");
    reconcile.extend([
        "--reservation-id".into(),
        reservation_id.into(),
        "--evidence".into(),
        "settled".into(),
    ]);
    let (code, _, stderr) = run_recover(&reconcile);
    assert_eq!(code, 0, "{stderr}");
}

fn reservation_coordination(root: &Path) -> PathBuf {
    let coordination = root.join("coordination");
    fs::create_dir_all(&coordination).unwrap();
    fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
    coordination
}

#[test]
fn store_same_assignment_wrong_reservation() {
    let lab = SelectorLab::new();
    let root = lab.root.join("same-assignment-wrong-reservation");
    let coordination = reservation_coordination(&root);
    let released = reserve_test_reservation(&coordination, "assignment-other");
    let foreign = reserve_test_reservation(&coordination, "assignment-reserved");
    reconcile_test_reservation(&coordination, &released);

    let mut partial = settled_partial_attempt("assignment-other", "2026-12-03T01:59:15Z");
    partial["reservation_id"] = json!(released);
    partial["reservation_state"] = json!("released");
    partial["unused_reservation_confirmed"] = json!(true);
    let mut clean = prelaunch_attempt();
    clean["assignment_id"] = json!("assignment-other");
    clean["observed_at"] = json!("2026-12-03T01:59:20Z");
    clean["reservation_id"] = json!(foreign.clone());
    clean["reservation_state"] = json!("reserved");
    clean["unused_reservation_confirmed"] = json!(true);
    let input = lab.recovery_input(json!([partial, clean]));
    let coordination_arg = coordination.to_string_lossy().into_owned();
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &["--coordination-dir", coordination_arg.as_str()],
    );
    assert_eq!(code, 5, "{stderr}; {decision}");
    assert!(
        decision["blockers"]
            .as_array()
            .unwrap()
            .contains(&json!("reservation-identity-mismatch")),
        "{decision}"
    );
    assert_eq!(decision["reservation_id"], json!(foreign));
    assert_eq!(
        decision["reconciliation_reservations"],
        json!([{"assignment_id":"assignment-other","reservation_id":foreign}])
    );
}

#[test]
fn verified_released_with_unresolved_launch() {
    let lab = SelectorLab::new();
    let root = lab.root.join("verified-released-unresolved-launch");
    let coordination = reservation_coordination(&root);
    let released = reserve_test_reservation(&coordination, "assignment-other");
    reconcile_test_reservation(&coordination, &released);

    let attempt = json!({
        "assignment_id":"assignment-other",
        "template":"first",
        "outcome":"ambiguous-launch",
        "evidence_source":"missing",
        "observed_at":"2026-12-03T01:59:15Z",
        "launch_receipt":{"started":"unknown","first_message_sent":"unknown"},
        "worktree_changes":"unknown",
        "reservation_id":released,
        "reservation_state":"released",
        "unused_reservation_confirmed":true,
        "writer_settled":false,
        "external_actions_rechecked":false
    });
    let input = lab.recovery_input(json!([attempt]));
    let coordination_arg = coordination.to_string_lossy().into_owned();
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &["--coordination-dir", coordination_arg.as_str()],
    );
    assert_eq!(code, 5, "{stderr}; {decision}");
    assert_eq!(
        decision["reconciliation_assignment_ids"],
        json!(["assignment-other"])
    );
    assert_eq!(decision["reservation_id"], Value::Null);
    assert_eq!(decision["reconciliation_reservations"], json!([]));
}

fn clean_settled_attempt() -> Value {
    json!({
        "assignment_id":"assignment-1",
        "template":"first",
        "outcome":"settled-worker-failure",
        "evidence_source":"native-worker-failure",
        "observed_at":"2026-12-03T01:59:40Z",
        "launch_receipt":{"started":true,"first_message_sent":true},
        "worktree_changes":"confirmed-none",
        "writer_settled":true,
        "external_actions_rechecked":true
    })
}

fn cooldown_forward_reverse_decisions(
    rows_forward: Value,
    rows_reverse: Value,
    fixed: bool,
) -> ((i32, Value), (i32, Value)) {
    let lab = SelectorLab::new();
    let evidence = devin_remainder_evidence("verified", "fresh", None);
    let evidence_path = lab.root.join("remainder-cooldown-order.json");
    fs::write(&evidence_path, evidence).unwrap();
    let forward = lab.recovery_input(rows_forward);
    let reverse = lab.recovery_input(rows_reverse);
    let mut extra = vec!["--remainder-file", evidence_path.to_str().unwrap()];
    let helpers = lab.root.join("helpers-cooldown-order.json");
    if fixed {
        fs::write(&helpers, r#"{"build":{"template":"second"}}"#).unwrap();
        extra.push("--helpers");
        extra.push(helpers.to_str().unwrap());
    }
    let (forward_code, forward, forward_stderr) = recover_with_extra(&lab, &forward, &extra);
    let (reverse_code, reverse, reverse_stderr) = recover_with_extra(&lab, &reverse, &extra);
    assert_eq!(forward_stderr, reverse_stderr);
    ((forward_code, forward), (reverse_code, reverse))
}

#[test]
fn cooldown_equal() {
    let evidence = devin_remainder_evidence("verified", "fresh", None);
    let pool = assessed_devin(&evidence)
        .pool_keys
        .first()
        .expect("pool key")
        .clone();
    let zulu = quota_attempt_with_pool(&pool, "2026-12-03T03:00:00Z");
    let offset = quota_attempt_with_pool(&pool, "2026-12-03T04:00:00+01:00");
    let settled = clean_settled_attempt();
    for fixed in [false, true] {
        let ((forward_code, forward), (reverse_code, reverse)) = cooldown_forward_reverse_decisions(
            json!([zulu.clone(), offset.clone(), settled.clone()]),
            json!([settled.clone(), offset.clone(), zulu.clone()]),
            fixed,
        );
        assert_eq!((forward_code, &forward), (reverse_code, &reverse));
        assert_eq!(forward_code, 3, "{forward}");
        assert_eq!(forward["wait_until"], "2026-12-03T03:00:00Z");
    }
}

#[test]
fn cooldown_mixed() {
    let evidence = devin_remainder_evidence("verified", "fresh", None);
    let pool = assessed_devin(&evidence)
        .pool_keys
        .first()
        .expect("pool key")
        .clone();
    let timed = quota_attempt_with_pool(&pool, "2026-12-03T03:00:00Z");
    let mut untimed = quota_attempt_with_pool(&pool, "2026-12-03T03:00:00Z");
    untimed["reset_at"] = Value::Null;
    let settled = clean_settled_attempt();
    for fixed in [false, true] {
        let ((forward_code, forward), (reverse_code, reverse)) = cooldown_forward_reverse_decisions(
            json!([timed.clone(), untimed.clone(), settled.clone()]),
            json!([settled.clone(), untimed.clone(), timed.clone()]),
            fixed,
        );
        assert_eq!((forward_code, &forward), (reverse_code, &reverse));
        assert_eq!(forward_code, 4, "{forward}");
        for candidate in forward["launch_decision"]["candidates"].as_array().unwrap() {
            let reasons = candidate["reasons"].as_array().unwrap();
            assert_eq!(
                reasons
                    .iter()
                    .filter(|reason| *reason == &json!("shared-pool-exhausted-no-reset"))
                    .count(),
                1,
                "{forward}"
            );
            assert_eq!(
                reasons
                    .iter()
                    .filter(|reason| *reason == &json!("route-backoff-or-reset-pending"))
                    .count(),
                1,
                "{forward}"
            );
        }
    }
}

#[test]
fn utc_cooldown_cli_regressions_cover_months_leap_rollover_order_and_fractions() {
    for fixed in [false, true] {
        for month in 1..=12 {
            let day = if month == 1 { 3 } else { 15 };
            let reset = format!("2027-{month:02}-{day:02}T03:00:00Z");
            let evidence = devin_remainder_evidence("verified", "fresh", None);
            let pool = assessed_devin(&evidence)
                .pool_keys
                .first()
                .expect("pool key")
                .clone();
            let quota = quota_attempt_with_pool(&pool, &reset);
            let settled = clean_settled_attempt();
            let ((forward_code, forward), (reverse_code, reverse)) =
                cooldown_forward_reverse_decisions(
                    json!([quota.clone(), settled.clone()]),
                    json!([settled, quota]),
                    fixed,
                );
            assert_eq!((forward_code, &forward), (reverse_code, &reverse));
            assert_eq!(forward_code, 3, "fixed={fixed} month={month}: {forward}");
            assert_eq!(forward["wait_until"], json!(reset), "fixed={fixed}");
        }
    }

    for (reset, expected) in [
        ("2028-02-29T12:34:56Z", "2028-02-29T12:34:56Z"),
        ("2028-03-01T00:30:00+01:00", "2028-02-29T23:30:00Z"),
        ("2027-03-01T00:15:00+01:00", "2027-02-28T23:15:00Z"),
        ("2027-01-01T00:30:00+01:00", "2026-12-31T23:30:00Z"),
        ("2027-01-15T03:00:00.1Z", "2027-01-15T03:00:00.1Z"),
        ("2027-01-15T04:00:00.100+01:00", "2027-01-15T03:00:00.1Z"),
    ] {
        for fixed in [false, true] {
            let evidence = devin_remainder_evidence("verified", "fresh", None);
            let pool = assessed_devin(&evidence)
                .pool_keys
                .first()
                .expect("pool key")
                .clone();
            let quota = quota_attempt_with_pool(&pool, reset);
            let settled = clean_settled_attempt();
            let ((forward_code, forward), (reverse_code, reverse)) =
                cooldown_forward_reverse_decisions(
                    json!([quota.clone(), settled.clone()]),
                    json!([settled, quota]),
                    fixed,
                );
            assert_eq!((forward_code, &forward), (reverse_code, &reverse));
            assert_eq!(forward_code, 3, "reset={reset} fixed={fixed}: {forward}");
            assert_eq!(forward["wait_until"], json!(expected));
        }
    }

    let mut fractional_waits = Vec::new();
    for reset in ["2027-01-15T03:00:00.1Z", "2027-01-15T04:00:00.100+01:00"] {
        for fixed in [false, true] {
            let evidence = devin_remainder_evidence("verified", "fresh", None);
            let pool = assessed_devin(&evidence)
                .pool_keys
                .first()
                .expect("pool key")
                .clone();
            let quota = quota_attempt_with_pool(&pool, reset);
            let settled = clean_settled_attempt();
            let ((forward_code, forward), (reverse_code, reverse)) =
                cooldown_forward_reverse_decisions(
                    json!([quota.clone(), settled.clone()]),
                    json!([settled, quota]),
                    fixed,
                );
            assert_eq!((forward_code, &forward), (reverse_code, &reverse));
            assert_eq!(forward_code, 3, "reset={reset} fixed={fixed}: {forward}");
            fractional_waits.push(forward["wait_until"].clone());
        }
    }
    assert!(
        fractional_waits
            .iter()
            .all(|wait| *wait == json!("2027-01-15T03:00:00.1Z")),
        "fractional spellings did not canonicalize identically: {fractional_waits:?}"
    );
}

#[test]
fn cli_rejects_timestamps_whose_normalized_utc_year_leaves_four_digits() {
    let lab = SelectorLab::new();
    for reset in ["9999-12-31T23:59:59-01:00", "0000-01-01T00:00:00+01:00"] {
        let attempt = quota_attempt_with_pool("pool-a", reset);
        let input = lab.recovery_input(json!([attempt]));
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 2, "reset={reset}: {stderr}; {decision}");
        assert!(
            stderr.contains("invalid attempt.reset_at timestamp"),
            "reset={reset}: {stderr}"
        );
    }
}

#[test]
fn ambiguous_auth_receipt_precedes_generic_auth_blocker_in_both_input_orders() {
    let lab = SelectorLab::new();
    let mut first = equal_time_auth_observation(json!("unknown"), "t900");
    first["writer_settled"] = json!(true);
    first["external_actions_rechecked"] = json!(true);
    let mut second = equal_time_auth_observation(json!(false), "t901");
    second["writer_settled"] = json!(true);
    second["external_actions_rechecked"] = json!(true);
    let mut receipt_auth = equal_time_auth_observation(json!("unknown"), "t902");
    receipt_auth["writer_settled"] = json!(true);
    receipt_auth["external_actions_rechecked"] = json!(true);
    receipt_auth["observed_at"] = json!("2026-12-03T01:59:30Z");
    receipt_auth["reconciliation_receipt"] = equal_time_receipt();
    for attempts in [
        json!([first.clone(), second.clone(), receipt_auth.clone()]),
        json!([receipt_auth, second, first]),
    ] {
        let input = lab.recovery_input(attempts);
        let (code, decision, stderr) = lab.recover(&input);
        assert_eq!(code, 5, "{stderr}; {decision}");
        assert!(
            decision["blockers"].as_array().unwrap().contains(&json!(
                "unresolved-launch-or-admission-record-requires-reconciliation"
            )),
            "{decision}"
        );
        assert!(
            !decision["blockers"]
                .as_array()
                .unwrap()
                .contains(&json!("authentication-or-trust-requires-operator")),
            "{decision}"
        );
        assert_eq!(
            decision["reconciliation_assignment_ids"],
            json!(["assignment-1"]),
            "{decision}"
        );
        assert_eq!(decision["writer_reconciliation_required"], json!(true));
    }

    let mut resolved = equal_time_auth_observation(json!(true), "t900");
    resolved["writer_settled"] = json!(true);
    resolved["external_actions_rechecked"] = json!(true);
    let input = lab.recovery_input(json!([resolved]));
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 4, "{stderr}; {decision}");
    assert!(
        decision["blockers"]
            .as_array()
            .unwrap()
            .contains(&json!("authentication-or-trust-requires-operator")),
        "{decision}"
    );
}

#[test]
fn recovery_argv_only_helper_allowance_reserve_controls_fixed_launch() {
    for with_named_argv_policy in [false, true] {
        for (amount, expected_code, expect_blocked) in [(10, 4, true), (50, 0, false)] {
            let lab = SelectorLab::new();
            if with_named_argv_policy {
                let policy = lab.write_policy();
                let mut policy_value: Value =
                    serde_json::from_str(&fs::read_to_string(&policy).unwrap()).unwrap();
                let mut argv_policy = policy_value["templates"]["first"].clone();
                argv_policy["allowance"] = json!({"windows":["daily"],"reserve_percent":80.0});
                policy_value["templates"]["argv"] = argv_policy;
                fs::write(&policy, serde_json::to_string(&policy_value).unwrap()).unwrap();
            }
            let mut evidence_value: Value =
                serde_json::from_str(&devin_remainder_evidence("verified", "fresh", None)).unwrap();
            evidence_value["windows"][0]["limits"][0]["amount"] = json!(amount);
            let evidence = lab
                .root
                .join(format!("remainder-argv-reserve-{amount}.json"));
            fs::write(&evidence, serde_json::to_string(&evidence_value).unwrap()).unwrap();
            let helpers = lab.root.join(format!("helpers-argv-reserve-{amount}.json"));
            fs::write(
                &helpers,
                format!(
                    r#"{{"build":{{"argv":["{}","--permission-mode","dangerous"],"allowance":{{"windows":["daily"],"reserve_percent":20.0}}}}}}"#,
                    lab.devin()
                ),
            )
            .unwrap();
            let input = lab.recovery_input(json!([prelaunch_attempt()]));
            let (code, decision, stderr) = recover_with_extra(
                &lab,
                &input,
                &[
                    "--helpers",
                    helpers.to_str().unwrap(),
                    "--remainder-file",
                    evidence.to_str().unwrap(),
                ],
            );
            assert_eq!(
                code, expected_code,
                "named={with_named_argv_policy} amount {amount}: {stderr}; {decision}"
            );
            let candidate = &decision["launch_decision"]["candidates"][0];
            assert_eq!(
                candidate["reasons"]
                    .as_array()
                    .unwrap()
                    .contains(&json!("allowance-reserve-blocked")),
                expect_blocked,
                "named={with_named_argv_policy} amount {amount}: {decision}"
            );
            if expected_code == 0 {
                assert_eq!(decision["action"], "select", "{decision}");
                assert_eq!(decision["selected_template"], Value::Null, "{decision}");
            }
        }
    }
}

#[test]
fn recovery_argv_only_without_allowance_ignores_named_argv_policy() {
    let lab = SelectorLab::new();
    let policy = lab.write_policy();
    let mut policy_value: Value =
        serde_json::from_str(&fs::read_to_string(&policy).unwrap()).unwrap();
    let mut argv_policy = policy_value["templates"]["first"].clone();
    argv_policy["allowance"] = json!({"windows":["daily"],"reserve_percent":20.0});
    policy_value["templates"]["argv"] = argv_policy;
    fs::write(&policy, serde_json::to_string(&policy_value).unwrap()).unwrap();

    let mut evidence_value: Value =
        serde_json::from_str(&devin_remainder_evidence("verified", "fresh", None)).unwrap();
    evidence_value["windows"][0]["limits"][0]["amount"] = json!(10);
    let evidence = lab.root.join("remainder-argv-unrelated-policy.json");
    fs::write(&evidence, serde_json::to_string(&evidence_value).unwrap()).unwrap();
    let helpers = lab.root.join("helpers-argv-unrelated-policy.json");
    fs::write(
        &helpers,
        format!(
            r#"{{"build":{{"argv":["{}","--permission-mode","dangerous"]}}}}"#,
            lab.devin()
        ),
    )
    .unwrap();
    let input = lab.recovery_input(json!([prelaunch_attempt()]));
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            helpers.to_str().unwrap(),
            "--remainder-file",
            evidence.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 0, "{stderr}; {decision}");
    assert_eq!(decision["action"], "select");
    assert!(
        !decision["launch_decision"]["candidates"][0]["reasons"]
            .as_array()
            .unwrap()
            .contains(&json!("allowance-reserve-blocked")),
        "{decision}"
    );
}

#[test]
fn helper_allowance_is_rejected_outside_argv_only_or_when_malformed() {
    for (label, entry) in [
        (
            "auto",
            r#"{"auto":true,"allowance":{"reserve_percent":20.0}}"#,
        ),
        (
            "named-template",
            r#"{"template":"second","allowance":{"reserve_percent":20.0}}"#,
        ),
        (
            "unknown-field",
            r#"{"argv":["/bin/devin"],"allowance":{"bogus":true}}"#,
        ),
        (
            "wrong-type",
            r#"{"argv":["/bin/devin"],"allowance":{"reserve_percent":"20"}}"#,
        ),
        ("array-empty", r#"{"argv":["/bin/devin"],"allowance":[]}"#),
        (
            "array-positional",
            r#"{"argv":["/bin/devin"],"allowance":[null,null,null,["daily"],20,null]}"#,
        ),
    ] {
        let lab = SelectorLab::new();
        let helpers = lab
            .root
            .join(format!("helpers-invalid-allowance-{label}.json"));
        fs::write(&helpers, format!(r#"{{"build":{entry}}}"#)).unwrap();
        let input = lab.recovery_input(json!([prelaunch_attempt()]));
        let (code, _, stderr) =
            recover_with_extra(&lab, &input, &["--helpers", helpers.to_str().unwrap()]);
        assert_eq!(code, 2, "{label}: {stderr}");
        assert!(stderr.contains("helpers.json"), "{label}: {stderr}");
    }
}

#[test]
fn recovery_explicit_pin_ignores_lower_precedence_helpers_for_authorized_fallback() {
    for (label, helpers_text) in [
        (
            "conflicting",
            r#"{"build":{"template":"first"}}"#.to_string(),
        ),
        (
            "malformed-entry",
            r#"{"build":{"template":"../bad"}}"#.to_string(),
        ),
        ("malformed-json", "not json".to_string()),
    ] {
        let lab = SelectorLab::new();
        lab.write_template("third", "Third body.\n");
        let first = lab.launch_digest("first");
        let second = lab.launch_digest("second");
        let third = lab.launch_digest("third");
        let devin = lab.devin();
        let policy = lab.root.join(format!("policy-three-{label}.json"));
        fs::write(
            &policy,
            format!(
                r#"{{"version":1,"templates":{{"first":{{"quality":1,"approved":{{"executable":"{devin}","permission":"permission-mode=dangerous","effective_permission":"permission-mode=dangerous","permission_posture":"requested","launch_digest":"{first}"}}}},"second":{{"quality":1,"approved":{{"executable":"{devin}","permission":"permission-mode=dangerous","effective_permission":"permission-mode=dangerous","permission_posture":"requested","launch_digest":"{second}"}}}},"third":{{"quality":1,"approved":{{"executable":"{devin}","permission":"permission-mode=dangerous","effective_permission":"permission-mode=dangerous","permission_posture":"requested","launch_digest":"{third}"}}}}}},"roles":{{"build":{{"preference":["first","second","third"]}}}}}}"#
            ),
        )
        .unwrap();
        let helpers = lab
            .root
            .join(format!("helpers-lower-precedence-{label}.json"));
        fs::write(&helpers, helpers_text).unwrap();

        let ordinary = Command::new(env!("CARGO_BIN_EXE_sum-route"))
            .args([
                "select",
                "--role",
                "build",
                "--pin",
                "second",
                "--helpers",
                helpers.to_str().unwrap(),
                "--templates-dir",
                lab.root.join("templates").to_str().unwrap(),
            ])
            .output()
            .unwrap();
        assert_eq!(ordinary.status.code(), Some(0), "{label}: {ordinary:?}");

        let mut attempt = prelaunch_attempt();
        attempt["template"] = json!("second");
        let input_path = lab.recovery_input(json!([attempt]));
        let mut input_value: Value =
            serde_json::from_str(&fs::read_to_string(&input_path).unwrap()).unwrap();
        input_value["pin"] = json!({"template":"second","authorized_fallbacks":["third"]});
        fs::write(&input_path, serde_json::to_string(&input_value).unwrap()).unwrap();
        let args = vec![
            "recover".to_string(),
            "--input".into(),
            input_path.to_string_lossy().into_owned(),
            "--role".into(),
            "build".into(),
            "--policy".into(),
            policy.to_string_lossy().into_owned(),
            "--templates-dir".into(),
            lab.root.join("templates").to_string_lossy().into_owned(),
            "--pin".into(),
            "second".into(),
            "--helpers".into(),
            helpers.to_string_lossy().into_owned(),
        ];
        let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
            .args(&args)
            .output()
            .unwrap();
        let stdout = String::from_utf8(output.stdout).unwrap();
        let stderr = String::from_utf8(output.stderr).unwrap();
        assert_eq!(output.status.code(), Some(0), "{label}: {stderr}; {stdout}");
        let decision: Value = serde_json::from_str(&stdout).unwrap();
        assert_eq!(
            decision["selected_template"], "third",
            "{label}: {decision}"
        );
        assert_eq!(decision["permission_boundary"]["pin_preserved"], true);
    }
}

#[test]
fn recovery_pin_conflicts_still_fail_closed() {
    let lab = SelectorLab::new();
    let input_path = lab.recovery_input(json!([prelaunch_attempt()]));
    let mut input_value: Value =
        serde_json::from_str(&fs::read_to_string(&input_path).unwrap()).unwrap();
    input_value["pin"] = json!({"template":"first","authorized_fallbacks":[]});
    fs::write(&input_path, serde_json::to_string(&input_value).unwrap()).unwrap();
    let (code, _, stderr) = recover_with_extra(&lab, &input_path, &["--pin", "second"]);
    assert_eq!(code, 2, "{stderr}");
    assert!(stderr.contains("conflicting recovery pins"), "{stderr}");

    let lab = SelectorLab::new();
    let input_path = lab.recovery_input(json!([prelaunch_attempt()]));
    let mut input_value: Value =
        serde_json::from_str(&fs::read_to_string(&input_path).unwrap()).unwrap();
    input_value["pin"] = json!({"template":"second","authorized_fallbacks":[]});
    fs::write(&input_path, serde_json::to_string(&input_value).unwrap()).unwrap();
    let helpers = lab.root.join("helpers-conflicting-pin.json");
    fs::write(&helpers, r#"{"build":{"template":"first"}}"#).unwrap();
    let (code, _, stderr) =
        recover_with_extra(&lab, &input_path, &["--helpers", helpers.to_str().unwrap()]);
    assert_eq!(code, 2, "{stderr}");
    assert!(stderr.contains("conflicting recovery pins"), "{stderr}");
}

fn write_home_template(lab: &SelectorLab, name: &str, home: &str) {
    fs::write(
        lab.root.join("templates").join(format!("{name}.md")),
        format!(
            "---\ncommand: '/usr/bin/env' 'DEVIN_HOME={home}' '{}' '--permission-mode' 'dangerous'\nsubmit: enter\n---\n{home} body.\n",
            lab.devin()
        ),
    )
    .unwrap();
}

fn write_three_home_policy(lab: &SelectorLab) {
    for (name, home) in [
        ("first", "/tmp/sum-home-first"),
        ("second", "/tmp/sum-home-second"),
        ("third", "/tmp/sum-home-third"),
    ] {
        write_home_template(lab, name, home);
    }
    let first = lab.launch_digest("first");
    let second = lab.launch_digest("second");
    let third = lab.launch_digest("third");
    let devin = lab.devin();
    fs::write(
        lab.root.join("policy.json"),
        format!(
            r#"{{"version":1,"templates":{{"first":{{"quality":1,"approved":{{"executable":"{devin}","env_wrapper":"/usr/bin/env","permission":"permission-mode=dangerous","effective_permission":"permission-mode=dangerous","permission_posture":"requested","launch_digest":"{first}"}}}},"second":{{"quality":1,"approved":{{"executable":"{devin}","env_wrapper":"/usr/bin/env","permission":"permission-mode=dangerous","effective_permission":"permission-mode=dangerous","permission_posture":"requested","launch_digest":"{second}"}}}},"third":{{"quality":1,"approved":{{"executable":"{devin}","env_wrapper":"/usr/bin/env","permission":"permission-mode=dangerous","effective_permission":"permission-mode=dangerous","permission_posture":"requested","launch_digest":"{third}"}}}}}},"roles":{{"build":{{"preference":["first","second","third"]}}}}}}"#
        ),
    )
    .unwrap();
}

fn write_calling_remainder_stub(lab: &SelectorLab, name: &str) -> (PathBuf, PathBuf) {
    let calls = lab.root.join(format!("{name}-calls"));
    let stub = lab.root.join(name);
    let evidence = devin_remainder_evidence("verified", "fresh", None);
    fs::write(
        &stub,
        format!(
            "#!/bin/sh\nprintf '%s\\n' \"${{DEVIN_HOME:-unset}}\" >> '{}'\ncat <<'EOF'\n{evidence}\nEOF\n",
            calls.display()
        ),
    )
    .unwrap();
    fs::set_permissions(&stub, fs::Permissions::from_mode(0o755)).unwrap();
    (stub, calls)
}

#[test]
fn recovery_frozen_copy_of_helper_pin_preserves_helper_argv_validation() {
    let lab = SelectorLab::new();
    let helpers = lab.root.join("helpers-frozen-pin.json");
    fs::write(
        &helpers,
        format!(
            r#"{{"build":{{"template":"second","argv":["{}","--permission-mode","normal"]}}}}"#,
            lab.devin()
        ),
    )
    .unwrap();
    let input_path = lab.recovery_input(json!([prelaunch_attempt()]));
    let mut input_value: Value =
        serde_json::from_str(&fs::read_to_string(&input_path).unwrap()).unwrap();
    input_value["pin"] = json!({"template":"second","authorized_fallbacks":[]});
    fs::write(&input_path, serde_json::to_string(&input_value).unwrap()).unwrap();
    let (stub, calls) = write_calling_remainder_stub(&lab, "remainder-frozen-helper-pin");
    let extra = [
        "--helpers",
        helpers.to_str().unwrap(),
        "--remainder-live",
        "devin",
        "--remainder-bin",
        stub.to_str().unwrap(),
    ];
    let (code, decision, stderr) = recover_with_extra(&lab, &input_path, &extra);
    assert_eq!(code, 4, "{stderr}; {decision}");
    assert_eq!(decision["launch_decision"]["source"], "helpers-pin");
    assert!(
        decision["launch_decision"]["reasons"]
            .as_array()
            .unwrap()
            .contains(&json!("helpers-argv-mismatch")),
        "{decision}"
    );
    assert!(!calls.exists(), "mismatched helper reached live collection");

    let mut explicit = extra.to_vec();
    explicit.extend(["--pin", "second"]);
    let (code, decision, stderr) = recover_with_extra(&lab, &input_path, &explicit);
    assert_eq!(code, 0, "{stderr}; {decision}");
    assert_eq!(decision["selected_template"], "second");
    assert_eq!(decision["launch_decision"]["source"], "user-pin");
}

#[test]
fn recovery_live_collection_waits_for_deterministic_fallback_filtering() {
    let lab = SelectorLab::new();
    write_three_home_policy(&lab);
    let mut attempt = prelaunch_attempt();
    attempt["template"] = json!("second");
    let input_path = lab.recovery_input(json!([attempt]));
    let mut input_value: Value =
        serde_json::from_str(&fs::read_to_string(&input_path).unwrap()).unwrap();
    input_value["pin"] = json!({"template":"second","authorized_fallbacks":["third"]});
    fs::write(&input_path, serde_json::to_string(&input_value).unwrap()).unwrap();
    let (stub, calls) = write_calling_remainder_stub(&lab, "remainder-filtered-fallback");
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input_path,
        &[
            "--remainder-live",
            "devin",
            "--remainder-bin",
            stub.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 0, "{stderr}; {decision}");
    assert_eq!(decision["selected_template"], "third", "{decision}");
    assert_eq!(
        fs::read_to_string(&calls).unwrap(),
        "/tmp/sum-home-third\n",
        "collector contexts"
    );
}

#[test]
fn recovery_permission_exclusions_prevent_all_live_collection() {
    let lab = SelectorLab::new();
    write_three_home_policy(&lab);
    let input_path = lab.recovery_input(json!([prelaunch_attempt()]));
    let mut input_value: Value =
        serde_json::from_str(&fs::read_to_string(&input_path).unwrap()).unwrap();
    input_value["authority"] = json!({"permission_profiles":["permission-mode=normal"]});
    fs::write(&input_path, serde_json::to_string(&input_value).unwrap()).unwrap();
    let (stub, calls) = write_calling_remainder_stub(&lab, "remainder-permission-excluded");
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input_path,
        &[
            "--remainder-live",
            "devin",
            "--remainder-bin",
            stub.to_str().unwrap(),
        ],
    );
    assert_eq!(code, 4, "{stderr}; {decision}");
    assert_eq!(decision["action"], "blocked", "{decision}");
    assert!(!calls.exists(), "excluded routes reached live collection");
}

fn duplicate_receipt_case(receipt: Option<Value>, second_observed_at: &str) -> Vec<Value> {
    let first = json!({
        "assignment_id":"attempt-b",
        "template":"first",
        "outcome":"ambiguous-launch",
        "evidence_source":"missing",
        "observed_at":"2026-12-03T01:58:00Z",
        "worktree_changes":"confirmed-none"
    });
    let mut second = json!({
        "assignment_id":"attempt-b",
        "template":"first",
        "outcome":"ambiguous-launch",
        "evidence_source":"missing",
        "observed_at":second_observed_at,
        "worktree_changes":"confirmed-none"
    });
    if let Some(receipt) = receipt {
        second["launch_receipt"] = receipt;
    }
    let settlement = json!({
        "assignment_id":"attempt-b",
        "template":"first",
        "outcome":"settled-worker-failure",
        "evidence_source":"native-worker-failure",
        "observed_at":"2026-12-03T01:59:00Z",
        "worktree_changes":"partial-work",
        "launch_receipt":{"started":true,"first_message_sent":true},
        "writer_settled":true,
        "external_actions_rechecked":true,
        "checkpoint_ref":"checkpoint-b",
        "candidate_head":"2222222",
        "reconciliation_receipt":{
            "assignment_id":"attempt-b",
            "disposition":"verified",
            "prior_outcome":"ambiguous-launch",
            "prior_observed_at":"2026-12-03T01:58:00Z"
        }
    });
    vec![first, second, settlement]
}

fn run_duplicate_case(lab: &SelectorLab, rows: Vec<Value>) -> (i32, Value, String) {
    let input = lab.recovery_input(json!(rows));
    lab.recover(&input)
}

fn run_duplicate_case_both_orders(
    lab: &SelectorLab,
    rows: Vec<Value>,
) -> ((i32, Value, String), (i32, Value, String)) {
    let mut reversed = rows.clone();
    reversed.reverse();
    (
        run_duplicate_case(lab, rows),
        run_duplicate_case(lab, reversed),
    )
}

#[test]
fn empty_and_opaque_only_launch_receipts_are_absent_in_both_input_orders() {
    for receipt in [
        None,
        Some(json!({})),
        Some(json!({"producer_note":"opaque"})),
    ] {
        let lab = SelectorLab::new();
        let rows = duplicate_receipt_case(receipt, "2026-12-03T01:58:00Z");
        let ((forward_code, forward, forward_stderr), (reverse_code, reverse, reverse_stderr)) =
            run_duplicate_case_both_orders(&lab, rows);
        assert_eq!(forward_code, 0, "{forward_stderr}; {forward}");
        assert_eq!(reverse_code, 0, "{reverse_stderr}; {reverse}");
        assert_eq!(forward["action"], "select");
        assert_eq!(reverse["action"], "select");
        assert_eq!(forward, reverse);
    }
}

#[test]
fn typed_launch_receipt_fields_remain_material_in_both_input_orders() {
    for receipt in [
        json!({"native_address":"t-synthetic"}),
        json!({"started":"unknown","first_message_sent":"unknown"}),
    ] {
        let lab = SelectorLab::new();
        let rows = duplicate_receipt_case(Some(receipt), "2026-12-03T01:58:00Z");
        let ((forward_code, forward, forward_stderr), (reverse_code, reverse, reverse_stderr)) =
            run_duplicate_case_both_orders(&lab, rows);
        assert_eq!(forward_code, 5, "{forward_stderr}; {forward}");
        assert_eq!(reverse_code, 5, "{reverse_stderr}; {reverse}");
        assert_eq!(forward["action"], "reconcile-required");
        assert_eq!(reverse["action"], "reconcile-required");
    }
}

fn settled_partial_observation(checkpoint: &str, head: &str, evidence: Option<&str>) -> Value {
    let mut attempt = json!({
        "assignment_id":"attempt-b",
        "template":"first",
        "outcome":"settled-worker-failure",
        "evidence_source":"native-worker-failure",
        "observed_at":"2026-12-03T01:59:00Z",
        "worktree_changes":"partial-work",
        "launch_receipt":{"started":true,"first_message_sent":true},
        "writer_settled":true,
        "external_actions_rechecked":true,
        "checkpoint_ref":checkpoint,
        "candidate_head":head
    });
    if let Some(evidence) = evidence {
        attempt["evidence"] = json!(evidence);
    }
    attempt
}

fn run_attempts_both_orders(
    lab: &SelectorLab,
    attempts: Vec<Value>,
) -> ((i32, Value, String), (i32, Value, String)) {
    let mut reversed = attempts.clone();
    reversed.reverse();
    let forward_input = lab.recovery_input(json!(attempts));
    let reverse_input = lab.recovery_input(json!(reversed));
    (lab.recover(&forward_input), lab.recover(&reverse_input))
}

#[test]
fn legacy_evidence_label_does_not_change_equal_time_partial_handoff() {
    for label_on_second in [false, true] {
        let lab = SelectorLab::new();
        let first = settled_partial_observation("checkpoint-a", "1111111", None);
        let second = settled_partial_observation(
            "checkpoint-b",
            "2222222",
            label_on_second.then_some("diagnostic-reference-only"),
        );
        let ((forward_code, forward, forward_stderr), (reverse_code, reverse, reverse_stderr)) =
            run_attempts_both_orders(&lab, vec![first, second]);
        assert_eq!(forward_code, 0, "{forward_stderr}; {forward}");
        assert_eq!(reverse_code, 0, "{reverse_stderr}; {reverse}");
        for decision in [&forward, &reverse] {
            assert_eq!(decision["action"], "select");
            assert_eq!(decision["handoff"]["checkpoint_ref"], "checkpoint-b");
            assert_eq!(decision["handoff"]["preserved_candidate_head"], "2222222");
        }
    }
}

#[test]
fn legacy_evidence_label_on_partial_observation_does_not_erase_clean_observation() {
    let lab = SelectorLab::new();
    let clean = json!({
        "assignment_id":"attempt-b",
        "template":"first",
        "outcome":"settled-worker-failure",
        "evidence_source":"native-worker-failure",
        "observed_at":"2026-12-03T01:59:00Z",
        "worktree_changes":"confirmed-none",
        "launch_receipt":{"started":true,"first_message_sent":true},
        "writer_settled":true,
        "external_actions_rechecked":true
    });
    let partial =
        settled_partial_observation("checkpoint-b", "2222222", Some("diagnostic-reference-only"));
    let ((forward_code, forward, forward_stderr), (reverse_code, reverse, reverse_stderr)) =
        run_attempts_both_orders(&lab, vec![clean, partial]);
    assert_eq!(forward_code, 0, "{forward_stderr}; {forward}");
    assert_eq!(reverse_code, 0, "{reverse_stderr}; {reverse}");
    assert_eq!(forward["action"], "select");
    assert_eq!(reverse["action"], "select");
}

#[test]
fn equivalent_timestamp_spellings_have_one_chronological_order_in_both_input_orders() {
    for spellings in [
        ("2026-12-03T01:59:00Z", "2026-12-03T01:59:00Z"),
        ("2026-12-03T02:59:00+01:00", "2026-12-03T01:59:00Z"),
        ("2026-12-03T01:59:00.000Z", "2026-12-03T02:59:00.000+01:00"),
    ] {
        let lab = SelectorLab::new();
        let mut first = settled_partial_observation("checkpoint-a", "1111111", None);
        first["observed_at"] = json!(spellings.0);
        let mut second = settled_partial_observation("checkpoint-b", "2222222", None);
        second["observed_at"] = json!(spellings.1);
        let ((forward_code, forward, forward_stderr), (reverse_code, reverse, reverse_stderr)) =
            run_attempts_both_orders(&lab, vec![first, second]);
        assert_eq!(forward_code, 0, "{forward_stderr}; {forward}");
        assert_eq!(reverse_code, 0, "{reverse_stderr}; {reverse}");
        for decision in [&forward, &reverse] {
            assert_eq!(decision["handoff"]["checkpoint_ref"], "checkpoint-b");
            assert_eq!(decision["handoff"]["preserved_candidate_head"], "2222222");
        }
        assert_eq!(forward, reverse);
    }
}

#[test]
fn equivalent_timestamp_spellings_match_duplicate_targets_but_distinct_instants_do_not() {
    for (second_observed_at, expected_code, expected_action) in [
        ("2026-12-03T02:58:00+01:00", 0, "select"),
        ("2026-12-03T01:58:00.000Z", 0, "select"),
        ("2026-12-03T01:58:00.001Z", 5, "reconcile-required"),
    ] {
        let lab = SelectorLab::new();
        let rows = duplicate_receipt_case(None, second_observed_at);
        let ((forward_code, forward, forward_stderr), (reverse_code, reverse, reverse_stderr)) =
            run_duplicate_case_both_orders(&lab, rows);
        assert_eq!(forward_code, expected_code, "{forward_stderr}; {forward}");
        assert_eq!(reverse_code, expected_code, "{reverse_stderr}; {reverse}");
        assert_eq!(forward["action"], expected_action);
        assert_eq!(reverse["action"], expected_action);
    }
}

#[test]
fn equivalent_reset_and_retry_spellings_match_but_distinct_instants_do_not() {
    for (second_reset, second_retry, expected_code, expected_action) in [
        (
            "2026-12-03T03:00:00+01:00",
            "2026-12-03T02:05:00.000Z",
            0,
            "select",
        ),
        (
            "2026-12-03T02:00:00.001Z",
            "2026-12-03T02:05:00Z",
            5,
            "reconcile-required",
        ),
        (
            "2026-12-03T02:00:00Z",
            "2026-12-03T02:05:00.001Z",
            5,
            "reconcile-required",
        ),
    ] {
        let lab = SelectorLab::new();
        let mut rows = duplicate_receipt_case(None, "2026-12-03T01:58:00Z");
        rows[0]["reset_at"] = json!("2026-12-03T02:00:00Z");
        rows[0]["retry_at"] = json!("2026-12-03T02:05:00Z");
        rows[1]["reset_at"] = json!(second_reset);
        rows[1]["retry_at"] = json!(second_retry);
        let ((forward_code, forward, forward_stderr), (reverse_code, reverse, reverse_stderr)) =
            run_duplicate_case_both_orders(&lab, rows);
        assert_eq!(forward_code, expected_code, "{forward_stderr}; {forward}");
        assert_eq!(reverse_code, expected_code, "{reverse_stderr}; {reverse}");
        assert_eq!(forward["action"], expected_action);
        assert_eq!(reverse["action"], expected_action);
    }
}

#[test]
fn equivalent_receipt_target_spellings_do_not_change_tie_break_order() {
    for spellings in [
        ("2026-12-03T01:58:00Z", "2026-12-03T02:58:00+01:00"),
        ("2026-12-03T02:58:00+01:00", "2026-12-03T01:58:00.000Z"),
    ] {
        let lab = SelectorLab::new();
        let ambiguous = json!({
            "assignment_id":"attempt-b",
            "template":"first",
            "outcome":"ambiguous-launch",
            "evidence_source":"missing",
            "observed_at":"2026-12-03T01:58:00Z",
            "worktree_changes":"confirmed-none"
        });
        let mut first = settled_partial_observation("checkpoint-a", "1111111", None);
        let mut second = settled_partial_observation("checkpoint-b", "2222222", None);
        for (attempt, prior_observed_at) in [(&mut first, spellings.0), (&mut second, spellings.1)]
        {
            attempt["reconciliation_receipt"] = json!({
                "assignment_id":"attempt-b",
                "disposition":"verified",
                "prior_outcome":"ambiguous-launch",
                "prior_observed_at":prior_observed_at
            });
        }
        let ((forward_code, forward, forward_stderr), (reverse_code, reverse, reverse_stderr)) =
            run_attempts_both_orders(&lab, vec![ambiguous, first, second]);
        assert_eq!(forward_code, 0, "{forward_stderr}; {forward}");
        assert_eq!(reverse_code, 0, "{reverse_stderr}; {reverse}");
        for decision in [&forward, &reverse] {
            assert_eq!(decision["action"], "select");
            assert_eq!(decision["handoff"]["checkpoint_ref"], "checkpoint-b");
            assert_eq!(decision["handoff"]["preserved_candidate_head"], "2222222");
        }
        assert_eq!(forward, reverse);
    }
}

fn post_launch_duplicate_rows(outcome: &str, receipt: Option<Value>) -> Vec<Value> {
    let source = if outcome == "confirmed-native-quota-refusal" {
        "native-provider-refusal"
    } else {
        "native-worker-failure"
    };
    let first = json!({
        "assignment_id":"attempt-receipt",
        "template":"first",
        "outcome":outcome,
        "evidence_source":source,
        "observed_at":"2026-12-03T01:58:00Z",
        "worktree_changes":"confirmed-none",
        "writer_settled":true,
        "external_actions_rechecked":true
    });
    let mut second = first.clone();
    if let Some(receipt) = receipt {
        second["launch_receipt"] = receipt;
    }
    vec![first, second]
}

#[test]
fn invalid_or_orphan_reconciliation_receipts_fail_closed_in_both_input_orders() {
    for (assignment_id, disposition, prior_observed_at) in [
        ("attempt-b", "unverified", "2026-12-03T01:59:00Z"),
        ("different-assignment", "verified", "2026-12-03T01:59:00Z"),
        ("attempt-b", "verified", "2026-12-03T01:58:00Z"),
    ] {
        let lab = SelectorLab::new();
        let first = settled_partial_observation("checkpoint-a", "1111111", None);
        let mut second = settled_partial_observation("checkpoint-b", "2222222", None);
        second["reconciliation_receipt"] = json!({
            "assignment_id":assignment_id,
            "disposition":disposition,
            "prior_outcome":"settled-worker-failure",
            "prior_observed_at":prior_observed_at
        });
        let ((forward_code, forward, forward_stderr), (reverse_code, reverse, reverse_stderr)) =
            run_attempts_both_orders(&lab, vec![first, second]);
        assert_eq!(forward_code, 2, "{forward_stderr}; {forward}");
        assert_eq!(reverse_code, 2, "{reverse_stderr}; {reverse}");
        assert!(
            forward_stderr.contains("contradicts-unresolved-history"),
            "{forward_stderr}"
        );
        assert!(
            reverse_stderr.contains("contradicts-unresolved-history"),
            "{reverse_stderr}"
        );
    }
}

#[test]
fn processed_receipt_copied_to_another_assignment_fails_closed_in_both_input_orders() {
    let lab = SelectorLab::new();
    let target = leap_ambiguous("2016-12-31T23:59:60Z");
    let matched = leap_settlement("2016-12-31T23:59:60Z");
    let mut foreign = matched.clone();
    foreign["assignment_id"] = json!("attempt-c");
    foreign["observed_at"] = json!("2017-01-01T00:00:02Z");
    foreign["checkpoint_ref"] = json!("checkpoint-c");
    foreign["candidate_head"] = json!("3333333");
    let ((forward_code, forward, forward_stderr), (reverse_code, reverse, reverse_stderr)) =
        run_attempts_both_orders(&lab, vec![target, matched, foreign]);
    assert_eq!(forward_code, 2, "{forward_stderr}; {forward}");
    assert_eq!(reverse_code, 2, "{reverse_stderr}; {reverse}");
    assert!(
        forward_stderr.contains("contradicts-unresolved-history"),
        "{forward_stderr}"
    );
    assert!(
        reverse_stderr.contains("contradicts-unresolved-history"),
        "{reverse_stderr}"
    );
}

#[test]
fn genuine_same_assignment_receipt_replay_is_byte_identical_in_both_input_orders() {
    let lab = SelectorLab::new();
    let target = leap_ambiguous("2016-12-31T23:59:60Z");
    let matched = leap_settlement("2016-12-31T23:59:60Z");
    for reverse in [false, true] {
        let mut single_rows = vec![target.clone(), matched.clone()];
        let mut replay_rows = vec![target.clone(), matched.clone(), matched.clone()];
        if reverse {
            single_rows.reverse();
            replay_rows.reverse();
        }
        let single_input = lab.recovery_input(json!(single_rows));
        let replay_input = lab.recovery_input(json!(replay_rows));
        let (single_code, single_stdout, single_stderr) = lab.recover_raw(&single_input);
        let (replay_code, replay_stdout, replay_stderr) = lab.recover_raw(&replay_input);
        assert_eq!(
            single_code, 0,
            "reverse={reverse} {single_stderr}; {single_stdout}"
        );
        assert_eq!(
            replay_code, 0,
            "reverse={reverse} {replay_stderr}; {replay_stdout}"
        );
        assert_eq!(replay_stdout, single_stdout, "reverse={reverse}");
        assert_eq!(replay_stderr, single_stderr, "reverse={reverse}");
    }
}

fn partial_then_clean_rows(receipt: Option<Value>) -> Vec<Value> {
    let mut partial = settled_partial_observation("checkpoint-a", "1111111", None);
    partial["observed_at"] = json!("2017-01-01T00:00:01Z");
    let mut clean = json!({
        "assignment_id":"attempt-b",
        "template":"first",
        "outcome":"settled-worker-failure",
        "evidence_source":"native-worker-failure",
        "observed_at":"2017-01-01T00:00:02Z",
        "worktree_changes":"confirmed-none",
        "launch_receipt":{"started":true,"first_message_sent":true},
        "writer_settled":true,
        "external_actions_rechecked":true
    });
    if let Some(receipt) = receipt {
        clean["reconciliation_receipt"] = receipt;
    }
    vec![partial, clean]
}

#[test]
fn invalid_or_orphan_receipt_precedes_partial_erasure_gate_in_both_input_orders() {
    for receipt in [
        json!({
            "assignment_id":"attempt-b",
            "disposition":"verified",
            "prior_observed_at":"2017-01-01T00:00:01Z"
        }),
        json!({
            "assignment_id":"attempt-b",
            "disposition":"unverified",
            "prior_outcome":"settled-worker-failure",
            "prior_observed_at":"2017-01-01T00:00:01Z"
        }),
        json!({
            "assignment_id":"different-assignment",
            "disposition":"verified",
            "prior_outcome":"settled-worker-failure",
            "prior_observed_at":"2017-01-01T00:00:01Z"
        }),
        json!({
            "assignment_id":"attempt-b",
            "disposition":"verified",
            "prior_outcome":"settled-worker-failure",
            "prior_observed_at":"2017-01-01T00:00:00Z"
        }),
    ] {
        let lab = SelectorLab::new();
        let rows = partial_then_clean_rows(Some(receipt));
        let ((forward_code, forward, forward_stderr), (reverse_code, reverse, reverse_stderr)) =
            run_attempts_both_orders(&lab, rows);
        assert_eq!(forward_code, 2, "{forward_stderr}; {forward}");
        assert_eq!(reverse_code, 2, "{reverse_stderr}; {reverse}");
        assert!(
            forward_stderr.contains("contradicts-unresolved-history"),
            "{forward_stderr}"
        );
        assert!(
            reverse_stderr.contains("contradicts-unresolved-history"),
            "{reverse_stderr}"
        );
    }
}

#[test]
fn receipt_free_and_validly_targeted_mismatches_keep_partial_erasure_gate() {
    let lab = SelectorLab::new();
    let ((forward_code, forward, forward_stderr), (reverse_code, reverse, reverse_stderr)) =
        run_attempts_both_orders(&lab, partial_then_clean_rows(None));
    for (code, decision, stderr) in [
        (forward_code, &forward, &forward_stderr),
        (reverse_code, &reverse, &reverse_stderr),
    ] {
        assert_eq!(code, 5, "{stderr}; {decision}");
        assert_eq!(
            decision["blockers"],
            json!(["partial-work-erased-without-reconciliation"])
        );
    }

    let lab = SelectorLab::new();
    let target = leap_ambiguous("2016-12-31T23:59:60Z");
    let mut rows = partial_then_clean_rows(Some(json!({
        "assignment_id":"attempt-b",
        "disposition":"verified",
        "prior_outcome":"ambiguous-launch",
        "prior_observed_at":"2016-12-31T23:59:60Z"
    })));
    rows.insert(0, target);
    let ((forward_code, forward, forward_stderr), (reverse_code, reverse, reverse_stderr)) =
        run_attempts_both_orders(&lab, rows);
    for (code, decision, stderr) in [
        (forward_code, &forward, &forward_stderr),
        (reverse_code, &reverse, &reverse_stderr),
    ] {
        assert_eq!(code, 5, "{stderr}; {decision}");
        assert_eq!(
            decision["blockers"],
            json!(["partial-work-erased-without-reconciliation"])
        );
    }
}

#[test]
fn empty_and_opaque_only_post_launch_receipts_are_absent_in_both_input_orders() {
    for outcome in ["settled-worker-failure", "confirmed-native-quota-refusal"] {
        let lab = SelectorLab::new();
        let baseline_rows = post_launch_duplicate_rows(outcome, None);
        let (
            (baseline_code, baseline, baseline_stderr),
            (baseline_reverse_code, baseline_reverse, baseline_reverse_stderr),
        ) = run_attempts_both_orders(&lab, baseline_rows);
        assert_eq!(baseline_code, 5, "{baseline_stderr}; {baseline}");
        assert_eq!(
            baseline_reverse_code, 5,
            "{baseline_reverse_stderr}; {baseline_reverse}"
        );
        assert_eq!(baseline, baseline_reverse);
        assert_eq!(
            baseline["blockers"],
            json!(["native-launch-delivery-state-unresolved"])
        );
        for receipt in [json!({}), json!({"producer_note":"opaque"})] {
            let rows = post_launch_duplicate_rows(outcome, Some(receipt));
            let ((forward_code, forward, forward_stderr), (reverse_code, reverse, reverse_stderr)) =
                run_attempts_both_orders(&lab, rows);
            assert_eq!(forward_code, 5, "{forward_stderr}; {forward}");
            assert_eq!(reverse_code, 5, "{reverse_stderr}; {reverse}");
            assert_eq!(forward, reverse);
            assert_eq!(forward, baseline);
        }
    }
}

fn leap_settlement(target: &str) -> Value {
    let mut settlement = settled_partial_observation("checkpoint-leap", "3333333", None);
    settlement["observed_at"] = json!("2017-01-01T00:00:01Z");
    settlement["reconciliation_receipt"] = json!({
        "assignment_id":"attempt-b",
        "disposition":"verified",
        "prior_outcome":"ambiguous-launch",
        "prior_observed_at":target
    });
    settlement
}

fn leap_ambiguous(observed_at: &str) -> Value {
    json!({
        "assignment_id":"attempt-b",
        "template":"first",
        "outcome":"ambiguous-launch",
        "evidence_source":"missing",
        "observed_at":observed_at,
        "worktree_changes":"confirmed-none"
    })
}

#[test]
fn leap_second_and_midnight_are_distinct_receipt_targets_in_both_input_orders() {
    let lab = SelectorLab::new();
    let rows = vec![
        leap_ambiguous("2016-12-31T23:59:60Z"),
        leap_ambiguous("2017-01-01T00:00:00Z"),
        leap_settlement("2017-01-01T00:00:00Z"),
    ];
    let ((forward_code, forward, forward_stderr), (reverse_code, reverse, reverse_stderr)) =
        run_attempts_both_orders(&lab, rows);
    assert_eq!(forward_code, 5, "{forward_stderr}; {forward}");
    assert_eq!(reverse_code, 5, "{reverse_stderr}; {reverse}");
    assert_eq!(forward["action"], "reconcile-required");
    assert_eq!(reverse["action"], "reconcile-required");
    assert_eq!(forward, reverse);
}

#[test]
fn midnight_receipt_does_not_reconcile_leap_second_observation() {
    let lab = SelectorLab::new();
    let input = lab.recovery_input(json!([
        leap_ambiguous("2016-12-31T23:59:60Z"),
        leap_settlement("2017-01-01T00:00:00Z")
    ]));
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 5, "{stderr}; {decision}");
    assert_eq!(decision["action"], "reconcile-required");
}

#[test]
fn offset_equivalent_leap_second_receipt_reconciles_leap_second_observation() {
    let lab = SelectorLab::new();
    let input = lab.recovery_input(json!([
        leap_ambiguous("2016-12-31T23:59:60Z"),
        leap_settlement("2017-01-01T00:59:60+01:00")
    ]));
    let (code, decision, stderr) = lab.recover(&input);
    assert_eq!(code, 0, "{stderr}; {decision}");
    assert_eq!(decision["action"], "select");
}

#[test]
fn argv_only_recovery_snapshot_includes_boundary_refusal_before_wait_classification() {
    let lab = SelectorLab::new();
    let evidence = devin_remainder_evidence("verified", "fresh", None);
    let pool = assessed_devin(&evidence)
        .pool_keys
        .first()
        .expect("pool key")
        .clone();
    let evidence_path = lab.root.join("remainder-argv-boundary-order.json");
    fs::write(&evidence_path, evidence).unwrap();
    let quota = quota_attempt_with_pool(&pool, "2026-12-03T03:00:00Z");
    let input = lab.recovery_input(json!([quota]));
    let helpers = lab.root.join("helpers-argv-boundary-order.json");
    fs::write(
        &helpers,
        format!(
            r#"{{"build":{{"argv":["{}","--permission-mode","dangerous"]}}}}"#,
            lab.devin()
        ),
    )
    .unwrap();
    let (code, decision, stderr) = recover_with_extra(
        &lab,
        &input,
        &[
            "--helpers",
            helpers.to_str().unwrap(),
            "--remainder-file",
            evidence_path.to_str().unwrap(),
            "--require-technical-boundary",
            "read-only-fs",
        ],
    );
    assert_eq!(code, 4, "{stderr}; {decision}");
    assert_eq!(decision["action"], "blocked");
    let candidate = decision["launch_decision"]["candidates"]
        .as_array()
        .unwrap()
        .iter()
        .find(|candidate| candidate["template"] == "argv")
        .unwrap();
    let reasons = candidate["reasons"].as_array().unwrap();
    assert!(
        reasons.contains(&json!("route-backoff-or-reset-pending")),
        "{decision}"
    );
    assert!(
        reasons.contains(&json!("technical-boundary-unsupported:read-only-fs")),
        "{decision}"
    );
}

#[test]
fn recovery_rejects_caller_task_id_conflicting_with_frozen_input() {
    let lab = SelectorLab::new();
    let input_path = lab.recovery_input(json!([prelaunch_attempt()]));
    let mut input_value: Value =
        serde_json::from_str(&fs::read_to_string(&input_path).unwrap()).unwrap();
    input_value["task_id"] = json!("frozen-task");
    fs::write(&input_path, serde_json::to_string(&input_value).unwrap()).unwrap();
    let (code, decision, stderr) =
        recover_with_extra(&lab, &input_path, &["--task-id", "caller-task"]);
    assert_eq!(code, 2, "{stderr}; {decision}");
    assert!(
        stderr.contains("recovery task_id does not match --task-id"),
        "{stderr}"
    );
}

#[test]
fn recovery_explicit_pin_rejects_malformed_policy_instead_of_dropping_scope() {
    let lab = SelectorLab::new();
    let policy = lab.write_policy();
    fs::write(&policy, br#"{"version":1,"templates":{},"roles":{},"#).unwrap();
    let input = lab.recovery_input(json!([prelaunch_attempt()]));
    let (code, decision, stderr) = recover_with_extra(&lab, &input, &["--pin", "second"]);
    assert_eq!(code, 2, "{stderr}; {decision}");
    assert!(stderr.contains("routing policy"), "{stderr}");
}
