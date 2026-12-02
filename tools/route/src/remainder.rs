//! Remainder allowance evidence ingestion and conservative applicability.
//!
//! This adapter consumes one-shot Remainder JSON. It never reads provider
//! credentials itself, never treats collection errors as quota truth, and keeps
//! provider-verified account identity separate from local source context.

use std::fs;
use std::io::Read;
use std::path::Path;
use std::process::{Command, Stdio};
use std::sync::mpsc;
use std::thread;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use std::collections::BTreeMap;

use serde::{Deserialize, Serialize};
use serde_json::{Number, Value};

use crate::digest;

pub const MAX_EVIDENCE_BYTES: usize = 2 * 1024 * 1024;
pub const INVOKE_TIMEOUT: Duration = Duration::from_secs(10);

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
    #[serde(default)]
    pub windows: Vec<Window>,
    #[serde(default)]
    pub failures: Vec<Failure>,
    /// Anticipated JSON v2 metadata is preserved without interpretation as
    /// credential material. The selector only reads bounded semantic keys.
    #[serde(default)]
    pub observation_metadata: Option<Value>,
    #[serde(default)]
    pub availability_controls: Option<Value>,
    /// Forward-compatible v2 fields not yet interpreted by this adapter.
    #[serde(flatten)]
    pub extra: BTreeMap<String, Value>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct AccountIdentity {
    #[serde(default)]
    pub last_observed: String,
    #[serde(default)]
    pub binding: String,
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
    #[serde(default)]
    pub limits: Vec<Limit>,
    #[serde(default)]
    pub pace: Option<Value>,
    #[serde(default)]
    pub metadata: Option<Value>,
    #[serde(flatten)]
    pub extra: BTreeMap<String, Value>,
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
    /// JSON v2 typed retry deadline, when supplied by Remainder.
    #[serde(default)]
    pub retry_at: Option<String>,
    #[serde(default)]
    pub retry_after: Option<String>,
    #[serde(default)]
    pub kind: Option<String>,
    /// Typed v2 retry detail and future failure metadata.
    #[serde(flatten)]
    pub extra: BTreeMap<String, Value>,
}

#[derive(Debug, Clone, Default, PartialEq)]
pub struct EvidenceSet {
    pub observations: Vec<Observation>,
    /// Non-secret parse/collection diagnostics. Malformed entries are unknown,
    /// never fatal panics and never quota truth.
    pub diagnostics: Vec<String>,
}

impl EvidenceSet {
    pub fn parse(bytes: &[u8], label: &str) -> Self {
        let mut set = EvidenceSet::default();
        if bytes.len() > MAX_EVIDENCE_BYTES {
            set.diagnostics.push(format!("{label}:evidence-oversized"));
            return set;
        }
        let value: Value = match serde_json::from_slice(bytes) {
            Ok(value) => value,
            Err(_) => {
                set.diagnostics.push(format!("{label}:evidence-malformed"));
                return set;
            }
        };
        let items = if value.get("observations").is_some_and(Value::is_array) {
            value["observations"]
                .as_array()
                .cloned()
                .unwrap_or_default()
        } else {
            vec![value]
        };
        for item in items {
            match parse_observation_value(item) {
                Ok(observation) => set.observations.push(observation),
                Err(kind) => set.diagnostics.push(format!("{label}:{kind}")),
            }
        }
        set
    }

    pub fn for_provider<'a>(&'a self, provider: &str) -> Vec<&'a Observation> {
        let mut found: Vec<_> = self
            .observations
            .iter()
            .filter(|observation| observation.provider == provider)
            .collect();
        found.sort_by(|a, b| b.observed_at.cmp(&a.observed_at));
        found
    }
}

fn parse_observation_value(value: Value) -> Result<Observation, &'static str> {
    let observation: Observation =
        serde_json::from_value(value).map_err(|_| "evidence-malformed")?;
    validate_observation(&observation)
}

