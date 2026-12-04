//! Private operator inputs: the standing routing policy, legacy `helpers.json`
//! pins, and normalized capacity facts supplied by the quota work (#398).
//!
//! All three are strict JSON documents; unknown fields are errors so a typo can
//! never silently widen what the policy allows.

use std::collections::{BTreeMap, BTreeSet};
use std::fmt;

use serde::de::{self, MapAccess, SeqAccess, Visitor};
use serde::{Deserialize, Deserializer, Serialize};

use crate::remainder::AllowancePolicy;
use crate::template::{PermissionPosture, valid_name};

pub const POLICY_VERSION: u32 = 1;
pub const FACTS_VERSION: u32 = 1;
pub const HELPERS_VERSION: u32 = 1;

/// Standing policy: which approved templates may serve which roles, in what order.
#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Policy {
    pub version: u32,
    pub templates: BTreeMap<String, Candidate>,
    pub roles: BTreeMap<String, RolePolicy>,
    /// Exact, operator-recorded task-scoped authority. Grants narrow standing
    /// policy for their task; they never widen an unapproved template or scope.
    #[serde(default)]
    pub task_grants: BTreeMap<String, TaskGrant>,
}

/// One existing HC template and the facts the operator approved for it.
#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Candidate {
    #[serde(default)]
    pub capabilities: BTreeSet<String>,
    #[serde(default)]
    pub quality: u32,
    /// Absent means any machine; present restricts to the listed machine names.
    pub machines: Option<BTreeSet<String>>,
    pub projects: Option<BTreeSet<String>>,
    pub contexts: Option<BTreeSet<String>>,
    pub max_concurrent: Option<u32>,
    /// Non-secret operator reference for the account/credential context this
    /// complete profile is approved to use. Values are never echoed in decisions.
    pub account_context: Option<String>,
    /// Operation names this standing profile covers. Absent means ordinary
    /// launch operations are covered by the standing policy itself.
    pub operations: Option<BTreeSet<String>>,
    pub approved: Approval,
    /// Optional Remainder applicability mapping. Without it the selector uses
    /// the harness provider and conservative provider-included windows only.
    #[serde(default)]
    pub allowance: Option<AllowancePolicy>,
    /// Standing spend decisions. These are explicit operator authorizations,
    /// never inferred from balances or fast/slow product switches.
    #[serde(default)]
    pub spend: SpendPolicy,
}

/// Launch facts the operator approved. A template that drifts from them is ineligible.
#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Approval {
    /// Canonical absolute target the template's program must resolve to.
    pub executable: String,
    /// Resolved `env` wrapper path, or absent when the command uses no wrapper.
    #[serde(default)]
    pub env_wrapper: Option<String>,
    /// Permission profile requested by the argv as reported by `sum-route inspect`.
    pub permission: String,
    /// Effective permission after supported inherited-settings inspection. When
    /// absent, the request-bound `permission` is the complete approved posture.
    #[serde(default)]
    pub effective_permission: Option<String>,
    /// Required evidence class when the operator relies on inherited-settings inspection.
    #[serde(default)]
    pub permission_posture: Option<PermissionPosture>,
    /// Exact inherited permission configuration revision, when one is part of the profile.
    #[serde(default)]
    pub permission_config_digest: Option<String>,
    /// Required strict pin on the effective launch, including its operative body.
    pub launch_digest: String,
}

