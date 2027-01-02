#[path = "common/mod.rs"]
mod common;
#[cfg(target_os = "linux")]
#[path = "common/executable.rs"]
mod executable;

use std::fs;
use std::path::Path;

#[test]
fn canonicalize_directory_uses_the_real_path_when_a_parent_is_a_symlink() {
    use std::os::unix::fs::symlink;

    let real = common::canonical_fixture_root("canonical-real");
    let links = common::canonical_fixture_root("canonical-links");
    let link = links.join("target");
    symlink(&real, &link).unwrap();
    let requested = link.join("lab");
    let resolved = common::canonicalize_directory(&requested);
    assert_eq!(resolved, fs::canonicalize(&requested).unwrap());
    assert_ne!(resolved, requested);
    let _ = fs::remove_dir_all(&real);
    let _ = fs::remove_dir_all(&links);
}

#[test]
fn cargo_target_tmpdir_is_only_named_by_the_fixture_helper() {
    let tests = Path::new(env!("CARGO_MANIFEST_DIR")).join("tests");
    let mut offenders = Vec::new();
    let needle = ["CARGO", "_TARGET_", "TMPDIR"].concat();
    collect_mentions(&tests, &tests, &needle, &mut offenders);
    assert!(
        offenders.is_empty(),
        "build temporary fixture roots with canonical_fixture_root in tests/common/mod.rs so a symlinked CARGO_TARGET_DIR cannot split path identity: {offenders:?}"
    );
}

#[test]
fn executable_fixtures_are_only_made_by_the_executable_helper() {
    let tests = Path::new(env!("CARGO_MANIFEST_DIR")).join("tests");
    let mut offenders = Vec::new();
    let needle = ["from_mode(", "0o755)"].concat();
    collect_mentions(&tests, &tests, &needle, &mut offenders);
    assert!(
        offenders.is_empty(),
        "write executable fixtures with write_executable in tests/common/executable.rs so a parallel test's fork cannot make them \"Text file busy\": {offenders:?}"
    );
}

/// Linux refuses to exec a file that any process holds open for writing; other platforms cannot show the race.
#[cfg(target_os = "linux")]
#[test]
fn executable_fixtures_run_while_other_test_threads_spawn_processes() {
    use std::process::Command;
    use std::sync::Arc;
    use std::sync::atomic::{AtomicBool, Ordering};
    use std::thread;

    let root = common::canonical_fixture_root("executable-fixture");
    let stop = Arc::new(AtomicBool::new(false));
    let spawners: Vec<_> = (0..4)
        .map(|_| {
            let stop = Arc::clone(&stop);
            thread::spawn(move || {
                while !stop.load(Ordering::Relaxed) {
                    Command::new("true").status().unwrap();
                }
            })
        })
        .collect();
    let mut busy = Vec::new();
    for attempt in 0..200 {
        let program = root.join(format!("program-{attempt}"));
        executable::write_executable(&program, "#!/bin/sh\nexit 0\n");
        match Command::new(&program).status() {
            Ok(status) => assert!(status.success(), "{}: {status}", program.display()),
            Err(error) => busy.push(format!("{}: {error}", program.display())),
        }
    }
    stop.store(true, Ordering::Relaxed);
    for spawner in spawners {
        spawner.join().unwrap();
    }
    let _ = fs::remove_dir_all(&root);
    assert!(
        busy.is_empty(),
        "freshly written fixtures could not run: {busy:?}"
    );
}

fn collect_mentions(tests: &Path, dir: &Path, needle: &str, offenders: &mut Vec<String>) {
    for entry in fs::read_dir(dir).unwrap() {
        let path = entry.unwrap().path();
        if path.file_name().and_then(|name| name.to_str()) == Some("common") {
            continue;
        }
        if path.is_dir() {
            collect_mentions(tests, &path, needle, offenders);
            continue;
        }
        if path.extension().and_then(|extension| extension.to_str()) != Some("rs") {
            continue;
        }
        let text = fs::read_to_string(&path).unwrap();
        if text.contains(needle) {
            offenders.push(path.strip_prefix(tests).unwrap().display().to_string());
        }
    }
}
