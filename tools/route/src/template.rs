//! Reads installed HC templates and derives the launch facts an approval binds to.
//!
//! An HC template is `<templates dir>/<name>.md`: a `---` frontmatter block of
//! `key: value` lines (`command`, `description`, `submit`, ...) followed by a body
//! that HC prepends to the launch task. `command` is a POSIX-quoted argv string.

use std::collections::{BTreeMap, BTreeSet};
use std::fs::{self, OpenOptions};
use std::io;
use std::io::Read;
use std::os::unix::fs::OpenOptionsExt;
use std::path::{Path, PathBuf};

use serde::{Deserialize, Serialize};

use crate::codex_config;
use crate::digest;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Template {
    pub name: String,
    pub frontmatter: BTreeMap<String, String>,
    pub body: String,
    /// Digest of the complete file, so any edit (including description or body) is observable.
    pub revision: String,
}

/// Whether the effective permission posture came from explicit launch arguments,
/// supported configuration inspection, or cannot currently be evidenced.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum PermissionPosture {
    Requested,
    Observed,
    #[default]
    Unknown,
}

/// Facts derived from a template without running it.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct LaunchFacts {
    pub template: String,
    pub template_revision: String,
    /// Digest of every launch-relevant frontmatter value (command, submit, readiness keys).
    pub launch_digest: String,
    /// The program HC will start after any `env` wrapper, as written in the template.
    pub executable_spec: String,
    /// Canonical absolute target the spec resolves to on this machine, when it does.
    pub executable: Option<String>,
    /// Operator launch path before symlink canonicalization, when it resolves.
    pub launch_executable: Option<String>,
    /// `absolute`, `path`, or `missing`.
    pub executable_source: String,
    /// Resolved `env` wrapper, when the command uses one.
    pub env_wrapper: Option<String>,
    /// Basename of the resolved program (for example `codex`).
    pub harness: String,
    /// Names, never values, of environment assignments made by an `env` wrapper.
    pub env_keys: Vec<String>,
    /// Effective assignments and explicit unsets from a validated `env` wrapper.
    /// Values remain process-local and are never serialized into decisions.
    #[serde(skip)]
    pub env_overrides: Vec<(String, Option<String>)>,
    /// Harness credential profile selected by the launch argv, when explicit.
    /// This is operational routing context and is not serialized into decisions.
    #[serde(skip)]
    pub credential_profile: Option<String>,
    /// Exact frozen argv after template parsing. It is operational inspection
    /// state and is never serialized into decisions.
    #[serde(skip)]
    pub command_argv: Vec<String>,
    /// Canonical permission and workspace-trust flags requested by the argv, or `inherited` when none are present.
    pub permission: String,
    /// Canonical effective permission settings after supported inherited-settings inspection.
    /// For fully explicit launches this is the same as `permission`.
    #[serde(default)]
    pub effective_permission: String,
    /// Evidence class for `effective_permission`: requested, observed, or unknown.
    #[serde(default)]
    pub permission_posture: PermissionPosture,
    /// Digest of the exact inherited permission configuration used, when one was used.
    /// The path and contents remain local to the launch context.
    #[serde(default)]
    pub permission_config_digest: Option<String>,
    /// Whether inspected config layers contribute exec-policy rules outside the modeled posture.
    #[serde(default)]
    pub exec_rules_present: bool,
    pub no_daemon: bool,
    pub submit: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum TemplateError {
    InvalidName(String),
    Missing(String),
    Unreadable(String, String),
    Malformed(String, String),
}

impl std::fmt::Display for TemplateError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::InvalidName(name) => write!(f, "invalid template name {name:?}"),
            Self::Missing(name) => write!(f, "template {name} is not installed"),
            Self::Unreadable(name, why) => write!(f, "template {name} is unreadable: {why}"),
            Self::Malformed(name, why) => write!(f, "template {name} is malformed: {why}"),
        }
    }
}

impl TemplateError {
    /// Stable reason code for structured results.
    pub fn code(&self) -> &'static str {
        match self {
            Self::InvalidName(_) => "template-name-invalid",
            Self::Missing(_) => "template-missing",
            Self::Unreadable(..) => "template-unreadable",
            Self::Malformed(..) => "template-malformed",
        }
    }
}

/// A template name HC can run: no path separators or traversal.
pub fn valid_name(name: &str) -> bool {
    !name.is_empty()
        && !name.starts_with('.')
        && name.len() <= 64
        && name != "."
        && name != ".."
        && name
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || matches!(c, '-' | '_' | '.'))
}

/// Default HC template directory per the installed `hc --skill` manual.
pub fn default_dir() -> Option<PathBuf> {
    if let Some(xdg) = std::env::var_os("XDG_CONFIG_HOME").filter(|v| !v.is_empty()) {
        return Some(PathBuf::from(xdg).join("herdr-core/templates"));
    }
    std::env::var_os("HOME").map(|home| PathBuf::from(home).join(".config/herdr-core/templates"))
}

/// Reads one installed template by name.
pub fn load(dir: &Path, name: &str) -> Result<Template, TemplateError> {
    if !valid_name(name) {
        return Err(TemplateError::InvalidName(name.to_string()));
    }
    let path = dir.join(format!("{name}.md"));
    let bytes = match OpenOptions::new()
        .read(true)
        .custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK | libc::O_NOCTTY)
        .open(&path)
        .and_then(|file| {
            if !file.metadata()?.is_file() {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidInput,
                    "not a regular file",
                ));
            }
            let mut bytes = Vec::new();
            file.take(1024 * 1024 + 1).read_to_end(&mut bytes)?;
            if bytes.len() > 1024 * 1024 {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidData,
                    "template too large",
                ));
            }
            Ok(bytes)
        }) {
        Ok(bytes) => bytes,
        Err(err) if err.kind() == io::ErrorKind::NotFound => {
            return Err(TemplateError::Missing(name.to_string()));
        }
        Err(err) => return Err(TemplateError::Unreadable(name.to_string(), err.to_string())),
    };
    parse(name, &bytes)
}

pub fn parse(name: &str, bytes: &[u8]) -> Result<Template, TemplateError> {
    let malformed = |why: &str| TemplateError::Malformed(name.to_string(), why.to_string());
    let raw = std::str::from_utf8(bytes).map_err(|_| malformed("not UTF-8"))?;
    // Match HC 0.1.23: line endings normalize before parsing, the last duplicate
    // key wins, a frontmatter `name` is ignored, and the effective body is trimmed.
    let text = raw.replace("\r\n", "\n");
    let rest = text
        .strip_prefix("---\n")
        .ok_or_else(|| malformed("missing frontmatter"))?;
    let end = rest
        .find("\n---")
        .ok_or_else(|| malformed("unterminated frontmatter"))?;
    let (front, remainder) = (&rest[..end], &rest[end + 4..]);
    let mut frontmatter = BTreeMap::new();
    for line in front.lines().filter(|line| !line.trim().is_empty()) {
        let (key, value) = line
            .split_once(':')
            .ok_or_else(|| malformed("frontmatter line without key"))?;
        let key = key.trim();
        if key.is_empty() {
            return Err(malformed("empty frontmatter key"));
        }
        let value = value.trim();
        if key == "paste_gap_ms" && value.parse::<u64>().is_err() {
            return Err(malformed("paste_gap_ms must be a number"));
        }
        frontmatter.insert(key.to_string(), value.to_string());
    }
    let body = remainder
        .strip_prefix('\n')
        .unwrap_or(remainder)
        .trim_end()
        .to_string();
    if frontmatter.get("command").is_none_or(|c| c.is_empty()) {
        return Err(malformed("missing command"));
    }
    Ok(Template {
        name: name.to_string(),
        frontmatter,
        body,
        revision: digest::bytes(bytes),
    })
}

/// Splits a POSIX-quoted command string into argv without any expansion.
pub fn split_command(command: &str) -> Result<Vec<String>, String> {
    let mut argv = Vec::new();
    let mut word = String::new();
    let mut in_word = false;
    let mut chars = command.chars();
    while let Some(c) = chars.next() {
        match c {
            '\'' => {
                in_word = true;
                loop {
                    match chars.next() {
                        Some('\'') => break,
                        Some(c) => word.push(c),
                        None => return Err("unterminated single quote".into()),
                    }
                }
            }
            '"' => {
                in_word = true;
                loop {
                    match chars.next() {
                        Some('"') => break,
                        Some('\\') => match chars.next() {
                            Some(c @ ('"' | '\\' | '$' | '`')) => word.push(c),
                            Some('\n') => {}
                            Some(c) => {
                                word.push('\\');
                                word.push(c);
                            }
                            None => return Err("unterminated double quote".into()),
                        },
                        Some(c @ ('$' | '`')) => {
                            return Err(format!("unsupported expansion {c:?} in command"));
                        }
                        Some(c) => word.push(c),
                        None => return Err("unterminated double quote".into()),
                    }
                }
            }
            '\\' => {
                in_word = true;
                match chars.next() {
                    Some('\n') => {}
                    Some(c) => word.push(c),
                    None => return Err("trailing backslash".into()),
                }
            }
            ' ' | '\t' => {
                if in_word {
                    argv.push(std::mem::take(&mut word));
                    in_word = false;
                }
            }
            '#' if !in_word => return Err("unsupported shell comment in command".into()),
            '$' | '`' | ';' | '|' | '&' | '<' | '>' | '(' | ')' | '*' | '?' | '[' | '~' | '{'
            | '}' => {
                return Err(format!("unsupported shell syntax {c:?} in command"));
            }
            c => {
                in_word = true;
                word.push(c);
            }
        }
    }
    if in_word {
        argv.push(word);
    }
    if argv.is_empty() {
        return Err("empty command".into());
    }
    Ok(argv)
}

/// Verifies HC 0.1.23's observable argv for a named-template launch.
///
/// HC may report either the parsed argv directly or its three-element
/// `sh -c` representation. The wrapped representation is valid only when the
/// command scalar is exactly the revision-verified template command and that
/// scalar parses with Sum's shell-free splitter; caller template identity must
/// also match the selected template.
pub fn verify_hc_named_launch_argv(
    selected_template: &str,
    command: &str,
    returned_template: Option<&str>,
    returned_argv: &[String],
) -> bool {
    if returned_template != Some(selected_template) {
        return false;
    }
    let Ok(expected) = split_command(command) else {
        return false;
    };
    if returned_argv == expected {
        return true;
    }
    returned_argv.len() == 3
        && returned_argv[0] == "sh"
        && returned_argv[1] == "-c"
        && returned_argv[2] == command
}

/// Verifies HC's observable argv for a fixed argv-only launch.
///
/// Unlike a named template, a fixed launch has no command scalar HC may wrap in
/// `sh -c`; every element and the count must match exactly.
pub fn verify_hc_fixed_launch_argv(expected_argv: &[String], returned_argv: &[String]) -> bool {
    returned_argv == expected_argv
}