/// Exact authority for one bounded task attempt. Every scoped field must match;
/// omitted optional fields mean the grant requires that fact to be absent.
#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct TaskGrant {
    /// Private policy map key copied during parsing for non-secret authorization comparison.
    #[serde(skip)]
    pub grant_id: String,
    pub task_id: String,
    pub role: String,
    pub template: String,
    /// Complete template file revision observed when the operator authorized the task.
    pub template_revision: String,
    /// Launch/profile revision observed when the operator authorized the task.
    pub launch_digest: String,
    /// Canonical resolved executable authorized for this exact grant.
    #[serde(default)]
    pub executable: Option<String>,
    /// Resolved env wrapper authorized for this exact grant; absent means none.
    #[serde(default)]
    pub env_wrapper: Option<String>,
    /// Complete effective permission posture authorized for this exact grant.
    #[serde(default)]
    pub effective_permission: Option<String>,
    /// Evidence class observed when the operator authorized the task.
    #[serde(default)]
    pub permission_posture: Option<PermissionPosture>,
    #[serde(default)]
    pub permission_config_digest: Option<String>,
    /// Redacted launch-account evidence reference authorized for this exact grant.
    #[serde(default)]
    pub account_ref: Option<String>,
    #[serde(default)]
    pub account_context: Option<String>,
    /// Machine context authorized for this exact grant; absent means none.
    #[serde(default)]
    pub machine: Option<String>,
    /// Launch context authorized for this exact grant; absent means none.
    #[serde(default)]
    pub context: Option<String>,
    #[serde(default)]
    pub project: Option<String>,
    pub operation: String,
    /// Unix seconds after which the grant must not be reused.
    pub expires_at: Option<u64>,
    #[serde(default)]
    pub revoked: bool,
}

#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RolePolicy {
    /// Allowed templates for this role, most preferred first.
    pub preference: Vec<String>,
    #[serde(default)]
    pub min_quality: u32,
    #[serde(default)]
    pub require: BTreeSet<String>,
    #[serde(default)]
    pub fallback: Fallback,
    #[serde(default)]
    pub unknown_quota: UnknownQuota,
    #[serde(default)]
    pub quota: QuotaUse,
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Deserialize, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum Fallback {
    /// Any later eligible preference may serve when earlier ones cannot.
    #[default]
    Next,
    /// Only the first preference may serve.
    None,
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Deserialize, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum UnknownQuota {
    #[default]
    Allow,
    Deny,
}

#[derive(Debug, Clone, PartialEq, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub struct SpendPolicy {
    /// Included allowance is the preferred route when it is usable.
    #[serde(default = "default_true")]
    pub prefer_included: bool,
    #[serde(default)]
    pub paid: PaidSpend,
    #[serde(default)]
    pub saved_reset: SavedResetSpend,
}

impl Default for SpendPolicy {
    fn default() -> Self {
        Self {
            prefer_included: true,
            paid: PaidSpend::default(),
            saved_reset: SavedResetSpend::default(),
        }
    }
}

fn default_true() -> bool {
    true
}

#[derive(Debug, Clone, Default, PartialEq, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub struct PaidSpend {
    #[serde(default)]
    pub authorization: SpendAuthorization,
    /// Honest enforcement classification. Estimates are budgets for comparison,
    /// never represented as hard provider caps.
    #[serde(default)]
    pub enforcement: SpendEnforcement,
    #[serde(default)]
    pub estimate: Option<SpendEstimate>,
}

