//! Bounded Codex configuration evidence for permission-affecting settings.
//!
//! This module inspects the same file classes Codex documents for local config
//! layering, but only after the caller supplies the trusted launch working
//! directory. It never guesses project trust or echoes configuration values.

use std::collections::{BTreeMap, BTreeSet};
use std::fs::OpenOptions;
use std::io::Read;
use std::path::{Component, Path, PathBuf};

use crate::digest;

const MAX_CONFIG_BYTES: u64 = 1024 * 1024;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum CodexConfigError {
    HomeUnavailable,
    Invalid,
    LaunchCwdMissing,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CodexConfigEvidence {
    pub digest: String,
    pub settings: BTreeMap<String, String>,
    /// Permission keys supplied by the legacy managed layer. Managed config is
    /// above user, project, and CLI runtime layers in Codex's precedence order.
    pub managed_keys: BTreeSet<String>,
    /// Whether a user, project, system, or managed config folder contributes
    /// exec-policy rules that static template inspection cannot model.
    pub exec_rules_present: bool,
}

fn override_value<'a>(
    env_overrides: &'a [(String, Option<String>)],
    key: &str,
) -> Option<&'a Option<String>> {
    env_overrides
        .iter()
        .find(|(name, _)| name == key)
        .map(|(_, value)| value)
}

enum EffectiveEnvPath {
    Unset,
    Value(PathBuf),
}

fn effective_env_path(env_overrides: &[(String, Option<String>)], key: &str) -> EffectiveEnvPath {
    let value = match override_value(env_overrides, key) {
        Some(value) => value.as_ref().map(std::ffi::OsString::from),
        None => std::env::var_os(key),
    };
    match value {
        Some(value) if !value.is_empty() => EffectiveEnvPath::Value(PathBuf::from(value)),
        _ => EffectiveEnvPath::Unset,
    }
}

#[cfg(unix)]
fn passwd_home() -> Option<PathBuf> {
    use std::os::unix::ffi::OsStringExt;

    unsafe {
        let mut entry: libc::passwd = std::mem::zeroed();
        let mut result = std::ptr::null_mut();
        let mut buffer = vec![0_u8; 16 * 1024];
        let status = libc::getpwuid_r(
            libc::geteuid(),
            &mut entry,
            buffer.as_mut_ptr().cast(),
            buffer.len(),
            &mut result,
        );
        if status != 0 || result.is_null() || entry.pw_dir.is_null() {
            return None;
        }
        let bytes = std::ffi::CStr::from_ptr(entry.pw_dir).to_bytes();
        (!bytes.is_empty()).then(|| PathBuf::from(std::ffi::OsString::from_vec(bytes.to_vec())))
    }
}

#[cfg(not(unix))]
fn passwd_home() -> Option<PathBuf> {
    None
}

#[derive(Debug, PartialEq, Eq)]
enum CodexHome {
    Explicit(PathBuf),
    Implicit(PathBuf),
}

fn existing_directory_or_creatable_descendant(path: &Path) -> bool {
    for ancestor in path.ancestors() {
        match std::fs::symlink_metadata(ancestor) {
            Ok(_) => {
                return std::fs::metadata(ancestor)
                    .map(|metadata| metadata.is_dir())
                    .unwrap_or(false);
            }
            Err(err) if err.kind() == std::io::ErrorKind::NotFound => continue,
            Err(_) => return false,
        }
    }
    false
}

fn implicit_home_entries_valid(home: &Path) -> bool {
    if !existing_directory_or_creatable_descendant(home) {
        return false;
    }
    match std::fs::metadata(home) {
        Ok(metadata) if metadata.is_dir() => {
            let codex_home = home.join(".codex");
            match std::fs::symlink_metadata(&codex_home) {
                Ok(_) => std::fs::metadata(&codex_home)
                    .map(|metadata| metadata.is_dir())
                    .unwrap_or(false),
                Err(err) if err.kind() == std::io::ErrorKind::NotFound => true,
                Err(_) => false,
            }
        }
        Ok(_) => false,
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => true,
        Err(_) => false,
    }
}

fn explicit_codex_home(path: PathBuf, launch_base: &Path) -> Option<PathBuf> {
    let spelled = if path.is_absolute() {
        path
    } else {
        launch_base.join(path)
    };
    let metadata = std::fs::metadata(&spelled).ok()?;
    if !metadata.is_dir() {
        return None;
    }
    std::fs::canonicalize(&spelled).ok()
}

fn implicit_home_path(path: PathBuf, launch_base: &Path) -> PathBuf {
    let spelled = if path.is_absolute() {
        path
    } else {
        launch_base.join(path)
    };
    normalize_lexically(&spelled)
}

fn utf8_env_path(value: &std::ffi::OsStr) -> Option<PathBuf> {
    value
        .to_str()
        .filter(|value| !value.is_empty())
        .map(PathBuf::from)
}

