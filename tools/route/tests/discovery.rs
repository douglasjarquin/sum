//! Controlled discovery and compatibility probes for the optional CLI.

#[path = "common/mod.rs"]
mod common;

use std::fs;
use std::io::Read;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::process::{Command, Output, Stdio};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::time::{Duration, Instant};

use serde_json::Value;

static NEXT: AtomicUsize = AtomicUsize::new(0);

fn git_command() -> Command {
    let mut command = Command::new("git");
    command
        .env("GIT_CONFIG_NOSYSTEM", "1")
        .env("GIT_CONFIG_GLOBAL", "/dev/null");
    for key in [
        "GIT_DIR",
        "GIT_WORK_TREE",
        "GIT_CEILING_DIRECTORIES",
        "GIT_DISCOVERY_ACROSS_FILESYSTEM",
        "GIT_COMMON_DIR",
        "GIT_INDEX_FILE",
        "GIT_OBJECT_DIRECTORY",
        "GIT_ALTERNATE_OBJECT_DIRECTORIES",
    ] {
        command.env_remove(key);
    }
    command
}

fn python_probe() -> String {
    let mut candidates = Vec::new();
    if let Some(configured) = std::env::var_os("SUM_ROUTE_PYTHON") {
        candidates.push(configured.to_string_lossy().into_owned());
    }
    candidates.extend(
        ["python3", "python3.13", "python3.12", "python3.11"]
            .into_iter()
            .map(str::to_string),
    );
    for candidate in candidates {
        let Ok(output) = Command::new(&candidate).arg("--version").output() else {
            continue;
        };
        if !output.status.success() {
            continue;
        }
        let version = String::from_utf8_lossy(&output.stdout);
        let Some(rest) = version.strip_prefix("Python ") else {
            continue;
        };
        let mut parts = rest.split('.');
        let (Some(major), Some(minor)) = (parts.next(), parts.next()) else {
            continue;
        };
        if major == "3" && minor.parse::<u32>().is_ok_and(|minor| minor >= 11) {
            return candidate;
        }
    }
    panic!("discovery tests require a Python 3.11+ interpreter on PATH");
}

fn copy_tree(source: &Path, destination: &Path) {
    fs::create_dir_all(destination).unwrap();
    for entry in fs::read_dir(source).unwrap() {
        let entry = entry.unwrap();
        let target = destination.join(entry.file_name());
        if entry.file_type().unwrap().is_dir() {
            copy_tree(&entry.path(), &target);
        } else if entry.file_type().unwrap().is_file() {
            fs::copy(entry.path(), target).unwrap();
        }
    }
}

struct Lab {
    root: PathBuf,
    checkout: PathBuf,
    route: PathBuf,
    target: PathBuf,
    artifact: PathBuf,
    policy: PathBuf,
}

impl Lab {
    fn new() -> Self {
        let root = common::canonical_fixture_root("discovery");
        let checkout = root.join("sum-checkout");
        let route = checkout.join("tools/route");
        fs::create_dir_all(&route).unwrap();
        let source = Path::new(env!("CARGO_MANIFEST_DIR"));
        for file in ["Cargo.toml", "Cargo.lock", "build.rs"] {
            fs::copy(source.join(file), route.join(file)).unwrap();
        }
        copy_tree(&source.join("src"), &route.join("src"));
        fs::create_dir_all(checkout.join("docs")).unwrap();
        fs::write(checkout.join("docs/routing.md"), "# routing\n").unwrap();
        fs::create_dir_all(checkout.join("skills/sum-work")).unwrap();
        fs::write(checkout.join("skills/sum-work/SKILL.md"), "# work\n").unwrap();
        fs::write(checkout.join("AGENTS.md"), "# sum\n").unwrap();

        let target = root.join("target");
        fs::create_dir_all(&target).unwrap();
        assert!(
            git_command()
                .args(["init", "-q"])
                .arg(&target)
                .status()
                .unwrap()
                .success()
        );
        let artifact = route.join("target/release/sum-route");
        fs::create_dir_all(artifact.parent().unwrap()).unwrap();
        let policy = root.join("routing.json");
        fs::write(&policy, "{}\n").unwrap();
        Self {
            checkout: fs::canonicalize(checkout).unwrap(),
            route: fs::canonicalize(route).unwrap(),
            target: fs::canonicalize(target).unwrap(),
            artifact: fs::canonicalize(artifact.parent().unwrap())
                .unwrap()
                .join("sum-route"),
            policy: fs::canonicalize(policy).unwrap(),
            root,
        }
    }

    fn install_real_binary(&self) {
        fs::copy(env!("CARGO_BIN_EXE_sum-route"), &self.artifact).unwrap();
    }

    fn install_script(&self, body: &str) {
        fs::write(&self.artifact, body).unwrap();
        fs::set_permissions(&self.artifact, fs::Permissions::from_mode(0o755)).unwrap();
    }

    fn discover(&self, extra: &[&str]) -> Value {
        self.discover_with_env(extra, &[])
    }

    fn discover_with_env(&self, extra: &[&str], env: &[(&str, String)]) -> Value {
        let mut command = Command::new(python_probe());
        command
            .arg(Path::new(env!("CARGO_MANIFEST_DIR")).join("discover.py"))
            .arg("--target")
            .arg(&self.target);
        if extra.contains(&"--use-skill-reference") {
            command
                .arg("--sum-skill")
                .arg(self.checkout.join("skills/sum-work/SKILL.md"));
        } else {
            command.arg("--sum-checkout").arg(&self.checkout);
        }
        if !extra.contains(&"--no-policy") {
            command.arg("--routing-policy").arg(&self.policy);
        }
        command.args(
            extra
                .iter()
                .filter(|arg| !matches!(**arg, "--no-policy" | "--use-skill-reference")),
        );
        for (key, value) in env {
            command.env(key, value);
        }
        let output = command.output().unwrap();
        assert_eq!(
            output.status.code().unwrap(),
            0,
            "stderr: {}",
            String::from_utf8_lossy(&output.stderr)
        );
        serde_json::from_slice(&output.stdout).unwrap()
    }

    fn discover_output_with_env(
        &self,
        extra: &[&str],
        env: &[(&str, String)],
    ) -> std::process::Output {
        self.program_output_with_env(
            &Path::new(env!("CARGO_MANIFEST_DIR")).join("discover.py"),
            extra,
            env,
        )
    }

    fn program_output_with_env(
        &self,
        program: &Path,
        extra: &[&str],
        env: &[(&str, String)],
    ) -> std::process::Output {
        let mut command = Command::new(python_probe());
        command
            .arg(program)
            .arg("--target")
            .arg(&self.target)
            .arg("--sum-checkout")
            .arg(&self.checkout)
            .arg("--routing-policy")
            .arg(&self.policy)
            .args(extra);
        for (key, value) in env {
            command.env(key, value);
        }
        command.output().unwrap()
    }

    fn invoke_output(&self, helper_args: &[&str]) -> std::process::Output {
        let mut extra = vec!["--invoke"];
        extra.extend_from_slice(helper_args);
        self.discover_output_with_env(&extra, &[])
    }

    fn invoke_output_in_dir(&self, helper_args: &[&str], directory: &Path) -> std::process::Output {
        let mut command = Command::new(python_probe());
        command
            .arg(Path::new(env!("CARGO_MANIFEST_DIR")).join("discover.py"))
            .arg("--target")
            .arg(&self.target)
            .arg("--sum-checkout")
            .arg(&self.checkout)
            .arg("--routing-policy")
            .arg(&self.policy)
            .arg("--invoke")
            .args(helper_args)
            .current_dir(directory);
        command.output().unwrap()
    }
}

impl Drop for Lab {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.root);
    }
}

fn snapshot(root: &Path) -> Vec<(String, String)> {
    let mut rows = Vec::new();
    for entry in walkdir(root) {
        if entry.is_file() {
            rows.push((
                entry
                    .strip_prefix(root)
                    .unwrap()
                    .to_string_lossy()
                    .into_owned(),
                sum_route::digest::bytes(&fs::read(&entry).unwrap()),
            ));
        }
    }
    rows.sort();
    rows
}

fn walkdir(root: &Path) -> Vec<PathBuf> {
    let mut result = Vec::new();
    if let Ok(entries) = fs::read_dir(root) {
        for entry in entries.flatten() {
            let path = entry.path();
            if path.is_dir() {
                result.extend(walkdir(&path));
            } else {
                result.push(path);
            }
        }
    }
    result
}

fn state(result: &Value) -> &str {
    result["state"].as_str().unwrap()
}

#[test]
fn available_from_target_worktree_and_fake_path_binary_is_ignored() {
    let lab = Lab::new();
    lab.install_real_binary();
    let fake_bin = lab.root.join("fake-bin");
    fs::create_dir_all(&fake_bin).unwrap();
    let fake = fake_bin.join("sum-route");
    fs::write(&fake, "#!/bin/sh\nprintf 'fake\\n'\n").unwrap();
    fs::set_permissions(&fake, fs::Permissions::from_mode(0o755)).unwrap();
    let path = format!(
        "{}:{}",
        fake_bin.display(),
        std::env::var("PATH").unwrap_or_default()
    );
    let before = snapshot(&lab.root);
    let result = lab.discover_with_env(&["--use-skill-reference"], &[("PATH", path)]);
    assert_eq!(
        snapshot(&lab.root),
        before,
        "discovery wrote or edited files"
    );
    assert_eq!(state(&result), "available");
    assert_eq!(result["available"], true);
    assert_eq!(result["artifact"], lab.artifact.to_string_lossy().as_ref());
    assert_eq!(result["contract"]["cli_contract_version"], 2);
    assert_eq!(result["contract"]["output_schema_version"], 1);
    assert_eq!(
        result["contract"]["recovery_input_schema"],
        "sum-route-recovery-input-v1"
    );
    assert_eq!(
        result["contract"]["recovery_output_schema"],
        "sum-route-recovery-decision-v1"
    );
    assert!(
        result["contract"]["source_digest"]
            .as_str()
            .unwrap()
            .starts_with("sha256:")
    );
}

#[test]
fn explicit_disablement_is_structured_without_invoking_the_helper() {
    let lab = Lab::new();
    let result = lab.discover(&["--no-policy"]);
    assert_eq!(state(&result), "explicitly-disabled");
    assert_eq!(result["available"], false);
    assert_eq!(result["contract"], Value::Null);
}

#[test]
fn absent_canonical_artifact_is_absent_even_when_path_has_sum_route() {
    let lab = Lab::new();
    let fake_bin = lab.root.join("fake-bin");
    fs::create_dir_all(&fake_bin).unwrap();
    let fake = fake_bin.join("sum-route");
    fs::write(&fake, "#!/bin/sh\nprintf 'fake\\n'\n").unwrap();
    fs::set_permissions(&fake, fs::Permissions::from_mode(0o755)).unwrap();
    let path = format!(
        "{}:{}",
        fake_bin.display(),
        std::env::var("PATH").unwrap_or_default()
    );
    let result = lab.discover_with_env(&[], &[("PATH", path)]);
    assert_eq!(state(&result), "absent");
    assert_eq!(result["available"], false);
}

#[test]
fn source_change_without_rebuild_is_stale_and_incompatible() {
    let lab = Lab::new();
    lab.install_real_binary();
    fs::write(
        lab.route.join("src/lib.rs"),
        format!(
            "{}\n// changed after build\n",
            fs::read_to_string(lab.route.join("src/lib.rs")).unwrap()
        ),
    )
    .unwrap();
    let result = lab.discover(&[]);
    assert_eq!(state(&result), "incompatible");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "contract-source-digest-mismatch")
    );
}

#[test]
fn well_formed_wrong_contract_version_is_incompatible() {
    let lab = Lab::new();
    let contract =
        valid_contract_json().replace("\"cli_contract_version\":2", "\"cli_contract_version\":999");
    lab.install_script(&format!("#!/bin/sh\nprintf '%s\\n' '{}'\n", contract));
    let result = lab.discover(&[]);
    assert_eq!(state(&result), "incompatible");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "contract-cli-contract-version-mismatch")
    );
}

#[test]
fn mismatched_recovery_contract_schema_is_incompatible() {
    let lab = Lab::new();
    let contract = valid_contract_json().replace(
        "\"source_digest_algorithm\"",
        "\"recovery_input_schema\":\"sum-route-recovery-input-v0\",\"source_digest_algorithm\"",
    );
    lab.install_script(&format!("#!/bin/sh\nprintf '%s\\n' '{}'\n", contract));
    let result = lab.discover(&[]);
    assert_eq!(state(&result), "incompatible");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "contract-recovery-input-schema-mismatch")
    );
}

#[test]
fn nonzero_contract_probe_is_failed() {
    let lab = Lab::new();
    lab.install_script("#!/bin/sh\nprintf 'bad helper\\n' >&2\nexit 7\n");
    let result = lab.discover(&[]);
    assert_eq!(state(&result), "failed");
    assert_eq!(result["available"], false);
}

#[test]
fn bounded_contract_probe_timeout_is_timed_out() {
    let lab = Lab::new();
    lab.install_script("#!/bin/sh\nsleep 2\n");
    let result = lab.discover(&["--timeout-ms", "50"]);
    assert_eq!(state(&result), "timed-out");
}

#[test]
fn invoke_contract_probe_timeout_returns_exit_two_and_preserves_the_reason() {
    let lab = Lab::new();
    lab.install_script("#!/bin/sh\nsleep 2\n");
    let output = lab.discover_output_with_env(
        &["--timeout-ms", "100", "--invoke", "select", "--role", "dev"],
        &[],
    );
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "timed-out");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "contract-probe-timed-out")
    );
}

#[test]
fn invoke_reservation_preflight_timeout_returns_exit_two_as_timed_out() {
    let lab = Lab::new();
    let contract = valid_contract_json();
    let phases = lab.root.join("preflight-phases.log");
    lab.install_script(&format!(
        "#!/bin/sh\nprintf '%s\\n' \"$1\" >> \"{}\"\nif [ \"$1\" = contract ]; then printf '%s\\n' '{}'; exit 0; fi\nif [ \"$1\" = check-reservations ]; then sleep 5; fi\nprintf 'unexpected\\n'\nexit 9\n",
        phases.display(),
        contract
    ));
    let coordination = lab.root.join("coordination");
    fs::create_dir_all(&coordination).unwrap();
    fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
    let coordination_arg = coordination.to_string_lossy().into_owned();
    let output = lab.discover_output_with_env(
        &[
            "--coordination-dir",
            &coordination_arg,
            "--timeout-ms",
            "1500",
            "--invoke",
            "select",
            "--role",
            "dev",
        ],
        &[],
    );
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "timed-out");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "reservation-check-timed-out")
    );
    let phase_log = fs::read_to_string(&phases).unwrap();
    let phase_rows: Vec<&str> = phase_log.lines().collect();
    assert_eq!(phase_rows, ["contract", "check-reservations"]);
}

#[test]
fn invoke_uses_one_shared_deadline_across_contract_and_operation() {
    let lab = Lab::new();
    let contract = valid_contract_json();
    let decision = strict_decision_json("dev", "no-eligible-route");
    let phases = lab.root.join("shared-deadline-phases.log");
    lab.install_script(&format!(
        "#!/bin/sh\nprintf '%s\\n' \"$1\" >> \"{}\"\nif [ \"$1\" = contract ]; then sleep 0.7; printf '%s\\n' '{}'; exit 0; fi\nsleep 1\nprintf '%s\\n' '{}'\nexit 3\n",
        phases.display(),
        contract,
        decision
    ));
    let output = lab.discover_output_with_env(
        &[
            "--timeout-ms",
            "1500",
            "--invoke",
            "select",
            "--role",
            "dev",
            "--pin",
            "worker",
        ],
        &[],
    );
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "timed-out");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "helper-invocation-timed-out")
    );
    let phase_log = fs::read_to_string(&phases).unwrap();
    let phase_rows: Vec<&str> = phase_log.lines().collect();
    assert_eq!(phase_rows, ["contract", "select"], "phase log: {phase_log}");
}

#[test]
fn non_json_or_duplicate_contract_output_is_malformed() {
    let lab = Lab::new();
    lab.install_script("#!/bin/sh\nprintf 'not json\\n'\n");
    assert_eq!(state(&lab.discover(&[])), "malformed-output");
    lab.install_script("#!/bin/sh\nprintf '%s\\n' '{\"schema\":\"x\",\"schema\":\"x\"}'\n");
    assert_eq!(state(&lab.discover(&[])), "malformed-output");
    lab.install_script("#!/bin/sh\nprintf '%s\\n' '{\"schema\":NaN}'\n");
    assert_eq!(state(&lab.discover(&[])), "malformed-output");
    lab.install_script("#!/bin/sh\nprintf '%s\\n' '{\"schema\":\"sum-route-contract-v1\"}'\n");
    let result = lab.discover(&[]);
    assert_eq!(state(&result), "malformed-output");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item.as_str().unwrap().ends_with("-malformed"))
    );
}

#[test]
fn unknown_additive_contract_fields_are_opaque() {
    let lab = Lab::new();
    let contract = serde_json::json!({
        "schema": "sum-route-contract-v1",
        "package": "sum-route",
        "package_version": env!("CARGO_PKG_VERSION"),
        "cli_contract_version": 2,
        "output_schema_version": 1,
        "decision_schema": "sum-route-decision-v1",
        "reservation_schema": "sum-route-reservation-v1",
        "refusal_schema": "sum-route-refusal-v1",
        "source_digest_algorithm": "sha256-length-prefixed-source-v1",
        "admission_features": ["expect-dispatch-id", "structured-pre-mutation-refusals", "fixed-command-identity", "governed-receipt-qualification"],
        "source_digest": env!("SUM_ROUTE_SOURCE_DIGEST"),
        "future_field": {"nested": true}
    });
    let serialized = serde_json::to_string(&contract).unwrap();
    assert!(!serialized.contains('\''));
    lab.install_script(&format!("#!/bin/sh\nprintf '%s\\n' '{}'\n", serialized));
    let result = lab.discover(&[]);
    assert_eq!(state(&result), "available");
    assert_eq!(result["contract"]["future_field"]["nested"], true);
}

#[test]
fn oversized_contract_output_is_malformed_and_bounded() {
    let lab = Lab::new();
    lab.install_script("#!/bin/sh\npython3 -c 'print(\"x\" * 70000)'\n");
    let result = lab.discover(&[]);
    assert_eq!(state(&result), "malformed-output");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "contract-output-oversized")
    );
}

#[test]
fn absent_coordination_directory_is_not_existing_corrupt_reservation_state() {
    let lab = Lab::new();
    lab.install_real_binary();
    let coordination = lab.root.join("new-coordination");
    let coordination_arg = coordination.to_string_lossy().into_owned();
    let result = lab.discover(&["--coordination-dir", &coordination_arg]);
    assert_eq!(state(&result), "available");
    assert_eq!(result["reservation"], "compatible");
    assert!(
        !coordination.exists(),
        "read-only probe created the directory"
    );
}

#[test]
fn corrupt_or_locked_reservation_files_are_unavailable_not_capacity_truth() {
    let lab = Lab::new();
    lab.install_real_binary();
    let coordination = lab.root.join("coordination");
    fs::create_dir_all(coordination.join("reservations")).unwrap();
    fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
    fs::set_permissions(
        coordination.join("reservations"),
        fs::Permissions::from_mode(0o700),
    )
    .unwrap();
    fs::write(coordination.join("reservations/rsv_bad.json"), "not json").unwrap();
    fs::set_permissions(
        coordination.join("reservations/rsv_bad.json"),
        fs::Permissions::from_mode(0o600),
    )
    .unwrap();
    let coordination_arg = coordination.to_string_lossy().into_owned();
    let result = lab.discover(&["--coordination-dir", &coordination_arg]);
    assert_eq!(state(&result), "inaccessible-reservation");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "reservation-corrupt")
    );

    fs::write(
        coordination.join("reservations/rsv_bad.json"),
        "{\"schema\":\"sum-route-reservation-v1\",\"reservation_id\":\"rsv_bad\"}",
    )
    .unwrap();
    fs::set_permissions(
        coordination.join("reservations/rsv_bad.json"),
        fs::Permissions::from_mode(0o600),
    )
    .unwrap();
    let result = lab.discover(&["--coordination-dir", &coordination_arg]);
    assert_eq!(state(&result), "inaccessible-reservation");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "reservation-corrupt")
    );

    fs::remove_file(coordination.join("reservations/rsv_bad.json")).unwrap();
    let lock_path = coordination.join("lock");
    let lock = fs::OpenOptions::new()
        .create(true)
        .write(true)
        .truncate(true)
        .open(&lock_path)
        .unwrap();
    fs::set_permissions(&lock_path, fs::Permissions::from_mode(0o600)).unwrap();
    use std::os::fd::AsRawFd;
    assert_eq!(unsafe { libc::flock(lock.as_raw_fd(), libc::LOCK_EX) }, 0);
    let result = lab.discover(&["--coordination-dir", &coordination_arg]);
    assert_eq!(state(&result), "inaccessible-reservation");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "reservation-locked")
    );
    assert_eq!(unsafe { libc::flock(lock.as_raw_fd(), libc::LOCK_UN) }, 0);

    fs::set_permissions(
        coordination.join("reservations"),
        fs::Permissions::from_mode(0o500),
    )
    .unwrap();
    let result = lab.discover(&["--coordination-dir", &coordination_arg]);
    assert_eq!(state(&result), "inaccessible-reservation");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "reservation-store-inaccessible")
    );

    let link = lab.root.join("coordination-link");
    std::os::unix::fs::symlink(&coordination, &link).unwrap();
    let link_arg = link.to_string_lossy().into_owned();
    let result = lab.discover(&["--coordination-dir", &link_arg]);
    assert_eq!(state(&result), "inaccessible-reservation");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "reservation-coordination-inaccessible")
    );
}