/// Digest of the effective launch: the frontmatter fields HC acts on plus the
/// first-message body exactly as HC composes it.
pub fn launch_digest(template: &Template) -> Result<String, TemplateError> {
    let malformed = |why: String| TemplateError::Malformed(template.name.clone(), why);
    let command = template
        .frontmatter
        .get("command")
        .ok_or_else(|| malformed("missing command".into()))?;
    if command.is_empty() {
        return Err(malformed("empty command".into()));
    }
    if command.contains('\0') {
        return Err(malformed("argv element contains a NUL byte".into()));
    }
    let mut canonical = Vec::new();
    digest::append_length_prefixed(&mut canonical, b"sum-route-launch-v5");
    append_launch_field(&mut canonical, "command", Some(command.as_bytes()));
    for key in ["submit", "stop"] {
        append_launch_field(
            &mut canonical,
            key,
            template.frontmatter.get(key).map(|value| value.as_bytes()),
        );
    }
    let paste_gap_ms = template
        .frontmatter
        .get("paste_gap_ms")
        .map(|value| {
            value
                .parse::<u64>()
                .map_err(|_| malformed("paste_gap_ms must be a number".into()))
                .map(|parsed| parsed.to_string())
        })
        .transpose()?;
    append_launch_field(
        &mut canonical,
        "paste_gap_ms",
        paste_gap_ms.as_ref().map(|value| value.as_bytes()),
    );
    let ready = template
        .frontmatter
        .get("ready")
        .map(String::as_str)
        .unwrap_or("report");
    let ready = if ready == "quiet" { "quiet" } else { "report" };
    append_launch_field(&mut canonical, "ready", Some(ready.as_bytes()));
    append_launch_field(
        &mut canonical,
        "body",
        Some(template.body.trim().as_bytes()),
    );
    Ok(digest::bytes(&canonical))
}

fn append_launch_field(canonical: &mut Vec<u8>, key: &str, value: Option<&[u8]>) {
    digest::append_length_prefixed(canonical, key.as_bytes());
    let presence: &[u8] = if value.is_some() {
        b"present"
    } else {
        b"absent"
    };
    digest::append_length_prefixed(canonical, presence);
    if let Some(value) = value {
        digest::append_length_prefixed(canonical, value);
    }
}

/// Derives launch facts without using the caller's shell search path.
pub fn inspect(template: &Template) -> Result<LaunchFacts, TemplateError> {
    inspect_with_cwd(template, None)
}

/// Derives launch facts with the trusted working directory used at launch.
pub fn inspect_with_cwd(
    template: &Template,
    launch_cwd: Option<&Path>,
) -> Result<LaunchFacts, TemplateError> {
    inspect_with_cwd_and_enforcement(template, launch_cwd, false)
}

/// Derives launch facts, additionally inspecting Codex rule/requirements layers
/// when a caller requires an enforcement boundary.
pub fn inspect_with_cwd_and_enforcement(
    template: &Template,
    launch_cwd: Option<&Path>,
    inspect_enforcement: bool,
) -> Result<LaunchFacts, TemplateError> {
    let malformed = |why: String| TemplateError::Malformed(template.name.clone(), why);
    let command = template
        .frontmatter
        .get("command")
        .ok_or_else(|| malformed("missing command".into()))?;
    let argv = split_command(command).map_err(malformed)?;
    inspect_argv_with_cwd_and_enforcement(
        &template.name,
        &template.revision,
        &launch_digest(template)?,
        &argv,
        template.frontmatter.get("submit").cloned(),
        launch_cwd,
        inspect_enforcement,
    )
}

/// Derives launch facts for an already-split argv, used by template commands and fixed argv pins.
pub fn inspect_argv(
    template: &str,
    revision: &str,
    launch_digest: &str,
    argv: &[String],
    submit: Option<String>,
) -> Result<LaunchFacts, TemplateError> {
    inspect_argv_with_cwd(template, revision, launch_digest, argv, submit, None)
}

/// Derives launch facts for an already-split argv in its trusted launch directory.
pub fn inspect_argv_with_cwd(
    template: &str,
    revision: &str,
    launch_digest: &str,
    argv: &[String],
    submit: Option<String>,
    launch_cwd: Option<&Path>,
) -> Result<LaunchFacts, TemplateError> {
    inspect_argv_with_cwd_and_enforcement(
        template,
        revision,
        launch_digest,
        argv,
        submit,
        launch_cwd,
        false,
    )
}

/// Derives launch facts for an already-split argv, optionally requiring Codex
/// enforcement-rule evidence even when permission flags are otherwise explicit.
pub fn inspect_argv_with_cwd_and_enforcement(
    template: &str,
    revision: &str,
    launch_digest: &str,
    argv: &[String],
    submit: Option<String>,
    launch_cwd: Option<&Path>,
    inspect_enforcement: bool,
) -> Result<LaunchFacts, TemplateError> {
    let malformed = |why: String| TemplateError::Malformed(template.to_string(), why);
    if argv.is_empty() {
        return Err(malformed("empty command".into()));
    }
    if argv.iter().any(|arg| arg.contains('\0')) {
        return Err(malformed("argv element contains a NUL byte".into()));
    }
    let analyzed = analyze_argv(argv).map_err(malformed)?;
    let spec = argv[analyzed.program_index].clone();
    let (launch_executable, source) =
        resolve(&spec, analyzed.search_path.as_deref()).map_err(malformed)?;
    let canonical = launch_executable
        .as_ref()
        .map(|path| {
            fs::canonicalize(path).map_err(|_| "executable canonicalization failed".to_string())
        })
        .transpose()
        .map_err(malformed)?;
    let launch_name = Path::new(&spec)
        .file_name()
        .map(|n| n.to_string_lossy().into_owned())
        .unwrap_or_default();
    let harness = identify_harness(&launch_name, canonical.as_deref()).map_err(malformed)?;
    let args = &argv[analyzed.program_index + 1..];
    let parsed = interactive_args_with_cwd(&harness, args, launch_cwd).map_err(malformed)?;
    let env_overrides = argv_env_overrides(argv, analyzed.program_index);
    let permission_evidence = inspect_permission_evidence(
        &harness,
        &parsed,
        &env_overrides,
        launch_cwd,
        inspect_enforcement,
    );
    Ok(LaunchFacts {
        template: template.to_string(),
        template_revision: revision.to_string(),
        launch_digest: launch_digest.to_string(),
        executable_spec: spec,
        executable: canonical.map(|p| p.to_string_lossy().into_owned()),
        launch_executable: launch_executable.map(|p| p.to_string_lossy().into_owned()),
        executable_source: source.to_string(),
        env_wrapper: analyzed.wrapper.map(|p| p.to_string_lossy().into_owned()),
        permission: parsed.permission,
        effective_permission: permission_evidence.effective,
        permission_posture: permission_evidence.posture,
        permission_config_digest: permission_evidence.config_digest,
        exec_rules_present: permission_evidence.exec_rules_present,
        no_daemon: parsed.no_daemon,
        credential_profile: parsed.credential_profile,
        harness,
        env_keys: analyzed.env_keys,
        env_overrides,
        command_argv: argv.to_vec(),
        submit,
    })
}

struct ArgvAnalysis {
    program_index: usize,
    env_keys: Vec<String>,
    search_path: Option<String>,
    wrapper: Option<PathBuf>,
}

fn hc_identity_key(key: &str) -> bool {
    matches!(key, "HC_TERMINAL_ID" | "HC_TERMINAL_SOCKET" | "HC_SCOPE")
}

fn valid_env_name(key: &str) -> bool {
    !key.is_empty() && !key.contains('=') && !key.contains('\0')
}

fn analyze_argv(argv: &[String]) -> Result<ArgvAnalysis, String> {
    let is_env = Path::new(&argv[0]).file_name().is_some_and(|n| n == "env");
    if !is_env {
        return Ok(ArgvAnalysis {
            program_index: 0,
            env_keys: Vec::new(),
            search_path: None,
            wrapper: None,
        });
    }
    let (wrapper, _) = resolve(&argv[0], None)?;
    let Some(wrapper) = wrapper else {
        return Err("env wrapper is not executable".into());
    };
    let wrapper = fs::canonicalize(wrapper).map_err(|_| "env wrapper canonicalization failed")?;
    if wrapper.file_name().is_none_or(|name| name != "env") {
        return Err("env wrapper target is not env".into());
    }
    let mut keys = Vec::new();
    let mut search_path = None;
    let mut assignments = false;
    let mut i = 1;
    while i < argv.len() {
        let arg = &argv[i];
        if !assignments {
            if arg == "-i" || arg == "-" {
                return Err("env wrapper strips required HC identity".into());
            }
            if arg == "-u" {
                let Some(key) = argv.get(i + 1) else {
                    return Err("env unset option lacks a variable name".into());
                };
                if !valid_env_name(key) {
                    return Err("env unset variable name is invalid".into());
                }
                if hc_identity_key(key) {
                    return Err("env wrapper strips required HC identity".into());
                }
                if key == "PATH" {
                    search_path = None;
                }
                i += 2;
                continue;
            }
            if arg.starts_with('-') {
                // Fixed diagnostic: env option values may be private and must never be echoed.
                return Err("unsupported env wrapper option".into());
            }
        }
        if let Some((key, value)) = arg.split_once('=') {
            if key.is_empty() {
                return Err("env assignment lacks a variable name".into());
            }
            if !valid_env_name(key) {
                return Err("env assignment variable name is invalid".into());
            }
            if hc_identity_key(key) {
                return Err("env wrapper strips required HC identity".into());
            }
            assignments = true;
            if key == "PATH" {
                search_path = Some(value.to_string());
            }
            keys.push(key.to_string());
            i += 1;
        } else {
            if assignments && arg.starts_with('-') {
                return Err("unsupported env wrapper option".into());
            }
            keys.sort();
            keys.dedup();
            return Ok(ArgvAnalysis {
                program_index: i,
                env_keys: keys,
                search_path,
                wrapper: Some(wrapper),
            });
        }
    }
    Err("env wrapper starts no program".into())
}

/// Returns the validated `env` wrapper credential environment as effective
/// assignments (`Some`) and explicit unsets (`None`) in argument order.
pub fn env_overrides(template: &Template) -> Result<Vec<(String, Option<String>)>, TemplateError> {
    let malformed = |why: String| TemplateError::Malformed(template.name.clone(), why);
    let command = template
        .frontmatter
        .get("command")
        .ok_or_else(|| malformed("missing command".into()))?;
    let argv = split_command(command).map_err(malformed)?;
    let analyzed = analyze_argv(&argv).map_err(malformed)?;
    if analyzed.wrapper.is_none() {
        return Ok(Vec::new());
    }
    Ok(argv_env_overrides(&argv, analyzed.program_index))
}

fn argv_env_overrides(argv: &[String], program_index: usize) -> Vec<(String, Option<String>)> {
    let mut effective: BTreeMap<String, Option<String>> = BTreeMap::new();
    let mut i = 1;
    while i < program_index {
        let arg = &argv[i];
        if arg == "-u" {
            if let Some(key) = argv.get(i + 1) {
                effective.insert(key.clone(), None);
            }
            i += 2;
            continue;
        }
        if let Some((key, value)) = arg.split_once('=') {
            effective.insert(key.to_string(), Some(value.to_string()));
        }
        i += 1;
    }
    effective.into_iter().collect()
}