fn codex_home(env_overrides: &[(String, Option<String>)], launch_base: &Path) -> Option<CodexHome> {
    if let Some(value) = override_value(env_overrides, "CODEX_HOME") {
        if let Some(value) = value.as_deref().filter(|value| !value.is_empty()) {
            return explicit_codex_home(PathBuf::from(value), launch_base).map(CodexHome::Explicit);
        }
    } else if let Some(path) =
        std::env::var_os("CODEX_HOME").and_then(|value| utf8_env_path(&value))
    {
        return explicit_codex_home(path, launch_base).map(CodexHome::Explicit);
    }
    let spelled = match effective_env_path(env_overrides, "HOME") {
        EffectiveEnvPath::Value(path) => path,
        EffectiveEnvPath::Unset => passwd_home()?,
    };
    let home = implicit_home_path(spelled, launch_base);
    implicit_home_entries_valid(&home).then(|| CodexHome::Implicit(home.join(".codex")))
}

fn read_regular_with_flags(
    path: &Path,
    no_follow: bool,
) -> Result<Option<Vec<u8>>, CodexConfigError> {
    let mut options = OpenOptions::new();
    options.read(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        let mut flags = libc::O_NONBLOCK | libc::O_NOCTTY;
        if no_follow {
            flags |= libc::O_NOFOLLOW;
        }
        options.custom_flags(flags);
    }
    let file = match options.open(path) {
        Ok(file) => file,
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => return Ok(None),
        Err(_) => return Err(CodexConfigError::Invalid),
    };
    let metadata = file.metadata().map_err(|_| CodexConfigError::Invalid)?;
    if !metadata.file_type().is_file() || metadata.len() > MAX_CONFIG_BYTES {
        return Err(CodexConfigError::Invalid);
    }
    let mut bytes = Vec::new();
    file.take(MAX_CONFIG_BYTES + 1)
        .read_to_end(&mut bytes)
        .map_err(|_| CodexConfigError::Invalid)?;
    if bytes.len() as u64 > MAX_CONFIG_BYTES {
        return Err(CodexConfigError::Invalid);
    }
    Ok(Some(bytes))
}

fn read_regular(path: &Path) -> Result<Option<Vec<u8>>, CodexConfigError> {
    read_regular_with_flags(path, false)
}

fn read_regular_no_follow(path: &Path) -> Result<Option<Vec<u8>>, CodexConfigError> {
    regular_metadata(path)?;
    read_regular_with_flags(path, true)
}

fn terminal_entry_path(path: &Path) -> PathBuf {
    let mut terminal = PathBuf::new();
    for component in path.components() {
        terminal.push(component.as_os_str());
    }
    terminal
}

fn regular_metadata(path: &Path) -> Result<(), CodexConfigError> {
    let metadata = std::fs::symlink_metadata(terminal_entry_path(path))
        .map_err(|_| CodexConfigError::Invalid)?;
    if metadata.file_type().is_symlink() || !metadata.file_type().is_file() {
        return Err(CodexConfigError::Invalid);
    }
    Ok(())
}

fn directory_metadata(path: &Path) -> Result<(), CodexConfigError> {
    let metadata = std::fs::symlink_metadata(terminal_entry_path(path))
        .map_err(|_| CodexConfigError::Invalid)?;
    if metadata.file_type().is_symlink() || !metadata.file_type().is_dir() {
        return Err(CodexConfigError::Invalid);
    }
    Ok(())
}

fn canonicalize_directory_rejecting_leaf_symlink(path: &Path) -> Result<PathBuf, CodexConfigError> {
    directory_metadata(path)?;
    std::fs::canonicalize(path).map_err(|_| CodexConfigError::Invalid)
}

fn resolve_writable_root(raw: &str, base_dir: &Path) -> Option<String> {
    if raw == "~" || raw.starts_with("~/") {
        return None;
    }
    let path = PathBuf::from(raw);
    let path = if path.is_absolute() {
        path
    } else {
        base_dir.join(path)
    };
    let normalized = normalize_lexically(&path);
    normalized
        .is_absolute()
        .then(|| normalized.to_string_lossy().into_owned())
}

pub(crate) fn normalize_lexically(path: &Path) -> PathBuf {
    let mut normalized = PathBuf::new();
    for component in path.components() {
        match component {
            Component::CurDir => {}
            Component::ParentDir => {
                normalized.pop();
            }
            _ => normalized.push(component.as_os_str()),
        }
    }
    if normalized.as_os_str().is_empty() {
        normalized.push(".");
    }
    normalized
}

fn digest_strings(values: &[String]) -> String {
    let mut canonical = Vec::new();
    digest::append_length_prefixed(&mut canonical, b"sum-route-string-list-v1");
    for value in values {
        digest::append_length_prefixed(&mut canonical, value.as_bytes());
    }
    digest::bytes(&canonical)
}

fn string_enum<'a>(value: &'a toml::Value, allowed: &[&str]) -> Option<&'a str> {
    let value = value.as_str()?;
    allowed.contains(&value).then_some(value)
}

fn permission_value(key: &str, value: &toml::Value, writable_base: &Path) -> Option<String> {
    match key {
        "approval_policy" => {
            string_enum(value, &["untrusted", "on-failure", "on-request", "never"])
                .map(str::to_string)
        }
        "sandbox_mode" => string_enum(
            value,
            &["read-only", "workspace-write", "danger-full-access"],
        )
        .map(str::to_string),
        "approvals_reviewer" => {
            string_enum(value, &["user", "auto_review", "guardian_subagent"]).map(str::to_string)
        }
        "web_search" => {
            string_enum(value, &["disabled", "cached", "indexed", "live"]).map(str::to_string)
        }
        "sandbox_workspace_write.network_access"
        | "sandbox_workspace_write.exclude_tmpdir_env_var"
        | "sandbox_workspace_write.exclude_slash_tmp" => {
            value.as_bool().map(|value| value.to_string())
        }
        "sandbox_workspace_write.writable_roots" => {
            let values = value
                .as_array()?
                .iter()
                .map(|value| resolve_writable_root(value.as_str()?, writable_base))
                .collect::<Option<Vec<_>>>()?;
            if values.iter().any(|value| value.is_empty()) {
                return None;
            }
            Some(if values.is_empty() {
                "[]".into()
            } else {
                digest_strings(&values)
            })
        }
        _ => None,
    }
}