#[test]
fn symlinked_artifact_or_parent_directory_is_never_available() {
    use std::os::unix::fs::symlink;

    let lab = Lab::new();
    lab.install_real_binary();
    let outside = lab.root.join("outside");
    fs::create_dir_all(&outside).unwrap();
    let outside_binary = outside.join("sum-route");
    fs::copy(&lab.artifact, &outside_binary).unwrap();
    fs::remove_file(&lab.artifact).unwrap();
    symlink(&outside_binary, &lab.artifact).unwrap();
    let result = lab.discover(&[]);
    assert_eq!(state(&result), "incompatible");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "canonical-artifact-symlink-unsafe")
    );

    let lab = Lab::new();
    lab.install_real_binary();
    let real_release = lab.route.join("target/release");
    let outside_release = lab.root.join("outside-release");
    fs::create_dir_all(&outside_release).unwrap();
    fs::copy(&lab.artifact, outside_release.join("sum-route")).unwrap();
    fs::remove_file(&lab.artifact).unwrap();
    fs::remove_dir(&real_release).unwrap();
    symlink(&outside_release, &real_release).unwrap();
    let result = lab.discover(&[]);
    assert_eq!(state(&result), "incompatible");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "canonical-artifact-symlink-unsafe")
    );
}

#[test]
fn ambient_git_repository_environment_never_selects_or_hides_the_target_worktree() {
    let lab = Lab::new();
    lab.install_real_binary();
    let plain = std::env::temp_dir().join(format!(
        "sum-route-plain-{}-{}",
        std::process::id(),
        NEXT.fetch_add(1, Ordering::SeqCst)
    ));
    let _ = fs::remove_dir_all(&plain);
    let plain = common::canonicalize_directory(&plain);
    let git_dir = lab.target.join(".git");
    let output = lab.discover_output_with_env(
        &["--target", plain.to_str().unwrap()],
        &[
            ("GIT_DIR", git_dir.to_string_lossy().into_owned()),
            ("GIT_WORK_TREE", plain.to_string_lossy().into_owned()),
        ],
    );
    assert_eq!(output.status.code(), Some(2));
    assert!(
        String::from_utf8_lossy(&output.stderr).contains("Git worktree"),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let _ = fs::remove_dir_all(&plain);

    let repository = lab.root.join("repository");
    let linked = lab.root.join("linked");
    fs::create_dir_all(&repository).unwrap();
    assert!(
        git_command()
            .args(["init", "-q"])
            .arg(&repository)
            .status()
            .unwrap()
            .success()
    );
    assert!(
        git_command()
            .arg("-C")
            .arg(&repository)
            .args(["config", "user.email", "test@example.invalid"])
            .status()
            .unwrap()
            .success()
    );
    assert!(
        git_command()
            .arg("-C")
            .arg(&repository)
            .args(["config", "user.name", "Test"])
            .status()
            .unwrap()
            .success()
    );
    fs::write(repository.join("file"), "base\n").unwrap();
    assert!(
        git_command()
            .arg("-C")
            .arg(&repository)
            .args(["add", "file"])
            .status()
            .unwrap()
            .success()
    );
    assert!(
        git_command()
            .arg("-C")
            .arg(&repository)
            .args(["commit", "-q", "-m", "base"])
            .status()
            .unwrap()
            .success()
    );
    assert!(
        git_command()
            .arg("-C")
            .arg(&repository)
            .args(["worktree", "add", "-q"])
            .arg(&linked)
            .arg("HEAD")
            .status()
            .unwrap()
            .success()
    );
    let output = lab.discover_output_with_env(
        &["--target", linked.to_str().unwrap()],
        &[("GIT_DIR", git_dir.to_string_lossy().into_owned())],
    );
    assert_eq!(
        output.status.code(),
        Some(0),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(state(&result), "available");

    let nested = linked.join("nested");
    fs::create_dir_all(&nested).unwrap();
    let output = lab.discover_output_with_env(
        &["--target", nested.to_str().unwrap()],
        &[(
            "GIT_CEILING_DIRECTORIES",
            linked.to_string_lossy().into_owned(),
        )],
    );
    assert_eq!(
        output.status.code(),
        Some(0),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(state(&result), "available");
}

#[test]
fn python_39_gets_an_actionable_diagnostic_while_help_still_works() {
    let system_python = Path::new("/usr/bin/python3");
    if !system_python.exists() {
        return;
    }
    let version = Command::new(system_python)
        .arg("--version")
        .output()
        .unwrap();
    let version = String::from_utf8_lossy(&version.stdout);
    if !version.starts_with("Python 3.9") {
        return;
    }
    let script = Path::new(env!("CARGO_MANIFEST_DIR")).join("discover.py");
    let help = Command::new(system_python)
        .arg(&script)
        .arg("--help")
        .output()
        .unwrap();
    assert_eq!(help.status.code(), Some(0));
    let lab = Lab::new();
    let output = Command::new(system_python)
        .arg(&script)
        .arg("--target")
        .arg(&lab.target)
        .arg("--sum-checkout")
        .arg(&lab.checkout)
        .arg("--routing-policy")
        .arg(&lab.policy)
        .output()
        .unwrap();
    assert_eq!(output.status.code(), Some(2));
    assert!(
        String::from_utf8_lossy(&output.stderr).contains("Python 3.11 or newer"),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
}

fn append_frame(bytes: &mut Vec<u8>, value: &[u8]) {
    bytes.extend((value.len() as u64).to_be_bytes());
    bytes.extend(value);
}

fn collect_reference_sources(path: &Path, root: &Path, files: &mut Vec<(Vec<u8>, PathBuf)>) {
    let metadata = fs::symlink_metadata(path).unwrap();
    assert!(!metadata.file_type().is_symlink());
    if metadata.is_dir() {
        let mut entries: Vec<_> = fs::read_dir(path)
            .unwrap()
            .map(|entry| entry.unwrap().path())
            .collect();
        entries.sort();
        for entry in entries {
            collect_reference_sources(&entry, root, files);
        }
    } else if metadata.is_file() {
        let relative = path.strip_prefix(root).unwrap();
        let encoded = relative
            .components()
            .map(|component| component.as_os_str().to_str().unwrap())
            .collect::<Vec<_>>()
            .join("/")
            .into_bytes();
        files.push((encoded, path.to_path_buf()));
    }
}

fn reference_source_digest(route: &Path) -> String {
    let mut bytes = Vec::new();
    append_frame(&mut bytes, b"sum-route-source-v1");
    for fixed in ["Cargo.toml", "Cargo.lock", "build.rs"] {
        append_frame(&mut bytes, fixed.as_bytes());
        append_frame(&mut bytes, &fs::read(route.join(fixed)).unwrap());
    }
    let mut files = Vec::new();
    collect_reference_sources(&route.join("src"), &route.join("src"), &mut files);
    files.sort();
    for (relative, path) in files {
        append_frame(&mut bytes, &relative);
        append_frame(&mut bytes, &fs::read(path).unwrap());
    }
    sum_route::digest::bytes(&bytes)
}

#[test]
fn digest_encoding_is_component_exact_for_literal_backslashes_and_symlinks_fail_closed() {
    let lab = Lab::new();
    lab.install_real_binary();
    let nested = lab.route.join("src/.nested");
    fs::create_dir_all(&nested).unwrap();
    fs::write(nested.join("literal\\backslash"), b"// literal backslash\n").unwrap();
    let script = Path::new(env!("CARGO_MANIFEST_DIR")).join("discover.py");
    let code = format!(
        "import importlib.util; s=importlib.util.spec_from_file_location('route_discovery', r'{}'); m=importlib.util.module_from_spec(s); s.loader.exec_module(m); print(m.source_digest(r'{}'))",
        script.display(),
        lab.checkout.display()
    );
    let output = Command::new(python_probe())
        .arg("-c")
        .arg(code)
        .output()
        .unwrap();
    assert!(
        output.status.success(),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    assert_eq!(
        String::from_utf8(output.stdout).unwrap().trim(),
        reference_source_digest(&lab.route)
    );

    let outside = lab.root.join("outside-source.rs");
    fs::write(&outside, b"// replacement\n").unwrap();
    let source = lab.route.join("src/lib.rs");
    fs::remove_file(&source).unwrap();
    std::os::unix::fs::symlink(&outside, &source).unwrap();
    fs::write(&outside, b"// edited symlink target\n").unwrap();
    let result = lab.discover(&[]);
    assert_eq!(state(&result), "incompatible");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item
                .as_str()
                .unwrap()
                .starts_with("sum-checkout-unsupported-source"))
    );
}

#[test]
fn reservation_probe_uses_admission_validation_for_linked_locks_bad_records_and_missing_child() {
    use std::os::fd::AsRawFd;

    let lab = Lab::new();
    lab.install_real_binary();
    let coordination = lab.root.join("coordination");
    fs::create_dir_all(coordination.join("reservations")).unwrap();
    fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
    fs::set_permissions(
        coordination.join("reservations"),
        fs::Permissions::from_mode(0o700),
    )
    .unwrap();
    let lock_path = coordination.join("lock");
    fs::write(&lock_path, "").unwrap();
    fs::set_permissions(&lock_path, fs::Permissions::from_mode(0o600)).unwrap();
    fs::hard_link(&lock_path, coordination.join("lock-alias")).unwrap();
    let coordination_arg = coordination.to_string_lossy().into_owned();
    let result = lab.discover(&["--coordination-dir", &coordination_arg]);
    assert_eq!(state(&result), "inaccessible-reservation");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "reservation-lock-inaccessible")
    );
    fs::remove_file(coordination.join("lock-alias")).unwrap();

    let malformed = serde_json::json!({
        "schema":"sum-route-reservation-v1",
        "reservation_id":"rsv_other",
        "task_id":"task",
        "assignment_id":"assignment",
        "role":"role",
        "template":"template",
        "pool_key":"pool",
        "pool_keys":["pool"],
        "policy_revision":"policy",
        "template_revision":"template",
        "state":"uncertain",
        "created_at":"2026-01-01T00:00:00Z",
        "updated_at":"2026-01-01T00:00:00Z"
    });
    fs::write(
        coordination.join("reservations/bad.id.json"),
        serde_json::to_string(&malformed).unwrap(),
    )
    .unwrap();
    fs::set_permissions(
        coordination.join("reservations/bad.id.json"),
        fs::Permissions::from_mode(0o600),
    )
    .unwrap();
    let direct = Command::new(&lab.artifact)
        .args(["reservations", "--coordination-dir", &coordination_arg])
        .output()
        .unwrap();
    assert_eq!(direct.status.code(), Some(2));
    let result = lab.discover(&["--coordination-dir", &coordination_arg]);
    assert_eq!(state(&result), "inaccessible-reservation");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "reservation-corrupt")
    );

    fs::remove_dir_all(coordination.join("reservations")).unwrap();
    fs::remove_file(coordination.join("lock")).unwrap();
    let lock = fs::OpenOptions::new()
        .create(true)
        .write(true)
        .truncate(true)
        .open(&lock_path)
        .unwrap();
    fs::set_permissions(&lock_path, fs::Permissions::from_mode(0o600)).unwrap();
    assert_eq!(unsafe { libc::flock(lock.as_raw_fd(), libc::LOCK_EX) }, 0);
    let result = lab.discover(&["--coordination-dir", &coordination_arg]);
    assert_eq!(state(&result), "inaccessible-reservation");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "reservation-locked")
    );
    assert_eq!(unsafe { libc::flock(lock.as_raw_fd(), libc::LOCK_UN) }, 0);
}

fn valid_contract_json() -> String {
    serde_json::json!({
        "schema": "sum-route-contract-v1",
        "package": "sum-route",
        "package_version": env!("CARGO_PKG_VERSION"),
        "cli_contract_version": 2,
        "output_schema_version": 1,
        "decision_schema": "sum-route-decision-v1",
        "reservation_schema": "sum-route-reservation-v1",
        "refusal_schema": "sum-route-refusal-v1",
        "source_digest_algorithm": "sha256-length-prefixed-source-v1",
        "admission_features": ["expect-dispatch-id", "structured-pre-mutation-refusals", "fixed-command-identity", "governed-receipt-qualification"],
        "source_digest": env!("SUM_ROUTE_SOURCE_DIGEST")
    })
    .to_string()
}

#[test]
fn contract_json_numbers_depth_and_output_are_strictly_bounded() {
    let lab = Lab::new();
    let contract = valid_contract_json().replace(
        "\"source_digest_algorithm\"",
        "\"future\":1e400,\"source_digest_algorithm\"",
    );
    lab.install_script(&format!("#!/bin/sh\nprintf '%s\\n' '{}'\n", contract));
    let output = lab.discover_output_with_env(&[], &[]);
    assert_eq!(output.status.code(), Some(0));
    let stdout = String::from_utf8(output.stdout).unwrap();
    assert!(stdout.contains("\"state\":\"available\""), "{stdout}");
    assert!(stdout.contains("\"future\":1E+400"), "{stdout}");
    assert!(
        !stdout.contains("Infinity") && !stdout.contains("NaN"),
        "{stdout}"
    );

    for depth in [64, 70, 1_800, 12_000] {
        let mut deep = String::from("{\"schema\":");
        for _ in 0..depth {
            deep.push('[');
        }
        deep.push('1');
        for _ in 0..depth {
            deep.push(']');
        }
        deep.push('}');
        lab.install_script(&format!("#!/bin/sh\nprintf '%s\\n' '{}'\n", deep));
        let output = lab.discover_output_with_env(&[], &[]);
        assert_eq!(
            output.status.code(),
            Some(0),
            "depth {depth} must not traceback"
        );
        assert!(
            output.stdout.len() <= 65536,
            "depth {depth} output was unbounded"
        );
        let stdout = String::from_utf8(output.stdout.clone()).unwrap();
        assert!(
            !stdout.contains("Infinity") && !stdout.contains("NaN"),
            "{stdout}"
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(state(&result), "malformed-output", "depth {depth}");
    }
}

fn install_selecting_template(lab: &Lab) -> PathBuf {
    let templates = lab.root.join("templates");
    let bin = lab.root.join("bin");
    fs::create_dir_all(&templates).unwrap();
    fs::create_dir_all(&bin).unwrap();
    let codex = bin.join("codex");
    fs::write(&codex, "#!/bin/sh\nexit 0\n").unwrap();
    fs::set_permissions(&codex, fs::Permissions::from_mode(0o755)).unwrap();
    fs::write(
        templates.join("worker.md"),
        format!(
            "---\ndescription: test\ncommand: '{}' '--no-daemon' '--model' 'x' '-s' 'read-only' '-a' 'never'\nsubmit: enter\n---\nbody\n",
            codex.display()
        ),
    )
    .unwrap();
    templates
}

#[test]
fn bounded_invocation_distinguishes_selected_no_eligible_timeout_and_malformed_output() {
    let lab = Lab::new();
    lab.install_real_binary();
    let templates = install_selecting_template(&lab);
    let templates_arg = templates.to_string_lossy().into_owned();
    let output = lab.invoke_output(&[
        "select",
        "--role",
        "dev",
        "--pin",
        "worker",
        "--templates-dir",
        &templates_arg,
    ]);
    assert_eq!(
        output.status.code(),
        Some(0),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["schema"], "sum-route-invocation-v1");
    assert_eq!(result["state"], "completed");
    assert_eq!(result["output"]["outcome"], "selected");
    assert_eq!(result["output"]["template"], "worker");

    let output = lab.invoke_output(&["select", "--role", "missing"]);
    assert_eq!(output.status.code(), Some(3));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "no-eligible");
    assert_eq!(result["output"]["outcome"], "no-eligible-route");

    let contract = valid_contract_json();
    let phases = lab.root.join("operation-phases.log");
    lab.install_script(&format!(
        "#!/bin/sh\nprintf '%s\\n' \"$1\" >> \"{}\"\nif [ \"$1\" = contract ]; then printf '%s\\n' '{}'; exit 0; fi\nsleep 5\n",
        phases.display(),
        contract
    ));
    let output = lab.discover_output_with_env(
        &[
            "--timeout-ms",
            "1500",
            "--invoke",
            "select",
            "--role",
            "dev",
        ],
        &[],
    );
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "timed-out");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .all(|item| item != "reservation-effect-uncertain-reconcile-required")
    );

    let output = lab.discover_output_with_env(
        &[
            "--timeout-ms",
            "1500",
            "--invoke",
            "reserve",
            "--coordination-dir",
            lab.root.join("coordination").to_str().unwrap(),
            "--task-id",
            "task",
            "--assignment-id",
            "attempt",
            "--role",
            "dev",
            "--template",
            "worker",
            "--policy-revision",
            "policy",
            "--template-revision",
            "template",
        ],
        &[],
    );
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "timed-out");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "reservation-effect-uncertain-reconcile-required")
    );
    let phase_log = fs::read_to_string(&phases).unwrap();
    let phase_rows: Vec<&str> = phase_log.lines().collect();
    assert_eq!(
        phase_rows,
        ["contract", "select", "contract", "reserve"],
        "phase log: {phase_log}"
    );

    lab.install_script(&format!(
        "#!/bin/sh\nif [ \"$1\" = contract ]; then printf '%s\\n' '{}'; exit 0; fi\nprintf 'not json\\n'\n",
        contract
    ));
    let output = lab.invoke_output(&["select", "--role", "dev"]);
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "malformed-output");
}

#[test]
fn invoke_post_child_helpers_validation_timeout_returns_no_decision() {
    let lab = Lab::new();
    let contract = valid_contract_json();
    let digest = "sha256:0000000000000000000000000000000000000000000000000000000000000000";
    let decision = serde_json::json!({
        "schema": "sum-route-decision-v1",
        "role": "review",
        "task_id": null,
        "operation": null,
        "outcome": "selected",
        "source": "helpers-pin",
        "template": "worker",
        "requested_pin": "worker",
        "argv_executable": null,
        "argv_digest": null,
        "machine": null,
        "project": null,
        "context": null,
        "prefer_template": null,
        "prefer_machine": null,
        "policy_revision": null,
        "facts_revision": null,
        "require": [],
        "effective_require": [],
        "technical_boundaries": [],
        "min_quality": null,
        "effective_min_quality": 0,
        "launch": {
            "template": "worker",
            "template_revision": digest,
            "launch_digest": digest,
            "executable": "/bin/sh",
            "executable_source": "absolute",
            "executable_spec": "/bin/sh",
            "env_wrapper": null,
            "launch_executable": "/bin/sh",
            "harness": "devin",
            "env_keys": [],
            "permission": "dangerous",
            "effective_permission": null,
            "permission_posture": null,
            "permission_config_digest": null,
            "exec_rules_present": null,
            "no_daemon": false,
            "submit": null
        },
        "authorization": null,
        "reasons": [],
        "observations": [],
        "candidates": []
    })
    .to_string();
    lab.install_script(&format!(
        "#!/bin/sh\nif [ \"$1\" = contract ]; then printf '%s\\n' '{}'; exit 0; fi\nprintf '%s\\n' '{}'\n",
        contract, decision
    ));
    let templates = install_selecting_template(&lab);
    let templates_arg = templates.to_string_lossy().into_owned();
    let helpers = lab.root.join("helpers-large.json");
    let siblings = (0..400_000)
        .map(|index| format!("\"sibling{index}\":{{\"template\":\"worker\"}}"))
        .collect::<Vec<_>>()
        .join(",");
    let contents = format!("{{{siblings},\"review\":{{\"template\":\"worker\"}}}}");
    assert!(contents.len() < 16 * 1024 * 1024);
    assert!(contents.len() > 14 * 1024 * 1024);
    fs::write(&helpers, contents).unwrap();
    let helpers_arg = helpers.to_string_lossy().into_owned();

    let output = lab.discover_output_with_env(
        &[
            "--timeout-ms",
            "500",
            "--invoke",
            "select",
            "--role",
            "review",
            "--helpers",
            &helpers_arg,
            "--templates-dir",
            &templates_arg,
        ],
        &[],
    );
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "timed-out");
    assert_eq!(result["exit_code"], 0);
    assert_eq!(result["output"], Value::Null);
    let diagnostics = result["diagnostics"].as_array().unwrap();
    assert!(
        diagnostics
            .iter()
            .any(|item| item == "helper-response-validation-timed-out"),
        "{result}"
    );
    assert!(
        diagnostics
            .iter()
            .all(|item| item != "reservation-effect-uncertain-reconcile-required"),
        "{result}"
    );
}
#[test]
fn source_verification_timeout_before_mutating_spawn_has_no_uncertainty() {
    let lab = Lab::new();
    let large = lab.route.join("src/large-source.bin");
    let file = fs::File::create(&large).unwrap();
    file.set_len(4u64 * 1024 * 1024 * 1024).unwrap();
    drop(file);
    let contract = valid_contract_json();
    let phases = lab.root.join("pre-spawn-phases.log");
    lab.install_script(&format!(
        "#!/bin/sh\nprintf '%s\\n' \"$1\" >> \"{}\"\nif [ \"$1\" = contract ]; then printf '%s\\n' '{}'; exit 0; fi\nsleep 5\n",
        phases.display(),
        contract
    ));
    let coordination = lab.root.join("coordination");
    fs::create_dir_all(&coordination).unwrap();
    let coordination_arg = coordination.to_string_lossy().into_owned();

    let output = lab.discover_output_with_env(
        &[
            "--timeout-ms",
            "600",
            "--invoke",
            "reserve",
            "--coordination-dir",
            &coordination_arg,
            "--task-id",
            "task",
            "--assignment-id",
            "attempt",
            "--role",
            "dev",
            "--template",
            "worker",
            "--policy-revision",
            "policy",
            "--template-revision",
            "template",
        ],
        &[],
    );
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "timed-out");
    assert_eq!(result["output"], Value::Null);
    let diagnostics = result["diagnostics"].as_array().unwrap();
    assert!(
        diagnostics
            .iter()
            .any(|item| item == "source-verification-timed-out"),
        "{result}"
    );
    assert!(
        diagnostics
            .iter()
            .all(|item| item != "reservation-effect-uncertain-reconcile-required"),
        "{result}"
    );
    let phase_log = fs::read_to_string(&phases).unwrap();
    let phase_rows: Vec<&str> = phase_log.lines().collect();
    assert_eq!(phase_rows, ["contract"], "phase log: {phase_log}");
    assert_eq!(fs::read_dir(&coordination).unwrap().count(), 0);
}

