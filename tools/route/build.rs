//! Deterministic source digest for helper compatibility discovery.

use std::env;
use std::fs;
use std::path::{Path, PathBuf};

use sha2::{Digest, Sha256};

fn frame(hasher: &mut Sha256, bytes: &[u8]) {
    hasher.update((bytes.len() as u64).to_be_bytes());
    hasher.update(bytes);
}

fn encoded_relative(path: &Path) -> Vec<u8> {
    let mut parts: Vec<&str> = Vec::new();
    for component in path.components() {
        let part = component
            .as_os_str()
            .to_str()
            .unwrap_or_else(|| panic!("non-UTF-8 source path component: {}", path.display()));
        if part == "/" || part == "." {
            panic!("unsupported source path component: {}", path.display());
        }
        parts.push(part);
    }
    parts.join("/").into_bytes()
}

fn collect(path: &Path, root: &Path, files: &mut Vec<(Vec<u8>, PathBuf)>) {
    let metadata = fs::symlink_metadata(path)
        .unwrap_or_else(|err| panic!("cannot inspect source path {}: {err}", path.display()));
    if metadata.file_type().is_symlink() {
        panic!(
            "symlinked source inputs are unsupported: {}",
            path.display()
        );
    }
    if metadata.is_dir() {
        println!("cargo:rerun-if-changed={}", path.display());
        let mut entries: Vec<PathBuf> = fs::read_dir(path)
            .unwrap_or_else(|err| panic!("cannot read source directory {}: {err}", path.display()))
            .map(|entry| {
                entry
                    .unwrap_or_else(|err| {
                        panic!(
                            "cannot enumerate source directory {}: {err}",
                            path.display()
                        )
                    })
                    .path()
            })
            .collect();
        entries.sort();
        for entry in entries {
            collect(&entry, root, files);
        }
    } else if metadata.is_file() {
        let relative = path.strip_prefix(root).expect("source path under src");
        files.push((encoded_relative(relative), path.to_path_buf()));
    }
}

fn main() {
    let manifest_dir = PathBuf::from(env::var("CARGO_MANIFEST_DIR").expect("manifest dir"));
    let mut hasher = Sha256::new();
    frame(&mut hasher, b"sum-route-source-v1");
    for fixed in ["Cargo.toml", "Cargo.lock", "build.rs"] {
        println!("cargo:rerun-if-changed={fixed}");
        let path = manifest_dir.join(fixed);
        let metadata = fs::symlink_metadata(&path)
            .unwrap_or_else(|err| panic!("cannot inspect source path {}: {err}", path.display()));
        if metadata.file_type().is_symlink() {
            panic!(
                "symlinked source inputs are unsupported: {}",
                path.display()
            );
        }
        if !metadata.is_file() {
            panic!(
                "required source input is not a regular file: {}",
                path.display()
            );
        }
        frame(&mut hasher, fixed.as_bytes());
        frame(
            &mut hasher,
            &fs::read(&path).unwrap_or_else(|err| panic!("cannot read {fixed}: {err}")),
        );
    }
    let src = manifest_dir.join("src");
    println!("cargo:rerun-if-changed=src");
    let src_metadata = fs::symlink_metadata(&src)
        .unwrap_or_else(|err| panic!("cannot inspect source directory {}: {err}", src.display()));
    if src_metadata.file_type().is_symlink() || !src_metadata.is_dir() {
        panic!("src must be a real directory: {}", src.display());
    }
    let mut files = Vec::new();
    collect(&src, &src, &mut files);
    files.sort();
    for (relative, path) in files {
        println!("cargo:rerun-if-changed={}", path.display());
        frame(&mut hasher, &relative);
        frame(
            &mut hasher,
            &fs::read(&path)
                .unwrap_or_else(|err| panic!("cannot read source file {}: {err}", path.display())),
        );
    }
    println!(
        "cargo:rustc-env=SUM_ROUTE_SOURCE_DIGEST=sha256:{:x}",
        hasher.finalize()
    );
}
