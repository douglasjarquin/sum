//! Controlled discovery and compatibility probes for the optional CLI.

use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::atomic::{AtomicUsize, Ordering};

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
        let root = Path::new(env!("CARGO_TARGET_TMPDIR")).join(format!(
            "discovery-{}-{}",
            std::process::id(),
            NEXT.fetch_add(1, Ordering::SeqCst)
        ));
        let _ = fs::remove_dir_all(&root);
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
        let root = fs::canonicalize(root).unwrap();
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
        let mut command = Command::new("python3");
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
    assert_eq!(result["contract"]["cli_contract_version"], 1);
    assert_eq!(result["contract"]["output_schema_version"], 1);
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
    lab.install_script(&format!(
        "#!/bin/sh\nprintf '%s\\n' '{{\"schema\":\"sum-route-contract-v1\",\"package\":\"sum-route\",\"package_version\":\"{}\",\"cli_contract_version\":999,\"output_schema_version\":1,\"decision_schema\":\"sum-route-decision-v1\",\"reservation_schema\":\"sum-route-reservation-v1\",\"source_digest_algorithm\":\"sha256-length-prefixed-source-v1\",\"source_digest\":\"sha256:bad\"}}'\n",
        env!("CARGO_PKG_VERSION")
    ));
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
        "cli_contract_version": 1,
        "output_schema_version": 1,
        "decision_schema": "sum-route-decision-v1",
        "reservation_schema": "sum-route-reservation-v1",
        "source_digest_algorithm": "sha256-length-prefixed-source-v1",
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