#[test]
fn spawned_mutating_timeout_keeps_reservation_uncertainty() {
    let lab = Lab::new();
    let contract = valid_contract_json();
    let phases = lab.root.join("spawned-mutation-phases.log");
    lab.install_script(&format!(
        "#!/bin/sh\nprintf '%s\\n' \"$1\" >> \"{}\"\nif [ \"$1\" = contract ]; then printf '%s\\n' '{}'; exit 0; fi\nsleep 5\n",
        phases.display(),
        contract
    ));
    let coordination = lab.root.join("coordination");
    fs::create_dir_all(&coordination).unwrap();
    let coordination_arg = coordination.to_string_lossy().into_owned();

    let output = lab.discover_output_with_env(
        &[
            "--timeout-ms",
            "1500",
            "--invoke",
            "reserve",
            "--coordination-dir",
            &coordination_arg,
            "--task-id",
            "task",
            "--assignment-id",
            "attempt",
            "--role",
            "dev",
            "--template",
            "worker",
            "--policy-revision",
            "policy",
            "--template-revision",
            "template",
        ],
        &[],
    );
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "timed-out");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "reservation-effect-uncertain-reconcile-required"),
        "{result}"
    );
    let phase_log = fs::read_to_string(&phases).unwrap();
    let phase_rows: Vec<&str> = phase_log.lines().collect();
    assert_eq!(
        phase_rows,
        ["contract", "reserve"],
        "phase log: {phase_log}"
    );
}

#[test]
fn final_frame_deadline_suppresses_select_decision_without_uncertainty() {
    let lab = Lab::new();
    lab.install_real_binary();
    let templates = install_selecting_template(&lab);
    let templates_arg = templates.to_string_lossy().into_owned();
    let harness = install_final_frame_clock_harness(&lab);

    let output = lab.program_output_with_env(
        &harness,
        &[
            "--timeout-ms",
            "30000",
            "--invoke",
            "select",
            "--role",
            "dev",
            "--pin",
            "worker",
            "--templates-dir",
            &templates_arg,
        ],
        &[],
    );
    assert_eq!(
        output.status.code(),
        Some(2),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["schema"], "sum-route-invocation-v1");
    assert_eq!(result["state"], "timed-out");
    assert_eq!(result["exit_code"], 0);
    assert_eq!(result["output"], Value::Null);
    assert_eq!(
        result["diagnostics"],
        serde_json::json!(["helper-response-validation-timed-out"])
    );
}

#[test]
fn final_frame_deadline_marks_spawned_reserve_receipt_uncertain() {
    let lab = Lab::new();
    lab.install_real_binary();
    let harness = install_final_frame_clock_harness(&lab);
    let coordination = lab.root.join("coordination");
    let coordination_arg = coordination.to_string_lossy().into_owned();

    let output = lab.program_output_with_env(
        &harness,
        &[
            "--timeout-ms",
            "30000",
            "--invoke",
            "reserve",
            "--coordination-dir",
            &coordination_arg,
            "--task-id",
            "task",
            "--assignment-id",
            "attempt",
            "--role",
            "dev",
            "--template",
            "worker",
            "--policy-revision",
            "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
            "--template-revision",
            "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
        ],
        &[],
    );
    assert_eq!(
        output.status.code(),
        Some(2),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["schema"], "sum-route-invocation-v1");
    assert_eq!(result["state"], "timed-out");
    assert_eq!(result["exit_code"], 0);
    assert_eq!(result["output"], Value::Null);
    assert_eq!(
        result["diagnostics"],
        serde_json::json!([
            "helper-response-validation-timed-out",
            "reservation-effect-uncertain-reconcile-required"
        ])
    );
    assert_eq!(
        fs::read_dir(coordination.join("reservations"))
            .unwrap()
            .count(),
        1,
        "the spawned reserve mutation did not persist its reservation"
    );
}

#[test]
fn select_previous_fifo_fails_immediately_through_the_bounded_invocation() {
    let lab = Lab::new();
    lab.install_real_binary();
    let fifo = lab.root.join("previous.fifo");
    assert!(
        Command::new("mkfifo")
            .arg(&fifo)
            .status()
            .unwrap()
            .success()
    );
    let fifo_arg = fifo.to_string_lossy().into_owned();
    let started = std::time::Instant::now();
    let output = lab.invoke_output(&["select", "--role", "missing", "--previous", &fifo_arg]);
    assert!(
        started.elapsed() < std::time::Duration::from_secs(3),
        "FIFO input blocked the bounded invocation"
    );
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "failed");
}

fn output_with_timeout(command: &mut Command, timeout: Duration) -> (Output, bool) {
    command.stdout(Stdio::piped()).stderr(Stdio::piped());
    let mut child = command.spawn().unwrap();
    let started = Instant::now();
    let (status, timed_out) = loop {
        if let Some(status) = child.try_wait().unwrap() {
            break (status, false);
        }
        if started.elapsed() >= timeout {
            let _ = child.kill();
            break (child.wait().unwrap(), true);
        }
        std::thread::sleep(Duration::from_millis(10));
    };
    let mut stdout = Vec::new();
    let mut stderr = Vec::new();
    if let Some(mut pipe) = child.stdout.take() {
        pipe.read_to_end(&mut stdout).unwrap();
    }
    if let Some(mut pipe) = child.stderr.take() {
        pipe.read_to_end(&mut stderr).unwrap();
    }
    (
        Output {
            status,
            stdout,
            stderr,
        },
        timed_out,
    )
}

fn raw_probe_output(args: &[String]) -> Output {
    let mut command = Command::new(python_probe());
    command
        .arg(Path::new(env!("CARGO_MANIFEST_DIR")).join("discover.py"))
        .args(args);
    let (output, timed_out) = output_with_timeout(&mut command, Duration::from_secs(3));
    assert!(!timed_out, "path validation blocked on a special file");
    output
}

#[test]
fn fifo_and_special_file_path_references_fail_promptly_without_blocking() {
    let lab = Lab::new();
    let fifo = lab.root.join("path-reference.fifo");
    assert!(
        Command::new("mkfifo")
            .arg(&fifo)
            .status()
            .unwrap()
            .success()
    );
    let fifo_arg = fifo.to_string_lossy().into_owned();
    let target_arg = lab.target.to_string_lossy().into_owned();
    let checkout_arg = lab.checkout.to_string_lossy().into_owned();
    let symlink = lab.root.join("target-link");
    std::os::unix::fs::symlink(&fifo, &symlink).unwrap();
    let symlink_arg = symlink.to_string_lossy().into_owned();

    let cases = [
        vec![
            "--target".into(),
            fifo_arg.clone(),
            "--sum-checkout".into(),
            checkout_arg.clone(),
        ],
        vec![
            "--target".into(),
            symlink_arg,
            "--sum-checkout".into(),
            checkout_arg.clone(),
        ],
        vec![
            "--target".into(),
            target_arg.clone(),
            "--sum-checkout".into(),
            fifo_arg.clone(),
        ],
        vec![
            "--target".into(),
            target_arg,
            "--sum-skill".into(),
            fifo_arg,
        ],
    ];
    for args in cases {
        let started = Instant::now();
        let output = raw_probe_output(&args);
        assert!(
            started.elapsed() < Duration::from_secs(1),
            "path reference validation was not prompt: {args:?}"
        );
        assert_eq!(output.status.code(), Some(2), "{args:?}");
        assert!(output.stdout.is_empty(), "{args:?}");
        assert!(
            !String::from_utf8_lossy(&output.stderr).is_empty(),
            "{args:?}"
        );
    }
}

fn remainder_observation(provider: &str) -> Value {
    serde_json::json!({
        "schema_version": "v1",
        "provider": provider,
        "profile": "default",
        "account": {"binding": "verified", "last_observed": "fixture-account"},
        "source": {"kind": "fixture", "name": "fixture-source"},
        "observed_at": sum_route::remainder::current_time(),
        "freshness": "fresh",
        "outcome": "complete",
        "windows": [{
            "id": "daily",
            "scope": "account",
            "unit": "percent",
            "limits": [{"id": "remaining", "field": "remaining", "state": "defined", "amount": 75}]
        }]
    })
}

fn remainder_envelope(observation: &Value) -> Value {
    serde_json::json!({
        "schema_version": "v2",
        "outcome": "complete",
        "observations": [observation.clone()],
        "observation_metadata": [{
            "provider": observation["provider"],
            "profile": observation["profile"],
            "observed_at": observation["observed_at"],
            "source_binding": {
                "status": "established",
                "reference": "sbv1_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
            },
            "windows": {},
        }],
        "diagnostics": [],
    })
}

fn make_automatic_worker_template(templates: &Path) {
    let codex = templates.parent().unwrap().join("bin/codex");
    fs::write(
        templates.join("worker.md"),
        format!(
            "---\ndescription: test\ncommand: '{}' '--no-daemon' '--model' 'x' '-s' 'read-only' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'\nsubmit: enter\n---\nbody\n",
            codex.display()
        ),
    )
    .unwrap();
}

fn automatic_worker_policy(lab: &Lab, templates: &Path) -> PathBuf {
    let loaded = sum_route::template::load(templates, "worker").unwrap();
    let facts = sum_route::template::inspect(&loaded).unwrap();
    let mut approved = serde_json::json!({
        "executable": facts.executable,
        "permission": facts.permission,
        "launch_digest": facts.launch_digest,
    });
    if let Some(wrapper) = facts.env_wrapper {
        approved["env_wrapper"] = wrapper.into();
    }
    let policy = serde_json::json!({
        "version": 1,
        "templates": {
            "worker": {
                "capabilities": [],
                "quality": 3,
                "approved": approved,
            }
        },
        "roles": {
            "dev": {
                "preference": ["worker"],
                "fallback": "none",
                "unknown_quota": "allow",
            }
        },
    });
    let path = lab.root.join("automatic-policy.json");
    fs::write(&path, serde_json::to_string(&policy).unwrap()).unwrap();
    path
}

fn delayed_remainder_fixture(lab: &Lab, delay_seconds: u32) -> PathBuf {
    let evidence = lab.root.join("remainder-evidence.json");
    let observation = remainder_observation("codex");
    fs::write(
        &evidence,
        serde_json::to_string(&remainder_envelope(&observation)).unwrap(),
    )
    .unwrap();
    let producer = lab.root.join("remainder");
    fs::write(
        &producer,
        format!(
            "#!/bin/sh
sleep {delay_seconds}
cat '{}'
",
            evidence.display()
        ),
    )
    .unwrap();
    fs::set_permissions(&producer, fs::Permissions::from_mode(0o755)).unwrap();
    producer
}

#[test]
fn live_remainder_selection_uses_the_bounded_live_default_and_explicit_timeout_wins() {
    let lab = Lab::new();
    lab.install_real_binary();
    let templates = install_selecting_template(&lab);
    make_automatic_worker_template(&templates);
    let templates_arg = templates.to_string_lossy().into_owned();
    let policy = automatic_worker_policy(&lab, &templates);
    let policy_arg = policy.to_string_lossy().into_owned();
    let remainder = delayed_remainder_fixture(&lab, 6);
    let remainder_arg = remainder.to_string_lossy().into_owned();
    let live_args = vec![
        "select",
        "--role",
        "dev",
        "--policy",
        &policy_arg,
        "--templates-dir",
        &templates_arg,
        "--remainder-live",
        "codex",
        "--remainder-bin",
        &remainder_arg,
    ];

    let started = Instant::now();
    let output = lab.invoke_output(&live_args);
    assert!(
        started.elapsed() >= Duration::from_millis(5500),
        "the synthetic Remainder fixture did not run: {output:?}"
    );
    assert_eq!(
        output.status.code(),
        Some(0),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "completed");
    assert_eq!(result["output"]["outcome"], "selected");
    assert_eq!(result["output"]["template"], "worker");
    let worker = result["output"]["candidates"]
        .as_array()
        .unwrap()
        .iter()
        .find(|candidate| candidate["template"] == "worker")
        .unwrap();
    assert_eq!(worker["allowance"]["status"], "fresh", "{result}");
    assert_eq!(worker["allowance"]["provider"], "codex", "{result}");
    assert_eq!(
        worker["allowance"]["account_binding"], "verified",
        "{result}"
    );
    assert_eq!(worker["allowance"]["value"], "defined", "{result}");

    let mut timed_args = vec!["--timeout-ms", "1000", "--invoke"];
    timed_args.extend_from_slice(&live_args);
    let started = Instant::now();
    let output = lab.discover_output_with_env(&timed_args, &[]);
    assert!(
        started.elapsed() < Duration::from_secs(4),
        "explicit timeout did not bound live collection"
    );
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "timed-out");
}

#[test]
fn flag_shaped_policy_operand_keeps_the_non_live_default_deadline() {
    let lab = Lab::new();
    let real = lab.root.join("real-sum-route");
    fs::copy(env!("CARGO_BIN_EXE_sum-route"), &real).unwrap();
    fs::set_permissions(&real, fs::Permissions::from_mode(0o755)).unwrap();
    lab.install_script(&format!(
        "#!/bin/sh\nif [ \"$1\" = contract ]; then exec '{}' contract; fi\nsleep 6\nexec '{}' \"$@\"\n",
        real.display(), real.display()
    ));
    let templates = install_selecting_template(&lab);
    make_automatic_worker_template(&templates);
    let templates_arg = templates.to_string_lossy().into_owned();
    let policy = automatic_worker_policy(&lab, &templates);
    fs::copy(policy, lab.root.join("--remainder-live")).unwrap();

    let started = Instant::now();
    let output = lab.invoke_output_in_dir(
        &[
            "select",
            "--role",
            "dev",
            "--policy",
            "--remainder-live",
            "--templates-dir",
            &templates_arg,
        ],
        &lab.root,
    );
    let elapsed = started.elapsed();
    assert_eq!(
        output.status.code(),
        Some(2),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "timed-out", "{result}");
    assert!(
        elapsed >= Duration::from_millis(4500) && elapsed < Duration::from_millis(8000),
        "flag-shaped policy operand did not use the non-live default: {elapsed:?}"
    );
}

fn strict_launch_json(template: &str) -> Value {
    serde_json::json!({
        "template": template,
        "template_revision": "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
        "launch_digest": "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
        "executable_spec": "echo",
        "executable": "/bin/echo",
        "launch_executable": "/bin/echo",
        "executable_source": "path",
        "env_wrapper": null,
        "harness": "echo",
        "env_keys": [],
        "permission": "inherited",
        "no_daemon": false,
        "submit": null
    })
}

fn strict_decision_json(role: &str, outcome: &str) -> String {
    let mut value = serde_json::json!({
        "schema": "sum-route-decision-v1",
        "role": role,
        "outcome": outcome,
        "source": if outcome == "selected" { "user-pin" } else { "none" },
        "template": if outcome == "selected" { Value::from("worker") } else { Value::Null },
        "requested_pin": "worker",
        "argv_executable": null,
        "reasons": if outcome == "selected" { serde_json::json!(["user-pin"]) } else { serde_json::json!(["machine-unverified"]) },
        "observations": [],
        "machine": null,
        "project": null,
        "context": null,
        "require": [],
        "min_quality": null,
        "prefer_template": null,
        "prefer_machine": null,
        "effective_require": [],
        "effective_min_quality": 0,
        "argv_digest": null,
        "policy_revision": null,
        "facts_revision": null,
        "launch": Value::Null,
        "candidates": []
    });
    if outcome == "selected" {
        value["launch"] = strict_launch_json("worker");
    }
    value.to_string()
}

fn install_final_frame_clock_harness(lab: &Lab) -> PathBuf {
    let discover = Path::new(env!("CARGO_MANIFEST_DIR")).join("discover.py");
    let discover_literal = serde_json::to_string(discover.to_str().unwrap()).unwrap();
    let harness = lab.root.join("final-frame-clock.py");
    fs::write(
        &harness,
        format!(
            r#"import importlib.util
import sys

spec = importlib.util.spec_from_file_location("discover_under_test", {discover_literal})
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
real_dumps = module.strict_json_dumps
real_monotonic = module.time.monotonic

def advancing_dumps(value):
    module.strict_json_dumps = real_dumps
    rendered = real_dumps(value)
    module.time.monotonic = lambda: real_monotonic() + 120.0
    return rendered

module.strict_json_dumps = advancing_dumps
sys.exit(module.main())
"#
        ),
    )
    .unwrap();
    harness
}

fn install_branching_script(lab: &Lab, branches: &[(&str, String, i32)]) {
    let contract = valid_contract_json();
    let mut script = format!(
        "#!/bin/sh\nif [ \"$1\" = contract ]; then printf '%s\\n' '{}'; exit 0; fi\n",
        contract
    );
    for (command, output, status) in branches {
        script.push_str(&format!(
            "if [ \"$1\" = {command} ]; then printf '%s\\n' '{}'; exit {status}; fi\n",
            output
        ));
    }
    script.push_str("printf 'unexpected\\n'\nexit 9\n");
    lab.install_script(&script);
}

#[test]
fn invocation_outputs_are_bound_to_requested_operation_identity_and_schema() {
    let lab = Lab::new();
    install_branching_script(
        &lab,
        &[("select", strict_decision_json("different", "selected"), 0)],
    );
    let output = lab.invoke_output(&["select", "--role", "dev"]);
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "malformed-output");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|x| x == "helper-output-schema-mismatch")
    );

    install_branching_script(
        &lab,
        &[(
            "select",
            strict_decision_json("different", "no-eligible-route"),
            3,
        )],
    );
    let output = lab.invoke_output(&["select", "--role", "dev"]);
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "malformed-output");

    install_branching_script(
        &lab,
        &[("inspect", strict_launch_json("unrelated").to_string(), 0)],
    );
    let templates = lab.root.join("templates");
    fs::create_dir_all(&templates).unwrap();
    let output = lab.invoke_output(&[
        "inspect",
        "--templates-dir",
        templates.to_str().unwrap(),
        "worker",
    ]);
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "malformed-output");

    let invalid_reservation = serde_json::json!({
        "schema":"sum-route-reservation-v1",
        "reservation_id":"",
        "task_id":"task",
        "assignment_id":"attempt",
        "role":"dev",
        "template":"worker",
        "state":"nonsense"
    })
    .to_string();
    install_branching_script(&lab, &[("reserve", invalid_reservation, 0)]);
    let output = lab.invoke_output(&[
        "reserve",
        "--coordination-dir",
        lab.root.join("coordination").to_str().unwrap(),
        "--task-id",
        "task",
        "--assignment-id",
        "attempt",
        "--role",
        "dev",
        "--template",
        "worker",
        "--policy-revision",
        "policy",
        "--template-revision",
        "template",
    ]);
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "malformed-output");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|x| x == "reservation-effect-uncertain-reconcile-required")
    );
}