#[derive(Debug, Clone, PartialEq, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub struct SpendEstimate {
    pub amount: f64,
    pub unit: String,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub struct SavedResetSpend {
    #[serde(default)]
    pub capability: SavedResetCapability,
    #[serde(default)]
    pub authorization: SpendAuthorization,
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Deserialize, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum SpendAuthorization {
    #[default]
    Denied,
    Standing,
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Deserialize, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum SpendEnforcement {
    #[serde(rename = "provider-enforced")]
    ProviderEnforcedCap,
    #[serde(rename = "estimate-only")]
    EstimateOnly,
    #[serde(rename = "none")]
    #[default]
    NoEnforceableCap,
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Deserialize, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum SavedResetCapability {
    #[default]
    Unsupported,
    Supported,
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Deserialize, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum QuotaUse {
    /// Configured preference order alone ranks eligible candidates.
    #[default]
    Ignore,
    /// Among eligible candidates, available beats unknown beats low; preference breaks ties.
    PreferHeadroom,
}

impl Policy {
    pub fn parse(bytes: &[u8]) -> Result<Self, String> {
        let mut policy: Policy =
            serde_json::from_slice(bytes).map_err(|e| format!("routing policy: {e}"))?;
        for (grant_id, grant) in &mut policy.task_grants {
            grant.grant_id = grant_id.clone();
        }
        policy.validate()?;
        Ok(policy)
    }

    fn validate(&self) -> Result<(), String> {
        if self.version != POLICY_VERSION {
            return Err(format!(
                "routing policy: unsupported version {} (expected {POLICY_VERSION})",
                self.version
            ));
        }
        for (name, candidate) in &self.templates {
            if !valid_name(name) {
                return Err(format!("routing policy: invalid template name {name:?}"));
            }
            if !candidate.approved.executable.starts_with('/') {
                return Err(format!(
                    "routing policy: {name} approved.executable must be an absolute canonical target"
                ));
            }
            if let Some(wrapper) = &candidate.approved.env_wrapper
                && !wrapper.starts_with('/')
            {
                return Err(format!(
                    "routing policy: {name} approved.env_wrapper must be absolute"
                ));
            }
            if candidate.approved.permission.is_empty() {
                return Err(format!(
                    "routing policy: {name} approved.permission is empty"
                ));
            }
            if let Some(allowance) = &candidate.allowance {
                validate_allowance(&format!("routing policy: {name} allowance"), allowance)?;
            }
            if let Some(estimate) = &candidate.spend.paid.estimate
                && (!estimate.amount.is_finite()
                    || estimate.amount < 0.0
                    || estimate.unit.is_empty())
            {
                return Err(format!("routing policy: {name} paid estimate is invalid"));
            }
            if let Some(operations) = &candidate.operations
                && (operations.is_empty()
                    || operations.iter().any(|operation| operation.is_empty()))
            {
                return Err(format!(
                    "routing policy: {name} operations must be non-empty operation names"
                ));
            }
            if candidate
                .account_context
                .as_deref()
                .is_some_and(str::is_empty)
            {
                return Err(format!(
                    "routing policy: {name} account_context must be non-empty"
                ));
            }
            for (field, digest) in [
                ("launch_digest", Some(&candidate.approved.launch_digest)),
                (
                    "permission_config_digest",
                    candidate.approved.permission_config_digest.as_ref(),
                ),
            ] {
                if let Some(digest) = digest {
                    let hex = digest.strip_prefix("sha256:").unwrap_or("");
                    if hex.len() != 64 || !hex.chars().all(|c| c.is_ascii_hexdigit()) {
                        return Err(format!(
                            "routing policy: {name} approved.{field} must be a sha256 digest"
                        ));
                    }
                }
            }
        }
        for (role, rule) in &self.roles {
            if rule.preference.is_empty() {
                return Err(format!("routing policy: role {role} has no preference"));
            }
            let mut seen = BTreeSet::new();
            for name in &rule.preference {
                if !self.templates.contains_key(name) {
                    return Err(format!(
                        "routing policy: role {role} prefers undefined template {name}"
                    ));
                }
                if !seen.insert(name) {
                    return Err(format!("routing policy: role {role} lists {name} twice"));
                }
            }
        }
        for (id, grant) in &self.task_grants {
            if id.is_empty()
                || grant.task_id.is_empty()
                || grant.role.is_empty()
                || grant.operation.is_empty()
            {
                return Err(
                    "routing policy: task grant identifiers and operation are required".into(),
                );
            }
            if !self.roles.contains_key(&grant.role) {
                return Err(format!(
                    "routing policy: task grant {id} names an undefined role"
                ));
            }
            if !self.templates.contains_key(&grant.template) {
                return Err(format!(
                    "routing policy: task grant {id} names an undefined template"
                ));
            }
            for (field, digest) in [
                ("template_revision", Some(&grant.template_revision)),
                ("launch_digest", Some(&grant.launch_digest)),
                (
                    "permission_config_digest",
                    grant.permission_config_digest.as_ref(),
                ),
            ] {
                if let Some(digest) = digest {
                    let hex = digest.strip_prefix("sha256:").unwrap_or("");
                    if hex.len() != 64 || !hex.chars().all(|c| c.is_ascii_hexdigit()) {
                        return Err(format!(
                            "routing policy: task grant {id} {field} must be a sha256 digest"
                        ));
                    }
                }
            }
            if grant.expires_at == Some(0) {
                return Err(format!(
                    "routing policy: task grant {id} expires_at is invalid"
                ));
            }
        }
        Ok(())
    }
}

/// One role entry in the factory's private `helpers.json`.
#[derive(Debug, Clone)]
pub struct HelperEntry {
    pub template: Option<String>,
    pub argv: Option<Vec<String>>,
    /// Additive form: `{"auto": true}` opts the role into policy selection.
    pub auto: bool,
    pub allowance: Option<AllowancePolicy>,
}

pub type Helpers = BTreeMap<String, HelperEntry>;

/// A syntax-validated JSON value. Object members stay in order so duplicates in
/// a requested role remain visible to validation instead of being collapsed by
/// a map type. Conversion errors use only field names and expected types.
#[derive(Debug, Clone)]
enum JsonShape {
    Null,
    Bool(bool),
    Number(JsonNumber),
    String(String),
    Array(Vec<JsonShape>),
    Object(Vec<(String, JsonShape)>),
}

#[derive(Debug, Clone)]
enum JsonNumber {
    I64(i64),
    U64(u64),
    F64(f64),
}

impl JsonNumber {
    fn as_u64(&self) -> Option<u64> {
        match self {
            Self::I64(value) => u64::try_from(*value).ok(),
            Self::U64(value) => Some(*value),
            Self::F64(_) => None,
        }
    }
}

impl<'de> Deserialize<'de> for JsonShape {
    fn deserialize<D>(deserializer: D) -> Result<Self, D::Error>
    where
        D: Deserializer<'de>,
    {
        deserializer.deserialize_any(JsonShapeVisitor)
    }
}

struct JsonShapeVisitor;

impl<'de> Visitor<'de> for JsonShapeVisitor {
    type Value = JsonShape;

    fn expecting(&self, formatter: &mut fmt::Formatter) -> fmt::Result {
        formatter.write_str("any JSON value")
    }

    fn visit_bool<E>(self, value: bool) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        Ok(JsonShape::Bool(value))
    }

    fn visit_i64<E>(self, value: i64) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        Ok(JsonShape::Number(JsonNumber::I64(value)))
    }

    fn visit_u64<E>(self, value: u64) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        Ok(JsonShape::Number(JsonNumber::U64(value)))
    }

    fn visit_f64<E>(self, value: f64) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        Ok(JsonShape::Number(JsonNumber::F64(value)))
    }

    fn visit_str<E>(self, value: &str) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        Ok(JsonShape::String(value.to_string()))
    }

    fn visit_string<E>(self, value: String) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        Ok(JsonShape::String(value))
    }

    fn visit_unit<E>(self) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        Ok(JsonShape::Null)
    }

    fn visit_none<E>(self) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        Ok(JsonShape::Null)
    }

    fn visit_seq<A>(self, mut access: A) -> Result<Self::Value, A::Error>
    where
        A: SeqAccess<'de>,
    {
        let mut values = Vec::with_capacity(access.size_hint().unwrap_or(0));
        while let Some(value) = access.next_element::<JsonShape>()? {
            values.push(value);
        }
        Ok(JsonShape::Array(values))
    }

    fn visit_map<A>(self, mut access: A) -> Result<Self::Value, A::Error>
    where
        A: MapAccess<'de>,
    {
        let mut fields = Vec::with_capacity(access.size_hint().unwrap_or(0));
        while let Some(key) = access.next_key::<String>()? {
            let value = access.next_value::<JsonShape>()?;
            fields.push((key, value));
        }
        Ok(JsonShape::Object(fields))
    }
}

