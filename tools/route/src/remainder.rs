//! Remainder allowance evidence ingestion and conservative applicability.
//!
//! The adapter consumes Remainder's tagged JSON v2 envelope and legacy embedded
//! v1 observations. It never reads provider credentials, never treats collection
//! errors as quota truth, and keeps provider/account evidence separate from the
//! launch context approved for a template.

use std::collections::{BTreeMap, BTreeSet};
use std::fs::OpenOptions;
use std::io::Read;
use std::path::Path;
use std::process::{Command, Stdio};
use std::sync::mpsc;
use std::thread;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use serde::de::{self, MapAccess, SeqAccess, Visitor};
use serde::{Deserialize, Deserializer, Serialize};
use serde_json::{Number, Value};

use crate::digest;

pub const MAX_EVIDENCE_BYTES: usize = 2 * 1024 * 1024;
pub const INVOKE_TIMEOUT: Duration = Duration::from_secs(10);
/// A captured observation may be replayed only while it still represents the
/// current launch environment. Live collection requests a fresher snapshot.
pub const REPLAY_MAX_AGE_SECONDS: i64 = 300;

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Observation {
    pub schema_version: String,
    pub provider: String,
    pub profile: String,
    pub account: AccountIdentity,
    pub source: SourceIdentity,
    pub observed_at: String,
    #[serde(default)]
    pub source_at: Option<String>,
    pub freshness: String,
    pub outcome: String,
    #[serde(default, deserialize_with = "null_default")]
    pub windows: Vec<Window>,
    #[serde(default, deserialize_with = "null_default")]
    pub failures: Vec<Failure>,
    /// Real JSON v2 metadata attached by envelope index. The embedded v1
    /// observation remains authoritative for values, timestamps, and outcome.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub observation_metadata: Option<ObservationMetadata>,
    /// Internal live-collection provenance. This Rust-only field is never
    /// deserialized from producer-controlled evidence.
    #[serde(skip)]
    pub collection_context: Option<String>,
    #[serde(skip)]
    pub reconciliation_disputed: bool,
    #[serde(flatten)]
    pub extra: BTreeMap<String, Value>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct AccountIdentity {
    #[serde(default)]
    pub last_observed: String,
    #[serde(default)]
    pub binding: String,
    #[serde(skip)]
    pub disputed: bool,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SourceIdentity {
    #[serde(default)]
    pub kind: String,
    #[serde(default)]
    pub name: String,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Window {
    pub id: String,
    #[serde(default)]
    pub scope: String,
    #[serde(default)]
    pub unit: String,
    #[serde(default, deserialize_with = "null_default")]
    pub limits: Vec<Limit>,
    #[serde(default)]
    pub pace: Option<Value>,
    #[serde(default)]
    pub metadata: Option<Value>,
    #[serde(skip)]
    pub demonstrated_semantics: BTreeSet<(String, String)>,
    #[serde(skip)]
    pub demonstrated_applicability_copies: Vec<WindowApplicabilityCopy>,
    #[serde(flatten)]
    pub extra: BTreeMap<String, Value>,
}

#[derive(Debug, Clone, PartialEq)]
pub struct WindowApplicabilityCopy {
    pub scope: String,
    pub unit: String,
    pub applicability: Option<Applicability>,
    pub account_execution_unknown: bool,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Limit {
    pub id: String,
    pub field: String,
    pub state: String,
    #[serde(default)]
    pub amount: Option<Number>,
    #[serde(default)]
    pub reset_at: Option<String>,
    #[serde(default)]
    pub duration: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Failure {
    pub scope: String,
    pub message: String,
    #[serde(default)]
    pub retry_at: Option<String>,
    #[serde(default)]
    pub retry_after: Option<String>,
    #[serde(default)]
    pub kind: Option<String>,
    #[serde(flatten)]
    pub extra: BTreeMap<String, Value>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct SourceBinding {
    #[serde(default)]
    pub status: String,
    #[serde(default)]
    pub reference: Option<String>,
    #[serde(skip)]
    pub disputed: bool,
    #[serde(flatten)]
    pub extra: BTreeMap<String, Value>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Applicability {
    #[serde(default)]
    pub kind: String,
    #[serde(default)]
    pub subject: Option<String>,
    #[serde(default)]
    pub execution: String,
    #[serde(skip)]
    pub present: bool,
    #[serde(flatten)]
    pub extra: BTreeMap<String, Value>,
}

fn deserialize_applicability_presence<'de, D>(deserializer: D) -> Result<Applicability, D::Error>
where
    D: serde::Deserializer<'de>,
{
    let mut applicability = Applicability::deserialize(deserializer)?;
    applicability.present = true;
    Ok(applicability)
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Pool {
    #[serde(default)]
    pub status: String,
    #[serde(default)]
    pub id: Option<String>,
    #[serde(default, deserialize_with = "null_default")]
    pub jointly_limits: Vec<String>,
    #[serde(skip)]
    pub demonstrated_ids: BTreeSet<String>,
    #[serde(skip)]
    pub disputed: bool,
    #[serde(flatten)]
    pub extra: BTreeMap<String, Value>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ProviderIdentifier {
    pub field: String,
    pub value: String,
    #[serde(flatten)]
    pub extra: BTreeMap<String, Value>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct WindowMetadata {
    #[serde(default, deserialize_with = "null_default")]
    pub source_identifiers: Vec<String>,
    #[serde(default)]
    pub provider_identifier: Option<String>,
    #[serde(default, deserialize_with = "null_default")]
    pub provider_identifiers: Vec<ProviderIdentifier>,
    #[serde(default)]
    pub category: String,
    #[serde(default, deserialize_with = "deserialize_applicability_presence")]
    pub applicability: Applicability,
    #[serde(default)]
    pub pool: Pool,
    #[serde(skip)]
    pub demonstrated_applicabilities: Vec<Applicability>,
    #[serde(skip)]
    pub disputed: bool,
    #[serde(flatten)]
    pub extra: BTreeMap<String, Value>,
}

impl Default for WindowMetadata {
    fn default() -> Self {
        Self {
            source_identifiers: Vec::new(),
            provider_identifier: None,
            provider_identifiers: Vec::new(),
            category: "unknown".into(),
            applicability: Applicability::default(),
            pool: Pool::default(),
            demonstrated_applicabilities: Vec::new(),
            disputed: false,
            extra: BTreeMap::new(),
        }
    }
}

impl Default for Applicability {
    fn default() -> Self {
        Self {
            kind: "unknown".into(),
            subject: None,
            execution: "unknown".into(),
            present: false,
            extra: BTreeMap::new(),
        }
    }
}

impl Default for Pool {
    fn default() -> Self {
        Self {
            status: "unknown".into(),
            id: None,
            jointly_limits: Vec::new(),
            demonstrated_ids: BTreeSet::new(),
            disputed: false,
            extra: BTreeMap::new(),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AvailabilityControls {
    #[serde(default, deserialize_with = "null_default")]
    pub source_identifiers: Vec<String>,
    #[serde(default)]
    pub applicability: Applicability,
    #[serde(default = "unknown_control")]
    pub credits_has_credits: String,
    #[serde(default = "unknown_control")]
    pub credits_unlimited: String,
    #[serde(default = "unknown_control")]
    pub spend_control_reached: String,
    #[serde(default = "unknown_control")]
    pub rate_limit_allowed: String,
    #[serde(default = "unknown_control")]
    pub rate_limit_limit_reached: String,
    #[serde(default)]
    pub rate_limit_reached_type: Option<String>,
    #[serde(default = "unknown_control")]
    pub extra_usage_enabled: String,
    #[serde(default = "unknown_control")]
    pub spend_cap_status: String,
    #[serde(flatten)]
    pub extra: BTreeMap<String, Value>,
}

fn unknown_control() -> String {
    "unknown".into()
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ObservationMetadata {
    pub provider: String,
    pub profile: String,
    pub observed_at: String,
    #[serde(default)]
    pub source_binding: SourceBinding,
    #[serde(default, deserialize_with = "null_default")]
    pub windows: BTreeMap<String, WindowMetadata>,
    #[serde(default)]
    pub availability_controls: Option<AvailabilityControls>,
    #[serde(flatten)]
    pub extra: BTreeMap<String, Value>,
}

impl Default for SourceBinding {
    fn default() -> Self {
        Self {
            status: "unknown".into(),
            reference: None,
            disputed: false,
            extra: BTreeMap::new(),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct EvidenceDiagnostic {
    pub category: String,
    pub origin: String,
    #[serde(default)]
    pub scope: Option<String>,
    #[serde(default)]
    pub provider: Option<String>,
    #[serde(default)]
    pub profile: Option<String>,
    #[serde(default)]
    pub failure_kind: Option<String>,
    #[serde(default)]
    pub retry_at: Option<String>,
    #[serde(default)]
    pub provider_retry_at: Option<String>,
    pub message: String,
    #[serde(skip)]
    pub collection_context: Option<String>,
    #[serde(flatten)]
    pub extra: BTreeMap<String, Value>,
}

#[derive(Debug, Deserialize)]
struct Envelope {
    schema_version: String,
    outcome: String,
    #[serde(default, deserialize_with = "null_default")]
    observations: Vec<Observation>,
    #[serde(default, deserialize_with = "null_default")]
    observation_metadata: Vec<ObservationMetadata>,
    #[serde(default, deserialize_with = "null_default")]
    diagnostics: Vec<EvidenceDiagnostic>,
}

fn null_default<'de, D, T>(deserializer: D) -> Result<T, D::Error>
where
    D: Deserializer<'de>,
    T: Deserialize<'de> + Default,
{
    Ok(Option::<T>::deserialize(deserializer)?.unwrap_or_default())
}

#[derive(Debug, Clone, Default, PartialEq)]
pub struct EvidenceSet {
    pub observations: Vec<Observation>,
    /// Bounded non-secret diagnostic labels for audit output.
    pub diagnostics: Vec<String>,
    /// Typed non-secret producer diagnostics; messages are retained inside the
    /// process for debugging but never copied raw into routing decisions.
    pub typed_diagnostics: Vec<EvidenceDiagnostic>,
    pub envelope_outcome: Option<String>,
    /// Producer outcome scoped to `provider\0profile`; the key never carries secret values.
    pub scoped_outcomes: BTreeMap<String, String>,
    /// Live producer outcome scoped to `provider\0profile\0collection-context`.
    /// Exact collection-context outcomes never leak across credential homes.
    pub scoped_context_outcomes: BTreeMap<String, String>,
    /// Exact live refresh scopes that did not prove a fresh verified account.
    /// This account-only verdict must not alter independent allowance evidence.
    pub scoped_account_failures: BTreeSet<String>,
    /// Exact live refresh scopes attempted by this routing decision. Once a live
    /// refresh was attempted, pre-refresh captured account evidence cannot substitute
    /// for that exact current-account scope.
    pub attempted_live_scopes: BTreeSet<String>,
}

pub fn scoped_outcome_key(provider: &str, profile: &str) -> String {
    format!("{provider}\0{profile}")
}

fn scoped_context_outcome_key(provider: &str, profile: &str, context: &str) -> String {
    format!("{}\0{}", scoped_outcome_key(provider, profile), context)
}

fn insert_scoped_outcome(outcomes: &mut BTreeMap<String, String>, key: String, outcome: &str) {
    if outcomes.get(&key).map(String::as_str) != Some("unavailable") {
        outcomes.insert(key, outcome.to_string());
    }
}

impl EvidenceSet {
    pub fn parse(bytes: &[u8], label: &str) -> Self {
        let mut set = EvidenceSet::default();
        if bytes.len() > MAX_EVIDENCE_BYTES {
            set.diagnostics.push(format!("{label}:evidence-oversized"));
            return set;
        }
        let value: Value = match serde_json::from_slice::<StrictJson>(bytes) {
            Ok(strict) => strict.0,
            Err(_) => {
                set.diagnostics.push(format!("{label}:evidence-malformed"));
                return set;
            }
        };
        let Some(object) = value.as_object() else {
            set.diagnostics.push(format!("{label}:evidence-malformed"));
            return set;
        };
        if object.contains_key("observations") || object.contains_key("diagnostics") {
            if object.get("schema_version").is_some() || object.contains_key("observation_metadata")
            {
                return parse_v2_envelope(value, label);
            }
            // Legacy multi-observation JSON used by pre-v2 callers. Each entry is
            // still validated as a complete embedded v1 observation.
            if let Some(items) = object.get("observations").and_then(Value::as_array) {
                for item in items.iter().cloned() {
                    match parse_observation_value(item) {
                        Ok(observation) => set.observations.push(observation),
                        Err(kind) => set.diagnostics.push(format!("{label}:{kind}")),
                    }
                }
                return set;
            }
        }
        match parse_observation_value(value) {
            Ok(observation) => set.observations.push(observation),
            Err(kind) => set.diagnostics.push(format!("{label}:{kind}")),
        }
        set
    }

    pub fn for_provider<'a>(&'a self, provider: &str) -> Vec<&'a Observation> {
        let mut found: Vec<_> = self
            .observations
            .iter()
            .filter(|observation| observation.provider == provider)
            .collect();
        found.sort_by_key(|observation| {
            std::cmp::Reverse(parse_time_precise(&observation.observed_at).unwrap_or((
                i64::MIN,
                false,
                0,
            )))
        });
        found
    }

    pub fn provider_diagnostics<'a>(
        &'a self,
        provider: &str,
        profile: &str,
    ) -> Vec<&'a EvidenceDiagnostic> {
        self.typed_diagnostics
            .iter()
            .filter(|diagnostic| {
                diagnostic.provider.as_deref().is_none_or(|p| p == provider)
                    && diagnostic.profile.as_deref().is_none_or(|p| p == profile)
            })
            .collect()
    }

    fn provider_diagnostics_for_launch<'a>(
        &'a self,
        provider: &str,
        profile: &str,
        collection_context: Option<&str>,
        unscoped_allowed: bool,
    ) -> Vec<&'a EvidenceDiagnostic> {
        self.provider_diagnostics(provider, profile)
            .into_iter()
            .filter(
                |diagnostic| match diagnostic.collection_context.as_deref() {
                    Some(observed) => Some(observed) == collection_context,
                    None => unscoped_allowed,
                },
            )
            .collect()
    }
}

fn parse_v2_envelope(value: Value, label: &str) -> EvidenceSet {
    let mut set = EvidenceSet::default();
    let envelope: Envelope = match serde_json::from_value(value) {
        Ok(envelope) => envelope,
        Err(_) => {
            set.diagnostics.push(format!("{label}:evidence-malformed"));
            return set;
        }
    };
    if envelope.schema_version != "v2" {
        set.diagnostics
            .push(format!("{label}:evidence-unsupported-schema"));
        return set;
    }
    if !matches!(
        envelope.outcome.as_str(),
        "complete" | "partial" | "unavailable"
    ) {
        set.diagnostics.push(format!("{label}:evidence-malformed"));
        return set;
    }
    if !envelope.observations.is_empty()
        && envelope.observation_metadata.len() != envelope.observations.len()
    {
        set.diagnostics
            .push(format!("{label}:evidence-metadata-misaligned"));
        return set;
    }
    for diagnostic in &envelope.diagnostics {
        if diagnostic.category.len() > 128
            || diagnostic.origin.len() > 128
            || diagnostic.message.len() > 4096
            || diagnostic
                .retry_at
                .as_deref()
                .is_some_and(|time| parse_time(time).is_none())
            || diagnostic
                .provider_retry_at
                .as_deref()
                .is_some_and(|time| parse_time(time).is_none())
        {
            set.diagnostics.push(format!("{label}:evidence-malformed"));
            return set;
        }
        set.diagnostics.push(format!(
            "{label}:diagnostic:{}",
            safe_token(&diagnostic.category)
        ));
    }
    set.typed_diagnostics = envelope.diagnostics;
    set.envelope_outcome = Some(envelope.outcome.clone());
    for observation in &envelope.observations {
        insert_scoped_outcome(
            &mut set.scoped_outcomes,
            scoped_outcome_key(&observation.provider, &observation.profile),
            &envelope.outcome,
        );
    }
    for diagnostic in &set.typed_diagnostics {
        if let Some(provider) = diagnostic.provider.as_deref() {
            let profile = diagnostic.profile.as_deref().unwrap_or("default");
            let has_observation = envelope.observations.iter().any(|observation| {
                observation.provider == provider && observation.profile == profile
            });
            let outcome = if !has_observation
                && matches!(
                    diagnostic.category.as_str(),
                    "quota_collection_failure" | "cancellation"
                ) {
                "unavailable"
            } else {
                envelope.outcome.as_str()
            };
            insert_scoped_outcome(
                &mut set.scoped_outcomes,
                scoped_outcome_key(provider, profile),
                outcome,
            );
        }
    }
    let metadata_present = !envelope.observation_metadata.is_empty();
    for (index, mut observation) in envelope.observations.into_iter().enumerate() {
        if observation.observation_metadata.is_some() {
            set.diagnostics.push(format!("{label}:evidence-malformed"));
            continue;
        }
        if observation.schema_version != "v1" {
            set.diagnostics
                .push(format!("{label}:evidence-unsupported-schema"));
            continue;
        }
        if metadata_present {
            let metadata = envelope.observation_metadata[index].clone();
            if metadata.provider != observation.provider
                || metadata.profile != observation.profile
                || metadata.observed_at != observation.observed_at
            {
                set.diagnostics
                    .push(format!("{label}:evidence-metadata-misaligned"));
                continue;
            }
            if !valid_source_binding(&metadata.source_binding) {
                set.diagnostics.push(format!("{label}:evidence-malformed"));
                continue;
            }
            observation.observation_metadata = Some(metadata);
        }
        match validate_observation(observation) {
            Ok(observation) => set.observations.push(observation),
            Err(kind) => set.diagnostics.push(format!("{label}:{kind}")),
        }
    }
    set
}

fn valid_source_binding(binding: &SourceBinding) -> bool {
    match binding.status.as_str() {
        "unknown" => binding.reference.is_none(),
        "established" => binding
            .reference
            .as_deref()
            .is_some_and(valid_source_reference),
        _ => false,
    }
}

fn valid_source_reference(reference: &str) -> bool {
    reference.len() == 69
        && reference.starts_with("sbv1_")
        && reference[5..]
            .chars()
            .all(|c| c.is_ascii_hexdigit() && !c.is_ascii_uppercase())
}

fn safe_token(value: &str) -> String {
    let bounded: String = value
        .chars()
        .filter(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || matches!(c, '_' | '-'))
        .take(64)
        .collect();
    if bounded == value && !bounded.is_empty() {
        bounded
    } else {
        format!(
            "redacted-{}",
            digest::short(&digest::bytes(value.as_bytes()))
        )
    }
}

fn parse_observation_value(value: Value) -> Result<Observation, &'static str> {
    if value
        .as_object()
        .is_some_and(|object| object.contains_key("observation_metadata"))
    {
        return Err("evidence-malformed");
    }
    let observation: Observation =
        serde_json::from_value(value).map_err(|_| "evidence-malformed")?;
    if observation.schema_version != "v1" {
        return Err("evidence-unsupported-schema");
    }
    validate_observation(observation)
}

fn validate_observation(observation: Observation) -> Result<Observation, &'static str> {
    if !matches!(observation.provider.as_str(), "codex" | "grok" | "devin")
        || observation.profile.is_empty()
        || observation.profile.len() > 128
        || observation.observed_at.is_empty()
        || !matches!(
            observation.freshness.as_str(),
            "fresh" | "stale" | "unknown"
        )
        || !matches!(
            observation.outcome.as_str(),
            "complete" | "partial" | "unavailable"
        )
        || !matches!(
            observation.account.binding.as_str(),
            "verified" | "historical" | "unknown" | "mismatch"
        )
    {
        return Err("evidence-malformed");
    }
    if parse_time(&observation.observed_at).is_none()
        || observation
            .source_at
            .as_deref()
            .is_some_and(|time| parse_time(time).is_none())
    {
        return Err("evidence-malformed");
    }
    let mut windows = BTreeSet::new();
    let mut limits = BTreeSet::new();
    for window in &observation.windows {
        if window.id.is_empty() || window.id.len() > 256 || !windows.insert(window.id.clone()) {
            return Err("evidence-contradictory");
        }
        for limit in &window.limits {
            if limit.id.is_empty()
                || limit.id.len() > 256
                || !limits.insert((window.id.clone(), limit.id.clone()))
            {
                return Err("evidence-contradictory");
            }
            if limit
                .reset_at
                .as_deref()
                .is_some_and(|time| parse_time(time).is_none())
            {
                return Err("evidence-malformed");
            }
            let numeric = limit.amount.as_ref().and_then(Number::as_f64);
            match limit.state.as_str() {
                "defined" | "zero" => {
                    let Some(value) = numeric else {
                        return Err("evidence-contradictory");
                    };
                    if !value.is_finite() || value < 0.0 || (limit.state == "zero" && value != 0.0)
                    {
                        return Err("evidence-contradictory");
                    }
                    if window.unit == "percent"
                        && matches!(limit.field.as_str(), "remaining" | "used")
                        && value > 100.0
                    {
                        return Err("evidence-contradictory");
                    }
                }
                "unknown" | "unlimited" | "not_applicable" => {
                    if limit.amount.is_some() {
                        return Err("evidence-contradictory");
                    }
                }
                _ => return Err("evidence-malformed"),
            }
        }
    }
    if let Some(metadata) = &observation.observation_metadata {
        for (window_id, window_metadata) in &metadata.windows {
            if !observation
                .windows
                .iter()
                .any(|window| &window.id == window_id)
            {
                return Err("evidence-metadata-misaligned");
            }
            if !valid_control_or_unknown(&window_metadata.applicability.execution)
                && !matches!(window_metadata.applicability.execution.as_str(), "unknown")
            {
                return Err("evidence-malformed");
            }
            if !matches!(
                window_metadata.pool.status.as_str(),
                "unknown" | "established"
            ) {
                return Err("evidence-malformed");
            }
        }
        if let Some(controls) = &metadata.availability_controls {
            for state in [
                &controls.credits_has_credits,
                &controls.credits_unlimited,
                &controls.spend_control_reached,
                &controls.rate_limit_allowed,
                &controls.rate_limit_limit_reached,
                &controls.extra_usage_enabled,
                &controls.spend_cap_status,
            ] {
                if !valid_control_or_unknown(state) {
                    return Err("evidence-malformed");
                }
            }
        }
    }
    Ok(observation)
}

fn valid_control_or_unknown(value: &str) -> bool {
    matches!(value, "true" | "false" | "unknown")
}

pub fn read_file(path: &Path) -> Result<EvidenceSet, String> {
    let label = format!(
        "evidence-file:{}",
        digest::short(&digest::bytes(path.display().to_string().as_bytes()))
    );
    let mut options = OpenOptions::new();
    options.read(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        options.custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK | libc::O_NOCTTY);
    }
    let file = options
        .open(path)
        .map_err(|err| format!("{}: {err}", path.display()))?;
    let metadata = file
        .metadata()
        .map_err(|err| format!("{}: {err}", path.display()))?;
    if !metadata.file_type().is_file() {
        return Err(format!("{}: not a regular file", path.display()));
    }
    let mut bytes = Vec::new();
    file.take(MAX_EVIDENCE_BYTES as u64 + 1)
        .read_to_end(&mut bytes)
        .map_err(|err| format!("{}: {err}", path.display()))?;
    Ok(EvidenceSet::parse(&bytes, &label))
}

pub fn merge(sets: impl IntoIterator<Item = EvidenceSet>) -> EvidenceSet {
    let mut merged = EvidenceSet::default();
    for mut set in sets {
        merged.observations.append(&mut set.observations);
        merged.diagnostics.append(&mut set.diagnostics);
        merged.typed_diagnostics.append(&mut set.typed_diagnostics);
        for (scope, outcome) in std::mem::take(&mut set.scoped_outcomes) {
            let replace = outcome == "unavailable" || !merged.scoped_outcomes.contains_key(&scope);
            if replace {
                merged.scoped_outcomes.insert(scope, outcome);
            }
        }
        for (scope, outcome) in std::mem::take(&mut set.scoped_context_outcomes) {
            let replace =
                outcome == "unavailable" || !merged.scoped_context_outcomes.contains_key(&scope);
            if replace {
                merged.scoped_context_outcomes.insert(scope, outcome);
            }
        }
        merged
            .scoped_account_failures
            .append(&mut set.scoped_account_failures);
        merged
            .attempted_live_scopes
            .append(&mut set.attempted_live_scopes);
        if merged.envelope_outcome.is_none() {
            merged.envelope_outcome = set.envelope_outcome;
        } else if set.envelope_outcome.is_some() {
            merged.envelope_outcome = Some("mixed".into());
        }
    }
    merged
}

/// Invoke one bounded one-shot Remainder provider observation.
pub fn invoke(provider: &str, remainder_bin: &Path) -> EvidenceSet {
    invoke_with_context(provider, remainder_bin, "default", &[])
}

fn credential_path_key(key: &str) -> bool {
    matches!(
        key,
        "HOME"
            | "XDG_DATA_HOME"
            | "CODEX_HOME"
            | "GROK_HOME"
            | "GROK_AUTH_JSON"
            | "GROK_AUTH_PATH"
            | "DEVIN_CREDENTIALS"
            | "DEVIN_HOME"
    )
}

pub fn credential_paths_absolute(
    provider: &str,
    credential_env: &[(String, Option<String>)],
) -> bool {
    let launch_bound = credential_context_launch_bound(provider, credential_env);
    let explicit_valid = credential_env
        .iter()
        .filter(|(key, _)| credential_selector(provider, key) && credential_path_key(key))
        .all(|(_key, value)| {
            value.as_ref().is_none_or(|path| {
                (launch_bound && path.is_empty()) || Path::new(path).is_absolute()
            })
        });
    explicit_valid
        && (launch_bound
            || [
                "HOME",
                "XDG_DATA_HOME",
                "CODEX_HOME",
                "GROK_HOME",
                "GROK_AUTH_JSON",
                "GROK_AUTH_PATH",
                "DEVIN_CREDENTIALS",
                "DEVIN_HOME",
            ]
            .into_iter()
            .filter(|key| credential_selector(provider, key))
            .filter(|key| {
                !credential_env
                    .iter()
                    .any(|(override_key, _)| override_key == key)
            })
            .all(|key| {
                std::env::var_os(key)
                    .is_none_or(|path| !path.is_empty() && Path::new(&path).is_absolute())
            }))
}

pub fn invoke_with_context(
    provider: &str,
    remainder_bin: &Path,
    profile: &str,
    credential_env: &[(String, Option<String>)],
) -> EvidenceSet {
    if !matches!(provider, "codex" | "grok" | "devin") {
        return invocation_failure(provider, profile, "invalid-provider", credential_env);
    }
    if !credential_paths_absolute(provider, credential_env) {
        return invocation_failure(
            provider,
            profile,
            "credential-path-relative",
            credential_env,
        );
    }
    match invoke_format(provider, remainder_bin, "json-v2", profile, credential_env) {
        Ok(set) => set,
        Err((2, true)) => {
            match invoke_format(provider, remainder_bin, "json", profile, credential_env) {
                Ok(set) => set,
                Err((fallback, _)) => invocation_failure(
                    provider,
                    profile,
                    &format!("collection-exit-{fallback}"),
                    credential_env,
                ),
            }
        }
        Err((code, _)) => invocation_failure(
            provider,
            profile,
            &format!("collection-exit-{code}"),
            credential_env,
        ),
    }
}

pub const COLLECTION_CONTEXT_KEY: &str = "sum_route_collection_context";

/// Non-secret digest of the exact credential collection context. Values are
/// mixed only into the digest and never exposed in routing output.
pub fn credential_selector(provider: &str, key: &str) -> bool {
    matches!(key, "HOME" | "XDG_DATA_HOME")
        || match provider {
            "codex" => key == "CODEX_HOME",
            "grok" => matches!(
                key,
                "GROK_HOME" | "GROK_AUTH" | "GROK_AUTH_JSON" | "GROK_AUTH_PATH"
            ),
            "devin" => matches!(key, "DEVIN_CREDENTIALS" | "DEVIN_HOME"),
            _ => false,
        }
}

fn canonical_credential_value(key: &str, value: &std::ffi::OsStr) -> String {
    let raw = value.to_string_lossy();
    if matches!(
        key,
        "HOME"
            | "XDG_DATA_HOME"
            | "CODEX_HOME"
            | "GROK_HOME"
            | "GROK_AUTH_PATH"
            | "DEVIN_CREDENTIALS"
            | "DEVIN_HOME"
    ) {
        let path = std::path::Path::new(raw.as_ref());
        if path.is_absolute()
            && let Ok(canonical) = std::fs::canonicalize(path)
        {
            return canonical.to_string_lossy().into_owned();
        }
    }
    raw.into_owned()
}

fn credential_binding<'a>(
    credential_env: &'a [(String, Option<String>)],
    key: &str,
) -> Option<&'a Option<String>> {
    credential_env
        .iter()
        .find(|(name, _)| name == key)
        .map(|(_, value)| value)
}

fn credential_nonempty_absolute(credential_env: &[(String, Option<String>)], key: &str) -> bool {
    credential_binding(credential_env, key)
        .and_then(Option::as_deref)
        .is_some_and(|value| !value.is_empty() && Path::new(value).is_absolute())
}

fn credential_cleared(credential_env: &[(String, Option<String>)], key: &str) -> bool {
    credential_binding(credential_env, key)
        .is_some_and(|value| value.as_deref().is_none_or(str::is_empty))
}

fn credential_explicitly_unset(credential_env: &[(String, Option<String>)], key: &str) -> bool {
    credential_binding(credential_env, key).is_some_and(Option::is_none)
}

/// Resolves the collection profile understood by Remainder. Codex configuration
/// profiles are launch-local permission settings; Remainder's native Codex
/// credential source has only the default collection profile.
pub fn remainder_collection_profile<'a>(
    provider: &str,
    config_profile: Option<&'a str>,
) -> &'a str {
    if provider == "codex" {
        "default"
    } else {
        config_profile.unwrap_or("default")
    }
}

/// Whether the validated launch argv explicitly binds every credential selector
/// that can redirect this provider's account evidence in the HC core launch.
pub fn credential_context_launch_bound(
    provider: &str,
    credential_env: &[(String, Option<String>)],
) -> bool {
    match provider {
        "codex" => {
            credential_nonempty_absolute(credential_env, "CODEX_HOME")
                || (credential_cleared(credential_env, "CODEX_HOME")
                    && credential_nonempty_absolute(credential_env, "HOME"))
        }
        "grok" => {
            // Remainder treats any present GROK_AUTH as unsupported inline
            // authentication and treats empty path variables as terminal errors.
            // Only explicit launch unsets fall through to the next file source.
            if !credential_explicitly_unset(credential_env, "GROK_AUTH") {
                return false;
            }
            if credential_nonempty_absolute(credential_env, "GROK_AUTH_JSON") {
                return true;
            }
            if !credential_explicitly_unset(credential_env, "GROK_AUTH_JSON") {
                return false;
            }
            if credential_nonempty_absolute(credential_env, "GROK_AUTH_PATH") {
                return true;
            }
            if !credential_explicitly_unset(credential_env, "GROK_AUTH_PATH") {
                return false;
            }
            if credential_nonempty_absolute(credential_env, "GROK_HOME") {
                return true;
            }
            credential_explicitly_unset(credential_env, "GROK_HOME")
                && credential_nonempty_absolute(credential_env, "HOME")
        }
        "devin" => {
            if credential_nonempty_absolute(credential_env, "DEVIN_CREDENTIALS") {
                return true;
            }
            if !credential_explicitly_unset(credential_env, "DEVIN_CREDENTIALS") {
                return false;
            }
            // Remainder v0.6.0 does not consume DEVIN_HOME. Because it may
            // redirect a native launch without redirecting collection, no custom
            // DEVIN_HOME form is an exact shared credential binding.
            if !credential_explicitly_unset(credential_env, "DEVIN_HOME") {
                return false;
            }
            credential_nonempty_absolute(credential_env, "XDG_DATA_HOME")
                || (credential_cleared(credential_env, "XDG_DATA_HOME")
                    && credential_nonempty_absolute(credential_env, "HOME"))
        }
        _ => false,
    }
}

fn provider_credential_keys(provider: &str) -> impl Iterator<Item = &'static str> {
    [
        "HOME",
        "XDG_DATA_HOME",
        "CODEX_HOME",
        "GROK_HOME",
        "GROK_AUTH",
        "GROK_AUTH_JSON",
        "GROK_AUTH_PATH",
        "DEVIN_CREDENTIALS",
        "DEVIN_HOME",
    ]
    .into_iter()
    .filter(move |key| credential_selector(provider, key))
}

pub fn collection_context_id(
    provider: &str,
    profile: &str,
    credential_env: &[(String, Option<String>)],
) -> String {
    let launch_bound = credential_context_launch_bound(provider, credential_env);
    let mut parts: Vec<String> = credential_env
        .iter()
        .filter(|(key, _)| credential_selector(provider, key))
        .map(|(key, value)| match value {
            Some(value) => format!(
                "set:{key}={}",
                canonical_credential_value(key, std::ffi::OsStr::new(value))
            ),
            None => format!("unset:{key}"),
        })
        .collect();
    if !launch_bound {
        for key in [
            "HOME",
            "XDG_DATA_HOME",
            "CODEX_HOME",
            "GROK_HOME",
            "GROK_AUTH",
            "GROK_AUTH_JSON",
            "GROK_AUTH_PATH",
            "DEVIN_CREDENTIALS",
            "DEVIN_HOME",
        ] {
            if !credential_selector(provider, key)
                || credential_env
                    .iter()
                    .any(|(override_key, _)| override_key == key)
            {
                continue;
            }
            if let Some(value) = std::env::var_os(key) {
                parts.push(format!(
                    "set:{key}={}",
                    canonical_credential_value(key, &value)
                ));
            }
        }
    }
    parts.sort();
    let mut canonical = Vec::new();
    digest::append_length_prefixed(&mut canonical, b"sum-route-credential-context-v1");
    digest::append_length_prefixed(&mut canonical, provider.as_bytes());
    digest::append_length_prefixed(&mut canonical, profile.as_bytes());
    for part in parts {
        digest::append_length_prefixed(&mut canonical, part.as_bytes());
    }
    format!("ctx:{}", digest::short(&digest::bytes(&canonical)))
}

fn invocation_failure(
    provider: &str,
    profile: &str,
    kind: &str,
    credential_env: &[(String, Option<String>)],
) -> EvidenceSet {
    let context = collection_context_id(provider, profile, credential_env);
    EvidenceSet {
        attempted_live_scopes: BTreeSet::from([scoped_context_outcome_key(
            provider, profile, &context,
        )]),
        scoped_context_outcomes: BTreeMap::from([(
            scoped_context_outcome_key(provider, profile, &context),
            "unavailable".to_string(),
        )]),
        diagnostics: vec![format!("{provider}:{}", safe_token(kind))],
        typed_diagnostics: vec![EvidenceDiagnostic {
            category: "quota_collection_failure".into(),
            origin: "consumer".into(),
            scope: Some("collection".into()),
            provider: Some(provider.into()),
            profile: Some(profile.into()),
            failure_kind: Some("collection".into()),
            retry_at: None,
            provider_retry_at: None,
            message: kind.into(),
            collection_context: Some(context.clone()),
            extra: BTreeMap::new(),
        }],
        ..EvidenceSet::default()
    }
}

fn rejected_format_operand(text: &str) -> Option<&str> {
    let start = text
        .find("unsupported format")
        .map(|index| index + "unsupported format".len())
        .or_else(|| {
            text.find("invalid format")
                .map(|index| index + "invalid format".len())
        })?;
    let rest = text.get(start..)?.trim_start();
    let quoted = rest.strip_prefix('"')?;
    let end = quoted.find('"')?;
    Some(&quoted[..end])
}

fn invoke_format(
    provider: &str,
    bin: &Path,
    format: &str,
    profile: &str,
    credential_env: &[(String, Option<String>)],
) -> Result<EvidenceSet, (i32, bool)> {
    let mut command = Command::new(bin);
    command
        .args([
            "--provider",
            provider,
            "--profile",
            profile,
            "--format",
            format,
            "--cache",
            "auto",
            "--max-age",
            "5s",
            "--freshness",
            "fresh",
        ])
        .envs(
            credential_env
                .iter()
                .filter_map(|(key, value)| value.as_ref().map(|value| (key, value))),
        )
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped());
    for (key, value) in credential_env {
        if value.is_none() {
            command.env_remove(key);
        }
    }
    if credential_context_launch_bound(provider, credential_env) {
        for key in provider_credential_keys(provider) {
            if !credential_env.iter().any(|(bound, _)| bound == key) {
                command.env_remove(key);
            }
        }
    }
    let mut child = command.spawn().map_err(|_| (1, false))?;
    let mut stdout = child
        .stdout
        .take()
        .expect("piped stdout")
        .take(MAX_EVIDENCE_BYTES as u64 + 1);
    let mut stderr = child.stderr.take().expect("piped stderr").take(8192);
    let (out_send, out_recv) = mpsc::channel();
    let (err_send, err_recv) = mpsc::channel();
    thread::spawn(move || {
        let mut bytes = Vec::new();
        let _ = stdout.read_to_end(&mut bytes);
        let _ = out_send.send(bytes);
    });
    thread::spawn(move || {
        let mut bytes = Vec::new();
        let _ = stderr.read_to_end(&mut bytes);
        let _ = err_send.send(bytes);
    });
    let start = Instant::now();
    let status = loop {
        match child.try_wait() {
            Ok(Some(status)) => break Some(status),
            Ok(None) if start.elapsed() < INVOKE_TIMEOUT => {
                thread::sleep(Duration::from_millis(20))
            }
            Ok(None) => {
                let _ = child.kill();
                let _ = child.wait();
                break None;
            }
            Err(_) => break None,
        }
    };
    let Some(status) = status else {
        return Err((124, false));
    };
    let stdout = out_recv
        .recv_timeout(Duration::from_millis(100))
        .unwrap_or_default();
    let stderr = err_recv
        .recv_timeout(Duration::from_millis(100))
        .unwrap_or_default();
    let code = status.code().unwrap_or(1);
    if stdout.len() > MAX_EVIDENCE_BYTES {
        return Err((1, false));
    }
    if !matches!(code, 0..=3 | 130) {
        return Err((code, false));
    }
    if code == 2 && stdout.is_empty() {
        let text = String::from_utf8_lossy(&stderr).to_ascii_lowercase();
        let unsupported_format = rejected_format_operand(&text) == Some("json-v2");
        return Err((2, unsupported_format));
    }
    let mut set = EvidenceSet::parse(&stdout, &format!("remainder:{provider}"));
    let context = collection_context_id(provider, profile, credential_env);
    set.attempted_live_scopes
        .insert(scoped_context_outcome_key(provider, profile, &context));
    let scoped_outcome = set
        .scoped_outcomes
        .get(&scoped_outcome_key(provider, profile))
        .cloned()
        .or_else(|| set.envelope_outcome.clone());
    if let Some(outcome) = scoped_outcome {
        insert_scoped_outcome(
            &mut set.scoped_context_outcomes,
            scoped_context_outcome_key(provider, profile, &context),
            &outcome,
        );
    }
    set.scoped_outcomes.clear();
    for diagnostic in &mut set.typed_diagnostics {
        diagnostic.collection_context = Some(context.clone());
    }
    for observation in &mut set.observations {
        observation.collection_context = Some(context.clone());
    }
    let verified_account = set.observations.iter().any(|observation| {
        observation.provider == provider
            && observation.profile == profile
            && observation.collection_context.as_deref() == Some(context.as_str())
            && observation.outcome == "complete"
            && observation.freshness == "fresh"
            && observation.account.binding == "verified"
            && !observation.account.last_observed.is_empty()
            && !observation.account.disputed
    });
    if !verified_account {
        set.scoped_account_failures
            .insert(scoped_context_outcome_key(provider, profile, &context));
    }
    if set.observations.is_empty()
        && set.typed_diagnostics.is_empty()
        && set.envelope_outcome.as_deref() != Some("unavailable")
    {
        return Err((1, false));
    }
    Ok(set)
}

/// Bounded, operator-authored applicability and context mapping in policy.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct AllowancePolicy {
    #[serde(default)]
    pub provider: Option<String>,
    /// Credential context expected by this approved template. Use `default` for
    /// the harness default, or an exact `sbv1_...` established source binding.
    #[serde(default)]
    pub context: Option<String>,
    #[serde(default)]
    pub product: Option<String>,
    /// Exact Remainder window IDs known by the operator to apply.
    #[serde(default)]
    pub windows: Vec<String>,
    #[serde(default)]
    pub reserve_percent: Option<f64>,
    #[serde(default)]
    pub reserve_amount: Option<f64>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum AllowanceStatus {
    Zero,
    Unknown,
    Unlimited,
    Partial,
    Stale,
    Unavailable,
    Fresh,
    FreshHistoricalBinding,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum AllowanceValue {
    Defined,
    Zero,
    Unlimited,
    Unknown,
    NotApplicable,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AllowanceAssessment {
    pub provider: String,
    /// Collection/freshness axis. Value exhaustion never overwrites it.
    pub status: AllowanceStatus,
    /// Quota-value axis for the selected relevant window evidence.
    pub value: AllowanceValue,
    pub pool_key: Option<String>,
    #[serde(default)]
    pub pool_keys: Vec<String>,
    pub account_binding: String,
    /// Redacted supported account identity, distinct from the binding status word.
    #[serde(default)]
    pub account_identity: Option<String>,
    /// Redacted source identity: an exact opaque sbv1 reference when available,
    /// otherwise only a digest of the local source identity.
    pub source_context: String,
    pub windows: Vec<String>,
    pub unit: Option<String>,
    pub remaining: Option<f64>,
    pub reset_at: Option<String>,
    pub observed_at: Option<String>,
    pub pace: Option<String>,
    pub pace_reserve_percent_points: Option<f64>,
    pub reserve_blocked: bool,
    /// A zero reading from a still-current included window, retained even when
    /// a linked sibling makes the aggregate collection assessment stale.
    #[serde(default)]
    pub current_zero: bool,
    pub applicability: String,
    pub metadata_keys: Vec<String>,
    pub availability_control_keys: Vec<String>,
    pub failures: Vec<String>,
    pub diagnostic_categories: Vec<String>,
    pub retry_at: Option<String>,
    pub provider_retry_at: Option<String>,
}

pub fn assess(
    evidence: &EvidenceSet,
    harness: &str,
    policy: Option<&AllowancePolicy>,
    role: &str,
    require: &BTreeSet<String>,
) -> AllowanceAssessment {
    assess_for_launch(evidence, harness, policy, role, require, (&[], None, None))
}

pub fn assess_for_launch(
    evidence: &EvidenceSet,
    harness: &str,
    policy: Option<&AllowancePolicy>,
    role: &str,
    require: &BTreeSet<String>,
    launch_context: (&[String], Option<&str>, Option<&str>),
) -> AllowanceAssessment {
    assess_at(
        evidence,
        harness,
        policy,
        role,
        require,
        launch_context,
        unix_now(),
    )
}

type ReadingSignature = (String, Option<u64>, Option<String>, Option<String>);

fn canonical_observation_key(observation: &Observation) -> String {
    serde_json::to_string(observation).unwrap_or_default()
}

fn canonical_window_key(window: &Window) -> String {
    serde_json::to_string(window).unwrap_or_default()
}

fn window_reading_signature(window: &Window) -> Vec<ReadingSignature> {
    let reset = resolved_reset_at(window);
    let readings: BTreeSet<_> = window
        .limits
        .iter()
        .filter(|limit| limit.field == "remaining")
        .map(|limit| {
            (
                limit.state.clone(),
                limit
                    .amount
                    .as_ref()
                    .and_then(Number::as_f64)
                    .map(f64::to_bits),
                reset.clone().or_else(|| limit.reset_at.clone()),
                limit.duration.clone(),
            )
        })
        .collect();
    readings.into_iter().collect()
}

fn reconcile_optional_json(
    values: impl IntoIterator<Item = Option<Value>>,
) -> (Option<Value>, bool) {
    let mut informative = Vec::new();
    for value in values.into_iter().flatten() {
        if uninformative_json(&value) || informative.contains(&value) {
            continue;
        }
        informative.push(value);
    }
    if informative.len() > 1 {
        (None, true)
    } else {
        (informative.pop(), false)
    }
}

fn reconcile_window_copies(copies: &[(&Window, Option<Applicability>, bool)]) -> Window {
    let mut ordered = copies.to_vec();
    ordered.sort_by_key(|(window, _, _)| canonical_window_key(window));
    let mut merged = ordered[0].0.clone();
    merged.demonstrated_semantics = ordered
        .iter()
        .map(|(window, _, _)| (window.scope.clone(), window.unit.clone()))
        .collect();
    merged.demonstrated_applicability_copies = ordered
        .iter()
        .map(
            |(window, applicability, account_execution_unknown)| WindowApplicabilityCopy {
                scope: window.scope.clone(),
                unit: window.unit.clone(),
                applicability: applicability.clone(),
                account_execution_unknown: *account_execution_unknown,
            },
        )
        .collect();
    let scope_values_differ = ordered
        .iter()
        .any(|(window, _, _)| window.scope != merged.scope);
    let unit_values_differ = ordered
        .iter()
        .any(|(window, _, _)| window.unit != merged.unit);
    let (reconciled_scope, scope_disputed) =
        reconcile_informative(ordered.iter().map(|(window, _, _)| window.scope.clone()));
    let (reconciled_unit, unit_disputed) =
        reconcile_informative(ordered.iter().map(|(window, _, _)| window.unit.clone()));
    if scope_values_differ {
        merged.scope = reconciled_scope.unwrap_or_else(|| "unknown".into());
    }
    if unit_values_differ {
        merged.unit = reconciled_unit.unwrap_or_else(|| "unknown".into());
    }
    let signatures: BTreeSet<_> = ordered
        .iter()
        .map(|(window, _, _)| window_reading_signature(window))
        .collect();
    let resets: BTreeSet<_> = ordered
        .iter()
        .map(|(window, _, _)| resolved_reset_at(window))
        .collect();
    let (pace, _) =
        reconcile_optional_json(ordered.iter().map(|(window, _, _)| window.pace.clone()));
    let (embedded_metadata, _) =
        reconcile_optional_json(ordered.iter().map(|(window, _, _)| window.metadata.clone()));
    let extra = merge_extra_fields(ordered.iter().map(|(window, _, _)| &window.extra));
    if !scope_disputed && !unit_disputed && resets.len() == 1 && signatures.len() == 1 {
        merged.pace = pace;
        merged.metadata = embedded_metadata;
        merged.extra = extra;
        return merged;
    }

    merged.limits = vec![Limit {
        id: "reconciled-remaining".into(),
        field: "remaining".into(),
        state: "unknown".into(),
        amount: None,
        reset_at: None,
        duration: None,
    }];
    if scope_disputed {
        merged.scope = "unknown".into();
    }
    if unit_disputed {
        merged.unit = "unknown".into();
    }
    merged.pace = pace;
    merged.metadata = embedded_metadata;
    merged.extra = extra;
    merged
}

fn original_applicability_evidence(
    observation: &Observation,
    window_id: &str,
) -> (Option<Applicability>, bool) {
    let Some(metadata) = observation
        .observation_metadata
        .as_ref()
        .and_then(|metadata| metadata.windows.get(window_id))
    else {
        return (None, false);
    };
    let applicability = &metadata.applicability;
    (
        carries_explicit_typed_applicability(applicability).then(|| applicability.clone()),
        applicability.present
            && applicability.kind == "account"
            && applicability.subject.as_deref().is_none_or(uninformative)
            && uninformative(&applicability.execution),
    )
}

fn reconcile_windows(observations: &[&Observation]) -> Vec<Window> {
    let ids: BTreeSet<_> = observations
        .iter()
        .flat_map(|observation| observation.windows.iter().map(|window| window.id.as_str()))
        .collect();
    ids.into_iter()
        .map(|id| {
            let copies: Vec<_> = observations
                .iter()
                .filter_map(|observation| {
                    observation
                        .windows
                        .iter()
                        .find(|window| window.id == id)
                        .map(|window| {
                            let (applicability, account_execution_unknown) =
                                original_applicability_evidence(observation, id);
                            (window, applicability, account_execution_unknown)
                        })
                })
                .collect();
            reconcile_window_copies(&copies)
        })
        .collect()
}

fn uninformative(value: &str) -> bool {
    value.is_empty() || value == "unknown"
}

fn reconcile_informative(values: impl IntoIterator<Item = String>) -> (Option<String>, bool) {
    let informative: BTreeSet<_> = values
        .into_iter()
        .filter(|value| !uninformative(value))
        .collect();
    if informative.len() > 1 {
        (None, true)
    } else {
        (informative.into_iter().next(), false)
    }
}

fn merge_applicability_fields<'a>(
    kinds: impl IntoIterator<Item = String>,
    subjects: impl IntoIterator<Item = Option<String>>,
    executions: impl IntoIterator<Item = String>,
    extras: impl IntoIterator<Item = &'a BTreeMap<String, Value>>,
) -> (Applicability, bool) {
    let (kind, kind_disputed) = reconcile_informative(kinds);
    let (subject, subject_disputed) = reconcile_informative(
        subjects
            .into_iter()
            .flatten()
            .filter(|value| !uninformative(value)),
    );
    let (execution, execution_disputed) = reconcile_informative(executions);
    let extra = merge_extra_fields(extras);
    (
        Applicability {
            kind: kind.unwrap_or_else(|| "unknown".into()),
            subject,
            execution: execution.unwrap_or_else(|| "unknown".into()),
            present: false,
            extra,
        },
        kind_disputed || subject_disputed || execution_disputed,
    )
}

fn merge_applicability(entries: &[&WindowMetadata]) -> (Applicability, bool) {
    merge_applicability_fields(
        entries
            .iter()
            .map(|metadata| metadata.applicability.kind.clone()),
        entries
            .iter()
            .map(|metadata| metadata.applicability.subject.clone()),
        entries
            .iter()
            .map(|metadata| metadata.applicability.execution.clone()),
        entries.iter().map(|metadata| &metadata.applicability.extra),
    )
}

fn carries_explicit_typed_applicability(applicability: &Applicability) -> bool {
    applicability.present
        && (!matches!(applicability.kind.as_str(), "" | "unknown" | "account")
            || applicability
                .subject
                .as_deref()
                .is_some_and(|subject| !uninformative(subject))
            || !uninformative(&applicability.execution))
}

fn applicability_informative(applicability: &Applicability) -> bool {
    applicability.present && !uninformative(&applicability.execution)
}

fn uninformative_json(value: &Value) -> bool {
    value.is_null() || value.as_str().is_some_and(uninformative)
}

fn merge_extra_fields<'a>(
    entries: impl IntoIterator<Item = &'a BTreeMap<String, Value>>,
) -> BTreeMap<String, Value> {
    let entries: Vec<_> = entries.into_iter().collect();
    let keys: BTreeSet<_> = entries
        .iter()
        .flat_map(|extra| extra.keys().cloned())
        .collect();
    let mut merged = BTreeMap::new();
    for key in keys {
        let mut informative = Vec::new();
        for value in entries.iter().filter_map(|extra| extra.get(&key)) {
            if uninformative_json(value) || informative.iter().any(|existing| existing == value) {
                continue;
            }
            informative.push(value.clone());
        }
        if informative.len() == 1 {
            merged.insert(key, informative.remove(0));
        }
    }
    merged
}

fn merge_window_metadata(
    entries: &[&WindowMetadata],
    demonstrated_copies: usize,
) -> WindowMetadata {
    let mut demonstrated_applicabilities: Vec<_> = entries
        .iter()
        .map(|metadata| metadata.applicability.clone())
        .collect();
    demonstrated_applicabilities.resize(
        demonstrated_copies.max(entries.len()),
        Applicability::default(),
    );
    let informative_entries = entries
        .iter()
        .filter(|metadata| applicability_informative(&metadata.applicability))
        .count();
    let missing_applicability_entries = entries
        .iter()
        .filter(|metadata| !carries_explicit_typed_applicability(&metadata.applicability))
        .count();
    let missing_entries = demonstrated_copies.saturating_sub(entries.len());
    let applicability_omitted =
        informative_entries > 0 && missing_entries + missing_applicability_entries > 0;
    if entries.len() == 1 && !applicability_omitted {
        let mut metadata = entries[0].clone();
        metadata.demonstrated_applicabilities = demonstrated_applicabilities;
        return metadata;
    }
    let source_identifiers: BTreeSet<_> = entries
        .iter()
        .flat_map(|metadata| metadata.source_identifiers.iter().cloned())
        .collect();
    let mut provider_identifier_groups: BTreeMap<(String, String), Vec<&ProviderIdentifier>> =
        BTreeMap::new();
    for identifier in entries
        .iter()
        .flat_map(|metadata| metadata.provider_identifiers.iter())
    {
        provider_identifier_groups
            .entry((identifier.field.clone(), identifier.value.clone()))
            .or_default()
            .push(identifier);
    }
    let mut provider_identifiers = Vec::new();
    for copies in provider_identifier_groups.into_values() {
        let mut identifier = copies[0].clone();
        if copies.len() > 1 {
            identifier.extra = merge_extra_fields(copies.iter().map(|copy| &copy.extra));
        }
        provider_identifiers.push(identifier);
    }
    let (category, category_disputed) =
        reconcile_informative(entries.iter().map(|metadata| metadata.category.clone()));
    let (provider_identifier, provider_identifier_disputed) = reconcile_informative(
        entries
            .iter()
            .filter_map(|metadata| metadata.provider_identifier.clone())
            .filter(|value| !uninformative(value)),
    );
    let (applicability, _) = merge_applicability(entries);
    let established_pools: Vec<_> = entries
        .iter()
        .filter(|metadata| metadata.pool.status == "established")
        .collect();
    let pool_established = !established_pools.is_empty();
    let demonstrated_ids: BTreeSet<_> = established_pools
        .iter()
        .filter_map(|metadata| metadata.pool.id.clone())
        .collect();
    let edge_sets: BTreeSet<_> = established_pools
        .iter()
        .map(|metadata| {
            metadata
                .pool
                .jointly_limits
                .iter()
                .cloned()
                .collect::<BTreeSet<_>>()
        })
        .collect();
    let jointly_limits: BTreeSet<_> = established_pools
        .iter()
        .flat_map(|metadata| metadata.pool.jointly_limits.iter().cloned())
        .collect();
    let pool_disputed = demonstrated_ids.len() > 1 || edge_sets.len() > 1;
    let pool_extra = merge_extra_fields(entries.iter().map(|metadata| &metadata.pool.extra));
    let extra = merge_extra_fields(entries.iter().map(|metadata| &metadata.extra));
    WindowMetadata {
        source_identifiers: source_identifiers.into_iter().collect(),
        provider_identifier,
        provider_identifiers,
        category: category.unwrap_or_else(|| "unknown".into()),
        applicability,
        demonstrated_applicabilities,
        pool: Pool {
            status: if pool_established {
                "established".into()
            } else {
                "unknown".into()
            },
            id: if demonstrated_ids.len() == 1 {
                demonstrated_ids.iter().next().cloned()
            } else {
                None
            },
            jointly_limits: jointly_limits.into_iter().collect(),
            demonstrated_ids,
            disputed: pool_disputed,
            extra: pool_extra,
        },
        disputed: applicability_omitted || category_disputed || provider_identifier_disputed,
        extra,
    }
}

fn merge_availability_controls(
    metadatas: &[&ObservationMetadata],
) -> (Option<AvailabilityControls>, bool) {
    let controls: Vec<_> = metadatas
        .iter()
        .filter_map(|metadata| metadata.availability_controls.as_ref())
        .collect();
    if controls.is_empty() {
        return (None, false);
    }
    if controls.len() == 1 {
        return (Some(controls[0].clone()), false);
    }
    let source_identifiers: BTreeSet<_> = controls
        .iter()
        .flat_map(|controls| controls.source_identifiers.iter().cloned())
        .collect();
    let (applicability, applicability_disputed) = merge_applicability_fields(
        controls
            .iter()
            .map(|controls| controls.applicability.kind.clone()),
        controls
            .iter()
            .map(|controls| controls.applicability.subject.clone()),
        controls
            .iter()
            .map(|controls| controls.applicability.execution.clone()),
        controls
            .iter()
            .map(|controls| &controls.applicability.extra),
    );
    let mut control_disputed = applicability_disputed;
    let mut merge_state = |values: Vec<String>| {
        let (value, disputed) = reconcile_informative(values);
        control_disputed |= disputed;
        value.unwrap_or_else(|| "unknown".into())
    };
    let credits_has_credits = merge_state(
        controls
            .iter()
            .map(|controls| controls.credits_has_credits.clone())
            .collect(),
    );
    let credits_unlimited = merge_state(
        controls
            .iter()
            .map(|controls| controls.credits_unlimited.clone())
            .collect(),
    );
    let spend_control_reached = merge_state(
        controls
            .iter()
            .map(|controls| controls.spend_control_reached.clone())
            .collect(),
    );
    let rate_limit_allowed = merge_state(
        controls
            .iter()
            .map(|controls| controls.rate_limit_allowed.clone())
            .collect(),
    );
    let rate_limit_limit_reached = merge_state(
        controls
            .iter()
            .map(|controls| controls.rate_limit_limit_reached.clone())
            .collect(),
    );
    let extra_usage_enabled = merge_state(
        controls
            .iter()
            .map(|controls| controls.extra_usage_enabled.clone())
            .collect(),
    );
    let spend_cap_status = merge_state(
        controls
            .iter()
            .map(|controls| controls.spend_cap_status.clone())
            .collect(),
    );
    let (rate_limit_reached_type, type_disputed) = reconcile_informative(
        controls
            .iter()
            .filter_map(|controls| controls.rate_limit_reached_type.clone())
            .filter(|value| !uninformative(value)),
    );
    control_disputed |= type_disputed;
    let extra = merge_extra_fields(controls.iter().map(|controls| &controls.extra));
    (
        Some(AvailabilityControls {
            source_identifiers: source_identifiers.into_iter().collect(),
            applicability,
            credits_has_credits,
            credits_unlimited,
            spend_control_reached,
            rate_limit_allowed,
            rate_limit_limit_reached,
            rate_limit_reached_type,
            extra_usage_enabled,
            spend_cap_status,
            extra,
        }),
        control_disputed,
    )
}

fn reconcile_observation_metadata(
    observations: &[&Observation],
    merged: &Observation,
) -> (Option<ObservationMetadata>, bool) {
    let metadata_observations: Vec<_> = observations
        .iter()
        .filter_map(|observation| {
            observation
                .observation_metadata
                .as_ref()
                .map(|metadata| (*observation, metadata))
        })
        .collect();
    let metadatas: Vec<_> = metadata_observations
        .iter()
        .map(|(_, metadata)| *metadata)
        .collect();
    if metadatas.is_empty() {
        return (None, false);
    }
    let mut result = metadatas[0].clone();
    result.provider = merged.provider.clone();
    result.profile = merged.profile.clone();
    result.observed_at = merged.observed_at.clone();
    let mut availability_disputed = false;
    if metadatas.len() > 1 {
        result.source_binding = reconcile_source_binding(&metadatas);
        let (availability_controls, controls_disputed) = merge_availability_controls(&metadatas);
        result.availability_controls = availability_controls;
        availability_disputed = controls_disputed;
        result.extra = merge_extra_fields(metadatas.iter().map(|metadata| &metadata.extra));
    }
    let window_ids: BTreeSet<_> = metadatas
        .iter()
        .flat_map(|metadata| metadata.windows.keys().cloned())
        .collect();
    result.windows = window_ids
        .into_iter()
        .map(|window_id| {
            let copy_count = observations
                .iter()
                .filter(|observation| {
                    observation
                        .windows
                        .iter()
                        .any(|window| window.id == window_id)
                })
                .count();
            let entries: Vec<_> = metadata_observations
                .iter()
                .copied()
                .filter(|(observation, _)| {
                    observation
                        .windows
                        .iter()
                        .any(|window| window.id == window_id)
                })
                .filter_map(|(_, metadata)| metadata.windows.get(&window_id))
                .collect();
            (window_id, merge_window_metadata(&entries, copy_count))
        })
        .collect();
    (Some(result), availability_disputed)
}

fn account_binding_rank(binding: &str) -> u8 {
    match binding {
        "verified" => 3,
        "historical" => 2,
        "unknown" => 1,
        _ => 0,
    }
}

fn reconcile_account_identity(observations: &[&Observation]) -> AccountIdentity {
    let identities: BTreeSet<_> = observations
        .iter()
        .map(|observation| observation.account.last_observed.as_str())
        .filter(|identity| !identity.is_empty())
        .collect();
    if identities.len() > 1 {
        return AccountIdentity {
            last_observed: String::new(),
            binding: "unknown".into(),
            disputed: true,
        };
    }
    let Some(identity) = identities.iter().next() else {
        return AccountIdentity {
            last_observed: String::new(),
            binding: "unknown".into(),
            disputed: false,
        };
    };
    let binding = observations
        .iter()
        .filter(|observation| observation.account.last_observed == *identity)
        .map(|observation| observation.account.binding.as_str())
        .max_by_key(|binding| account_binding_rank(binding))
        .unwrap_or("unknown");
    AccountIdentity {
        last_observed: (*identity).to_string(),
        binding: if account_binding_rank(binding) > 0 {
            binding.into()
        } else {
            "unknown".into()
        },
        disputed: false,
    }
}

fn reconcile_source_identity(observations: &[&Observation]) -> (SourceIdentity, bool) {
    let identities: BTreeSet<_> = observations
        .iter()
        .map(|observation| {
            (
                observation.source.kind.as_str(),
                observation.source.name.as_str(),
            )
        })
        .filter(|(kind, name)| !kind.is_empty() || !name.is_empty())
        .collect();
    if identities.len() > 1 {
        return (
            SourceIdentity {
                kind: String::new(),
                name: String::new(),
            },
            true,
        );
    }
    if let Some((kind, name)) = identities.iter().next() {
        (
            SourceIdentity {
                kind: (*kind).to_string(),
                name: (*name).to_string(),
            },
            false,
        )
    } else {
        (
            SourceIdentity {
                kind: String::new(),
                name: String::new(),
            },
            false,
        )
    }
}

fn reconcile_source_binding(metadatas: &[&ObservationMetadata]) -> SourceBinding {
    let established: Vec<_> = metadatas
        .iter()
        .map(|metadata| &metadata.source_binding)
        .filter(|binding| binding.status == "established")
        .collect();
    if established.is_empty() {
        return SourceBinding::default();
    }
    let references: BTreeSet<_> = established
        .iter()
        .filter_map(|binding| binding.reference.clone())
        .collect();
    let extra = merge_extra_fields(established.iter().map(|binding| &binding.extra));
    if references.len() > 1 {
        return SourceBinding {
            disputed: true,
            ..SourceBinding::default()
        };
    }
    SourceBinding {
        status: "established".into(),
        reference: references.iter().next().cloned(),
        disputed: false,
        extra,
    }
}

fn reconcile_equal_time_observations(observations: &[&Observation]) -> Observation {
    let mut ordered = observations.to_vec();
    ordered.sort_by_key(|observation| canonical_observation_key(observation));
    let mut merged = ordered[0].clone();
    merged.account = reconcile_account_identity(&ordered);
    let (source, source_disputed) = reconcile_source_identity(&ordered);
    merged.source = source;
    merged.source_at = if ordered
        .iter()
        .all(|observation| observation.source_at == merged.source_at)
    {
        merged.source_at.clone()
    } else {
        ordered
            .iter()
            .filter_map(|observation| observation.source_at.as_deref())
            .min_by_key(|source_at| {
                parse_time_precise(source_at).unwrap_or((i64::MAX, true, u32::MAX))
            })
            .map(str::to_string)
    };
    merged.freshness = if ordered
        .iter()
        .all(|observation| observation.freshness == "fresh")
    {
        "fresh".into()
    } else if ordered
        .iter()
        .any(|observation| observation.freshness == "stale")
    {
        "stale".into()
    } else {
        "unknown".into()
    };
    merged.outcome = if ordered
        .iter()
        .any(|observation| observation.outcome == "unavailable")
    {
        "unavailable".into()
    } else if ordered
        .iter()
        .any(|observation| observation.outcome == "partial")
    {
        "partial".into()
    } else {
        "complete".into()
    };
    let mut failures = BTreeMap::new();
    for failure in ordered
        .iter()
        .flat_map(|observation| observation.failures.iter())
    {
        failures.insert(
            serde_json::to_string(failure).unwrap_or_default(),
            failure.clone(),
        );
    }
    merged.failures = failures.into_values().collect();
    merged.collection_context = if ordered
        .iter()
        .all(|observation| observation.collection_context == merged.collection_context)
    {
        merged.collection_context.clone()
    } else {
        None
    };
    let observation_extra =
        merge_extra_fields(ordered.iter().map(|observation| &observation.extra));
    merged.extra = observation_extra;
    merged.windows = reconcile_windows(&ordered);
    let (observation_metadata, metadata_reconciliation_disputed) =
        reconcile_observation_metadata(&ordered, &merged);
    merged.observation_metadata = observation_metadata;
    let metadata_disputed = merged
        .observation_metadata
        .as_ref()
        .is_some_and(|metadata| {
            metadata.source_binding.disputed
                || metadata
                    .windows
                    .values()
                    .any(|window| window.pool.disputed || window.disputed)
        });
    merged.reconciliation_disputed = merged.account.disputed
        || source_disputed
        || metadata_disputed
        || metadata_reconciliation_disputed;
    merged
}

pub fn assess_at(
    evidence: &EvidenceSet,
    harness: &str,
    policy: Option<&AllowancePolicy>,
    role: &str,
    require: &BTreeSet<String>,
    launch_context: (&[String], Option<&str>, Option<&str>),
    now: i64,
) -> AllowanceAssessment {
    let (launch_env_keys, launch_profile, collection_context) = launch_context;
    let provider = policy
        .and_then(|p| p.provider.clone())
        .unwrap_or_else(|| harness.to_string());
    if policy
        .and_then(|policy| policy.provider.as_deref())
        .is_some_and(|mapped| mapped != harness)
    {
        return absent_assessment(
            &provider,
            &EvidenceSet::default(),
            launch_profile.unwrap_or("default"),
            None,
            false,
        );
    }
    let unsupported = !matches!(provider.as_str(), "codex" | "grok" | "devin");
    let observations = if unsupported {
        Vec::new()
    } else {
        evidence
            .for_provider(&provider)
            .into_iter()
            .filter(|observation| {
                template_context_matches(
                    &provider,
                    observation,
                    policy,
                    launch_env_keys,
                    launch_profile,
                    collection_context,
                    false,
                )
            })
            .collect()
    };
    let Some(newest_time) = observations.first().map(|observation| {
        parse_time_precise(&observation.observed_at).unwrap_or((i64::MIN, false, 0))
    }) else {
        return absent_assessment(
            &provider,
            evidence,
            launch_profile.unwrap_or("default"),
            collection_context,
            unscoped_outcome_allowed(&provider, policy, launch_env_keys),
        );
    };
    let newest_observations: Vec<_> = observations
        .into_iter()
        .filter(|observation| {
            parse_time_precise(&observation.observed_at).unwrap_or((i64::MIN, false, 0))
                == newest_time
        })
        .collect();
    let reconciled = reconcile_equal_time_observations(&newest_observations);
    let observation = &reconciled;
    let context_ok = true;
    let mut status = match observation.freshness.as_str() {
        "stale" => AllowanceStatus::Stale,
        // Freshness is an independent affirmative axis. Complete or partial
        // observations with unknown freshness never become usable merely
        // because their value collection succeeded.
        "unknown" => AllowanceStatus::Unknown,
        _ if matches!(observation.outcome.as_str(), "unavailable") => AllowanceStatus::Unavailable,
        _ if observation.outcome == "partial" => AllowanceStatus::Partial,
        "fresh" if observation.account.binding == "historical" => {
            AllowanceStatus::FreshHistoricalBinding
        }
        "fresh" => AllowanceStatus::Fresh,
        _ => AllowanceStatus::Unknown,
    };
    let observed = parse_time(&observation.observed_at).unwrap_or(i64::MIN);
    let source_observed = observation
        .source_at
        .as_deref()
        .and_then(parse_time)
        .unwrap_or(observed);
    let evidence_time = observed.min(source_observed);
    if matches!(
        status,
        AllowanceStatus::Fresh | AllowanceStatus::FreshHistoricalBinding | AllowanceStatus::Partial
    ) && (observed > now + 60
        || source_observed > now + 60
        || now.saturating_sub(evidence_time) > REPLAY_MAX_AGE_SECONDS)
    {
        status = AllowanceStatus::Stale;
    }
    let constraints = if context_ok {
        included_constraint_windows(observation, policy, role, require)
    } else {
        ConstraintWindows {
            windows: Vec::new(),
            unresolved: true,
        }
    };
    let unresolved_constraints = constraints.unresolved;
    let mut windows = constraints.windows;
    windows.sort_by(|a, b| a.id.cmp(&b.id));
    let window_names = windows
        .iter()
        .map(|window| safe_window_id(&window.id))
        .collect();
    let usable_collection = matches!(
        status,
        AllowanceStatus::Fresh | AllowanceStatus::FreshHistoricalBinding | AllowanceStatus::Partial
    );
    if usable_collection
        && windows
            .iter()
            .any(|window| window_reset_expired(window, now))
    {
        status = AllowanceStatus::Stale;
    }
    // A reset-expired window is unknown for value selection in otherwise
    // current evidence. Globally stale snapshots still report their captured
    // values, but ranking and admission do not treat those values as usable.
    let include_expired = !usable_collection;
    let chosen = choose_constraint(&windows, now, include_expired)
        .or_else(|| choose_constraint(&windows, now, true));
    let (unit, remaining, reset_at, pace, pace_reserve) = match chosen {
        Some((window, limit, value)) => {
            let pace_value = window.pace.as_ref();
            let pace_status = pace_value
                .filter(|pace| {
                    pace.get("calculation").and_then(Value::as_str)
                        == Some("uniform_percent_reserve_v1")
                })
                .and_then(|pace| pace.get("status"))
                .and_then(Value::as_str)
                .filter(|status| matches!(*status, "ahead" | "on_pace" | "behind"));
            (
                Some(window.unit.clone()).filter(|unit| !unit.is_empty()),
                value,
                resolved_reset_at(window).or_else(|| limit.reset_at.clone()),
                pace_status.map(str::to_string),
                pace_status.and_then(|_| {
                    pace_value
                        .and_then(|pace| pace.get("reserve_percent_points"))
                        .and_then(Value::as_f64)
                        .filter(|value| value.is_finite())
                }),
            )
        }
        None => (None, None, None, None, None),
    };
    let mut value = constraint_value(&windows, remaining, now, include_expired);
    if (unresolved_constraints || observation.reconciliation_disputed)
        && value != AllowanceValue::Zero
    {
        value = AllowanceValue::Unknown;
    }
    let mut reserve_blocked = false;
    if usable_collection && let Some(policy) = policy {
        for window in &windows {
            if !include_expired && window_reset_expired(window, now) {
                continue;
            }
            let Some(amount) = consistent_remaining_reading(window)
                .filter(|limit| matches!(limit.state.as_str(), "defined" | "zero"))
                .and_then(|limit| limit.amount.as_ref())
                .and_then(Number::as_f64)
                .filter(|amount| amount.is_finite())
            else {
                continue;
            };
            if let Some(reserve) = policy.reserve_percent
                && window.unit == "percent"
                && amount <= reserve
            {
                reserve_blocked = true;
            }
            if let Some(reserve) = policy.reserve_amount
                && window.unit != "percent"
                && amount <= reserve
            {
                reserve_blocked = true;
            }
        }
    }
    let current_zero = usable_collection
        && windows.iter().any(|window| {
            !window_reset_expired(window, now)
                && consistent_remaining_reading(window).is_some_and(|limit| {
                    limit.state == "zero"
                        || limit.amount.as_ref().and_then(Number::as_f64) == Some(0.0)
                })
        });
    let mut metadata_keys = BTreeSet::new();
    for window in &windows {
        if metadata_for_window(observation, window).is_some() {
            metadata_keys.extend([
                "category".to_string(),
                "applicability".to_string(),
                "pool".to_string(),
                "provider_identifier".to_string(),
                "provider_identifiers".to_string(),
                "source_identifiers".to_string(),
            ]);
        }
    }
    if observation.observation_metadata.is_some() {
        metadata_keys.insert("source_binding".into());
    }
    let availability_control_keys = observation
        .observation_metadata
        .as_ref()
        .and_then(|metadata| metadata.availability_controls.as_ref())
        .map(|controls| {
            [
                ("credits_has_credits", &controls.credits_has_credits),
                ("credits_unlimited", &controls.credits_unlimited),
                ("spend_control_reached", &controls.spend_control_reached),
                ("rate_limit_allowed", &controls.rate_limit_allowed),
                (
                    "rate_limit_limit_reached",
                    &controls.rate_limit_limit_reached,
                ),
                ("extra_usage_enabled", &controls.extra_usage_enabled),
                ("spend_cap_status", &controls.spend_cap_status),
            ]
            .into_iter()
            .filter(|(_, value)| value.as_str() != "unknown")
            .map(|(key, _)| key.to_string())
            .collect()
        })
        .unwrap_or_default();
    let unscoped_allowed = unscoped_outcome_allowed(&provider, policy, launch_env_keys);
    let diagnostics = evidence.provider_diagnostics_for_launch(
        &provider,
        &observation.profile,
        collection_context,
        unscoped_allowed,
    );
    let mut categories: Vec<_> = diagnostics
        .iter()
        .map(|diagnostic| safe_token(&diagnostic.category))
        .collect();
    categories.sort();
    categories.dedup();
    let mut assessment = absent_assessment(
        &provider,
        evidence,
        &observation.profile,
        collection_context,
        unscoped_allowed,
    );
    assessment.status = status;
    assessment.value = value;
    let (primary_pool, pool_keys) = pool_keys(observation, &windows);
    assessment.pool_keys = pool_keys;
    assessment.pool_key = primary_pool.or_else(|| assessment.pool_keys.first().cloned());
    assessment.account_binding = observation.account.binding.clone();
    assessment.account_identity = (!observation.account.last_observed.is_empty())
        .then(|| redacted_opaque(&observation.account.last_observed));
    assessment.source_context = source_context(observation);
    assessment.windows = window_names;
    assessment.unit = unit.as_deref().map(safe_unit);
    assessment.remaining = remaining;
    assessment.reset_at = reset_at;
    assessment.observed_at = Some(observation.observed_at.clone());
    assessment.pace = pace.as_deref().map(safe_pace).map(str::to_string);
    assessment.pace_reserve_percent_points = pace_reserve;
    assessment.reserve_blocked = reserve_blocked;
    assessment.current_zero = current_zero;
    assessment.metadata_keys = metadata_keys.into_iter().collect();
    assessment.availability_control_keys = availability_control_keys;
    assessment.applicability = if !context_ok {
        "credential-context-unmapped".into()
    } else if policy.is_some_and(|p| !p.windows.is_empty()) {
        "manual-explicit".into()
    } else {
        "conservative-provider".into()
    };
    assessment.failures = observation
        .failures
        .iter()
        .map(|failure| {
            format!(
                "{}:{}",
                safe_token(&failure.scope),
                sanitize_failure(&failure.message)
            )
        })
        .collect();
    assessment.diagnostic_categories = categories;
    assessment
}

fn unscoped_outcome_allowed(
    provider: &str,
    policy: Option<&AllowancePolicy>,
    launch_env_keys: &[String],
) -> bool {
    matches!(
        policy.and_then(|policy| policy.context.as_deref()),
        None | Some("default")
    ) && !launch_env_keys
        .iter()
        .any(|key| credential_selector(provider, key))
}

fn absent_assessment(
    provider: &str,
    evidence: &EvidenceSet,
    profile: &str,
    collection_context: Option<&str>,
    unscoped_allowed: bool,
) -> AllowanceAssessment {
    let diagnostics = evidence.provider_diagnostics_for_launch(
        provider,
        profile,
        collection_context,
        unscoped_allowed,
    );
    let mut categories: Vec<_> = diagnostics
        .iter()
        .map(|diagnostic| safe_token(&diagnostic.category))
        .collect();
    categories.sort();
    categories.dedup();
    let scoped = collection_context
        .and_then(|context| {
            evidence
                .scoped_context_outcomes
                .get(&scoped_context_outcome_key(provider, profile, context))
        })
        .map(String::as_str)
        .or_else(|| {
            unscoped_allowed.then_some(())?;
            evidence
                .scoped_outcomes
                .get(&scoped_outcome_key(provider, profile))
                .map(String::as_str)
        });
    let status = if scoped == Some("unavailable") {
        AllowanceStatus::Unavailable
    } else {
        AllowanceStatus::Unknown
    };
    AllowanceAssessment {
        provider: provider.to_string(),
        status,
        value: AllowanceValue::Unknown,
        pool_key: None,
        pool_keys: Vec::new(),
        account_binding: "unknown".into(),
        account_identity: None,
        source_context: "unknown".into(),
        windows: Vec::new(),
        unit: None,
        remaining: None,
        reset_at: None,
        observed_at: None,
        pace: None,
        pace_reserve_percent_points: None,
        reserve_blocked: false,
        current_zero: false,
        applicability: "none".into(),
        metadata_keys: Vec::new(),
        availability_control_keys: Vec::new(),
        failures: Vec::new(),
        diagnostic_categories: categories,
        retry_at: diagnostics.iter().find_map(|d| d.retry_at.clone()),
        provider_retry_at: diagnostics.iter().find_map(|d| d.provider_retry_at.clone()),
    }
}

/// Returns the current verified account identity for one exact launch credential
/// context. Only complete, fresh, same-context evidence is identity proof; stale,
/// unavailable, partial, historical, unknown, mismatched, or conflicting account
/// evidence is not a fallback identity source.
pub enum LaunchAccountEvidence {
    Absent,
    Unusable,
    Fresh(String),
}

fn replay_time_eligible(observation: &Observation, now: i64) -> bool {
    let Some(observed) = parse_time(&observation.observed_at) else {
        return false;
    };
    let source_observed = observation
        .source_at
        .as_deref()
        .and_then(parse_time)
        .unwrap_or(observed);
    let evidence_time = observed.min(source_observed);
    observed <= now + 60
        && source_observed <= now + 60
        && now.saturating_sub(evidence_time) <= REPLAY_MAX_AGE_SECONDS
}

pub fn verified_fresh_account_for_launch(
    evidence: &EvidenceSet,
    harness: &str,
    policy: Option<&AllowancePolicy>,
    launch_context: (&[String], Option<&str>, Option<&str>),
) -> LaunchAccountEvidence {
    let (launch_env_keys, launch_profile, collection_context) = launch_context;
    let provider = policy
        .and_then(|policy| policy.provider.clone())
        .unwrap_or_else(|| harness.to_string());
    if provider != harness || !matches!(provider.as_str(), "codex" | "grok" | "devin") {
        return LaunchAccountEvidence::Absent;
    }
    let profile = launch_profile.unwrap_or("default");
    let unscoped_allowed = unscoped_outcome_allowed(&provider, policy, launch_env_keys);
    let exact_scope =
        scoped_context_outcome_key(&provider, profile, collection_context.unwrap_or_default());
    let live_attempted =
        collection_context.is_some() && evidence.attempted_live_scopes.contains(&exact_scope);
    let scoped_unavailable = collection_context.is_some_and(|context| {
        evidence
            .scoped_account_failures
            .contains(&scoped_context_outcome_key(&provider, profile, context))
    }) || collection_context
        .and_then(|context| {
            evidence
                .scoped_context_outcomes
                .get(&scoped_context_outcome_key(&provider, profile, context))
        })
        .map(String::as_str)
        .or_else(|| {
            (!live_attempted && unscoped_allowed).then_some(())?;
            evidence
                .scoped_outcomes
                .get(&scoped_outcome_key(&provider, profile))
                .map(String::as_str)
        })
        == Some("unavailable");
    // A failed same-scope refresh is newer authority than any pre-refresh
    // captured identity for that scope. Once live collection was attempted,
    // unscoped captured outcomes and observations never substitute for the live
    // result; unrelated provider/profile/context keys remain isolated.
    if scoped_unavailable {
        return LaunchAccountEvidence::Unusable;
    }
    let observations: Vec<_> = evidence
        .for_provider(&provider)
        .into_iter()
        .filter(|observation| {
            (!live_attempted
                || collection_context.is_some_and(|context| {
                    observation.collection_context.as_deref() == Some(context)
                }))
                && template_context_matches(
                    &provider,
                    observation,
                    policy,
                    launch_env_keys,
                    launch_profile,
                    collection_context,
                    true,
                )
        })
        .collect();
    let now = unix_now();
    let current_observations: Vec<_> = if live_attempted {
        observations
            .iter()
            .copied()
            .filter(|observation| replay_time_eligible(observation, now))
            .collect()
    } else {
        observations.clone()
    };
    if live_attempted {
        let accounts: BTreeSet<&str> = current_observations
            .iter()
            .filter(|observation| {
                observation.outcome == "complete"
                    && observation.freshness == "fresh"
                    && observation.account.binding == "verified"
                    && !observation.account.disputed
                    && !observation.account.last_observed.is_empty()
            })
            .map(|observation| observation.account.last_observed.as_str())
            .collect();
        if accounts.len() > 1 {
            return LaunchAccountEvidence::Unusable;
        }
    }
    let Some(newest_time) = current_observations.first().map(|observation| {
        parse_time_precise(&observation.observed_at).unwrap_or((i64::MIN, false, 0))
    }) else {
        if live_attempted {
            return LaunchAccountEvidence::Unusable;
        }
        let scoped = collection_context
            .and_then(|context| {
                evidence
                    .scoped_context_outcomes
                    .get(&scoped_context_outcome_key(&provider, profile, context))
            })
            .map(String::as_str)
            .or_else(|| {
                unscoped_allowed.then_some(())?;
                evidence
                    .scoped_outcomes
                    .get(&scoped_outcome_key(&provider, profile))
                    .map(String::as_str)
            });
        return if scoped == Some("unavailable") {
            LaunchAccountEvidence::Unusable
        } else {
            LaunchAccountEvidence::Absent
        };
    };
    let newest: Vec<_> = current_observations
        .into_iter()
        .filter(|observation| {
            parse_time_precise(&observation.observed_at).unwrap_or((i64::MIN, false, 0))
                == newest_time
        })
        .collect();
    let observation = reconcile_equal_time_observations(&newest);
    if observation.freshness != "fresh"
        || observation.outcome != "complete"
        || observation.account.binding != "verified"
        || observation.account.disputed
        || observation.account.last_observed.is_empty()
    {
        return LaunchAccountEvidence::Unusable;
    }
    let now = unix_now();
    if !replay_time_eligible(&observation, now) {
        return LaunchAccountEvidence::Unusable;
    }
    LaunchAccountEvidence::Fresh(observation.account.last_observed)
}

fn template_context_matches(
    provider: &str,
    observation: &Observation,
    policy: Option<&AllowancePolicy>,
    launch_env_keys: &[String],
    launch_profile: Option<&str>,
    collection_context: Option<&str>,
    account_identity: bool,
) -> bool {
    let custom_context = launch_env_keys
        .iter()
        .any(|key| credential_selector(provider, key));
    let expected = policy.and_then(|policy| policy.context.as_deref());
    let established_reference = observation
        .observation_metadata
        .as_ref()
        .filter(|metadata| metadata.source_binding.status == "established")
        .and_then(|metadata| metadata.source_binding.reference.as_deref());
    let effective_profile = launch_profile.unwrap_or("default");
    let observed_context = observation.collection_context.as_deref();
    // Live collection is tagged with the exact approved credential-environment
    // digest. A tag from another home is never interchangeable with ambient or
    // custom evidence. Untagged captured evidence is usable only for an ambient
    // default mapping; exact references and custom labels must fail closed.
    let provenance_matches = match observed_context {
        Some(observed) => collection_context.is_some_and(|expected| observed == expected),
        None => matches!(expected, None | Some("default")),
    };
    if !provenance_matches
        || observation.profile != effective_profile
        || (!account_identity && observation.account.binding == "mismatch")
    {
        return false;
    }
    match expected {
        None | Some("default") => {
            if account_identity && custom_context {
                observed_context.is_some()
            } else {
                !custom_context
            }
        }
        Some(reference) if valid_source_reference(reference) => {
            established_reference == Some(reference)
        }
        // An operator label is only a mapping hint, never credential identity.
        Some(label) if !label.is_empty() => custom_context,
        Some(_) => false,
    }
}

struct ConstraintWindows<'a> {
    windows: Vec<&'a Window>,
    unresolved: bool,
}

fn spend_token(value: &str) -> bool {
    value
        .to_ascii_lowercase()
        .split(|c: char| !c.is_ascii_alphanumeric())
        .any(|token| {
            matches!(
                token,
                "metered"
                    | "paid"
                    | "prepaid"
                    | "credit"
                    | "credits"
                    | "overage"
                    | "spend"
                    | "balance"
            )
        })
}

fn spend_class_id(provider: &str, id: &str) -> bool {
    // Codex's `metered_feature` rate-limit windows are restrictions, not spend;
    // an explicit execution meter remains spend-class evidence.
    (spend_token(id) && !(provider == "codex" && id.contains("metered_feature")))
        || id.contains("metered_execution")
}

fn positive_included_evidence(metadata: &WindowMetadata) -> bool {
    metadata.category == "quota"
        || metadata
            .demonstrated_applicabilities
            .iter()
            .any(|applicability| {
                let typed_applicability = matches!(
                    applicability.kind.as_str(),
                    "account" | "product" | "feature"
                );
                (applicability.execution == "true" && typed_applicability)
                    || (metadata.category == "restriction"
                        && applicability.execution == "unknown"
                        && typed_applicability)
            })
}

enum LinkedClass {
    Included,
    Spend,
    Ambiguous,
}

fn linked_class(observation: &Observation, window: &Window) -> LinkedClass {
    let shared_grok_credits = observation.provider == "grok"
        && window.id == "credits"
        && demonstrated_units(window).contains("percent");
    if is_paid_window(observation, window)
        || (!shared_grok_credits && spend_class_id(&observation.provider, &window.id))
    {
        return LinkedClass::Spend;
    }
    if metadata_for_window(observation, window).is_some_and(positive_included_evidence) {
        LinkedClass::Included
    } else {
        LinkedClass::Ambiguous
    }
}

fn included_constraint_windows<'a>(
    observation: &'a Observation,
    policy: Option<&AllowancePolicy>,
    role: &str,
    require: &BTreeSet<String>,
) -> ConstraintWindows<'a> {
    let seed = relevant_windows(observation, policy, role, require);
    let mut unresolved = false;
    if let Some(policy) = policy
        && !policy.windows.is_empty()
    {
        for id in &policy.windows {
            let present_included = seed.iter().any(|window| &window.id == id);
            if !present_included {
                unresolved = true;
            }
        }
    }
    let mut linked: BTreeSet<&str> = seed.iter().map(|window| window.id.as_str()).collect();
    loop {
        let before = linked.len();
        for window in &observation.windows {
            let Some(metadata) = metadata_for_window(observation, window) else {
                continue;
            };
            let id = window.id.as_str();
            let reverse_linked = metadata.pool.status == "established"
                && metadata
                    .pool
                    .jointly_limits
                    .iter()
                    .any(|other| linked.contains(other.as_str()));
            if reverse_linked && !linked.contains(id) {
                match linked_class(observation, window) {
                    LinkedClass::Included => {
                        linked.insert(id);
                    }
                    LinkedClass::Spend => {}
                    LinkedClass::Ambiguous => unresolved = true,
                }
            }
            if !linked.contains(id) {
                continue;
            }
            if metadata.pool.status != "established" {
                continue;
            }
            for target_id in &metadata.pool.jointly_limits {
                if linked.contains(target_id.as_str()) {
                    continue;
                }
                let Some(target) = observation
                    .windows
                    .iter()
                    .find(|window| &window.id == target_id)
                else {
                    unresolved = true;
                    continue;
                };
                match linked_class(observation, target) {
                    LinkedClass::Included => {
                        linked.insert(target.id.as_str());
                    }
                    LinkedClass::Spend => {}
                    LinkedClass::Ambiguous => unresolved = true,
                }
            }
        }
        if linked.len() == before {
            break;
        }
    }
    let windows: Vec<_> = observation
        .windows
        .iter()
        .filter(|window| linked.contains(window.id.as_str()))
        .collect();
    for window in &windows {
        let manually_asserted = policy.is_some_and(|policy| {
            !policy.windows.is_empty() && policy.windows.iter().any(|id| id == &window.id)
        });
        if !manually_asserted {
            unresolved |=
                evaluate_window_applicability(observation, window, policy, role, require).1;
        }
    }
    ConstraintWindows {
        windows,
        unresolved,
    }
}

