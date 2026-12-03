//! Embeds a deterministic digest of the source that produced this binary.

use std::fs;
use std::path::{Path, PathBuf};

use sha2::{Digest, Sha256};

fn append_length_prefixed(out: &mut Vec<u8>, bytes: &[u8]) {
    let len = u64::try_from(bytes.len()).expect("frame length exceeds u64");
    out.extend_from_slice(&len.to_be_bytes());
    out.extend_from_slice(bytes);
}

fn source_files(dir: &Path, base: &Path, files: &mut Vec<PathBuf>) {
    println!("cargo:rerun-if-changed={}", dir.display());
    for entry in fs::read_dir(dir).expect("read source directory") {
        let entry = entry.expect("source directory entry");
        let path = entry.path();
        let file_type = entry.file_type().expect("source file type");
        if file_type.is_dir() {
            source_files(&path, base, files);
        } else if file_type.is_file() {
            files.push(
                path.strip_prefix(base)
                    .expect("source prefix")
                    .to_path_buf(),
            );
        }
    }
}

fn main() {
    let root = PathBuf::from(std::env::var_os("CARGO_MANIFEST_DIR").expect("manifest dir"));
    let mut files = vec![
        PathBuf::from("Cargo.toml"),
        PathBuf::from("Cargo.lock"),
        PathBuf::from("build.rs"),
    ];
    source_files(&root.join("src"), &root, &mut files);
    files.sort_by_key(|path| path.to_string_lossy().replace('\\', "/"));

    let mut canonical = Vec::new();
    append_length_prefixed(&mut canonical, b"sum-route-source-v1");
    for relative in &files {
        append_length_prefixed(
            &mut canonical,
            relative.to_string_lossy().replace('\\', "/").as_bytes(),
        );
        append_length_prefixed(
            &mut canonical,
            &fs::read(root.join(relative)).expect("read source file"),
        );
        println!("cargo:rerun-if-changed={}", root.join(relative).display());
    }
    println!(
        "cargo:rustc-env=SUM_ROUTE_SOURCE_DIGEST=sha256:{:x}",
        Sha256::digest(&canonical)
    );
}