fn invalid<T, E>(message: &'static str) -> Result<T, E>
where
    E: de::Error,
{
    Err(E::custom(message))
}

/// Parsed `helpers.json` document structure. Role entries stay uninterpreted
/// here so one role-local error cannot reject an unrelated assignment.
pub struct HelpersDocument {
    roles: BTreeMap<String, JsonShape>,
}

impl<'de> Deserialize<'de> for HelpersDocument {
    fn deserialize<D>(deserializer: D) -> Result<Self, D::Error>
    where
        D: Deserializer<'de>,
    {
        deserializer.deserialize_any(HelpersDocumentVisitor)
    }
}

struct HelpersDocumentVisitor;

impl<'de> Visitor<'de> for HelpersDocumentVisitor {
    type Value = HelpersDocument;

    fn expecting(&self, formatter: &mut fmt::Formatter) -> fmt::Result {
        formatter.write_str("a helpers.json object")
    }

    fn visit_map<A>(self, mut access: A) -> Result<Self::Value, A::Error>
    where
        A: MapAccess<'de>,
    {
        let mut envelope_keys = BTreeSet::new();
        let mut legacy_roles = BTreeMap::new();
        let mut version = None;
        let mut versioned_roles = None;
        while let Some(key) = access.next_key::<String>()? {
            if !envelope_keys.insert(key.clone()) {
                return invalid("duplicate envelope key");
            }
            match key.as_str() {
                "version" => version = Some(access.next_value::<JsonShape>()?),
                "roles" => versioned_roles = Some(access.next_value_seed(RolesSeed)?),
                _ => {
                    let entry = access.next_value::<JsonShape>()?;
                    legacy_roles.insert(key, entry);
                }
            }
        }

        if version.is_some() || versioned_roles.is_some() {
            if !legacy_roles.is_empty() {
                return invalid("versioned document allows only version and roles");
            }
            let (Some(version), Some(roles)) = (version, versioned_roles) else {
                return invalid("versioned document allows only version and roles");
            };
            return match version {
                JsonShape::Number(number) if number.as_u64() == Some(HELPERS_VERSION as u64) => {
                    Ok(HelpersDocument { roles })
                }
                JsonShape::Number(_) => Err(<A::Error as de::Error>::custom(format!(
                    "unsupported version (expected {HELPERS_VERSION})"
                ))),
                _ => invalid("version must be a number"),
            };
        }
        Ok(HelpersDocument {
            roles: legacy_roles,
        })
    }

    fn visit_bool<E>(self, _: bool) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        invalid("top level must be an object")
    }

    fn visit_i64<E>(self, _: i64) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        invalid("top level must be an object")
    }

    fn visit_u64<E>(self, _: u64) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        invalid("top level must be an object")
    }

    fn visit_f64<E>(self, _: f64) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        invalid("top level must be an object")
    }

    fn visit_str<E>(self, _: &str) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        invalid("top level must be an object")
    }

    fn visit_string<E>(self, _: String) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        invalid("top level must be an object")
    }

    fn visit_unit<E>(self) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        invalid("top level must be an object")
    }

    fn visit_seq<A>(self, _: A) -> Result<Self::Value, A::Error>
    where
        A: SeqAccess<'de>,
    {
        invalid("top level must be an object")
    }
}