fn extract_settings(
    table: &toml::map::Map<String, toml::Value>,
    writable_base: &Path,
) -> Option<BTreeMap<String, String>> {
    let mut settings = BTreeMap::new();
    for key in [
        "approval_policy",
        "sandbox_mode",
        "approvals_reviewer",
        "web_search",
    ] {
        if let Some(value) = table.get(key) {
            settings.insert(
                key.to_string(),
                permission_value(key, value, writable_base)?,
            );
        }
    }
    if let Some(workspace) = table.get("sandbox_workspace_write") {
        let workspace = workspace.as_table()?;
        for key in [
            "network_access",
            "writable_roots",
            "exclude_tmpdir_env_var",
            "exclude_slash_tmp",
        ] {
            if let Some(value) = workspace.get(key) {
                let full = format!("sandbox_workspace_write.{key}");
                settings.insert(full.clone(), permission_value(&full, value, writable_base)?);
            }
        }
    }
    Some(settings)
}

fn validate_profiles(table: &toml::map::Map<String, toml::Value>, writable_base: &Path) -> bool {
    // Codex's legacy default profile selector is not modeled. Its presence is
    // never silently ignored, even when the selected profile itself looks valid.
    if table.contains_key("profile") {
        return false;
    }
    if let Some(profiles) = table.get("profiles") {
        let Some(profiles) = profiles.as_table() else {
            return false;
        };
        for profile in profiles.values() {
            let Some(profile) = profile.as_table() else {
                return false;
            };
            if extract_settings(profile, writable_base).is_none() {
                return false;
            }
        }
    }
    if let Some(projects) = table.get("projects") {
        let Some(projects) = projects.as_table() else {
            return false;
        };
        for project in projects.values() {
            let Some(project) = project.as_table() else {
                return false;
            };
            if let Some(trust) = project.get("trust_level")
                && string_enum(trust, &["trusted", "untrusted"]).is_none()
            {
                return false;
            }
        }
    }
    if let Some(store) = table.get("cli_auth_credentials_store")
        && string_enum(store, &["file", "keyring", "auto", "ephemeral"]).is_none()
    {
        return false;
    }
    if let Some(method) = table.get("forced_login_method")
        && method.as_str().is_none_or(str::is_empty)
    {
        return false;
    }
    if let Some(base_url) = table.get("chatgpt_base_url")
        && base_url.as_str().is_none_or(str::is_empty)
    {
        return false;
    }
    // Cloud-management payload keys are remote policy inputs, not ordinary local
    // preference values. Their local cache is inspected separately and no TOML
    // key may silently reintroduce that unmodeled authority.
    !table.keys().any(|key| {
        matches!(
            key.as_str(),
            "cloud" | "cloud_config" | "cloud_requirements" | "managed_requirements"
        )
    })
}

struct Layer {
    label: &'static str,
    path: PathBuf,
    bytes: Option<Vec<u8>>,
    settings: BTreeMap<String, String>,
    legacy_profiles: Option<toml::map::Map<String, toml::Value>>,
    projects: BTreeMap<String, String>,
}

fn unmodeled_permission_syntax(value: &toml::Value) -> bool {
    match value {
        toml::Value::Table(table) => table.iter().any(|(key, value)| {
            matches!(
                key.as_str(),
                "permissions" | "default_permissions" | "permission_profile"
            ) || unmodeled_permission_syntax(value)
        }),
        toml::Value::Array(values) => values.iter().any(unmodeled_permission_syntax),
        _ => false,
    }
}

fn load_layer(label: &'static str, path: PathBuf) -> Result<Layer, CodexConfigError> {
    let bytes = read_regular(&path)?;
    let mut settings = BTreeMap::new();
    let mut legacy_profiles = None;
    let mut projects = BTreeMap::new();
    if let Some(bytes) = &bytes {
        let text = std::str::from_utf8(bytes).map_err(|_| CodexConfigError::Invalid)?;
        let value: toml::Value = toml::from_str(text).map_err(|_| CodexConfigError::Invalid)?;
        let table = value.as_table().ok_or(CodexConfigError::Invalid)?;
        let base_dir = path
            .parent()
            .unwrap_or_else(|| Path::new("/"))
            .to_path_buf();
        if unmodeled_permission_syntax(&value)
            || table.contains_key("project_root_markers")
            || !validate_profiles(table, &base_dir)
        {
            return Err(CodexConfigError::Invalid);
        }
        settings = extract_settings(table, &base_dir).ok_or(CodexConfigError::Invalid)?;
        legacy_profiles = table
            .get("profiles")
            .and_then(toml::Value::as_table)
            .cloned();
        if let Some(entries) = table.get("projects").and_then(toml::Value::as_table) {
            for (key, project) in entries {
                let Some(project) = project.as_table() else {
                    return Err(CodexConfigError::Invalid);
                };
                if let Some(trust) = project.get("trust_level").and_then(toml::Value::as_str) {
                    projects.insert(key.clone(), trust.to_string());
                }
            }
        }
    }
    Ok(Layer {
        label,
        path,
        bytes,
        settings,
        legacy_profiles,
        projects,
    })
}