fn consistent_remaining_reading(window: &Window) -> Option<&Limit> {
    let mut readings = window
        .limits
        .iter()
        .filter(|limit| limit.field == "remaining");
    let first = readings.next()?;
    let first_amount = first.amount.as_ref().and_then(Number::as_f64);
    readings
        .all(|limit| {
            limit.state == first.state
                && limit.amount.as_ref().and_then(Number::as_f64) == first_amount
        })
        .then_some(first)
}

fn resolved_reset_at(window: &Window) -> Option<String> {
    window
        .limits
        .iter()
        .filter(|limit| matches!(limit.field.as_str(), "remaining" | "reset"))
        .filter_map(|limit| limit.reset_at.as_deref())
        .filter_map(|reset| {
            parse_time(reset).map(|seconds| (seconds, fractional_nanos(reset).unwrap_or(0), reset))
        })
        .min_by_key(|(seconds, nanos, _)| (*seconds, *nanos))
        .map(|(_, _, reset)| reset.to_string())
}

fn window_reset_expired(window: &Window, now: i64) -> bool {
    resolved_reset_at(window)
        .as_deref()
        .and_then(parse_time)
        .is_some_and(|reset| reset <= now)
}

fn constraint_value(
    windows: &[&Window],
    remaining: Option<f64>,
    now: i64,
    include_expired: bool,
) -> AllowanceValue {
    let mut readings = Vec::new();
    let mut incomplete = false;
    for window in windows {
        if !include_expired && window_reset_expired(window, now) {
            incomplete = true;
            continue;
        }
        if let Some(limit) = consistent_remaining_reading(window) {
            readings.push(limit);
        } else {
            incomplete = true;
        }
    }
    // Exhaustion is monotonic within a current window: do not let a missing or
    // contradictory sibling reading erase a demonstrated zero.
    if readings.iter().any(|limit| {
        limit.state == "zero" || limit.amount.as_ref().and_then(Number::as_f64) == Some(0.0)
    }) {
        return AllowanceValue::Zero;
    }
    if incomplete || readings.len() != windows.len() {
        return AllowanceValue::Unknown;
    }
    if readings.iter().all(|limit| limit.state == "not_applicable") {
        return AllowanceValue::NotApplicable;
    }
    if readings.iter().any(|limit| limit.state == "unlimited")
        && readings
            .iter()
            .all(|limit| matches!(limit.state.as_str(), "unlimited" | "not_applicable"))
    {
        return AllowanceValue::Unlimited;
    }
    if readings.iter().any(|limit| {
        limit.state == "unknown"
            || (matches!(limit.state.as_str(), "defined" | "zero")
                && limit.amount.as_ref().and_then(Number::as_f64).is_none())
    }) {
        return AllowanceValue::Unknown;
    }
    if remaining.is_some() {
        AllowanceValue::Defined
    } else {
        AllowanceValue::Unknown
    }
}