struct RolesSeed;

impl<'de> de::DeserializeSeed<'de> for RolesSeed {
    type Value = BTreeMap<String, JsonShape>;

    fn deserialize<D>(self, deserializer: D) -> Result<Self::Value, D::Error>
    where
        D: Deserializer<'de>,
    {
        deserializer.deserialize_any(RolesVisitor)
    }
}

struct RolesVisitor;

impl<'de> Visitor<'de> for RolesVisitor {
    type Value = BTreeMap<String, JsonShape>;

    fn expecting(&self, formatter: &mut fmt::Formatter) -> fmt::Result {
        formatter.write_str("a helpers.json roles object")
    }

    fn visit_map<A>(self, mut access: A) -> Result<Self::Value, A::Error>
    where
        A: MapAccess<'de>,
    {
        let mut roles = BTreeMap::new();
        let mut seen = BTreeSet::new();
        while let Some(role) = access.next_key::<String>()? {
            if !seen.insert(role.clone()) {
                return invalid("duplicate role");
            }
            let entry = access.next_value::<JsonShape>()?;
            roles.insert(role, entry);
        }
        Ok(roles)
    }

    fn visit_bool<E>(self, _: bool) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        invalid("roles must be an object")
    }

    fn visit_i64<E>(self, _: i64) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        invalid("roles must be an object")
    }

    fn visit_u64<E>(self, _: u64) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        invalid("roles must be an object")
    }

    fn visit_f64<E>(self, _: f64) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        invalid("roles must be an object")
    }

    fn visit_str<E>(self, _: &str) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        invalid("roles must be an object")
    }

    fn visit_string<E>(self, _: String) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        invalid("roles must be an object")
    }

    fn visit_unit<E>(self) -> Result<Self::Value, E>
    where
        E: de::Error,
    {
        invalid("roles must be an object")
    }

    fn visit_seq<A>(self, _: A) -> Result<Self::Value, A::Error>
    where
        A: SeqAccess<'de>,
    {
        invalid("roles must be an object")
    }
}