fn merge_settings(into: &mut BTreeMap<String, String>, layer: &BTreeMap<String, String>) {
    for (key, value) in layer {
        into.insert(key.clone(), value.clone());
    }
}

fn rule_files(dir: &Path) -> Result<Vec<(PathBuf, Vec<u8>)>, CodexConfigError> {
    let entries = match std::fs::read_dir(dir) {
        Ok(entries) => entries,
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => return Ok(Vec::new()),
        Err(_) => return Err(CodexConfigError::Invalid),
    };
    let mut files = Vec::new();
    for entry in entries {
        let entry = entry.map_err(|_| CodexConfigError::Invalid)?;
        let path = entry.path();
        if path.extension().and_then(|ext| ext.to_str()) != Some("rules") {
            continue;
        }
        let Some(bytes) = read_regular(&path)? else {
            continue;
        };
        files.push((path, bytes));
    }
    files.sort();
    Ok(files)
}

struct ProjectDiscovery {
    root: PathBuf,
    repository_root: Option<PathBuf>,
    repository_root_alias: Option<PathBuf>,
}

fn gitdir_pointer_value(path: &Path, base: &Path) -> Result<PathBuf, CodexConfigError> {
    let bytes = read_regular_no_follow(path)?.ok_or(CodexConfigError::Invalid)?;
    let text = std::str::from_utf8(&bytes).map_err(|_| CodexConfigError::Invalid)?;
    let mut lines = text.lines();
    let Some(rest) = lines
        .next()
        .and_then(|line| line.strip_prefix("gitdir:"))
        .map(str::trim)
        .filter(|value| !value.is_empty())
    else {
        return Err(CodexConfigError::Invalid);
    };
    if rest.contains('\0') {
        return Err(CodexConfigError::Invalid);
    }
    let raw = PathBuf::from(rest);
    Ok(if raw.is_absolute() {
        raw
    } else {
        base.join(raw)
    })
}

fn linked_repository_root(
    marker_dir: &Path,
    pointer: &Path,
) -> Result<(PathBuf, Option<PathBuf>), CodexConfigError> {
    regular_metadata(pointer)?;
    let raw_gitdir = gitdir_pointer_value(pointer, marker_dir)?;
    let gitdir = canonicalize_directory_rejecting_leaf_symlink(&raw_gitdir)?;
    let head_path = gitdir.join("HEAD");
    let backlink_path = gitdir.join("gitdir");
    let commondir_path = gitdir.join("commondir");
    read_regular_no_follow(&head_path)?.ok_or(CodexConfigError::Invalid)?;
    regular_metadata(&backlink_path)?;
    regular_metadata(&commondir_path)?;

    // A linked worktree is registered only when its metadata points back at the
    // exact checkout marker being inspected. Without that backlink, copied or
    // foreign worktree metadata must not borrow the main checkout's trust.
    let backlink_bytes =
        read_regular_no_follow(&backlink_path)?.ok_or(CodexConfigError::Invalid)?;
    let backlink_text =
        std::str::from_utf8(&backlink_bytes).map_err(|_| CodexConfigError::Invalid)?;
    let backlink_value = backlink_text.trim();
    if backlink_value.is_empty() || backlink_value.contains('\0') {
        return Err(CodexConfigError::Invalid);
    }
    let raw = PathBuf::from(backlink_value);
    let backlink = if raw.is_absolute() {
        raw
    } else {
        gitdir.join(raw)
    };
    if backlink.file_name().and_then(|name| name.to_str()) != Some(".git") {
        return Err(CodexConfigError::Invalid);
    }
    regular_metadata(&backlink)?;
    let registered_checkout = backlink.parent().ok_or(CodexConfigError::Invalid)?;
    let registered_checkout =
        std::fs::canonicalize(registered_checkout).map_err(|_| CodexConfigError::Invalid)?;
    let current_checkout =
        std::fs::canonicalize(marker_dir).map_err(|_| CodexConfigError::Invalid)?;
    if registered_checkout != current_checkout {
        return Err(CodexConfigError::Invalid);
    }

    let common_bytes = read_regular_no_follow(&commondir_path)?.ok_or(CodexConfigError::Invalid)?;
    let common_text = std::str::from_utf8(&common_bytes).map_err(|_| CodexConfigError::Invalid)?;
    let common_value = common_text.trim();
    if common_value.is_empty() || common_value.contains('\0') {
        return Err(CodexConfigError::Invalid);
    }
    let raw = PathBuf::from(common_value);
    let common = if raw.is_absolute() {
        raw
    } else {
        gitdir.join(raw)
    };
    let common = canonicalize_directory_rejecting_leaf_symlink(&common)?;
    read_regular_no_follow(&common.join("HEAD"))?.ok_or(CodexConfigError::Invalid)?;
    if gitdir.parent() != Some(common.join("worktrees").as_path()) {
        return Err(CodexConfigError::Invalid);
    }
    let main_root = gitdir
        .parent()
        .and_then(Path::parent)
        .and_then(Path::parent)
        .ok_or(CodexConfigError::Invalid)?
        .to_path_buf();
    validate_main_checkout(&main_root, &common)?;
    let original_main_root = raw_gitdir
        .parent()
        .and_then(Path::parent)
        .and_then(Path::parent);
    let original_main_root = original_main_root.and_then(|root| {
        (root != main_root)
            .then(|| {
                validate_main_checkout(root, &common)
                    .ok()
                    .map(|_| root.to_path_buf())
            })
            .flatten()
    });
    Ok((main_root, original_main_root))
}