fn validate_observation(observation: &Observation) -> Result<Observation, &'static str> {
    let schema = observation.schema_version.as_str();
    if schema != "v1" && schema != "v2" && schema != "remainder-json-v2" {
        return Err("evidence-unsupported-schema");
    }
    if !matches!(observation.provider.as_str(), "codex" | "grok" | "devin")
        || observation.profile.is_empty()
        || observation.observed_at.is_empty()
        || !matches!(
            observation.freshness.as_str(),
            "fresh" | "stale" | "unknown"
        )
        || !matches!(
            observation.outcome.as_str(),
            "complete" | "partial" | "stale" | "unavailable" | "error"
        )
    {
        return Err("evidence-malformed");
    }
    if !valid_time(&observation.observed_at)
        || observation
            .source_at
            .as_deref()
            .is_some_and(|time| !valid_time(time))
    {
        return Err("evidence-malformed");
    }
    let mut windows = std::collections::BTreeSet::new();
    let mut limits = std::collections::BTreeSet::new();
    for window in &observation.windows {
        if window.id.is_empty() || !windows.insert(window.id.clone()) {
            return Err("evidence-contradictory");
        }
        for limit in &window.limits {
            if limit.id.is_empty() || !limits.insert(limit.id.clone()) {
                return Err("evidence-contradictory");
            }
            if limit
                .reset_at
                .as_deref()
                .is_some_and(|time| !valid_time(time))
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
    Ok(observation.clone())
}

pub fn read_file(path: &Path) -> EvidenceSet {
    match fs::read(path) {
        Ok(bytes) => EvidenceSet::parse(&bytes, &path.display().to_string()),
        Err(_) => EvidenceSet {
            observations: Vec::new(),
            diagnostics: vec![format!("{}:evidence-unavailable", path.display())],
        },
    }
}

pub fn merge(sets: impl IntoIterator<Item = EvidenceSet>) -> EvidenceSet {
    let mut merged = EvidenceSet::default();
    for mut set in sets {
        merged.observations.append(&mut set.observations);
        merged.diagnostics.append(&mut set.diagnostics);
    }
    merged
}

/// Invoke one bounded one-shot Remainder provider observation.
///
/// JSON v2 is requested first; an invalid-invocation exit is retried as v1 so
/// current Remainder releases work before the v2 contract exists. stderr is
/// deliberately not copied into diagnostics because provider errors can mention
/// local account or path details.
pub fn invoke(provider: &str, remainder_bin: &Path) -> EvidenceSet {
    if !matches!(provider, "codex" | "grok" | "devin") {
        return unavailable(provider, "invalid-provider");
    }
    match invoke_format(provider, remainder_bin, "json-v2") {
        Ok(set) => set,
        Err(2) => match invoke_format(provider, remainder_bin, "json") {
            Ok(set) => set,
            Err(fallback) => unavailable(provider, &format!("collection-exit-{fallback}")),
        },
        Err(code) => unavailable(provider, &format!("collection-exit-{code}")),
    }
}

fn unavailable(provider: &str, kind: &str) -> EvidenceSet {
    EvidenceSet {
        observations: vec![Observation {
            schema_version: "v1".into(),
            provider: provider.into(),
            profile: "default".into(),
            account: AccountIdentity {
                last_observed: String::new(),
                binding: "unknown".into(),
            },
            source: SourceIdentity {
                kind: "sum-route".into(),
                name: "remainder-invocation".into(),
            },
            observed_at: now_rfc3339(),
            source_at: None,
            freshness: "unknown".into(),
            outcome: "unavailable".into(),
            windows: Vec::new(),
            failures: vec![Failure {
                scope: "collection".into(),
                message: kind.into(),
                retry_at: None,
                retry_after: None,
                kind: Some("collection".into()),
                extra: BTreeMap::new(),
            }],
            observation_metadata: None,
            availability_controls: None,
            extra: BTreeMap::new(),
        }],
        diagnostics: vec![format!("{provider}:{kind}")],
    }
}

fn now_rfc3339() -> String {
    // Second precision is sufficient for a local collection-failure envelope.
    let seconds = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs() as i64;
    let days = seconds.div_euclid(86_400);
    let day_seconds = seconds.rem_euclid(86_400);
    let (year, month, day) = civil_from_days(days);
    format!(
        "{year:04}-{month:02}-{day:02}T{:02}:{:02}:{:02}Z",
        day_seconds / 3600,
        day_seconds % 3600 / 60,
        day_seconds % 60
    )
}

fn civil_from_days(days: i64) -> (i64, i64, i64) {
    // Howard Hinnant's civil calendar conversion.
    let z = days + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z.rem_euclid(146_097);
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let y = yoe + era * 400;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let day = doy - (153 * mp + 2) / 5 + 1;
    let month = mp + if mp < 10 { 3 } else { -9 };
    (y + if month <= 2 { 1 } else { 0 }, month, day)
}

fn invoke_format(provider: &str, bin: &Path, format: &str) -> Result<EvidenceSet, i32> {
    let mut child = Command::new(bin)
        .args([
            "--provider",
            provider,
            "--profile",
            "default",
            "--format",
            format,
            "--cache",
            "auto",
            "--max-age",
            "5s",
            "--freshness",
            "fresh",
        ])
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .map_err(|_| 1)?;
    let mut stdout = child
        .stdout
        .take()
        .expect("piped stdout")
        .take(MAX_EVIDENCE_BYTES as u64);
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
        return Err(124);
    };
    // A finished provider can still leave a descendant holding a pipe open.
    // Do not join those reader threads indefinitely; the deadline stays bounded.
    let stdout = out_recv
        .recv_timeout(Duration::from_millis(100))
        .unwrap_or_default();
    let _stderr = err_recv
        .recv_timeout(Duration::from_millis(100))
        .unwrap_or_default();
    let code = status.code().unwrap_or(1);
    if !matches!(code, 0 | 3) {
        return Err(code);
    }
    let mut set = EvidenceSet::parse(&stdout, &format!("remainder:{provider}"));
    if set.observations.is_empty() {
        return Err(1);
    }
    for observation in &mut set.observations {
        if code == 3 && observation.outcome == "complete" {
            observation.outcome = "partial".into();
        }
    }
    Ok(set)
}

