#[path = "common/mod.rs"]
mod common;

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
    collect_tmpdir_mentions(&tests, &tests, &mut offenders);
    assert!(
        offenders.is_empty(),
        "build temporary fixture roots with canonical_fixture_root in tests/common/mod.rs so a symlinked CARGO_TARGET_DIR cannot split path identity: {offenders:?}"
    );
}

fn collect_tmpdir_mentions(tests: &Path, dir: &Path, offenders: &mut Vec<String>) {
    for entry in fs::read_dir(dir).unwrap() {
        let path = entry.unwrap().path();
        if path.file_name().and_then(|name| name.to_str()) == Some("common") {
            continue;
        }
        if path.is_dir() {
            collect_tmpdir_mentions(tests, &path, offenders);
            continue;
        }
        if path.extension().and_then(|extension| extension.to_str()) != Some("rs") {
            continue;
        }
        let text = fs::read_to_string(&path).unwrap();
        let needle = ["CARGO", "_TARGET_", "TMPDIR"].concat();
        if text.contains(&needle) {
            offenders.push(path.strip_prefix(tests).unwrap().display().to_string());
        }
    }
}