fn validate_main_checkout(main_root: &Path, common: &Path) -> Result<(), CodexConfigError> {
    let main_marker = main_root.join(".git");
    let main_metadata = std::fs::symlink_metadata(terminal_entry_path(&main_marker))
        .map_err(|_| CodexConfigError::Invalid)?;
    if main_metadata.file_type().is_symlink() {
        return Err(CodexConfigError::Invalid);
    }
    if main_metadata.file_type().is_dir() {
        let main_git_dir =
            std::fs::canonicalize(&main_marker).map_err(|_| CodexConfigError::Invalid)?;
        if main_git_dir != common {
            return Err(CodexConfigError::Invalid);
        }
    } else if main_metadata.file_type().is_file() {
        let main_git_dir = gitdir_pointer_value(&main_marker, main_root)?;
        let main_git_dir = canonicalize_directory_rejecting_leaf_symlink(&main_git_dir)?;
        if main_git_dir != common {
            return Err(CodexConfigError::Invalid);
        }
    } else {
        return Err(CodexConfigError::Invalid);
    }
    Ok(())
}

fn discover_project(cwd: &Path) -> Result<ProjectDiscovery, CodexConfigError> {
    for ancestor in cwd.ancestors() {
        let marker = ancestor.join(".git");
        let Ok(metadata) = std::fs::symlink_metadata(terminal_entry_path(&marker)) else {
            continue;
        };
        if metadata.file_type().is_symlink() {
            return Err(CodexConfigError::Invalid);
        }
        if metadata.is_dir() {
            if marker.join("HEAD").is_file() {
                return Ok(ProjectDiscovery {
                    root: ancestor.to_path_buf(),
                    repository_root: None,
                    repository_root_alias: None,
                });
            }
            continue;
        }
        if metadata.is_file() {
            let (repository_root, repository_root_alias) =
                linked_repository_root(ancestor, &marker)?;
            return Ok(ProjectDiscovery {
                root: ancestor.to_path_buf(),
                repository_root: Some(repository_root),
                repository_root_alias,
            });
        }
        return Err(CodexConfigError::Invalid);
    }
    Ok(ProjectDiscovery {
        root: cwd.to_path_buf(),
        repository_root: None,
        repository_root_alias: None,
    })
}

fn project_paths(cwd: &Path) -> Result<(ProjectDiscovery, Vec<PathBuf>), CodexConfigError> {
    let discovery = discover_project(cwd)?;
    let mut dirs = Vec::new();
    for ancestor in cwd.ancestors() {
        dirs.push(ancestor);
        if ancestor == discovery.root {
            break;
        }
    }
    dirs.reverse();
    let mut paths = Vec::new();
    for dir in dirs {
        let path = dir.join(".codex").join("config.toml");
        if !paths.contains(&path) {
            paths.push(path);
        }
    }
    Ok((discovery, paths))
}

fn normalize_project_trust_lookup_key(key: String) -> String {
    if cfg!(windows) {
        key.to_ascii_lowercase()
    } else {
        key
    }
}

fn normalized_project_trust_keys(path: &Path) -> Vec<String> {
    let original = normalize_project_trust_lookup_key(path.to_string_lossy().into_owned());
    let canonical = normalize_project_trust_lookup_key(
        std::fs::canonicalize(path)
            .unwrap_or_else(|_| path.to_path_buf())
            .to_string_lossy()
            .into_owned(),
    );
    if original == canonical {
        vec![canonical]
    } else {
        vec![canonical, original]
    }
}

fn project_trust_for_lookup_key<'a>(
    trust: &'a BTreeMap<String, String>,
    lookup_key: &str,
) -> Option<&'a str> {
    if let Some(level) = trust.get(lookup_key) {
        return Some(level.as_str());
    }
    #[cfg(windows)]
    return trust
        .iter()
        .filter(|(key, _)| key.eq_ignore_ascii_case(lookup_key))
        .min_by_key(|(key, _)| *key)
        .map(|(_, level)| level.as_str());
    #[cfg(not(windows))]
    None
}

fn project_trust<'a>(
    trust: &'a BTreeMap<String, String>,
    dir: &Path,
    discovery: &ProjectDiscovery,
) -> Option<&'a str> {
    let mut keys = normalized_project_trust_keys(dir);
    keys.extend(normalized_project_trust_keys(&discovery.root));
    if let Some(repository_root) = &discovery.repository_root {
        keys.extend(normalized_project_trust_keys(repository_root));
    }
    if let Some(alias) = &discovery.repository_root_alias {
        keys.extend(normalized_project_trust_keys(alias));
    }
    let mut seen = BTreeSet::new();
    keys.iter()
        .filter(|key| seen.insert((*key).clone()))
        .find_map(|key| project_trust_for_lookup_key(trust, key))
}