/// Bounded, operator-authored applicability mapping in routing policy.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct AllowancePolicy {
    #[serde(default)]
    pub provider: Option<String>,
    #[serde(default)]
    pub context: Option<String>,
    #[serde(default)]
    pub product: Option<String>,
    /// Exact Remainder window IDs known by the operator to apply. This manual
    /// list is an explicit conservative override, not inferred applicability.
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

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AllowanceAssessment {
    pub provider: String,
    pub status: AllowanceStatus,
    /// Redacted grouping key for the shared allowance pool. Equal values mean
    /// candidates draw from the same provider/context/account/product pool.
    pub pool_key: Option<String>,
    pub account_binding: String,
    pub source_context: String,
    pub windows: Vec<String>,
    pub unit: Option<String>,
    pub remaining: Option<f64>,
    pub reset_at: Option<String>,
    pub pace: Option<String>,
    /// Uniform-time reserve heuristic in percentage points, when supplied.
    /// Negative means ahead of uniform pace; it is not burn-rate forecasting.
    pub pace_reserve_percent_points: Option<f64>,
    /// Positive remaining evidence is present but inside the operator reserve.
    /// This is not represented as provider zero.
    pub reserve_blocked: bool,
    pub applicability: String,
    pub metadata_keys: Vec<String>,
    pub availability_control_keys: Vec<String>,
    pub failures: Vec<String>,
}

pub fn assess(
    evidence: &EvidenceSet,
    harness: &str,
    policy: Option<&AllowancePolicy>,
    role: &str,
    require: &std::collections::BTreeSet<String>,
) -> AllowanceAssessment {
    let provider = policy
        .and_then(|p| p.provider.clone())
        .unwrap_or_else(|| harness.to_string());
    let unsupported = !matches!(provider.as_str(), "codex" | "grok" | "devin");
    let observations = if unsupported {
        Vec::new()
    } else {
        evidence.for_provider(&provider)
    };
    let Some(observation) = observations.first().copied() else {
        return absent_assessment(provider);
    };
    let mut status = match observation.freshness.as_str() {
        "stale" => AllowanceStatus::Stale,
        _ if observation.outcome == "stale" => AllowanceStatus::Stale,
        _ if matches!(observation.outcome.as_str(), "unavailable" | "error") => {
            AllowanceStatus::Unavailable
        }
        _ if observation.outcome == "partial" => AllowanceStatus::Partial,
        "fresh" if observation.account.binding == "historical" => {
            AllowanceStatus::FreshHistoricalBinding
        }
        "fresh" => AllowanceStatus::Fresh,
        _ => AllowanceStatus::Unknown,
    };
    let source_context = source_context(observation);
    let mut windows = relevant_windows(observation, policy, role, require);
    windows.sort_by(|a, b| a.id.cmp(&b.id));
    let window_names = windows.iter().map(|window| window.id.clone()).collect();
    let mut remaining_states = Vec::new();
    for window in &windows {
        if let Some(limit) = window
            .limits
            .iter()
            .find(|limit| limit.field == "remaining")
        {
            remaining_states.push((window, limit));
        }
    }
    let mut unit = None;
    let mut remaining: Option<f64> = None;
    let mut reset_at = None;
    if !remaining_states.is_empty() {
        // ponytail: choose one representative scalar only within one unit. Mixed-unit
        // evidence still constrains eligibility, but unlike units are never compared.
        let chosen_unit = if remaining_states.iter().any(|(w, _)| w.unit == "percent") {
            "percent"
        } else {
            remaining_states[0].0.unit.as_str()
        };
        let comparable: Vec<_> = remaining_states
            .iter()
            .filter(|(window, _)| window.unit == chosen_unit)
            .collect();
        unit = Some(chosen_unit.to_string());
        for (window, limit) in comparable {
            if let Some(value) = limit.amount.as_ref().and_then(Number::as_f64) {
                remaining = Some(match remaining {
                    None => value,
                    Some(current) => current.min(value),
                });
                if reset_at.is_none() {
                    reset_at = window
                        .limits
                        .iter()
                        .find_map(|limit| limit.reset_at.clone());
                }
            }
        }
    }
    let saw_zero = remaining_states.iter().any(|(_, limit)| {
        limit.state == "zero" || limit.amount.as_ref().and_then(Number::as_f64) == Some(0.0)
    });
    let saw_defined = remaining_states
        .iter()
        .any(|(_, limit)| matches!(limit.state.as_str(), "defined" | "zero" | "unlimited"));
    let all_not_applicable = !remaining_states.is_empty()
        && remaining_states
            .iter()
            .all(|(_, limit)| limit.state == "not_applicable");
    let all_unlimited = !remaining_states.is_empty()
        && remaining_states
            .iter()
            .all(|(_, limit)| limit.state == "unlimited" || limit.state == "not_applicable")
        && remaining_states
            .iter()
            .any(|(_, limit)| limit.state == "unlimited");
    if saw_zero {
        status = AllowanceStatus::Zero;
    } else if all_unlimited {
        status = AllowanceStatus::Unlimited;
    } else if all_not_applicable
        || (!saw_defined
            && matches!(
                status,
                AllowanceStatus::Fresh
                    | AllowanceStatus::FreshHistoricalBinding
                    | AllowanceStatus::Partial
            ))
    {
        status = AllowanceStatus::Unknown;
    }
    let mut reserve_blocked = false;
    if let Some(policy) = policy {
        if let Some(reserve) = policy.reserve_percent
            && unit.as_deref() == Some("percent")
            && remaining.is_some_and(|value| value <= reserve)
        {
            reserve_blocked = true;
        }
        if let Some(reserve) = policy.reserve_amount
            && unit.as_deref() != Some("percent")
            && remaining.is_some_and(|value| value <= reserve)
        {
            reserve_blocked = true;
        }
    }
    let pace = windows.iter().find_map(|window| {
        window
            .pace
            .as_ref()
            .and_then(|pace| pace.get("status"))
            .and_then(Value::as_str)
            .map(str::to_string)
    });
    let pace_reserve_percent_points = windows.iter().find_map(|window| {
        window
            .pace
            .as_ref()
            .and_then(|pace| pace.get("reserve_percent_points"))
            .and_then(Value::as_f64)
    });
    let mut metadata_keys = windows
        .iter()
        .flat_map(|window| {
            window_metadata(observation, window)
                .and_then(Value::as_object)
                .map(|object| object.keys().cloned().collect::<Vec<_>>())
                .unwrap_or_default()
        })
        .collect::<Vec<_>>();
    if let Some(object) = observation
        .observation_metadata
        .as_ref()
        .and_then(Value::as_object)
    {
        metadata_keys.extend(object.keys().cloned());
    }
    metadata_keys.sort();
    metadata_keys.dedup();
    let availability_control_keys = observation
        .availability_controls
        .as_ref()
        .and_then(Value::as_object)
        .map(|object| object.keys().cloned().collect())
        .unwrap_or_default();
    AllowanceAssessment {
        pool_key: Some(pool_key(observation, policy, &windows)),
        provider,
        status,
        account_binding: observation.account.binding.clone(),
        source_context,
        windows: window_names,
        unit,
        remaining,
        reset_at,
        pace,
        pace_reserve_percent_points,
        reserve_blocked,
        metadata_keys,
        availability_control_keys,
        applicability: if policy.is_some_and(|p| !p.windows.is_empty()) {
            "manual-explicit".into()
        } else {
            "conservative-provider".into()
        },
        failures: observation
            .failures
            .iter()
            .map(|failure| format!("{}:{}", failure.scope, sanitize_failure(&failure.message)))
            .collect(),
    }
}