#[test]
fn check_reservations_preflight_output_is_parsed_not_trusted_by_status_alone() {
    let lab = Lab::new();
    install_branching_script(&lab, &[("check-reservations", "not json".to_string(), 0)]);
    let coordination = lab.root.join("coordination");
    fs::create_dir_all(&coordination).unwrap();
    fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
    let result = lab.discover(&["--coordination-dir", coordination.to_str().unwrap()]);
    assert_eq!(state(&result), "inaccessible-reservation");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|x| x == "reservation-check-malformed-output")
    );
}

#[test]
fn artifact_replacement_after_contract_is_detected_and_invoke_never_executes_it() {
    let lab = Lab::new();
    let marker = lab.root.join("replacement-ran");
    let replacement = lab.root.join("replacement.sh");
    fs::write(
        &replacement,
        format!("#!/bin/sh\nprintf x > '{}'\n", marker.display()),
    )
    .unwrap();
    let contract = valid_contract_json();
    lab.install_script(&format!(
        "#!/bin/sh\nif [ \"$1\" = contract ]; then cp '{}' \"$0.tmp\"; chmod 755 \"$0.tmp\"; mv \"$0.tmp\" \"$0\"; printf '%s\\n' '{}'; exit 0; fi\nprintf 'unexpected\\n'\n",
        replacement.display(), contract
    ));
    let output = lab.invoke_output(&["select", "--role", "dev"]);
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "incompatible");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|x| x == "artifact-changed-during-verification")
    );
    assert!(!marker.exists(), "the replacement artifact was executed");
}

#[test]
fn zero_timeout_is_a_clean_usage_error_and_oversized_decimals_fail_closed() {
    let lab = Lab::new();
    let output = lab.discover_output_with_env(&["--timeout-ms", "0"], &[]);
    assert_eq!(output.status.code(), Some(2));
    let stderr = String::from_utf8_lossy(&output.stderr);
    assert!(stderr.contains("--timeout-ms"), "{stderr}");
    assert!(!stderr.contains("Traceback"), "{stderr}");

    let contract = valid_contract_json().replace(
        "\"source_digest_algorithm\"",
        "\"future\":1e999999999999999999999,\"source_digest_algorithm\"",
    );
    install_branching_script(&lab, &[]);
    lab.install_script(&format!("#!/bin/sh\nprintf '%s\\n' '{}'\n", contract));
    let output = lab.discover_output_with_env(&[], &[]);
    assert_eq!(output.status.code(), Some(0));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(state(&result), "malformed-output");
}

#[test]
fn valid_reservation_receipt_and_filtered_read_pass_strict_invocation_validation() {
    let lab = Lab::new();
    lab.install_real_binary();
    let coordination = lab.root.join("coordination");
    let coordination_arg = coordination.to_string_lossy().into_owned();
    let output = lab.invoke_output(&[
        "reserve",
        "--coordination-dir",
        &coordination_arg,
        "--task-id",
        "task",
        "--assignment-id",
        "attempt",
        "--role",
        "dev",
        "--template",
        "worker",
        "--policy-revision",
        "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
        "--template-revision",
        "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
    ]);
    assert_eq!(
        output.status.code(),
        Some(0),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "completed");
    let id = result["output"]["reservation_id"]
        .as_str()
        .unwrap()
        .to_string();

    let output = lab.invoke_output(&[
        "reservations",
        "--coordination-dir",
        &coordination_arg,
        "--reservation-id",
        &id,
    ]);
    assert_eq!(output.status.code(), Some(0));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "completed");
    assert_eq!(result["output"].as_array().unwrap().len(), 1);
    assert_eq!(result["output"][0]["reservation_id"], id);
}

fn valid_reservation_json_with_padding(padding: usize) -> String {
    let mut value = serde_json::json!({
        "schema":"sum-route-reservation-v1",
        "reservation_id":"rsv_valid",
        "task_id":"task",
        "assignment_id":"attempt",
        "role":"dev",
        "template":"worker",
        "pool_key":"pool",
        "pool_keys":["pool"],
        "policy_revision":"policy",
        "template_revision":"template",
        "state":"reserved",
        "estimate":null,
        "repository":null,
        "checkout":null,
        "limits":{"total":null,"per_repository":null,"per_pool":null,"per_checkout":null},
        "created_at":"2026-01-01T00:00:00Z",
        "updated_at":"2026-01-01T00:00:00Z"
    });
    if padding > 0 {
        value["future_padding"] = Value::from("x".repeat(padding));
    }
    value.to_string()
}

fn reserve_invocation_args(lab: &Lab) -> Vec<String> {
    [
        "reserve",
        "--coordination-dir",
        lab.root.join("coordination").to_str().unwrap(),
        "--task-id",
        "task",
        "--assignment-id",
        "attempt",
        "--role",
        "dev",
        "--template",
        "worker",
        "--policy-revision",
        "policy",
        "--template-revision",
        "template",
    ]
    .into_iter()
    .map(str::to_string)
    .collect()
}

#[test]
fn mutating_output_loss_and_envelope_fallback_carry_uncertain_effect_evidence() {
    let lab = Lab::new();
    let oversized = valid_reservation_json_with_padding(70_000);
    install_branching_script(&lab, &[("reserve", oversized, 0)]);
    let args = reserve_invocation_args(&lab);
    let refs: Vec<&str> = args.iter().map(String::as_str).collect();
    let output = lab.invoke_output(&refs);
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "malformed-output");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|x| x == "helper-output-oversized")
    );
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|x| x == "reservation-effect-uncertain-reconcile-required")
    );

    let base = valid_reservation_json_with_padding(0).len();
    let receipt = valid_reservation_json_with_padding(65_400 - base);
    assert!(
        receipt.len() < 65_536,
        "receipt fixture must pass the input byte bound"
    );
    install_branching_script(&lab, &[("reserve", receipt, 0)]);
    let output = lab.invoke_output(&refs);
    assert_eq!(output.status.code(), Some(2));
    assert!(
        output.stdout.len() <= 65_536,
        "fallback envelope exceeded the byte bound"
    );
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["schema"], "sum-route-invocation-v1");
    assert_eq!(result["state"], "malformed-output");
    assert_eq!(result["output"], Value::Null);
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|x| x == "json-output-oversized-or-unserializable")
    );
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|x| x == "reservation-effect-uncertain-reconcile-required")
    );
}

#[test]
fn utf16_contract_bytes_are_rejected_as_wire_format_not_decoded_as_json() {
    let lab = Lab::new();
    let encoder = lab.root.join("utf16-contract.py");
    let contract = valid_contract_json();
    fs::write(
        &encoder,
        format!(
            "import sys\nsys.stdout.buffer.write('{}'.encode('utf-16'))\n",
            contract
        ),
    )
    .unwrap();
    lab.install_script(&format!("#!/bin/sh\npython3 '{}'\n", encoder.display()));
    let output = lab.discover_output_with_env(&[], &[]);
    assert_eq!(output.status.code(), Some(0));
    assert!(!String::from_utf8_lossy(&output.stderr).contains("Traceback"));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(state(&result), "malformed-output");
}

fn write_discovery_legacy_reservation(
    coordination: &Path,
    id: &str,
    key_count: usize,
    target_len: usize,
) {
    let reservations = coordination.join("reservations");
    fs::create_dir_all(&reservations).unwrap();
    fs::set_permissions(coordination, fs::Permissions::from_mode(0o700)).unwrap();
    fs::set_permissions(&reservations, fs::Permissions::from_mode(0o700)).unwrap();
    let keys: Vec<String> = (0..key_count)
        .map(|index| format!("{:03}-{}", index, "x".repeat(497)))
        .collect();
    let mut record = serde_json::json!({
        "schema": "sum-route-reservation-v1",
        "reservation_id": id,
        "task_id": "legacy-task",
        "assignment_id": format!("assignment-{id}"),
        "role": "build",
        "template": "template",
        "pool_key": keys[0],
        "pool_keys": keys,
        "policy_revision": "policy",
        "template_revision": "template",
        "state": "reserved",
        "estimate": null,
        "repository": null,
        "checkout": null,
        "limits": {"total": null, "per_repository": null, "per_pool": null, "per_checkout": null},
        "created_at": "2026-01-01T00:00:00Z",
        "updated_at": "2026-01-01T00:00:00Z"
    });
    let initial_len = serde_json::to_vec_pretty(&record).unwrap().len();
    let padding = target_len
        .checked_sub(initial_len + 1)
        .expect("legacy fixture target length is too small");
    record["task_id"] = format!("legacy-task-{}", "t".repeat(padding)).into();
    let bytes = serde_json::to_vec_pretty(&record).unwrap();
    assert_eq!(bytes.len(), target_len);
    let path = reservations.join(format!("{id}.json"));
    fs::write(&path, bytes).unwrap();
    fs::set_permissions(&path, fs::Permissions::from_mode(0o600)).unwrap();
}

fn legacy_reserve_args(coordination: &Path) -> Vec<String> {
    [
        "reserve",
        "--coordination-dir",
        coordination.to_str().unwrap(),
        "--task-id",
        "after-legacy",
        "--assignment-id",
        "after-legacy",
        "--role",
        "build",
        "--template",
        "template",
        "--policy-revision",
        "policy",
        "--template-revision",
        "template",
        "--total-limit",
        "1",
    ]
    .into_iter()
    .map(str::to_string)
    .collect()
}

#[test]
fn bounded_invocation_inspects_and_settles_both_legacy_oversized_record_sizes() {
    let lab = Lab::new();
    lab.install_real_binary();
    let coordination = lab.root.join("legacy-coordination");
    write_discovery_legacy_reservation(&coordination, "rsv_legacy070", 70, 36_903);
    write_discovery_legacy_reservation(&coordination, "rsv_legacy145", 145, 75_304);
    let coordination_arg = coordination.to_string_lossy().into_owned();

    let output = lab.invoke_output(&[
        "reservations",
        "--coordination-dir",
        &coordination_arg,
        "--reservation-id",
        "rsv_legacy145",
        "--limit",
        "1",
    ]);
    assert_eq!(
        output.status.code(),
        Some(0),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    assert!(output.stdout.len() < 8_192);
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "completed");
    let record = &result["output"][0];
    assert_eq!(record["reservation_id"], "rsv_legacy145");
    assert_eq!(record["pool_keys_count"], 145);
    assert!(record.get("pool_keys").is_none());
    assert!(
        record["pool_keys_digest"]
            .as_str()
            .unwrap()
            .starts_with("sha256:")
    );

    let reserve_args = legacy_reserve_args(&coordination);
    let reserve_refs: Vec<&str> = reserve_args.iter().map(String::as_str).collect();
    let blocked = lab.invoke_output(&reserve_refs);
    assert_eq!(blocked.status.code(), Some(2));
    let blocked_result: Value = serde_json::from_slice(&blocked.stdout).unwrap();
    assert!(
        blocked_result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item.as_str().unwrap().contains("total-limit-full"))
    );

    for (subcommand, id, extra, expected_state, count) in [
        (
            "reconcile",
            "rsv_legacy070",
            vec!["--evidence", "failed"],
            "failed",
            70,
        ),
        (
            "reconcile",
            "rsv_legacy145",
            vec!["--evidence", "settled"],
            "settled",
            145,
        ),
    ] {
        let mut args = vec![
            subcommand,
            "--coordination-dir",
            &coordination_arg,
            "--reservation-id",
            id,
        ];
        args.extend(extra);
        let output = lab.invoke_output(&args);
        assert_eq!(
            output.status.code(),
            Some(0),
            "{subcommand}: stderr {}",
            String::from_utf8_lossy(&output.stderr)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "completed");
        assert_eq!(result["output"]["state"], expected_state);
        assert_eq!(result["output"]["pool_keys_count"], count);
        assert!(result["output"].get("pool_keys").is_none());
    }

    let persisted: Value = serde_json::from_slice(
        &fs::read(coordination.join("reservations/rsv_legacy145.json")).unwrap(),
    )
    .unwrap();
    assert_eq!(persisted["pool_keys"].as_array().unwrap().len(), 145);
    assert!(persisted.get("pool_keys_count").is_none());

    let admitted = lab.invoke_output(&reserve_refs);
    assert_eq!(
        admitted.status.code(),
        Some(0),
        "stderr: {}",
        String::from_utf8_lossy(&admitted.stderr)
    );
}

fn reservation_receipt_with_state(state: Value) -> String {
    let mut value: Value = serde_json::from_str(&valid_reservation_json_with_padding(0)).unwrap();
    value["state"] = state;
    value.to_string()
}

#[test]
fn wrong_receipt_json_types_fail_closed_with_structured_uncertainty() {
    let lab = Lab::new();
    install_branching_script(
        &lab,
        &[(
            "reserve",
            reservation_receipt_with_state(serde_json::json!({})),
            0,
        )],
    );
    let args = reserve_invocation_args(&lab);
    let refs: Vec<&str> = args.iter().map(String::as_str).collect();
    let output = lab.invoke_output(&refs);
    assert_eq!(output.status.code(), Some(2));
    assert!(!output.stdout.is_empty());
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "malformed-output");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|x| x == "helper-output-schema-mismatch")
    );
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|x| x == "reservation-effect-uncertain-reconcile-required")
    );
    assert!(!String::from_utf8_lossy(&output.stderr).contains("Traceback"));

    let mut decision: Value =
        serde_json::from_str(&strict_decision_json("dev", "selected")).unwrap();
    decision["source"] = serde_json::json!([]);
    install_branching_script(&lab, &[("select", decision.to_string(), 0)]);
    let output = lab.invoke_output(&["select", "--role", "dev"]);
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "malformed-output");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|x| x == "helper-output-schema-mismatch")
    );
}

#[test]
fn commit_revisions_and_reconcile_terminal_state_are_bound_to_the_request() {
    let lab = Lab::new();
    let coordination = lab.root.join("coordination");
    let coordination_arg = coordination.to_string_lossy().into_owned();
    for (flag, key) in [
        ("--policy-revision", "policy_revision"),
        ("--template-revision", "template_revision"),
    ] {
        let mut receipt: Value =
            serde_json::from_str(&valid_reservation_json_with_padding(0)).unwrap();
        receipt["state"] = "active".into();
        receipt[key] = "mismatched".into();
        install_branching_script(&lab, &[("commit", receipt.to_string(), 0)]);
        let output = lab.invoke_output(&[
            "commit",
            "--coordination-dir",
            &coordination_arg,
            "--reservation-id",
            "rsv_valid",
            "--policy-revision",
            "policy",
            "--template-revision",
            "template",
        ]);
        assert_eq!(output.status.code(), Some(2), "{flag}");
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "malformed-output", "{flag}");
    }

    let receipt = reservation_receipt_with_state(Value::from("reserved"));
    install_branching_script(&lab, &[("reconcile", receipt, 0)]);
    let output = lab.invoke_output(&[
        "reconcile",
        "--coordination-dir",
        &coordination_arg,
        "--reservation-id",
        "rsv_valid",
        "--evidence",
        "settled",
    ]);
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "malformed-output");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|x| x == "reservation-effect-uncertain-reconcile-required")
    );
}

fn fixed_argv_digest(parts: &[&str]) -> String {
    let mut input = Vec::new();
    sum_route::digest::append_length_prefixed(&mut input, b"sum-route-argv-v2");
    for part in parts {
        sum_route::digest::append_length_prefixed(&mut input, part.as_bytes());
    }
    sum_route::digest::bytes(&input)
}

fn fixed_argv_decision_json(source: &str, launch_template: &str, matching_launch: bool) -> String {
    let program = "/bin/echo";
    let canonical_executable = fs::canonicalize(program).unwrap();
    let argv_digest = fixed_argv_digest(&[program]);
    let launch_digest = if matching_launch {
        argv_digest.clone()
    } else {
        format!("sha256:{}", "d".repeat(64))
    };
    let mut launch = strict_launch_json(launch_template);
    launch["executable_spec"] = program.into();
    launch["executable"] = canonical_executable.to_string_lossy().into_owned().into();
    launch["launch_executable"] = program.into();
    launch["executable_source"] = "absolute".into();
    launch["template_revision"] = launch_digest.clone().into();
    launch["launch_digest"] = launch_digest.into();
    serde_json::json!({
        "schema": "sum-route-decision-v1",
        "role": "dev",
        "outcome": "selected",
        "source": source,
        "template": null,
        "requested_pin": null,
        "argv_executable": program,
        "reasons": ["helpers-pin", "argv"],
        "observations": [],
        "machine": null,
        "project": null,
        "context": null,
        "require": [],
        "min_quality": null,
        "prefer_template": null,
        "prefer_machine": null,
        "effective_require": [],
        "effective_min_quality": 0,
        "argv_digest": argv_digest,
        "policy_revision": null,
        "facts_revision": null,
        "launch": launch,
        "candidates": []
    })
    .to_string()
}

#[test]
fn fixed_argv_receipts_require_helper_pin_source_and_matching_launch_identity() {
    let lab = Lab::new();
    let helpers = lab.root.join("helpers-fixed-argv.json");
    fs::write(
        &helpers,
        serde_json::json!({"dev": {"argv": ["/bin/echo"]}}).to_string(),
    )
    .unwrap();
    let helpers_arg = helpers.to_string_lossy().into_owned();
    install_branching_script(
        &lab,
        &[(
            "select",
            fixed_argv_decision_json("helpers-pin", "argv", true),
            0,
        )],
    );
    let output = lab.invoke_output(&["select", "--role", "dev", "--helpers", &helpers_arg]);
    assert_eq!(
        output.status.code(),
        Some(0),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );

    let mut wrong_executable: Value =
        serde_json::from_str(&fixed_argv_decision_json("helpers-pin", "argv", true)).unwrap();
    wrong_executable["launch"]["executable_spec"] = "/bin/false".into();
    let mut pinned: Value =
        serde_json::from_str(&fixed_argv_decision_json("helpers-pin", "argv", true)).unwrap();
    pinned["requested_pin"] = "worker".into();
    for contradictory in [
        fixed_argv_decision_json("user-pin", "argv", true),
        fixed_argv_decision_json("helpers-pin", "worker", true),
        fixed_argv_decision_json("helpers-pin", "argv", false),
        wrong_executable.to_string(),
        pinned.to_string(),
    ] {
        install_branching_script(&lab, &[("select", contradictory, 0)]);
        let output = lab.invoke_output(&["select", "--role", "dev", "--helpers", &helpers_arg]);
        assert_eq!(output.status.code(), Some(2));
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "malformed-output");
    }
}

#[test]
fn reservation_ids_must_be_unique_and_strictly_increasing() {
    let lab = Lab::new();
    let receipt = valid_reservation_json_with_padding(0);
    install_branching_script(
        &lab,
        &[("reservations", format!("[{receipt},{receipt}]"), 0)],
    );
    let output = lab.invoke_output(&[
        "reservations",
        "--coordination-dir",
        lab.root.join("coordination").to_str().unwrap(),
    ]);
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "malformed-output");
}

#[test]
fn helper_option_scanner_respects_valued_flag_boundaries() {
    let lab = Lab::new();
    lab.install_real_binary();
    let output = lab.invoke_output(&[
        "select",
        "--role",
        "build",
        "--templates-dir",
        "--role",
        "--machine",
        "fixture",
    ]);
    assert_eq!(
        output.status.code(),
        Some(3),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "no-eligible");
    assert_eq!(result["output"]["role"], "build");
}

#[test]
fn exit_three_envelope_overflow_is_an_invocation_failure_not_no_eligible() {
    let lab = Lab::new();
    let mut decision: Value =
        serde_json::from_str(&strict_decision_json("dev", "no-eligible-route")).unwrap();
    decision["future_padding"] = Value::from("");
    let base_len = decision.to_string().len();
    decision["future_padding"] = Value::from("x".repeat(65_530 - base_len));
    let payload = decision.to_string();
    assert_eq!(payload.len(), 65_530);
    install_branching_script(&lab, &[("select", payload, 3)]);
    let output = lab.invoke_output(&["select", "--role", "dev"]);
    assert_eq!(output.status.code(), Some(2));
    assert!(output.stdout.len() <= 65_536);
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["schema"], "sum-route-invocation-v1");
    assert_eq!(result["state"], "malformed-output");
    assert_eq!(result["output"], Value::Null);
    assert_eq!(result["exit_code"], 3);
}

#[test]
fn discovery_envelope_overflow_keeps_the_complete_discovery_schema() {
    let lab = Lab::new();
    let mut contract: Value = serde_json::from_str(&valid_contract_json()).unwrap();
    contract["future_padding"] = Value::from("");
    let base_len = contract.to_string().len();
    contract["future_padding"] = Value::from("x".repeat(65_535 - base_len));
    assert_eq!(contract.to_string().len(), 65_535);
    lab.install_script(&format!("#!/bin/sh\nprintf '%s\\n' '{}'\n", contract));
    let output = lab.discover_output_with_env(&[], &[]);
    assert_eq!(output.status.code(), Some(0));
    assert!(output.stdout.len() <= 65_536);
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["schema"], "sum-route-discovery-v1");
    assert_eq!(result["state"], "malformed-output");
    for key in [
        "available",
        "target",
        "sum_checkout",
        "routing_policy",
        "artifact",
        "helper",
        "contract",
        "reservation",
        "diagnostics",
    ] {
        assert!(result.get(key).is_some(), "missing {key}: {result}");
    }
}

