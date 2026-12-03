//! Bounded Codex configuration evidence for permission-affecting settings.
//!
//! This module inspects the same file classes Codex documents for local config
//! layering, but only after the caller supplies the trusted launch working
//! directory. It never guesses project trust or echoes configuration values.

use std::collections::BTreeMap;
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

fn absolute_env_path(value: Option<&String>) -> Option<PathBuf> {
    let path = PathBuf::from(value?);
    path.is_absolute().then_some(path)
}

fn codex_home(env_overrides: &[(String, Option<String>)]) -> Option<PathBuf> {
    if let Some(value) = override_value(env_overrides, "CODEX_HOME") {
        return absolute_env_path(value.as_ref());
    }
    if let Some(path) = std::env::var_os("CODEX_HOME")
        .map(PathBuf::from)
        .filter(|path| path.is_absolute())
    {
        return Some(path);
    }
    if let Some(value) = override_value(env_overrides, "HOME") {
        return absolute_env_path(value.as_ref()).map(|home| home.join(".codex"));
    }
    std::env::var_os("HOME")
        .map(PathBuf::from)
        .filter(|path| path.is_absolute())
        .map(|home| home.join(".codex"))
}

fn read_regular(path: &Path) -> Result<Option<Vec<u8>>, CodexConfigError> {
    let mut options = OpenOptions::new();
    options.read(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        options.custom_flags(libc::O_NONBLOCK | libc::O_NOCTTY);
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

fn lexical_normalize(path: &Path) -> PathBuf {
    let mut normalized = PathBuf::new();
    for component in path.components() {
        match component {
            Component::CurDir => {}
            Component::ParentDir => {
                normalized.pop();
            }
            other => normalized.push(other.as_os_str()),
        }
    }
    normalized
}

fn resolve_config_path(raw: &str, base_dir: &Path, home: Option<&Path>) -> Option<String> {
    let path = if let Some(rest) = raw.strip_prefix("~/") {
        home?.join(rest)
    } else {
        let path = PathBuf::from(raw);
        if path.is_absolute() {
            path
        } else {
            base_dir.join(path)
        }
    };
    let normalized = lexical_normalize(&path);
    normalized
        .is_absolute()
        .then(|| normalized.to_string_lossy().into_owned())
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

fn permission_value(
    key: &str,
    value: &toml::Value,
    base_dir: &Path,
    home: Option<&Path>,
) -> Option<String> {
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
                .map(|value| resolve_config_path(value.as_str()?, base_dir, home))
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
    base_dir: &Path,
    home: Option<&Path>,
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
                permission_value(key, value, base_dir, home)?,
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
                settings.insert(
                    full.clone(),
                    permission_value(&full, value, base_dir, home)?,
                );
            }
        }
    }
    Some(settings)
}

