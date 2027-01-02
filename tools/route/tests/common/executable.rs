use std::fs;
use std::io::Write;
use std::os::unix::fs::PermissionsExt;
use std::path::Path;
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicUsize, Ordering};

static NEXT: AtomicUsize = AtomicUsize::new(0);

/// Writes an executable fixture that another thread's child process can never hold open for writing.
///
/// Linux refuses to exec a file while any process still has it open for writing (`ETXTBSY`, "Text file busy").
/// Tests in one binary run on parallel threads, and every fork inherits the forking process's open
/// descriptors until its exec closes them.
/// A file this process writes itself can therefore still be open for writing inside another thread's
/// half-started child when a test execs it, even after this process has closed its own descriptor.
/// Renaming a finished file does not help on its own, because the inherited descriptor refers to the same inode.
/// A short-lived `tee` child owns the only writable descriptor instead, so no descriptor for the file
/// ever exists in this multithreaded process.
///
/// The file is written beside `path` and renamed over it, so each write is a new inode.
/// Rewriting an executable that already ran in place is refused on Linux and gets the new process killed on macOS.
pub fn write_executable(path: &Path, contents: impl AsRef<[u8]>) {
    let name = path.file_name().unwrap().to_string_lossy();
    let partial = path.with_file_name(format!(
        ".{name}.partial-{}-{}",
        std::process::id(),
        NEXT.fetch_add(1, Ordering::SeqCst)
    ));
    let mut writer = Command::new("tee")
        .arg(&partial)
        .stdin(Stdio::piped())
        .stdout(Stdio::null())
        .spawn()
        .unwrap();
    writer
        .stdin
        .take()
        .unwrap()
        .write_all(contents.as_ref())
        .unwrap();
    let status = writer.wait().unwrap();
    assert!(
        status.success(),
        "tee could not write {}",
        partial.display()
    );
    fs::set_permissions(&partial, fs::Permissions::from_mode(0o755)).unwrap();
    fs::rename(&partial, path).unwrap();
}