fn choose_constraint<'a>(
    windows: &[&'a Window],
    now: i64,
    include_expired: bool,
) -> Option<(&'a Window, &'a Limit, Option<f64>)> {
    let mut states = Vec::new();
    for window in windows {
        if !include_expired && window_reset_expired(window, now) {
            continue;
        }
        if let Some(limit) = consistent_remaining_reading(window) {
            states.push((*window, limit));
        }
    }
    if states.is_empty() {
        return None;
    }
    let chosen_unit = if states.iter().any(|(window, _)| window.unit == "percent") {
        "percent"
    } else {
        states[0].0.unit.as_str()
    };
    states
        .into_iter()
        .filter(|(window, _)| window.unit == chosen_unit)
        .filter_map(|(window, limit)| {
            limit
                .amount
                .as_ref()
                .and_then(Number::as_f64)
                .filter(|value| value.is_finite())
                .map(|amount| (window, limit, amount))
        })
        .min_by(|a, b| a.2.total_cmp(&b.2).then_with(|| a.0.id.cmp(&b.0.id)))
        .map(|(window, limit, amount)| (window, limit, Some(amount)))
        .or_else(|| {
            windows.iter().find_map(|window| {
                if !include_expired && window_reset_expired(window, now) {
                    return None;
                }
                consistent_remaining_reading(window).map(|limit| (*window, limit, None))
            })
        })
}