#[test]
fn invocation_frames_are_utf8_bytes_independent_of_pythonioencoding() {
    let lab = Lab::new();
    let mut receipt: Value = serde_json::from_str(&valid_reservation_json_with_padding(0)).unwrap();
    receipt["future_padding"] = Value::from("é");
    install_branching_script(&lab, &[("reserve", receipt.to_string(), 0)]);
    let args = reserve_invocation_args(&lab);
    let mut extra = vec!["--invoke".to_string()];
    extra.extend(args);
    let refs: Vec<&str> = extra.iter().map(String::as_str).collect();
    let output =
        lab.discover_output_with_env(&refs, &[("PYTHONIOENCODING", "latin-1".to_string())]);
    assert_eq!(
        output.status.code(),
        Some(0),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let stdout = String::from_utf8(output.stdout.clone()).unwrap();
    assert!(stdout.contains('é'), "{stdout}");
    assert!(output.stdout.contains(&0xc3));
}

#[test]
fn symlinked_release_parent_is_detected_even_when_executable_bytes_are_identical() {
    let lab = Lab::new();
    let marker = lab.root.join("parent-symlink-ran");
    let contract = valid_contract_json();
    lab.install_script(&format!(
        "#!/bin/sh\nif [ \"$1\" = contract ]; then release=$(dirname \"$0\"); target=$(dirname \"$release\"); mv \"$release\" \"$target/release-real\"; ln -s \"$target/release-real\" \"$release\"; printf '%s\\n' '{}'; exit 0; fi\nprintf x > '{}'\nexit 0\n",
        contract,
        marker.display()
    ));
    let output = lab.invoke_output(&["select", "--role", "dev"]);
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "incompatible");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|x| x == "artifact-changed-during-verification")
    );
    assert!(
        !marker.exists(),
        "the artifact behind a symlinked parent executed"
    );
}

#[test]
fn real_fixed_argv_selection_passes_strict_validation_without_exposing_raw_argv() {
    let lab = Lab::new();
    lab.install_real_binary();
    let templates = install_selecting_template(&lab);
    let codex = templates.parent().unwrap().join("bin/codex");
    let helpers = lab.root.join("helpers.json");
    fs::write(
        &helpers,
        serde_json::json!({"review": {"argv": [codex.to_string_lossy(), "--no-daemon"]}})
            .to_string(),
    )
    .unwrap();
    for command in ["select", "explain"] {
        let mut args = vec![
            command,
            "--role",
            "review",
            "--helpers",
            helpers.to_str().unwrap(),
        ];
        if command == "explain" {
            args.push("--json");
        }
        let output = lab.invoke_output(&args);
        assert_eq!(
            output.status.code(),
            Some(0),
            "{command} stderr: {}",
            String::from_utf8_lossy(&output.stderr)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "completed", "{command}: {result}");
        assert_eq!(result["output"]["source"], "helpers-pin");
        assert_eq!(result["output"]["template"], Value::Null);
        assert_eq!(result["output"]["requested_pin"], Value::Null);
        assert_eq!(result["output"]["launch"]["template"], "argv");
        assert_eq!(
            result["output"]["launch"]["template_revision"],
            result["output"]["argv_digest"]
        );
        assert!(result["output"]["launch"].get("argv").is_none());
    }
}

#[test]
fn stale_reconcile_cannot_reopen_terminal_records_after_capacity_is_reassigned() {
    let lab = Lab::new();
    lab.install_real_binary();
    for (terminal_evidence, stale_evidence) in [("settled", "uncertain"), ("failed", "live")] {
        let coordination = lab.root.join(format!("coordination-{terminal_evidence}"));
        let coordination_arg = coordination.to_string_lossy().into_owned();
        let checkout_arg = lab.target.to_string_lossy().into_owned();
        let reserve = |assignment: &str| {
            let args = vec![
                "reserve",
                "--coordination-dir",
                &coordination_arg,
                "--task-id",
                "task",
                "--assignment-id",
                assignment,
                "--role",
                "dev",
                "--template",
                "worker",
                "--policy-revision",
                "policy",
                "--template-revision",
                "template",
                "--checkout",
                &checkout_arg,
                "--total-limit",
                "1",
            ];
            let output = lab.invoke_output(&args);
            assert_eq!(
                output.status.code(),
                Some(0),
                "reserve {assignment}: {}",
                String::from_utf8_lossy(&output.stderr)
            );
            let result: Value = serde_json::from_slice(&output.stdout).unwrap();
            assert_eq!(result["state"], "completed");
            result["output"]["reservation_id"]
                .as_str()
                .unwrap()
                .to_string()
        };

        let first = reserve(&format!("first-{terminal_evidence}"));
        let output = lab.invoke_output(&[
            "reconcile",
            "--coordination-dir",
            &coordination_arg,
            "--reservation-id",
            &first,
            "--evidence",
            terminal_evidence,
        ]);
        assert_eq!(output.status.code(), Some(0));
        let replacement = reserve(&format!("replacement-{terminal_evidence}"));

        let output = lab.invoke_output(&[
            "reconcile",
            "--coordination-dir",
            &coordination_arg,
            "--reservation-id",
            &first,
            "--evidence",
            stale_evidence,
        ]);
        assert_eq!(
            output.status.code(),
            Some(0),
            "stale {stale_evidence}: {}",
            String::from_utf8_lossy(&output.stderr)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "completed");
        assert_eq!(result["output"]["state"], terminal_evidence);

        let output = lab.invoke_output(&[
            "reservations",
            "--coordination-dir",
            &coordination_arg,
            "--reservation-id",
            &replacement,
        ]);
        assert_eq!(output.status.code(), Some(0));
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["output"][0]["state"], "reserved");
    }
}

#[test]
fn stale_reconcile_receipts_accept_unchanged_released_terminal_state() {
    let lab = Lab::new();
    lab.install_real_binary();
    let coordination = lab.root.join("coordination-released");
    let coordination_arg = coordination.to_string_lossy().into_owned();
    let args = vec![
        "reserve",
        "--coordination-dir",
        &coordination_arg,
        "--task-id",
        "task",
        "--assignment-id",
        "released-attempt",
        "--role",
        "dev",
        "--template",
        "worker",
        "--policy-revision",
        "policy",
        "--template-revision",
        "template",
    ];
    let output = lab.invoke_output(&args);
    assert_eq!(output.status.code(), Some(0));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    let id = result["output"]["reservation_id"]
        .as_str()
        .unwrap()
        .to_string();
    let output = lab.invoke_output(&[
        "release",
        "--coordination-dir",
        &coordination_arg,
        "--reservation-id",
        &id,
        "--expect-state",
        "reserved",
        "--expect-assignment-id",
        "released-attempt",
        "--expect-role",
        "dev",
        "--expect-template",
        "worker",
    ]);
    assert_eq!(output.status.code(), Some(0));

    for evidence in ["live", "uncertain"] {
        let output = lab.invoke_output(&[
            "reconcile",
            "--coordination-dir",
            &coordination_arg,
            "--reservation-id",
            &id,
            "--evidence",
            evidence,
        ]);
        assert_eq!(
            output.status.code(),
            Some(0),
            "{evidence}: {}",
            String::from_utf8_lossy(&output.stderr)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "completed");
        assert_eq!(result["output"]["state"], "released");
    }
}

#[test]
fn explicit_pin_receipts_must_name_the_requested_pin_and_matching_template() {
    let lab = Lab::new();
    let invoke = |expected| {
        let output = lab.invoke_output(&["select", "--role", "dev", "--pin", "required"]);
        assert_eq!(output.status.code(), Some(expected));
        serde_json::from_slice::<Value>(&output.stdout).unwrap()
    };

    let mut mismatched: Value =
        serde_json::from_str(&strict_decision_json("dev", "selected")).unwrap();
    mismatched["requested_pin"] = "other".into();
    mismatched["template"] = "other".into();
    mismatched["launch"] = strict_launch_json("other");
    install_branching_script(&lab, &[("select", mismatched.to_string(), 0)]);
    assert_eq!(invoke(2)["state"], "malformed-output");

    let mut mismatched_refusal: Value =
        serde_json::from_str(&strict_decision_json("dev", "no-eligible-route")).unwrap();
    mismatched_refusal["requested_pin"] = "other".into();
    install_branching_script(&lab, &[("select", mismatched_refusal.to_string(), 3)]);
    assert_eq!(invoke(2)["state"], "malformed-output");

    let mut matching: Value =
        serde_json::from_str(&strict_decision_json("dev", "selected")).unwrap();
    matching["requested_pin"] = "required".into();
    matching["template"] = "required".into();
    matching["launch"] = strict_launch_json("required");
    install_branching_script(&lab, &[("select", matching.to_string(), 0)]);
    let result = invoke(0);
    assert_eq!(result["state"], "completed");
    assert_eq!(result["output"]["template"], "required");

    let mut matching_refusal: Value =
        serde_json::from_str(&strict_decision_json("dev", "no-eligible-route")).unwrap();
    matching_refusal["requested_pin"] = "required".into();
    install_branching_script(&lab, &[("select", matching_refusal.to_string(), 3)]);
    let result = invoke(3);
    assert_eq!(result["state"], "no-eligible");
    assert_eq!(result["output"]["requested_pin"], "required");
}

#[test]
fn missing_absolute_inspect_executable_is_a_valid_diagnostic_not_malformed_output() {
    let lab = Lab::new();
    lab.install_real_binary();
    let templates = lab.root.join("templates-missing");
    fs::create_dir_all(&templates).unwrap();
    let missing = lab.root.join("missing-bin/codex");
    fs::write(
        templates.join("worker.md"),
        format!(
            "---\ndescription: test\ncommand: '\''{}'\'' '--no-daemon' '--model' 'x' '-s' 'read-only' '-a' 'never'\n---\nbody\n",
            missing.display()
        ),
    )
    .unwrap();
    let output = lab.invoke_output(&[
        "inspect",
        "--templates-dir",
        templates.to_str().unwrap(),
        "worker",
    ]);
    assert_eq!(
        output.status.code(),
        Some(0),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "completed");
    assert_eq!(result["output"]["executable_source"], "missing");
    assert_eq!(result["output"]["executable"], Value::Null);
    assert_eq!(result["output"]["launch_executable"], Value::Null);
}

#[test]
fn artifact_change_during_failed_reservation_preflight_wins_over_lock_classification() {
    let lab = Lab::new();
    let coordination = lab.root.join("coordination");
    fs::create_dir_all(&coordination).unwrap();
    fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
    let contract = valid_contract_json();
    lab.install_script(&format!(
        "#!/bin/sh\nif [ \"$1\" = contract ]; then printf '%s\\n' '{}'; exit 0; fi\nif [ \"$1\" = check-reservations ]; then release=$(dirname \"$0\"); target=$(dirname \"$release\"); mv \"$release\" \"$target/release-real\"; ln -s \"$target/release-real\" \"$release\"; printf 'lock is held\\n' >&2; exit 1; fi\nprintf 'unexpected\\n' >&2\nexit 9\n",
        contract
    ));
    let output =
        lab.discover_output_with_env(&["--coordination-dir", coordination.to_str().unwrap()], &[]);
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "incompatible");
    assert!(
        result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|x| x == "artifact-changed-during-verification")
    );
}

