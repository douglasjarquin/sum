#[path = "common/mod.rs"]
mod common;

use sha2::{Digest, Sha256};
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::process::Command;

fn git_command() -> Command {
    let mut command = Command::new("git");
    command
        .arg("-c")
        .arg("commit.gpgsign=false")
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

fn git_repo(path: &Path, commit: bool) {
    fs::create_dir_all(path).unwrap();
    assert!(
        git_command()
            .args(["init", "-q"])
            .arg(path)
            .status()
            .unwrap()
            .success()
    );
    if commit {
        fs::write(path.join("tracked"), "x").unwrap();
        assert!(
            git_command()
                .arg("-C")
                .arg(path)
                .args(["add", "tracked"])
                .status()
                .unwrap()
                .success()
        );
        assert!(
            git_command()
                .arg("-C")
                .arg(path)
                .args([
                    "-c",
                    "user.name=test",
                    "-c",
                    "user.email=test@example.invalid",
                    "commit",
                    "-qm",
                    "init"
                ])
                .status()
                .unwrap()
                .success()
        );
    }
}

fn lab() -> (PathBuf, PathBuf) {
    let root = common::canonical_fixture_root("admission");
    let coordination = root.join("coordination");
    fs::create_dir_all(&coordination).unwrap();
    fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
    git_repo(&root.join("checkout"), false);
    (root, coordination)
}

fn run(args: &[String]) -> (i32, String, String) {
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

fn run_bounded(args: &[String], milliseconds: u64) -> (i32, String, String) {
    use std::io::Read;
    use std::time::{Duration, Instant};

    let mut child = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args(args)
        .stdout(std::process::Stdio::piped())
        .stderr(std::process::Stdio::piped())
        .spawn()
        .unwrap();
    let start = Instant::now();
    loop {
        if let Some(status) = child.try_wait().unwrap() {
            let mut stdout = Vec::new();
            let mut stderr = Vec::new();
            child
                .stdout
                .take()
                .unwrap()
                .read_to_end(&mut stdout)
                .unwrap();
            child
                .stderr
                .take()
                .unwrap()
                .read_to_end(&mut stderr)
                .unwrap();
            return (
                status.code().unwrap(),
                String::from_utf8(stdout).unwrap(),
                String::from_utf8(stderr).unwrap(),
            );
        }
        if start.elapsed() > Duration::from_millis(milliseconds) {
            let _ = child.kill();
            let _ = child.wait();
            panic!("sum-route did not finish within {milliseconds}ms");
        }
        std::thread::sleep(Duration::from_millis(10));
    }
}

fn reserve_args(dir: &Path, checkout: &str, assignment: &str) -> Vec<String> {
    [
        "reserve",
        "--coordination-dir",
        dir.to_str().unwrap(),
        "--task-id",
        "task",
        "--assignment-id",
        assignment,
        "--role",
        "build",
        "--template",
        "template",
        "--pool-key",
        "pool",
        "--policy-revision",
        "policy",
        "--template-revision",
        "template",
        "--estimate-amount",
        "1.5",
        "--estimate-unit",
        "percent",
        "--repository",
        "owner/repo",
        "--repository-limit",
        "3",
        "--pool-limit",
        "2",
        "--total-limit",
        "8",
        "--checkout",
        checkout,
    ]
    .into_iter()
    .map(str::to_string)
    .collect()
}

#[test]
fn lifecycle_json_errors_limits_and_restart_recovery_work() {
    let (root, dir) = lab();
    let checkout = root.join("checkout").to_string_lossy().into_owned();
    let bad_flags = vec![
        "reserve".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--wat".into(),
        "x".into(),
    ];
    assert_eq!(run(&bad_flags).0, 2);
    let mut bad_estimate = reserve_args(&dir, &checkout, "bad-estimate");
    let pos = bad_estimate.iter().position(|x| x == "1.5").unwrap();
    bad_estimate[pos] = "NaN".into();
    assert_eq!(run(&bad_estimate).0, 2);

    let (code, stdout, stderr) = run(&reserve_args(&dir, &checkout, "a"));
    assert_eq!(code, 0, "{stderr}");
    let reservation: serde_json::Value = serde_json::from_str(&stdout).unwrap();
    let id = reservation["reservation_id"].as_str().unwrap().to_string();
    assert_eq!(reservation["state"], "reserved");
    assert_eq!(reservation["limits"]["per_pool"], 2);

    let duplicate = run(&reserve_args(&dir, &checkout, "a"));
    assert_eq!(duplicate.0, 2);
    assert!(
        duplicate.2.contains("assignment-active") || duplicate.2.contains("checkout-writer-active")
    );

    let committed = run(&[
        "commit".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id.clone(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
        "--pool-limit".into(),
        "2".into(),
    ]);
    assert_eq!(committed.0, 0, "{}", committed.2);
    assert_eq!(
        serde_json::from_str::<serde_json::Value>(&committed.1).unwrap()["state"],
        "active"
    );
    let demoted = run(&[
        "reconcile".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id.clone(),
        "--evidence".into(),
        "uncertain".into(),
    ]);
    assert_eq!(demoted.0, 2, "{}", demoted.2);
    assert!(
        demoted.2.contains("reservation-not-releasable"),
        "an active receipt accepted an uncertain claim: {}",
        demoted.2
    );
    let settled = run(&[
        "reconcile".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id.clone(),
        "--evidence".into(),
        "settled".into(),
    ]);
    assert_eq!(settled.0, 0, "{}", settled.2);
    assert_eq!(
        serde_json::from_str::<serde_json::Value>(&settled.1).unwrap()["state"],
        "settled"
    );
    let args = vec![
        "reservations".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
    ];
    let (code, stdout, _) = run(&args);
    assert_eq!(code, 0);
    assert_eq!(
        serde_json::from_str::<serde_json::Value>(&stdout)
            .unwrap()
            .as_array()
            .unwrap()
            .len(),
        1
    );

    // A new process/store observes the same records after restart.
    assert_eq!(run(&args).0, 0);
    let release = vec![
        "release".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id,
        "--expect-state".into(),
        "settled".into(),
    ];
    assert_eq!(run(&release).0, 0);
    let missing = vec![
        "release".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        "rsv_missing".into(),
        "--expect-state".into(),
        "reserved".into(),
    ];
    assert_eq!(run(&missing).0, 2);
    let _ = fs::remove_dir_all(root);
}

#[test]
fn separate_process_reserve_race_and_canonical_checkout_collision_are_excluded() {
    let (root, dir) = lab();
    let real = root.join("checkout");
    let alias = root.join("alias");
    std::os::unix::fs::symlink(&real, &alias).unwrap();
    let first = run(&reserve_args(&dir, real.to_str().unwrap(), "first"));
    assert_eq!(first.0, 0, "{}", first.2);
    let collided = run(&reserve_args(&dir, alias.to_str().unwrap(), "second"));
    assert_eq!(collided.0, 2);
    assert!(
        collided.2.contains("checkout-writer-active"),
        "{}",
        collided.2
    );

    // Release the collision fixture, then race independent checkouts across
    // separate OS processes. Exactly the pool cap may be admitted.
    let id = serde_json::from_str::<serde_json::Value>(&first.1).unwrap()["reservation_id"]
        .as_str()
        .unwrap()
        .to_string();
    let release = vec![
        "release".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id,
        "--expect-state".into(),
        "reserved".into(),
        "--expect-assignment-id".into(),
        "first".into(),
        "--expect-role".into(),
        "build".into(),
        "--expect-template".into(),
        "template".into(),
        "--expect-task-id".into(),
        "task".into(),
    ];
    assert_eq!(run(&release).0, 0);
    let mut children = Vec::new();
    for index in 0..8 {
        let checkout = root.join(format!("race-{index}"));
        git_repo(&checkout, false);
        children.push(
            Command::new(env!("CARGO_BIN_EXE_sum-route"))
                .args(reserve_args(
                    &dir,
                    checkout.to_str().unwrap(),
                    &format!("race-{index}"),
                ))
                .stdout(std::process::Stdio::null())
                .stderr(std::process::Stdio::null())
                .spawn()
                .unwrap(),
        );
    }
    let successes = children
        .into_iter()
        .filter_map(|mut child| child.wait().ok().map(|status| status.success()))
        .filter(|ok| *ok)
        .count();
    assert_eq!(successes, 2);
    let _ = fs::remove_dir_all(root);
}

#[test]
fn checkout_subdirectory_collides_with_enclosing_worktree_root_and_zero_limit_requires_identity() {
    let (root, dir) = lab();
    let repo = root.join("repo");
    git_repo(&repo, false);
    fs::create_dir_all(repo.join("src")).unwrap();
    let first = run(&reserve_args(&dir, repo.to_str().unwrap(), "root"));
    assert_eq!(first.0, 0, "{}", first.2);
    let reservation: serde_json::Value = serde_json::from_str(&first.1).unwrap();
    assert_eq!(
        reservation["checkout"].as_str().unwrap(),
        fs::canonicalize(&repo).unwrap().to_string_lossy()
    );
    let nested = run(&reserve_args(
        &dir,
        repo.join("src").to_str().unwrap(),
        "nested",
    ));
    assert_eq!(nested.0, 2);
    assert!(nested.2.contains("checkout-writer-active"), "{}", nested.2);

    let other = root.join("other");
    git_repo(&other, false);
    let mut missing_identity = reserve_args(&dir, other.to_str().unwrap(), "missing-identity");
    let task_position = missing_identity
        .iter()
        .position(|arg| arg == "task")
        .unwrap();
    missing_identity[task_position] = "task-missing-identity".into();
    let position = missing_identity
        .iter()
        .position(|arg| arg == "--checkout")
        .unwrap();
    missing_identity.truncate(position);
    missing_identity.push("--checkout-limit".into());
    missing_identity.push("0".into());
    let result = run(&missing_identity);
    assert_eq!(result.0, 2);
    assert!(
        result.2.contains("checkout-identity-required"),
        "{}",
        result.2
    );
    let _ = fs::remove_dir_all(root);
}

#[test]
fn stray_git_directory_does_not_shadow_real_worktree_and_fifo_never_blocks() {
    let (root, dir) = lab();
    let repo = root.join("repo");
    git_repo(&repo, true);
    fs::create_dir_all(repo.join("nested/.git")).unwrap();
    fs::create_dir_all(repo.join("src")).unwrap();
    let first = run(&reserve_args(&dir, repo.to_str().unwrap(), "root"));
    assert_eq!(first.0, 0, "{}", first.2);
    for (path, assignment) in [(repo.join("src"), "subdir"), (repo.join("nested"), "stray")] {
        let collided = run(&reserve_args(&dir, path.to_str().unwrap(), assignment));
        assert_eq!(collided.0, 2);
        assert!(
            collided.2.contains("checkout-writer-active"),
            "{}",
            collided.2
        );
    }
    let linked = root.join("linked");
    assert!(
        git_command()
            .arg("-C")
            .arg(&repo)
            .args(["worktree", "add", "--detach", "-q"])
            .arg(&linked)
            .arg("HEAD")
            .status()
            .unwrap()
            .success()
    );
    // The primary and linked worktrees are distinct checkouts. Both writers may
    // be held simultaneously; neither may collapse into the other's identity.
    let separate = run(&reserve_args(&dir, linked.to_str().unwrap(), "linked"));
    assert_eq!(separate.0, 0, "{}", separate.2);

    let fifo = dir.join("reservations/fifo.json");
    assert!(
        Command::new("mkfifo")
            .arg(&fifo)
            .status()
            .unwrap()
            .success()
    );
    let list = run_bounded(
        &[
            "reservations".into(),
            "--coordination-dir".into(),
            dir.to_string_lossy().into_owned(),
        ],
        3_000,
    );
    assert_eq!(list.0, 2);
    assert!(list.2.contains("regular file"), "{}", list.2);
    let _ = fs::remove_dir_all(root);
}

#[test]
fn commit_revision_guards_fail_closed_and_persist_reserved_state() {
    let (root, dir) = lab();
    let checkout = root.join("checkout").to_string_lossy().into_owned();
    let first = run(&reserve_args(&dir, &checkout, "guarded"));
    assert_eq!(first.0, 0, "{}", first.2);
    let id = serde_json::from_str::<serde_json::Value>(&first.1).unwrap()["reservation_id"]
        .as_str()
        .unwrap()
        .to_string();
    for (flag, changed, want) in [
        (
            "--policy-revision",
            "changed-policy",
            "policy-revision-changed",
        ),
        (
            "--template-revision",
            "changed-template",
            "template-revision-changed",
        ),
    ] {
        let args = vec![
            "commit".into(),
            "--coordination-dir".into(),
            dir.to_string_lossy().into_owned(),
            "--reservation-id".into(),
            id.clone(),
            flag.into(),
            changed.into(),
            if flag == "--policy-revision" {
                "--template-revision".into()
            } else {
                "--policy-revision".into()
            },
            if flag == "--policy-revision" {
                "template".into()
            } else {
                "policy".into()
            },
        ];
        let result = run(&args);
        assert_eq!(result.0, 2, "{args:?}");
        assert!(result.2.contains(want), "{}", result.2);
        let list = run(&[
            "reservations".into(),
            "--coordination-dir".into(),
            dir.to_string_lossy().into_owned(),
        ]);
        assert_eq!(list.0, 0);
        let records = serde_json::from_str::<serde_json::Value>(&list.1).unwrap();
        assert_eq!(records[0]["state"], "reserved");
    }
    let commit = run(&[
        "commit".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id,
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
    ]);
    assert_eq!(commit.0, 0, "{}", commit.2);
    assert_eq!(
        serde_json::from_str::<serde_json::Value>(&commit.1).unwrap()["state"],
        "active"
    );
    let _ = fs::remove_dir_all(root);
}

fn reserve_without_pool(dir: &Path, assignment: &str, extra: &[&str]) -> Vec<String> {
    let mut args = vec![
        "reserve".to_string(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--task-id".into(),
        "task".into(),
        "--assignment-id".into(),
        assignment.into(),
        "--role".into(),
        "build".into(),
        "--template".into(),
        "template".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
    ];
    args.extend(extra.iter().map(|value| value.to_string()));
    args
}

#[test]
fn non_pool_limits_do_not_fabricate_pool_identity_and_pool_cap_requires_a_key() {
    let (root, dir) = lab();
    let checkout = root.join("checkout");
    let args = reserve_without_pool(
        &dir,
        "no-pool",
        &[
            "--total-limit",
            "1",
            "--checkout",
            checkout.to_str().unwrap(),
        ],
    );
    let (code, stdout, stderr) = run(&args);
    assert_eq!(code, 0, "{stderr}");
    let reservation: serde_json::Value = serde_json::from_str(&stdout).unwrap();
    assert_eq!(reservation["pool_key"], "");
    assert_eq!(reservation["pool_keys"], serde_json::json!([]));

    let denied = reserve_without_pool(&dir, "pool-cap", &["--pool-limit", "1"]);
    let result = run(&denied);
    assert_eq!(result.0, 2);
    assert!(result.2.contains("pool-key-required"), "{}", result.2);
    let _ = fs::remove_dir_all(root);
}

#[test]
fn trailing_space_checkout_identity_is_preserved_and_distinct() {
    let (root, dir) = lab();
    for name in ["repo", "repo "] {
        git_repo(&root.join(name), false);
    }
    let spaced = root.join("repo ");
    let first = run(&reserve_args(&dir, spaced.to_str().unwrap(), "spaced"));
    assert_eq!(first.0, 0, "{}", first.2);
    let reservation: serde_json::Value = serde_json::from_str(&first.1).unwrap();
    let recorded = reservation["checkout"].as_str().unwrap();
    assert_eq!(
        recorded,
        fs::canonicalize(&spaced).unwrap().to_string_lossy()
    );
    assert!(recorded.ends_with(' '), "{recorded}");

    let plain = root.join("repo");
    let second = run(&reserve_args(&dir, plain.to_str().unwrap(), "plain"));
    assert_eq!(second.0, 0, "{}", second.2);
    let second_record: serde_json::Value = serde_json::from_str(&second.1).unwrap();
    assert_eq!(
        second_record["checkout"].as_str().unwrap(),
        fs::canonicalize(&plain).unwrap().to_string_lossy()
    );
    let _ = fs::remove_dir_all(root);
}

fn pool_only_args(dir: &Path, assignment: &str, keys: &[&str]) -> Vec<String> {
    let mut args = vec![
        "reserve".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--task-id".into(),
        assignment.into(),
        "--assignment-id".into(),
        assignment.into(),
        "--role".into(),
        "build".into(),
        "--template".into(),
        "template".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
        "--pool-limit".into(),
        "2".into(),
    ];
    for key in keys {
        args.push("--pool-key".into());
        args.push((*key).into());
    }
    args
}

#[test]
fn multi_key_pool_occupancy_is_counted_independently_per_key() {
    let (_root, dir) = lab();
    for (assignment, keys) in [("one", vec!["A"]), ("two", vec!["A"])] {
        let result = run(&pool_only_args(&dir, assignment, &keys));
        assert_eq!(result.0, 0, "{}: {}", assignment, result.2);
    }
    let disjoint = run(&pool_only_args(&dir, "three", &["B"]));
    assert_eq!(disjoint.0, 0, "{disjoint:?}");
    let capped = run(&pool_only_args(&dir, "four", &["A", "B"]));
    assert_eq!(capped.0, 2);
    assert!(capped.2.contains("pool-limit-full"), "{capped:?}");

    let (root, dir) = lab();
    let shared = run(&pool_only_args(&dir, "shared", &["A", "B"]));
    assert_eq!(shared.0, 0, "{shared:?}");
    let second_a = run(&pool_only_args(&dir, "second-a", &["A"]));
    assert_eq!(second_a.0, 0, "{second_a:?}");
    let third_a = run(&pool_only_args(&dir, "third-a", &["A"]));
    assert_eq!(third_a.0, 2);
    assert!(third_a.2.contains("pool-limit-full"), "{third_a:?}");
    let _ = fs::remove_dir_all(root);
}

#[test]
fn release_requires_exact_releasable_expected_state() {
    let (_root, dir) = lab();
    let first = run(&reserve_args(
        &dir,
        _root.join("checkout").to_str().unwrap(),
        "expect",
    ));
    assert_eq!(first.0, 0, "{}", first.2);
    let reservation: serde_json::Value = serde_json::from_str(&first.1).unwrap();
    let id = reservation["reservation_id"].as_str().unwrap();

    let missing_expect = vec![
        "release".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id.into(),
    ];
    assert_eq!(run(&missing_expect).0, 2);

    let wrong_expect = vec![
        "release".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id.into(),
        "--expect-state".into(),
        "active".into(),
    ];
    let (code, _, stderr) = run(&wrong_expect);
    assert_eq!(code, 2);
    assert!(stderr.contains("reservation-state-changed"), "{stderr}");

    let correct = vec![
        "release".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id.into(),
        "--expect-state".into(),
        "reserved".into(),
        "--expect-assignment-id".into(),
        "expect".into(),
        "--expect-role".into(),
        "build".into(),
        "--expect-template".into(),
        "template".into(),
        "--expect-task-id".into(),
        "task".into(),
    ];
    assert_eq!(run(&correct).0, 0);
}

#[test]
fn read_only_reservations_creates_nothing_and_fifo_child_never_blocks() {
    let (root, _dir) = lab();
    let absent = root.join("absent-coordination");
    let args = vec![
        "reservations".into(),
        "--coordination-dir".into(),
        absent.to_string_lossy().into_owned(),
    ];
    let (code, stdout, stderr) = run(&args);
    assert_eq!(code, 0, "{stderr}");
    assert_eq!(
        serde_json::from_str::<serde_json::Value>(&stdout).unwrap(),
        serde_json::json!([])
    );
    assert!(!absent.exists());

    let coordination = root.join("empty-coordination");
    fs::create_dir(&coordination).unwrap();
    fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
    let args = vec![
        "reservations".into(),
        "--coordination-dir".into(),
        coordination.to_string_lossy().into_owned(),
    ];
    let (code, stdout, stderr) = run(&args);
    assert_eq!(code, 0, "{stderr}");
    assert_eq!(
        serde_json::from_str::<serde_json::Value>(&stdout).unwrap(),
        serde_json::json!([])
    );
    assert!(!coordination.join("reservations").exists());
    assert!(!coordination.join("lock").exists());

    assert!(
        Command::new("mkfifo")
            .arg(coordination.join("reservations"))
            .status()
            .unwrap()
            .success()
    );
    let result = run_bounded(&args, 3_000);
    assert_eq!(result.0, 2);
    assert!(
        result.2.contains("cannot inspect reservations directory"),
        "{}",
        result.2
    );
    let _ = fs::remove_dir_all(root);
}

#[test]
fn reservation_query_filters_limit_and_cursor_are_authoritative_and_bounded() {
    let (root, dir) = lab();
    for (assignment, key) in [("one", "A"), ("two", "B")] {
        let result = run(&pool_only_args(&dir, assignment, &[key]));
        assert_eq!(result.0, 0, "{}: {}", assignment, result.2);
    }
    let base = vec![
        "reservations".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
    ];
    let all = run(&base);
    assert_eq!(all.0, 0, "{}", all.2);
    let records = serde_json::from_str::<serde_json::Value>(&all.1).unwrap();
    let first = records[0]["reservation_id"].as_str().unwrap().to_string();
    let second = records[1]["reservation_id"].as_str().unwrap().to_string();

    let mut query = base.clone();
    query.extend(["--reservation-id".into(), first.clone()]);
    let result = run(&query);
    let filtered = serde_json::from_str::<serde_json::Value>(&result.1).unwrap();
    assert_eq!(filtered.as_array().unwrap().len(), 1);
    assert_eq!(filtered[0]["reservation_id"], first);

    let mut query = base.clone();
    query.extend(["--task-id".into(), "one".into()]);
    let result = run(&query);
    let filtered = serde_json::from_str::<serde_json::Value>(&result.1).unwrap();
    assert_eq!(filtered.as_array().unwrap().len(), 1);
    assert_eq!(filtered[0]["task_id"], "one");

    let mut query = base.clone();
    query.extend([
        "--state".into(),
        "reserved".into(),
        "--limit".into(),
        "1".into(),
    ]);
    let result = run(&query);
    let filtered = serde_json::from_str::<serde_json::Value>(&result.1).unwrap();
    assert_eq!(filtered.as_array().unwrap().len(), 1);
    assert_eq!(filtered[0]["reservation_id"], first);

    let mut query = base.clone();
    query.extend([
        "--after".into(),
        first.clone(),
        "--limit".into(),
        "10".into(),
    ]);
    let result = run(&query);
    let filtered = serde_json::from_str::<serde_json::Value>(&result.1).unwrap();
    assert_eq!(filtered.as_array().unwrap().len(), 1);
    assert_eq!(filtered[0]["reservation_id"], second);

    let mut query = base.clone();
    query.extend(["--state".into(), "settled".into()]);
    let result = run(&query);
    assert_eq!(
        serde_json::from_str::<serde_json::Value>(&result.1).unwrap(),
        serde_json::json!([])
    );
    let _ = fs::remove_dir_all(root);
}

#[test]
fn oversized_reservation_record_is_rejected_before_any_record_is_written() {
    let (_root, dir) = lab();
    let keys: Vec<String> = (0..145)
        .map(|index| format!("{:03}-{}", index, "x".repeat(497)))
        .collect();
    let mut args = vec![
        "reserve".to_string(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--task-id".into(),
        "oversize".into(),
        "--assignment-id".into(),
        "oversize".into(),
        "--role".into(),
        "build".into(),
        "--template".into(),
        "template".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
    ];
    for key in &keys {
        args.push("--pool-key".into());
        args.push(key.clone());
    }
    let result = run(&args);
    assert_eq!(result.0, 2);
    assert!(
        result.2.contains("reservation-record-oversized"),
        "{}",
        result.2
    );
    let records = fs::read_dir(dir.join("reservations"))
        .unwrap()
        .filter_map(|entry| entry.ok())
        .filter(|entry| entry.path().extension().and_then(|x| x.to_str()) == Some("json"))
        .count();
    assert_eq!(records, 0, "oversized admission left an orphan record");
}

fn write_legacy_oversized_reservation(
    dir: &Path,
    id: &str,
    key_count: usize,
    target_len: usize,
) -> Vec<String> {
    let reservations = dir.join("reservations");
    fs::create_dir_all(&reservations).unwrap();
    fs::set_permissions(dir, fs::Permissions::from_mode(0o700)).unwrap();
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
    (0..key_count)
        .map(|index| format!("{:03}-{}", index, "x".repeat(497)))
        .collect()
}

#[test]
fn legacy_oversized_records_settle_with_compact_receipts_and_release_capacity() {
    let (_root, dir) = lab();
    write_legacy_oversized_reservation(&dir, "rsv_legacy070", 70, 36_903);
    write_legacy_oversized_reservation(&dir, "rsv_legacy145", 145, 75_304);

    let new_reservation = vec![
        "reserve".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--task-id".into(),
        "after-legacy".into(),
        "--assignment-id".into(),
        "after-legacy".into(),
        "--role".into(),
        "build".into(),
        "--template".into(),
        "template".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
        "--total-limit".into(),
        "1".into(),
    ];
    let blocked = run(&new_reservation);
    assert_eq!(blocked.0, 2);
    assert!(blocked.2.contains("total-limit-full"), "{}", blocked.2);

    let commit = run(&[
        "commit".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        "rsv_legacy070".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
    ]);
    assert_eq!(commit.0, 0, "{}", commit.2);
    let receipt: serde_json::Value = serde_json::from_str(&commit.1).unwrap();
    assert_eq!(receipt["state"], "active");
    assert_eq!(receipt["pool_keys_count"], 70);
    assert!(receipt.get("pool_keys").is_none());

    let release = run(&[
        "reconcile".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        "rsv_legacy070".into(),
        "--evidence".into(),
        "failed".into(),
    ]);
    assert_eq!(release.0, 0, "{}", release.2);
    let receipt: serde_json::Value = serde_json::from_str(&release.1).unwrap();
    assert_eq!(receipt["state"], "failed");
    assert_eq!(receipt["pool_keys_count"], 70);
    assert!(receipt.get("pool_keys").is_none());
    assert!(
        receipt["pool_keys_digest"]
            .as_str()
            .unwrap()
            .starts_with("sha256:")
    );

    let reconcile = run(&[
        "reconcile".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        "rsv_legacy145".into(),
        "--evidence".into(),
        "settled".into(),
    ]);
    assert_eq!(reconcile.0, 0, "{}", reconcile.2);
    let receipt: serde_json::Value = serde_json::from_str(&reconcile.1).unwrap();
    assert_eq!(receipt["state"], "settled");
    assert_eq!(receipt["pool_keys_count"], 145);
    assert!(receipt.get("pool_keys").is_none());

    let persisted: serde_json::Value =
        serde_json::from_slice(&fs::read(dir.join("reservations/rsv_legacy145.json")).unwrap())
            .unwrap();
    assert_eq!(persisted["state"], "settled");
    assert_eq!(persisted["pool_keys"].as_array().unwrap().len(), 145);
    assert!(persisted.get("pool_keys_count").is_none());

    let admitted = run(&new_reservation);
    assert_eq!(admitted.0, 0, "{}", admitted.2);
}

fn write_historical_identity_reservation(dir: &Path, id: &str, assignment: &str, state: &str) {
    let reservations = dir.join("reservations");
    fs::create_dir_all(&reservations).unwrap();
    fs::set_permissions(dir, fs::Permissions::from_mode(0o700)).unwrap();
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
fn historical_released_identity_records_are_compatible_and_new_writes_stay_strict() {
    for (index, assignment) in [" ", "\u{001c}", "\u{001c}\u{2003}"]
        .into_iter()
        .enumerate()
    {
        let (root, dir) = lab();
        write_historical_identity_reservation(&dir, "rsv_historical", assignment, "released");
        let coordination = dir.to_string_lossy().into_owned();
        let check = run(&[
            "check-reservations".into(),
            "--coordination-dir".into(),
            coordination.clone(),
        ]);
        assert_eq!(check.0, 0, "check {assignment:?}: {}", check.2);
        assert_eq!(
            serde_json::from_str::<serde_json::Value>(&check.1).unwrap()["state"],
            "compatible"
        );
        let list = run(&[
            "reservations".into(),
            "--coordination-dir".into(),
            coordination.clone(),
        ]);
        assert_eq!(list.0, 0, "list {assignment:?}: {}", list.2);
        let records: serde_json::Value = serde_json::from_str(&list.1).unwrap();
        assert_eq!(records[0]["assignment_id"], assignment);

        let checkout = root.join("checkout").to_string_lossy().into_owned();
        let fresh = run(&reserve_args(&dir, &checkout, &format!("fresh-{index}")));
        assert_eq!(fresh.0, 0, "fresh {assignment:?}: {}", fresh.2);
        let strict = run(&reserve_args(&dir, &checkout, assignment));
        assert_eq!(strict.0, 2, "new write accepted {assignment:?}");
        assert!(
            strict.2.contains("invalid reservation identity"),
            "strict {assignment:?}: {}",
            strict.2
        );
        let _ = fs::remove_dir_all(root);
    }
}

#[test]
fn historical_unresolved_identity_records_count_capacity_and_reconcile() {
    for assignment in [" ", "\u{001c}", "\u{001c}\u{2003}"] {
        let (root, dir) = lab();
        write_historical_identity_reservation(&dir, "rsv_historical", assignment, "reserved");
        let coordination = dir.to_string_lossy().into_owned();
        let check = run(&[
            "check-reservations".into(),
            "--coordination-dir".into(),
            coordination.clone(),
        ]);
        assert_eq!(check.0, 0, "check {assignment:?}: {}", check.2);
        let exact = run(&[
            "reservations".into(),
            "--coordination-dir".into(),
            coordination.clone(),
            "--reservation-id".into(),
            "rsv_historical".into(),
        ]);
        assert_eq!(exact.0, 0, "exact {assignment:?}: {}", exact.2);
        let records: serde_json::Value = serde_json::from_str(&exact.1).unwrap();
        assert_eq!(records.as_array().unwrap().len(), 1);
        assert_eq!(records[0]["assignment_id"], assignment);

        let checkout = root.join("checkout").to_string_lossy().into_owned();
        let mut capped_args = reserve_args(&dir, &checkout, "capacity-probe");
        let position = capped_args.iter().position(|arg| arg == "8").unwrap();
        capped_args[position] = "1".into();
        let capped = run(&capped_args);
        assert_eq!(capped.0, 2, "capacity not counted for {assignment:?}");
        assert!(
            capped.2.contains("total-limit-full"),
            "capacity {assignment:?}: {}",
            capped.2
        );

        let reconcile = run(&[
            "reconcile".into(),
            "--coordination-dir".into(),
            coordination.clone(),
            "--reservation-id".into(),
            "rsv_historical".into(),
            "--evidence".into(),
            "settled".into(),
        ]);
        assert_eq!(reconcile.0, 0, "reconcile {assignment:?}: {}", reconcile.2);
        let receipt: serde_json::Value = serde_json::from_str(&reconcile.1).unwrap();
        assert_eq!(receipt["state"], "settled");
        assert_eq!(receipt["assignment_id"], assignment);
        let fresh = run(&reserve_args(&dir, &checkout, "capacity-probe"));
        assert_eq!(fresh.0, 0, "released capacity {assignment:?}: {}", fresh.2);
        let _ = fs::remove_dir_all(root);
    }
}

#[test]
fn persisted_empty_and_oversized_identity_records_fail_closed() {
    for (index, assignment) in [String::new(), "é".repeat(257)].into_iter().enumerate() {
        let (root, dir) = lab();
        write_historical_identity_reservation(
            &dir,
            "rsv_invalid",
            &assignment,
            if index == 0 { "released" } else { "reserved" },
        );
        let coordination = dir.to_string_lossy().into_owned();
        for command in ["check-reservations", "reservations"] {
            let result = run(&[
                command.into(),
                "--coordination-dir".into(),
                coordination.clone(),
            ]);
            assert_eq!(
                result.0, 2,
                "{command} accepted invalid persisted identity {assignment:?}"
            );
            assert!(
                result.2.contains("reservation-malformed")
                    || result.2.contains("reservation-store-malformed"),
                "{command} invalid persisted identity {assignment:?}: {}",
                result.2
            );
        }
        let exact = run(&[
            "reservations".into(),
            "--coordination-dir".into(),
            coordination.clone(),
            "--reservation-id".into(),
            "rsv_invalid".into(),
        ]);
        assert_eq!(exact.0, 2, "exact read accepted {assignment:?}");
        let _ = fs::remove_dir_all(root);
    }
}

#[test]
fn reserve_refuses_a_policy_file_that_does_not_match_the_revision() {
    let (root, dir) = lab();
    let checkout = root.join("checkout").to_string_lossy().into_owned();
    let policy = root.join("policy.json");
    fs::write(&policy, br#"{"version":1}"#).unwrap();
    let mut args = reserve_args(&dir, &checkout, "bound");
    args.push("--policy".into());
    args.push(policy.to_string_lossy().into_owned());
    let (code, _stdout, stderr) = run(&args);
    assert_ne!(code, 0);
    assert!(
        stderr.contains("policy-revision-mismatch"),
        "policy binding: {stderr}"
    );
    let _ = fs::remove_dir_all(root);
}

#[test]
fn governed_commit_requires_the_current_policy_file() {
    let (root, dir) = lab();
    let checkout = root.join("checkout").to_string_lossy().into_owned();
    let policy = root.join("policy.json");
    let bytes = br#"{"version":1,"templates":{"template":{"quality":1,"approved":{"executable":"/bin/true","permission":"ask","launch_digest":"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}}},"roles":{"build":{"preference":["template"]}}}"#;
    fs::write(&policy, bytes).unwrap();
    let digest = format!("sha256:{:x}", Sha256::digest(bytes));
    let mut args = reserve_args(&dir, &checkout, "governed");
    if let Some(revision) = args
        .iter_mut()
        .skip_while(|item| item.as_str() != "--policy-revision")
        .nth(1)
    {
        *revision = digest.clone();
    }
    args.push("--policy".into());
    args.push(policy.to_string_lossy().into_owned());
    let (code, stdout, stderr) = run(&args);
    assert_eq!(code, 0, "governed reserve: {stderr}");
    let reserved: serde_json::Value = serde_json::from_str(&stdout).expect("reserve json");
    let id = reserved["reservation_id"].as_str().expect("reservation id");
    let commit = vec![
        "commit".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id.into(),
        "--policy-revision".into(),
        digest.clone(),
        "--template-revision".into(),
        "template".into(),
    ];
    let (code, _stdout, stderr) = run(&commit);
    assert_ne!(code, 0);
    assert!(
        stderr.contains("policy-source-required"),
        "governed commit without the current policy: {stderr}"
    );
    let reconcile = vec![
        "reconcile".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        reserved["reservation_id"]
            .as_str()
            .expect("reservation id")
            .into(),
        "--evidence".into(),
        "live".into(),
    ];
    let (code, _stdout, stderr) = run(&reconcile);
    assert_ne!(
        code, 0,
        "governed live reconcile without the current policy: {stderr}"
    );
    assert!(
        stderr.contains("policy-source-required"),
        "governed live reconcile without the current policy: {stderr}"
    );
    let copy = root.join("policy-copy.json");
    fs::write(&copy, bytes).unwrap();
    let mut copied = commit.clone();
    copied.push("--policy".into());
    copied.push(copy.to_string_lossy().into_owned());
    let (code, _stdout, stderr) = run(&copied);
    assert_ne!(code, 0);
    assert!(
        stderr.contains("policy-source-mismatch"),
        "same bytes at another path were accepted: {stderr}"
    );
    let mut copied_live = reconcile.clone();
    copied_live.push("--policy".into());
    copied_live.push(copy.to_string_lossy().into_owned());
    let (code, _stdout, stderr) = run(&copied_live);
    assert_ne!(code, 0);
    assert!(
        stderr.contains("policy-source-mismatch"),
        "same bytes activated a different policy source: {stderr}"
    );
    let mut with_policy = commit.clone();
    with_policy.push("--policy".into());
    with_policy.push(policy.to_string_lossy().into_owned());
    let (code, _stdout, stderr) = run(&with_policy);
    assert_eq!(code, 0, "governed commit with the same policy: {stderr}");
    let other = root.join("other.json");
    let other_bytes = br#"{"version":1,"templates":{"template":{"quality":2,"approved":{"executable":"/bin/true","permission":"ask","launch_digest":"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}}},"roles":{"build":{"preference":["template"]}}}"#;
    fs::write(&other, other_bytes).unwrap();
    let other_digest = format!("sha256:{:x}", Sha256::digest(other_bytes));
    assert_ne!(other_digest, digest);
    let other_checkout_path = root.join("other-checkout");
    git_repo(&other_checkout_path, false);
    let other_checkout = other_checkout_path.to_string_lossy().into_owned();
    let mut changed_args = reserve_args(&dir, &other_checkout, "changed");
    if let Some(revision) = changed_args
        .iter_mut()
        .skip_while(|item| item.as_str() != "--policy-revision")
        .nth(1)
    {
        *revision = digest.clone();
    }
    changed_args.push("--policy".into());
    changed_args.push(policy.to_string_lossy().into_owned());
    let (code, stdout, stderr) = run(&changed_args);
    assert_eq!(code, 0, "second governed reserve: {stderr}");
    let changed_reserved: serde_json::Value = serde_json::from_str(&stdout).expect("changed json");
    let changed = vec![
        "commit".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        changed_reserved["reservation_id"]
            .as_str()
            .expect("changed id")
            .into(),
        "--policy-revision".into(),
        digest.clone(),
        "--template-revision".into(),
        "template".into(),
        "--policy".into(),
        other.to_string_lossy().into_owned(),
    ];
    let (code, _stdout, stderr) = run(&changed);
    assert_ne!(code, 0);
    assert!(
        stderr.contains("policy-revision-mismatch"),
        "changed policy was accepted: {stderr}"
    );
    let standalone_dir = root.join("standalone-coordination");
    fs::create_dir_all(&standalone_dir).unwrap();
    fs::set_permissions(&standalone_dir, fs::Permissions::from_mode(0o700)).unwrap();
    let standalone_checkout_path = root.join("standalone-checkout");
    git_repo(&standalone_checkout_path, false);
    let mut standalone = reserve_args(
        &standalone_dir,
        &standalone_checkout_path.to_string_lossy(),
        "standalone",
    );
    let standalone_revision =
        "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa".to_string();
    if let Some(revision) = standalone
        .iter_mut()
        .skip_while(|item| item.as_str() != "--policy-revision")
        .nth(1)
    {
        *revision = standalone_revision.clone();
    }
    let (code, stdout, stderr) = run(&standalone);
    assert_eq!(code, 0, "standalone reserve: {stderr}");
    let reserved: serde_json::Value = serde_json::from_str(&stdout).expect("standalone json");
    let standalone_commit = vec![
        "commit".into(),
        "--coordination-dir".into(),
        standalone_dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        reserved["reservation_id"]
            .as_str()
            .expect("standalone id")
            .into(),
        "--policy-revision".into(),
        standalone_revision,
        "--template-revision".into(),
        "template".into(),
    ];
    let (code, _stdout, stderr) = run(&standalone_commit);
    assert_eq!(code, 0, "standalone commit without a policy file: {stderr}");
    let _ = fs::remove_dir_all(root);
}

#[test]
fn commit_accepts_the_policy_file_reserve_already_binds() {
    let (root, dir) = lab();
    let policy = root.join("policy.json");
    fs::write(&policy, br#"{"version":1}"#).unwrap();
    let args = vec![
        "commit".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        "missing".into(),
        "--policy-revision".into(),
        "sha256:unrelated".into(),
        "--template-revision".into(),
        "template".into(),
        "--policy".into(),
        policy.to_string_lossy().into_owned(),
    ];
    let (code, _stdout, stderr) = run(&args);
    assert_ne!(code, 0);
    assert!(
        !stderr.contains("unexpected argument"),
        "commit dropped the shared policy file: {stderr}"
    );
    assert!(
        stderr.contains("policy-revision-mismatch"),
        "commit did not bind the policy file: {stderr}"
    );
    let _ = fs::remove_dir_all(root);
}

#[test]
fn omitted_cap_uses_the_configured_scope_limit() {
    let cases = [
        ("shared-repo", None, false, "repository-limit-full"),
        ("shared-repo", Some("1"), false, "repository-limit-full"),
        ("shared-repo", Some("2"), false, "configured-limit-mismatch"),
        ("other-repo", None, true, ""),
        ("other-repo", Some("1"), true, ""),
        ("other-repo", Some("2"), true, ""),
    ];
    for (repository, limit, allow, reason) in cases {
        let (root, dir) = lab();
        let first = run(&[
            "reserve".into(),
            "--coordination-dir".into(),
            dir.to_string_lossy().into_owned(),
            "--task-id".into(),
            "first".into(),
            "--assignment-id".into(),
            "first".into(),
            "--role".into(),
            "build".into(),
            "--template".into(),
            "template".into(),
            "--policy-revision".into(),
            "policy".into(),
            "--template-revision".into(),
            "template".into(),
            "--repository".into(),
            "shared-repo".into(),
            "--repository-limit".into(),
            "1".into(),
        ]);
        assert_eq!(first.0, 0, "{repository:?} {limit:?}: {}", first.2);
        let mut second = vec![
            "reserve".into(),
            "--coordination-dir".into(),
            dir.to_string_lossy().into_owned(),
            "--task-id".into(),
            "second".into(),
            "--assignment-id".into(),
            "second".into(),
            "--role".into(),
            "build".into(),
            "--template".into(),
            "template".into(),
            "--policy-revision".into(),
            "policy".into(),
            "--template-revision".into(),
            "template".into(),
            "--repository".into(),
            repository.into(),
        ];
        if let Some(limit) = limit {
            second.push("--repository-limit".into());
            second.push(limit.into());
        }
        let result = run(&second);
        if allow {
            assert_eq!(
                result.0, 0,
                "{repository:?} {limit:?} inherited a cap: {}",
                result.2
            );
        } else {
            assert_eq!(result.0, 2, "{repository:?} {limit:?}: {}", result.1);
            assert!(
                result.2.contains(reason),
                "{repository:?} {limit:?} expected {reason}: {}",
                result.2
            );
        }
        let _ = fs::remove_dir_all(root);
    }
}

#[test]
fn a_pool_cap_does_not_cross_to_a_different_key_set() {
    let (root, dir) = lab();
    let first = run(&[
        "reserve".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--task-id".into(),
        "first".into(),
        "--assignment-id".into(),
        "first".into(),
        "--role".into(),
        "build".into(),
        "--template".into(),
        "template".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
        "--pool-key".into(),
        "alpha".into(),
        "--pool-key".into(),
        "beta".into(),
        "--pool-limit".into(),
        "1".into(),
    ]);
    assert_eq!(first.0, 0, "{}", first.2);
    let other = run(&[
        "reserve".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--task-id".into(),
        "other".into(),
        "--assignment-id".into(),
        "other".into(),
        "--role".into(),
        "build".into(),
        "--template".into(),
        "template".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
        "--pool-key".into(),
        "alpha".into(),
    ]);
    assert_eq!(
        other.0, 2,
        "a shared key omitted the configured cap: {}",
        other.2
    );
    assert!(
        other.2.contains("pool-limit-full"),
        "a shared key omitted the configured cap: {}",
        other.2
    );
    let unrelated = run(&[
        "reserve".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--task-id".into(),
        "unrelated".into(),
        "--assignment-id".into(),
        "unrelated".into(),
        "--role".into(),
        "build".into(),
        "--template".into(),
        "template".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
        "--pool-key".into(),
        "gamma".into(),
    ]);
    assert_eq!(
        unrelated.0, 0,
        "an unrelated key inherited another set's cap: {}",
        unrelated.2
    );
    let _ = fs::remove_dir_all(root);
}

#[test]
fn a_released_standalone_cap_does_not_stay_permanent() {
    let (root, dir) = lab();
    let first = run(&[
        "reserve".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--task-id".into(),
        "first".into(),
        "--assignment-id".into(),
        "first".into(),
        "--role".into(),
        "build".into(),
        "--template".into(),
        "template".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
        "--pool-key".into(),
        "alpha".into(),
        "--pool-key".into(),
        "beta".into(),
        "--pool-limit".into(),
        "1".into(),
    ]);
    assert_eq!(first.0, 0, "{}", first.2);
    let id = serde_json::from_str::<serde_json::Value>(&first.1).unwrap()["reservation_id"]
        .as_str()
        .unwrap()
        .to_string();
    let released = run(&[
        "release".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id,
        "--expect-state".into(),
        "reserved".into(),
        "--expect-assignment-id".into(),
        "first".into(),
        "--expect-role".into(),
        "build".into(),
        "--expect-template".into(),
        "template".into(),
        "--expect-task-id".into(),
        "first".into(),
    ]);
    assert_eq!(released.0, 0, "{}", released.2);
    let later = run(&[
        "reserve".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--task-id".into(),
        "later".into(),
        "--assignment-id".into(),
        "later".into(),
        "--role".into(),
        "build".into(),
        "--template".into(),
        "template".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
        "--pool-key".into(),
        "alpha".into(),
    ]);
    assert_eq!(later.0, 0, "{}", later.2);
    let fourth = run(&[
        "reserve".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--task-id".into(),
        "fourth".into(),
        "--assignment-id".into(),
        "fourth".into(),
        "--role".into(),
        "build".into(),
        "--template".into(),
        "template".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
        "--pool-key".into(),
        "alpha".into(),
    ]);
    assert_eq!(
        fourth.0, 0,
        "a released standalone cap stayed permanent: {}",
        fourth.2
    );
    let unrelated = run(&[
        "reserve".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--task-id".into(),
        "unrelated".into(),
        "--assignment-id".into(),
        "unrelated".into(),
        "--role".into(),
        "build".into(),
        "--template".into(),
        "template".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
        "--pool-key".into(),
        "gamma".into(),
    ]);
    assert_eq!(
        unrelated.0, 0,
        "a settled key capped an unrelated key: {}",
        unrelated.2
    );
    let _ = fs::remove_dir_all(root);
}

#[test]
fn an_uncertain_claim_belongs_to_one_dispatch() {
    let (root, dir) = lab();
    let checkout = root.join("checkout");
    fs::create_dir_all(&checkout).unwrap();
    let checkout_arg = checkout.to_string_lossy().into_owned();
    let reserved = run(&reserve_args(&dir, &checkout_arg, "one-dispatch"));
    assert_eq!(reserved.0, 0, "{}", reserved.2);
    let receipt: serde_json::Value = serde_json::from_str(&reserved.1).unwrap();
    let id = receipt["reservation_id"].as_str().unwrap().to_string();
    let bare = run(&[
        "reconcile".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id.clone(),
        "--evidence".into(),
        "uncertain".into(),
    ]);
    assert_eq!(
        bare.0, 2,
        "a reserved receipt accepted an unclaimed uncertain mark: {}",
        bare.2
    );
    assert!(bare.2.contains("reservation-not-releasable"), "{}", bare.2);
    let claimed = run(&[
        "reconcile".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id.clone(),
        "--evidence".into(),
        "uncertain".into(),
        "--expect-dispatch-id".into(),
        "attempt-1".into(),
    ]);
    assert_eq!(claimed.0, 0, "{}", claimed.2);
    let other = run(&[
        "reconcile".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id.clone(),
        "--evidence".into(),
        "uncertain".into(),
        "--expect-dispatch-id".into(),
        "attempt-2".into(),
    ]);
    assert_eq!(
        other.0, 2,
        "a second dispatch reused the reserved reply: {}",
        other.2
    );
    let again = run(&[
        "reconcile".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id.clone(),
        "--evidence".into(),
        "uncertain".into(),
        "--expect-dispatch-id".into(),
        "attempt-1".into(),
    ]);
    assert_eq!(
        again.0, 0,
        "the same dispatch could not recover its claim: {}",
        again.2
    );
    let wrong = run(&[
        "reconcile".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id.clone(),
        "--evidence".into(),
        "failed".into(),
        "--expect-dispatch-id".into(),
        "attempt-2".into(),
    ]);
    assert_eq!(
        wrong.0, 2,
        "a different dispatch settled the claimed receipt: {}",
        wrong.2
    );
    assert!(
        wrong.2.contains("reservation-identity-mismatch"),
        "{}",
        wrong.2
    );
    let owned = run(&[
        "reconcile".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id,
        "--evidence".into(),
        "failed".into(),
        "--expect-dispatch-id".into(),
        "attempt-1".into(),
    ]);
    assert_eq!(
        owned.0, 0,
        "the owning dispatch could not settle its claim: {}",
        owned.2
    );
    let _ = fs::remove_dir_all(root);
}

#[test]
fn an_unclaimed_receipt_rejects_a_supplied_owner() {
    let (root, dir) = lab();
    let checkout = root.join("checkout");
    fs::create_dir_all(&checkout).unwrap();
    let checkout_arg = checkout.to_string_lossy().into_owned();
    let reserved = run(&reserve_args(&dir, &checkout_arg, "unclaimed-owner"));
    assert_eq!(reserved.0, 0, "{}", reserved.2);
    let receipt: serde_json::Value = serde_json::from_str(&reserved.1).unwrap();
    let id = receipt["reservation_id"].as_str().unwrap().to_string();
    let supplied = run(&[
        "commit".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id.clone(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
        "--expect-dispatch-id".into(),
        "attempt-1".into(),
    ]);
    assert_eq!(
        supplied.0, 2,
        "an unclaimed commit accepted a supplied owner: {}",
        supplied.2
    );
    assert!(
        supplied.2.contains("reservation-identity-mismatch"),
        "{}",
        supplied.2
    );
    let settled = run(&[
        "reconcile".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id,
        "--evidence".into(),
        "failed".into(),
        "--expect-dispatch-id".into(),
        "attempt-1".into(),
    ]);
    assert_eq!(
        settled.0, 2,
        "an unclaimed reconcile accepted a supplied owner: {}",
        settled.2
    );
    assert!(
        settled.2.contains("reservation-identity-mismatch"),
        "{}",
        settled.2
    );
    let _ = fs::remove_dir_all(root);
}

#[test]
fn fixed_command_reservation_identity_is_explicit_and_validated() {
    let (root, dir) = lab();
    let checkout = root.join("checkout").to_string_lossy().into_owned();
    let args = vec![
        "reserve".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--task-id".into(),
        "fixed-task".into(),
        "--assignment-id".into(),
        "fixed-assignment".into(),
        "--role".into(),
        "build".into(),
        "--policy-revision".into(),
        "sha256:fixed".into(),
        "--template-revision".into(),
        "sha256:argv".into(),
        "--checkout".into(),
        checkout.clone(),
        "--fixed-command".into(),
    ];
    let (code, stdout, stderr) = run(&args);
    assert_eq!(code, 0, "fixed reserve: {stderr}");
    let receipt: serde_json::Value = serde_json::from_str(&stdout).expect("fixed receipt");
    assert_eq!(receipt["template"], "");
    assert_eq!(receipt["fixed_command"], true);
    assert_eq!(receipt["template_revision"], "sha256:argv");

    let mut without_flag = args.clone();
    without_flag.retain(|arg| arg != "--fixed-command");
    if let Some(assignment) = without_flag
        .iter_mut()
        .skip_while(|item| item.as_str() != "--assignment-id")
        .nth(1)
    {
        *assignment = "other-assignment".into();
    }
    let (code, stdout, stderr) = run(&without_flag);
    assert_eq!(code, 2);
    assert!(stderr.contains("invalid reservation identity"), "{stderr}");
    let refusal: serde_json::Value = serde_json::from_str(&stdout).expect("structured refusal");
    assert_eq!(refusal["schema"], "sum-route-refusal-v1");
    assert_eq!(refusal["phase"], "pre-mutation");
    assert_eq!(refusal["command"], "reserve");
    assert_eq!(refusal["diagnostic"], "invalid reservation identity");
    let _ = fs::remove_dir_all(root);
}

#[test]
fn pre_mutation_capacity_refusal_is_structured_and_leaves_no_receipt() {
    let (root, dir) = lab();
    let checkout = root.join("checkout").to_string_lossy().into_owned();
    let first = reserve_args(&dir, &checkout, "first");
    let (code, _stdout, stderr) = run(&first);
    assert_eq!(code, 0, "first reserve: {stderr}");
    let second = reserve_args(&dir, &checkout, "second");
    let (code, stdout, stderr) = run(&second);
    assert_eq!(code, 2);
    assert!(stderr.contains("checkout-writer-active"), "{stderr}");
    let refusal: serde_json::Value = serde_json::from_str(&stdout).expect("structured refusal");
    assert_eq!(refusal["schema"], "sum-route-refusal-v1");
    assert_eq!(refusal["phase"], "pre-mutation");
    assert_eq!(refusal["command"], "reserve");
    assert_eq!(refusal["diagnostic"], "checkout-writer-active");
    let query = vec![
        "reservations".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--assignment-id".into(),
        "second".into(),
    ];
    let (code, stdout, stderr) = run(&query);
    assert_eq!(code, 0, "reservation query: {stderr}");
    assert_eq!(
        serde_json::from_str::<serde_json::Value>(&stdout).unwrap(),
        serde_json::json!([])
    );
    let _ = fs::remove_dir_all(root);
}

#[test]
fn qualify_active_checks_current_policy_source_digest_and_template_revision() {
    let (root, dir) = lab();
    let checkout = root.join("checkout").to_string_lossy().into_owned();
    let policy = root.join("policy.json");
    let bytes = br#"{"version":1,"templates":{"template":{"max_concurrent":1,"quality":1,"approved":{"executable":"/bin/true","permission":"ask","launch_digest":"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}}},"roles":{"build":{"preference":["template"]}}}"#;
    fs::write(&policy, bytes).unwrap();
    let digest = format!("sha256:{:x}", Sha256::digest(bytes));
    let mut args = reserve_args(&dir, &checkout, "governed-qualify");
    if let Some(revision) = args
        .iter_mut()
        .skip_while(|item| item.as_str() != "--policy-revision")
        .nth(1)
    {
        *revision = digest.clone();
    }
    args.push("--template-limit".into());
    args.push("1".into());
    args.push("--policy".into());
    args.push(policy.to_string_lossy().into_owned());
    let (code, stdout, stderr) = run(&args);
    assert_eq!(code, 0, "governed reserve: {stderr}");
    let reserved: serde_json::Value = serde_json::from_str(&stdout).expect("reserve json");
    let id = reserved["reservation_id"]
        .as_str()
        .expect("reservation id")
        .to_string();
    let commit = vec![
        "commit".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id.clone(),
        "--policy-revision".into(),
        digest.clone(),
        "--template-revision".into(),
        "template".into(),
        "--policy".into(),
        policy.to_string_lossy().into_owned(),
    ];
    let (code, _stdout, stderr) = run(&commit);
    assert_eq!(code, 0, "governed commit: {stderr}");
    let qualify = vec![
        "qualify-reservation".into(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--reservation-id".into(),
        id.clone(),
        "--policy".into(),
        policy.to_string_lossy().into_owned(),
        "--template-revision".into(),
        "template".into(),
    ];
    let (code, stdout, stderr) = run(&qualify);
    assert_eq!(code, 0, "current policy qualification: {stderr}");
    let qualified: serde_json::Value = serde_json::from_str(&stdout).expect("qualification json");
    assert_eq!(qualified["reservation_id"], id);
    assert_eq!(qualified["state"], "active");

    let mut wrong_revision = qualify.clone();
    let last = wrong_revision.len() - 1;
    wrong_revision[last] = "changed-template".into();
    let (code, stdout, stderr) = run(&wrong_revision);
    assert_eq!(code, 2);
    assert!(stderr.contains("template-revision-changed"), "{stderr}");
    let refusal: serde_json::Value = serde_json::from_str(&stdout).expect("structured refusal");
    assert_eq!(refusal["diagnostic"], "template-revision-changed");

    let changed_bytes = br#"{"version":1,"templates":{"template":{"max_concurrent":2,"quality":1,"approved":{"executable":"/bin/true","permission":"ask","launch_digest":"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}}},"roles":{"build":{"preference":["template"]}}}"#;
    fs::write(&policy, changed_bytes).unwrap();
    let (code, stdout, stderr) = run(&qualify);
    assert_eq!(code, 2);
    assert!(stderr.contains("policy-revision-mismatch"), "{stderr}");
    let refusal: serde_json::Value = serde_json::from_str(&stdout).expect("structured refusal");
    assert_eq!(refusal["diagnostic"], "policy-revision-mismatch");
    let _ = fs::remove_dir_all(root);
}