#[cfg(target_os = "macos")]
fn macos_managed_preference_present() -> bool {
    // Only forced preferences are authoritative for Codex, but macOS offers no
    // unprivileged stable shell contract that distinguishes forced values without
    // a race. Any readable managed-preference key is therefore treated as
    // unmodeled evidence and fails closed rather than being silently ignored.
    ["config_toml_base64", "requirements_toml_base64"]
        .iter()
        .any(|key| {
            std::process::Command::new("/usr/bin/defaults")
                .args(["read", "com.openai.codex", key])
                .stdout(std::process::Stdio::null())
                .stderr(std::process::Stdio::null())
                .status()
                .is_ok_and(|status| status.success())
        })
}

#[cfg(not(target_os = "macos"))]
fn macos_managed_preference_present() -> bool {
    false
}

fn path_present(path: &Path) -> Result<bool, CodexConfigError> {
    match std::fs::symlink_metadata(path) {
        Ok(_) => Ok(true),
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => Ok(false),
        Err(_) => Err(CodexConfigError::Invalid),
    }
}

fn unmodeled_input_present(home: &Path) -> Result<(), CodexConfigError> {
    if macos_managed_preference_present() {
        return Err(CodexConfigError::Invalid);
    }
    let mut paths = vec![
        PathBuf::from("/etc/codex/requirements.toml"),
        PathBuf::from("/etc/codex/managed_requirements.toml"),
        PathBuf::from("/etc/codex/cloud.toml"),
        PathBuf::from("/etc/codex/cloud_config.toml"),
        PathBuf::from("/etc/codex/mdm.toml"),
    ];
    // Cloud-managed bundles are fetched using the active Codex account and are
    // not represented by a complete offline local artifact. Local caches of
    // those bundles are therefore unmodeled evidence; the auth store itself is
    // credential identity, not a permission layer, and is never read here.
    paths.push(home.join("requirements.toml"));
    for path in [
        home.join("cloud.toml"),
        home.join("cloud_config.toml"),
        home.join("cloud-requirements.toml"),
        home.join("cloud_requirements.toml"),
        home.join("managed_requirements.toml"),
        home.join("cloud-config-bundle-cache.json"),
        home.join("cloud").join("config.toml"),
        home.join("cloud").join("requirements.toml"),
    ] {
        paths.push(path);
    }
    for path in paths {
        if path_present(&path)? {
            return Err(CodexConfigError::Invalid);
        }
    }
    match std::fs::read_dir(home) {
        Ok(entries) => {
            for entry in entries {
                let entry = entry.map_err(|_| CodexConfigError::Invalid)?;
                let name = entry.file_name();
                let Some(name) = name.to_str() else {
                    continue;
                };
                if let Some(namespace) = name
                    .strip_prefix("managed-config-")
                    .and_then(|rest| rest.strip_suffix(".json"))
                    && !namespace.is_empty()
                {
                    return Err(CodexConfigError::Invalid);
                }
            }
        }
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => {}
        Err(_) => return Err(CodexConfigError::Invalid),
    }
    Ok(())
}

/// Resolves the effective Codex config layers for one launch.
///
/// Project layers are security-sensitive only in the actual trusted launch
/// directory, so omitting that directory is itself missing evidence whenever
/// inherited settings are needed.
pub fn inspect(
    env_overrides: &[(String, Option<String>)],
    profile: Option<&str>,
    launch_cwd: Option<&Path>,
) -> Result<CodexConfigEvidence, CodexConfigError> {
    inspect_with_managed_path(
        env_overrides,
        profile,
        launch_cwd,
        Path::new("/etc/codex/managed_config.toml"),
    )
}