#[test]
fn terminal_release_and_cross_terminal_reconcile_receipts_are_accepted_unchanged() {
    let lab = Lab::new();
    lab.install_real_binary();
    for terminal in ["settled", "failed"] {
        let coordination = lab.root.join(format!("coordination-terminal-{terminal}"));
        let coordination_arg = coordination.to_string_lossy().into_owned();
        let reserve = vec![
            "reserve",
            "--coordination-dir",
            &coordination_arg,
            "--task-id",
            "task",
            "--assignment-id",
            "terminal-attempt",
            "--role",
            "dev",
            "--template",
            "worker",
            "--policy-revision",
            "policy",
            "--template-revision",
            "template",
            "--checkout",
            lab.target.to_str().unwrap(),
            "--total-limit",
            "1",
        ];
        let output = lab.invoke_output(&reserve);
        assert_eq!(
            output.status.code(),
            Some(0),
            "reserve {terminal}: {}",
            String::from_utf8_lossy(&output.stderr)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        let id = result["output"]["reservation_id"]
            .as_str()
            .unwrap()
            .to_string();

        let output = lab.invoke_output(&[
            "reconcile",
            "--coordination-dir",
            &coordination_arg,
            "--reservation-id",
            &id,
            "--evidence",
            terminal,
        ]);
        assert_eq!(output.status.code(), Some(0));

        let replacement_assignment = format!("replacement-{terminal}");
        let replacement = vec![
            "reserve",
            "--coordination-dir",
            &coordination_arg,
            "--task-id",
            "task",
            "--assignment-id",
            replacement_assignment.as_str(),
            "--role",
            "dev",
            "--template",
            "worker",
            "--policy-revision",
            "policy",
            "--template-revision",
            "template",
            "--checkout",
            lab.target.to_str().unwrap(),
            "--total-limit",
            "1",
        ];
        let output = lab.invoke_output(&replacement);
        assert_eq!(
            output.status.code(),
            Some(0),
            "replacement {terminal}: {}",
            String::from_utf8_lossy(&output.stderr)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        let replacement_id = result["output"]["reservation_id"]
            .as_str()
            .unwrap()
            .to_string();

        let output = lab.invoke_output(&[
            "release",
            "--coordination-dir",
            &coordination_arg,
            "--reservation-id",
            &id,
            "--expect-state",
            terminal,
        ]);
        assert_eq!(
            output.status.code(),
            Some(0),
            "release {terminal}: {}",
            String::from_utf8_lossy(&output.stderr)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "completed");
        assert_eq!(result["output"]["state"], terminal);

        let cross_evidence = if terminal == "settled" {
            "failed"
        } else {
            "settled"
        };
        let output = lab.invoke_output(&[
            "reconcile",
            "--coordination-dir",
            &coordination_arg,
            "--reservation-id",
            &id,
            "--evidence",
            cross_evidence,
        ]);
        assert_eq!(
            output.status.code(),
            Some(0),
            "cross reconcile {terminal}: {}",
            String::from_utf8_lossy(&output.stderr)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "completed");
        assert_eq!(result["output"]["state"], terminal);

        let output = lab.invoke_output(&[
            "reservations",
            "--coordination-dir",
            &coordination_arg,
            "--reservation-id",
            &replacement_id,
        ]);
        assert_eq!(output.status.code(), Some(0));
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["output"][0]["state"], "reserved");
    }
}

#[test]
fn unpinned_invocations_reject_replayed_user_pin_receipts() {
    let lab = Lab::new();
    for command in ["select", "explain"] {
        for (outcome, exit_code) in [("selected", 0), ("no-eligible-route", 3)] {
            let mut replay: Value =
                serde_json::from_str(&strict_decision_json("dev", outcome)).unwrap();
            replay["source"] = "user-pin".into();
            replay["requested_pin"] = "replayed".into();
            if outcome == "selected" {
                replay["template"] = "replayed".into();
                replay["launch"] = strict_launch_json("replayed");
            } else {
                replay["template"] = Value::Null;
                replay["launch"] = Value::Null;
                replay["reasons"] = serde_json::json!(["pinned-template-unavailable"]);
            }
            install_branching_script(&lab, &[(command, replay.to_string(), exit_code)]);
            let mut args = vec![command, "--role", "dev"];
            if command == "explain" {
                args.push("--json");
            }
            let output = lab.invoke_output(&args);
            assert_eq!(
                output.status.code(),
                Some(2),
                "{command} {outcome}: {}",
                String::from_utf8_lossy(&output.stderr)
            );
            let result: Value = serde_json::from_slice(&output.stdout).unwrap();
            assert_eq!(result["state"], "malformed-output");
        }
    }
}

#[test]
fn genuine_helpers_template_pin_remains_valid_without_a_user_pin() {
    let lab = Lab::new();
    lab.install_real_binary();
    let templates = install_selecting_template(&lab);
    let helpers = lab.root.join("helpers-template.json");
    fs::write(
        &helpers,
        serde_json::json!({"dev": {"template": "worker"}}).to_string(),
    )
    .unwrap();
    let output = lab.invoke_output(&[
        "select",
        "--role",
        "dev",
        "--templates-dir",
        templates.to_str().unwrap(),
        "--helpers",
        helpers.to_str().unwrap(),
    ]);
    assert_eq!(
        output.status.code(),
        Some(0),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "completed");
    assert_eq!(result["output"]["source"], "helpers-pin");
    assert_eq!(result["output"]["requested_pin"], "worker");
}

#[test]
fn missing_inspect_executable_keys_must_be_present_as_explicit_nulls() {
    let lab = Lab::new();
    for omitted in ["executable", "launch_executable"] {
        let mut receipt = strict_launch_json("worker");
        receipt["executable"] = Value::Null;
        receipt["launch_executable"] = Value::Null;
        receipt["executable_source"] = "missing".into();
        receipt.as_object_mut().unwrap().remove(omitted);
        install_branching_script(&lab, &[("inspect", receipt.to_string(), 0)]);
        let output = lab.invoke_output(&["inspect", "worker"]);
        assert_eq!(
            output.status.code(),
            Some(2),
            "omitted {omitted}: {}",
            String::from_utf8_lossy(&output.stderr)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "malformed-output");
    }

    let mut receipt = strict_launch_json("worker");
    receipt["executable"] = Value::Null;
    receipt["launch_executable"] = Value::Null;
    receipt["executable_source"] = "missing".into();
    install_branching_script(&lab, &[("inspect", receipt.to_string(), 0)]);
    let output = lab.invoke_output(&["inspect", "worker"]);
    assert_eq!(
        output.status.code(),
        Some(0),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
}

fn write_historical_identity_reservation(
    coordination: &Path,
    id: &str,
    assignment: &str,
    state: &str,
) {
    let reservations = coordination.join("reservations");
    fs::create_dir_all(&reservations).unwrap();
    fs::set_permissions(coordination, fs::Permissions::from_mode(0o700)).unwrap();
    fs::set_permissions(&reservations, fs::Permissions::from_mode(0o700)).unwrap();
    let record = serde_json::json!({
        "schema":"sum-route-reservation-v1",
        "reservation_id":id,
        "task_id":"task",
        "assignment_id":assignment,
        "role":"dev",
        "template":"worker",
        "pool_key":"pool",
        "pool_keys":["pool"],
        "policy_revision":"policy",
        "template_revision":"template",
        "state":state,
        "estimate":null,
        "repository":null,
        "checkout":null,
        "limits":{"total":null,"per_repository":null,"per_pool":null,"per_checkout":null},
        "created_at":"2026-01-01T00:00:00Z",
        "updated_at":"2026-01-01T00:00:00Z"
    });
    let path = reservations.join(format!("{id}.json"));
    fs::write(&path, serde_json::to_string_pretty(&record).unwrap()).unwrap();
    fs::set_permissions(&path, fs::Permissions::from_mode(0o600)).unwrap();
}

#[test]
fn persisted_empty_and_oversized_identities_fail_preflight_and_bounded_reads_together() {
    let lab = Lab::new();
    lab.install_real_binary();
    for (index, assignment) in [String::new(), "é".repeat(257)].into_iter().enumerate() {
        let coordination = lab
            .root
            .join(format!("coordination-invalid-identity-{index}"));
        write_historical_identity_reservation(
            &coordination,
            "rsv_invalid",
            &assignment,
            if index == 0 { "released" } else { "reserved" },
        );
        let coordination_arg = coordination.to_string_lossy().into_owned();
        for command in ["check-reservations", "reservations"] {
            let direct = Command::new(&lab.artifact)
                .args([command, "--coordination-dir", &coordination_arg])
                .output()
                .unwrap();
            assert_eq!(
                direct.status.code(),
                Some(2),
                "{command} accepted invalid persisted identity {assignment:?}"
            );
        }
        let result = lab.discover(&["--coordination-dir", &coordination_arg]);
        assert_eq!(state(&result), "inaccessible-reservation");
        let output = lab.invoke_output(&[
            "reservations",
            "--coordination-dir",
            &coordination_arg,
            "--reservation-id",
            "rsv_invalid",
        ]);
        assert_eq!(
            output.status.code(),
            Some(2),
            "bounded exact read accepted invalid persisted identity {assignment:?}"
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_ne!(result["state"], "completed");
        assert_eq!(result["output"], Value::Null);
    }
}

fn helpers_template_decision_json(
    outcome: &str,
    pin: &str,
    receipt_template: Option<&str>,
) -> String {
    let mut value: Value = serde_json::from_str(&strict_decision_json("dev", outcome)).unwrap();
    value["source"] = "helpers-pin".into();
    value["requested_pin"] = pin.into();
    if outcome == "selected" {
        let template = receipt_template.expect("selected fixed-template receipt names a template");
        value["template"] = template.into();
        value["launch"] = strict_launch_json(template);
        value["reasons"] = serde_json::json!(["helpers-pin"]);
    } else {
        value["template"] = Value::Null;
        value["launch"] = Value::Null;
        value["reasons"] = serde_json::json!(["pinned-template-unavailable"]);
    }
    value.to_string()
}

#[test]
fn helpers_template_receipts_are_bound_to_the_requested_role_and_helpers_file() {
    let lab = Lab::new();
    let helpers = lab.root.join("helpers-template-binding.json");
    fs::write(
        &helpers,
        serde_json::json!({"dev": {"template": "worker"}}).to_string(),
    )
    .unwrap();
    let mismatch = lab.root.join("helpers-template-mismatch.json");
    fs::write(
        &mismatch,
        serde_json::json!({"dev": {"template": "other"}}).to_string(),
    )
    .unwrap();
    let helpers_arg = helpers.to_string_lossy().into_owned();
    let mismatch_arg = mismatch.to_string_lossy().into_owned();

    for command in ["select", "explain"] {
        let invoke = |output: &str, exit_code: i32, helpers_path: Option<&str>| {
            install_branching_script(&lab, &[(command, output.to_string(), exit_code)]);
            let mut args = vec![command, "--role", "dev"];
            if command == "explain" {
                args.push("--json");
            }
            if let Some(path) = helpers_path {
                args.extend(["--helpers", path]);
            }
            let output = lab.invoke_output(&args);
            serde_json::from_slice::<Value>(&output.stdout).unwrap()
        };

        let selected = helpers_template_decision_json("selected", "worker", Some("worker"));
        assert_eq!(invoke(&selected, 0, None)["state"], "malformed-output");
        assert_eq!(
            invoke(&selected, 0, Some(&mismatch_arg))["state"],
            "malformed-output"
        );
        assert_eq!(
            invoke(&selected, 0, Some(&helpers_arg))["state"],
            "completed"
        );

        let wrong_identity = helpers_template_decision_json("selected", "worker", Some("other"));
        assert_eq!(
            invoke(&wrong_identity, 0, Some(&helpers_arg))["state"],
            "malformed-output"
        );

        let invalid = lab
            .root
            .join(format!("helpers-template-null-{command}.json"));
        fs::write(
            &invalid,
            serde_json::json!({"dev": {"template": "worker", "argv": null}}).to_string(),
        )
        .unwrap();
        let invalid_arg = invalid.to_string_lossy().into_owned();
        assert_eq!(
            invoke(&selected, 0, Some(&invalid_arg))["state"],
            "malformed-output"
        );

        let refusal = helpers_template_decision_json("no-eligible-route", "worker", None);
        assert_eq!(invoke(&refusal, 3, None)["state"], "malformed-output");
        assert_eq!(
            invoke(&refusal, 3, Some(&mismatch_arg))["state"],
            "malformed-output"
        );
        assert_eq!(
            invoke(&refusal, 3, Some(&helpers_arg))["state"],
            "no-eligible"
        );
    }
}

#[test]
fn genuine_helpers_template_refusal_remains_valid_without_template_identity() {
    let lab = Lab::new();
    lab.install_real_binary();
    let templates = install_selecting_template(&lab);
    let helpers = lab.root.join("helpers-template-refusal.json");
    fs::write(
        &helpers,
        serde_json::json!({"dev": {"template": "missing"}}).to_string(),
    )
    .unwrap();
    let output = lab.invoke_output(&[
        "select",
        "--role",
        "dev",
        "--templates-dir",
        templates.to_str().unwrap(),
        "--helpers",
        helpers.to_str().unwrap(),
    ]);
    assert_eq!(
        output.status.code(),
        Some(3),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "no-eligible");
    assert_eq!(result["output"]["source"], "helpers-pin");
    assert_eq!(result["output"]["requested_pin"], "missing");
}

#[test]
fn historical_base_identity_records_remain_available_count_capacity_and_reconcile() {
    let lab = Lab::new();
    lab.install_real_binary();
    for (index, assignment) in [" ", "\u{001c}", "\u{001c}\u{2003}"]
        .into_iter()
        .enumerate()
    {
        let released_coordination = lab
            .root
            .join(format!("coordination-released-identity-{index}"));
        write_historical_identity_reservation(
            &released_coordination,
            "rsv_released",
            assignment,
            "released",
        );
        let released_arg = released_coordination.to_string_lossy().into_owned();
        let direct = Command::new(&lab.artifact)
            .args(["check-reservations", "--coordination-dir", &released_arg])
            .output()
            .unwrap();
        assert_eq!(
            direct.status.code(),
            Some(0),
            "released check {assignment:?}: {}",
            String::from_utf8_lossy(&direct.stderr)
        );
        let result = lab.discover(&["--coordination-dir", &released_arg]);
        assert_eq!(
            state(&result),
            "available",
            "released discovery {assignment:?}: {result}"
        );
        let fresh_args = vec![
            "reserve".to_string(),
            "--coordination-dir".into(),
            released_arg.clone(),
            "--task-id".into(),
            "after-historical".into(),
            "--assignment-id".into(),
            format!("after-historical-{index}"),
            "--role".into(),
            "dev".into(),
            "--template".into(),
            "worker".into(),
            "--policy-revision".into(),
            "policy".into(),
            "--template-revision".into(),
            "template".into(),
        ];
        let fresh = Command::new(&lab.artifact)
            .args(&fresh_args)
            .output()
            .unwrap();
        assert_eq!(
            fresh.status.code(),
            Some(0),
            "fresh reservation {assignment:?}: {}",
            String::from_utf8_lossy(&fresh.stderr)
        );

        let reserved_coordination = lab
            .root
            .join(format!("coordination-reserved-identity-{index}"));
        write_historical_identity_reservation(
            &reserved_coordination,
            "rsv_historical",
            assignment,
            "reserved",
        );
        let reserved_arg = reserved_coordination.to_string_lossy().into_owned();
        let direct = Command::new(&lab.artifact)
            .args(["check-reservations", "--coordination-dir", &reserved_arg])
            .output()
            .unwrap();
        assert_eq!(
            direct.status.code(),
            Some(0),
            "reserved check {assignment:?}: {}",
            String::from_utf8_lossy(&direct.stderr)
        );
        let result = lab.discover(&["--coordination-dir", &reserved_arg]);
        assert_eq!(
            state(&result),
            "available",
            "reserved discovery {assignment:?}: {result}"
        );
        let output = lab.invoke_output(&[
            "reservations",
            "--coordination-dir",
            &reserved_arg,
            "--reservation-id",
            "rsv_historical",
        ]);
        assert_eq!(
            output.status.code(),
            Some(0),
            "bounded exact read {assignment:?}: {}",
            String::from_utf8_lossy(&output.stderr)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "completed");
        assert_eq!(result["output"].as_array().unwrap().len(), 1);
        assert_eq!(result["output"][0]["assignment_id"], assignment);

        let mut capped_args = vec![
            "reserve".to_string(),
            "--coordination-dir".into(),
            reserved_arg.clone(),
            "--task-id".into(),
            "capacity-probe".into(),
            "--assignment-id".into(),
            format!("capacity-probe-{index}"),
            "--role".into(),
            "dev".into(),
            "--template".into(),
            "worker".into(),
            "--policy-revision".into(),
            "policy".into(),
            "--template-revision".into(),
            "template".into(),
            "--total-limit".into(),
            "1".into(),
        ];
        let capped = Command::new(&lab.artifact)
            .args(&capped_args)
            .output()
            .unwrap();
        assert_eq!(
            capped.status.code(),
            Some(2),
            "capacity not counted for {assignment:?}"
        );
        assert!(
            String::from_utf8_lossy(&capped.stderr).contains("total-limit-full"),
            "capacity {assignment:?}: {}",
            String::from_utf8_lossy(&capped.stderr)
        );

        let output = lab.invoke_output(&[
            "reconcile",
            "--coordination-dir",
            &reserved_arg,
            "--reservation-id",
            "rsv_historical",
            "--evidence",
            "settled",
        ]);
        assert_eq!(
            output.status.code(),
            Some(0),
            "bounded reconcile {assignment:?}: {}",
            String::from_utf8_lossy(&output.stderr)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "completed");
        assert_eq!(result["output"]["state"], "settled");
        assert_eq!(result["output"]["assignment_id"], assignment);
        capped_args[6] = format!("capacity-after-settle-{index}");
        let fresh = Command::new(&lab.artifact)
            .args(&capped_args)
            .output()
            .unwrap();
        assert_eq!(
            fresh.status.code(),
            Some(0),
            "released capacity {assignment:?}: {}",
            String::from_utf8_lossy(&fresh.stderr)
        );
    }
}

#[test]
fn genuine_policy_success_and_refusal_pass_bounded_validation_for_both_verbs() {
    let lab = Lab::new();
    lab.install_real_binary();
    let templates = install_selecting_template(&lab);
    let codex = templates.parent().unwrap().join("bin/codex");
    fs::write(
        templates.join("worker.md"),
        format!(
            "---\ndescription: test\ncommand: '{}' '--no-daemon' '--model' 'x' '-s' 'read-only' '-a' 'never' '-c' 'approvals_reviewer=\"user\"' '-c' 'web_search=\"disabled\"'\nsubmit: enter\n---\nbody\n",
            codex.display()
        ),
    )
    .unwrap();
    let templates_arg = templates.to_string_lossy().into_owned();
    let inspect = Command::new(&lab.artifact)
        .args(["inspect", "worker", "--templates-dir", &templates_arg])
        .output()
        .unwrap();
    assert_eq!(inspect.status.code(), Some(0));
    let facts: Value = serde_json::from_slice(&inspect.stdout).unwrap();
    let write_policy = |name: &str, min_quality: u32| {
        let path = lab.root.join(name);
        fs::write(
            &path,
            serde_json::json!({
                "version": 1,
                "templates": {
                    "worker": {
                        "capabilities": [],
                        "quality": 0,
                        "approved": {
                            "executable": facts["executable"],
                            "env_wrapper": facts["env_wrapper"],
                            "permission": facts["permission"],
                            "launch_digest": facts["launch_digest"]
                        }
                    }
                },
                "roles": {"dev": {"preference": ["worker"], "min_quality": min_quality}}
            })
            .to_string(),
        )
        .unwrap();
        path.to_string_lossy().into_owned()
    };
    let success_policy = write_policy("routing-success.json", 0);
    let refusal_policy = write_policy("routing-refusal.json", 1);
    let automatic_helpers = lab.root.join("helpers-automatic-policy.json");
    fs::write(
        &automatic_helpers,
        serde_json::json!({"dev": {"auto": true}}).to_string(),
    )
    .unwrap();
    let automatic_helpers_arg = automatic_helpers.to_string_lossy().into_owned();
    for command in ["select", "explain"] {
        for (policy, expected_exit, expected_state) in [
            (&success_policy, 0, "completed"),
            (&refusal_policy, 3, "no-eligible"),
        ] {
            let mut args = vec![
                command,
                "--role",
                "dev",
                "--templates-dir",
                &templates_arg,
                "--policy",
                policy,
            ];
            if command == "explain" {
                args.push("--json");
            }
            let output = lab.invoke_output(&args);
            assert_eq!(
                output.status.code(),
                Some(expected_exit),
                "stdout: {}",
                String::from_utf8_lossy(&output.stdout)
            );
            let result: Value = serde_json::from_slice(&output.stdout).unwrap();
            assert_eq!(result["state"], expected_state);
            assert_eq!(result["output"]["source"], "policy");

            args.extend(["--helpers", &automatic_helpers_arg]);
            let output = lab.invoke_output(&args);
            assert_eq!(
                output.status.code(),
                Some(expected_exit),
                "automatic helpers stdout: {}",
                String::from_utf8_lossy(&output.stdout)
            );
            let result: Value = serde_json::from_slice(&output.stdout).unwrap();
            assert_eq!(result["state"], expected_state);
            assert_eq!(result["output"]["source"], "policy");
        }
    }
}

fn invoke_decision_receipt(
    lab: &Lab,
    command: &str,
    receipt: &str,
    exit_code: i32,
    helpers: Option<&Path>,
) -> Value {
    install_branching_script(lab, &[(command, receipt.to_string(), exit_code)]);
    let mut args = vec![command, "--role", "dev"];
    if command == "explain" {
        args.push("--json");
    }
    let helpers_arg;
    if let Some(path) = helpers {
        helpers_arg = path.to_string_lossy().into_owned();
        args.extend(["--helpers", &helpers_arg]);
    }
    let output = lab.invoke_output(&args);
    serde_json::from_slice(&output.stdout).unwrap()
}

#[test]
fn versioned_helpers_documents_are_role_local_through_bounded_verbs() {
    let lab = Lab::new();
    let valid = lab.root.join("helpers-versioned.json");
    fs::write(
        &valid,
        r#"{"version":1,"roles":{"dev":{"template":"worker"},"sibling":{"template":"a","template":"b","bad":1}}}"#,
    )
    .unwrap();

    let legacy = lab.root.join("helpers-legacy-role-local.json");
    fs::write(
        &legacy,
        r#"{"dev":{"template":"worker"},"sibling":{"template":"a","template":"b","bad":1}}"#,
    )
    .unwrap();

    for command in ["select", "explain"] {
        let selected = helpers_template_decision_json("selected", "worker", Some("worker"));
        for helpers in [&valid, &legacy] {
            let result = invoke_decision_receipt(&lab, command, &selected, 0, Some(helpers));
            assert_eq!(result["state"], "completed", "{command}: {result}");
        }

        let refusal = helpers_template_decision_json("no-eligible-route", "missing", None);
        let unavailable = lab
            .root
            .join(format!("helpers-versioned-missing-{command}.json"));
        fs::write(
            &unavailable,
            r#"{"version":1,"roles":{"dev":{"template":"missing"}}}"#,
        )
        .unwrap();
        let result = invoke_decision_receipt(&lab, command, &refusal, 3, Some(&unavailable));
        assert_eq!(result["state"], "no-eligible", "{command}: {result}");

        for (name, document) in [
            (
                "missing-version",
                r#"{"roles":{"dev":{"template":"worker"}}}"#,
            ),
            (
                "mixed-legacy",
                r#"{"version":1,"roles":{"dev":{"template":"worker"}},"legacy":{"template":"worker"}}"#,
            ),
            (
                "duplicate-envelope",
                r#"{"version":1,"version":1,"roles":{"dev":{"template":"worker"}}}"#,
            ),
            (
                "duplicate-requested-field",
                r#"{"version":1,"roles":{"dev":{"template":"worker","template":"worker"}}}"#,
            ),
            (
                "malformed-requested-role",
                r#"{"version":1,"roles":{"dev":{"template":"worker","argv":null}}}"#,
            ),
        ] {
            let path = lab.root.join(format!("helpers-{name}-{command}.json"));
            fs::write(&path, document).unwrap();
            let result = invoke_decision_receipt(&lab, command, &selected, 0, Some(&path));
            assert_eq!(
                result["state"], "malformed-output",
                "{command} {name}: {result}"
            );
        }
    }
}

#[test]
fn versioned_fixed_argv_selection_uses_the_complete_configured_argv_digest() {
    let lab = Lab::new();
    let helpers = lab.root.join("helpers-versioned-argv.json");
    fs::write(
        &helpers,
        r#"{"version":1,"roles":{"dev":{"argv":["/bin/echo"]}}}"#,
    )
    .unwrap();
    for command in ["select", "explain"] {
        let receipt = fixed_argv_decision_json("helpers-pin", "argv", true);
        let result = invoke_decision_receipt(&lab, command, &receipt, 0, Some(&helpers));
        assert_eq!(result["state"], "completed", "{command}: {result}");
    }
}

#[test]
fn fixed_argv_selection_accepts_canonical_identity_through_symlinked_bin_directory() {
    for command in ["select", "explain"] {
        let lab = Lab::new();
        lab.install_real_binary();
        let usr_bin = lab.root.join("usr/bin");
        fs::create_dir_all(&usr_bin).unwrap();
        let real_program = usr_bin.join("codex");
        fs::write(&real_program, "#!/bin/sh\nexit 0\n").unwrap();
        fs::set_permissions(&real_program, fs::Permissions::from_mode(0o755)).unwrap();
        std::os::unix::fs::symlink(&usr_bin, lab.root.join("bin")).unwrap();
        let linked_program = lab.root.join("bin/codex");
        assert_ne!(fs::canonicalize(&linked_program).unwrap(), linked_program);

        let linked_program_arg = linked_program.to_string_lossy().into_owned();
        let helpers = lab.root.join("helpers-symlinked-bin.json");
        fs::write(
            &helpers,
            serde_json::json!({
                "version": 1,
                "roles": {"dev": {"argv": [linked_program_arg, "--no-daemon"]}}
            })
            .to_string(),
        )
        .unwrap();

        let mut args = vec![
            command,
            "--role",
            "dev",
            "--helpers",
            helpers.to_str().unwrap(),
        ];
        if command == "explain" {
            args.push("--json");
        }
        let output = lab.invoke_output(&args);
        assert_eq!(
            output.status.code(),
            Some(0),
            "{command} stderr: {}",
            String::from_utf8_lossy(&output.stderr)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "completed", "{command}: {result}");
        assert_eq!(
            result["output"]["launch"]["launch_executable"],
            linked_program.to_string_lossy().as_ref()
        );
        assert_eq!(
            result["output"]["launch"]["executable"],
            fs::canonicalize(&linked_program)
                .unwrap()
                .to_string_lossy()
                .as_ref()
        );

        let mut uncanonical = result["output"].clone();
        uncanonical["launch"]["executable"] = linked_program.to_string_lossy().as_ref().into();
        install_branching_script(&lab, &[(command, uncanonical.to_string(), 0)]);
        let output = lab.invoke_output(&args);
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(
            result["state"], "malformed-output",
            "{command} uncanonical executable mutation: {result}"
        );
    }
}

#[test]
fn fixed_helper_entries_take_precedence_over_policy_receipts() {
    let lab = Lab::new();
    let fixed_template = lab.root.join("helpers-fixed-template.json");
    fs::write(
        &fixed_template,
        serde_json::json!({"dev": {"template": "worker"}}).to_string(),
    )
    .unwrap();
    let fixed_argv = lab.root.join("helpers-fixed-argv.json");
    fs::write(
        &fixed_argv,
        serde_json::json!({"dev": {"argv": ["/bin/echo"]}}).to_string(),
    )
    .unwrap();
    let automatic = lab.root.join("helpers-automatic.json");
    fs::write(
        &automatic,
        serde_json::json!({"dev": {"auto": true}}).to_string(),
    )
    .unwrap();

    let mut policy_selection: Value =
        serde_json::from_str(&strict_decision_json("dev", "selected")).unwrap();
    policy_selection["source"] = "policy".into();
    policy_selection["requested_pin"] = Value::Null;
    let mut policy_refusal: Value =
        serde_json::from_str(&strict_decision_json("dev", "no-eligible-route")).unwrap();
    policy_refusal["source"] = "policy".into();
    policy_refusal["requested_pin"] = Value::Null;
    let mut machine_refusal: Value =
        serde_json::from_str(&strict_decision_json("dev", "no-eligible-route")).unwrap();
    machine_refusal["requested_pin"] = Value::Null;

    for command in ["select", "explain"] {
        for (receipt, exit_code) in [(&policy_selection, 0), (&policy_refusal, 3)] {
            for helpers in [&fixed_template, &fixed_argv] {
                let result = invoke_decision_receipt(
                    &lab,
                    command,
                    &receipt.to_string(),
                    exit_code,
                    Some(helpers),
                );
                assert_eq!(result["state"], "malformed-output", "{command}: {result}");
            }
            let result = invoke_decision_receipt(
                &lab,
                command,
                &receipt.to_string(),
                exit_code,
                Some(&automatic),
            );
            assert_ne!(result["state"], "malformed-output", "{command}: {result}");
        }
        let result = invoke_decision_receipt(
            &lab,
            command,
            &machine_refusal.to_string(),
            3,
            Some(&fixed_template),
        );
        assert_eq!(result["state"], "no-eligible", "{command}: {result}");
        assert_eq!(result["output"]["source"], "none");
    }

    let real_lab = Lab::new();
    real_lab.install_real_binary();
    let templates = install_selecting_template(&real_lab);
    let real_helpers = real_lab.root.join("helpers-fixed-template.json");
    fs::write(
        &real_helpers,
        serde_json::json!({"dev": {"template": "worker"}}).to_string(),
    )
    .unwrap();
    for command in ["select", "explain"] {
        let mut args = vec![
            command,
            "--role",
            "dev",
            "--machine",
            "unverified-remote",
            "--templates-dir",
            templates.to_str().unwrap(),
            "--helpers",
            real_helpers.to_str().unwrap(),
        ];
        if command == "explain" {
            args.push("--json");
        }
        let output = real_lab.invoke_output(&args);
        assert_eq!(output.status.code(), Some(3), "{command}");
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "no-eligible", "{command}: {result}");
        assert_eq!(result["output"]["source"], "none");
        assert!(
            result["output"]["reasons"]
                .as_array()
                .unwrap()
                .iter()
                .any(|reason| reason == "machine-unverified"),
            "{command}: {result}"
        );
    }
}

#[test]
fn genuine_wrapped_fixed_argv_selection_and_missing_executable_refusal_pass() {
    for missing in [false, true] {
        let lab = Lab::new();
        lab.install_real_binary();
        let templates = install_selecting_template(&lab);
        let codex = if missing {
            lab.root.join("missing-bin/codex")
        } else {
            templates.parent().unwrap().join("bin/codex")
        };
        let helpers = lab.root.join("helpers-wrapped-argv.json");
        fs::write(
            &helpers,
            serde_json::json!({
                "version": 1,
                "roles": {
                    "dev": {"argv": ["/usr/bin/env", "SUM_ROUTE_TEST=1", codex.to_string_lossy(), "--no-daemon"]}
                }
            })
            .to_string(),
        )
        .unwrap();
        for command in ["select", "explain"] {
            let mut args = vec![
                command,
                "--role",
                "dev",
                "--templates-dir",
                templates.to_str().unwrap(),
                "--helpers",
                helpers.to_str().unwrap(),
            ];
            if command == "explain" {
                args.push("--json");
            }
            let output = lab.invoke_output(&args);
            assert_eq!(
                output.status.code(),
                Some(if missing { 3 } else { 0 }),
                "{command} missing={missing} stdout: {} stderr: {}",
                String::from_utf8_lossy(&output.stdout),
                String::from_utf8_lossy(&output.stderr)
            );
            let result: Value = serde_json::from_slice(&output.stdout).unwrap();
            assert_eq!(
                result["state"],
                if missing { "no-eligible" } else { "completed" },
                "{command}: {result}"
            );
            assert_eq!(result["output"]["source"], "helpers-pin");
            assert_eq!(
                result["output"]["argv_executable"],
                codex.to_string_lossy().as_ref()
            );
            let wrapper = fs::canonicalize("/usr/bin/env").unwrap();
            assert_eq!(
                result["output"]["launch"]["env_wrapper"],
                wrapper.to_string_lossy().as_ref()
            );
        }
    }
}

#[test]
fn fixed_argv_refusals_validate_supplied_identity_but_allow_real_inspection_failure_omissions() {
    let lab = Lab::new();
    let helpers = lab.root.join("helpers-fixed-argv-refusal.json");
    fs::write(
        &helpers,
        serde_json::json!({"dev": {"argv": ["/bin/echo"]}}).to_string(),
    )
    .unwrap();

    let mut omitted: Value =
        serde_json::from_str(&fixed_argv_decision_json("helpers-pin", "argv", true)).unwrap();
    omitted["outcome"] = "no-eligible-route".into();
    omitted["argv_executable"] = Value::Null;
    omitted["launch"] = Value::Null;
    omitted["reasons"] = serde_json::json!(["pinned-argv-unavailable", "template-malformed"]);

    let mut wrong_launch = omitted.clone();
    wrong_launch["argv_executable"] = "/bin/echo".into();
    wrong_launch["launch"] = strict_launch_json("worker");
    wrong_launch["launch"]["executable_spec"] = "/bin/echo".into();
    wrong_launch["launch"]["template_revision"] = omitted["argv_digest"].clone();
    wrong_launch["launch"]["launch_digest"] = omitted["argv_digest"].clone();

    let mut wrong_executable = omitted.clone();
    wrong_executable["argv_executable"] = "/bin/false".into();

    let mut wrong_top_level = omitted.clone();
    wrong_top_level["template"] = "worker".into();

    for command in ["select", "explain"] {
        let result =
            invoke_decision_receipt(&lab, command, &omitted.to_string(), 3, Some(&helpers));
        assert_eq!(result["state"], "no-eligible", "{command}: {result}");
        for contradictory in [&wrong_launch, &wrong_executable, &wrong_top_level] {
            let result = invoke_decision_receipt(
                &lab,
                command,
                &contradictory.to_string(),
                3,
                Some(&helpers),
            );
            assert_eq!(result["state"], "malformed-output", "{command}: {result}");
        }
    }
}

#[test]
fn reservation_identity_bound_is_exactly_512_utf8_bytes() {
    let lab = Lab::new();
    for (name, assignment, expected_exit, expected_state) in [
        ("exact", "é".repeat(256), 0, "completed"),
        ("over", "é".repeat(257), 2, "malformed-output"),
    ] {
        let mut receipt: Value =
            serde_json::from_str(&valid_reservation_json_with_padding(0)).unwrap();
        receipt["assignment_id"] = assignment.clone().into();
        install_branching_script(&lab, &[("reserve", receipt.to_string(), 0)]);
        let mut args = reserve_invocation_args(&lab);
        if let Some(index) = args.iter().position(|value| value == "--assignment-id") {
            args[index + 1] = assignment.clone();
        }
        let refs: Vec<&str> = args.iter().map(String::as_str).collect();
        let output = lab.invoke_output(&refs);
        assert_eq!(output.status.code(), Some(expected_exit), "{name}");
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], expected_state, "{name}: {result}");
    }
}