fn sanitize_failure(message: &str) -> String {
    let lower = message.to_ascii_lowercase();
    if lower.contains("429") || lower.contains("rate limited") {
        "collection-rate-limited".into()
    } else if lower.contains("403") || lower.contains("forbidden") {
        "collection-forbidden".into()
    } else if lower.contains("authentication") || lower.contains("auth") {
        "collection-authentication".into()
    } else if lower.contains("timeout") || lower.contains("deadline") {
        "collection-timeout".into()
    } else {
        "collection-unavailable".into()
    }
}

fn source_context(observation: &Observation) -> String {
    if let Some(metadata) = &observation.observation_metadata
        && metadata.source_binding.status == "established"
        && let Some(reference) = &metadata.source_binding.reference
        && valid_source_reference(reference)
    {
        return reference.clone();
    }
    format!(
        "source:{}",
        digest::short(&digest::bytes(
            format!("{}\0{}", observation.source.kind, observation.source.name).as_bytes()
        ))
    )
}

fn metadata_for_window<'a>(
    observation: &'a Observation,
    window: &'a Window,
) -> Option<&'a WindowMetadata> {
    observation
        .observation_metadata
        .as_ref()?
        .windows
        .get(&window.id)
}

fn demonstrated_semantics(window: &Window) -> Vec<(&str, &str)> {
    if window.demonstrated_semantics.is_empty() {
        vec![(window.scope.as_str(), window.unit.as_str())]
    } else {
        window
            .demonstrated_semantics
            .iter()
            .map(|(scope, unit)| (scope.as_str(), unit.as_str()))
            .collect()
    }
}