fn valid_time(value: &str) -> bool {
    fn number(bytes: &[u8], start: usize, len: usize) -> Option<u32> {
        bytes
            .get(start..start + len)?
            .iter()
            .try_fold(0u32, |acc, byte| {
                byte.is_ascii_digit()
                    .then_some(acc * 10 + u32::from(byte - b'0'))
            })
    }
    let bytes = value.as_bytes();
    if bytes.len() < 20
        || bytes.get(4) != Some(&b'-')
        || bytes.get(7) != Some(&b'-')
        || bytes.get(10) != Some(&b'T')
        || bytes.get(13) != Some(&b':')
        || bytes.get(16) != Some(&b':')
    {
        return false;
    }
    let (Some(year), Some(month), Some(day), Some(hour), Some(minute), Some(second)) = (
        number(bytes, 0, 4),
        number(bytes, 5, 2),
        number(bytes, 8, 2),
        number(bytes, 11, 2),
        number(bytes, 14, 2),
        number(bytes, 17, 2),
    ) else {
        return false;
    };
    let leap = year.is_multiple_of(4) && (!year.is_multiple_of(100) || year.is_multiple_of(400));
    let days = [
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
    if year == 0
        || !(1..=12).contains(&month)
        || day == 0
        || day > days[(month - 1) as usize]
        || hour > 23
        || minute > 59
        || second > 60
    {
        return false;
    }
    let mut index = 19;
    if bytes.get(index) == Some(&b'.') {
        index += 1;
        let digits = index;
        while bytes.get(index).is_some_and(u8::is_ascii_digit) {
            index += 1;
        }
        if index == digits || index - digits > 9 {
            return false;
        }
    }
    if bytes.get(index) == Some(&b'Z') {
        return index + 1 == bytes.len();
    }
    if !matches!(bytes.get(index), Some(b'+') | Some(b'-')) || bytes.get(index + 3) != Some(&b':') {
        return false;
    }
    let Some(offset_hour) = number(bytes, index + 1, 2) else {
        return false;
    };
    let Some(offset_minute) = number(bytes, index + 4, 2) else {
        return false;
    };
    index += 6;
    index == bytes.len() && offset_hour <= 23 && offset_minute <= 59
}

fn absent_assessment(provider: String) -> AllowanceAssessment {
    AllowanceAssessment {
        provider,
        status: AllowanceStatus::Unknown,
        pool_key: None,
        account_binding: "unknown".into(),
        source_context: "unknown".into(),
        windows: Vec::new(),
        unit: None,
        remaining: None,
        reset_at: None,
        pace: None,
        pace_reserve_percent_points: None,
        reserve_blocked: false,
        applicability: "none".into(),
        metadata_keys: Vec::new(),
        availability_control_keys: Vec::new(),
        failures: Vec::new(),
    }
}

fn sanitize_failure(message: &str) -> String {
    // Failure text is provider-supplied. Keep only its coarse classification in
    // decisions so credential paths and account details cannot leak into notes.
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
    if let Some(binding) = metadata_string(
        observation.observation_metadata.as_ref(),
        &["sbv1_source_binding", "source_binding"],
    )
    .or_else(|| metadata_string(observation.observation_metadata.as_ref(), &["sbv1"]))
    {
        return binding;
    }
    format!("{}/{}", observation.source.kind, observation.source.name)
}

fn window_metadata<'a>(observation: &'a Observation, window: &'a Window) -> Option<&'a Value> {
    if window.metadata.is_some() {
        return window.metadata.as_ref();
    }
    let top = observation.observation_metadata.as_ref()?.as_object()?;
    for container in ["windows", "per_window", "window_metadata"] {
        if let Some(found) = top
            .get(container)
            .and_then(Value::as_object)
            .and_then(|windows| windows.get(&window.id))
        {
            return Some(found);
        }
    }
    None
}

fn metadata_string(metadata: Option<&Value>, keys: &[&str]) -> Option<String> {
    let object = metadata?.as_object()?;
    keys.iter().find_map(|key| {
        object
            .get(*key)
            .and_then(Value::as_str)
            .filter(|value| !value.is_empty())
            .map(str::to_string)
    })
}

fn pool_key(
    observation: &Observation,
    policy: Option<&AllowancePolicy>,
    windows: &[&Window],
) -> String {
    let principal = if !observation.account.last_observed.is_empty()
        && matches!(
            observation.account.binding.as_str(),
            "verified" | "historical"
        ) {
        format!("account:{}", observation.account.last_observed)
    } else {
        format!("source:{}", source_context(observation))
    };
    let product = policy
        .and_then(|p| p.product.clone())
        .or_else(|| {
            windows.first().and_then(|window| {
                metadata_string(
                    window_metadata(observation, window),
                    &["pool", "product", "raw_identifier"],
                )
            })
        })
        .unwrap_or_else(|| "provider-included".into());
    let context = policy
        .and_then(|p| p.context.clone())
        .unwrap_or_else(|| source_context(observation));
    let raw = format!("{}|{}|{}", observation.provider, principal, context);
    let raw = format!("{raw}|{product}");
    format!("pool:{}", digest::short(&digest::bytes(raw.as_bytes())))
}

fn relevant_windows<'a>(
    observation: &'a Observation,
    policy: Option<&AllowancePolicy>,
    role: &str,
    require: &std::collections::BTreeSet<String>,
) -> Vec<&'a Window> {
    let review = role.contains("review") || require.contains("review");
    observation
        .windows
        .iter()
        .filter(|window| {
            if let Some(policy) = policy
                && !policy.windows.is_empty()
            {
                return policy.windows.iter().any(|id| id == &window.id);
            }
            if is_paid_window(observation, window) {
                return false;
            }
            // v1 has no demonstrated cross-product applicability metadata. Use
            // only the provider's demonstrated shared included-allowance windows;
            // exact ACU/product/model meters need v2 metadata or operator windows.
            let conservative_shared = match observation.provider.as_str() {
                "codex" => window.scope == "account",
                "devin" => {
                    window.scope == "account" && matches!(window.id.as_str(), "daily" | "weekly")
                }
                "grok" => {
                    window.scope == "account" && window.id == "credits" && window.unit == "percent"
                }
                _ => false,
            };
            let demonstrated_review =
                review && (window.scope == "code_review" || window.id.starts_with("code_review_"));
            if !conservative_shared
                && !demonstrated_review
                && metadata_string(
                    window_metadata(observation, window),
                    &["applicability", "task_types"],
                )
                .is_none()
            {
                return false;
            }
            if window.scope == "code_review" || window.id.starts_with("code_review_") {
                return review;
            }
            if window.scope == "model" && !window.id.starts_with("model_") {
                return false;
            }
            if window.scope == "model" && policy.and_then(|p| p.product.as_ref()).is_none() {
                // A model meter is irrelevant without explicit v2 or operator applicability.
                return metadata_string(
                    window_metadata(observation, window),
                    &["applicability", "task_types"],
                )
                .is_some_and(|value| value.split(',').any(|part| part.trim() == role));
            }
            if let Some(applicability) = metadata_string(
                window_metadata(observation, window),
                &["applicability", "task_types"],
            ) {
                return applicability.split(',').any(|part| {
                    part.trim() == role || part.trim() == "*" || require.contains(part.trim())
                });
            }
            true
        })
        .collect()
}

