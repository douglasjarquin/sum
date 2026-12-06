use std::fs;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicUsize, Ordering};

static NEXT: AtomicUsize = AtomicUsize::new(0);

pub fn canonicalize_directory(path: &Path) -> PathBuf {
    fs::create_dir_all(path).unwrap();
    fs::canonicalize(path).unwrap()
}

pub fn canonical_fixture_root(prefix: &str) -> PathBuf {
    let root = Path::new(env!("CARGO_TARGET_TMPDIR")).join(format!(
        "{prefix}-{}-{}",
        std::process::id(),
        NEXT.fetch_add(1, Ordering::SeqCst)
    ));
    let _ = fs::remove_dir_all(&root);
    canonicalize_directory(&root)
}