fn demonstrated_units(window: &Window) -> BTreeSet<&str> {
    demonstrated_semantics(window)
        .into_iter()
        .map(|(_, unit)| unit)
        .collect()
}

fn pool_keys(observation: &Observation, windows: &[&Window]) -> (Option<String>, Vec<String>) {
    if observation.account.disputed {
        return (None, Vec::new());
    }
    let mut principals = BTreeSet::new();
    if !observation.account.last_observed.is_empty()
        && matches!(
            observation.account.binding.as_str(),
            "verified" | "historical"
        )
    {
        principals.insert(format!("account:{}", observation.account.last_observed));
    }
    if let Some(reference) = observation
        .observation_metadata
        .as_ref()
        .filter(|metadata| metadata.source_binding.status == "established")
        .and_then(|metadata| metadata.source_binding.reference.as_deref())
    {
        principals.insert(format!("source-binding:{reference}"));
    }
    if principals.is_empty() {
        return (None, Vec::new());
    }
    // Account-scope windows share one account-level constraint. Every other
    // demonstrated window keeps its own provider restriction identity, so two
    // mappings that overlap on one product constraint compete for that pool
    // without merging unrelated restrictions by unit or template label.
    let mut identities = BTreeSet::new();
    for window in windows {
        for (scope, unit) in demonstrated_semantics(window) {
            if scope == "account" {
                identities.insert("account-windows".to_string());
            } else {
                identities.insert(format!("window:{}:{}:{}", scope, window.id, unit));
            }
        }
        if let Some(pool) = metadata_for_window(observation, window)
            .filter(|metadata| metadata.pool.status == "established")
            .map(|metadata| &metadata.pool)
        {
            if let Some(id) = pool.id.as_deref() {
                identities.insert(format!("pool:{id}"));
            }
            for id in &pool.demonstrated_ids {
                identities.insert(format!("pool:{id}"));
            }
        }
    }
    let mut primary = None;
    let mut keys = Vec::new();
    for principal in principals {
        for semantics in &identities {
            let raw = format!("{}|{}|{}", observation.provider, principal, semantics);
            let key = format!("pool:{}", digest::short(&digest::bytes(raw.as_bytes())));
            if semantics == "account-windows" && primary.is_none() {
                primary = Some(key.clone());
            }
            keys.push(key);
        }
    }
    keys.sort();
    keys.dedup();
    (primary, keys)
}