impl HelpersDocument {
    pub fn parse(bytes: &[u8]) -> Result<Self, String> {
        serde_json::from_slice(bytes).map_err(|e| format!("helpers.json: {e}"))
    }

    /// Validates and returns only the requested role entry.
    pub fn helper_for_role(&self, role: &str) -> Result<Option<HelperEntry>, String> {
        let Some(raw) = self.roles.get(role) else {
            return Ok(None);
        };
        let entry = helper_entry_from_shape(role, raw)?;
        validate_helper(role, &entry)?;
        Ok(Some(entry))
    }
}

fn json_shape_value(shape: &JsonShape) -> Result<serde_json::Value, String> {
    match shape {
        JsonShape::Null => Ok(serde_json::Value::Null),
        JsonShape::Bool(value) => Ok((*value).into()),
        JsonShape::Number(JsonNumber::I64(value)) => Ok((*value).into()),
        JsonShape::Number(JsonNumber::U64(value)) => Ok((*value).into()),
        JsonShape::Number(JsonNumber::F64(value)) => serde_json::Number::from_f64(*value)
            .map(serde_json::Value::Number)
            .ok_or_else(|| "non-finite number".to_string()),
        JsonShape::String(value) => Ok(value.clone().into()),
        JsonShape::Array(items) => items
            .iter()
            .map(json_shape_value)
            .collect::<Result<Vec<_>, _>>()
            .map(serde_json::Value::Array),
        JsonShape::Object(fields) => {
            let mut object = serde_json::Map::new();
            for (key, value) in fields {
                if object.contains_key(key) {
                    return Err("contains a duplicate field".into());
                }
                object.insert(key.clone(), json_shape_value(value)?);
            }
            Ok(serde_json::Value::Object(object))
        }
    }
}

fn helper_entry_from_shape(role: &str, raw: &JsonShape) -> Result<HelperEntry, String> {
    let JsonShape::Object(fields) = raw else {
        return Err(format!("helpers.json: role {role} must be an object"));
    };
    let mut seen = BTreeSet::new();
    let mut template = None;
    let mut argv = None;
    let mut auto = false;
    let mut allowance = None;
    for (field, value) in fields {
        if !seen.insert(field.as_str()) {
            return Err(format!(
                "helpers.json: role {role} contains a duplicate field"
            ));
        }
        match field.as_str() {
            "template" => {
                let JsonShape::String(value) = value else {
                    return Err(format!(
                        "helpers.json: role {role} field template must be a string"
                    ));
                };
                template = Some(value.clone());
            }
            "argv" => {
                let JsonShape::Array(items) = value else {
                    return Err(format!(
                        "helpers.json: role {role} field argv must be an array of strings"
                    ));
                };
                let mut command = Vec::with_capacity(items.len());
                for item in items {
                    let JsonShape::String(item) = item else {
                        return Err(format!(
                            "helpers.json: role {role} field argv must be an array of strings"
                        ));
                    };
                    command.push(item.clone());
                }
                argv = Some(command);
            }
            "auto" => {
                let JsonShape::Bool(value) = value else {
                    return Err(format!(
                        "helpers.json: role {role} field auto must be a boolean"
                    ));
                };
                auto = *value;
            }
            "allowance" => {
                if !matches!(value, JsonShape::Object(_)) {
                    return Err(format!(
                        "helpers.json: role {role} field allowance must be an object"
                    ));
                }
                let raw = json_shape_value(value)
                    .map_err(|err| format!("helpers.json: role {role} field allowance {err}"))?;
                allowance = Some(serde_json::from_value(raw).map_err(|err| {
                    format!("helpers.json: role {role} field allowance is invalid: {err}")
                })?);
            }
            _ => {
                return Err(format!(
                    "helpers.json: role {role} contains an unknown field"
                ));
            }
        }
    }
    Ok(HelperEntry {
        template,
        argv,
        auto,
        allowance,
    })
}