fn resolve(spec: &str, path_var: Option<&str>) -> Result<(Option<PathBuf>, &'static str), String> {
    if spec.contains('/') {
        let path = Path::new(spec);
        if !path.is_absolute() {
            return Err("relative executable".into());
        }
        let found = is_executable(path).then(|| path.to_path_buf());
        return Ok((
            found.clone(),
            if found.is_some() {
                "absolute"
            } else {
                "missing"
            },
        ));
    }
    let Some(path_var) = path_var else {
        return Err("bare executable requires an explicit env PATH".into());
    };
    let dirs: Vec<&str> = path_var.split(':').collect();
    if dirs
        .iter()
        .any(|dir| dir.is_empty() || !Path::new(dir).is_absolute())
    {
        return Err("ambiguous executable search path".into());
    }
    for dir in dirs {
        let candidate = Path::new(dir).join(spec);
        if is_executable(&candidate) {
            return Ok((Some(candidate), "path"));
        }
    }
    Ok((None, "missing"))
}

fn is_executable(path: &Path) -> bool {
    use std::os::unix::ffi::OsStrExt;
    if !fs::metadata(path).is_ok_and(|m| m.is_file()) {
        return false;
    }
    let mut bytes = path.as_os_str().as_bytes().to_vec();
    bytes.push(0);
    unsafe { libc::access(bytes.as_ptr() as *const libc::c_char, libc::X_OK) == 0 }
}

fn harness_identity(name: &str) -> Option<&'static str> {
    let lower = name.to_ascii_lowercase();
    let lower = lower.strip_suffix(".exe").unwrap_or(&lower);
    for harness in ["claude", "codex", "devin", "grok"] {
        if lower == harness {
            return Some(harness);
        }
        let Some(rest) = lower
            .strip_prefix(harness)
            .and_then(|suffix| suffix.strip_prefix('-'))
        else {
            continue;
        };
        let packaged = match harness {
            "claude" | "devin" => semver_file_name(rest),
            "codex" => {
                semver_file_name(rest)
                    || matches!(
                        rest,
                        "aarch64-apple-darwin"
                            | "x86_64-apple-darwin"
                            | "aarch64-unknown-linux-gnu"
                            | "x86_64-unknown-linux-gnu"
                            | "aarch64-unknown-linux-musl"
                            | "x86_64-unknown-linux-musl"
                    )
            }
            "grok" => platform_package_file_name(rest),
            _ => false,
        };
        if packaged {
            return Some(harness);
        }
    }
    None
}

fn semver_file_name(name: &str) -> bool {
    let parts: Vec<&str> = name.split('.').collect();
    parts.len() == 3
        && parts
            .iter()
            .all(|part| !part.is_empty() && part.bytes().all(|b| b.is_ascii_digit()))
}

fn platform_package_file_name(name: &str) -> bool {
    let parts: Vec<&str> = name.split('-').collect();
    let (os, arch) = match parts.as_slice() {
        [version, os, arch] if semver_file_name(version) => (*os, *arch),
        [os, arch] => (*os, *arch),
        _ => return false,
    };
    matches!(os, "macos" | "darwin" | "linux" | "windows" | "win32")
        && matches!(arch, "aarch64" | "arm64" | "x86_64" | "x64" | "amd64")
}

fn canonical_harness_identity(path: &Path) -> Option<&'static str> {
    let name = path.file_name()?.to_string_lossy();
    if let Some(harness) = harness_identity(&name) {
        return Some(harness);
    }
    let parent = path.parent()?;
    let grandparent = parent.parent()?;
    if semver_file_name(&name)
        && parent.file_name().is_some_and(|n| n == "versions")
        && grandparent.file_name().is_some_and(|n| n == "claude")
    {
        return Some("claude");
    }
    let lower = name.to_ascii_lowercase();
    if (lower == "agent-host"
        || lower
            .strip_prefix("agent-host-")
            .is_some_and(platform_package_file_name))
        && parent.file_name().is_some_and(|n| n == "downloads")
        && grandparent.file_name().is_some_and(|n| n == ".grok")
    {
        return Some("grok");
    }
    None
}