fn relevant_windows<'a>(
    observation: &'a Observation,
    policy: Option<&AllowancePolicy>,
    role: &str,
    require: &BTreeSet<String>,
) -> Vec<&'a Window> {
    observation
        .windows
        .iter()
        .filter(|window| {
            if is_paid_window(observation, window) {
                return false;
            }
            if let Some(policy) = policy
                && !policy.windows.is_empty()
            {
                return policy.windows.iter().any(|id| id == &window.id);
            }
            demonstrated_applicable(observation, window, policy, role, require)
        })
        .collect()
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum CopyApplicability {
    Applicable,
    NotApplicable,
    Uncertain,
}

fn applicability_subject_matches(
    subject: &str,
    policy: Option<&AllowancePolicy>,
    role: &str,
    require: &BTreeSet<String>,
) -> bool {
    policy.and_then(|policy| policy.product.as_deref()) == Some(subject)
        || subject == role
        || require.contains(subject)
}

fn explicit_applicability_decision(
    applicability: &Applicability,
    policy: Option<&AllowancePolicy>,
    role: &str,
    require: &BTreeSet<String>,
) -> CopyApplicability {
    if applicability.execution == "false" {
        return CopyApplicability::NotApplicable;
    }
    if applicability.execution != "true" {
        return CopyApplicability::Uncertain;
    }
    match applicability.kind.as_str() {
        "account" => CopyApplicability::Applicable,
        "product" | "feature" => match applicability.subject.as_deref() {
            Some(subject) if !uninformative(subject) => {
                if applicability_subject_matches(subject, policy, role, require) {
                    CopyApplicability::Applicable
                } else {
                    CopyApplicability::NotApplicable
                }
            }
            _ => CopyApplicability::Uncertain,
        },
        "" | "unknown" => CopyApplicability::Uncertain,
        _ => CopyApplicability::NotApplicable,
    }
}