fn validate_profiles(
    table: &toml::map::Map<String, toml::Value>,
    base_dir: &Path,
    home: Option<&Path>,
) -> bool {
    if let Some(profile) = table.get("profile")
        && !profile.is_str()
    {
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
            if extract_settings(profile, base_dir, home).is_none() {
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
    true
}

struct Layer {
    label: &'static str,
    path: PathBuf,
    bytes: Option<Vec<u8>>,
    settings: BTreeMap<String, String>,
    legacy_profiles: Option<toml::map::Map<String, toml::Value>>,
    legacy_profile_selector: Option<String>,
    projects: BTreeMap<String, String>,
}

fn load_layer(
    label: &'static str,
    path: PathBuf,
    home: Option<&Path>,
) -> Result<Layer, CodexConfigError> {
    let bytes = read_regular(&path)?;
    let mut settings = BTreeMap::new();
    let mut legacy_profiles = None;
    let mut legacy_profile_selector = None;
    let mut projects = BTreeMap::new();
    if let Some(bytes) = &bytes {
        let text = std::str::from_utf8(bytes).map_err(|_| CodexConfigError::Invalid)?;
        let value: toml::Value = toml::from_str(text).map_err(|_| CodexConfigError::Invalid)?;
        let table = value.as_table().ok_or(CodexConfigError::Invalid)?;
        let base_dir = path.parent().unwrap_or_else(|| Path::new("/"));
        if !validate_profiles(table, base_dir, home) {
            return Err(CodexConfigError::Invalid);
        }
        settings = extract_settings(table, base_dir, home).ok_or(CodexConfigError::Invalid)?;
        legacy_profiles = table
            .get("profiles")
            .and_then(toml::Value::as_table)
            .cloned();
        legacy_profile_selector = table
            .get("profile")
            .and_then(toml::Value::as_str)
            .map(str::to_string);
        if let Some(entries) = table.get("projects").and_then(toml::Value::as_table) {
            for (key, project) in entries {
                let Some(project) = project.as_table() else {
                    return Err(CodexConfigError::Invalid);
                };
                if let Some(trust) = project.get("trust_level").and_then(toml::Value::as_str) {
                    let path = resolve_config_path(key, base_dir, home)
                        .ok_or(CodexConfigError::Invalid)?;
                    let canonical =
                        std::fs::canonicalize(&path).unwrap_or_else(|_| PathBuf::from(&path));
                    projects.insert(canonical.to_string_lossy().into_owned(), trust.to_string());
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
        legacy_profile_selector,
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

fn project_paths(cwd: &Path) -> Result<Vec<PathBuf>, CodexConfigError> {
    let cwd = std::fs::canonicalize(cwd).map_err(|_| CodexConfigError::Invalid)?;
    let project_root = cwd
        .ancestors()
        .find(|ancestor| ancestor.join(".git").exists())
        .unwrap_or(&cwd);
    let mut dirs = Vec::new();
    for ancestor in cwd.ancestors() {
        dirs.push(ancestor);
        if ancestor == project_root {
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
    Ok(paths)
}

fn project_trust<'a>(trust: &'a BTreeMap<String, String>, dir: &Path) -> Option<&'a str> {
    for ancestor in dir.ancestors() {
        if let Some(level) = trust.get(&ancestor.to_string_lossy().into_owned()) {
            return Some(level.as_str());
        }
    }
    None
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
    let home = codex_home(env_overrides).ok_or(CodexConfigError::HomeUnavailable)?;
    let launch_cwd = launch_cwd.ok_or(CodexConfigError::LaunchCwdMissing)?;
    let launch_cwd = std::fs::canonicalize(launch_cwd).map_err(|_| CodexConfigError::Invalid)?;
    let home_for_values = if let Some(value) = override_value(env_overrides, "HOME") {
        absolute_env_path(value.as_ref())
    } else {
        std::env::var_os("HOME")
            .map(PathBuf::from)
            .filter(|path| path.is_absolute())
    };

    let layers = vec![
        load_layer(
            "system",
            PathBuf::from("/etc/codex/config.toml"),
            home_for_values.as_deref(),
        )?,
        load_layer(
            "managed",
            PathBuf::from("/etc/codex/managed_config.toml"),
            home_for_values.as_deref(),
        )?,
    ];
    let user = load_layer("user", home.join("config.toml"), home_for_values.as_deref())?;

    let mut merged = BTreeMap::new();
    for layer in &layers {
        merge_settings(&mut merged, &layer.settings);
    }
    merge_settings(&mut merged, &user.settings);
    let mut project_trust_entries = BTreeMap::new();
    for layer in &layers {
        for (key, value) in &layer.projects {
            project_trust_entries.insert(key.clone(), value.clone());
        }
    }
    for (key, value) in &user.projects {
        project_trust_entries.insert(key.clone(), value.clone());
    }
    let mut contributing = layers;
    contributing.push(user);

    if let Some(profile) = profile {
        let base = contributing
            .iter()
            .find(|layer| layer.label == "user")
            .expect("user layer is always loaded");
        let legacy_selected = base.legacy_profile_selector.as_deref() == Some(profile)
            || base
                .legacy_profiles
                .as_ref()
                .is_some_and(|profiles| profiles.contains_key(profile));
        let profile_path = home.join(format!("{profile}.config.toml"));
        let profile_exists = read_regular(&profile_path)?.is_some();
        if profile_exists && legacy_selected {
            return Err(CodexConfigError::Invalid);
        }
        if profile_exists {
            let layer = load_layer("profile", profile_path, home_for_values.as_deref())?;
            merge_settings(&mut merged, &layer.settings);
            contributing.push(layer);
        } else if let Some(profiles) = &base.legacy_profiles
            && let Some(selected) = profiles.get(profile).and_then(toml::Value::as_table)
        {
            let legacy = extract_settings(selected, &home, home_for_values.as_deref())
                .ok_or(CodexConfigError::Invalid)?;
            merge_settings(&mut merged, &legacy);
            // The base user layer already carries these bytes in the digest.
        } else {
            return Err(CodexConfigError::Invalid);
        }
    }

    let mut rule_dirs = vec![PathBuf::from("/etc/codex/rules"), home.join("rules")];
    for path in project_paths(&launch_cwd)? {
        let layer = load_layer("project", path.clone(), home_for_values.as_deref())?;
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
        match project_trust(&project_trust_entries, dir) {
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

    let mut exec_rule_files = Vec::new();
    rule_dirs.sort();
    rule_dirs.dedup();
    for dir in rule_dirs {
        exec_rule_files.extend(rule_files(&dir)?);
    }
    let exec_rules_present = !exec_rule_files.is_empty();

    let mut canonical = Vec::new();
    digest::append_length_prefixed(&mut canonical, b"sum-route-codex-config-v2");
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
        exec_rules_present,
    })
}