fn validate_allowance(label: &str, allowance: &AllowancePolicy) -> Result<(), String> {
    if let Some(provider) = &allowance.provider
        && !matches!(provider.as_str(), "codex" | "grok" | "devin")
    {
        return Err(format!("{label}.provider is unsupported"));
    }
    for (field, value) in [
        ("reserve_percent", allowance.reserve_percent),
        ("reserve_amount", allowance.reserve_amount),
    ] {
        if value.is_some_and(|v| !v.is_finite() || v < 0.0) {
            return Err(format!(
                "{label}.{field} must be a finite non-negative number"
            ));
        }
    }
    if allowance.windows.iter().any(|window| window.is_empty()) {
        return Err(format!("{label}.windows entries must be nonempty"));
    }
    Ok(())
}

fn validate_helper(role: &str, entry: &HelperEntry) -> Result<(), String> {
    let fixed = entry.template.is_some() || entry.argv.is_some();
    if entry.auto && fixed {
        return Err(format!(
            "helpers.json: role {role} mixes auto with a fixed template or argv"
        ));
    }
    if !entry.auto && !fixed {
        return Err(format!("helpers.json: role {role} has no launch setting"));
    }
    if let Some(name) = &entry.template
        && !valid_name(name)
    {
        return Err(format!(
            "helpers.json: role {role} has an invalid template name"
        ));
    }
    if let Some(argv) = &entry.argv
        && argv.first().is_none_or(|p| !p.starts_with('/'))
    {
        return Err(format!(
            "helpers.json: role {role} argv must start with an absolute executable"
        ));
    }
    if entry.allowance.is_some() && (entry.auto || entry.template.is_some()) {
        return Err(format!(
            "helpers.json: role {role} allowance is only valid for a fixed argv entry"
        ));
    }
    if let Some(allowance) = &entry.allowance {
        validate_allowance(&format!("helpers.json: role {role} allowance"), allowance)?;
    }
    Ok(())
}

/// Strictly parses every role entry. The command interface uses
/// `HelpersDocument::helper_for_role` instead so sibling roles stay isolated.
pub fn parse_helpers(bytes: &[u8]) -> Result<Helpers, String> {
    let document = HelpersDocument::parse(bytes)?;
    let mut helpers = Helpers::new();
    for role in document.roles.keys() {
        if let Some(entry) = document.helper_for_role(role)? {
            helpers.insert(role.clone(), entry);
        }
    }
    Ok(helpers)
}

/// Normalized capacity observations. Producing them is the quota issue's job;
/// this selector only consumes the shape and never reads providers itself.
#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Facts {
    pub version: u32,
    #[serde(default)]
    pub templates: BTreeMap<String, TemplateFacts>,
}

#[derive(Debug, Clone, Default, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct TemplateFacts {
    #[serde(default)]
    pub quota: Quota,
    /// Live assignments already using this template, when known.
    pub active: Option<u32>,
    /// Opaque, non-secret reference to the observation that produced these facts.
    #[serde(rename = "ref")]
    pub reference: Option<String>,
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Deserialize, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum Quota {
    Available,
    Low,
    Exhausted,
    #[default]
    Unknown,
}