fn provider_default_copy_applicable(provider: &str, id: &str, scope: &str, unit: &str) -> bool {
    match provider {
        "codex" => scope == "account" && unit == "percent",
        "devin" => scope == "account" && unit == "percent" && matches!(id, "daily" | "weekly"),
        "grok" => id == "credits" && scope == "account" && unit == "percent",
        _ => false,
    }
}

fn copy_applicability_decision(
    observation: &Observation,
    window: &Window,
    copy: &WindowApplicabilityCopy,
    policy: Option<&AllowancePolicy>,
    role: &str,
    require: &BTreeSet<String>,
) -> CopyApplicability {
    if let Some(applicability) = &copy.applicability {
        explicit_applicability_decision(applicability, policy, role, require)
    } else if provider_default_copy_applicable(
        &observation.provider,
        &window.id,
        &copy.scope,
        &copy.unit,
    ) {
        CopyApplicability::Applicable
    } else {
        CopyApplicability::NotApplicable
    }
}

fn evaluate_window_applicability(
    observation: &Observation,
    window: &Window,
    policy: Option<&AllowancePolicy>,
    role: &str,
    require: &BTreeSet<String>,
) -> (bool, bool) {
    let fallback;
    let copies = if window.demonstrated_applicability_copies.is_empty() {
        fallback = vec![WindowApplicabilityCopy {
            scope: window.scope.clone(),
            unit: window.unit.clone(),
            applicability: None,
            account_execution_unknown: false,
        }];
        &fallback
    } else {
        &window.demonstrated_applicability_copies
    };
    let mut applicable = false;
    let mut negative = false;
    for copy in copies {
        match copy_applicability_decision(observation, window, copy, policy, role, require) {
            CopyApplicability::Applicable => applicable = true,
            CopyApplicability::NotApplicable | CopyApplicability::Uncertain => negative = true,
        }
    }
    let ambiguous_account_copies = copies
        .iter()
        .filter(|copy| copy.account_execution_unknown)
        .count();
    let unannotated_copies = copies
        .iter()
        .filter(|copy| copy.applicability.is_none() && !copy.account_execution_unknown)
        .count();
    let inconsistent_account_evidence = ambiguous_account_copies > 0 && unannotated_copies > 0;
    (
        applicable,
        applicable && (negative || inconsistent_account_evidence),
    )
}

fn demonstrated_applicable(
    observation: &Observation,
    window: &Window,
    policy: Option<&AllowancePolicy>,
    role: &str,
    require: &BTreeSet<String>,
) -> bool {
    evaluate_window_applicability(observation, window, policy, role, require).0
}