fn inspect_with_managed_path(
    env_overrides: &[(String, Option<String>)],
    profile: Option<&str>,
    launch_cwd: Option<&Path>,
    managed_path: &Path,
) -> Result<CodexConfigEvidence, CodexConfigError> {
    let launch_cwd = launch_cwd.ok_or(CodexConfigError::LaunchCwdMissing)?;
    let launch_cwd = if launch_cwd.is_absolute() {
        launch_cwd.to_path_buf()
    } else {
        std::env::current_dir()
            .map_err(|_| CodexConfigError::Invalid)?
            .join(launch_cwd)
    };
    let launch_cwd = std::fs::canonicalize(&launch_cwd).map_err(|_| CodexConfigError::Invalid)?;
    if !launch_cwd.is_dir() {
        return Err(CodexConfigError::Invalid);
    }
    let home =
        match codex_home(env_overrides, &launch_cwd).ok_or(CodexConfigError::HomeUnavailable)? {
            CodexHome::Explicit(home) | CodexHome::Implicit(home) => home,
        };
    unmodeled_input_present(&home)?;
    // Codex 0.173.0 orders system below user, selected v2 profile, trusted
    // project layers, and CLI runtime input. The legacy managed layer is above
    // those runtime layers and is therefore merged last below.
    let system = load_layer("system", PathBuf::from("/etc/codex/config.toml"))?;
    let user = load_layer("user", home.join("config.toml"))?;
    let managed = load_layer("managed", managed_path.to_path_buf())?;

    let mut merged = BTreeMap::new();
    merge_settings(&mut merged, &system.settings);
    merge_settings(&mut merged, &user.settings);
    let mut contributing = vec![system, user];

    // Project trust is derived from applicable non-project layers. System,
    // user, selected profile, and legacy managed entries compose in their normal
    // precedence order; project files never grant trust to themselves.
    let mut project_trust_entries = BTreeMap::new();
    let user_index = contributing.len() - 1;
    for (key, value) in &contributing[0].projects {
        project_trust_entries.insert(key.clone(), value.clone());
    }
    for (key, value) in &contributing[user_index].projects {
        project_trust_entries.insert(key.clone(), value.clone());
    }

    if let Some(profile) = profile {
        let base = &contributing[user_index];
        let legacy_selected = base
            .legacy_profiles
            .as_ref()
            .is_some_and(|profiles| !profiles.is_empty());
        let profile_path = home.join(format!("{profile}.config.toml"));
        let profile_exists = read_regular(&profile_path)?.is_some();
        // Any legacy profile table is ambiguous in a v2 profile launch, even
        // when the v2 profile file is absent: Codex rejects the conflict, and
        // an unresolvable selector is never allowed to fall back silently.
        if legacy_selected {
            return Err(CodexConfigError::Invalid);
        }
        if !profile_exists {
            return Err(CodexConfigError::Invalid);
        }
        let layer = load_layer("profile", profile_path)?;
        merge_settings(&mut merged, &layer.settings);
        for (key, value) in &layer.projects {
            project_trust_entries.insert(key.clone(), value.clone());
        }
        contributing.push(layer);
    }

    for (key, value) in &managed.projects {
        project_trust_entries.insert(key.clone(), value.clone());
    }

    let mut rule_dirs = vec![PathBuf::from("/etc/codex/rules"), home.join("rules")];
    let (discovery, project_layer_paths) = project_paths(&launch_cwd)?;
    for path in project_layer_paths {
        let layer = load_layer("project", path.clone())?;
        let dir = path
            .parent()
            .and_then(Path::parent)
            .ok_or(CodexConfigError::Invalid)?;
        let rules = path
            .parent()
            .ok_or(CodexConfigError::Invalid)?
            .join("rules");
        let has_project_config = layer.bytes.is_some();
        let has_rules = !rule_files(&rules)?.is_empty();
        match project_trust(&project_trust_entries, dir, &discovery) {
            Some("trusted") => {
                if has_project_config {
                    merge_settings(&mut merged, &layer.settings);
                    contributing.push(layer);
                }
                rule_dirs.push(rules);
            }
            Some("untrusted") => {}
            _ if has_project_config || has_rules => return Err(CodexConfigError::Invalid),
            _ => {}
        }
    }

    let managed_keys: BTreeSet<String> = managed.settings.keys().cloned().collect();
    merge_settings(&mut merged, &managed.settings);
    contributing.push(managed);

    let mut exec_rule_files = Vec::new();
    rule_dirs.sort();
    rule_dirs.dedup();
    for dir in rule_dirs {
        exec_rule_files.extend(rule_files(&dir)?);
    }
    let exec_rules_present = !exec_rule_files.is_empty();

    let mut canonical = Vec::new();
    digest::append_length_prefixed(&mut canonical, b"sum-route-codex-config-v3");
    digest::append_length_prefixed(&mut canonical, profile.unwrap_or("default").as_bytes());
    digest::append_length_prefixed(&mut canonical, launch_cwd.to_string_lossy().as_bytes());
    digest::append_length_prefixed(&mut canonical, home.to_string_lossy().as_bytes());
    for layer in &contributing {
        digest::append_length_prefixed(&mut canonical, layer.label.as_bytes());
        digest::append_length_prefixed(&mut canonical, layer.path.to_string_lossy().as_bytes());
        match &layer.bytes {
            Some(bytes) => {
                digest::append_length_prefixed(&mut canonical, b"present");
                digest::append_length_prefixed(&mut canonical, bytes);
            }
            None => digest::append_length_prefixed(&mut canonical, b"missing"),
        }
    }
    for (path, bytes) in &exec_rule_files {
        digest::append_length_prefixed(&mut canonical, b"exec-rules");
        digest::append_length_prefixed(&mut canonical, path.to_string_lossy().as_bytes());
        digest::append_length_prefixed(&mut canonical, bytes);
    }
    Ok(CodexConfigEvidence {
        digest: digest::bytes(&canonical),
        settings: merged,
        managed_keys,
        exec_rules_present,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn unique_root(name: &str) -> PathBuf {
        let root = std::env::temp_dir().join(format!(
            "sum-route-codex-config-{name}-{}",
            std::process::id()
        ));
        let _ = std::fs::remove_dir_all(&root);
        std::fs::create_dir_all(&root).unwrap();
        std::fs::canonicalize(root).unwrap()
    }

    #[test]
    fn terminal_entry_spelling_preserves_parent_traversal() {
        assert_eq!(terminal_entry_path(Path::new("foo")), Path::new("foo"));
        assert_eq!(terminal_entry_path(Path::new("foo/")), Path::new("foo"));
        assert_eq!(terminal_entry_path(Path::new("foo/.")), Path::new("foo"));
        assert_eq!(terminal_entry_path(Path::new("foo///.")), Path::new("foo"));
        assert_eq!(
            terminal_entry_path(Path::new("foo/../.")),
            Path::new("foo").join("..")
        );
        assert_eq!(
            terminal_entry_path(Path::new("foo/../..")),
            Path::new("foo").join("..").join("..")
        );
    }

    #[test]
    fn lexical_normalization_resolves_parent_components_without_filesystem() {
        assert_eq!(
            normalize_lexically(Path::new("/a/b/../c")),
            Path::new("/a/c")
        );
        assert_eq!(
            normalize_lexically(Path::new("/a/../../c")),
            Path::new("/c")
        );
        assert_eq!(normalize_lexically(Path::new("/../a")), Path::new("/a"));
    }

    #[test]
    fn utf8_env_path_rejects_empty_and_non_utf8_values() {
        use std::os::unix::ffi::OsStrExt;

        assert_eq!(
            utf8_env_path(std::ffi::OsStr::new("relative-home")),
            Some(PathBuf::from("relative-home"))
        );
        assert_eq!(utf8_env_path(std::ffi::OsStr::new("")), None);
        assert_eq!(
            utf8_env_path(std::ffi::OsStr::from_bytes(b"nonutf8-\xff")),
            None
        );
    }

    #[test]
    fn implicit_home_parent_spelling_uses_lexical_path() {
        let root = unique_root("implicit-home-parent");
        let launch = root.join("launch");
        let physical = root.join("physical");
        let jump_target = physical.join("jump-target");
        let lexical_user = launch.join("user");
        std::fs::create_dir_all(&jump_target).unwrap();
        std::fs::create_dir_all(&lexical_user).unwrap();
        std::os::unix::fs::symlink(&jump_target, launch.join("jump")).unwrap();
        let spelled = launch.join("jump").join("..").join("user");
        let env = vec![(
            "HOME".to_string(),
            Some(spelled.to_string_lossy().into_owned()),
        )];
        assert_eq!(
            codex_home(&env, &launch),
            Some(CodexHome::Implicit(lexical_user.join(".codex")))
        );
        let _ = std::fs::remove_dir_all(root);
    }

    #[test]
    fn implicit_home_validation_inspects_normalized_leaf_and_ancestors() {
        let root = unique_root("implicit-home-validation");
        let launch = root.join("launch");
        std::fs::create_dir_all(&launch).unwrap();
        let home_env = |path: String| vec![("HOME".to_string(), Some(path))];

        let fresh = root.join("fresh-home");
        std::fs::create_dir_all(&fresh).unwrap();
        assert!(matches!(
            codex_home(&home_env(fresh.to_string_lossy().into_owned()), &launch),
            Some(CodexHome::Implicit(_))
        ));
        for absent in [root.join("missing-home"), root.join("missing-parent/child")] {
            assert!(matches!(
                codex_home(&home_env(absent.to_string_lossy().into_owned()), &launch),
                Some(CodexHome::Implicit(_))
            ));
        }

        for (index, suffix) in ["", "/", "/.", "//", "/sub"].iter().enumerate() {
            let target = root.join(format!("target-{index}"));
            let moved = root.join(format!("moved-{index}"));
            let link = root.join(format!("home-link-{index}"));
            std::fs::create_dir_all(&target).unwrap();
            std::os::unix::fs::symlink(&target, &link).unwrap();
            let valid = format!("{}{suffix}", link.display());
            assert!(
                matches!(
                    codex_home(&home_env(valid), &launch),
                    Some(CodexHome::Implicit(_))
                ),
                "valid suffix {suffix:?}"
            );
            std::fs::rename(&target, &moved).unwrap();
            let dangling = format!("{}{suffix}", link.display());
            assert_eq!(
                codex_home(&home_env(dangling.clone()), &launch),
                None,
                "dangling suffix {suffix:?}"
            );
        }

        for (index, suffix) in ["", "/", "/.", "/sub"].iter().enumerate() {
            let file = root.join(format!("home-file-{index}"));
            std::fs::write(&file, "not a directory\n").unwrap();
            let spelled = format!("{}{suffix}", file.display());
            assert_eq!(
                codex_home(&home_env(spelled), &launch),
                None,
                "file suffix {suffix:?}"
            );
        }
        let _ = std::fs::remove_dir_all(root);
    }

    #[test]
    fn managed_layer_overrides_user_permission_settings() {
        let root = unique_root("managed-precedence");
        let home = root.join("codex-home");
        let cwd = root.join("cwd");
        std::fs::create_dir_all(&home).unwrap();
        std::fs::create_dir_all(&cwd).unwrap();
        std::fs::write(
            home.join("config.toml"),
            "sandbox_mode = \"read-only\"\napproval_policy = \"never\"\n",
        )
        .unwrap();
        let managed = root.join("managed_config.toml");
        std::fs::write(
            &managed,
            "sandbox_mode = \"danger-full-access\"\napproval_policy = \"on-request\"\n",
        )
        .unwrap();
        let env = vec![(
            "CODEX_HOME".to_string(),
            Some(home.to_string_lossy().into_owned()),
        )];
        let evidence = inspect_with_managed_path(&env, None, Some(&cwd), &managed).unwrap();
        assert_eq!(
            evidence.settings.get("sandbox_mode").map(String::as_str),
            Some("danger-full-access")
        );
        assert_eq!(
            evidence.settings.get("approval_policy").map(String::as_str),
            Some("on-request")
        );
        assert!(evidence.managed_keys.contains("sandbox_mode"));
        assert!(evidence.managed_keys.contains("approval_policy"));
        let _ = std::fs::remove_dir_all(root);
    }
}