fn is_paid_window(observation: &Observation, window: &Window) -> bool {
    let id = window.id.to_ascii_lowercase();
    window.unit == "credits"
        || id.contains("prepaid")
        || id.contains("paid")
        || metadata_string(window_metadata(observation, window), &["pool", "kind"]).is_some_and(
            |value| value.contains("paid") || value.contains("credit") || value.contains("metered"),
        )
}

/// Deterministic ranking key. Smaller is better. Finite expiring included
/// allowance deliberately outranks unlimited allowance so use-it-or-lose-it
/// capacity is consumed first; preference breaks ties at the caller.
pub fn rank_key(assessment: &AllowanceAssessment) -> (u8, u8, String, i64, u64) {
    match assessment.status {
        AllowanceStatus::Fresh | AllowanceStatus::FreshHistoricalBinding => (
            0,
            if assessment.remaining.is_some() { 0 } else { 1 },
            assessment.reset_at.clone().unwrap_or_default(),
            pace_rank(assessment),
            inverse_amount(assessment.remaining),
        ),
        AllowanceStatus::Partial => (
            1,
            0,
            assessment.reset_at.clone().unwrap_or_default(),
            0,
            inverse_amount(assessment.remaining),
        ),
        AllowanceStatus::Unlimited => (2, 0, String::new(), 0, inverse_amount(None)),
        AllowanceStatus::Unknown => (3, 0, String::new(), 0, inverse_amount(None)),
        AllowanceStatus::Stale => (4, 0, String::new(), 0, inverse_amount(None)),
        AllowanceStatus::Unavailable => (5, 0, String::new(), 0, inverse_amount(None)),
        AllowanceStatus::Zero => (6, 0, String::new(), 0, inverse_amount(None)),
    }
}