fn is_paid_window(observation: &Observation, window: &Window) -> bool {
    let units = demonstrated_units(window);
    let demonstrated_percent = units.contains("percent");
    let demonstrated_credits = units.contains("credits") && !demonstrated_percent;
    if observation.provider == "grok" {
        if window.id == "credits" && demonstrated_percent {
            // Remainder's Grok `credits` percentage is the shared included allowance.
            return false;
        }
        if demonstrated_credits {
            return true;
        }
        let id = window.id.to_ascii_lowercase();
        if id.contains("prepaid")
            || id.contains("paid")
            || spend_class_id(&observation.provider, &id)
        {
            return true;
        }
        let Some(metadata) = metadata_for_window(observation, window) else {
            return false;
        };
        let mut terms = Vec::new();
        if let Some(identifier) = &metadata.provider_identifier {
            terms.push(identifier.as_str());
        }
        terms.extend(
            metadata
                .provider_identifiers
                .iter()
                .map(|id| id.value.as_str()),
        );
        return metadata.category == "balance"
            || terms.iter().any(|value| {
                let lower = value.to_ascii_lowercase();
                lower.contains("credit")
                    || lower.contains("paid")
                    || lower.contains("metered")
                    || lower.contains("prepaid")
                    || lower.contains("overage")
                    || lower.contains("spend")
                    || lower.contains("balance")
            });
    }
    if demonstrated_credits {
        return true;
    }
    let id = window.id.to_ascii_lowercase();
    if id.contains("prepaid") || id.contains("paid") || spend_class_id(&observation.provider, &id) {
        return true;
    }
    let Some(metadata) = metadata_for_window(observation, window) else {
        return false;
    };
    let mut terms = Vec::new();
    if let Some(identifier) = &metadata.provider_identifier {
        terms.push(identifier.as_str());
    }
    terms.extend(
        metadata
            .provider_identifiers
            .iter()
            .map(|id| id.value.as_str()),
    );
    (metadata.category == "balance" && !demonstrated_percent)
        || terms.iter().any(|value| {
            let lower = value.to_ascii_lowercase();
            (lower.contains("credit") || lower.contains("paid") || lower.contains("metered"))
                && !demonstrated_percent
        })
}

/// Deterministic ranking key. Smaller is better within one comparable unit.
/// The unit is exposed so the caller can refuse numeric cross-unit comparison.
pub fn rank_key(assessment: &AllowanceAssessment) -> (u8, u8, String, String, i64, u64) {
    let collection = match assessment.status {
        AllowanceStatus::Fresh | AllowanceStatus::FreshHistoricalBinding => 0,
        AllowanceStatus::Partial => 1,
        AllowanceStatus::Unknown => 3,
        AllowanceStatus::Stale => 4,
        AllowanceStatus::Unavailable => 5,
        AllowanceStatus::Zero | AllowanceStatus::Unlimited => 3,
    };
    let usable = collection <= 1;
    let value = if usable {
        match assessment.value {
            AllowanceValue::Defined => 0,
            AllowanceValue::Unlimited => 1,
            AllowanceValue::Unknown | AllowanceValue::NotApplicable => 2,
            AllowanceValue::Zero => 3,
        }
    } else {
        2
    };
    let reset = if usable {
        assessment
            .reset_at
            .as_deref()
            .map(reset_rank_key)
            .unwrap_or_else(|| "~missing-reset".into())
    } else {
        "~unusable-reset".into()
    };
    (
        value,
        collection,
        reset,
        assessment.unit.clone().unwrap_or_default(),
        if usable { pace_rank(assessment) } else { 0 },
        if usable {
            inverse_amount(assessment.remaining)
        } else {
            1_000_000_000
        },
    )
}

fn pace_rank(assessment: &AllowanceAssessment) -> i64 {
    // Positive reserve means slower than uniform pace and more unused-at-risk
    // allowance, so it should sort first under ascending tuple ordering.
    assessment
        .pace_reserve_percent_points
        .filter(|value| value.is_finite())
        .map(|value| (-value * 1000.0) as i64)
        .unwrap_or(0)
}

fn inverse_amount(amount: Option<f64>) -> u64 {
    amount
        .filter(|value| value.is_finite() && *value >= 0.0)
        .map(|value| 1_000_000_000_u64.saturating_sub((value * 1000.0).min(999_999_999.0) as u64))
        .unwrap_or(1_000_000_000)
}

fn reset_rank_key(value: &str) -> String {
    let Some(seconds) = parse_time(value) else {
        return "~invalid-reset".into();
    };
    let nanos = fractional_nanos(value).unwrap_or(0);
    format!("{seconds:020}.{nanos:09}")
}

fn fractional_nanos(value: &str) -> Option<u32> {
    let fraction = value.get(20..)?.split(['Z', '+', '-']).next()?;
    if fraction.is_empty() || fraction.len() > 9 || !fraction.bytes().all(|b| b.is_ascii_digit()) {
        return None;
    }
    let mut nanos = 0u32;
    for index in 0..9 {
        nanos = nanos * 10
            + fraction
                .as_bytes()
                .get(index)
                .map(|digit| u32::from(digit - b'0'))
                .unwrap_or(0);
    }
    Some(nanos)
}

fn redacted_opaque(value: &str) -> String {
    format!("opaque:{}", digest::short(&digest::bytes(value.as_bytes())))
}

fn safe_window_id(value: &str) -> String {
    if matches!(
        value,
        "daily"
            | "weekly"
            | "monthly"
            | "credits"
            | "prepaid"
            | "prompt_credits"
            | "five_hour"
            | "acu"
    ) || matches!(
        value,
        "product:api"
            | "product:grok_build"
            | "product:grok_plugins"
            | "product:chat"
            | "product:imagine"
            | "product:voice"
    ) {
        value.to_string()
    } else {
        redacted_opaque(value)
    }
}

fn safe_unit(value: &str) -> String {
    match value {
        "percent" | "credits" | "tokens" | "requests" | "acu" => value.to_string(),
        _ => redacted_opaque(value),
    }
}

fn safe_pace(value: &str) -> &str {
    match value {
        "ahead" | "on_pace" | "behind" => value,
        _ => "opaque-pace",
    }
}

pub fn status_label(status: AllowanceStatus) -> &'static str {
    match status {
        AllowanceStatus::Zero => "zero",
        AllowanceStatus::Unknown => "unknown",
        AllowanceStatus::Unlimited => "unlimited",
        AllowanceStatus::Partial => "partial",
        AllowanceStatus::Stale => "stale",
        AllowanceStatus::Unavailable => "unavailable",
        AllowanceStatus::Fresh => "fresh",
        AllowanceStatus::FreshHistoricalBinding => "fresh-historical-binding",
    }
}

fn unix_now() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs() as i64
}

pub fn format_time(seconds: i64) -> String {
    let days = seconds.div_euclid(86_400);
    let day_seconds = seconds.rem_euclid(86_400);
    let z = days + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z.rem_euclid(146_097);
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let month = mp + if mp < 10 { 3 } else { -9 };
    let year = yoe + era * 400 + i64::from(month <= 2);
    let day = doy - (153 * mp + 2) / 5 + 1;
    format!(
        "{year:04}-{month:02}-{day:02}T{:02}:{:02}:{:02}Z",
        day_seconds / 3600,
        day_seconds % 3600 / 60,
        day_seconds % 60
    )
}

pub type PreciseInstant = (i64, bool, u32);

pub fn format_instant(seconds: i64, nanos: u32) -> String {
    format_precise_instant((seconds, false, nanos))
}

pub fn format_precise_instant((seconds, leap_second, nanos): PreciseInstant) -> String {
    let mut formatted = format_time(seconds);
    if leap_second {
        formatted.replace_range(17..19, "60");
    }
    if nanos != 0 {
        let mut fraction = format!("{nanos:09}");
        while fraction.ends_with('0') {
            fraction.pop();
        }
        formatted.pop();
        formatted.push('.');
        formatted.push_str(&fraction);
        formatted.push('Z');
    }
    formatted
}

pub fn current_time() -> String {
    format_time(unix_now())
}

pub fn parse_time_precise(value: &str) -> Option<PreciseInstant> {
    parse_time_parts(value)
}

pub fn parse_time(value: &str) -> Option<i64> {
    parse_time_parts(value).map(|(seconds, leap_second, _)| seconds + i64::from(leap_second))
}

fn parse_time_parts(value: &str) -> Option<PreciseInstant> {
    let bytes = value.as_bytes();
    if bytes.len() < 20
        || bytes.get(4) != Some(&b'-')
        || bytes.get(7) != Some(&b'-')
        || bytes.get(10) != Some(&b'T')
        || bytes.get(13) != Some(&b':')
        || bytes.get(16) != Some(&b':')
    {
        return None;
    }
    fn number(bytes: &[u8], start: usize, len: usize) -> Option<i64> {
        bytes
            .get(start..start + len)?
            .iter()
            .try_fold(0i64, |acc, byte| {
                if byte.is_ascii_digit() {
                    Some(acc * 10 + i64::from(byte - b'0'))
                } else {
                    None
                }
            })
    }
    let year = number(bytes, 0, 4)?;
    let month = number(bytes, 5, 2)?;
    let day = number(bytes, 8, 2)?;
    let hour = number(bytes, 11, 2)?;
    let minute = number(bytes, 14, 2)?;
    let second = number(bytes, 17, 2)?;
    let leap = year % 4 == 0 && (year % 100 != 0 || year % 400 == 0);
    let days_in_month = [
        31,
        if leap { 29 } else { 28 },
        31,
        30,
        31,
        30,
        31,
        31,
        30,
        31,
        30,
        31,
    ];
    if !(1..=12).contains(&month)
        || day == 0
        || day > i64::from(days_in_month[(month - 1) as usize])
        || hour > 23
        || minute > 59
        || second > 60
    {
        return None;
    }
    let mut index = 19;
    let mut nanos = 0u32;
    if bytes.get(index) == Some(&b'.') {
        index += 1;
        let start = index;
        while bytes.get(index).is_some_and(u8::is_ascii_digit) {
            index += 1;
        }
        if index == start || index - start > 9 {
            return None;
        }
        let digits = std::str::from_utf8(&bytes[start..index]).ok()?;
        nanos = digits.parse::<u32>().ok()?;
        for _ in digits.len()..9 {
            nanos *= 10;
        }
    }
    let offset = if bytes.get(index) == Some(&b'Z') {
        index += 1;
        0
    } else {
        let sign = match bytes.get(index) {
            Some(b'+') => 1,
            Some(b'-') => -1,
            _ => return None,
        };
        if bytes.get(index + 3) != Some(&b':') {
            return None;
        }
        let offset_hour = number(bytes, index + 1, 2)?;
        let offset_minute = number(bytes, index + 4, 2)?;
        if offset_hour > 23 || offset_minute > 59 {
            return None;
        }
        index += 6;
        sign * (offset_hour * 3600 + offset_minute * 60)
    };
    if index != bytes.len() {
        return None;
    }
    let leap_second = second == 60;
    let effective_second = if leap_second { 59 } else { second };
    let days = days_from_civil(year, month, day);
    let seconds = days * 86_400 + hour * 3600 + minute * 60 + effective_second - offset;
    let minimum = days_from_civil(0, 1, 1) * 86_400;
    let maximum = days_from_civil(9999, 12, 31) * 86_400 + 86_399;
    (minimum..=maximum)
        .contains(&seconds)
        .then_some((seconds, leap_second, nanos))
}

fn days_from_civil(year: i64, month: i64, day: i64) -> i64 {
    let year = year - if month <= 2 { 1 } else { 0 };
    let era = year.div_euclid(400);
    let yoe = year - era * 400;
    let mp = (month + 9).rem_euclid(12);
    let doy = (153 * mp + 2) / 5 + day - 1;
    let doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    era * 146_097 + doe - 719_468
}

/// serde_json::Value parsing with duplicate object-member rejection at every
/// depth. Duplicate keys are contradictory evidence, not last-one-wins input.
struct StrictJson(Value);

impl<'de> Deserialize<'de> for StrictJson {
    fn deserialize<D>(deserializer: D) -> Result<Self, D::Error>
    where
        D: Deserializer<'de>,
    {
        deserializer.deserialize_any(StrictVisitor).map(StrictJson)
    }
}

struct StrictVisitor;

impl<'de> Visitor<'de> for StrictVisitor {
    type Value = Value;

    fn expecting(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        formatter.write_str("JSON without duplicate object keys")
    }

    fn visit_bool<E>(self, value: bool) -> Result<Value, E> {
        Ok(Value::Bool(value))
    }

    fn visit_i64<E>(self, value: i64) -> Result<Value, E> {
        Ok(value.into())
    }

    fn visit_u64<E>(self, value: u64) -> Result<Value, E> {
        Ok(value.into())
    }

    fn visit_f64<E>(self, value: f64) -> Result<Value, E> {
        Ok(Number::from_f64(value).map_or(Value::Null, Value::Number))
    }

    fn visit_str<E>(self, value: &str) -> Result<Value, E> {
        Ok(Value::String(value.into()))
    }

    fn visit_string<E>(self, value: String) -> Result<Value, E> {
        Ok(Value::String(value))
    }

    fn visit_unit<E>(self) -> Result<Value, E> {
        Ok(Value::Null)
    }

    fn visit_none<E>(self) -> Result<Value, E> {
        Ok(Value::Null)
    }

    fn visit_some<D>(self, deserializer: D) -> Result<Value, D::Error>
    where
        D: Deserializer<'de>,
    {
        Deserialize::deserialize(deserializer)
    }

    fn visit_seq<A>(self, mut access: A) -> Result<Value, A::Error>
    where
        A: SeqAccess<'de>,
    {
        let mut values = Vec::with_capacity(access.size_hint().unwrap_or(0));
        while let Some(value) = access.next_element::<StrictJson>()? {
            values.push(value.0);
        }
        if values.len() > 10_000 {
            return Err(de::Error::custom("evidence array too large"));
        }
        Ok(Value::Array(values))
    }

    fn visit_map<A>(self, mut access: A) -> Result<Value, A::Error>
    where
        A: MapAccess<'de>,
    {
        let mut object = serde_json::Map::new();
        while let Some(key) = access.next_key::<String>()? {
            if object.contains_key(&key) {
                return Err(de::Error::custom("duplicate object key"));
            }
            let value = access.next_value::<StrictJson>()?.0;
            object.insert(key, value);
            if object.len() > 10_000 {
                return Err(de::Error::custom("evidence object too large"));
            }
        }
        Ok(Value::Object(object))
    }
}