/// Identifies the supported interactive harness from both the operator's
/// launch spelling and the canonical target. A missing target cannot be
/// identified yet, but an existing target must independently support the same
/// harness; a supported-looking symlink to an unrelated executable is refused.
fn identify_harness(launch_name: &str, canonical_path: Option<&Path>) -> Result<String, String> {
    let launch = harness_identity(launch_name);
    let canonical = canonical_path.and_then(canonical_harness_identity);
    match (launch, canonical) {
        (Some(a), Some(b)) if a != b => Err("ambiguous harness identity".into()),
        (Some(harness), Some(_)) => Ok(harness.to_string()),
        (None, Some(harness)) => Ok(harness.to_string()),
        (Some(harness), None) if canonical_path.is_none() => Ok(harness.to_string()),
        _ => Err("unsupported interactive harness".into()),
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum OptionWidth {
    Switch,
    Valued,
    OptionalValued,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum OptionEffect {
    Benign,
    PermissionValue(&'static str),
    WorkspaceTrustOptionalValue(&'static str),
    WorkspaceTrustSwitch,
    PermissionSwitch,
    OpaquePermission(&'static str),
    CodexConfig,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
struct OptionRule {
    width: OptionWidth,
    effect: OptionEffect,
}

const fn valued(effect: OptionEffect) -> OptionRule {
    OptionRule {
        width: OptionWidth::Valued,
        effect,
    }
}

const fn switch(effect: OptionEffect) -> OptionRule {
    OptionRule {
        width: OptionWidth::Switch,
        effect,
    }
}

const fn optional_valued(effect: OptionEffect) -> OptionRule {
    OptionRule {
        width: OptionWidth::OptionalValued,
        effect,
    }
}

/// The conservative interactive-option grammar sum-route understands. Options
/// outside this list are refused rather than guessed, because a mistaken arity
/// can hide a later permission flag inside a value.
fn option_rule(harness: &str, name: &str) -> Option<OptionRule> {
    use OptionEffect::{
        Benign as B, CodexConfig as C, OpaquePermission as OP, PermissionSwitch as PS,
        PermissionValue as PV,
    };
    match (harness, name) {
        (_, "--model") => Some(valued(B)),
        ("codex" | "grok", "-m") => Some(valued(B)),
        ("claude" | "grok" | "devin", "--permission-mode") => Some(valued(PV("permission-mode"))),
        ("claude" | "grok", "--effort") => Some(valued(B)),
        ("grok", "--reasoning-effort") => Some(valued(B)),
        ("codex", "--profile") | ("codex", "-p") => Some(valued(OP("profile"))),
        ("codex", "--config") | ("codex", "-c") => Some(valued(C)),
        ("codex", "--sandbox") | ("codex", "-s") => Some(valued(PV("sandbox"))),
        ("codex", "--ask-for-approval") | ("codex", "-a") => Some(valued(PV("ask-for-approval"))),
        ("codex", "--no-daemon") | ("codex", "--search") => Some(switch(B)),
        ("codex", "--approve-for-me")
        | ("codex", "--dangerously-bypass-approvals-and-sandbox")
        | ("codex", "--dangerously-bypass-hook-trust")
        | ("codex", "--yolo") => Some(switch(PS)),
        ("claude", "--dangerously-skip-permissions")
        | ("claude", "--allow-dangerously-skip-permissions") => Some(switch(PS)),
        ("grok", "--always-approve") => Some(switch(PS)),
        ("grok", "--trust") => Some(switch(OptionEffect::WorkspaceTrustSwitch)),
        ("devin", "--sandbox") => Some(switch(PS)),
        ("devin", "--respect-workspace-trust") => Some(optional_valued(
            OptionEffect::WorkspaceTrustOptionalValue("respect-workspace-trust"),
        )),
        _ => None,
    }
}

fn noninteractive_option(harness: &str, name: &str) -> bool {
    matches!(name, "-h" | "--help" | "-V" | "--version" | "--print")
        || (harness != "codex" && name == "-p")
        || (harness == "grok" && matches!(name, "--single" | "--prompt-file" | "--prompt-json"))
}

fn canonical_mode(harness: &str, kind: &str, raw: &str) -> Option<String> {
    let value = raw;
    if value.is_empty() {
        return None;
    }
    let recognized = match (harness, kind) {
        ("claude", "permission-mode") => matches!(
            value,
            "acceptEdits" | "auto" | "bypassPermissions" | "manual" | "dontAsk" | "plan"
        ),
        ("grok", "permission-mode") => matches!(
            value,
            "default" | "acceptEdits" | "auto" | "dontAsk" | "bypassPermissions" | "plan"
        ),
        ("devin", "permission-mode") => matches!(
            value,
            "normal" | "accept-edits" | "smart" | "dangerous" | "autonomous"
        ),
        ("devin", "respect-workspace-trust") => matches!(value, "true" | "false"),
        ("codex", "sandbox") => matches!(
            value,
            "read-only" | "workspace-write" | "danger-full-access"
        ),
        ("codex", "ask-for-approval") => {
            matches!(value, "untrusted" | "on-failure" | "on-request" | "never")
        }
        _ => false,
    };
    recognized.then(|| format!("{kind}={value}"))
}

fn trim_ascii(value: &str) -> &str {
    value.trim_matches(|c: char| c.is_ascii_whitespace())
}

fn toml_string_literal(raw: &str) -> Option<String> {
    if let Some(inner) = raw
        .strip_prefix('\'')
        .and_then(|value| value.strip_suffix('\''))
    {
        if inner.contains('\'') || inner.bytes().any(|b| b < 0x20 || b == 0x7f) {
            return None;
        }
        return Some(inner.to_string());
    }
    let inner = raw.strip_prefix('"')?.strip_suffix('"')?;
    let mut value = String::new();
    let mut chars = inner.chars();
    while let Some(c) = chars.next() {
        match c {
            '"' => return None,
            '\\' => match chars.next()? {
                'b' => value.push('\u{0008}'),
                't' => value.push('\t'),
                'n' => value.push('\n'),
                'f' => value.push('\u{000c}'),
                'r' => value.push('\r'),
                '"' => value.push('"'),
                '\\' => value.push('\\'),
                escaped @ ('u' | 'U') => {
                    let width = if escaped == 'u' { 4 } else { 8 };
                    let mut digits = String::new();
                    for _ in 0..width {
                        let digit = chars.next()?;
                        if !digit.is_ascii_hexdigit() {
                            return None;
                        }
                        digits.push(digit);
                    }
                    let scalar = u32::from_str_radix(&digits, 16).ok()?;
                    value.push(char::from_u32(scalar)?);
                }
                _ => return None,
            },
            c if c == '\r' || c == '\n' || (c.is_control() && c != '\t') => return None,
            c => value.push(c),
        }
    }
    Some(value)
}

fn toml_enum<'a>(raw: &str, values: &'a [&'a str]) -> Option<&'a str> {
    let value = toml_string_literal(raw)?;
    values.iter().copied().find(|allowed| *allowed == value)
}

fn nonempty_toml_string(raw: &str) -> Option<String> {
    toml_string_literal(raw).filter(|value| !value.is_empty())
}

fn toml_bool(raw: &str) -> Option<bool> {
    match raw {
        "true" => Some(true),
        "false" => Some(false),
        _ => None,
    }
}

fn toml_string_array(raw: &str) -> Option<Vec<String>> {
    let inner = trim_ascii(raw.strip_prefix('[')?.strip_suffix(']')?);
    if inner.is_empty() {
        return Some(Vec::new());
    }
    let mut values = Vec::new();
    let mut start = 0;
    let mut quoted = None;
    let mut escaped = false;
    for (index, c) in inner.char_indices() {
        match (quoted, escaped, c) {
            (Some('"'), false, '\\') => escaped = true,
            (Some('"'), true, _) => escaped = false,
            (Some(q), false, c) if c == q => quoted = None,
            (Some(_), _, _) => {}
            (None, _, '\'' | '"') => quoted = Some(c),
            (None, _, ',') => {
                values.push(toml_string_literal(trim_ascii(&inner[start..index]))?);
                start = index + 1;
            }
            (None, _, '[' | ']') => return None,
            (None, _, _) => {}
        }
    }
    if quoted.is_some() {
        return None;
    }
    values.push(toml_string_literal(trim_ascii(&inner[start..]))?);
    if values.iter().any(String::is_empty) {
        return None;
    }
    Some(values)
}

fn digest_strings(values: &[String]) -> String {
    let mut canonical = Vec::new();
    digest::append_length_prefixed(&mut canonical, b"sum-route-string-list-v1");
    for value in values {
        digest::append_length_prefixed(&mut canonical, value.as_bytes());
    }
    digest::bytes(&canonical)
}

struct CodexConfigOverride {
    key: String,
    permission: Option<String>,
    value: Option<String>,
    writable_roots: Option<Vec<String>>,
}

fn codex_config_override(value: &str) -> Result<CodexConfigOverride, String> {
    let invalid = || "unsupported codex config override".to_string();
    let Some((key, raw)) = value.split_once('=') else {
        return Err(invalid());
    };
    let key = trim_ascii(key);
    let raw = trim_ascii(raw);
    if key.is_empty() || raw.is_empty() {
        return Err(invalid());
    }
    let (permission, value, writable_roots) = match key {
        "approval_policy" => {
            let value = toml_enum(raw, &["untrusted", "on-failure", "on-request", "never"])
                .ok_or("unsupported permission mode")?;
            (
                Some(format!("config:approval_policy={value}")),
                Some(value.to_string()),
                None,
            )
        }
        "sandbox_mode" => {
            let value = toml_enum(raw, &["read-only", "workspace-write", "danger-full-access"])
                .ok_or("unsupported permission mode")?;
            (
                Some(format!("config:sandbox_mode={value}")),
                Some(value.to_string()),
                None,
            )
        }
        "model_reasoning_effort" => {
            if toml_enum(raw, &["low", "medium", "high", "xhigh", "max", "ultra"]).is_none() {
                return Err(invalid());
            }
            (None, None, None)
        }
        "model" => {
            let Some(value) = nonempty_toml_string(raw) else {
                return Err(invalid());
            };
            (None, Some(value), None)
        }
        "model_provider" => {
            if nonempty_toml_string(raw).is_none() {
                return Err(invalid());
            }
            (None, None, None)
        }
        "web_search" => {
            let Some(value) = toml_enum(raw, &["disabled", "cached", "indexed", "live"]) else {
                return Err(invalid());
            };
            (
                Some(format!("config:web_search={value}")),
                Some(value.to_string()),
                None,
            )
        }
        "approvals_reviewer" => {
            let Some(value) = toml_enum(raw, &["user", "auto_review", "guardian_subagent"]) else {
                return Err(invalid());
            };
            (
                Some(format!("config:approvals_reviewer={value}")),
                Some(value.to_string()),
                None,
            )
        }
        "sandbox_workspace_write.network_access" => {
            let Some(value) = toml_bool(raw) else {
                return Err(invalid());
            };
            (
                Some(format!(
                    "config:sandbox_workspace_write.network_access={value}"
                )),
                None,
                None,
            )
        }
        "sandbox_workspace_write.exclude_tmpdir_env_var"
        | "sandbox_workspace_write.exclude_slash_tmp" => {
            let Some(value) = toml_bool(raw) else {
                return Err(invalid());
            };
            (
                Some(format!("config:{key}={value}")),
                Some(value.to_string()),
                None,
            )
        }
        "sandbox_workspace_write.writable_roots" => {
            let Some(values) = toml_string_array(raw) else {
                return Err(invalid());
            };
            (None, None, Some(values))
        }
        _ => return Err(invalid()),
    };
    Ok(CodexConfigOverride {
        key: key.to_string(),
        permission,
        value,
        writable_roots,
    })
}

fn option_identity(name: &str) -> String {
    match name {
        "--model" | "-m" => "model",
        "--effort" | "--reasoning-effort" => "effort",
        "--sandbox" | "-s" => "sandbox",
        "--ask-for-approval" | "-a" => "ask-for-approval",
        "--profile" | "-p" => "profile",
        "--yolo" | "--dangerously-bypass-approvals-and-sandbox" => {
            "dangerously-bypass-approvals-and-sandbox"
        }
        other => other,
    }
    .to_string()
}

struct InteractiveArgs {
    permission: String,
    permission_evidence_present: bool,
    no_daemon: bool,
    credential_profile: Option<String>,
    workspace_roots_unresolved: bool,
}

struct PermissionEvidence {
    effective: String,
    posture: PermissionPosture,
    config_digest: Option<String>,
    exec_rules_present: bool,
}

fn inspect_permission_evidence(
    harness: &str,
    parsed: &InteractiveArgs,
    env_overrides: &[(String, Option<String>)],
    launch_cwd: Option<&Path>,
    inspect_enforcement: bool,
) -> PermissionEvidence {
    if parsed.workspace_roots_unresolved {
        return PermissionEvidence {
            effective: parsed.permission.clone(),
            posture: PermissionPosture::Unknown,
            config_digest: None,
            exec_rules_present: false,
        };
    }
    if harness != "codex" {
        return PermissionEvidence {
            effective: parsed.permission.clone(),
            posture: if parsed.permission == "inherited" || !parsed.permission_evidence_present {
                PermissionPosture::Unknown
            } else {
                PermissionPosture::Requested
            },
            config_digest: None,
            exec_rules_present: false,
        };
    }

    let explicit: BTreeSet<String> = if parsed.permission == "inherited" {
        BTreeSet::new()
    } else {
        parsed.permission.split(',').map(str::to_string).collect()
    };
    let needs_inherited = codex_needs_inherited(&explicit) || parsed.credential_profile.is_some();
    if !needs_inherited {
        if inspect_enforcement {
            return match codex_config::inspect(
                env_overrides,
                parsed.credential_profile.as_deref(),
                launch_cwd,
            ) {
                Ok(evidence) => {
                    let mut effective = explicit.clone();
                    for key in &evidence.managed_keys {
                        if let Some(value) = evidence.settings.get(key) {
                            codex_remove_part(&mut effective, key);
                            effective.insert(format!("config:{key}={value}"));
                        }
                    }
                    let managed_overrode = effective != explicit;
                    let effective = if effective.is_empty() {
                        "inherited".into()
                    } else {
                        effective.into_iter().collect::<Vec<_>>().join(",")
                    };
                    PermissionEvidence {
                        posture: if explicit.is_empty() {
                            PermissionPosture::Unknown
                        } else if managed_overrode {
                            PermissionPosture::Observed
                        } else {
                            PermissionPosture::Requested
                        },
                        effective,
                        config_digest: Some(evidence.digest),
                        exec_rules_present: evidence.exec_rules_present,
                    }
                }
                Err(_) => PermissionEvidence {
                    effective: parsed.permission.clone(),
                    posture: PermissionPosture::Unknown,
                    config_digest: None,
                    exec_rules_present: false,
                },
            };
        }
        return PermissionEvidence {
            effective: parsed.permission.clone(),
            posture: if explicit.is_empty() {
                PermissionPosture::Unknown
            } else {
                PermissionPosture::Requested
            },
            config_digest: None,
            exec_rules_present: false,
        };
    }

    let Ok(evidence) = codex_config::inspect(
        env_overrides,
        parsed.credential_profile.as_deref(),
        launch_cwd,
    ) else {
        return PermissionEvidence {
            effective: parsed.permission.clone(),
            posture: PermissionPosture::Unknown,
            config_digest: None,
            exec_rules_present: false,
        };
    };
    let exec_rules_present = evidence.exec_rules_present;
    let digest = evidence.digest;
    let mut effective = explicit.clone();
    for (key, value) in evidence.settings {
        if evidence.managed_keys.contains(&key) {
            codex_remove_part(&mut effective, &key);
            effective.insert(format!("config:{key}={value}"));
        } else if !codex_part_present(&effective, &key) {
            effective.insert(format!("config:{key}={value}"));
        }
    }
    let effective = if effective.is_empty() {
        "inherited".into()
    } else {
        effective.into_iter().collect::<Vec<_>>().join(",")
    };
    let complete = codex_effective_complete(&effective);
    PermissionEvidence {
        posture: if complete && effective != "inherited" {
            PermissionPosture::Observed
        } else {
            PermissionPosture::Unknown
        },
        effective,
        config_digest: Some(digest),
        exec_rules_present,
    }
}

fn codex_remove_part(parts: &mut BTreeSet<String>, key: &str) {
    let prefixes: Vec<String> = match key {
        "sandbox_mode" => vec!["sandbox=".into(), "config:sandbox_mode=".into()],
        "approval_policy" => vec!["ask-for-approval=".into(), "config:approval_policy=".into()],
        "web_search" => vec!["config:web_search=".into()],
        other => vec![format!("config:{other}=")],
    };
    parts.retain(|part| {
        if key == "web_search" && part == "search" {
            return false;
        }
        !prefixes.iter().any(|prefix| part.starts_with(prefix))
    });
}

fn codex_part_present(parts: &BTreeSet<String>, key: &str) -> bool {
    match key {
        "sandbox_mode" => parts
            .iter()
            .any(|part| part.starts_with("sandbox=") || part.starts_with("config:sandbox_mode=")),
        "approval_policy" => parts.iter().any(|part| {
            part.starts_with("ask-for-approval=") || part.starts_with("config:approval_policy=")
        }),
        "web_search" => parts
            .iter()
            .any(|part| part == "search" || part.starts_with("config:web_search=")),
        "approvals_reviewer" => parts
            .iter()
            .any(|part| part.starts_with("config:approvals_reviewer=")),
        other => parts
            .iter()
            .any(|part| part.starts_with(&format!("config:{other}="))),
    }
}

fn codex_part_value<'a>(parts: &'a BTreeSet<String>, key: &str) -> Option<&'a str> {
    parts.iter().find_map(|part| match key {
        "sandbox_mode" => part
            .strip_prefix("sandbox=")
            .or_else(|| part.strip_prefix("config:sandbox_mode=")),
        "approval_policy" => part
            .strip_prefix("ask-for-approval=")
            .or_else(|| part.strip_prefix("config:approval_policy=")),
        "web_search" => part
            .strip_prefix("config:web_search=")
            .or(if part == "search" { Some("live") } else { None }),
        _ => part.strip_prefix(&format!("config:{key}=")),
    })
}

fn codex_workspace_keys_present(parts: &BTreeSet<String>) -> bool {
    [
        "sandbox_workspace_write.network_access",
        "sandbox_workspace_write.writable_roots",
        "sandbox_workspace_write.exclude_tmpdir_env_var",
        "sandbox_workspace_write.exclude_slash_tmp",
    ]
    .iter()
    .all(|key| codex_part_present(parts, key))
}

fn codex_needs_inherited(parts: &BTreeSet<String>) -> bool {
    if parts.is_empty() {
        return true;
    }
    if parts.contains("dangerously-bypass-approvals-and-sandbox") {
        return !codex_part_present(parts, "web_search");
    }
    if parts.contains("approve-for-me") {
        return !(codex_part_present(parts, "web_search") && codex_workspace_keys_present(parts));
    }
    let sandbox_workspace_write =
        codex_part_value(parts, "sandbox_mode") == Some("workspace-write");
    !(codex_part_present(parts, "sandbox_mode")
        && codex_part_present(parts, "approval_policy")
        && codex_part_present(parts, "approvals_reviewer")
        && codex_part_present(parts, "web_search")
        && (!sandbox_workspace_write || codex_workspace_keys_present(parts)))
}

fn codex_effective_complete(effective: &str) -> bool {
    let parts: BTreeSet<String> = effective.split(',').map(str::to_string).collect();
    if parts.is_empty() {
        return false;
    }
    if parts.contains("dangerously-bypass-approvals-and-sandbox") {
        return codex_part_present(&parts, "web_search");
    }
    if parts.contains("approve-for-me") {
        return codex_part_present(&parts, "web_search") && codex_workspace_keys_present(&parts);
    }
    let base = codex_part_present(&parts, "sandbox_mode")
        && codex_part_present(&parts, "approval_policy")
        && codex_part_present(&parts, "approvals_reviewer")
        && codex_part_present(&parts, "web_search");
    let sandbox_workspace_write =
        codex_part_value(&parts, "sandbox_mode") == Some("workspace-write");
    base && (!sandbox_workspace_write || codex_workspace_keys_present(&parts))
}

/// Validates that an argv is a supported interactive harness invocation and
/// extracts canonical permission-affecting options. Positional prompts and
/// subcommands are refused because HC supplies the assignment after launch;
/// every token after `--` is likewise literal and refused rather than ignored.
fn interactive_args_with_cwd(
    harness: &str,
    args: &[String],
    launch_cwd: Option<&Path>,
) -> Result<InteractiveArgs, String> {
    let mut found = Vec::new();
    let mut seen_options = std::collections::BTreeSet::new();
    let mut seen_config_keys = std::collections::BTreeSet::new();
    let mut no_daemon = false;
    let mut codex_approve_for_me = false;
    let mut codex_bypass_approvals_and_sandbox = false;
    let mut codex_direct_sandbox = None;
    let mut codex_config_sandbox = None;
    let mut codex_direct_approval = None;
    let mut codex_config_approval = None;
    let mut codex_direct_model = None;
    let mut codex_config_model = None;
    let mut codex_search = false;
    let mut codex_config_web_search = None;
    let mut credential_profile = None;
    let mut codex_config_writable_roots = None;
    let mut claude_skip_permissions = false;
    let mut claude_permission_mode = None;
    let mut grok_always_approve = false;
    let mut grok_permission_mode = None;
    let mut devin_sandbox = false;
    let mut devin_permission_mode = None;
    let mut permission_evidence_present = false;
    let mut i = 0;
    while i < args.len() {
        let arg = args[i].as_str();
        if arg == "--" {
            return Err(if i + 1 == args.len() {
                "end-of-options marker is not an interactive launch form".into()
            } else {
                "literal arguments after end-of-options are not interactive".into()
            });
        }
        if !arg.starts_with('-') {
            return Err("positional arguments are not interactive".into());
        }
        let (name, inline) = if let Some(long) = arg.strip_prefix("--") {
            long.split_once('=')
                .map(|(name, value)| (format!("--{name}"), Some(value.to_string())))
                .unwrap_or((arg.to_string(), None))
        } else {
            (arg.to_string(), None)
        };
        let name = name.as_str();
        if noninteractive_option(harness, name) {
            return Err("non-interactive launch form".into());
        }
        let Some(rule) = option_rule(harness, name) else {
            return Err("unrecognized harness option".into());
        };
        let mut consumed = 1;
        let value = match rule.width {
            OptionWidth::Valued => {
                let value = match inline {
                    Some(value) if !value.is_empty() => value,
                    Some(_) => return Err("missing option value".into()),
                    None => {
                        let Some(value) = args.get(i + 1) else {
                            return Err("missing option value".into());
                        };
                        if value.starts_with('-') {
                            return Err("missing option value".into());
                        }
                        consumed = 2;
                        value.clone()
                    }
                };
                Some(value)
            }
            OptionWidth::OptionalValued => match inline {
                Some(value) if !value.is_empty() => Some(value),
                Some(_) => return Err("missing option value".into()),
                None => match args.get(i + 1) {
                    Some(value) if !value.starts_with('-') => {
                        consumed = 2;
                        Some(value.clone())
                    }
                    _ => None,
                },
            },
            OptionWidth::Switch => {
                if inline.is_some() {
                    return Err("unrecognized harness option".into());
                }
                None
            }
        };
        if rule.effect != OptionEffect::CodexConfig && !seen_options.insert(option_identity(name)) {
            return Err("duplicate harness option".into());
        }
        match (rule.effect, value) {
            (OptionEffect::WorkspaceTrustOptionalValue(kind), value) => {
                let value = value.as_deref().unwrap_or("true");
                found.push(
                    canonical_mode(harness, kind, value)
                        .ok_or("unsupported workspace-trust value")?,
                );
            }
            (OptionEffect::PermissionValue(kind), Some(value)) => {
                permission_evidence_present = true;
                found.push(
                    canonical_mode(harness, kind, &value).ok_or("unsupported permission mode")?,
                );
                match (harness, kind) {
                    ("codex", "sandbox") => codex_direct_sandbox = Some(value),
                    ("codex", "ask-for-approval") => codex_direct_approval = Some(value),
                    ("claude", "permission-mode") => claude_permission_mode = Some(value),
                    ("grok", "permission-mode") => grok_permission_mode = Some(value),
                    ("devin", "permission-mode") => devin_permission_mode = Some(value),
                    _ => {}
                }
            }
            (OptionEffect::WorkspaceTrustSwitch, _) => {
                found.push(option_identity(name).trim_start_matches('-').to_string());
            }
            (OptionEffect::PermissionSwitch, _) => {
                permission_evidence_present = true;
                let identity = option_identity(name);
                let identity_key = identity.trim_start_matches('-');
                match (harness, identity_key) {
                    ("codex", "approve-for-me") => codex_approve_for_me = true,
                    ("codex", "dangerously-bypass-approvals-and-sandbox") => {
                        codex_bypass_approvals_and_sandbox = true;
                    }
                    ("claude", "dangerously-skip-permissions") => claude_skip_permissions = true,
                    ("grok", "always-approve") => grok_always_approve = true,
                    ("devin", "sandbox") => devin_sandbox = true,
                    _ => {}
                }
                found.push(identity_key.to_string());
            }
            (OptionEffect::OpaquePermission(label), value) => {
                permission_evidence_present = true;
                if harness == "codex" && label == "profile" {
                    credential_profile = value;
                }
                found.push(label.to_string());
            }
            (OptionEffect::CodexConfig, Some(value)) => {
                let override_value = codex_config_override(&value)?;
                match override_value.key.as_str() {
                    "sandbox_mode" => codex_config_sandbox = override_value.value.clone(),
                    "approval_policy" => {
                        codex_config_approval = override_value.value.clone();
                    }
                    "model" => codex_config_model = override_value.value.clone(),
                    "web_search" => codex_config_web_search = override_value.value.clone(),
                    "sandbox_workspace_write.writable_roots" => {
                        codex_config_writable_roots = override_value.writable_roots.clone();
                    }
                    _ => {}
                }
                if !seen_config_keys.insert(override_value.key) {
                    return Err("duplicate harness option".into());
                }
                if let Some(value) = override_value.permission {
                    permission_evidence_present = true;
                    found.push(value);
                }
            }
            (OptionEffect::Benign, Some(value)) => {
                if harness == "claude" && option_identity(name) == "effort" {
                    if !matches!(value.as_str(), "low" | "medium" | "high" | "xhigh" | "max") {
                        return Err("unsupported effort level".into());
                    }
                } else if harness == "codex" && option_identity(name) == "model" {
                    codex_direct_model = Some(value);
                }
            }
            (OptionEffect::Benign, _) => {}
            _ => return Err("unrecognized harness option".into()),
        }
        if harness == "codex" && name == "--no-daemon" {
            no_daemon = true;
        }
        if harness == "codex" && name == "--search" {
            codex_search = true;
            found.push("search".into());
        }
        i += consumed;
    }
    let codex_permission_overrides = codex_direct_sandbox.is_some()
        || codex_config_sandbox.is_some()
        || codex_direct_approval.is_some()
        || codex_config_approval.is_some();
    if (codex_approve_for_me && codex_bypass_approvals_and_sandbox)
        || ((codex_approve_for_me || codex_bypass_approvals_and_sandbox)
            && codex_permission_overrides)
    {
        return Err("conflicting harness options".into());
    }
    if codex_direct_sandbox.is_some()
        && codex_config_sandbox.is_some()
        && codex_direct_sandbox != codex_config_sandbox
    {
        return Err("conflicting harness options".into());
    }
    if codex_direct_approval.is_some()
        && codex_config_approval.is_some()
        && codex_direct_approval != codex_config_approval
    {
        return Err("conflicting harness options".into());
    }
    if codex_direct_model.is_some()
        && codex_config_model.is_some()
        && codex_direct_model != codex_config_model
    {
        return Err("conflicting harness options".into());
    }
    if codex_search
        && codex_config_web_search
            .as_deref()
            .is_some_and(|value| value != "live")
    {
        return Err("conflicting harness options".into());
    }
    if claude_skip_permissions
        && claude_permission_mode
            .as_deref()
            .is_some_and(|value| value != "bypassPermissions")
    {
        return Err("conflicting harness options".into());
    }
    if grok_always_approve
        && grok_permission_mode
            .as_deref()
            .is_some_and(|value| value != "bypassPermissions")
    {
        return Err("conflicting harness options".into());
    }
    if devin_permission_mode.as_deref() == Some("autonomous") && !devin_sandbox {
        return Err("missing required harness option".into());
    }
    let mut workspace_roots_unresolved = false;
    if let Some(values) = codex_config_writable_roots {
        let resolved = values
            .iter()
            .map(|value| resolve_workspace_root(value, launch_cwd))
            .collect::<Option<Vec<_>>>();
        let value = match resolved {
            Some(values) if values.is_empty() => "[]".into(),
            Some(values) => digest_strings(&values),
            None => {
                workspace_roots_unresolved = true;
                "unresolved".into()
            }
        };
        found.push(format!(
            "config:sandbox_workspace_write.writable_roots={value}"
        ));
    }
    found.sort();
    found.dedup();
    Ok(InteractiveArgs {
        permission_evidence_present,
        permission: if found.is_empty() {
            "inherited".into()
        } else {
            found.join(",")
        },
        no_daemon,
        credential_profile,
        workspace_roots_unresolved,
    })
}

fn interactive_args(harness: &str, args: &[String]) -> Result<InteractiveArgs, String> {
    interactive_args_with_cwd(harness, args, None)
}

fn resolve_workspace_root(raw: &str, launch_cwd: Option<&Path>) -> Option<String> {
    if raw == "~" || raw.starts_with("~/") {
        return None;
    }
    let path = PathBuf::from(raw);
    let path = if path.is_absolute() {
        path
    } else {
        let base = std::fs::canonicalize(launch_cwd?).ok()?;
        if !base.is_dir() {
            return None;
        }
        base.join(path)
    };
    let normalized = codex_config::normalize_lexically(&path);
    normalized
        .is_absolute()
        .then(|| normalized.to_string_lossy().into_owned())
}

/// Canonical, sorted permission-affecting and workspace-trust flags; `inherited` when the argv sets none.
/// The whole argv must be a recognized interactive form; unsupported options,
/// positional arguments, and literal tokens after `--` fail closed with fixed
/// diagnostics that never copy argument values.
pub fn permission_profile(harness: &str, args: &[String]) -> Result<String, String> {
    interactive_args(harness, args).map(|parsed| parsed.permission)
}

/// True only when a valid interactive Codex argv contains `--no-daemon`.
#[cfg(test)]
fn codex_no_daemon(args: &[String]) -> bool {
    interactive_args("codex", args)
        .map(|parsed| parsed.no_daemon)
        .unwrap_or(false)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn tpl(command: &str, extra: &str, body: &str) -> Template {
        let text = format!("---\ndescription: d\ncommand: {command}\n{extra}---\n{body}");
        parse("t", text.as_bytes()).unwrap()
    }

    fn fake_program(name: &str) -> (PathBuf, String) {
        use std::os::unix::fs::PermissionsExt;
        use std::sync::atomic::{AtomicUsize, Ordering};
        static NEXT: AtomicUsize = AtomicUsize::new(0);
        let root = std::env::temp_dir().join(format!(
            "sum-route-template-test-{}-{}",
            std::process::id(),
            NEXT.fetch_add(1, Ordering::SeqCst)
        ));
        fs::create_dir_all(&root).unwrap();
        let path = root.join(name);
        fs::write(&path, "#!/bin/sh\nexit 0\n").unwrap();
        fs::set_permissions(&path, fs::Permissions::from_mode(0o755)).unwrap();
        (root, path.to_string_lossy().into_owned())
    }

    #[test]
    fn splits_hc_quoted_commands_without_expansion() {
        let argv = split_command(
            r#"'/opt/bin/codex' '--no-daemon' '--config' 'model_reasoning_effort="high"' 'it'\''s'"#,
        )
        .unwrap();
        assert_eq!(
            argv,
            [
                "/opt/bin/codex",
                "--no-daemon",
                "--config",
                "model_reasoning_effort=\"high\"",
                "it's"
            ]
        );
        assert!(split_command("codex $(whoami)").is_err());
        assert!(split_command("codex; rm -rf x").is_err());
        assert!(split_command("sh echo-{a,b}").is_err());
        assert!(split_command("'open").is_err());
        assert!(split_command("   ").is_err());
        assert!(split_command("sh # trailing comment").is_err());
        assert_eq!(
            split_command("sh 'echo # not comment'").unwrap()[1],
            "echo # not comment"
        );
        // Other ASCII control characters are not shell blank separators in this
        // common subset.
        assert_eq!(split_command("sh\x0bprompt").unwrap(), ["sh\x0bprompt"]);
        assert_eq!(split_command("sh\rprompt").unwrap(), ["sh\rprompt"]);
    }

    #[test]
    fn rejects_unsafe_names_and_malformed_files() {
        for bad in ["", "..", ".hidden", "a/b", "../x", "x y"] {
            assert!(!valid_name(bad), "{bad}");
        }
        assert!(valid_name("codex-astra-62-med-fast"));
        assert!(parse("t", b"command: x\n").is_err());
        assert!(parse("t", b"---\ncommand: x\n").is_err());
        assert!(parse("t", b"---\ndescription: x\n---\n").is_err());
        // HC ignores frontmatter `name`; the file name alone is authoritative.
        assert!(parse("t", b"---\nname: other\ncommand: x\n---\n").is_ok());
    }

    #[test]
    fn launch_digest_ignores_descriptive_fields_but_binds_the_body() {
        let base = tpl("'/bin/sh'", "submit: enter\n", "Body\n");
        let described = parse(
            "t",
            b"---\ndescription: renamed\ncommand: '/bin/sh'\nsubmit: enter\n---\nBody\n",
        )
        .unwrap();
        assert_eq!(
            launch_digest(&base).unwrap(),
            launch_digest(&described).unwrap()
        );
        assert_ne!(base.revision, described.revision);
        let renamed = parse(
            "t",
            b"---\nname: display label\ndescription: d\ncommand: '/bin/sh'\nsubmit: enter\n---\nBody\n",
        )
        .unwrap();
        assert_eq!(
            launch_digest(&base).unwrap(),
            launch_digest(&renamed).unwrap()
        );
        let edited = tpl("'/bin/sh'", "submit: enter\n", "Use another account.\n");
        assert_ne!(
            launch_digest(&base).unwrap(),
            launch_digest(&edited).unwrap()
        );
        let submit = tpl("'/bin/sh'", "submit: tab\n", "Body\n");
        assert_ne!(
            launch_digest(&base).unwrap(),
            launch_digest(&submit).unwrap()
        );
        let explicit_report = tpl("'/bin/sh'", "submit: enter\nready: report\n", "Body\n");
        assert_eq!(
            launch_digest(&base).unwrap(),
            launch_digest(&explicit_report).unwrap()
        );
        let non_quiet = tpl("'/bin/sh'", "submit: enter\nready: prompt\n", "Body\n");
        assert_eq!(
            launch_digest(&base).unwrap(),
            launch_digest(&non_quiet).unwrap()
        );
        let quiet = tpl("'/bin/sh'", "submit: enter\nready: quiet\n", "Body\n");
        assert_ne!(
            launch_digest(&base).unwrap(),
            launch_digest(&quiet).unwrap()
        );
    }

    #[test]
    fn launch_digest_frames_delimiter_bearing_operative_fields_unambiguously() {
        let spoofed = tpl("'/bin/sh'", "submit: a\0stop\0b\n", "Body\n");
        let separate = tpl("'/bin/sh'", "submit: a\nstop: b\n", "Body\n");
        assert_ne!(
            launch_digest(&spoofed).unwrap(),
            launch_digest(&separate).unwrap()
        );

        let plain_body = tpl("'/bin/sh'", "submit: enter\n", "Body\n");
        let bounded_body = tpl("'/bin/sh'", "submit: enter\n", "Body\0stop\0boundary\n");
        assert_ne!(
            launch_digest(&plain_body).unwrap(),
            launch_digest(&bounded_body).unwrap()
        );
        assert_ne!(
            launch_digest(&spoofed).unwrap(),
            launch_digest(&bounded_body).unwrap()
        );
    }

    #[test]
    fn public_template_api_returns_errors_instead_of_panicking() {
        let missing_command = Template {
            name: "t".into(),
            frontmatter: BTreeMap::new(),
            body: "Body".into(),
            revision: "revision".into(),
        };
        assert!(inspect(&missing_command).is_err());
        assert!(launch_digest(&missing_command).is_err());

        let mut empty_command = missing_command.clone();
        empty_command
            .frontmatter
            .insert("command".into(), String::new());
        assert!(inspect(&empty_command).is_err());
        assert!(launch_digest(&empty_command).is_err());

        let mut bad_gap = tpl("'/bin/sh'", "", "Body\n");
        bad_gap
            .frontmatter
            .insert("paste_gap_ms".into(), "nope".into());
        assert!(launch_digest(&bad_gap).is_err());
        assert!(inspect(&bad_gap).is_err());
    }

    #[test]
    fn inspects_env_wrapper_without_exposing_values() {
        let (_, claude) = fake_program("claude");
        let t = tpl(
            &format!(
                "'/usr/bin/env' 'TOKEN=secret' 'HOME=/h' '{claude}' '--permission-mode' 'bypassPermissions'"
            ),
            "",
            "",
        );
        let facts = inspect(&t).unwrap();
        assert_eq!(facts.env_keys, ["HOME", "TOKEN"]);
        assert_eq!(facts.executable_spec, claude);
        assert_eq!(facts.executable_source, "absolute");
        assert_eq!(facts.permission, "permission-mode=bypassPermissions");
        let json = serde_json::to_string(&facts).unwrap();
        assert!(!json.contains("secret"));
    }

    #[test]
    fn credential_paths_in_env_wrappers_are_deferred_to_allowance_binding() {
        let (_, claude) = fake_program("claude");
        for key in [
            "HOME",
            "XDG_DATA_HOME",
            "CODEX_HOME",
            "GROK_HOME",
            "GROK_AUTH_JSON",
            "GROK_AUTH_PATH",
            "DEVIN_CREDENTIALS",
            "DEVIN_HOME",
        ] {
            for value in ["relative/path", "/absolute/path"] {
                let template = tpl(
                    &format!(
                        "'/usr/bin/env' '{key}={value}' '{claude}' '--permission-mode' 'bypassPermissions'"
                    ),
                    "",
                    "",
                );
                assert!(inspect(&template).is_ok(), "{key}={value}");
            }
        }
    }

    #[test]
    fn missing_executable_is_reported_not_guessed() {
        let t = tpl("'/nonexistent/sum-route-test/codex'", "", "");
        let facts = inspect(&t).unwrap();
        assert_eq!(facts.executable, None);
        assert_eq!(facts.executable_source, "missing");
        let bare = tpl("'sum-route-no-such-agent'", "", "");
        assert!(inspect(&bare).is_err());
        let relative = tpl("'bin/agent'", "", "");
        assert!(inspect(&relative).is_err());
    }

    #[test]
    fn permission_profiles_are_canonical() {
        let args = |v: &[&str]| v.iter().map(|s| s.to_string()).collect::<Vec<_>>();
        assert_eq!(
            permission_profile("claude", &args(&["--model", "x"])).unwrap(),
            "inherited"
        );
        assert_eq!(
            permission_profile("grok", &args(&["--permission-mode=bypassPermissions"])).unwrap(),
            "permission-mode=bypassPermissions"
        );
        assert_eq!(
            permission_profile("claude", &args(&["--dangerously-skip-permissions"])).unwrap(),
            "dangerously-skip-permissions"
        );
        assert_eq!(
            permission_profile("codex", &args(&["--yolo"])).unwrap(),
            "dangerously-bypass-approvals-and-sandbox"
        );
        assert_eq!(
            permission_profile(
                "codex",
                &args(&["-s", "workspace-write", "-c", "approval_policy=\"never\""])
            )
            .unwrap(),
            "config:approval_policy=never,sandbox=workspace-write"
        );
        assert_eq!(
            permission_profile("codex", &args(&["--config", "model=\"x\""])).unwrap(),
            "inherited"
        );
        assert!(
            permission_profile("grok", &args(&["prompt", "--permission-mode", "dangerous"]))
                .is_err()
        );
        assert!(
            permission_profile("grok", &args(&["--", "--permission-mode", "dangerous"])).is_err()
        );
        assert!(permission_profile("grok", &args(&["--permission-mode", "not-a-mode"])).is_err());
        assert!(permission_profile("grok", &args(&["--unknown=value"])).is_err());
        assert!(permission_profile("grok", &args(&["--model"])).is_err());
        assert!(permission_profile("codex", &args(&["exec", "--help"])).is_err());
        assert!(permission_profile("claude", &args(&["--print"])).is_err());
        assert!(permission_profile("codex", &args(&["--sandbox", "\"read-only\""])).is_err());
        assert_eq!(
            permission_profile("codex", &args(&["--sandbox", "read-only"])).unwrap(),
            "sandbox=read-only"
        );
        assert_eq!(
            permission_profile(
                "codex",
                &args(&[
                    "-c",
                    "model_reasoning_effort='high'",
                    "-c",
                    "web_search=\"cached\"",
                ])
            )
            .unwrap(),
            "config:web_search=cached"
        );
        assert_eq!(
            permission_profile(
                "codex",
                &args(&[
                    "-c",
                    "approvals_reviewer=\"user\"",
                    "-c",
                    "sandbox_workspace_write.network_access=false",
                    "-c",
                    "sandbox_workspace_write.writable_roots=[]",
                    "-c",
                    "sandbox_workspace_write.exclude_tmpdir_env_var=false",
                    "-c",
                    "sandbox_workspace_write.exclude_slash_tmp=false",
                ])
            )
            .unwrap(),
            "config:approvals_reviewer=user,config:sandbox_workspace_write.exclude_slash_tmp=false,config:sandbox_workspace_write.exclude_tmpdir_env_var=false,config:sandbox_workspace_write.network_access=false,config:sandbox_workspace_write.writable_roots=[]"
        );
        let rooted = permission_profile(
            "codex",
            &args(&[
                "-c",
                "sandbox_workspace_write.writable_roots=['/tmp/a', \"/tmp/b\"]",
            ]),
        )
        .unwrap();
        assert!(
            rooted.starts_with("config:sandbox_workspace_write.writable_roots=sha256:"),
            "{rooted}"
        );
        assert_eq!(
            rooted,
            permission_profile(
                "codex",
                &args(&[
                    "-c",
                    "sandbox_workspace_write.writable_roots = [ '/tmp/a', \"/tmp/b\" ]",
                ]),
            )
            .unwrap()
        );
        for invalid in [
            "sandbox_workspace_write.writable_roots=/tmp",
            "sandbox_workspace_write.writable_roots=[/tmp]",
            "sandbox_workspace_write.writable_roots=['/tmp',]",
            "sandbox_workspace_write.writable_roots=['']",
            "sandbox_workspace_write.network_access=\"false\"",
        ] {
            assert_eq!(
                permission_profile("codex", &args(&["-c", invalid])).unwrap_err(),
                "unsupported codex config override",
                "{invalid}"
            );
        }
    }

    #[test]
    fn conflicting_permission_options_fail_closed() {
        let args = |v: &[&str]| v.iter().map(|s| s.to_string()).collect::<Vec<_>>();
        for (harness, argv) in [
            ("codex", &["--approve-for-me", "--sandbox", "read-only"][..]),
            (
                "codex",
                &["--approve-for-me", "--ask-for-approval", "never"][..],
            ),
            ("codex", &["--approve-for-me", "--yolo"][..]),
            ("codex", &["--yolo", "--sandbox", "read-only"][..]),
            ("codex", &["--yolo", "-a", "never"][..]),
            (
                "codex",
                &[
                    "--dangerously-bypass-approvals-and-sandbox",
                    "-c",
                    "approval_policy=\"never\"",
                ][..],
            ),
            (
                "codex",
                &[
                    "--sandbox",
                    "read-only",
                    "-c",
                    "sandbox_mode=\"workspace-write\"",
                ][..],
            ),
            (
                "codex",
                &["-a", "never", "-c", "approval_policy=\"on-request\""][..],
            ),
            ("codex", &["--model", "one", "-c", "model=\"two\""][..]),
            ("codex", &["--search", "-c", "web_search=\"disabled\""][..]),
            (
                "claude",
                &[
                    "--dangerously-skip-permissions",
                    "--permission-mode",
                    "plan",
                ][..],
            ),
            (
                "grok",
                &["--always-approve", "--permission-mode", "plan"][..],
            ),
        ] {
            assert_eq!(
                permission_profile(harness, &args(argv)).unwrap_err(),
                "conflicting harness options",
                "{harness} {argv:?}"
            );
        }
        assert_eq!(
            permission_profile("devin", &args(&["--permission-mode", "autonomous"])).unwrap_err(),
            "missing required harness option"
        );
        assert_eq!(
            permission_profile("codex", &args(&["--approve-for-me"])).unwrap(),
            "approve-for-me"
        );
        assert_eq!(
            permission_profile("codex", &args(&["--yolo"])).unwrap(),
            "dangerously-bypass-approvals-and-sandbox"
        );
        assert_eq!(
            permission_profile(
                "codex",
                &args(&["--sandbox", "read-only", "-c", "sandbox_mode=\"read-only\"",])
            )
            .unwrap(),
            "config:sandbox_mode=read-only,sandbox=read-only"
        );
        assert_eq!(
            permission_profile(
                "claude",
                &args(&[
                    "--dangerously-skip-permissions",
                    "--permission-mode",
                    "bypassPermissions",
                ])
            )
            .unwrap(),
            "dangerously-skip-permissions,permission-mode=bypassPermissions"
        );
        assert_eq!(
            permission_profile(
                "grok",
                &args(&["--always-approve", "--permission-mode", "bypassPermissions"])
            )
            .unwrap(),
            "always-approve,permission-mode=bypassPermissions"
        );
        assert_eq!(
            permission_profile(
                "devin",
                &args(&["--permission-mode", "autonomous", "--sandbox"])
            )
            .unwrap(),
            "permission-mode=autonomous,sandbox"
        );
        assert_eq!(
            permission_profile(
                "devin",
                &args(&[
                    "--permission-mode",
                    "dangerous",
                    "--respect-workspace-trust",
                    "false",
                ])
            )
            .unwrap(),
            "permission-mode=dangerous,respect-workspace-trust=false"
        );
        assert_eq!(
            permission_profile("devin", &args(&["--respect-workspace-trust=false"])).unwrap(),
            "respect-workspace-trust=false"
        );
        assert_eq!(
            permission_profile("devin", &args(&["--respect-workspace-trust"])).unwrap(),
            "respect-workspace-trust=true"
        );
        assert_eq!(
            permission_profile("devin", &args(&["--respect-workspace-trust", "sometimes"])),
            Err("unsupported workspace-trust value".into())
        );
        assert_eq!(
            permission_profile("grok", &args(&["--trust"])).unwrap(),
            "trust"
        );
        assert_eq!(
            permission_profile("grok", &args(&["--trust=true"])),
            Err("unrecognized harness option".into())
        );
    }

    #[test]
    fn devin_workspace_trust_alone_is_not_permission_posture_evidence() {
        let (_root, devin) = fake_program("devin");
        let trust_only = tpl(
            &format!("'{devin}' '--respect-workspace-trust' 'false'"),
            "",
            "",
        );
        let facts = inspect(&trust_only).unwrap();
        assert_eq!(facts.permission, "respect-workspace-trust=false");
        assert_eq!(facts.permission_posture, PermissionPosture::Unknown);

        let complete = tpl(
            &format!("'{devin}' '--permission-mode' 'dangerous' '--respect-workspace-trust=false'"),
            "",
            "",
        );
        let facts = inspect(&complete).unwrap();
        assert_eq!(
            facts.permission,
            "permission-mode=dangerous,respect-workspace-trust=false"
        );
        assert_eq!(facts.permission_posture, PermissionPosture::Requested);

        let (_root, grok) = fake_program("grok");
        let grok_trust_only = tpl(&format!("'{grok}' '--trust'"), "", "");
        let facts = inspect(&grok_trust_only).unwrap();
        assert_eq!(facts.permission, "trust");
        assert_eq!(facts.permission_posture, PermissionPosture::Unknown);
    }

    #[test]
    fn claude_effort_accepts_only_installed_enum_values() {
        let args = |v: &[&str]| v.iter().map(|s| s.to_string()).collect::<Vec<_>>();
        for effort in ["low", "medium", "high", "xhigh", "max"] {
            assert_eq!(
                permission_profile("claude", &args(&["--effort", effort])).unwrap(),
                "inherited",
                "{effort}"
            );
        }
        for effort in ["bogus", "minimal", "none", "ultra"] {
            assert_eq!(
                permission_profile("claude", &args(&["--effort", effort])).unwrap_err(),
                "unsupported effort level",
                "{effort}"
            );
        }
    }

    #[test]
    fn every_recognized_valued_option_requires_its_value() {
        let args = |v: &[&str]| v.iter().map(|s| s.to_string()).collect::<Vec<_>>();
        for (harness, option) in [
            ("codex", "--model"),
            ("codex", "-m"),
            ("claude", "--effort"),
            ("grok", "--reasoning-effort"),
            ("codex", "--config"),
            ("codex", "-c"),
            ("claude", "--permission-mode"),
            ("codex", "--sandbox"),
            ("codex", "-s"),
            ("codex", "--ask-for-approval"),
            ("codex", "-a"),
            ("codex", "--profile"),
            ("codex", "-p"),
        ] {
            assert_eq!(
                permission_profile(harness, &args(&[option])),
                Err("missing option value".into()),
                "{harness} {option}"
            );
        }
        assert_eq!(
            permission_profile("codex", &args(&["--model="])),
            Err("missing option value".into())
        );
    }

    #[test]
    fn env_wrappers_use_their_effective_search_path_and_fail_closed() {
        let (root, _) = fake_program("claude");
        let path_dir = root.to_string_lossy();
        let claude = root.join("claude").to_string_lossy().into_owned();
        for cleared in [
            tpl(
                &format!("'/usr/bin/env' '-i' 'PATH={path_dir}' 'claude'"),
                "",
                "",
            ),
            tpl(
                &format!("'/usr/bin/env' '-' 'PATH={path_dir}' 'claude'"),
                "",
                "",
            ),
        ] {
            assert!(inspect(&cleared).is_err());
        }
        let with_path = tpl(
            &format!("'/usr/bin/env' 'PATH={path_dir}' 'claude'"),
            "",
            "",
        );
        let facts = inspect(&with_path).unwrap();
        assert_eq!(facts.launch_executable.as_deref(), Some(claude.as_str()));
        assert_eq!(
            facts.executable.as_deref(),
            fs::canonicalize(&claude).unwrap().to_str()
        );
        assert_eq!(facts.env_keys, ["PATH"]);
        let unset = tpl(&format!("'/usr/bin/env' '--unset=PATH' '{claude}'"), "", "");
        assert!(inspect(&unset).is_err());
        let identity = tpl(
            &format!("'/usr/bin/env' '-u' 'HC_TERMINAL_ID' '{claude}'"),
            "",
            "",
        );
        assert!(inspect(&identity).is_err());
        let late_option = tpl(
            &format!("'/usr/bin/env' 'PATH={path_dir}' '-u' 'HOME' 'claude'"),
            "",
            "",
        );
        assert!(inspect(&late_option).is_err());
        let ambiguous = tpl(
            &format!("'/usr/bin/env' 'PATH={path_dir}:/bin' 'claude'"),
            "",
            "",
        );
        assert!(inspect(&ambiguous).is_ok());
        let ambiguous = tpl(
            &format!("'/usr/bin/env' 'PATH={path_dir}::/bin' 'claude'"),
            "",
            "",
        );
        assert!(inspect(&ambiguous).is_err());
        let relative = tpl(
            &format!("'/usr/bin/env' 'PATH=relative/bin:{path_dir}' 'claude'"),
            "",
            "",
        );
        assert!(inspect(&relative).is_err());
    }

    #[test]
    fn env_wrapper_rejects_invalid_variable_names_without_echoing_operands() {
        let (_, claude) = fake_program("claude");
        let cases = [
            (
                format!("'/usr/bin/env' '-u' 'REVIEW_MODE=old' '{claude}'"),
                "env unset variable name is invalid",
                "REVIEW_MODE=old",
            ),
            (
                format!("'/usr/bin/env' '-u' '' '{claude}'"),
                "env unset variable name is invalid",
                "",
            ),
            (
                format!("'/usr/bin/env' '-u' 'BAD\0NAME' '{claude}'"),
                "argv element contains a NUL byte",
                "BAD\0NAME",
            ),
            (
                format!("'/usr/bin/env' '=value' '{claude}'"),
                "env assignment lacks a variable name",
                "=value",
            ),
            (
                format!("'/usr/bin/env' 'BAD\0NAME=value' '{claude}'"),
                "argv element contains a NUL byte",
                "BAD\0NAME",
            ),
        ];
        for (command, diagnostic, operand) in cases {
            let err = inspect(&tpl(&command, "", "")).unwrap_err().to_string();
            assert!(err.contains(diagnostic), "{err}");
            if !operand.is_empty() {
                assert!(!err.contains(operand), "diagnostic echoed operand: {err}");
            }
        }

        let valid = tpl(
            &format!("'/usr/bin/env' '-u' 'REVIEW_MODE' '{claude}'"),
            "",
            "",
        );
        assert!(inspect(&valid).is_ok());
    }

    #[test]
    fn nul_bytes_in_any_argv_element_fail_closed_with_a_fixed_diagnostic() {
        let (_, claude) = fake_program("claude");
        let base = vec![
            "/usr/bin/env".to_string(),
            "TOKEN=secret".to_string(),
            claude.clone(),
            "--permission-mode".to_string(),
            "bypassPermissions".to_string(),
        ];
        for index in 0..base.len() {
            let mut argv = base.clone();
            argv[index].push('\0');
            let err = inspect_argv("argv", "revision", "digest", &argv, None).unwrap_err();
            assert_eq!(
                err.to_string(),
                "template argv is malformed: argv element contains a NUL byte",
                "element {index}"
            );
            assert!(!err.to_string().contains("secret"));
        }

        let mut value = "TOKEN=secret".to_string();
        value.push('\0');
        let template = tpl(&format!("'/usr/bin/env' '{value}' '{claude}'"), "", "");
        let err = inspect(&template).unwrap_err().to_string();
        assert!(err.contains("argv element contains a NUL byte"), "{err}");
        assert!(!err.contains("secret"), "diagnostic echoed value: {err}");
        assert!(launch_digest(&template).is_err());
    }

    #[test]
    fn codex_flags_are_read_only_from_unambiguous_option_positions() {
        let args = |v: &[&str]| v.iter().map(|s| s.to_string()).collect::<Vec<_>>();
        assert!(codex_no_daemon(&args(&[
            "--config",
            "model=\"x\"",
            "--no-daemon"
        ])));
        assert!(!codex_no_daemon(&args(&["--no-daemon", "prompt"])));
        assert!(!codex_no_daemon(&args(&["prompt", "--no-daemon"])));
        assert!(!codex_no_daemon(&args(&["--config", "--no-daemon"])));
        assert!(!codex_no_daemon(&args(&[
            "--unknown-option",
            "--no-daemon"
        ])));
        assert!(codex_no_daemon(&args(&["--yolo", "--no-daemon"])));
        assert_eq!(
            permission_profile(
                "codex",
                &args(&["--config=sandbox_mode=\"danger-full-access\""])
            )
            .unwrap(),
            "config:sandbox_mode=danger-full-access"
        );
    }

    #[test]
    fn canonical_targets_must_support_the_claimed_harness_identity() {
        assert_eq!(harness_identity("codex-copy"), None);
        assert_eq!(harness_identity("codex-code-mode-host"), None);
        assert_eq!(harness_identity("codex-mcp-server"), None);
        assert_eq!(harness_identity("grok-helper"), None);
        assert_eq!(harness_identity("grok-1.0-macos-aarch64"), None);
        assert_eq!(harness_identity("grok-1.0.92-macos-aarch64"), Some("grok"));
        assert_eq!(harness_identity("grok-macos-aarch64"), Some("grok"));
        assert_eq!(harness_identity("grok-1.2.3-helper-proxy"), None);
        assert_eq!(harness_identity("grok-1.2.3-helper-aarch64"), None);
        assert_eq!(harness_identity("grok-1.2.3-macos-helper"), None);
        assert_eq!(harness_identity("devin-3000"), None);
        assert_eq!(
            canonical_harness_identity(Path::new("/opt/tools/bin/devin-3000.16.11")),
            Some("devin")
        );
        assert_eq!(
            harness_identity("codex-aarch64-apple-darwin"),
            Some("codex")
        );
        assert_eq!(harness_identity("claude-2.1.334"), Some("claude"));
        assert_eq!(
            canonical_harness_identity(Path::new("/home/u/.local/share/claude/versions/2.1.333")),
            Some("claude")
        );
        assert_eq!(
            canonical_harness_identity(Path::new(
                "/home/u/.grok/downloads/agent-host-2.0.7-macos-aarch64"
            )),
            Some("grok")
        );
        assert_eq!(
            canonical_harness_identity(Path::new(
                "/home/u/.grok/downloads/agent-host-1.2.3-mcp-server"
            )),
            None
        );
        assert_eq!(
            canonical_harness_identity(Path::new("/home/u/.grok/downloads/grok-macos-aarch64")),
            Some("grok")
        );
        assert_eq!(canonical_harness_identity(Path::new("/usr/bin/true")), None);
        assert!(identify_harness("grok", Some(Path::new("/usr/bin/true"))).is_err());
        assert!(identify_harness("codex", Some(Path::new("/bin/sh"))).is_err());
        assert_eq!(
            identify_harness("worker", Some(Path::new("/opt/bin/codex-1.2.3"))).as_deref(),
            Ok("codex")
        );
        assert_eq!(identify_harness("grok", None).as_deref(), Ok("grok"));
    }

    #[test]
    fn codex_config_and_option_cardinality_fail_closed_with_fixed_diagnostics() {
        let args = |v: &[&str]| v.iter().map(|s| s.to_string()).collect::<Vec<_>>();
        assert_eq!(
            permission_profile("codex", &args(&["-c", "sandbox_mode = \"read-only\""])).as_deref(),
            Ok("config:sandbox_mode=read-only")
        );
        assert_eq!(
            permission_profile("codex", &args(&["-c", "approval_policy=\"untrusted\""])).as_deref(),
            Ok("config:approval_policy=untrusted")
        );
        for raw in ["model=é", "é"] {
            assert_eq!(
                permission_profile("codex", &args(&["-c", raw])),
                Err("unsupported codex config override".into()),
                "{raw}"
            );
        }
        assert_eq!(
            permission_profile("codex", &args(&["-c", "sandbox_mode=🔒"])),
            Err("unsupported permission mode".into())
        );
        for effort in ["low", "medium", "high", "xhigh", "max", "ultra"] {
            assert_eq!(
                permission_profile(
                    "codex",
                    &args(&["-c", &format!("model_reasoning_effort=\"{effort}\"")])
                ),
                Ok("inherited".into()),
                "{effort}"
            );
        }
        for effort in ["minimal", "none"] {
            assert_eq!(
                permission_profile(
                    "codex",
                    &args(&["-c", &format!("model_reasoning_effort=\"{effort}\"")])
                ),
                Err("unsupported codex config override".into()),
                "{effort}"
            );
        }
        for argv in [
            vec!["-c", "model"],
            vec!["-c", "=x"],
            vec!["-c", "model="],
            vec!["-c", "unknown_key=x"],
            vec!["-c", "custom.approval_policy=x"],
            vec!["-c", "approval_policy.granular.rules=true"],
            vec!["-c", "model=123"],
            vec!["-c", "model=true"],
            vec!["-c", "model=[\"x\"]"],
            vec!["-c", "model_provider=123"],
            vec!["-c", "model_reasoning_effort=high"],
            vec!["-c", "web_search=live"],
            vec!["-c", "profile=\"x\""],
        ] {
            assert_eq!(
                permission_profile("codex", &args(&argv)),
                Err("unsupported codex config override".into()),
                "{argv:?}"
            );
        }
        for argv in [
            vec!["--model", "one", "--model", "two"],
            vec!["-m", "one", "--model", "two"],
            vec!["-c", "model=\"x\"", "--config", "model = \"y\""],
            vec!["--yolo", "--dangerously-bypass-approvals-and-sandbox"],
        ] {
            assert_eq!(
                permission_profile("codex", &args(&argv)),
                Err("duplicate harness option".into()),
                "{argv:?}"
            );
        }
        assert_eq!(
            permission_profile(
                "grok",
                &args(&["--effort", "low", "--reasoning-effort", "high"])
            ),
            Err("duplicate harness option".into())
        );
        assert_eq!(
            permission_profile("claude", &args(&["--full-auto"])),
            Err("unrecognized harness option".into())
        );
    }

    #[test]
    fn parses_effective_template_like_hc() {
        let text = "---\r\ndescription: first\r\ncommand: first\r\ncommand: second\r\nname: ignored\r\n---\r\n\r\nBody\r\n\r\n";
        let parsed = parse("t", text.as_bytes()).unwrap();
        assert_eq!(parsed.frontmatter["command"], "second");
        assert_eq!(parsed.body, "\nBody");
        assert_eq!(parsed.frontmatter["name"], "ignored");
    }
}