#[test]
fn helpers_input_uses_the_helper_input_depth_boundary_for_unrelated_roles() {
    let lab = Lab::new();
    lab.install_real_binary();
    let templates = install_selecting_template(&lab);
    let helpers = lab.root.join("helpers-deep-sibling.json");
    let templates_arg = templates.to_string_lossy().into_owned();
    let helpers_arg = helpers.to_string_lossy().into_owned();

    for depth in [65, 126] {
        let nested = format!("{}1{}", "[".repeat(depth), "]".repeat(depth));
        let document = format!(r#"{{"dev":{{"template":"worker"}},"sibling":{nested}}}"#);
        fs::write(&helpers, document).unwrap();
        for command in ["select", "explain"] {
            let mut args = vec![
                command,
                "--role",
                "dev",
                "--templates-dir",
                &templates_arg,
                "--helpers",
                &helpers_arg,
            ];
            if command == "explain" {
                args.push("--json");
            }
            let direct = Command::new(&lab.artifact).args(&args).output().unwrap();
            assert_eq!(
                direct.status.code(),
                Some(0),
                "direct {command} depth {depth} stderr: {}",
                String::from_utf8_lossy(&direct.stderr)
            );
            let output = lab.invoke_output(&args);
            assert_eq!(
                output.status.code(),
                Some(0),
                "bounded {command} depth {depth} stderr: {}",
                String::from_utf8_lossy(&output.stderr)
            );
            let result: Value = serde_json::from_slice(&output.stdout).unwrap();
            assert_eq!(result["state"], "completed", "{command}: {result}");
            assert_eq!(result["output"]["source"], "helpers-pin");
        }
    }

    let nested = format!("{}1{}", "[".repeat(127), "]".repeat(127));
    let document = format!(r#"{{"dev":{{"template":"worker"}},"sibling":{nested}}}"#);
    fs::write(&helpers, document).unwrap();
    for command in ["select", "explain"] {
        let mut args = vec![
            command,
            "--role",
            "dev",
            "--templates-dir",
            &templates_arg,
            "--helpers",
            &helpers_arg,
        ];
        if command == "explain" {
            args.push("--json");
        }
        let direct = Command::new(&lab.artifact).args(&args).output().unwrap();
        assert_eq!(direct.status.code(), Some(2), "direct {command} boundary");
        let output = lab.invoke_output(&args);
        assert_eq!(output.status.code(), Some(2), "bounded {command} boundary");
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "failed", "{command}: {result}");
    }
}

#[test]
fn policy_provenance_requires_reachable_automatic_selection() {
    let lab = Lab::new();
    let automatic = lab.root.join("helpers-policy-automatic.json");
    fs::write(&automatic, r#"{"dev":{"auto":true}}"#).unwrap();
    let missing_role = lab.root.join("helpers-policy-missing-role.json");
    fs::write(&missing_role, r#"{"other":{"auto":true}}"#).unwrap();
    let invalid_entry = lab.root.join("helpers-policy-invalid-entry.json");
    fs::write(
        &invalid_entry,
        r#"{"dev":{"template":"worker","argv":null}}"#,
    )
    .unwrap();
    let fixed_template = lab.root.join("helpers-policy-fixed-template.json");
    fs::write(&fixed_template, r#"{"dev":{"template":"worker"}}"#).unwrap();
    let fixed_argv = lab.root.join("helpers-policy-fixed-argv.json");
    fs::write(&fixed_argv, r#"{"dev":{"argv":["/bin/echo"]}}"#).unwrap();
    let deep_fixed = lab.root.join("helpers-policy-deep-fixed.json");
    let nested = format!("{}1{}", "[".repeat(65), "]".repeat(65));
    fs::write(
        &deep_fixed,
        format!(r#"{{"dev":{{"template":"worker"}},"sibling":{nested}}}"#),
    )
    .unwrap();
    let malformed = lab.root.join("helpers-policy-malformed.json");
    fs::write(&malformed, r#"{"dev":{"auto":true}"#).unwrap();
    let overflowing_number = lab.root.join("helpers-policy-overflowing-number.json");
    fs::write(
        &overflowing_number,
        r#"{"dev":{"auto":true},"sibling":1e400}"#,
    )
    .unwrap();
    let unpaired_surrogate = lab.root.join("helpers-policy-unpaired-surrogate.json");
    fs::write(
        &unpaired_surrogate,
        r#"{"dev":{"auto":true},"sibling":"\ud800"}"#,
    )
    .unwrap();
    let deep_automatic = lab.root.join("helpers-policy-deep-automatic.json");
    fs::write(
        &deep_automatic,
        format!(r#"{{"dev":{{"auto":true}},"sibling":{nested}}}"#),
    )
    .unwrap();
    let unreadable = lab.root.join("helpers-policy-unreadable.json");

    let mut policy_selection: Value =
        serde_json::from_str(&strict_decision_json("dev", "selected")).unwrap();
    policy_selection["source"] = "policy".into();
    policy_selection["requested_pin"] = Value::Null;
    let mut policy_refusal: Value =
        serde_json::from_str(&strict_decision_json("dev", "no-eligible-route")).unwrap();
    policy_refusal["source"] = "policy".into();
    policy_refusal["requested_pin"] = Value::Null;
    policy_refusal["reasons"] = serde_json::json!(["policy-quality-floor"]);

    for command in ["select", "explain"] {
        for (receipt, exit_code, expected_state) in [
            (&policy_selection, 0, "completed"),
            (&policy_refusal, 3, "no-eligible"),
        ] {
            for helpers in [None, Some(&automatic), Some(&deep_automatic)] {
                let result = invoke_decision_receipt(
                    &lab,
                    command,
                    &receipt.to_string(),
                    exit_code,
                    helpers.map(|path| path.as_path()),
                );
                assert_eq!(
                    result["state"], expected_state,
                    "{command} automatic provenance: {result}"
                );
            }
            for helpers in [
                &missing_role,
                &invalid_entry,
                &fixed_template,
                &fixed_argv,
                &deep_fixed,
                &malformed,
                &overflowing_number,
                &unpaired_surrogate,
                &unreadable,
            ] {
                let result = invoke_decision_receipt(
                    &lab,
                    command,
                    &receipt.to_string(),
                    exit_code,
                    Some(helpers),
                );
                assert_eq!(
                    result["state"], "malformed-output",
                    "{command} unreachable automatic provenance: {result}"
                );
            }
        }

        let mut pinned_replay = policy_refusal.clone();
        pinned_replay["requested_pin"] = "worker".into();
        install_branching_script(&lab, &[(command, pinned_replay.to_string(), 3)]);
        let mut args = vec![command, "--role", "dev", "--pin", "worker"];
        if command == "explain" {
            args.push("--json");
        }
        let output = lab.invoke_output(&args);
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(
            result["state"], "malformed-output",
            "{command} explicit-pin policy replay: {result}"
        );
    }

    lab.install_real_binary();
    let templates = install_selecting_template(&lab);
    let templates_arg = templates.to_string_lossy().into_owned();
    let missing_role_arg = missing_role.to_string_lossy().into_owned();
    for helpers in [&overflowing_number, &unpaired_surrogate] {
        let helpers_arg = helpers.to_string_lossy().into_owned();
        for command in ["select", "explain"] {
            let mut args = vec![
                command,
                "--role",
                "dev",
                "--templates-dir",
                &templates_arg,
                "--helpers",
                &helpers_arg,
            ];
            if command == "explain" {
                args.push("--json");
            }
            let direct = Command::new(&lab.artifact).args(&args).output().unwrap();
            assert_eq!(
                direct.status.code(),
                Some(2),
                "direct {command} invalid helpers scalar stderr: {}",
                String::from_utf8_lossy(&direct.stderr)
            );
        }
    }
    for command in ["select", "explain"] {
        let mut args = vec![
            command,
            "--role",
            "dev",
            "--templates-dir",
            &templates_arg,
            "--helpers",
            &missing_role_arg,
        ];
        if command == "explain" {
            args.push("--json");
        }
        let output = lab.invoke_output(&args);
        assert_eq!(output.status.code(), Some(3), "{command}");
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "no-eligible", "{command}: {result}");
        assert_eq!(result["output"]["source"], "none");
        assert!(
            result["output"]["reasons"]
                .as_array()
                .unwrap()
                .iter()
                .any(|reason| reason == "role-not-configured"),
            "{command}: {result}"
        );
    }
}

#[test]
fn fixed_argv_launch_executables_are_bound_to_the_configured_resolution() {
    for command in ["select", "explain"] {
        let lab = Lab::new();
        lab.install_real_binary();
        let templates = install_selecting_template(&lab);
        let bin = templates.parent().unwrap().join("bin");
        let missing = lab.root.join("missing-bin/codex");
        let helpers = lab.root.join("helpers-fixed-argv-executable.json");
        fs::write(
            &helpers,
            serde_json::json!({
                "dev": {"argv": ["/usr/bin/env", "SUM_ROUTE_TEST=1", missing.to_string_lossy(), "--no-daemon"]}
            })
            .to_string(),
        )
        .unwrap();
        let templates_arg = templates.to_string_lossy().into_owned();
        let helpers_arg = helpers.to_string_lossy().into_owned();
        let mut args = vec![
            command,
            "--role",
            "dev",
            "--templates-dir",
            &templates_arg,
            "--helpers",
            &helpers_arg,
        ];
        if command == "explain" {
            args.push("--json");
        }
        let output = lab.invoke_output(&args);
        assert_eq!(
            output.status.code(),
            Some(3),
            "genuine missing {command}: {}",
            String::from_utf8_lossy(&output.stdout)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "no-eligible", "{command}: {result}");
        assert_eq!(result["output"]["launch"]["executable_source"], "missing");
        assert_eq!(result["output"]["launch"]["executable"], Value::Null);
        assert_eq!(result["output"]["launch"]["launch_executable"], Value::Null);

        let mut unrelated = result["output"].clone();
        unrelated["launch"]["executable"] = "/bin/echo".into();
        unrelated["launch"]["launch_executable"] = "/bin/echo".into();
        unrelated["launch"]["executable_source"] = "absolute".into();
        install_branching_script(&lab, &[(command, unrelated.to_string(), 3)]);
        let output = lab.invoke_output(&args);
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(
            result["state"], "malformed-output",
            "{command} unrelated executable identity: {result}"
        );

        lab.install_real_binary();
        let path_assignment = format!("PATH={}", bin.display());
        fs::write(
            &helpers,
            serde_json::json!({
                "dev": {"argv": ["/usr/bin/env", path_assignment, "codex", "--no-daemon"]}
            })
            .to_string(),
        )
        .unwrap();
        let output = lab.invoke_output(&args);
        assert_eq!(
            output.status.code(),
            Some(0),
            "genuine path {command}: {}",
            String::from_utf8_lossy(&output.stdout)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "completed", "{command}: {result}");
        assert_eq!(result["output"]["launch"]["executable_source"], "path");
        let expected = bin.join("codex");
        assert_eq!(
            result["output"]["launch"]["launch_executable"],
            expected.to_string_lossy().as_ref()
        );

        let other_bin = lab.root.join("other-bin");
        fs::create_dir_all(&other_bin).unwrap();
        let other_codex = other_bin.join("codex");
        fs::write(&other_codex, "#!/bin/sh\nexit 0\n").unwrap();
        fs::set_permissions(&other_codex, fs::Permissions::from_mode(0o755)).unwrap();
        let mut wrong_directory = result["output"].clone();
        wrong_directory["launch"]["executable"] = other_codex.to_string_lossy().as_ref().into();
        wrong_directory["launch"]["launch_executable"] =
            other_codex.to_string_lossy().as_ref().into();
        install_branching_script(&lab, &[(command, wrong_directory.to_string(), 0)]);
        let output = lab.invoke_output(&args);
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(
            result["state"], "malformed-output",
            "{command} wrong search-path executable identity: {result}"
        );
    }
}

fn case_volume_alias(path: &Path) -> Option<PathBuf> {
    let name = path.file_name()?.to_string_lossy();
    let upper = name.to_ascii_uppercase();
    if upper == name {
        return None;
    }
    let alias = path.with_file_name(upper);
    if alias == path || !alias.exists() {
        return None;
    }
    let canonical = fs::canonicalize(path).ok()?;
    if fs::canonicalize(&alias).ok()? == canonical {
        Some(alias)
    } else {
        None
    }
}

fn probe_target_output(lab: &Lab, target: &Path, routing_enabled: bool) -> std::process::Output {
    let mut command = Command::new(python_probe());
    command
        .arg(Path::new(env!("CARGO_MANIFEST_DIR")).join("discover.py"))
        .arg("--target")
        .arg(target)
        .arg("--sum-checkout")
        .arg(&lab.checkout);
    if routing_enabled {
        command.arg("--routing-policy").arg(&lab.policy);
    }
    command.output().unwrap()
}

#[test]
fn case_alias_target_roots_and_descendants_use_platform_canonicalization() {
    let lab = Lab::new();
    lab.install_real_binary();
    let mixed = lab.root.join("CaseTarget");
    fs::create_dir_all(&mixed).unwrap();
    assert!(
        git_command()
            .args(["init", "-q"])
            .arg(&mixed)
            .status()
            .unwrap()
            .success()
    );
    fs::create_dir_all(mixed.join("sub")).unwrap();
    let alias = lab.root.join("casetarget");
    if !alias.exists() || fs::canonicalize(&alias).ok() != fs::canonicalize(&mixed).ok() {
        return;
    }

    for target in [alias.clone(), alias.join("sub")] {
        for routing_enabled in [true, false] {
            let output = probe_target_output(&lab, &target, routing_enabled);
            assert_eq!(
                output.status.code(),
                Some(0),
                "{} enabled {routing_enabled}: {}",
                target.display(),
                String::from_utf8_lossy(&output.stderr)
            );
            let result: Value = serde_json::from_slice(&output.stdout).unwrap();
            assert_eq!(
                state(&result),
                if routing_enabled {
                    "available"
                } else {
                    "explicitly-disabled"
                },
                "{} enabled {routing_enabled}: {result}",
                target.display()
            );
        }
    }
}

#[test]
fn case_alias_sum_references_match_and_unrelated_checkouts_still_fail() {
    let lab = Lab::new();
    lab.install_real_binary();
    let Some(checkout_alias) = case_volume_alias(&lab.checkout) else {
        return;
    };
    let skill = lab.checkout.join("skills/sum-work/SKILL.md");
    let mut command = Command::new(python_probe());
    let output = command
        .arg(Path::new(env!("CARGO_MANIFEST_DIR")).join("discover.py"))
        .arg("--target")
        .arg(&lab.target)
        .arg("--sum-checkout")
        .arg(&checkout_alias)
        .arg("--sum-skill")
        .arg(&skill)
        .arg("--routing-policy")
        .arg(&lab.policy)
        .output()
        .unwrap();
    assert_eq!(
        output.status.code(),
        Some(0),
        "aliased dual references: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(state(&result), "available", "{result}");

    let unrelated = lab.root.join("unrelated");
    fs::create_dir_all(unrelated.join("skills/sum-work")).unwrap();
    fs::write(unrelated.join("skills/sum-work/SKILL.md"), "# unrelated\n").unwrap();
    let mut command = Command::new(python_probe());
    let output = command
        .arg(Path::new(env!("CARGO_MANIFEST_DIR")).join("discover.py"))
        .arg("--target")
        .arg(&lab.target)
        .arg("--sum-checkout")
        .arg(&checkout_alias)
        .arg("--sum-skill")
        .arg(unrelated.join("skills/sum-work/SKILL.md"))
        .output()
        .unwrap();
    assert_eq!(output.status.code(), Some(2));
    assert!(output.stdout.is_empty());
    assert!(
        String::from_utf8_lossy(&output.stderr).contains("different Sum checkouts"),
        "{}",
        String::from_utf8_lossy(&output.stderr)
    );
}

#[test]
fn fixed_argv_case_alias_executables_use_platform_canonicalization() {
    for command in ["select", "explain"] {
        let lab = Lab::new();
        lab.install_real_binary();
        let templates = install_selecting_template(&lab);
        let bin = templates.parent().unwrap().join("bin");
        let codex = bin.join("codex");
        let Some(codex_alias) = case_volume_alias(&codex) else {
            return;
        };
        let Some(bin_alias) = case_volume_alias(&bin) else {
            return;
        };
        let helpers = lab.root.join("helpers-case-alias.json");
        let templates_arg = templates.to_string_lossy().into_owned();
        let helpers_arg = helpers.to_string_lossy().into_owned();
        let invoke = |command: &str| {
            let mut args = vec![
                command,
                "--role",
                "dev",
                "--templates-dir",
                &templates_arg,
                "--helpers",
                &helpers_arg,
            ];
            if command == "explain" {
                args.push("--json");
            }
            lab.invoke_output(&args)
        };
        let codex_alias_arg = codex_alias.to_string_lossy().into_owned();
        let canonical = fs::canonicalize(&codex)
            .unwrap()
            .to_string_lossy()
            .into_owned();

        fs::write(
            &helpers,
            serde_json::json!({"dev": {"argv": [codex_alias_arg, "--no-daemon"]}}).to_string(),
        )
        .unwrap();
        let output = invoke(command);
        assert_eq!(
            output.status.code(),
            Some(0),
            "absolute alias {command}: {}",
            String::from_utf8_lossy(&output.stdout)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "completed", "{command}: {result}");
        assert_eq!(
            result["output"]["launch"]["launch_executable"],
            codex_alias_arg
        );
        assert_eq!(result["output"]["launch"]["executable"], canonical);

        let mut unrelated = result["output"].clone();
        unrelated["launch"]["executable"] = "/bin/echo".into();
        unrelated["launch"]["launch_executable"] = "/bin/echo".into();
        install_branching_script(&lab, &[(command, unrelated.to_string(), 0)]);
        let output = invoke(command);
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(
            result["state"], "malformed-output",
            "{command} unrelated executable mutation: {result}"
        );

        lab.install_real_binary();
        let path_assignment = format!("PATH={}", bin_alias.display());
        fs::write(
            &helpers,
            serde_json::json!({"dev": {"argv": ["/usr/bin/env", path_assignment, "codex", "--no-daemon"]}})
                .to_string(),
        )
        .unwrap();
        let output = invoke(command);
        assert_eq!(
            output.status.code(),
            Some(0),
            "PATH alias {command}: {}",
            String::from_utf8_lossy(&output.stdout)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "completed", "{command}: {result}");
        let expected_launch = bin_alias.join("codex").to_string_lossy().into_owned();
        assert_eq!(
            result["output"]["launch"]["launch_executable"],
            expected_launch
        );
        assert_eq!(result["output"]["launch"]["executable"], canonical);

        fs::write(
            &helpers,
            serde_json::json!({"dev": {"argv": [codex_alias_arg]}}).to_string(),
        )
        .unwrap();
        let output = invoke(command);
        assert_eq!(
            output.status.code(),
            Some(3),
            "missing no-daemon alias {command}: {}",
            String::from_utf8_lossy(&output.stdout)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "no-eligible", "{command}: {result}");
        assert_eq!(
            result["output"]["launch"]["launch_executable"],
            codex_alias_arg
        );
        assert_eq!(result["output"]["launch"]["executable"], canonical);
        assert_eq!(result["output"]["launch"]["no_daemon"], false);
        assert!(
            result["output"]["reasons"]
                .as_array()
                .unwrap()
                .iter()
                .any(|reason| reason == "codex-missing-no-daemon"),
            "{command}: {result}"
        );
    }
}

#[test]
fn finite_f64_boundary_matches_serde_for_real_and_replayed_inputs() {
    let lab = Lab::new();
    lab.install_real_binary();
    let templates = install_selecting_template(&lab);
    let templates_arg = templates.to_string_lossy().into_owned();
    let cases = [
        ("1.7976931348623157e308", true),
        ("-1.7976931348623157e308", true),
        ("1.7976931348623158e308", false),
        ("17976931348623158e292", false),
        ("-1.7976931348623158e308", false),
        ("1e400", false),
    ];
    let helpers = lab.root.join("helpers-finite-boundary.json");
    let helpers_arg = helpers.to_string_lossy().into_owned();

    for command in ["select", "explain"] {
        for (lexeme, valid) in cases {
            fs::write(
                &helpers,
                format!(r#"{{"dev":{{"template":"worker"}},"sibling":{lexeme}}}"#),
            )
            .unwrap();
            let mut args = vec![
                command,
                "--role",
                "dev",
                "--templates-dir",
                &templates_arg,
                "--helpers",
                &helpers_arg,
            ];
            if command == "explain" {
                args.push("--json");
            }
            let output = lab.invoke_output(&args);
            let expected = if valid { Some(0) } else { Some(2) };
            assert_eq!(
                output.status.code(),
                expected,
                "real {command} {lexeme}: {}",
                String::from_utf8_lossy(&output.stdout)
            );
            let result: Value = serde_json::from_slice(&output.stdout).unwrap();
            assert_eq!(
                result["state"],
                if valid { "completed" } else { "failed" },
                "real {command} {lexeme}: {result}"
            );
        }
    }

    let mut policy_selection: Value =
        serde_json::from_str(&strict_decision_json("dev", "selected")).unwrap();
    policy_selection["source"] = "policy".into();
    policy_selection["requested_pin"] = Value::Null;
    let mut policy_refusal: Value =
        serde_json::from_str(&strict_decision_json("dev", "no-eligible-route")).unwrap();
    policy_refusal["source"] = "policy".into();
    policy_refusal["requested_pin"] = Value::Null;
    policy_refusal["reasons"] = serde_json::json!(["policy-quality-floor"]);

    for command in ["select", "explain"] {
        for (lexeme, valid) in cases {
            fs::write(
                &helpers,
                format!(r#"{{"dev":{{"auto":true}},"sibling":{lexeme}}}"#),
            )
            .unwrap();
            for (receipt, exit_code, expected_state) in [
                (&policy_selection, 0, "completed"),
                (&policy_refusal, 3, "no-eligible"),
            ] {
                let result = invoke_decision_receipt(
                    &lab,
                    command,
                    &receipt.to_string(),
                    exit_code,
                    Some(&helpers),
                );
                assert_eq!(
                    result["state"],
                    if valid {
                        expected_state
                    } else {
                        "malformed-output"
                    },
                    "replay {command} exit {exit_code} {lexeme}: {result}"
                );
            }
        }
    }
}

#[test]
fn selected_codex_receipts_require_no_daemon_and_complete_launch_identity() {
    for command in ["select", "explain"] {
        let lab = Lab::new();
        lab.install_real_binary();
        let templates = install_selecting_template(&lab);
        let templates_arg = templates.to_string_lossy().into_owned();
        let mut args = vec![
            command,
            "--role",
            "dev",
            "--pin",
            "worker",
            "--templates-dir",
            &templates_arg,
        ];
        if command == "explain" {
            args.push("--json");
        }
        let output = lab.invoke_output(&args);
        assert_eq!(
            output.status.code(),
            Some(0),
            "genuine named {command}: {}",
            String::from_utf8_lossy(&output.stdout)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        let selected = result["output"].clone();
        assert_eq!(selected["launch"]["harness"], "codex");
        assert_eq!(selected["launch"]["no_daemon"], true);

        let replay = |receipt: &Value, exit_code: i32, args: &[&str]| {
            install_branching_script(&lab, &[(command, receipt.to_string(), exit_code)]);
            let output = lab.invoke_output(args);
            serde_json::from_slice::<Value>(&output.stdout).unwrap()
        };
        assert_eq!(
            replay(&selected, 0, &args)["state"],
            "completed",
            "named control {command}"
        );

        let mut no_daemon = selected.clone();
        no_daemon["launch"]["no_daemon"] = false.into();
        assert_eq!(
            replay(&no_daemon, 0, &args)["state"],
            "malformed-output",
            "named no-daemon mutation {command}"
        );
        let mut missing_executable = selected.clone();
        missing_executable["launch"]["executable"] = Value::Null;
        assert_eq!(
            replay(&missing_executable, 0, &args)["state"],
            "malformed-output",
            "named executable mutation {command}"
        );
        let mut missing_launch_executable = selected.clone();
        missing_launch_executable["launch"]["launch_executable"] = Value::Null;
        assert_eq!(
            replay(&missing_launch_executable, 0, &args)["state"],
            "malformed-output",
            "named launch executable mutation {command}"
        );
        let mut missing_source = selected.clone();
        missing_source["launch"]["executable_source"] = "missing".into();
        assert_eq!(
            replay(&missing_source, 0, &args)["state"],
            "malformed-output",
            "named executable-source mutation {command}"
        );

        fs::write(
            templates.join("daemon.md"),
            format!(
                "---\ndescription: test\ncommand: '{}' '--model' 'x' '-s' 'read-only' '-a' 'never'\nsubmit: enter\n---\nbody\n",
                templates.parent().unwrap().join("bin/codex").display()
            ),
        )
        .unwrap();
        lab.install_real_binary();
        let mut refusal_args = vec![
            command,
            "--role",
            "dev",
            "--pin",
            "daemon",
            "--templates-dir",
            &templates_arg,
        ];
        if command == "explain" {
            refusal_args.push("--json");
        }
        let output = lab.invoke_output(&refusal_args);
        assert_eq!(
            output.status.code(),
            Some(3),
            "genuine refusal {command}: {}",
            String::from_utf8_lossy(&output.stdout)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        assert_eq!(result["state"], "no-eligible", "{command}: {result}");
        assert_eq!(result["output"]["launch"]["no_daemon"], false);
        assert!(
            result["output"]["reasons"]
                .as_array()
                .unwrap()
                .iter()
                .any(|reason| reason == "codex-missing-no-daemon"),
            "{command}: {result}"
        );

        lab.install_real_binary();
        let codex = templates.parent().unwrap().join("bin/codex");
        let helpers = lab.root.join("helpers-codex-selected.json");
        fs::write(
            &helpers,
            serde_json::json!({"review": {"argv": [codex.to_string_lossy(), "--no-daemon"]}})
                .to_string(),
        )
        .unwrap();
        let helpers_arg = helpers.to_string_lossy().into_owned();
        let mut fixed_args = vec![command, "--role", "review", "--helpers", &helpers_arg];
        if command == "explain" {
            fixed_args.push("--json");
        }
        let output = lab.invoke_output(&fixed_args);
        assert_eq!(
            output.status.code(),
            Some(0),
            "genuine fixed {command}: {}",
            String::from_utf8_lossy(&output.stdout)
        );
        let result: Value = serde_json::from_slice(&output.stdout).unwrap();
        let fixed_selected = result["output"].clone();
        assert_eq!(fixed_selected["launch"]["harness"], "codex");
        assert_eq!(fixed_selected["launch"]["no_daemon"], true);
        assert_eq!(
            replay(&fixed_selected, 0, &fixed_args)["state"],
            "completed",
            "fixed control {command}"
        );
        let mut fixed_no_daemon = fixed_selected.clone();
        fixed_no_daemon["launch"]["no_daemon"] = false.into();
        assert_eq!(
            replay(&fixed_no_daemon, 0, &fixed_args)["state"],
            "malformed-output",
            "fixed no-daemon mutation {command}"
        );
    }
}

#[test]
fn fixed_argv_case_alias_env_wrapper_uses_platform_canonicalization() {
    for command in ["select", "explain"] {
        let lab = Lab::new();
        lab.install_real_binary();
        let templates = install_selecting_template(&lab);
        let codex = templates.parent().unwrap().join("bin/codex");
        let wrapper_dir = lab.root.join("WrapperBin");
        fs::create_dir_all(&wrapper_dir).unwrap();
        let wrapper = wrapper_dir.join("env");
        fs::write(&wrapper, "#!/bin/sh\nexec /usr/bin/env \"$@\"\n").unwrap();
        fs::set_permissions(&wrapper, fs::Permissions::from_mode(0o755)).unwrap();
        let alias_dir = lab.root.join("wrapperbin");
        if !alias_dir.exists()
            || fs::canonicalize(&alias_dir).ok() != fs::canonicalize(&wrapper_dir).ok()
        {
            return;
        }
        let configured_wrapper = alias_dir.join("env");
        let canonical_wrapper = fs::canonicalize(&wrapper)
            .unwrap()
            .to_string_lossy()
            .into_owned();
        let helpers = lab.root.join("helpers-case-alias-wrapper.json");
        let templates_arg = templates.to_string_lossy().into_owned();
        let helpers_arg = helpers.to_string_lossy().into_owned();
        let invoke = |command: &str| {
            let mut args = vec![
                command,
                "--role",
                "dev",
                "--templates-dir",
                &templates_arg,
                "--helpers",
                &helpers_arg,
            ];
            if command == "explain" {
                args.push("--json");
            }
            lab.invoke_output(&args)
        };

        for (extra_arg, expected_code, expected_state) in [
            (Some("--no-daemon"), 0, "completed"),
            (None, 3, "no-eligible"),
        ] {
            let mut argv = vec![
                configured_wrapper.to_string_lossy().into_owned(),
                "SUM_ROUTE_TEST=1".to_string(),
                codex.to_string_lossy().into_owned(),
            ];
            if let Some(extra) = extra_arg {
                argv.push(extra.to_string());
            }
            fs::write(
                &helpers,
                serde_json::json!({"dev": {"argv": argv}}).to_string(),
            )
            .unwrap();
            let output = invoke(command);
            assert_eq!(
                output.status.code(),
                Some(expected_code),
                "{command} extra {extra_arg:?}: {}",
                String::from_utf8_lossy(&output.stdout)
            );
            let result: Value = serde_json::from_slice(&output.stdout).unwrap();
            assert_eq!(result["state"], expected_state, "{command}: {result}");
            assert_eq!(
                result["output"]["launch"]["env_wrapper"], canonical_wrapper,
                "{command}: {result}"
            );
            if expected_code == 3 {
                assert_eq!(result["output"]["launch"]["no_daemon"], false);
                assert!(
                    result["output"]["reasons"]
                        .as_array()
                        .unwrap()
                        .iter()
                        .any(|reason| reason == "codex-missing-no-daemon"),
                    "{command}: {result}"
                );
            }
        }
    }
}

#[test]
fn permission_reuse_flags_are_forwarded_and_bound_in_selection_receipts() {
    let lab = Lab::new();
    lab.install_real_binary();
    let templates = install_selecting_template(&lab);
    let templates_arg = templates.to_string_lossy().into_owned();
    let launch_cwd = lab.target.to_string_lossy().into_owned();
    let output = lab.invoke_output(&[
        "select",
        "--role",
        "dev",
        "--pin",
        "worker",
        "--templates-dir",
        &templates_arg,
        "--task-id",
        "task-403",
        "--operation",
        "write",
        "--launch-cwd",
        &launch_cwd,
        "--account-evidence",
        "acct1:pool:redacted",
        "--require-technical-boundary",
        "read-only-fs",
    ]);
    assert_eq!(
        output.status.code(),
        Some(3),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "no-eligible");
    assert_eq!(result["output"]["task_id"], "task-403");
    assert_eq!(result["output"]["operation"], "write");
    assert_eq!(
        result["output"]["technical_boundaries"],
        serde_json::json!(["read-only-fs"])
    );
}

fn recovery_input(path: &Path) {
    fs::write(
        path,
        serde_json::json!({
            "schema":"sum-route-recovery-input-v1",
            "role":"dev",
            "max_attempts":3,
            "evaluated_at":"2026-12-03T02:00:00Z",
            "authority":{
                "allowed_accounts":[],
                "permission_profiles":[],
                "contexts":[],
                "paid_authorization":"denied"
            },
            "routes":[{
                "template":"worker",
                "eligible":true,
                "constraints_match":true,
                "spend_route":"included-allowance",
                "pool_keys":[]
            }],
            "attempts":[{
                "assignment_id":"assignment-1",
                "template":"first",
                "outcome":"definitive-pre-launch-failure",
                "evidence_source":"native-launch-error",
                "observed_at":"2026-12-03T01:59:00Z",
                "worktree_changes":"confirmed-none",
                "launch_receipt":{"started":false,"first_message_sent":false}
            }]
        })
        .to_string(),
    )
    .unwrap();
}

#[test]
fn recover_happy_path_and_malformed_output_are_bounded_read_only_invocations() {
    let lab = Lab::new();
    lab.install_real_binary();
    let templates = install_selecting_template(&lab);
    let templates_arg = templates.to_string_lossy().into_owned();
    let input = lab.root.join("recovery-input.json");
    recovery_input(&input);
    let input_arg = input.to_string_lossy().into_owned();
    let args = [
        "recover",
        "--input",
        &input_arg,
        "--role",
        "dev",
        "--pin",
        "worker",
        "--templates-dir",
        &templates_arg,
    ];
    let output = lab.invoke_output(&args);
    assert_eq!(
        output.status.code(),
        Some(0),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "completed");
    assert_eq!(result["output"]["action"], "select");
    assert_eq!(result["output"]["selected_template"], "worker");
    assert_eq!(result["output"]["launch_decision"]["template"], "worker");
    assert!(
        !result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "reservation-effect-uncertain-reconcile-required")
    );

    let lab = Lab::new();
    let contract = valid_contract_json();
    lab.install_script(&format!(
        "#!/bin/sh\nif [ \"$1\" = contract ]; then printf '%s\\n' '{}'; exit 0; fi\nprintf '%s\\n' '{{}}'\n",
        contract
    ));
    let input = lab.root.join("recovery-input.json");
    recovery_input(&input);
    let input_arg = input.to_string_lossy().into_owned();
    let output = lab.invoke_output(&[
        "recover", "--input", &input_arg, "--role", "dev", "--pin", "worker",
    ]);
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "malformed-output");
    assert_eq!(result["output"], Value::Null);
}

#[test]
fn recover_timeout_is_read_only_and_carries_no_reservation_uncertainty() {
    let lab = Lab::new();
    let contract = valid_contract_json();
    lab.install_script(&format!(
        "#!/bin/sh\nif [ \"$1\" = contract ]; then printf '%s\\n' '{}'; exit 0; fi\nsleep 5\n",
        contract
    ));
    let input = lab.root.join("recovery-input.json");
    recovery_input(&input);
    let input_arg = input.to_string_lossy().into_owned();
    let output = lab.discover_output_with_env(
        &[
            "--timeout-ms",
            "700",
            "--invoke",
            "recover",
            "--input",
            &input_arg,
            "--role",
            "dev",
            "--pin",
            "worker",
        ],
        &[],
    );
    assert_eq!(output.status.code(), Some(2));
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["state"], "timed-out");
    assert_eq!(result["output"], Value::Null);
    assert!(
        !result["diagnostics"]
            .as_array()
            .unwrap()
            .iter()
            .any(|item| item == "reservation-effect-uncertain-reconcile-required"),
        "{result}"
    );
}

#[test]
fn admission_bypasses_routing_disablement_and_preserves_structured_refusals() {
    let lab = Lab::new();
    lab.install_real_binary();
    let coordination = lab.root.join("coordination");
    fs::create_dir_all(&coordination).unwrap();
    fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
    let invoke = |task: &str| {
        let mut command = Command::new(python_probe());
        command
            .arg(Path::new(env!("CARGO_MANIFEST_DIR")).join("discover.py"))
            .arg("--target")
            .arg(&lab.target)
            .arg("--sum-checkout")
            .arg(&lab.checkout)
            .arg("--invoke")
            .args([
                "reserve",
                "--coordination-dir",
                coordination.to_str().unwrap(),
                "--task-id",
                task,
                "--assignment-id",
                task,
                "--role",
                "worker",
                "--policy-revision",
                "sha256:fixed-policy",
                "--template-revision",
                "sha256:fixed-argv",
                "--checkout",
                lab.target.to_str().unwrap(),
                "--fixed-command",
            ]);
        command.output().unwrap()
    };
    let first = invoke("first-fixed");
    assert_eq!(
        first.status.code(),
        Some(0),
        "first stderr: {}",
        String::from_utf8_lossy(&first.stderr)
    );
    let first: Value = serde_json::from_slice(&first.stdout).unwrap();
    assert_eq!(state(&first), "completed");
    assert_eq!(first["output"]["fixed_command"], true);
    assert_eq!(first["output"]["template"], "");

    let second = invoke("second-fixed");
    assert_eq!(second.status.code(), Some(2));
    let second: Value = serde_json::from_slice(&second.stdout).unwrap();
    assert_eq!(state(&second), "failed");
    assert_eq!(second["exit_code"], 2);
    assert_eq!(
        second["diagnostics"],
        serde_json::json!(["checkout-writer-active"])
    );
    assert_eq!(second["output"]["schema"], "sum-route-refusal-v1");
    assert_eq!(second["output"]["phase"], "pre-mutation");
    assert_eq!(second["output"]["diagnostic"], "checkout-writer-active");
}
