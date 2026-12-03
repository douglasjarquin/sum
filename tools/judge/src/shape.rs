//! Shape preflight for JSON values crossing the CLI trust boundary.
//!
//! Serde can deserialize a struct from either an object or a positional array.
//! These helpers reject arrays at every struct-typed boundary before typed
//! deserialization while preserving arrays for genuinely list-valued fields.

use crate::UseId;
use serde_json::{Map, Value};

fn object<'a>(value: &'a Value, path: &str) -> Result<&'a Map<String, Value>, String> {
    value
        .as_object()
        .ok_or_else(|| format!("{path} must be a JSON object"))
}

fn nested<'a>(
    parent: &'a Map<String, Value>,
    key: &str,
    path: &str,
) -> Result<Option<&'a Map<String, Value>>, String> {
    parent
        .get(key)
        .filter(|value| !value.is_null())
        .map(|value| object(value, &format!("{path}.{key}")))
        .transpose()
}

fn map_member(parent: &Map<String, Value>, key: &str, path: &str) -> Result<(), String> {
    if let Some(value) = parent.get(key).filter(|value| !value.is_null()) {
        object(value, &format!("{path}.{key}"))?;
    }
    Ok(())
}

fn policy_shape(value: &Value, path: &str) -> Result<(), String> {
    object(value, path)?;
    Ok(())
}

fn judgment_result_shape(value: &Value, path: &str) -> Result<(), String> {
    let result = object(value, path)?;
    if let Some(failure) = result.get("failure").filter(|value| !value.is_null()) {
        object(failure, &format!("{path}.failure"))?;
    }
    if let Some(usage) = result.get("extra_usage").filter(|value| !value.is_null()) {
        let usage = object(usage, &format!("{path}.extra_usage"))?;
        map_member(usage, "fields", &format!("{path}.extra_usage"))?;
    }
    if let Some(attempts) = result.get("attempts").and_then(Value::as_array) {
        for (index, attempt) in attempts.iter().enumerate() {
            let attempt_path = format!("{path}.attempts[{index}]");
            let attempt = object(attempt, &attempt_path)?;
            if let Some(failure) = attempt.get("failure").filter(|value| !value.is_null()) {
                object(failure, &format!("{attempt_path}.failure"))?;
            }
            if let Some(usage) = attempt.get("extra_usage").filter(|value| !value.is_null()) {
                let usage = object(usage, &format!("{attempt_path}.extra_usage"))?;
                map_member(usage, "fields", &format!("{attempt_path}.extra_usage"))?;
            }
        }
    }
    Ok(())
}

/// Validate struct-object boundaries in one generic judgment request.
pub fn ensure_judgment_request_shape(value: &Value) -> Result<(), String> {
    let request = object(value, "request")?;
    if let Some(policy) = nested(request, "policy", "request")? {
        policy_shape(&Value::Object(policy.clone()), "request.policy")?;
    }
    map_member(request, "facts", "request")?;
    Ok(())
}

fn preference_input_shape(input: &Map<String, Value>, path: &str) -> Result<(), String> {
    if let Some(options) = input.get("options").and_then(Value::as_array) {
        for (index, option) in options.iter().enumerate() {
            let option_path = format!("{path}.options[{index}]");
            let option = object(option, &option_path)?;
            map_member(option, "attributes", &option_path)?;
        }
    }
    Ok(())
}

/// Validate struct-object boundaries in the use-specific consumer input.
pub fn ensure_consumer_input_shape(use_id: UseId, input: &Value) -> Result<(), String> {
    let path = "input";
    let input = object(input, path)?;
    match use_id {
        UseId::Reviewer | UseId::Computer => preference_input_shape(input, path),
        _ => {
            map_member(input, "routes", path)?;
            Ok(())
        }
    }
}

/// Validate struct-object boundaries in one consumer invocation.
pub fn ensure_consumer_invocation_shape(value: &Value) -> Result<(), String> {
    let invocation = object(value, "invocation")?;
    if let Some(policy) = nested(invocation, "policy", "invocation")? {
        policy_shape(&Value::Object(policy.clone()), "invocation.policy")?;
    }
    map_member(invocation, "facts", "invocation")?;
    if let (Some(use_id), Some(input)) = (
        invocation
            .get("use_id")
            .and_then(|value| serde_json::from_value::<UseId>(value.clone()).ok()),
        invocation.get("input"),
    ) {
        ensure_consumer_input_shape(use_id, input)?;
    } else if invocation.contains_key("input") {
        object(&invocation["input"], "invocation.input")?;
    }
    Ok(())
}

fn consumer_report_shape(value: &Value, path: &str) -> Result<(), String> {
    let report = object(value, path)?;
    if let Some(activation) = nested(report, "activation", path)? {
        map_member(activation, "details", &format!("{path}.activation"))?;
    }
    if let Some(judgment) = report.get("judgment").filter(|value| !value.is_null()) {
        judgment_result_shape(judgment, &format!("{path}.judgment"))?;
    }
    if let Some(application) = report.get("application").filter(|value| !value.is_null()) {
        object(application, &format!("{path}.application"))?;
    }
    if let Some(continuation) = nested(report, "continuation", path)? {
        map_member(continuation, "details", &format!("{path}.continuation"))?;
    }
    map_member(report, "revisions", path)?;
    Ok(())
}

fn authority_shape(value: &Value, path: &str) -> Result<(), String> {
    let authority = object(value, path)?;
    map_member(authority, "revisions", path)?;
    Ok(())
}

/// Validate struct-object boundaries in one consumer-apply request.
pub fn ensure_consumer_apply_shape(value: &Value) -> Result<(), String> {
    let apply = object(value, "consumer_apply")?;
    if let Some(invocation) = apply.get("invocation") {
        ensure_consumer_invocation_shape(invocation)?;
    }
    if let Some(report) = apply.get("report") {
        consumer_report_shape(report, "consumer_apply.report")?;
    }
    if let Some(authority) = apply.get("current_authority") {
        authority_shape(authority, "consumer_apply.current_authority")?;
    }
    Ok(())
}