impl Facts {
    pub fn parse(bytes: &[u8]) -> Result<Self, String> {
        let facts: Facts = serde_json::from_slice(bytes).map_err(|e| format!("facts: {e}"))?;
        if facts.version != FACTS_VERSION {
            return Err(format!(
                "facts: unsupported version {} (expected {FACTS_VERSION})",
                facts.version
            ));
        }
        Ok(facts)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const MINIMAL: &str = r#"{"version":1,
      "templates":{"a":{"approved":{"executable":"/bin/a","permission":"inherited","launch_digest":"sha256:0000000000000000000000000000000000000000000000000000000000000000"}}},
      "roles":{"build":{"preference":["a"]}}}"#;

    #[test]
    fn parses_minimal_policy_with_defaults() {
        let policy = Policy::parse(MINIMAL.as_bytes()).unwrap();
        let rule = &policy.roles["build"];
        assert_eq!(rule.fallback, Fallback::Next);
        assert_eq!(rule.unknown_quota, UnknownQuota::Allow);
        assert_eq!(rule.quota, QuotaUse::Ignore);
    }

    #[test]
    fn rejects_unsafe_or_ambiguous_policies() {
        let cases = [
            MINIMAL.replace("\"version\":1", "\"version\":2"),
            MINIMAL.replace("\"preference\":[\"a\"]", "\"preference\":[\"b\"]"),
            MINIMAL.replace("\"preference\":[\"a\"]", "\"preference\":[\"a\",\"a\"]"),
            MINIMAL.replace("\"preference\":[\"a\"]", "\"preference\":[]"),
            MINIMAL.replace("/bin/a", "bin/a"),
            MINIMAL.replace("\"approved\"", "\"qualty\":1,\"approved\""),
            MINIMAL.replace("\"preference\"", "\"fallback\":\"any\",\"preference\""),
        ];
        for case in cases {
            assert!(Policy::parse(case.as_bytes()).is_err(), "{case}");
        }
    }

    #[test]
    fn helpers_keep_fixed_pins_and_accept_auto() {
        let helpers = parse_helpers(
            br#"{"build":{"template":"b"},"review":{"argv":["/bin/r"]},"repair":{"auto":true}}"#,
        )
        .unwrap();
        assert_eq!(helpers["build"].template.as_deref(), Some("b"));
        assert!(helpers["repair"].auto);
        for bad in [
            r#"{"build":{"auto":true,"template":"b"}}"#,
            r#"{"build":{}}"#,
            r#"{"build":{"argv":["rel"]}}"#,
            r#"{"build":{"template":"../x"}}"#,
        ] {
            assert!(parse_helpers(bad.as_bytes()).is_err(), "{bad}");
        }
    }

    #[test]
    fn strict_helper_parse_rejects_duplicates_without_echoing_values() {
        for bad in [
            r#"{"build":{"template":"a","template":"b"}}"#,
            r#"{"version":1,"roles":{"build":{"template":"a","template":"b"}}}"#,
            r#"{"version":2,"version":1,"roles":{"build":{"template":"a"}}}"#,
            r#"{"version":1,"roles":{"build":{"template":"a"},"build":{"template":"b"}}}"#,
            r#"{"build":{"template":"a"},"build":{"template":"b"}}"#,
            r#"{"build":{"template":"a"},"review":{"template":"x","template":"y"}}"#,
        ] {
            let err = parse_helpers(bad.as_bytes()).unwrap_err();
            assert!(err.contains("duplicate"), "{bad}: {err}");
        }

        let err = parse_helpers(
            br#"{"build":{"argv":"env SECRET=PRIVATE_ENV_SECRET_MARKER_991 devin"}}"#,
        )
        .unwrap_err();
        assert!(
            err.contains("role build field argv must be an array of strings"),
            "{err}"
        );
        assert!(!err.contains("PRIVATE_ENV_SECRET_MARKER_991"), "{err}");
    }

    #[test]
    fn facts_default_to_unknown() {
        let facts = Facts::parse(br#"{"version":1,"templates":{"a":{"active":1}}}"#).unwrap();
        assert_eq!(facts.templates["a"].quota, Quota::Unknown);
        assert!(Facts::parse(br#"{"version":1,"templates":{"a":{"quota":"plenty"}}}"#).is_err());
    }
}