fn pace_rank(assessment: &AllowanceAssessment) -> i64 {
    assessment
        .pace_reserve_percent_points
        .filter(|value| value.is_finite())
        .map(|value| (value * 1000.0) as i64)
        .unwrap_or(0)
}

fn inverse_amount(amount: Option<f64>) -> u64 {
    amount
        .filter(|value| value.is_finite() && *value >= 0.0)
        .map(|value| 1_000_000_000_u64.saturating_sub((value * 1000.0).min(999_999_999.0) as u64))
        .unwrap_or(1_000_000_000)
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

#[cfg(test)]
mod tests {
    use super::*;

    fn parse_test_observation(json: &str) -> Observation {
        let set = EvidenceSet::parse(json.as_bytes(), "test");
        assert!(set.diagnostics.is_empty(), "{:?}", set.diagnostics);
        set.observations.into_iter().next().unwrap()
    }

    #[test]
    fn malformed_contradictory_and_oversized_evidence_become_unknown() {
        assert!(
            EvidenceSet::parse(b"not json", "bad")
                .observations
                .is_empty()
        );
        let bad = br#"{"schema_version":"v1","provider":"codex","profile":"default","account":{"binding":"verified","last_observed":"a"},"source":{"kind":"x","name":"y"},"observed_at":"2026-01-01T00:00:00Z","freshness":"fresh","outcome":"complete","windows":[{"id":"w","scope":"account","unit":"percent","limits":[{"id":"r","field":"remaining","state":"zero","amount":4}]}]}"#;
        assert!(EvidenceSet::parse(bad, "bad").observations.is_empty());
        let huge = vec![b' '; MAX_EVIDENCE_BYTES + 1];
        assert!(EvidenceSet::parse(&huge, "huge").observations.is_empty());
    }

    #[test]
    fn v1_zero_unlimited_and_historical_binding_are_distinct() {
        let base = r#"{"schema_version":"v1","provider":"devin","profile":"default","account":{"binding":"historical","last_observed":"acct"},"source":{"kind":"native","name":"devin"},"observed_at":"2026-01-01T00:00:00Z","freshness":"fresh","outcome":"complete","windows":[{"id":"daily","scope":"account","unit":"percent","limits":[{"id":"daily_remaining","field":"remaining","state":"zero","amount":0}]}]}"#;
        let observation = parse_test_observation(base);
        let set = EvidenceSet {
            observations: vec![observation],
            diagnostics: Vec::new(),
        };
        let assessment = assess(&set, "devin", None, "build", &Default::default());
        assert_eq!(assessment.status, AllowanceStatus::Zero);
        assert_eq!(assessment.account_binding, "historical");
        let unlimited = base.replace(r#""state":"zero","amount":0"#, r#""state":"unlimited""#);
        let unlimited_observation = parse_test_observation(&unlimited);
        let set = EvidenceSet {
            observations: vec![unlimited_observation],
            diagnostics: Vec::new(),
        };
        assert_eq!(
            assess(&set, "devin", None, "build", &Default::default()).status,
            AllowanceStatus::Unlimited
        );
    }

    #[test]
    fn codex_review_meter_is_irrelevant_to_build() {
        let json = r#"{"schema_version":"v1","provider":"codex","profile":"default","account":{"binding":"verified","last_observed":"acct"},"source":{"kind":"native","name":"codex"},"observed_at":"2026-01-01T00:00:00Z","freshness":"fresh","outcome":"complete","windows":[{"id":"code_review_five_hour","scope":"code_review","unit":"percent","limits":[{"id":"cr","field":"remaining","state":"zero","amount":0}]}]}"#;
        let set = EvidenceSet::parse(json.as_bytes(), "test");
        let build = assess(&set, "codex", None, "build", &Default::default());
        assert_eq!(build.status, AllowanceStatus::Unknown);
        let mut require = std::collections::BTreeSet::new();
        require.insert("review".to_string());
        let review = assess(&set, "codex", None, "review", &require);
        assert_eq!(review.status, AllowanceStatus::Zero);
    }

    #[test]
    fn grok_unknown_provider_account_still_has_local_pool_context() {
        let json = r#"{"schema_version":"v1","provider":"grok","profile":"default","account":{"binding":"unknown","last_observed":""},"source":{"kind":"native_file","name":"grok"},"observed_at":"2026-01-01T00:00:00Z","freshness":"fresh","outcome":"complete","observation_metadata":{"sbv1_source_binding":"sbv1_test"},"windows":[{"id":"credits","scope":"account","unit":"percent","limits":[{"id":"r","field":"remaining","state":"defined","amount":50}]}]}"#;
        let set = EvidenceSet::parse(json.as_bytes(), "test");
        let assessment = assess(&set, "grok", None, "build", &Default::default());
        assert_eq!(assessment.account_binding, "unknown");
        assert_eq!(assessment.source_context, "sbv1_test");
        assert!(assessment.pool_key.unwrap().starts_with("pool:"));
    }
    #[test]
    fn v2_metadata_outcome_error_and_retry_detail_are_preserved_conservatively() {
        let json = r#"{"schema_version":"v2","provider":"codex","profile":"default","account":{"binding":"verified","last_observed":"acct"},"source":{"kind":"native","name":"codex"},"observed_at":"2026-01-01T00:00:00Z","freshness":"fresh","outcome":"error","observation_metadata":{"sbv1_source_binding":"sbv1_local","windows":{"five_hour":{"pool":"included","applicability":"build","raw_identifier":"primary"}}},"availability_controls":{"fast":true},"windows":[{"id":"five_hour","scope":"account","unit":"percent","limits":[{"id":"r","field":"remaining","state":"defined","amount":50}]}],"failures":[{"scope":"usage","message":"HTTP 429","retry":{"at":"2026-01-01T00:00:05Z","type":"typed"}}]}"#;
        let set = EvidenceSet::parse(json.as_bytes(), "test");
        assert!(set.diagnostics.is_empty(), "{:?}", set.diagnostics);
        let observation = &set.observations[0];
        assert_eq!(observation.outcome, "error");
        assert!(observation.failures[0].extra.contains_key("retry"));
        let assessment = assess(&set, "codex", None, "build", &Default::default());
        assert_eq!(assessment.status, AllowanceStatus::Unavailable);
        assert_eq!(assessment.source_context, "sbv1_local");
        assert!(
            assessment
                .metadata_keys
                .iter()
                .any(|key| key == "sbv1_source_binding")
        );
        assert_eq!(assessment.availability_control_keys, ["fast"]);
    }
    #[test]
    fn grok_shared_percent_is_included_but_prepaid_credits_and_unknown_product_are_not() {
        let json = r#"{"schema_version":"v1","provider":"grok","profile":"default","account":{"binding":"unknown","last_observed":""},"source":{"kind":"native","name":"grok"},"observed_at":"2026-01-01T00:00:00Z","freshness":"fresh","outcome":"complete","windows":[{"id":"credits","scope":"account","unit":"percent","limits":[{"id":"shared","field":"remaining","state":"defined","amount":40}]},{"id":"prepaid","scope":"account","unit":"credits","limits":[{"id":"pre","field":"remaining","state":"zero","amount":0}]},{"id":"product:chat","scope":"product:chat","unit":"percent","limits":[{"id":"prod","field":"remaining","state":"zero","amount":0}]}]}"#;
        let set = EvidenceSet::parse(json.as_bytes(), "test");
        let assessment = assess(&set, "grok", None, "build", &Default::default());
        assert_eq!(assessment.status, AllowanceStatus::Fresh);
        assert_eq!(assessment.windows, ["credits"]);
    }
    #[test]
    fn invocation_falls_back_from_json_v2_to_current_json_v1_with_exact_bounded_shape() {
        use std::os::unix::fs::PermissionsExt;
        let root = std::env::temp_dir().join(format!(
            "remainder-fake-{}-{}",
            std::process::id(),
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .unwrap()
                .as_nanos()
        ));
        std::fs::create_dir_all(&root).unwrap();
        let bin = root.join("remainder");
        std::fs::write(&bin, r#"#!/bin/sh
case "$*" in
  *"--format json-v2"*) exit 2 ;;
  *"--provider codex --profile default --format json --cache auto --max-age 5s --freshness fresh"*)
    printf '%s' '{"schema_version":"v1","provider":"codex","profile":"default","account":{"binding":"verified","last_observed":"acct"},"source":{"kind":"fake","name":"test"},"observed_at":"2026-01-01T00:00:00Z","freshness":"fresh","outcome":"complete","windows":[]}'
    ;;
  *) exit 2 ;;
esac
"#).unwrap();
        std::fs::set_permissions(&bin, std::fs::Permissions::from_mode(0o755)).unwrap();
        let set = invoke("codex", &bin);
        assert_eq!(set.observations.len(), 1);
        assert_eq!(set.observations[0].schema_version, "v1");
        let _ = std::fs::remove_dir_all(root);
    }
    #[test]
    fn devin_acu_is_not_folded_into_percentage_allowance_without_applicability() {
        let json = r#"{"schema_version":"v1","provider":"devin","profile":"default","account":{"binding":"verified","last_observed":"acct"},"source":{"kind":"native","name":"devin"},"observed_at":"2026-01-01T00:00:00Z","freshness":"fresh","outcome":"complete","windows":[{"id":"daily","scope":"account","unit":"percent","limits":[{"id":"daily_remaining","field":"remaining","state":"defined","amount":40}]},{"id":"acu","scope":"account","unit":"acu","limits":[{"id":"acu_remaining","field":"remaining","state":"zero","amount":0}]},{"id":"prompt_credits","scope":"account","unit":"credits","limits":[{"id":"credits_remaining","field":"remaining","state":"zero","amount":0}]}]}"#;
        let set = EvidenceSet::parse(json.as_bytes(), "test");
        let assessment = assess(&set, "devin", None, "build", &Default::default());
        assert_eq!(assessment.status, AllowanceStatus::Fresh);
        assert_eq!(assessment.windows, ["daily"]);
    }
    #[test]
    fn partial_stale_unavailable_and_unknown_states_remain_distinct() {
        let base = r#"{"schema_version":"v1","provider":"devin","profile":"default","account":{"binding":"verified","last_observed":"acct"},"source":{"kind":"native","name":"devin"},"observed_at":"2026-01-01T00:00:00Z","freshness":"fresh","outcome":"complete","windows":[{"id":"daily","scope":"account","unit":"percent","limits":[{"id":"r","field":"remaining","state":"defined","amount":40}]}]}"#;
        for (outcome, freshness, want) in [
            ("partial", "fresh", AllowanceStatus::Partial),
            ("complete", "stale", AllowanceStatus::Stale),
            ("unavailable", "unknown", AllowanceStatus::Unavailable),
        ] {
            let json = base
                .replace(
                    r#""outcome":"complete""#,
                    &format!(r#""outcome":"{outcome}""#),
                )
                .replace(
                    r#""freshness":"fresh""#,
                    &format!(r#""freshness":"{freshness}""#),
                );
            let set = EvidenceSet::parse(json.as_bytes(), "test");
            assert_eq!(
                assess(&set, "devin", None, "build", &Default::default()).status,
                want
            );
        }
        let unknown = base.replace(r#""state":"defined","amount":40"#, r#""state":"unknown""#);
        let set = EvidenceSet::parse(unknown.as_bytes(), "test");
        assert_eq!(
            assess(&set, "devin", None, "build", &Default::default()).status,
            AllowanceStatus::Unknown
        );
    }
    #[test]
    fn pace_reserve_orders_expiring_allowance_without_becoming_a_balance() {
        let mut ahead = absent_assessment("devin".into());
        ahead.status = AllowanceStatus::Fresh;
        ahead.remaining = Some(50.0);
        ahead.reset_at = Some("2026-01-02T00:00:00Z".into());
        ahead.pace_reserve_percent_points = Some(-20.0);
        let mut behind = ahead.clone();
        behind.pace_reserve_percent_points = Some(20.0);
        assert!(rank_key(&ahead) < rank_key(&behind));
        assert_eq!(ahead.remaining, Some(50.0));
    }
}
