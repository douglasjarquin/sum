//! CLI regressions for Remainder provenance, applicability, and admission handoff.

#[path = "common/mod.rs"]
mod common;

use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::process::Command;

use sum_route::template;
const REFERENCE: &str = "sbv1_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";

struct Lab {
    root: PathBuf,
    templates: PathBuf,
    candidates: BTreeMap<String, serde_json::Value>,
}

impl Lab {
    fn new() -> Self {
        let root = common::canonical_fixture_root("remainder-repair");
        fs::create_dir_all(root.join("templates")).unwrap();
        for provider in ["grok", "devin"] {
            let program = root.join(provider);
            fs::write(&program, "#!/bin/sh\nexit 0\n").unwrap();
            fs::set_permissions(&program, fs::Permissions::from_mode(0o755)).unwrap();
        }
        Lab {
            templates: root.join("templates"),
            root,
            candidates: BTreeMap::new(),
        }
    }

    fn template(
        &mut self,
        name: &str,
        provider: &str,
        env: &[(&str, &str)],
        allowance: serde_json::Value,
    ) {
        let mut argv = Vec::new();
        if !env.is_empty() {
            argv.push("/usr/bin/env".to_string());
            argv.extend(env.iter().map(|(key, value)| format!("{key}={value}")));
        }
        argv.push(self.root.join(provider).to_string_lossy().into_owned());
        argv.extend([
            "--permission-mode".to_string(),
            if provider == "grok" {
                "bypassPermissions"
            } else {
                "dangerous"
            }
            .to_string(),
        ]);
        let command = argv
            .iter()
            .map(|part| format!("'{}'", part.replace('\'', "'\\''")))
            .collect::<Vec<_>>()
            .join(" ");
        fs::write(
            self.templates.join(format!("{name}.md")),
            format!("---\ncommand: {command}\nsubmit: enter\n---\nSynthetic fixture.\n"),
        )
        .unwrap();
        let loaded = template::load(&self.templates, name).unwrap();
        let facts = template::inspect(&loaded).unwrap();
        let mut approved = serde_json::json!({
            "executable": facts.executable,
            "permission": facts.permission,
            "launch_digest": facts.launch_digest,
        });
        if let Some(wrapper) = facts.env_wrapper {
            approved["env_wrapper"] = wrapper.into();
        }
        let mut candidate = serde_json::json!({
            "capabilities": [],
            "quality": 3,
            "approved": approved,
        });
        if !allowance.is_null() {
            candidate["allowance"] = allowance;
        }
        self.candidates.insert(name.to_string(), candidate);
    }

    fn policy(&self, preference: &[&str], fallback: &str, unknown_quota: &str) -> PathBuf {
        let policy = serde_json::json!({
            "version": 1,
            "templates": self.candidates,
            "roles": {"build": {"preference": preference, "fallback": fallback, "unknown_quota": unknown_quota}},
        });
        let path = self.root.join("policy.json");
        fs::write(&path, serde_json::to_string_pretty(&policy).unwrap()).unwrap();
        path
    }

    fn select(&self, policy: &Path, extra: &[String]) -> (i32, serde_json::Value, String) {
        let mut args = vec![
            "select".to_string(),
            "--role".into(),
            "build".into(),
            "--policy".into(),
            policy.to_string_lossy().into_owned(),
            "--templates-dir".into(),
            self.templates.to_string_lossy().into_owned(),
        ];
        args.extend(extra.iter().cloned());
        let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
            .args(args)
            .output()
            .unwrap();
        (
            output.status.code().unwrap(),
            serde_json::from_slice(&output.stdout).unwrap_or(serde_json::json!({})),
            String::from_utf8_lossy(&output.stderr).into_owned(),
        )
    }

    fn write_json(&self, name: &str, value: serde_json::Value) -> PathBuf {
        let path = self.root.join(name);
        fs::write(&path, serde_json::to_string(&value).unwrap()).unwrap();
        path
    }

    fn producer(&self, body: &str) -> PathBuf {
        let path = self.root.join("remainder");
        fs::write(&path, format!("#!/bin/sh\n{body}")).unwrap();
        fs::set_permissions(&path, fs::Permissions::from_mode(0o755)).unwrap();
        path
    }
}

fn observation(provider: &str) -> serde_json::Value {
    serde_json::json!({
        "schema_version": "v1",
        "provider": provider,
        "profile": "default",
        "account": {"binding": "verified", "last_observed": "fixture-account"},
        "source": {"kind": "fixture", "name": "fixture-source"},
        "observed_at": sum_route::remainder::current_time(),
        "freshness": "fresh",
        "outcome": "complete",
        "windows": [{
            "id": if provider == "grok" { "credits" } else { "daily" },
            "scope": "account",
            "unit": "percent",
            "limits": [{"id": "remaining", "field": "remaining", "state": "defined", "amount": 75}]
        }]
    })
}

fn envelope(
    observation: Option<&serde_json::Value>,
    outcome: &str,
    window_meta: serde_json::Value,
) -> serde_json::Value {
    let (observations, metadata) = if let Some(observation) = observation {
        (
            vec![observation.clone()],
            vec![serde_json::json!({
                "provider": observation["provider"],
                "profile": observation["profile"],
                "observed_at": observation["observed_at"],
                "source_binding": {"status": "established", "reference": REFERENCE},
                "windows": window_meta,
            })],
        )
    } else {
        (Vec::new(), Vec::new())
    };
    serde_json::json!({
        "schema_version": "v2",
        "outcome": outcome,
        "observations": observations,
        "observation_metadata": metadata,
        "diagnostics": [],
    })
}

fn candidate<'a>(decision: &'a serde_json::Value, name: &str) -> &'a serde_json::Value {
    decision["candidates"]
        .as_array()
        .unwrap()
        .iter()
        .find(|candidate| candidate["template"] == name)
        .unwrap()
}

#[test]
fn cli_custom_and_ambient_collection_contexts_never_mix_and_fallback_none_freezes_set() {
    let mut lab = Lab::new();
    lab.template("ambient", "grok", &[], serde_json::Value::Null);
    lab.template(
        "custom",
        "grok",
        &[("GROK_HOME", "/fixture/custom")],
        serde_json::json!({"context": "custom"}),
    );
    let live = lab.write_json("live.json", observation("grok"));
    let calls = lab.root.join("calls");
    let fake = lab.producer(&format!(
        "printf '%s\\n' \"${{GROK_HOME:-ambient}}\" >> '{}'\nif [ \"$GROK_HOME\" = /fixture/custom ]; then cat '{}'; else exit 1; fi\n",
        calls.display(),
        live.display()
    ));
    let policy = lab.policy(&["ambient", "custom"], "next", "deny");
    let live_args = vec![
        "--remainder-live".into(),
        "grok".into(),
        "--remainder-bin".into(),
        fake.to_string_lossy().into_owned(),
    ];
    let (code, decision, stderr) = lab.select(&policy, &live_args);
    assert_eq!(code, 0, "{stderr}: {decision}");
    assert_eq!(decision["template"], "custom");
    assert_eq!(
        candidate(&decision, "ambient")["allowance"]["status"],
        "unavailable"
    );
    assert_eq!(
        candidate(&decision, "custom")["allowance"]["status"],
        "fresh"
    );

    let fake = lab.producer(&format!(
        "printf '%s\\n' \"${{GROK_HOME:-ambient}}\" >> '{}'\nif [ -z \"${{GROK_HOME:-}}\" ]; then cat '{}'; else exit 1; fi\n",
        calls.display(),
        live.display()
    ));
    let live_args = vec![
        "--remainder-live".into(),
        "grok".into(),
        "--remainder-bin".into(),
        fake.to_string_lossy().into_owned(),
    ];
    let (_, decision, _) = lab.select(&policy, &live_args);
    assert_eq!(
        candidate(&decision, "ambient")["allowance"]["status"],
        "fresh",
        "{decision}"
    );
    assert_eq!(
        candidate(&decision, "custom")["allowance"]["status"],
        "unavailable",
        "{decision}"
    );

    fs::remove_file(&calls).unwrap();
    let policy = lab.policy(&["ambient", "custom"], "none", "deny");
    let (_, _, _) = lab.select(&policy, &live_args);
    let collected = fs::read_to_string(&calls).unwrap_or_default();
    assert_eq!(collected, "ambient\n", "{collected}");
}

#[test]
fn cli_custom_devin_file_evidence_and_exact_reference_provenance_fail_closed() {
    for (key, value) in [
        ("XDG_DATA_HOME", "/fixture/xdg"),
        ("DEVIN_CREDENTIALS", "/fixture/credentials.json"),
    ] {
        let mut lab = Lab::new();
        lab.template(
            "custom-devin",
            "devin",
            &[(key, value)],
            serde_json::json!({"context": "custom"}),
        );
        let evidence = lab.write_json("untagged.json", observation("devin"));
        let policy = lab.policy(&["custom-devin"], "next", "deny");
        let (code, decision, _) = lab.select(
            &policy,
            &[
                "--remainder-file".into(),
                evidence.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 3, "{key}: {decision}");
        assert_eq!(
            candidate(&decision, "custom-devin")["allowance"]["status"],
            "unknown",
            "{key}: {decision}"
        );
    }

    let mut lab = Lab::new();
    lab.template(
        "exact-a",
        "grok",
        &[("GROK_HOME", "/fixture/exact-a")],
        serde_json::json!({"context": REFERENCE}),
    );
    lab.template(
        "exact-b",
        "grok",
        &[("GROK_HOME", "/fixture/exact-b")],
        serde_json::json!({"context": REFERENCE}),
    );
    let mut tagged = envelope(
        Some(&observation("grok")),
        "complete",
        serde_json::json!({}),
    );
    let live = lab.write_json("exact-live.json", tagged.clone());
    let fake = lab.producer(&format!(
        "if [ \"$GROK_HOME\" = /fixture/exact-a ]; then cat '{}'; else exit 1; fi\n",
        live.display()
    ));
    let policy = lab.policy(&["exact-a", "exact-b"], "next", "deny");
    let (code, decision, stderr) = lab.select(
        &policy,
        &[
            "--remainder-live".into(),
            "grok".into(),
            "--remainder-bin".into(),
            fake.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 0, "{stderr}: {decision}");
    let a = candidate(&decision, "exact-a");
    let b = candidate(&decision, "exact-b");
    assert_eq!(a["allowance"]["status"], "fresh", "{decision}");
    assert_eq!(b["allowance"]["status"], "unavailable", "{decision}");
    tagged["observations"][0]
        .as_object_mut()
        .unwrap()
        .remove(sum_route::remainder::COLLECTION_CONTEXT_KEY);
    let untagged = lab.write_json("exact-untagged.json", tagged);
    let (code, decision, _) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            untagged.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 3, "{decision}");
    assert_eq!(
        candidate(&decision, "exact-a")["allowance"]["status"],
        "unknown"
    );
}

#[test]
fn cli_linked_missing_constraint_is_unknown_and_paid_link_stays_out_of_included_allowance() {
    let mut lab = Lab::new();
    lab.template("ambient", "grok", &[], serde_json::Value::Null);
    let policy = lab.policy(&["ambient"], "next", "deny");

    let missing_meta = serde_json::json!({
        "credits": {"category": "quota", "pool": {"status": "established", "jointly_limits": ["missing"]}}
    });
    let missing = lab.write_json(
        "missing-link.json",
        envelope(Some(&observation("grok")), "complete", missing_meta),
    );
    let (code, decision, _) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            missing.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 3, "{decision}");
    assert_eq!(
        candidate(&decision, "ambient")["allowance"]["value"],
        "unknown"
    );

    let mut paid_observation = observation("grok");
    paid_observation["windows"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "id": "prepaid",
            "scope": "account",
            "unit": "credits",
            "limits": [{"id": "remaining", "field": "remaining", "state": "zero", "amount": 0}]
        }));
    let paid_meta = serde_json::json!({
        "credits": {"category": "quota", "pool": {"status": "established", "jointly_limits": ["prepaid"]}}
    });
    let paid = lab.write_json(
        "paid-link.json",
        envelope(Some(&paid_observation), "complete", paid_meta),
    );
    let (code, decision, stderr) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            paid.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 0, "{stderr}: {decision}");
    assert_eq!(
        candidate(&decision, "ambient")["allowance"]["value"],
        "defined"
    );
}

#[test]
fn cli_foreign_provider_mapping_and_every_unit_reserve_fail_closed() {
    let mut lab = Lab::new();
    lab.template(
        "foreign",
        "devin",
        &[],
        serde_json::json!({"provider": "grok"}),
    );
    let evidence = lab.write_json("grok.json", observation("grok"));
    let policy = lab.policy(&["foreign"], "next", "deny");
    let (code, decision, _) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            evidence.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 3, "{decision}");
    let foreign = candidate(&decision, "foreign");
    assert_eq!(foreign["allowance"]["status"], "unknown");
    assert!(
        foreign["reasons"]
            .as_array()
            .unwrap()
            .iter()
            .any(|reason| reason == "allowance-provider-foreign"),
        "{foreign}"
    );

    let mut lab = Lab::new();
    lab.template(
        "mixed-units",
        "devin",
        &[],
        serde_json::json!({"windows": ["daily", "acu"], "reserve_amount": 5.0}),
    );
    let mut mixed = observation("devin");
    mixed["windows"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "id": "acu",
            "scope": "account",
            "unit": "acu",
            "limits": [{"id": "remaining", "field": "remaining", "state": "defined", "amount": 1}]
        }));
    let evidence = lab.write_json("mixed.json", mixed);
    let policy = lab.policy(&["mixed-units"], "next", "deny");
    let (code, decision, _) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            evidence.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 3, "{decision}");
    let mixed = candidate(&decision, "mixed-units");
    assert_eq!(mixed["allowance"]["reserve_blocked"], true);
    assert!(
        mixed["reasons"]
            .as_array()
            .unwrap()
            .iter()
            .any(|reason| reason == "allowance-reserve-blocked"),
        "{mixed}"
    );
}

#[test]
fn cli_scoped_unavailable_outcomes_survive_file_live_and_mixed_merges() {
    let mut lab = Lab::new();
    lab.template("ambient-grok", "grok", &[], serde_json::Value::Null);
    lab.template("ambient-devin", "devin", &[], serde_json::Value::Null);
    let policy = lab.policy(&["ambient-grok", "ambient-devin"], "next", "deny");

    let unscoped = lab.write_json(
        "unscoped.json",
        envelope(None, "unavailable", serde_json::json!({})),
    );
    let (code, decision, _) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            unscoped.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 3, "{decision}");
    for name in ["ambient-grok", "ambient-devin"] {
        assert_eq!(
            candidate(&decision, name)["allowance"]["status"],
            "unknown",
            "{name}"
        );
    }

    let mut mixed = envelope(Some(&observation("grok")), "partial", serde_json::json!({}));
    mixed["diagnostics"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "category": "quota_collection_failure",
            "origin": "provider",
            "scope": "collection",
            "provider": "devin",
            "profile": "default",
            "message": "synthetic unavailable provider"
        }));
    let mixed = lab.write_json("mixed-outcome.json", mixed);
    let (_, decision, _) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            mixed.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(
        candidate(&decision, "ambient-devin")["allowance"]["status"],
        "unavailable"
    );
    assert_eq!(
        candidate(&decision, "ambient-grok")["allowance"]["status"],
        "fresh"
    );

    let empty = lab.write_json(
        "empty-unavailable.json",
        envelope(None, "unavailable", serde_json::json!({})),
    );
    let fake = lab.producer(&format!("cat '{}'\nexit 1\n", empty.display()));
    let policy = lab.policy(&["ambient-grok"], "next", "deny");
    let (code, decision, _) = lab.select(
        &policy,
        &[
            "--remainder-live".into(),
            "grok".into(),
            "--remainder-bin".into(),
            fake.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 3, "{decision}");
    assert_eq!(
        candidate(&decision, "ambient-grok")["allowance"]["status"],
        "unavailable"
    );
}

#[test]
fn cli_live_mixed_v2_scoped_failure_stays_exact_and_does_not_leak_to_uninvoked_ambient() {
    let mut lab = Lab::new();
    lab.template("ambient", "grok", &[], serde_json::Value::Null);
    lab.template(
        "custom",
        "grok",
        &[("GROK_HOME", "/fixture/custom")],
        serde_json::json!({"context": "custom"}),
    );
    let mut mixed = envelope(
        Some(&observation("devin")),
        "partial",
        serde_json::json!({}),
    );
    mixed["diagnostics"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "category": "quota_collection_failure",
            "origin": "provider",
            "scope": "collection",
            "provider": "grok",
            "profile": "default",
            "failure_kind": "transient",
            "retry_at": "2999-01-01T00:00:00Z",
            "provider_retry_at": "2999-01-01T00:00:30Z",
            "message": "synthetic unavailable provider"
        }));
    let evidence = lab.write_json("mixed-live.json", mixed);
    let fake = lab.producer(&format!("cat '{}'\nexit 3\n", evidence.display()));
    let policy = lab.policy(&["custom", "ambient"], "none", "deny");
    let (code, decision, _) = lab.select(
        &policy,
        &[
            "--remainder-live".into(),
            "grok".into(),
            "--remainder-bin".into(),
            fake.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 3, "{decision}");
    let custom = candidate(&decision, "custom");
    let ambient = candidate(&decision, "ambient");
    assert_eq!(custom["allowance"]["status"], "unavailable", "{decision}");
    assert_eq!(ambient["allowance"]["status"], "unknown", "{decision}");
    assert!(
        custom["allowance"]["diagnostic_categories"]
            .as_array()
            .unwrap()
            .iter()
            .any(|category| category == "quota_collection_failure"),
        "{custom}"
    );
    assert_eq!(
        ambient["allowance"]["diagnostic_categories"],
        serde_json::json!([]),
        "{ambient}"
    );
    assert!(ambient["allowance"]["retry_at"].is_null(), "{ambient}");
    assert!(
        ambient["allowance"]["provider_retry_at"].is_null(),
        "{ambient}"
    );
}

#[test]
fn cli_scoped_unavailable_survives_later_cache_warning_in_file_live_and_merges() {
    let mut lab = Lab::new();
    lab.template("ambient", "grok", &[], serde_json::Value::Null);
    let policy = lab.policy(&["ambient"], "next", "deny");
    let failure = serde_json::json!({
        "category": "quota_collection_failure",
        "origin": "provider",
        "scope": "collection",
        "provider": "grok",
        "profile": "default",
        "message": "synthetic unavailable provider"
    });
    let warning = serde_json::json!({
        "category": "cache_warning",
        "origin": "cache",
        "scope": "collection",
        "provider": "grok",
        "profile": "default",
        "message": "synthetic non-fatal cache warning"
    });
    let mut failure_then_warning = envelope(None, "partial", serde_json::json!({}));
    failure_then_warning["diagnostics"]
        .as_array_mut()
        .unwrap()
        .extend([failure.clone(), warning.clone()]);
    let failure_then_warning = lab.write_json("failure-then-warning.json", failure_then_warning);
    let file_args = vec![
        "--remainder-file".into(),
        failure_then_warning.to_string_lossy().into_owned(),
    ];
    let (_, decision, _) = lab.select(&policy, &file_args);
    assert_eq!(
        candidate(&decision, "ambient")["allowance"]["status"],
        "unavailable",
        "{decision}"
    );

    let mut warning_only = envelope(None, "partial", serde_json::json!({}));
    warning_only["diagnostics"]
        .as_array_mut()
        .unwrap()
        .push(warning);
    let warning_only = lab.write_json("warning-only.json", warning_only);
    let (_, decision, _) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            failure_then_warning.to_string_lossy().into_owned(),
            "--remainder-file".into(),
            warning_only.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(
        candidate(&decision, "ambient")["allowance"]["status"],
        "unavailable",
        "{decision}"
    );

    let fake = lab.producer(&format!(
        "cat '{}'\nexit 3\n",
        failure_then_warning.display()
    ));
    let (_, decision, _) = lab.select(
        &policy,
        &[
            "--remainder-live".into(),
            "grok".into(),
            "--remainder-bin".into(),
            fake.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(
        candidate(&decision, "ambient")["allowance"]["status"],
        "unavailable",
        "{decision}"
    );
}

#[test]
fn cli_only_exact_json_v2_unsupported_format_retries_legacy_json() {
    let mut lab = Lab::new();
    lab.template("ambient", "grok", &[], serde_json::Value::Null);
    let calls = lab.root.join("formats");
    let fake = lab.producer(&format!(
        "printf '%s\\n' \"$6\" >> '{}'\nprintf '%s\\n' 'remainder: invalid command usage: unsupported format \"json-v20\"' >&2\nexit 2\n",
        calls.display()
    ));
    let policy = lab.policy(&["ambient"], "next", "deny");
    let _ = lab.select(
        &policy,
        &[
            "--remainder-live".into(),
            "grok".into(),
            "--remainder-bin".into(),
            fake.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(fs::read_to_string(&calls).unwrap(), "json-v2\n");
}

fn reserve(dir: &Path, assignment: &str, keys: &[String]) -> (i32, String, String) {
    let mut args = vec![
        "reserve".to_string(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--task-id".into(),
        "task".into(),
        "--assignment-id".into(),
        assignment.into(),
        "--role".into(),
        "build".into(),
        "--template".into(),
        "template".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
        "--pool-limit".into(),
        "1".into(),
    ];
    for key in keys {
        args.push("--pool-key".into());
        args.push(key.clone());
    }
    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args(args)
        .output()
        .unwrap();
    (
        output.status.code().unwrap(),
        String::from_utf8_lossy(&output.stdout).into_owned(),
        String::from_utf8_lossy(&output.stderr).into_owned(),
    )
}

#[test]
fn cli_overlapping_product_pool_keys_reserve_atomically() {
    let mut lab = Lab::new();
    lab.template(
        "shared-product",
        "grok",
        &[],
        serde_json::json!({"windows": ["credits"]}),
    );
    lab.template(
        "shared-product-extra",
        "grok",
        &[],
        serde_json::json!({"windows": ["credits", "other-product"]}),
    );
    let mut product = observation("grok");
    product["windows"][0]["scope"] = "product".into();
    product["windows"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "id": "other-product",
            "scope": "product",
            "unit": "percent",
            "limits": [{"id": "remaining", "field": "remaining", "state": "defined", "amount": 60}]
        }));
    let evidence = lab.write_json("product.json", product);
    let policy = lab.policy(&["shared-product", "shared-product-extra"], "next", "deny");
    let (code, decision, stderr) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            evidence.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 0, "{stderr}: {decision}");
    let first_keys: Vec<String> = candidate(&decision, "shared-product")["allowance"]["pool_keys"]
        .as_array()
        .unwrap()
        .iter()
        .map(|key| key.as_str().unwrap().to_string())
        .collect();
    let second_keys: Vec<String> =
        candidate(&decision, "shared-product-extra")["allowance"]["pool_keys"]
            .as_array()
            .unwrap()
            .iter()
            .map(|key| key.as_str().unwrap().to_string())
            .collect();
    assert_eq!(first_keys.len(), 1, "{first_keys:?}");
    assert_eq!(second_keys.len(), 2, "{second_keys:?}");
    assert!(
        second_keys.contains(&first_keys[0]),
        "{first_keys:?} {second_keys:?}"
    );

    let coordination = lab.root.join("coordination");
    fs::create_dir_all(&coordination).unwrap();
    fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
    let first = reserve(&coordination, "first", &first_keys);
    assert_eq!(first.0, 0, "{}", first.2);
    let second = reserve(&coordination, "second", &second_keys);
    assert_eq!(second.0, 2, "{} {}", second.1, second.2);
    assert!(second.2.contains("pool-limit-full"), "{}", second.2);
}

#[test]
fn cli_scoped_outcomes_survive_repeated_file_merge() {
    let mut lab = Lab::new();
    lab.template("ambient-grok", "grok", &[], serde_json::Value::Null);
    lab.template("ambient-devin", "devin", &[], serde_json::Value::Null);
    let policy = lab.policy(&["ambient-grok", "ambient-devin"], "next", "deny");
    let unavailable = lab.write_json(
        "grok-unavailable.json",
        serde_json::json!({
            "schema_version": "v2",
            "outcome": "unavailable",
            "observations": [],
            "observation_metadata": [],
            "diagnostics": [{
                "category": "quota_collection_failure",
                "origin": "producer",
                "provider": "grok",
                "profile": "default",
                "message": "down"
            }]
        }),
    );
    let complete = lab.write_json("devin-complete.json", observation("devin"));
    let (code, decision, stderr) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            unavailable.to_string_lossy().into_owned(),
            "--remainder-file".into(),
            complete.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 0, "{stderr}: {decision}");
    assert_eq!(decision["template"], "ambient-devin");
    assert_eq!(
        candidate(&decision, "ambient-grok")["allowance"]["status"],
        "unavailable"
    );
    assert_eq!(
        candidate(&decision, "ambient-devin")["allowance"]["status"],
        "fresh"
    );
}

#[test]
fn cli_exact_json_v2_usage_error_retries_legacy_json_once() {
    let mut lab = Lab::new();
    lab.template("ambient", "grok", &[], serde_json::Value::Null);
    let legacy = lab.write_json("legacy.json", observation("grok"));
    let calls = lab.root.join("formats");
    let fake = lab.producer(&format!(
        "printf '%s\\n' \"$6\" >> '{}'\nif [ \"$6\" = json-v2 ]; then printf '%s\\n' 'remainder: invalid command usage: unsupported format \"json-v2\"' >&2; exit 2; fi\ncat '{}'\n",
        calls.display(),
        legacy.display()
    ));
    let policy = lab.policy(&["ambient"], "next", "deny");
    let (code, decision, stderr) = lab.select(
        &policy,
        &[
            "--remainder-live".into(),
            "grok".into(),
            "--remainder-bin".into(),
            fake.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 0, "{stderr}: {decision}");
    assert_eq!(fs::read_to_string(&calls).unwrap(), "json-v2\njson\n");
    assert_eq!(
        candidate(&decision, "ambient")["allowance"]["status"],
        "fresh"
    );
}

#[test]
fn cli_producer_collection_context_field_is_never_live_provenance() {
    let mut lab = Lab::new();
    lab.template(
        "exact",
        "grok",
        &[("GROK_HOME", "/fixture/exact")],
        serde_json::json!({"context": REFERENCE}),
    );
    let mut tagged = envelope(
        Some(&observation("grok")),
        "complete",
        serde_json::json!({}),
    );
    let context = sum_route::remainder::collection_context_id(
        "grok",
        "default",
        &[("GROK_HOME".into(), Some("/fixture/exact".into()))],
    );
    tagged["observations"][0][sum_route::remainder::COLLECTION_CONTEXT_KEY] = context.into();
    let spoofed = lab.write_json("spoofed-context.json", tagged);
    let policy = lab.policy(&["exact"], "next", "deny");
    let (code, decision, _) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            spoofed.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 3, "{decision}");
    assert_eq!(
        candidate(&decision, "exact")["allowance"]["status"],
        "unknown"
    );

    let base = sum_route::remainder::collection_context_id(
        "grok",
        "default",
        &[("GROK_HOME".into(), Some("/fixture/custom".into()))],
    );
    let unset_inline = sum_route::remainder::collection_context_id(
        "grok",
        "default",
        &[
            ("GROK_HOME".into(), Some("/fixture/custom".into())),
            ("GROK_AUTH".into(), None),
        ],
    );
    assert!(sum_route::remainder::credential_selector(
        "grok",
        "GROK_AUTH"
    ));
    assert_ne!(base, unset_inline);
}

#[test]
fn cli_reserve_missing_readings_and_spend_links_fail_closed_independently() {
    let mut lab = Lab::new();
    lab.template(
        "devin",
        "devin",
        &[],
        serde_json::json!({"windows": ["daily"], "reserve_percent": 25.0}),
    );
    let mut low = observation("devin");
    low["windows"][0]["limits"][0]["amount"] = serde_json::json!(10);
    let meta = serde_json::json!({
        "daily": {"pool": {"status": "established", "jointly_limits": ["weekly"]}}
    });
    let missing = lab.write_json(
        "reserve-missing-link.json",
        envelope(Some(&low), "complete", meta.clone()),
    );
    let policy_path = lab.policy(&["devin"], "next", "allow");
    let (code, decision, _) = lab.select(
        &policy_path,
        &[
            "--remainder-file".into(),
            missing.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 3, "{decision}");
    let result = candidate(&decision, "devin");
    assert_eq!(result["allowance"]["value"], "unknown");
    assert_eq!(result["allowance"]["reserve_blocked"], true);
    assert!(
        result["reasons"]
            .as_array()
            .unwrap()
            .iter()
            .any(|reason| reason == "allowance-reserve-blocked")
    );

    let mut no_reading = low.clone();
    no_reading["windows"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "id": "weekly",
            "scope": "account",
            "unit": "percent",
            "limits": []
        }));
    let no_reading = lab.write_json(
        "linked-no-reading.json",
        envelope(Some(&no_reading), "complete", meta),
    );
    let policy_path = lab.policy(&["devin"], "next", "deny");
    let (code, decision, _) = lab.select(
        &policy_path,
        &[
            "--remainder-file".into(),
            no_reading.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 3, "{decision}");
    assert_eq!(
        candidate(&decision, "devin")["allowance"]["value"],
        "unknown"
    );

    let mut lab = Lab::new();
    lab.template("ambient", "grok", &[], serde_json::Value::Null);
    let mut grok = observation("grok");
    grok["windows"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "id": "paid_metered",
            "scope": "account",
            "unit": "percent",
            "limits": [{"id": "remaining", "field": "remaining", "state": "zero", "amount": 0}]
        }));
    let paid_meta = serde_json::json!({
        "credits": {"pool": {"status": "established", "jointly_limits": ["paid_metered"]}},
        "paid_metered": {"category": "balance", "provider_identifier": "paid_metered"}
    });
    let paid = lab.write_json(
        "paid-metered-percent.json",
        envelope(Some(&grok), "complete", paid_meta),
    );
    let policy = lab.policy(&["ambient"], "next", "deny");
    let (code, decision, stderr) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            paid.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 0, "{stderr}: {decision}");
    assert_eq!(
        candidate(&decision, "ambient")["allowance"]["value"],
        "defined"
    );
}

#[test]
fn cli_unestablished_legacy_identity_has_no_pool_key_and_partial_known_outranks_unknown() {
    let mut lab = Lab::new();
    lab.template("ambient", "grok", &[], serde_json::Value::Null);
    let mut unknown = observation("grok");
    unknown["account"] = serde_json::json!({"binding": "unknown"});
    let legacy = lab.write_json("legacy-unknown-account.json", unknown);
    let policy = lab.policy(&["ambient"], "next", "allow");
    let (code, decision, stderr) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            legacy.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 0, "{stderr}: {decision}");
    let allowance = &candidate(&decision, "ambient")["allowance"];
    assert_eq!(allowance["pool_key"], serde_json::Value::Null);
    assert_eq!(allowance["pool_keys"], serde_json::json!([]));

    let mut lab = Lab::new();
    lab.template("devin", "devin", &[], serde_json::Value::Null);
    lab.template("ambient", "grok", &[], serde_json::Value::Null);
    let mut partial = observation("devin");
    partial["outcome"] = "partial".into();
    let partial = lab.write_json("partial-known.json", partial);
    let mut fresh_unknown = observation("grok");
    fresh_unknown["windows"][0]["limits"] = serde_json::json!([
        {"id": "remaining", "field": "remaining", "state": "unknown"}
    ]);
    let fresh_unknown = lab.write_json("fresh-unknown.json", fresh_unknown);
    let policy_path = lab.policy(&["devin", "ambient"], "next", "allow");
    let mut policy: serde_json::Value =
        serde_json::from_str(&fs::read_to_string(&policy_path).unwrap()).unwrap();
    policy["roles"]["build"]["quota"] = "prefer-headroom".into();
    fs::write(&policy_path, serde_json::to_string(&policy).unwrap()).unwrap();
    let (code, decision, stderr) = lab.select(
        &policy_path,
        &[
            "--remainder-file".into(),
            fresh_unknown.to_string_lossy().into_owned(),
            "--remainder-file".into(),
            partial.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 0, "{stderr}: {decision}");
    assert_eq!(decision["template"], "devin", "{decision}");
}

#[test]
fn cli_unrelated_rejected_format_never_retries_legacy_json() {
    let mut lab = Lab::new();
    lab.template("ambient", "grok", &[], serde_json::Value::Null);
    let legacy = lab.write_json("legacy.json", observation("grok"));
    let calls = lab.root.join("formats");
    let fake = lab.producer(&format!(
        "printf '%s\\n' \"$6\" >> '{}'\nif [ \"$6\" = json-v2 ]; then printf '%s\\n' 'remainder: invalid command usage: unsupported format \"json-v30\"; requested format was \"json-v2\"' >&2; exit 2; fi\ncat '{}'\n",
        calls.display(),
        legacy.display()
    ));
    let policy = lab.policy(&["ambient"], "next", "deny");
    let (code, decision, _) = lab.select(
        &policy,
        &[
            "--remainder-live".into(),
            "grok".into(),
            "--remainder-bin".into(),
            fake.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 3, "{decision}");
    assert_eq!(fs::read_to_string(&calls).unwrap(), "json-v2\n");
}

fn write_observation(lab: &Lab, name: &str, mut observation: serde_json::Value) -> PathBuf {
    observation["observed_at"] = serde_json::json!(sum_route::remainder::current_time());
    lab.write_json(name, observation)
}

fn reset_limit(id: &str, reset: &str) -> serde_json::Value {
    serde_json::json!({"id": id, "field": "reset", "state": "unknown", "reset_at": reset})
}

#[test]
fn cli_producer_reset_zero_empty_reserve_metered_ambiguous_and_contradictions_fail_closed() {
    let mut lab = Lab::new();
    lab.template(
        "devin",
        "devin",
        &[],
        serde_json::json!({"windows": ["daily"], "reserve_percent": 25.0}),
    );

    for (reset, expected_code, expected_status) in [
        ("2000-01-01T00:00:00Z", 3, "stale"),
        ("2999-01-01T00:00:00Z", 0, "fresh"),
    ] {
        let mut current = observation("devin");
        current["windows"][0]["limits"] = serde_json::json!([
            {"id": "remaining", "field": "remaining", "state": "defined", "amount": 75},
            reset_limit("reset", reset)
        ]);
        let evidence = write_observation(&lab, "producer-reset.json", current);
        let policy = lab.policy(&["devin"], "next", "deny");
        let (code, decision, stderr) = lab.select(
            &policy,
            &[
                "--remainder-file".into(),
                evidence.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, expected_code, "{stderr}: {decision}");
        let allowance = &candidate(&decision, "devin")["allowance"];
        assert_eq!(allowance["status"], expected_status);
        assert_eq!(allowance["reset_at"], reset);
    }

    let link_meta = serde_json::json!({
        "daily": {"category":"quota","applicability":{"kind":"account","execution":"true"},"pool": {"status": "established", "jointly_limits": ["weekly"]}},
        "weekly": {"category":"quota","applicability":{"kind":"account","execution":"true"},"pool": {"status": "established"}}
    });
    let mut zero = observation("devin");
    zero["windows"][0]["limits"] = serde_json::json!([
        {"id": "remaining", "field": "remaining", "state": "zero", "amount": 0},
        reset_limit("reset", "2999-01-01T00:00:00Z")
    ]);
    zero["windows"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "id": "weekly", "scope": "account", "unit": "percent", "limits": []
        }));
    let zero_file = lab.write_json(
        "zero-empty.json",
        envelope(Some(&zero), "complete", link_meta.clone()),
    );
    let policy = lab.policy(&["devin"], "next", "allow");
    let (code, decision, _) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            zero_file.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 3, "{decision}");
    assert!(
        candidate(&decision, "devin")["reasons"]
            .as_array()
            .unwrap()
            .iter()
            .any(|r| r == "allowance-zero")
    );

    let mut reserve = observation("devin");
    reserve["windows"][0]["limits"] = serde_json::json!([
        {"id": "remaining", "field": "remaining", "state": "defined", "amount": 10},
        reset_limit("daily-reset", "2999-01-01T00:00:00Z")
    ]);
    reserve["windows"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "id": "weekly", "scope": "account", "unit": "percent", "limits": [
                {"id": "remaining", "field": "remaining", "state": "defined", "amount": 80},
                reset_limit("weekly-reset", "2000-01-01T00:00:00Z")
            ]
        }));
    let reserve_file = lab.write_json(
        "reserve-expired.json",
        envelope(Some(&reserve), "complete", link_meta.clone()),
    );
    let (code, decision, _) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            reserve_file.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 3, "{decision}");
    let result = candidate(&decision, "devin");
    assert_eq!(result["allowance"]["reserve_blocked"], true);
    assert!(
        result["reasons"]
            .as_array()
            .unwrap()
            .iter()
            .any(|r| r == "allowance-reserve-blocked")
    );

    let mut expired_zero = reserve.clone();
    expired_zero["windows"][0]["limits"][0]["amount"] = serde_json::json!(0);
    expired_zero["windows"][0]["limits"][0]["state"] = "zero".into();
    let expired_zero_file = lab.write_json(
        "zero-expired-sibling.json",
        envelope(Some(&expired_zero), "complete", link_meta.clone()),
    );
    let (code, decision, _) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            expired_zero_file.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 3, "{decision}");
    assert!(
        candidate(&decision, "devin")["reasons"]
            .as_array()
            .unwrap()
            .iter()
            .any(|r| r == "allowance-zero")
    );

    for ordering in [true, false] {
        let mut entries = vec![
            serde_json::json!({"id":"positive","field":"remaining","state":"defined","amount":75}),
            serde_json::json!({"id":"zero","field":"remaining","state":"zero","amount":0}),
        ];
        if !ordering {
            entries.reverse();
        }
        let mut contradictory = observation("devin");
        contradictory["windows"][0]["limits"] = serde_json::json!(entries);
        let file = write_observation(&lab, "contradictory.json", contradictory);
        let deny = lab.policy(&["devin"], "next", "deny");
        let (code, decision, _) = lab.select(
            &deny,
            &[
                "--remainder-file".into(),
                file.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 3, "{decision}");
        assert_eq!(
            candidate(&decision, "devin")["allowance"]["value"],
            "unknown"
        );
    }
}

#[test]
fn cli_spend_and_ambiguous_linked_windows_are_not_included_exhaustion() {
    let mut lab = Lab::new();
    lab.template("ambient", "grok", &[], serde_json::Value::Null);
    for (linked_id, expected_value, expected_code) in [
        ("metered_execution", "defined", 0),
        ("mystery_window", "unknown", 3),
    ] {
        let mut grok = observation("grok");
        grok["windows"]
            .as_array_mut()
            .unwrap()
            .push(serde_json::json!({
                "id": linked_id, "scope": "account", "unit": "percent",
                "limits": [{"id":"remaining","field":"remaining","state":"zero","amount":0}]
            }));
        let meta = serde_json::json!({
            "credits": {"category":"quota","applicability":{"kind":"account","execution":"true"},"pool":{"status":"established","jointly_limits":[linked_id]}}
        });
        let file = lab.write_json("linked.json", envelope(Some(&grok), "complete", meta));
        let policy = lab.policy(&["ambient"], "next", "deny");
        let (code, decision, stderr) = lab.select(
            &policy,
            &[
                "--remainder-file".into(),
                file.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, expected_code, "{stderr}: {decision}");
        assert_eq!(
            candidate(&decision, "ambient")["allowance"]["value"],
            expected_value
        );
    }
}

#[test]
fn cli_stale_defined_does_not_outrank_fresh_unknown_and_relative_inherited_selector_fails_closed() {
    let mut lab = Lab::new();
    lab.template("ambient", "grok", &[], serde_json::Value::Null);
    lab.template("devin", "devin", &[], serde_json::Value::Null);
    let mut stale = observation("devin");
    stale["freshness"] = "stale".into();
    let stale_file = write_observation(&lab, "stale-defined.json", stale);
    let mut unknown = observation("grok");
    unknown["windows"][0]["limits"] = serde_json::json!([
        {"id":"remaining","field":"remaining","state":"unknown"}
    ]);
    let unknown_file = write_observation(&lab, "fresh-unknown.json", unknown);
    let policy_path = lab.policy(&["ambient", "devin"], "next", "allow");
    let mut policy: serde_json::Value =
        serde_json::from_str(&fs::read_to_string(&policy_path).unwrap()).unwrap();
    policy["roles"]["build"]["quota"] = "prefer-headroom".into();
    fs::write(&policy_path, serde_json::to_string(&policy).unwrap()).unwrap();
    let (code, decision, stderr) = lab.select(
        &policy_path,
        &[
            "--remainder-file".into(),
            stale_file.to_string_lossy().into_owned(),
            "--remainder-file".into(),
            unknown_file.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 0, "{stderr}: {decision}");
    assert_eq!(decision["template"], "ambient", "{decision}");

    policy["roles"]["build"]["unknown_quota"] = "deny".into();
    fs::write(&policy_path, serde_json::to_string(&policy).unwrap()).unwrap();
    let clean_file = write_observation(&lab, "ambient-clean.json", observation("grok"));
    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args([
            "select",
            "--role",
            "build",
            "--policy",
            &policy_path.to_string_lossy(),
            "--templates-dir",
            &lab.templates.to_string_lossy(),
            "--remainder-file",
            &clean_file.to_string_lossy(),
        ])
        .env("GROK_AUTH_JSON", "fixture/relative.json")
        .output()
        .unwrap();
    let decision: serde_json::Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(output.status.code(), Some(3), "{decision}");
    assert_eq!(
        candidate(&decision, "ambient")["allowance"]["status"],
        "unknown"
    );
}

#[test]
fn cli_v1_and_v2_product_pool_keys_collide_across_reservation_transition() {
    let mut lab = Lab::new();
    lab.template(
        "product",
        "grok",
        &[],
        serde_json::json!({"windows":["credits"],"product":"api"}),
    );
    let mut product = observation("grok");
    product["windows"][0]["scope"] = "product".into();
    let v1 = write_observation(&lab, "v1-product.json", product.clone());
    let meta = serde_json::json!({"credits":{"category":"quota","applicability":{"kind":"product","subject":"api","execution":"true"},"pool":{"status":"established","id":"explicit-pool"}}});
    let v2 = lab.write_json(
        "v2-product.json",
        envelope(Some(&product), "complete", meta),
    );
    let policy = lab.policy(&["product"], "next", "deny");
    let keys_for = |file: &Path| {
        let (_, decision, _) = lab.select(
            &policy,
            &[
                "--remainder-file".into(),
                file.to_string_lossy().into_owned(),
            ],
        );
        candidate(&decision, "product")["allowance"]["pool_keys"]
            .as_array()
            .unwrap()
            .iter()
            .map(|v| v.as_str().unwrap().to_string())
            .collect::<Vec<_>>()
    };
    let v1_keys = keys_for(&v1);
    let v2_keys = keys_for(&v2);
    assert_eq!(v1_keys.len(), 1);
    assert!(v2_keys.contains(&v1_keys[0]), "{v1_keys:?} {v2_keys:?}");
    assert!(v2_keys.len() >= 2);
    for (first_keys, second_keys) in [(&v1_keys, &v2_keys), (&v2_keys, &v1_keys)] {
        let dir = lab.root.join(format!("coordination-{}", first_keys.len()));
        fs::create_dir_all(&dir).unwrap();
        fs::set_permissions(&dir, fs::Permissions::from_mode(0o700)).unwrap();
        let first = reserve(&dir, "first", first_keys);
        assert_eq!(first.0, 0, "{}", first.2);
        let second = reserve(&dir, "second", second_keys);
        assert_eq!(second.0, 2, "{} {}", second.1, second.2);
        assert!(second.2.contains("pool-limit-full"), "{}", second.2);
    }
}

#[test]
fn cli_explicit_shared_pool_key_links_account_and_product_windows_in_both_orders() {
    let mut lab = Lab::new();
    lab.template(
        "account-window",
        "grok",
        &[],
        serde_json::json!({"windows": ["credits"]}),
    );
    lab.template(
        "product-window",
        "grok",
        &[],
        serde_json::json!({"windows": ["product:api"], "product": "api"}),
    );
    let mut shared = observation("grok");
    shared["windows"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "id": "product:api",
            "scope": "product",
            "unit": "percent",
            "limits": [{"id": "remaining", "field": "remaining", "state": "defined", "amount": 60}]
        }));
    let metadata = serde_json::json!({
        "credits": {
            "category": "restriction",
            "applicability": {"kind": "account", "execution": "unknown"},
            "pool": {"status": "established", "id": "shared-explicit"}
        },
        "product:api": {
            "category": "restriction",
            "applicability": {"kind": "product", "subject": "api", "execution": "unknown"},
            "pool": {"status": "established", "id": "shared-explicit"}
        }
    });
    let evidence = lab.write_json(
        "explicit-shared-pool.json",
        envelope(Some(&shared), "complete", metadata),
    );
    let policy = lab.policy(&["account-window", "product-window"], "next", "deny");
    let (code, decision, stderr) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            evidence.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 0, "{stderr}: {decision}");
    let keys_for = |name: &str| {
        candidate(&decision, name)["allowance"]["pool_keys"]
            .as_array()
            .unwrap()
            .iter()
            .map(|value| value.as_str().unwrap().to_string())
            .collect::<Vec<_>>()
    };
    let account_keys = keys_for("account-window");
    let product_keys = keys_for("product-window");
    assert!(
        account_keys.iter().any(|key| product_keys.contains(key)),
        "{account_keys:?} {product_keys:?}"
    );

    for reverse in [false, true] {
        let (first_keys, second_keys) = if reverse {
            (&product_keys, &account_keys)
        } else {
            (&account_keys, &product_keys)
        };
        let dir = lab.root.join(format!("coordination-explicit-{reverse}"));
        fs::create_dir_all(&dir).unwrap();
        fs::set_permissions(&dir, fs::Permissions::from_mode(0o700)).unwrap();
        let first = reserve(&dir, "first", first_keys);
        assert_eq!(first.0, 0, "{}", first.2);
        let second = reserve(&dir, "second", second_keys);
        assert_eq!(second.0, 2, "{} {}", second.1, second.2);
        assert!(second.2.contains("pool-limit-full"), "{}", second.2);
    }
}

#[test]
fn cli_v060_restriction_metadata_links_weekly_zero_and_reserve() {
    let mut lab = Lab::new();
    lab.template(
        "devin",
        "devin",
        &[],
        serde_json::json!({"windows": ["daily"], "reserve_percent": 25.0}),
    );
    let metadata = serde_json::json!({
        "daily": {
            "category": "restriction",
            "applicability": {"kind": "account", "execution": "unknown"},
            "pool": {"status": "established", "jointly_limits": ["weekly"]}
        },
        "weekly": {
            "category": "restriction",
            "applicability": {"kind": "account", "execution": "unknown"},
            "pool": {"status": "established"}
        }
    });

    for (amount, state, reason, blocked) in [
        (0, "zero", "allowance-zero", false),
        (10, "defined", "allowance-reserve-blocked", true),
    ] {
        let mut current = observation("devin");
        current["windows"][0]["limits"] = serde_json::json!([
            {"id": "daily-remaining", "field": "remaining", "state": "defined", "amount": 80, "reset_at": "2999-01-01T00:00:00Z"}
        ]);
        current["windows"]
            .as_array_mut()
            .unwrap()
            .push(serde_json::json!({
                "id": "weekly",
                "scope": "account",
                "unit": "percent",
                "limits": [{"id": "weekly-remaining", "field": "remaining", "state": state, "amount": amount, "reset_at": "2999-01-02T00:00:00Z"}]
            }));
        let file = lab.write_json(
            &format!("producer-shaped-{amount}.json"),
            envelope(Some(&current), "complete", metadata.clone()),
        );
        let policy = lab.policy(&["devin"], "next", "allow");
        let (code, decision, stderr) = lab.select(
            &policy,
            &[
                "--remainder-file".into(),
                file.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 3, "{stderr}: {decision}");
        let result = candidate(&decision, "devin");
        if blocked {
            assert_eq!(result["allowance"]["reserve_blocked"], true);
        }
        assert!(
            result["allowance"]["windows"]
                .as_array()
                .unwrap()
                .iter()
                .any(|window| window.as_str() == Some("weekly")),
            "{result}"
        );
        assert!(
            result["reasons"]
                .as_array()
                .unwrap()
                .iter()
                .any(|candidate_reason| candidate_reason == reason),
            "{result}"
        );
    }
}

#[test]
fn cli_fixed_pin_inline_unrelated_relative_credential_path_selects_without_remainder() {
    let lab = Lab::new();
    let claude = lab.root.join("claude");
    fs::write(&claude, "#!/bin/sh\nexit 0\n").unwrap();
    fs::set_permissions(&claude, fs::Permissions::from_mode(0o755)).unwrap();
    let command = format!(
        "'/usr/bin/env' 'GROK_AUTH_JSON=fixture/relative.json' '{}' '--permission-mode' 'bypassPermissions'",
        claude.to_string_lossy()
    );
    fs::write(
        lab.templates.join("claude-fixture.md"),
        format!("---\ncommand: {command}\nsubmit: enter\n---\nSynthetic fixture.\n"),
    )
    .unwrap();
    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args([
            "select".to_string(),
            "--role".into(),
            "build".into(),
            "--templates-dir".into(),
            lab.templates.to_string_lossy().into_owned(),
            "--pin".into(),
            "claude-fixture".into(),
        ])
        .output()
        .unwrap();
    let code = output.status.code().unwrap();
    let decision: serde_json::Value = serde_json::from_slice(&output.stdout).unwrap();
    let stderr = String::from_utf8_lossy(&output.stderr);
    assert_eq!(code, 0, "{stderr}: {decision}");
    assert_eq!(decision["template"], "claude-fixture");
    assert!(
        decision["reasons"]
            .as_array()
            .unwrap()
            .iter()
            .any(|reason| reason == "user-pin"),
        "{decision}"
    );
}

#[test]
fn cli_equal_time_mixed_v1_v2_pool_keys_are_order_independent_and_collide() {
    let mut lab = Lab::new();
    lab.template(
        "account-window",
        "grok",
        &[],
        serde_json::json!({"windows": ["credits"]}),
    );
    lab.template(
        "product-window",
        "grok",
        &[],
        serde_json::json!({"windows": ["product:api"], "product": "api"}),
    );
    let timestamp = sum_route::remainder::current_time();
    let mut shared = observation("grok");
    shared["observed_at"] = serde_json::json!(timestamp);
    shared["windows"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "id": "product:api",
            "scope": "product",
            "unit": "percent",
            "limits": [{"id": "remaining", "field": "remaining", "state": "defined", "amount": 75}]
        }));
    let v1 = lab.write_json("equal-time-v1.json", shared.clone());
    let metadata = serde_json::json!({
        "credits": {
            "category": "restriction",
            "applicability": {"kind": "account", "execution": "unknown"},
            "pool": {"status": "established", "id": "equal-time-shared-pool"}
        },
        "product:api": {
            "category": "restriction",
            "applicability": {"kind": "product", "subject": "api", "execution": "unknown"},
            "pool": {"status": "established", "id": "equal-time-shared-pool"}
        }
    });
    let v2 = lab.write_json(
        "equal-time-v2.json",
        envelope(Some(&shared), "complete", metadata),
    );
    let policy = lab.policy(&["account-window", "product-window"], "next", "deny");
    let keys_of = |decision: &serde_json::Value, name: &str| {
        candidate(decision, name)["allowance"]["pool_keys"]
            .as_array()
            .unwrap()
            .iter()
            .map(|value| value.as_str().unwrap().to_string())
            .collect::<Vec<_>>()
    };
    let mut ordered_results = Vec::new();
    for reverse in [false, true] {
        let (first, second) = if reverse { (&v2, &v1) } else { (&v1, &v2) };
        let (code, decision, stderr) = lab.select(
            &policy,
            &[
                "--remainder-file".into(),
                first.to_string_lossy().into_owned(),
                "--remainder-file".into(),
                second.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 0, "{stderr}: {decision}");
        ordered_results.push((
            candidate(&decision, "account-window")["allowance"].clone(),
            candidate(&decision, "product-window")["allowance"].clone(),
            keys_of(&decision, "account-window"),
            keys_of(&decision, "product-window"),
        ));
    }
    assert_eq!(ordered_results[0], ordered_results[1]);
    let (_, _, account_keys, product_keys) = &ordered_results[0];
    assert!(
        account_keys.iter().any(|key| product_keys.contains(key)),
        "{account_keys:?} {product_keys:?}"
    );

    for reverse_input in [false, true] {
        let (_, _, input_account_keys, input_product_keys) =
            &ordered_results[usize::from(reverse_input)];
        for reverse_admission in [false, true] {
            let (first_keys, second_keys) = if reverse_admission {
                (input_product_keys, input_account_keys)
            } else {
                (input_account_keys, input_product_keys)
            };
            let dir = lab.root.join(format!(
                "coordination-equal-time-{reverse_input}-{reverse_admission}"
            ));
            fs::create_dir_all(&dir).unwrap();
            fs::set_permissions(&dir, fs::Permissions::from_mode(0o700)).unwrap();
            let first = reserve(&dir, "first", first_keys);
            assert_eq!(first.0, 0, "{}", first.2);
            let second = reserve(&dir, "second", second_keys);
            assert_eq!(second.0, 2, "{} {}", second.1, second.2);
            assert!(second.2.contains("pool-limit-full"), "{}", second.2);
        }
    }
}

#[test]
fn cli_equal_time_identical_duplicates_and_newer_capture_remain_consistent() {
    let mut lab = Lab::new();
    lab.template("devin", "devin", &[], serde_json::Value::Null);
    let timestamp = sum_route::remainder::current_time();
    let newer_timestamp = sum_route::remainder::format_time(
        sum_route::remainder::parse_time(&timestamp).unwrap() + 1,
    );
    let mut positive = observation("devin");
    positive["observed_at"] = serde_json::json!(timestamp);
    let positive_a = lab.write_json("duplicate-positive-a.json", positive.clone());
    let positive_b = lab.write_json("duplicate-positive-b.json", positive.clone());
    let mut newer_positive = positive.clone();
    newer_positive["observed_at"] = serde_json::json!(newer_timestamp);
    let newer_positive = lab.write_json("newer-positive.json", newer_positive);
    let mut older_zero = positive.clone();
    older_zero["windows"][0]["limits"] = serde_json::json!([
        {"id": "remaining", "field": "remaining", "state": "zero", "amount": 0}
    ]);
    let older_zero = lab.write_json("older-zero.json", older_zero);
    let policy = lab.policy(&["devin"], "next", "deny");

    for files in [
        vec![&positive_a, &positive_b],
        vec![&older_zero, &newer_positive],
        vec![&newer_positive, &older_zero],
    ] {
        let mut args = Vec::new();
        for file in files {
            args.push("--remainder-file".into());
            args.push(file.to_string_lossy().into_owned());
        }
        let (code, decision, stderr) = lab.select(&policy, &args);
        assert_eq!(code, 0, "{stderr}: {decision}");
        let allowance = &candidate(&decision, "devin")["allowance"];
        assert_eq!(allowance["value"], "defined", "{decision}");
        assert_eq!(allowance["remaining"], 75.0, "{decision}");
    }
}

#[test]
fn cli_equal_time_contradictory_readings_are_unknown_in_both_orders() {
    let mut lab = Lab::new();
    lab.template("devin", "devin", &[], serde_json::Value::Null);
    let timestamp = sum_route::remainder::current_time();
    let mut files = Vec::new();
    for (name, amount, state) in [
        ("positive-75.json", 75, "defined"),
        ("zero-0.json", 0, "zero"),
    ] {
        let mut current = observation("devin");
        current["observed_at"] = serde_json::json!(timestamp);
        current["windows"][0]["limits"] = serde_json::json!([
            {"id": "remaining", "field": "remaining", "state": state, "amount": amount}
        ]);
        files.push(lab.write_json(name, current));
    }

    for unknown_quota in ["allow", "deny"] {
        let policy = lab.policy(&["devin"], "next", unknown_quota);
        let expected_code = if unknown_quota == "allow" { 0 } else { 3 };
        let mut outcomes = Vec::new();
        for reverse in [false, true] {
            let (first, second) = if reverse {
                (&files[1], &files[0])
            } else {
                (&files[0], &files[1])
            };
            let (code, decision, stderr) = lab.select(
                &policy,
                &[
                    "--remainder-file".into(),
                    first.to_string_lossy().into_owned(),
                    "--remainder-file".into(),
                    second.to_string_lossy().into_owned(),
                ],
            );
            assert_eq!(code, expected_code, "{unknown_quota} {stderr}: {decision}");
            let result = candidate(&decision, "devin");
            assert_eq!(result["allowance"]["value"], "unknown", "{decision}");
            assert!(
                !result["reasons"]
                    .as_array()
                    .unwrap()
                    .iter()
                    .any(|reason| reason == "allowance-zero"),
                "{decision}"
            );
            outcomes.push((result["allowance"].clone(), result["reasons"].clone()));
        }
        assert_eq!(outcomes[0], outcomes[1], "{unknown_quota}");
    }
}

#[test]
fn cli_live_mismatch_is_rejected_in_ambient_custom_and_exact_contexts() {
    let mut lab = Lab::new();
    lab.template("ambient", "grok", &[], serde_json::Value::Null);
    lab.template(
        "custom",
        "grok",
        &[("GROK_HOME", "/fixture/custom")],
        serde_json::json!({"context": "custom"}),
    );
    lab.template(
        "exact",
        "grok",
        &[("GROK_HOME", "/fixture/exact")],
        serde_json::json!({"context": REFERENCE}),
    );
    let mut mismatch = observation("grok");
    mismatch["account"]["binding"] = "mismatch".into();
    let captured = lab.write_json(
        "live-mismatch.json",
        envelope(Some(&mismatch), "complete", serde_json::json!({})),
    );
    let fake = lab.producer(&format!("cat '{}'\n", captured.display()));
    let policy = lab.policy(&["ambient", "custom", "exact"], "next", "deny");
    let (code, decision, stderr) = lab.select(
        &policy,
        &[
            "--remainder-live".into(),
            "grok".into(),
            "--remainder-bin".into(),
            fake.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 3, "{stderr}: {decision}");
    for name in ["ambient", "custom", "exact"] {
        let result = candidate(&decision, name);
        assert_eq!(
            result["allowance"]["status"], "unknown",
            "{name}: {decision}"
        );
        assert_eq!(result["allowance"]["pool_keys"], serde_json::json!([]));
    }
}

#[test]
fn cli_unestablished_jointly_limits_do_not_apply_linked_zero_or_reserve_in_either_direction() {
    for direction in ["forward", "reverse"] {
        for (amount, state) in [(0, "zero"), (10, "defined")] {
            let mut lab = Lab::new();
            lab.template(
                "devin",
                "devin",
                &[],
                serde_json::json!({"windows": ["daily"], "reserve_percent": 25.0}),
            );
            let mut current = observation("devin");
            current["windows"][0]["limits"] = serde_json::json!([
                {"id": "daily-remaining", "field": "remaining", "state": "defined", "amount": 80, "reset_at": "2999-01-01T00:00:00Z"}
            ]);
            current["windows"]
                .as_array_mut()
                .unwrap()
                .push(serde_json::json!({
                    "id": "weekly",
                    "scope": "account",
                    "unit": "percent",
                    "limits": [{"id": "weekly-remaining", "field": "remaining", "state": state, "amount": amount, "reset_at": "2999-01-02T00:00:00Z"}]
                }));
            let daily_pool = if direction == "forward" {
                serde_json::json!({"status": "unknown", "jointly_limits": ["weekly"]})
            } else {
                serde_json::json!({"status": "unknown"})
            };
            let weekly_pool = if direction == "reverse" {
                serde_json::json!({"status": "unknown", "jointly_limits": ["daily"]})
            } else {
                serde_json::json!({"status": "unknown"})
            };
            let metadata = serde_json::json!({
                "daily": {
                    "category": "restriction",
                    "applicability": {"kind": "account", "execution": "unknown"},
                    "pool": daily_pool
                },
                "weekly": {
                    "category": "restriction",
                    "applicability": {"kind": "account", "execution": "unknown"},
                    "pool": weekly_pool
                }
            });
            let file = lab.write_json(
                &format!("unestablished-{direction}-{amount}.json"),
                envelope(Some(&current), "complete", metadata),
            );
            let policy = lab.policy(&["devin"], "next", "allow");
            let (code, decision, stderr) = lab.select(
                &policy,
                &[
                    "--remainder-file".into(),
                    file.to_string_lossy().into_owned(),
                ],
            );
            assert_eq!(code, 0, "{direction} {amount} {stderr}: {decision}");
            let result = candidate(&decision, "devin");
            assert_eq!(result["allowance"]["value"], "defined", "{result}");
            assert_eq!(result["allowance"]["reserve_blocked"], false, "{result}");
            assert_eq!(result["allowance"]["current_zero"], false, "{result}");
            assert!(
                !result["allowance"]["windows"]
                    .as_array()
                    .unwrap()
                    .iter()
                    .any(|window| window == "weekly"),
                "{result}"
            );
            assert!(
                !result["reasons"].as_array().unwrap().iter().any(|reason| {
                    reason == "allowance-zero" || reason == "allowance-reserve-blocked"
                }),
                "{result}"
            );
        }
    }
}

#[test]
fn cli_equal_time_conflicting_explicit_pool_ids_are_unresolved_and_union_constrained() {
    let mut lab = Lab::new();
    lab.template(
        "account-window",
        "grok",
        &[],
        serde_json::json!({"windows": ["credits"]}),
    );
    lab.template(
        "product-window",
        "grok",
        &[],
        serde_json::json!({"windows": ["product:api"], "product": "api"}),
    );
    let timestamp = sum_route::remainder::current_time();
    let mut shared = observation("grok");
    shared["observed_at"] = serde_json::json!(timestamp);
    shared["windows"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "id": "product:api",
            "scope": "product",
            "unit": "percent",
            "limits": [{"id": "remaining", "field": "remaining", "state": "defined", "amount": 75}]
        }));
    let metadata_common = serde_json::json!({
        "credits": {
            "category": "restriction",
            "applicability": {"kind": "account", "execution": "unknown"},
            "pool": {"status": "established", "id": "shared-explicit"}
        },
        "product:api": {
            "category": "restriction",
            "applicability": {"kind": "product", "subject": "api", "execution": "unknown"},
            "pool": {"status": "established", "id": "shared-explicit"}
        }
    });
    let mut metadata_alternate = metadata_common.clone();
    metadata_alternate["credits"]["pool"]["id"] = serde_json::json!("account-alternate");
    let common = lab.write_json(
        "pool-common.json",
        envelope(Some(&shared), "complete", metadata_common),
    );
    let alternate = lab.write_json(
        "pool-alternate.json",
        envelope(Some(&shared), "complete", metadata_alternate),
    );
    let keys_of = |decision: &serde_json::Value, name: &str| {
        candidate(decision, name)["allowance"]["pool_keys"]
            .as_array()
            .unwrap()
            .iter()
            .map(|value| value.as_str().unwrap().to_string())
            .collect::<Vec<_>>()
    };

    let deny_policy = lab.policy(&["account-window", "product-window"], "next", "deny");
    let mut deny_outcomes = Vec::new();
    for reverse in [false, true] {
        let (first, second) = if reverse {
            (&alternate, &common)
        } else {
            (&common, &alternate)
        };
        let (code, decision, stderr) = lab.select(
            &deny_policy,
            &[
                "--remainder-file".into(),
                first.to_string_lossy().into_owned(),
                "--remainder-file".into(),
                second.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 3, "{stderr}: {decision}");
        for name in ["account-window", "product-window"] {
            assert_eq!(
                candidate(&decision, name)["allowance"]["value"],
                "unknown",
                "{name}: {decision}"
            );
        }
        deny_outcomes.push((
            candidate(&decision, "account-window")["allowance"].clone(),
            candidate(&decision, "product-window")["allowance"].clone(),
        ));
    }
    assert_eq!(deny_outcomes[0], deny_outcomes[1]);

    let allow_policy = lab.policy(&["account-window", "product-window"], "next", "allow");
    let mut ordered_keys = Vec::new();
    for reverse in [false, true] {
        let (first, second) = if reverse {
            (&alternate, &common)
        } else {
            (&common, &alternate)
        };
        let (code, decision, stderr) = lab.select(
            &allow_policy,
            &[
                "--remainder-file".into(),
                first.to_string_lossy().into_owned(),
                "--remainder-file".into(),
                second.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 0, "{stderr}: {decision}");
        ordered_keys.push((
            keys_of(&decision, "account-window"),
            keys_of(&decision, "product-window"),
        ));
    }
    assert_eq!(ordered_keys[0], ordered_keys[1]);
    for (input_order, (account_keys, product_keys)) in ordered_keys.iter().enumerate() {
        assert!(
            account_keys.iter().any(|key| product_keys.contains(key)),
            "{account_keys:?} {product_keys:?}"
        );
        assert_eq!(account_keys.len(), 6, "{account_keys:?}");
        assert_eq!(product_keys.len(), 4, "{product_keys:?}");
        for reverse_admission in [false, true] {
            let (first_keys, second_keys) = if reverse_admission {
                (product_keys, account_keys)
            } else {
                (account_keys, product_keys)
            };
            let dir = lab.root.join(format!(
                "coordination-conflicting-pools-{input_order}-{reverse_admission}"
            ));
            fs::create_dir_all(&dir).unwrap();
            fs::set_permissions(&dir, fs::Permissions::from_mode(0o700)).unwrap();
            let first = reserve(&dir, "first", first_keys);
            assert_eq!(first.0, 0, "{}", first.2);
            let second = reserve(&dir, "second", second_keys);
            assert_eq!(second.0, 2, "{} {}", second.1, second.2);
            assert!(second.2.contains("pool-limit-full"), "{}", second.2);
        }
    }
}

fn linked_pair(
    direction: &str,
    amount: i32,
) -> (serde_json::Value, serde_json::Value, serde_json::Value) {
    let timestamp = sum_route::remainder::current_time();
    let mut current = observation("devin");
    current["observed_at"] = serde_json::json!(timestamp);
    current["windows"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "id": "weekly",
            "scope": "account",
            "unit": "percent",
            "limits": [{"id": "weekly-remaining", "field": "remaining", "state": if amount == 0 { "zero" } else { "defined" }, "amount": amount}]
        }));
    let daily_edges = if direction == "forward" {
        vec!["weekly"]
    } else {
        Vec::new()
    };
    let weekly_edges = if direction == "reverse" {
        vec!["daily"]
    } else {
        Vec::new()
    };
    let established = serde_json::json!({
        "daily": {
            "category": "restriction",
            "applicability": {"kind": "account", "execution": "unknown"},
            "pool": {"status": "established", "jointly_limits": daily_edges}
        },
        "weekly": {
            "category": "restriction",
            "applicability": {"kind": "account", "execution": "unknown"},
            "pool": {"status": "established", "jointly_limits": weekly_edges}
        }
    });
    let unknown = serde_json::json!({
        "daily": {
            "category": "restriction",
            "applicability": {"kind": "account", "execution": "unknown"},
            "pool": {"status": "unknown"}
        },
        "weekly": {
            "category": "restriction",
            "applicability": {"kind": "account", "execution": "unknown"},
            "pool": {"status": "unknown"}
        }
    });
    (current, established, unknown)
}

#[test]
fn cli_equal_time_unknown_pool_metadata_does_not_erase_established_linked_restrictions() {
    let mut lab = Lab::new();
    lab.template(
        "devin",
        "devin",
        &[],
        serde_json::json!({"windows": ["daily"], "reserve_percent": 25.0}),
    );
    for direction in ["forward", "reverse"] {
        for amount in [0, 10] {
            let (current, established, unknown) = linked_pair(direction, amount);
            let established_file = lab.write_json(
                &format!("linked-established-{direction}-{amount}.json"),
                envelope(Some(&current), "complete", established),
            );
            let unknown_file = lab.write_json(
                &format!("linked-unknown-{direction}-{amount}.json"),
                envelope(Some(&current), "complete", unknown),
            );
            let reason = if amount == 0 {
                "allowance-zero"
            } else {
                "allowance-reserve-blocked"
            };
            for unknown_quota in ["deny", "allow"] {
                let policy = lab.policy(&["devin"], "next", unknown_quota);
                for reverse in [false, true] {
                    let (first, second) = if reverse {
                        (&unknown_file, &established_file)
                    } else {
                        (&established_file, &unknown_file)
                    };
                    let (code, decision, stderr) = lab.select(
                        &policy,
                        &[
                            "--remainder-file".into(),
                            first.to_string_lossy().into_owned(),
                            "--remainder-file".into(),
                            second.to_string_lossy().into_owned(),
                        ],
                    );
                    assert_eq!(
                        code, 3,
                        "{direction} {amount} {unknown_quota} {reverse} {stderr}: {decision}"
                    );
                    let result = candidate(&decision, "devin");
                    assert!(
                        result["allowance"]["windows"]
                            .as_array()
                            .unwrap()
                            .iter()
                            .any(|window| window == "weekly"),
                        "{result}"
                    );
                    assert!(
                        result["reasons"]
                            .as_array()
                            .unwrap()
                            .iter()
                            .any(|candidate_reason| candidate_reason == reason),
                        "{result}"
                    );
                }
            }
        }
    }
}

#[test]
fn cli_equal_time_conflicting_established_jointly_limits_union_and_fail_closed() {
    let mut lab = Lab::new();
    lab.template(
        "devin",
        "devin",
        &[],
        serde_json::json!({"windows": ["daily"], "reserve_percent": 25.0}),
    );
    for direction in ["forward", "reverse"] {
        for amount in [80, 10] {
            let (current, established, _) = linked_pair(direction, amount);
            let mut no_edges = established.clone();
            no_edges["daily"]["pool"]["jointly_limits"] = serde_json::json!([]);
            no_edges["weekly"]["pool"]["jointly_limits"] = serde_json::json!([]);
            let edged_file = lab.write_json(
                &format!("linked-edged-conflict-{direction}-{amount}.json"),
                envelope(Some(&current), "complete", established),
            );
            let unedged_file = lab.write_json(
                &format!("linked-unedged-conflict-{direction}-{amount}.json"),
                envelope(Some(&current), "complete", no_edges),
            );
            let unknown_quota = if amount == 80 { "deny" } else { "allow" };
            let policy = lab.policy(&["devin"], "next", unknown_quota);
            for reverse in [false, true] {
                let (first, second) = if reverse {
                    (&unedged_file, &edged_file)
                } else {
                    (&edged_file, &unedged_file)
                };
                let (code, decision, stderr) = lab.select(
                    &policy,
                    &[
                        "--remainder-file".into(),
                        first.to_string_lossy().into_owned(),
                        "--remainder-file".into(),
                        second.to_string_lossy().into_owned(),
                    ],
                );
                assert_eq!(
                    code, 3,
                    "{direction} {amount} {reverse} {stderr}: {decision}"
                );
                let result = candidate(&decision, "devin");
                assert!(
                    result["allowance"]["windows"]
                        .as_array()
                        .unwrap()
                        .iter()
                        .any(|window| window == "weekly"),
                    "{result}"
                );
                if amount == 80 {
                    assert_eq!(result["allowance"]["value"], "unknown", "{result}");
                } else {
                    assert!(
                        result["reasons"]
                            .as_array()
                            .unwrap()
                            .iter()
                            .any(|reason| reason == "allowance-reserve-blocked"),
                        "{result}"
                    );
                }
            }
        }
    }
}

#[test]
fn cli_equal_time_same_account_strongest_binding_preserves_account_pool_key() {
    let mut lab = Lab::new();
    lab.template(
        "devin",
        "devin",
        &[],
        serde_json::json!({"windows": ["daily"]}),
    );
    let timestamp = sum_route::remainder::current_time();
    let mut verified_observation = observation("devin");
    verified_observation["observed_at"] = serde_json::json!(timestamp);
    let verified = lab.write_json(
        "verified-v2.json",
        envelope(
            Some(&verified_observation),
            "complete",
            serde_json::json!({}),
        ),
    );
    let mut historical = verified_observation.clone();
    historical["account"]["binding"] = "historical".into();
    let historical = lab.write_json("historical-v1.json", historical);
    let policy = lab.policy(&["devin"], "next", "deny");
    let (code, baseline_decision, stderr) = lab.select(
        &policy,
        &[
            "--remainder-file".into(),
            verified.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 0, "{stderr}: {baseline_decision}");
    let baseline_keys: Vec<String> =
        candidate(&baseline_decision, "devin")["allowance"]["pool_keys"]
            .as_array()
            .unwrap()
            .iter()
            .map(|value| value.as_str().unwrap().to_string())
            .collect();
    assert_eq!(baseline_keys.len(), 2, "{baseline_keys:?}");

    for reverse in [false, true] {
        let (first, second) = if reverse {
            (&historical, &verified)
        } else {
            (&verified, &historical)
        };
        let (code, decision, stderr) = lab.select(
            &policy,
            &[
                "--remainder-file".into(),
                first.to_string_lossy().into_owned(),
                "--remainder-file".into(),
                second.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 0, "{stderr}: {decision}");
        let allowance = &candidate(&decision, "devin")["allowance"];
        assert_eq!(allowance["account_binding"], "verified", "{decision}");
        let mixed_keys: Vec<String> = allowance["pool_keys"]
            .as_array()
            .unwrap()
            .iter()
            .map(|value| value.as_str().unwrap().to_string())
            .collect();
        assert_eq!(mixed_keys, baseline_keys, "{decision}");
        let dir = lab
            .root
            .join(format!("coordination-binding-transition-{reverse}"));
        fs::create_dir_all(&dir).unwrap();
        fs::set_permissions(&dir, fs::Permissions::from_mode(0o700)).unwrap();
        let first_reservation = reserve(&dir, "existing", &baseline_keys);
        assert_eq!(first_reservation.0, 0, "{}", first_reservation.2);
        let second_reservation = reserve(&dir, "new", &mixed_keys);
        assert_eq!(
            second_reservation.0, 2,
            "{} {}",
            second_reservation.1, second_reservation.2
        );
        assert!(
            second_reservation.2.contains("pool-limit-full"),
            "{}",
            second_reservation.2
        );
    }

    let mut omitted = verified_observation.clone();
    omitted["account"] = serde_json::json!({"binding": "unknown", "last_observed": ""});
    let omitted = lab.write_json("omitted-account-v1.json", omitted);
    for reverse in [false, true] {
        let (first, second) = if reverse {
            (&omitted, &verified)
        } else {
            (&verified, &omitted)
        };
        let (code, decision, stderr) = lab.select(
            &policy,
            &[
                "--remainder-file".into(),
                first.to_string_lossy().into_owned(),
                "--remainder-file".into(),
                second.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 0, "{stderr}: {decision}");
        let mixed_keys: Vec<String> = candidate(&decision, "devin")["allowance"]["pool_keys"]
            .as_array()
            .unwrap()
            .iter()
            .map(|value| value.as_str().unwrap().to_string())
            .collect();
        assert_eq!(mixed_keys, baseline_keys, "{decision}");
    }
}

#[test]
fn cli_equal_time_different_verified_accounts_are_unknown_and_keyless_under_deny() {
    let mut lab = Lab::new();
    lab.template(
        "devin",
        "devin",
        &[],
        serde_json::json!({"windows": ["daily"]}),
    );
    let timestamp = sum_route::remainder::current_time();
    let mut first_account = observation("devin");
    first_account["observed_at"] = serde_json::json!(timestamp);
    let mut second_account = first_account.clone();
    second_account["account"]["last_observed"] = "different-fixture-account".into();
    let first = lab.write_json("first-account.json", first_account);
    let second = lab.write_json("second-account.json", second_account);
    let policy = lab.policy(&["devin"], "next", "deny");
    let mut outcomes = Vec::new();
    for reverse in [false, true] {
        let (first_file, second_file) = if reverse {
            (&second, &first)
        } else {
            (&first, &second)
        };
        let (code, decision, stderr) = lab.select(
            &policy,
            &[
                "--remainder-file".into(),
                first_file.to_string_lossy().into_owned(),
                "--remainder-file".into(),
                second_file.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 3, "{stderr}: {decision}");
        let result = candidate(&decision, "devin");
        assert_eq!(result["allowance"]["value"], "unknown", "{decision}");
        assert_ne!(result["allowance"]["value"], "defined", "{decision}");
        assert_eq!(result["allowance"]["pool_keys"], serde_json::json!([]));
        outcomes.push(result["allowance"].clone());
    }
    assert_eq!(outcomes[0], outcomes[1]);
}

#[test]
fn cli_equal_time_conflicting_source_bindings_are_unknown_and_keyless_under_deny() {
    let mut lab = Lab::new();
    lab.template(
        "devin",
        "devin",
        &[],
        serde_json::json!({"windows": ["daily"]}),
    );
    let timestamp = sum_route::remainder::current_time();
    let mut unbound = observation("devin");
    unbound["observed_at"] = serde_json::json!(timestamp);
    unbound["account"] = serde_json::json!({"binding": "unknown", "last_observed": ""});
    let alternate_reference = format!("sbv1_{}", "b".repeat(64));
    let mut files = Vec::new();
    for (name, reference) in [
        ("source-binding-a.json", REFERENCE.to_string()),
        ("source-binding-b.json", alternate_reference),
    ] {
        let mut capture = envelope(Some(&unbound), "complete", serde_json::json!({}));
        capture["observation_metadata"][0]["source_binding"]["reference"] =
            serde_json::json!(reference);
        files.push(lab.write_json(name, capture));
    }
    let policy = lab.policy(&["devin"], "next", "deny");
    let mut outcomes = Vec::new();
    for reverse in [false, true] {
        let (first, second) = if reverse {
            (&files[1], &files[0])
        } else {
            (&files[0], &files[1])
        };
        let (code, decision, stderr) = lab.select(
            &policy,
            &[
                "--remainder-file".into(),
                first.to_string_lossy().into_owned(),
                "--remainder-file".into(),
                second.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 3, "{stderr}: {decision}");
        let result = candidate(&decision, "devin");
        assert_eq!(result["allowance"]["value"], "unknown", "{decision}");
        assert_eq!(result["allowance"]["pool_keys"], serde_json::json!([]));
        outcomes.push(result["allowance"].clone());
    }
    assert_eq!(outcomes[0], outcomes[1]);
}

#[test]
fn cli_equal_time_verified_account_preserves_source_overlap_and_account_sharing() {
    let mut lab = Lab::new();
    lab.template(
        "devin",
        "devin",
        &[],
        serde_json::json!({"windows": ["daily"]}),
    );
    let timestamp = sum_route::remainder::current_time();
    let mut unbound = observation("devin");
    unbound["observed_at"] = serde_json::json!(timestamp);
    unbound["account"] = serde_json::json!({"binding": "unknown", "last_observed": ""});
    let source_only = lab.write_json(
        "source-only.json",
        envelope(Some(&unbound), "complete", serde_json::json!({})),
    );
    let mut verified = observation("devin");
    verified["observed_at"] = serde_json::json!(timestamp);
    let verified_file = lab.write_json(
        "verified-account.json",
        envelope(Some(&verified), "complete", serde_json::json!({})),
    );
    let policy = lab.policy(&["devin"], "next", "deny");
    let keys_for = |file: &Path| {
        let (code, decision, stderr) = lab.select(
            &policy,
            &[
                "--remainder-file".into(),
                file.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 0, "{stderr}: {decision}");
        candidate(&decision, "devin")["allowance"]["pool_keys"]
            .as_array()
            .unwrap()
            .iter()
            .map(|value| value.as_str().unwrap().to_string())
            .collect::<Vec<_>>()
    };
    let source_keys = keys_for(&source_only);
    assert_eq!(source_keys.len(), 1, "{source_keys:?}");
    let verified_keys = keys_for(&verified_file);
    assert!(
        source_keys.iter().all(|key| verified_keys.contains(key)),
        "{source_keys:?} {verified_keys:?}"
    );
    assert!(verified_keys.len() > source_keys.len(), "{verified_keys:?}");

    let alternate_reference = format!("sbv1_{}", "b".repeat(64));
    let mut alternate = envelope(Some(&verified), "complete", serde_json::json!({}));
    alternate["observation_metadata"][0]["source_binding"]["reference"] =
        serde_json::json!(alternate_reference);
    let alternate = lab.write_json("alternate-source.json", alternate);
    let alternate_keys = keys_for(&alternate);
    let shared_account_keys: Vec<_> = verified_keys
        .iter()
        .filter(|key| alternate_keys.contains(*key))
        .collect();
    assert_eq!(
        shared_account_keys.len(),
        1,
        "{verified_keys:?} {alternate_keys:?}"
    );
    let account_dir = lab.root.join("coordination-account-sharing");
    fs::create_dir_all(&account_dir).unwrap();
    fs::set_permissions(&account_dir, fs::Permissions::from_mode(0o700)).unwrap();
    let first = reserve(&account_dir, "first", &verified_keys);
    assert_eq!(first.0, 0, "{}", first.2);
    let second = reserve(&account_dir, "second", &alternate_keys);
    assert_eq!(second.0, 2, "{} {}", second.1, second.2);
    assert!(second.2.contains("pool-limit-full"), "{}", second.2);

    for reverse in [false, true] {
        let (first_file, second_file) = if reverse {
            (&verified_file, &source_only)
        } else {
            (&source_only, &verified_file)
        };
        let (code, decision, stderr) = lab.select(
            &policy,
            &[
                "--remainder-file".into(),
                first_file.to_string_lossy().into_owned(),
                "--remainder-file".into(),
                second_file.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 0, "{stderr}: {decision}");
        let merged_keys: Vec<String> = candidate(&decision, "devin")["allowance"]["pool_keys"]
            .as_array()
            .unwrap()
            .iter()
            .map(|value| value.as_str().unwrap().to_string())
            .collect();
        assert!(
            source_keys.iter().all(|key| merged_keys.contains(key)),
            "{source_keys:?} {merged_keys:?}"
        );
        assert!(
            verified_keys.iter().all(|key| merged_keys.contains(key)),
            "{verified_keys:?} {merged_keys:?}"
        );
        let dir = lab
            .root
            .join(format!("coordination-source-transition-{reverse}"));
        fs::create_dir_all(&dir).unwrap();
        fs::set_permissions(&dir, fs::Permissions::from_mode(0o700)).unwrap();
        let held = reserve(&dir, "held", &source_keys);
        assert_eq!(held.0, 0, "{}", held.2);
        let later = reserve(&dir, "later", &merged_keys);
        assert_eq!(later.0, 2, "{} {}", later.1, later.2);
        assert!(later.2.contains("pool-limit-full"), "{}", later.2);
    }
}

#[test]
fn cli_equal_time_unknown_category_preserves_balance_and_conflicts_fail_closed() {
    let timestamp = sum_route::remainder::current_time();
    let metadata_for = |category: &str| {
        serde_json::json!({
            "capacity": {
                "category": category,
                "applicability": {"kind": "account", "execution": "unknown"},
                "pool": {"status": "unknown"}
            }
        })
    };
    for (label, second_category) in [
        ("unknown-duplicate", "unknown"),
        ("included-conflict", "included"),
    ] {
        let mut lab = Lab::new();
        lab.template(
            "classified",
            "grok",
            &[],
            serde_json::json!({"windows": ["capacity"]}),
        );
        let mut capacity = observation("grok");
        capacity["observed_at"] = serde_json::json!(timestamp);
        capacity["windows"][0]["id"] = serde_json::json!("capacity");
        let balance = lab.write_json(
            &format!("{label}-balance.json"),
            envelope(Some(&capacity), "complete", metadata_for("balance")),
        );
        let other = lab.write_json(
            &format!("{label}-other.json"),
            envelope(Some(&capacity), "complete", metadata_for(second_category)),
        );
        let policy = lab.policy(&["classified"], "next", "deny");
        let (code, decision, stderr) = lab.select(
            &policy,
            &[
                "--remainder-file".into(),
                balance.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 3, "{label} balance alone {stderr}: {decision}");
        assert_ne!(
            candidate(&decision, "classified")["spend"]["route"],
            "included-allowance",
            "{decision}"
        );
        for reverse in [false, true] {
            let (first, second) = if reverse {
                (&other, &balance)
            } else {
                (&balance, &other)
            };
            let (code, decision, stderr) = lab.select(
                &policy,
                &[
                    "--remainder-file".into(),
                    first.to_string_lossy().into_owned(),
                    "--remainder-file".into(),
                    second.to_string_lossy().into_owned(),
                ],
            );
            assert_eq!(code, 3, "{label} reverse={reverse} {stderr}: {decision}");
            let result = candidate(&decision, "classified");
            assert_eq!(result["allowance"]["value"], "unknown", "{decision}");
            assert_ne!(result["spend"]["route"], "included-allowance", "{decision}");
        }
    }
}

#[test]
fn cli_caller_preference_attribution_uses_complete_pre_hint_allowance_rank() {
    let mut lab = Lab::new();
    lab.template("devin", "devin", &[], serde_json::Value::Null);
    lab.template("grok-ambient", "grok", &[], serde_json::Value::Null);
    let mut partial = observation("devin");
    partial["outcome"] = "partial".into();
    let partial = lab.write_json("partial-devin.json", partial);
    let fresh_grok = lab.write_json("fresh-grok.json", observation("grok"));
    let fresh_devin = lab.write_json("fresh-devin.json", observation("devin"));
    let policy_path = lab.policy(&["devin", "grok-ambient"], "next", "allow");
    let mut policy: serde_json::Value =
        serde_json::from_str(&fs::read_to_string(&policy_path).unwrap()).unwrap();
    policy["roles"]["build"]["quota"] = "prefer-headroom".into();
    fs::write(&policy_path, serde_json::to_string(&policy).unwrap()).unwrap();

    for (devin_file, expected_reason) in
        [(&partial, "headroom"), (&fresh_devin, "caller-preference")]
    {
        let (code, decision, stderr) = lab.select(
            &policy_path,
            &[
                "--remainder-file".into(),
                devin_file.to_string_lossy().into_owned(),
                "--remainder-file".into(),
                fresh_grok.to_string_lossy().into_owned(),
                "--prefer-template".into(),
                "grok-ambient".into(),
            ],
        );
        assert_eq!(code, 0, "{stderr}: {decision}");
        assert_eq!(decision["template"], "grok-ambient", "{decision}");
        assert!(
            decision["reasons"]
                .as_array()
                .unwrap()
                .iter()
                .any(|reason| reason == expected_reason),
            "{expected_reason}: {decision}"
        );
    }
}

#[test]
fn cli_equal_time_source_binding_extension_conflict_preserves_source_pool_key() {
    let mut lab = Lab::new();
    lab.template(
        "devin",
        "devin",
        &[],
        serde_json::json!({"windows": ["daily"]}),
    );
    let timestamp = sum_route::remainder::current_time();
    let mut unbound = observation("devin");
    unbound["observed_at"] = serde_json::json!(timestamp);
    unbound["account"] = serde_json::json!({"binding": "unknown", "last_observed": ""});
    let mut source_capture = envelope(Some(&unbound), "complete", serde_json::json!({}));
    source_capture["observation_metadata"][0]["source_binding"]["provider_trace"] =
        serde_json::json!("first-extension");
    let source_file = lab.write_json("source-extension-first.json", source_capture);

    let mut verified = observation("devin");
    verified["observed_at"] = serde_json::json!(timestamp);
    let mut verified_capture = envelope(Some(&verified), "complete", serde_json::json!({}));
    verified_capture["observation_metadata"][0]["source_binding"]["provider_trace"] =
        serde_json::json!("second-extension");
    let verified_file = lab.write_json("source-extension-verified.json", verified_capture);

    let policy = lab.policy(&["devin"], "next", "allow");
    let keys_for = |file: &Path| {
        let (code, decision, stderr) = lab.select(
            &policy,
            &[
                "--remainder-file".into(),
                file.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 0, "{stderr}: {decision}");
        candidate(&decision, "devin")["allowance"]["pool_keys"]
            .as_array()
            .unwrap()
            .iter()
            .map(|value| value.as_str().unwrap().to_string())
            .collect::<Vec<_>>()
    };
    let held_keys = keys_for(&source_file);
    assert_eq!(held_keys.len(), 1, "{held_keys:?}");

    for reverse in [false, true] {
        let (first, second) = if reverse {
            (&verified_file, &source_file)
        } else {
            (&source_file, &verified_file)
        };
        let (code, decision, stderr) = lab.select(
            &policy,
            &[
                "--remainder-file".into(),
                first.to_string_lossy().into_owned(),
                "--remainder-file".into(),
                second.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 0, "{stderr}: {decision}");
        let merged_keys: Vec<String> = candidate(&decision, "devin")["allowance"]["pool_keys"]
            .as_array()
            .unwrap()
            .iter()
            .map(|value| value.as_str().unwrap().to_string())
            .collect();
        assert!(
            held_keys.iter().all(|key| merged_keys.contains(key)),
            "{held_keys:?} {merged_keys:?} {decision}"
        );
        let dir = lab
            .root
            .join(format!("coordination-source-extension-{reverse}"));
        fs::create_dir_all(&dir).unwrap();
        fs::set_permissions(&dir, fs::Permissions::from_mode(0o700)).unwrap();
        let held = reserve(&dir, "held", &held_keys);
        assert_eq!(held.0, 0, "{}", held.2);
        let later = reserve(&dir, "later", &merged_keys);
        assert_eq!(later.0, 2, "{} {}", later.1, later.2);
        assert!(later.2.contains("pool-limit-full"), "{}", later.2);
    }
}

#[test]
fn cli_equal_time_scope_conflict_preserves_account_pool_overlap_under_allow() {
    let mut lab = Lab::new();
    lab.template(
        "devin",
        "devin",
        &[],
        serde_json::json!({"windows": ["daily"]}),
    );
    let timestamp = sum_route::remainder::current_time();
    let mut account = observation("devin");
    account["observed_at"] = serde_json::json!(timestamp);
    let account_file = lab.write_json(
        "scope-account.json",
        envelope(Some(&account), "complete", serde_json::json!({})),
    );
    let mut product = account.clone();
    product["windows"][0]["scope"] = "product".into();
    let product_file = lab.write_json(
        "scope-product.json",
        envelope(Some(&product), "complete", serde_json::json!({})),
    );

    let allow_policy = lab.policy(&["devin"], "next", "allow");
    let mut deny_json: serde_json::Value =
        serde_json::from_str(&fs::read_to_string(&allow_policy).unwrap()).unwrap();
    deny_json["roles"]["build"]["unknown_quota"] = "deny".into();
    let deny_policy = lab.write_json("deny-policy.json", deny_json);
    let keys_for = |file: &Path| {
        let (code, decision, stderr) = lab.select(
            &allow_policy,
            &[
                "--remainder-file".into(),
                file.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 0, "{stderr}: {decision}");
        candidate(&decision, "devin")["allowance"]["pool_keys"]
            .as_array()
            .unwrap()
            .iter()
            .map(|value| value.as_str().unwrap().to_string())
            .collect::<Vec<_>>()
    };
    let held_keys = keys_for(&account_file);
    assert_eq!(held_keys.len(), 2, "{held_keys:?}");

    for reverse in [false, true] {
        let (first, second) = if reverse {
            (&product_file, &account_file)
        } else {
            (&account_file, &product_file)
        };
        let files = [
            "--remainder-file".to_string(),
            first.to_string_lossy().into_owned(),
            "--remainder-file".to_string(),
            second.to_string_lossy().into_owned(),
        ];
        let (code, deny_decision, stderr) = lab.select(&deny_policy, &files);
        assert_eq!(code, 3, "{stderr}: {deny_decision}");
        assert_eq!(
            candidate(&deny_decision, "devin")["allowance"]["value"],
            "unknown",
            "{deny_decision}"
        );

        let (code, decision, stderr) = lab.select(&allow_policy, &files);
        assert_eq!(code, 0, "{stderr}: {decision}");
        let merged_keys: Vec<String> = candidate(&decision, "devin")["allowance"]["pool_keys"]
            .as_array()
            .unwrap()
            .iter()
            .map(|value| value.as_str().unwrap().to_string())
            .collect();
        assert!(
            held_keys.iter().all(|key| merged_keys.contains(key)),
            "{held_keys:?} {merged_keys:?} {decision}"
        );
        let dir = lab
            .root
            .join(format!("coordination-scope-conflict-{reverse}"));
        fs::create_dir_all(&dir).unwrap();
        fs::set_permissions(&dir, fs::Permissions::from_mode(0o700)).unwrap();
        let held = reserve(&dir, "held", &held_keys);
        assert_eq!(held.0, 0, "{}", held.2);
        let later = reserve(&dir, "later", &merged_keys);
        assert_eq!(later.0, 2, "{} {}", later.1, later.2);
        assert!(later.2.contains("pool-limit-full"), "{}", later.2);
    }
}

#[test]
fn cli_equal_time_pace_conflict_preserves_zero_and_reserve_readings() {
    for (amount, state, expected_reason) in [
        (0, "zero", "allowance-zero"),
        (10, "defined", "allowance-reserve-blocked"),
    ] {
        let mut lab = Lab::new();
        lab.template(
            "devin",
            "devin",
            &[],
            serde_json::json!({"windows": ["daily"], "reserve_percent": 25.0}),
        );
        let timestamp = sum_route::remainder::current_time();
        let mut files = Vec::new();
        for (label, reserve_percent_points) in [("first", 15), ("second", 20)] {
            let mut current = observation("devin");
            current["observed_at"] = serde_json::json!(timestamp);
            current["windows"][0]["limits"][0]["state"] = serde_json::json!(state);
            current["windows"][0]["limits"][0]["amount"] = serde_json::json!(amount);
            current["windows"][0]["pace"] = serde_json::json!({
                "calculation": "uniform_percent_reserve_v1",
                "status": "ahead",
                "reserve_percent_points": reserve_percent_points,
            });
            files.push(lab.write_json(&format!("pace-{amount}-{label}.json"), current));
        }
        let policy = lab.policy(&["devin"], "next", "allow");
        for reverse in [false, true] {
            let (first, second) = if reverse {
                (&files[1], &files[0])
            } else {
                (&files[0], &files[1])
            };
            let (code, decision, stderr) = lab.select(
                &policy,
                &[
                    "--remainder-file".into(),
                    first.to_string_lossy().into_owned(),
                    "--remainder-file".into(),
                    second.to_string_lossy().into_owned(),
                ],
            );
            assert_eq!(code, 3, "{amount} reverse={reverse} {stderr}: {decision}");
            let result = candidate(&decision, "devin");
            assert_eq!(result["spend"]["paid_authorization"], "denied", "{result}");
            assert!(
                result["reasons"]
                    .as_array()
                    .unwrap()
                    .iter()
                    .any(|reason| reason == expected_reason),
                "{result}"
            );
        }
    }
}

#[test]
fn cli_equal_time_conflicting_readings_remain_unknown_despite_pace_reconciliation() {
    let mut lab = Lab::new();
    lab.template(
        "devin",
        "devin",
        &[],
        serde_json::json!({"windows": ["daily"], "reserve_percent": 25.0}),
    );
    let timestamp = sum_route::remainder::current_time();
    let mut zero = observation("devin");
    zero["observed_at"] = serde_json::json!(timestamp);
    zero["windows"][0]["limits"][0]["state"] = serde_json::json!("zero");
    zero["windows"][0]["limits"][0]["amount"] = serde_json::json!(0);
    zero["windows"][0]["pace"] = serde_json::json!({
        "calculation": "uniform_percent_reserve_v1",
        "status": "ahead",
        "reserve_percent_points": 15,
    });
    let zero = lab.write_json("pace-conflict-zero.json", zero);
    let mut available = observation("devin");
    available["observed_at"] = serde_json::json!(timestamp);
    available["windows"][0]["pace"] = serde_json::json!({
        "calculation": "uniform_percent_reserve_v1",
        "status": "ahead",
        "reserve_percent_points": 20,
    });
    let available = lab.write_json("pace-conflict-available.json", available);
    let policy = lab.policy(&["devin"], "next", "allow");
    for reverse in [false, true] {
        let (first, second) = if reverse {
            (&available, &zero)
        } else {
            (&zero, &available)
        };
        let (code, decision, stderr) = lab.select(
            &policy,
            &[
                "--remainder-file".into(),
                first.to_string_lossy().into_owned(),
                "--remainder-file".into(),
                second.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 0, "reverse={reverse} {stderr}: {decision}");
        let result = candidate(&decision, "devin");
        assert_eq!(result["allowance"]["value"], "unknown", "{result}");
        assert_eq!(result["allowance"]["current_zero"], false, "{result}");
        assert_eq!(result["allowance"]["reserve_blocked"], false, "{result}");
    }
}

fn git_checkout(path: &Path) {
    fs::create_dir_all(path).unwrap();
    let output = Command::new("git")
        .arg("-C")
        .arg(path)
        .args(["init", "--quiet"])
        .output()
        .unwrap();
    assert!(
        output.status.success(),
        "{}",
        String::from_utf8_lossy(&output.stderr)
    );
}

fn reserve_constrained(
    dir: &Path,
    assignment: &str,
    keys: &[String],
    checkout: &Path,
) -> (i32, String, String) {
    let mut args = vec![
        "reserve".to_string(),
        "--coordination-dir".into(),
        dir.to_string_lossy().into_owned(),
        "--task-id".into(),
        "task".into(),
        "--assignment-id".into(),
        assignment.into(),
        "--role".into(),
        "build".into(),
        "--template".into(),
        "template".into(),
        "--policy-revision".into(),
        "policy".into(),
        "--template-revision".into(),
        "template".into(),
        "--pool-limit".into(),
        "1".into(),
        "--total-limit".into(),
        "4".into(),
        "--repository".into(),
        "fixture/repo".into(),
        "--repository-limit".into(),
        "4".into(),
        "--checkout".into(),
        checkout.to_string_lossy().into_owned(),
        "--checkout-limit".into(),
        "1".into(),
    ];
    for key in keys {
        args.push("--pool-key".into());
        args.push(key.clone());
    }
    let output = Command::new(env!("CARGO_BIN_EXE_sum-route"))
        .args(args)
        .output()
        .unwrap();
    (
        output.status.code().unwrap(),
        String::from_utf8_lossy(&output.stdout).into_owned(),
        String::from_utf8_lossy(&output.stderr).into_owned(),
    )
}

fn allowance_pool_keys(decision: &serde_json::Value, name: &str) -> Vec<String> {
    candidate(decision, name)["allowance"]["pool_keys"]
        .as_array()
        .unwrap()
        .iter()
        .map(|key| key.as_str().unwrap().to_string())
        .collect()
}

fn equal_time_scope_files(lab: &Lab) -> (PathBuf, PathBuf) {
    let timestamp = sum_route::remainder::current_time();
    let mut partial = observation("devin");
    partial["observed_at"] = serde_json::json!(timestamp);
    partial["outcome"] = serde_json::json!("partial");
    let first = lab.write_json(
        "default-scope-partial.json",
        envelope(Some(&partial), "partial", serde_json::json!({})),
    );

    let mut complete = partial.clone();
    complete["outcome"] = serde_json::json!("complete");
    complete["windows"][0]["scope"] = serde_json::json!("product");
    complete["windows"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "id": "additional-product",
            "scope": "product",
            "unit": "percent",
            "limits": [{"id": "product_remaining", "field": "remaining", "state": "defined", "amount": 90}]
        }));
    let metadata = serde_json::json!({
        "additional-product": {
            "category": "restriction",
            "applicability": {"kind": "product", "subject": "build", "execution": "true"},
            "pool": {"status": "established", "id": "fixture-product-pool", "jointly_limits": []}
        }
    });
    let second = lab.write_json(
        "default-scope-complete.json",
        envelope(Some(&complete), "complete", metadata),
    );
    (first, second)
}

#[test]
fn cli_provider_default_scope_conflict_preserves_held_pool_keys_in_both_file_orders() {
    let mut lab = Lab::new();
    lab.template("devin", "devin", &[], serde_json::Value::Null);
    let (partial, complete) = equal_time_scope_files(&lab);

    for reverse in [false, true] {
        let allow_policy = lab.policy(&["devin"], "next", "allow");
        let (code, held, stderr) = lab.select(
            &allow_policy,
            &[
                "--remainder-file".into(),
                partial.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 0, "reverse={reverse} {stderr}: {held}");
        let held_keys = allowance_pool_keys(&held, "devin");
        assert_eq!(held_keys.len(), 2, "{held_keys:?}");
        let coordination = lab
            .root
            .join(format!("default-scope-coordination-{reverse}"));
        fs::create_dir_all(&coordination).unwrap();
        fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
        let first_checkout = lab
            .root
            .join(format!("default-scope-first-checkout-{reverse}"));
        let second_checkout = lab
            .root
            .join(format!("default-scope-second-checkout-{reverse}"));
        git_checkout(&first_checkout);
        git_checkout(&second_checkout);
        let first = reserve_constrained(&coordination, "first", &held_keys, &first_checkout);
        assert_eq!(first.0, 0, "{}", first.2);

        let (first_file, second_file) = if reverse {
            (&complete, &partial)
        } else {
            (&partial, &complete)
        };
        let files = [
            "--remainder-file".to_string(),
            first_file.to_string_lossy().into_owned(),
            "--remainder-file".into(),
            second_file.to_string_lossy().into_owned(),
        ];
        let (code, merged, stderr) = lab.select(&allow_policy, &files);
        assert_eq!(code, 0, "reverse={reverse} {stderr}: {merged}");
        let merged_allowance = &candidate(&merged, "devin")["allowance"];
        assert_eq!(merged_allowance["value"], "unknown", "{merged}");
        let merged_keys = allowance_pool_keys(&merged, "devin");
        assert!(
            held_keys.iter().all(|key| merged_keys.contains(key)),
            "held={held_keys:?} merged={merged_keys:?}"
        );
        let second = reserve_constrained(&coordination, "second", &merged_keys, &second_checkout);
        assert_eq!(second.0, 2, "{} {}", second.1, second.2);
        assert!(second.2.contains("pool-limit-full"), "{}", second.2);

        let deny_policy = lab.policy(&["devin"], "next", "deny");
        let (code, denied, stderr) = lab.select(&deny_policy, &files);
        assert_eq!(code, 3, "reverse={reverse} {stderr}: {denied}");
        assert_eq!(
            candidate(&denied, "devin")["allowance"]["value"],
            "unknown",
            "{denied}"
        );
        assert!(
            candidate(&denied, "devin")["reasons"]
                .as_array()
                .unwrap()
                .iter()
                .any(|reason| reason == "quota-unknown-denied"),
            "{denied}"
        );
    }
}

#[test]
fn cli_equal_time_conflicting_explicit_applicability_remains_included_and_unknown() {
    let mut lab = Lab::new();
    lab.template("devin", "devin", &[], serde_json::Value::Null);
    let timestamp = sum_route::remainder::current_time();
    let mut base = observation("devin");
    base["observed_at"] = serde_json::json!(timestamp);
    let first_metadata = serde_json::json!({
        "daily": {
            "category": "restriction",
            "applicability": {"kind": "product", "subject": "build", "execution": "true"},
            "pool": {"status": "established"}
        }
    });
    let first = lab.write_json(
        "explicit-applicability-first.json",
        envelope(Some(&base), "complete", first_metadata),
    );

    let mut second_observation = base.clone();
    second_observation["windows"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "id": "additional-product",
            "scope": "product",
            "unit": "percent",
            "limits": [{"id": "product_remaining", "field": "remaining", "state": "defined", "amount": 90}]
        }));
    let second_metadata = serde_json::json!({
        "daily": {
            "category": "restriction",
            "applicability": {"kind": "product", "subject": "unrelated", "execution": "true"},
            "pool": {"status": "established"}
        },
        "additional-product": {
            "category": "restriction",
            "applicability": {"kind": "product", "subject": "build", "execution": "true"},
            "pool": {"status": "established", "id": "fixture-product-pool"}
        }
    });
    let second = lab.write_json(
        "explicit-applicability-second.json",
        envelope(Some(&second_observation), "complete", second_metadata),
    );

    for reverse in [false, true] {
        let (first_file, second_file) = if reverse {
            (&second, &first)
        } else {
            (&first, &second)
        };
        let files = [
            "--remainder-file".to_string(),
            first_file.to_string_lossy().into_owned(),
            "--remainder-file".into(),
            second_file.to_string_lossy().into_owned(),
        ];
        let allow_policy = lab.policy(&["devin"], "next", "allow");
        let (code, decision, stderr) = lab.select(&allow_policy, &files);
        assert_eq!(code, 0, "reverse={reverse} {stderr}: {decision}");
        let result = candidate(&decision, "devin");
        assert_eq!(result["allowance"]["value"], "unknown", "{result}");
        assert!(
            result["allowance"]["windows"]
                .as_array()
                .unwrap()
                .iter()
                .any(|window| window == "daily"),
            "{result}"
        );

        let deny_policy = lab.policy(&["devin"], "next", "deny");
        let (code, denied, stderr) = lab.select(&deny_policy, &files);
        assert_eq!(code, 3, "reverse={reverse} {stderr}: {denied}");
        assert_eq!(
            candidate(&denied, "devin")["allowance"]["value"],
            "unknown",
            "{denied}"
        );
    }
}

#[test]
fn cli_equal_time_unit_conflict_does_not_spend_filter_demonstrated_included_window() {
    let mut lab = Lab::new();
    lab.template("grok", "grok", &[], serde_json::Value::Null);
    let timestamp = sum_route::remainder::current_time();
    let mut percent = observation("grok");
    percent["observed_at"] = serde_json::json!(timestamp);
    let percent_file = lab.write_json(
        "unit-conflict-percent.json",
        envelope(Some(&percent), "complete", serde_json::json!({})),
    );

    let mut credits = percent.clone();
    credits["windows"][0]["unit"] = serde_json::json!("credits");
    credits["windows"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "id": "product:api",
            "scope": "product",
            "unit": "percent",
            "limits": [{"id": "product_remaining", "field": "remaining", "state": "defined", "amount": 90}]
        }));
    let metadata = serde_json::json!({
        "product:api": {
            "category": "restriction",
            "applicability": {"kind": "product", "subject": "build", "execution": "true"},
            "pool": {"status": "established"}
        }
    });
    let credits_file = lab.write_json(
        "unit-conflict-credits.json",
        envelope(Some(&credits), "complete", metadata),
    );

    for reverse in [false, true] {
        let (first, second) = if reverse {
            (&credits_file, &percent_file)
        } else {
            (&percent_file, &credits_file)
        };
        let files = [
            "--remainder-file".to_string(),
            first.to_string_lossy().into_owned(),
            "--remainder-file".into(),
            second.to_string_lossy().into_owned(),
        ];
        let allow_policy = lab.policy(&["grok"], "next", "allow");
        let (code, decision, stderr) = lab.select(&allow_policy, &files);
        assert_eq!(code, 0, "reverse={reverse} {stderr}: {decision}");
        let result = candidate(&decision, "grok");
        assert_eq!(result["allowance"]["value"], "unknown", "{result}");
        assert!(
            result["allowance"]["windows"]
                .as_array()
                .unwrap()
                .iter()
                .any(|window| window == "credits"),
            "{result}"
        );
        assert!(
            !result["allowance"]["pool_keys"]
                .as_array()
                .unwrap()
                .is_empty(),
            "{result}"
        );

        let deny_policy = lab.policy(&["grok"], "next", "deny");
        let (code, denied, stderr) = lab.select(&deny_policy, &files);
        assert_eq!(code, 3, "reverse={reverse} {stderr}: {denied}");
        assert_eq!(
            candidate(&denied, "grok")["allowance"]["value"],
            "unknown",
            "{denied}"
        );
    }
}

#[test]
fn cli_equal_time_omitted_applicability_preserves_positive_evidence_as_unknown() {
    let mut lab = Lab::new();
    lab.template("devin", "devin", &[], serde_json::Value::Null);
    let timestamp = sum_route::remainder::current_time();
    let mut base = observation("devin");
    base["observed_at"] = serde_json::json!(timestamp);
    let omitted_entry = lab.write_json(
        "applicability-omitted-entry.json",
        envelope(Some(&base), "complete", serde_json::json!({})),
    );
    let omitted_field = lab.write_json(
        "applicability-omitted-field.json",
        envelope(
            Some(&base),
            "complete",
            serde_json::json!({
                "daily": {"category": "restriction", "pool": {"status": "unknown"}}
            }),
        ),
    );
    let metadata = serde_json::json!({
        "daily": {
            "category": "restriction",
            "applicability": {"kind": "product", "subject": "build", "execution": "true"},
            "pool": {"status": "established"}
        }
    });
    let explicit = lab.write_json(
        "applicability-explicit.json",
        envelope(Some(&base), "complete", metadata),
    );

    for (label, omitted) in [("entry", &omitted_entry), ("field", &omitted_field)] {
        for reverse in [false, true] {
            let (first, second) = if reverse {
                (&explicit, omitted)
            } else {
                (omitted, &explicit)
            };
            let files = [
                "--remainder-file".to_string(),
                first.to_string_lossy().into_owned(),
                "--remainder-file".into(),
                second.to_string_lossy().into_owned(),
            ];
            let allow_policy = lab.policy(&["devin"], "next", "allow");
            let (code, decision, stderr) = lab.select(&allow_policy, &files);
            assert_eq!(code, 0, "{label} reverse={reverse} {stderr}: {decision}");
            let result = candidate(&decision, "devin");
            assert_eq!(result["allowance"]["value"], "unknown", "{result}");
            assert!(
                result["allowance"]["windows"]
                    .as_array()
                    .unwrap()
                    .iter()
                    .any(|window| window == "daily"),
                "{result}"
            );

            let deny_policy = lab.policy(&["devin"], "next", "deny");
            let (code, denied, stderr) = lab.select(&deny_policy, &files);
            assert_eq!(code, 3, "{label} reverse={reverse} {stderr}: {denied}");
        }
    }
}

fn assert_equal_time_conflict_preserves_held_pool(
    lab: &Lab,
    first_capture: &Path,
    second_capture: &Path,
    held_keys: &[String],
    label: &str,
) {
    for reverse in [false, true] {
        let coordination = lab.root.join(format!("{label}-coordination-{reverse}"));
        fs::create_dir_all(&coordination).unwrap();
        fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
        let first_checkout = lab.root.join(format!("{label}-first-checkout-{reverse}"));
        let second_checkout = lab.root.join(format!("{label}-second-checkout-{reverse}"));
        git_checkout(&first_checkout);
        git_checkout(&second_checkout);
        let held = reserve_constrained(&coordination, "held", held_keys, &first_checkout);
        assert_eq!(held.0, 0, "{}", held.2);

        let (first_file, second_file) = if reverse {
            (second_capture, first_capture)
        } else {
            (first_capture, second_capture)
        };
        let files = [
            "--remainder-file".to_string(),
            first_file.to_string_lossy().into_owned(),
            "--remainder-file".to_string(),
            second_file.to_string_lossy().into_owned(),
        ];
        let allow_policy = lab.policy(&["devin"], "next", "allow");
        let (code, decision, stderr) = lab.select(&allow_policy, &files);
        assert_eq!(code, 0, "{label} reverse={reverse} {stderr}: {decision}");
        let allowance = &candidate(&decision, "devin")["allowance"];
        assert_eq!(allowance["value"], "unknown", "{decision}");
        let merged_keys = allowance_pool_keys(&decision, "devin");
        assert!(
            held_keys.iter().all(|key| merged_keys.contains(key)),
            "held={held_keys:?} merged={merged_keys:?}"
        );
        let second = reserve_constrained(&coordination, "second", &merged_keys, &second_checkout);
        assert_eq!(second.0, 2, "{} {}", second.1, second.2);
        assert!(second.2.contains("pool-limit-full"), "{}", second.2);

        let deny_policy = lab.policy(&["devin"], "next", "deny");
        let (code, denied, stderr) = lab.select(&deny_policy, &files);
        assert_eq!(code, 3, "{label} reverse={reverse} {stderr}: {denied}");
        let denied_candidate = candidate(&denied, "devin");
        assert_eq!(
            denied_candidate["allowance"]["value"], "unknown",
            "{denied}"
        );
        assert!(
            denied_candidate["reasons"]
                .as_array()
                .unwrap()
                .iter()
                .any(|reason| reason == "quota-unknown-denied"),
            "{denied}"
        );
    }
}

fn conflicting_product_capture(lab: &Lab, name: &str, timestamp: &str) -> PathBuf {
    let mut complete = observation("devin");
    complete["observed_at"] = serde_json::json!(timestamp);
    complete["windows"][0]["scope"] = serde_json::json!("product");
    complete["windows"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "id": "additional-product",
            "scope": "product",
            "unit": "percent",
            "limits": [{"id": "product_remaining", "field": "remaining", "state": "defined", "amount": 90}]
        }));
    let metadata = serde_json::json!({
        "daily": {
            "category": "restriction",
            "applicability": {"kind": "product", "subject": "unrelated", "execution": "true"},
            "pool": {"status": "established"}
        },
        "additional-product": {
            "category": "restriction",
            "applicability": {"kind": "product", "subject": "build", "execution": "true"},
            "pool": {"status": "established", "id": "fixture-product-pool"}
        }
    });
    lab.write_json(name, envelope(Some(&complete), "complete", metadata))
}

#[test]
fn cli_equal_time_metadata_free_daily_and_nonmatching_typed_copy_preserve_held_pool() {
    let mut lab = Lab::new();
    lab.template("devin", "devin", &[], serde_json::Value::Null);
    let timestamp = sum_route::remainder::current_time();
    let mut partial = observation("devin");
    partial["observed_at"] = serde_json::json!(timestamp);
    partial["outcome"] = serde_json::json!("partial");
    let partial = lab.write_json(
        "r13-metadata-free-partial.json",
        envelope(Some(&partial), "partial", serde_json::json!({})),
    );
    let conflicting =
        conflicting_product_capture(&lab, "r13-metadata-free-conflicting.json", &timestamp);
    let allow_policy = lab.policy(&["devin"], "next", "allow");
    let (code, held_decision, stderr) = lab.select(
        &allow_policy,
        &[
            "--remainder-file".into(),
            partial.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 0, "{stderr}: {held_decision}");
    let held_keys = allowance_pool_keys(&held_decision, "devin");
    assert!(!held_keys.is_empty(), "{held_decision}");
    assert_equal_time_conflict_preserves_held_pool(
        &lab,
        &partial,
        &conflicting,
        &held_keys,
        "r13-v2-v2",
    );
}

#[test]
fn cli_equal_time_standalone_v1_and_nonmatching_typed_copy_preserve_held_pool() {
    let mut lab = Lab::new();
    lab.template("devin", "devin", &[], serde_json::Value::Null);
    let timestamp = sum_route::remainder::current_time();
    let mut standalone = observation("devin");
    standalone["observed_at"] = serde_json::json!(timestamp);
    let standalone = lab.write_json("r13-standalone-v1.json", standalone);
    let conflicting =
        conflicting_product_capture(&lab, "r13-standalone-conflicting.json", &timestamp);
    let allow_policy = lab.policy(&["devin"], "next", "allow");
    let (code, held_decision, stderr) = lab.select(
        &allow_policy,
        &[
            "--remainder-file".into(),
            standalone.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 0, "{stderr}: {held_decision}");
    let held_keys = allowance_pool_keys(&held_decision, "devin");
    assert!(!held_keys.is_empty(), "{held_decision}");
    assert_equal_time_conflict_preserves_held_pool(
        &lab,
        &standalone,
        &conflicting,
        &held_keys,
        "r13-v1-v2",
    );
}

#[test]
fn cli_equal_time_standalone_v1_execution_unknown_daily_is_not_hidden_by_weekly_defined() {
    let mut lab = Lab::new();
    lab.template("devin", "devin", &[], serde_json::Value::Null);
    let timestamp = sum_route::remainder::current_time();
    let mut standalone = observation("devin");
    standalone["observed_at"] = serde_json::json!(timestamp);
    let standalone = lab.write_json("r13-weekly-standalone.json", standalone);

    let mut v2 = observation("devin");
    v2["observed_at"] = serde_json::json!(timestamp);
    v2["windows"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "id": "weekly",
            "scope": "account",
            "unit": "percent",
            "limits": [{"id": "weekly_remaining", "field": "remaining", "state": "defined", "amount": 90}]
        }));
    let metadata = serde_json::json!({
        "daily": {
            "category": "restriction",
            "applicability": {"kind": "account", "execution": "unknown"},
            "pool": {"status": "established"}
        },
        "weekly": {
            "category": "restriction",
            "applicability": {"kind": "account", "execution": "true"},
            "pool": {"status": "established"}
        }
    });
    let v2 = lab.write_json(
        "r13-weekly-execution-unknown.json",
        envelope(Some(&v2), "complete", metadata),
    );

    for reverse in [false, true] {
        let (first, second) = if reverse {
            (&v2, &standalone)
        } else {
            (&standalone, &v2)
        };
        let deny_policy = lab.policy(&["devin"], "next", "deny");
        let (code, decision, stderr) = lab.select(
            &deny_policy,
            &[
                "--remainder-file".into(),
                first.to_string_lossy().into_owned(),
                "--remainder-file".into(),
                second.to_string_lossy().into_owned(),
            ],
        );
        assert_eq!(code, 3, "reverse={reverse} {stderr}: {decision}");
        let result = candidate(&decision, "devin");
        assert_eq!(result["allowance"]["value"], "unknown", "{decision}");
        assert!(
            result["reasons"]
                .as_array()
                .unwrap()
                .iter()
                .any(|reason| reason == "quota-unknown-denied"),
            "{decision}"
        );
    }
}

fn tagged_devin_daily_capture(
    lab: &Lab,
    name: &str,
    amount: u32,
    state: &str,
    unit: &str,
) -> PathBuf {
    let mut tagged = observation("devin");
    tagged["windows"][0]["unit"] = serde_json::json!(unit);
    tagged["windows"][0]["limits"][0]["state"] = serde_json::json!(state);
    tagged["windows"][0]["limits"][0]["amount"] = serde_json::json!(amount);
    let metadata = serde_json::json!({
        "daily": {
            "category": "restriction",
            "applicability": {"kind": "account", "execution": "unknown"},
            "pool": {"status": "unknown"},
            "source_identifiers": ["userStatus.planStatus.dailyQuotaRemainingPercent"]
        }
    });
    lab.write_json(name, envelope(Some(&tagged), "complete", metadata))
}

#[test]
fn cli_tagged_devin_account_unknown_execution_uses_provider_default_daily() {
    for (amount, state) in [(75, "defined"), (0, "zero")] {
        let mut lab = Lab::new();
        lab.template("devin", "devin", &[], serde_json::Value::Null);
        let capture = tagged_devin_daily_capture(
            &lab,
            &format!("r14-tagged-devin-daily-{amount}.json"),
            amount,
            state,
            "percent",
        );
        let files = [
            "--remainder-file".into(),
            capture.to_string_lossy().into_owned(),
        ];
        for unknown_quota in ["allow", "deny"] {
            let policy = lab.policy(&["devin"], "next", unknown_quota);
            let (code, decision, stderr) = lab.select(&policy, &files);
            let result = candidate(&decision, "devin");
            let allowance = &result["allowance"];
            if amount == 75 {
                assert_eq!(code, 0, "{unknown_quota} {stderr}: {decision}");
                assert_eq!(decision["template"], "devin", "{decision}");
                assert_eq!(allowance["value"], "defined", "{decision}");
            } else {
                assert_eq!(code, 3, "{unknown_quota} {stderr}: {decision}");
                assert_eq!(allowance["value"], "zero", "{decision}");
                assert!(
                    result["reasons"]
                        .as_array()
                        .unwrap()
                        .iter()
                        .any(|reason| reason == "allowance-zero"),
                    "{decision}"
                );
            }
            assert_eq!(allowance["remaining"], amount as f64, "{decision}");
            assert!(
                allowance["windows"]
                    .as_array()
                    .unwrap()
                    .iter()
                    .any(|window| window == "daily"),
                "{decision}"
            );
            assert_eq!(
                allowance["pool_keys"].as_array().unwrap().len(),
                2,
                "{decision}"
            );
        }
    }
}

#[test]
fn cli_tagged_devin_daily_acu_unit_is_not_provider_default_allowance() {
    let mut lab = Lab::new();
    lab.template("devin", "devin", &[], serde_json::Value::Null);

    let capture = tagged_devin_daily_capture(
        &lab,
        "r15-tagged-devin-daily-acu-75.json",
        75,
        "defined",
        "acu",
    );
    let deny_policy = lab.policy(&["devin"], "next", "deny");
    let (code, decision, stderr) = lab.select(
        &deny_policy,
        &[
            "--remainder-file".into(),
            capture.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 3, "{stderr}: {decision}");
    assert_ne!(decision["template"], "devin", "{decision}");
    let result = candidate(&decision, "devin");
    assert_ne!(result["allowance"]["value"], "defined", "{decision}");
    assert!(
        result["reasons"]
            .as_array()
            .unwrap()
            .iter()
            .any(|reason| reason == "quota-unknown-denied" || reason == "allowance-unknown-denied"),
        "{decision}"
    );

    let capture =
        tagged_devin_daily_capture(&lab, "r15-tagged-devin-daily-acu-0.json", 0, "zero", "acu");
    let allow_policy = lab.policy(&["devin"], "next", "allow");
    let (code, decision, stderr) = lab.select(
        &allow_policy,
        &[
            "--remainder-file".into(),
            capture.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 0, "{stderr}: {decision}");
    let result = candidate(&decision, "devin");
    let value = result["allowance"]["value"].as_str().unwrap();
    assert!(matches!(value, "unknown" | "not-applicable"), "{decision}");
    assert!(
        !result["reasons"]
            .as_array()
            .unwrap()
            .iter()
            .any(|reason| reason == "allowance-zero"),
        "{decision}"
    );
}

fn forward_compat_capture(lab: &Lab, name: &str, extension: bool) -> PathBuf {
    let mut capture = observation("devin");
    capture["windows"]
        .as_array_mut()
        .unwrap()
        .push(serde_json::json!({
            "id": "build-limits",
            "scope": "product",
            "unit": "percent",
            "limits": [{"id": "build-limits_remaining", "field": "remaining", "state": "defined", "amount": 90}]
        }));
    let mut daily_applicability = serde_json::json!({"kind": "unknown", "execution": "unknown"});
    if extension {
        daily_applicability["future_producer_field"] = serde_json::json!("opaque");
    }
    let metadata = serde_json::json!({
        "build-limits": {
            "category": "restriction",
            "applicability": {"kind": "product", "execution": "true", "subject": "build"},
            "pool": {"status": "established", "id": "build-limit-pool"}
        },
        "daily": {
            "category": "restriction",
            "applicability": daily_applicability,
            "pool": {"status": "established"}
        }
    });
    lab.write_json(name, envelope(Some(&capture), "complete", metadata))
}

#[test]
fn cli_unknown_applicability_extension_is_opaque_for_cap_one_pool() {
    let mut lab = Lab::new();
    lab.template("devin", "devin", &[], serde_json::Value::Null);
    let before_metadata = serde_json::json!({
        "daily": {
            "category": "restriction",
            "applicability": {"kind": "unknown", "execution": "unknown"},
            "pool": {"status": "established"}
        }
    });
    let before = lab.write_json(
        "r14-forward-compat-before.json",
        envelope(Some(&observation("devin")), "complete", before_metadata),
    );
    let allow_policy = lab.policy(&["devin"], "next", "allow");
    let (code, held_decision, stderr) = lab.select(
        &allow_policy,
        &[
            "--remainder-file".into(),
            before.to_string_lossy().into_owned(),
        ],
    );
    assert_eq!(code, 0, "{stderr}: {held_decision}");
    let held_keys = allowance_pool_keys(&held_decision, "devin");
    assert_eq!(held_keys.len(), 2, "{held_decision}");

    for unknown_quota in ["allow", "deny"] {
        let policy = lab.policy(&["devin"], "next", unknown_quota);
        let mut control_keys = Vec::new();
        for extension in [false, true] {
            let label = format!("r14-forward-compat-{unknown_quota}-{extension}");
            let capture = forward_compat_capture(&lab, &format!("{label}.json"), extension);
            let coordination = lab.root.join(format!("{label}-coordination"));
            fs::create_dir_all(&coordination).unwrap();
            fs::set_permissions(&coordination, fs::Permissions::from_mode(0o700)).unwrap();
            let first_checkout = lab.root.join(format!("{label}-first-checkout"));
            let second_checkout = lab.root.join(format!("{label}-second-checkout"));
            git_checkout(&first_checkout);
            git_checkout(&second_checkout);
            let held = reserve_constrained(&coordination, "held", &held_keys, &first_checkout);
            assert_eq!(held.0, 0, "{}", held.2);

            let (code, decision, stderr) = lab.select(
                &policy,
                &[
                    "--remainder-file".into(),
                    capture.to_string_lossy().into_owned(),
                ],
            );
            assert_eq!(
                code, 0,
                "{unknown_quota} extension={extension} {stderr}: {decision}"
            );
            let allowance = &candidate(&decision, "devin")["allowance"];
            assert_eq!(allowance["value"], "defined", "{decision}");
            assert_eq!(allowance["remaining"], 75.0, "{decision}");
            assert!(
                allowance["windows"]
                    .as_array()
                    .unwrap()
                    .iter()
                    .any(|window| window == "daily"),
                "{decision}"
            );
            let keys = allowance_pool_keys(&decision, "devin");
            assert!(
                held_keys.iter().all(|key| keys.contains(key)),
                "held={held_keys:?} emitted={keys:?}"
            );
            if extension {
                assert_eq!(keys, control_keys, "{decision}");
            } else {
                control_keys = keys.clone();
            }
            let second = reserve_constrained(&coordination, "second", &keys, &second_checkout);
            assert_eq!(second.0, 2, "{} {}", second.1, second.2);
            assert!(second.2.contains("pool-limit-full"), "{}", second.2);
        }
    }
}

#[test]
fn cli_equal_time_complementary_partial_applicability_never_fabricates_positive_or_zero() {
    for (amount, state) in [(75, "defined"), (0, "zero")] {
        let mut lab = Lab::new();
        lab.template("devin", "devin", &[], serde_json::Value::Null);
        let timestamp = sum_route::remainder::current_time();
        let mut first_observation = observation("devin");
        first_observation["observed_at"] = serde_json::json!(timestamp);
        first_observation["windows"] = serde_json::json!([{
            "id": "disputed-product",
            "scope": "product",
            "unit": "percent",
            "limits": [{"id": "product_remaining", "field": "remaining", "state": state, "amount": amount}]
        }]);
        let first_metadata = serde_json::json!({
            "disputed-product": {
                "category": "restriction",
                "applicability": {"kind": "product", "subject": "build", "execution": "unknown"},
                "pool": {"status": "established"}
            }
        });
        let first = lab.write_json(
            &format!("r13-partial-first-{amount}.json"),
            envelope(Some(&first_observation), "complete", first_metadata),
        );

        let mut second_observation = first_observation.clone();
        second_observation["windows"]
            .as_array_mut()
            .unwrap()
            .push(serde_json::json!({
                "id": "additional-product",
                "scope": "product",
                "unit": "percent",
                "limits": [{"id": "additional_remaining", "field": "remaining", "state": "defined", "amount": 90}]
            }));
        let second_metadata = serde_json::json!({
            "disputed-product": {
                "category": "restriction",
                "applicability": {"kind": "product", "execution": "true"},
                "pool": {"status": "established"}
            },
            "additional-product": {
                "category": "restriction",
                "applicability": {"kind": "product", "subject": "build", "execution": "true"},
                "pool": {"status": "established"}
            }
        });
        let second = lab.write_json(
            &format!("r13-partial-second-{amount}.json"),
            envelope(Some(&second_observation), "complete", second_metadata),
        );

        for reverse in [false, true] {
            let (first_file, second_file) = if reverse {
                (&second, &first)
            } else {
                (&first, &second)
            };
            let deny_policy = lab.policy(&["devin"], "next", "deny");
            let (code, decision, stderr) = lab.select(
                &deny_policy,
                &[
                    "--remainder-file".into(),
                    first_file.to_string_lossy().into_owned(),
                    "--remainder-file".into(),
                    second_file.to_string_lossy().into_owned(),
                ],
            );
            assert_eq!(
                code, 0,
                "amount={amount} reverse={reverse} {stderr}: {decision}"
            );
            assert_eq!(decision["template"], "devin", "{decision}");
            let allowance = &candidate(&decision, "devin")["allowance"];
            assert_eq!(allowance["value"], "defined", "{decision}");
            assert_eq!(allowance["remaining"], 90.0, "{decision}");
            let windows = allowance["windows"].as_array().unwrap();
            assert_eq!(windows.len(), 1, "{decision}");
        }
    }
}

#[test]
fn utc_formatting_roundtrips_every_month_leap_dates_and_canonical_fractions() {
    for month in 1..=12 {
        for day in [1, 28] {
            let value = format!("2027-{month:02}-{day:02}T23:59:58Z");
            let seconds = sum_route::remainder::parse_time(&value).unwrap();
            assert_eq!(sum_route::remainder::format_time(seconds), value);
        }
    }
    for value in [
        "2027-01-01T00:00:00Z",
        "2027-02-28T23:59:59Z",
        "2028-02-29T23:59:59Z",
        "2028-03-01T00:00:00Z",
        "2027-12-31T23:59:59Z",
    ] {
        let seconds = sum_route::remainder::parse_time(value).unwrap();
        assert_eq!(sum_route::remainder::format_time(seconds), value);
    }
    let rollover = sum_route::remainder::parse_time("2027-03-01T00:15:00+01:00").unwrap();
    assert_eq!(
        sum_route::remainder::format_time(rollover),
        "2027-02-28T23:15:00Z"
    );
    assert!(sum_route::remainder::parse_time("2027-02-29T00:00:00Z").is_none());
    for value in [
        "0000-01-01T00:00:00Z",
        "9999-12-31T23:59:59Z",
        "9999-12-31T23:59:59.999999999Z",
    ] {
        let precise = sum_route::remainder::parse_time_precise(value).unwrap();
        assert_eq!(sum_route::remainder::format_precise_instant(precise), value);
    }
    for value in ["9999-12-31T23:59:59-01:00", "0000-01-01T00:00:00+01:00"] {
        assert!(
            sum_route::remainder::parse_time(value).is_none(),
            "out-of-range normalized timestamp accepted: {value}"
        );
    }

    for (left, right, canonical) in [
        (
            "2027-01-15T03:00:00.1Z",
            "2027-01-15T04:00:00.100+01:00",
            "2027-01-15T03:00:00.1Z",
        ),
        (
            "2027-02-15T03:00:00.000000001Z",
            "2027-02-15T04:00:00.000000001+01:00",
            "2027-02-15T03:00:00.000000001Z",
        ),
        (
            "2027-03-15T03:00:00.000Z",
            "2027-03-15T04:00:00+01:00",
            "2027-03-15T03:00:00Z",
        ),
    ] {
        let left = sum_route::remainder::parse_time_precise(left).unwrap();
        let right = sum_route::remainder::parse_time_precise(right).unwrap();
        assert_eq!(left, right);
        assert_eq!(
            sum_route::remainder::format_precise_instant(left),
            canonical
        );
    }

    let before_leap =
        sum_route::remainder::parse_time_precise("2016-12-31T23:59:59.999999999Z").unwrap();
    let leap = sum_route::remainder::parse_time_precise("2016-12-31T23:59:60Z").unwrap();
    let midnight = sum_route::remainder::parse_time_precise("2017-01-01T00:00:00Z").unwrap();
    assert!(before_leap < leap);
    assert!(leap < midnight);
    assert_eq!(
        leap,
        sum_route::remainder::parse_time_precise("2017-01-01T00:59:60+01:00").unwrap()
    );
    assert_eq!(
        sum_route::remainder::format_precise_instant(leap),
        "2016-12-31T23:59:60Z"
    );
}

#[test]
fn cli_explicit_template_hint_outranks_generic_allowance_preference_in_one_evidence_tier() {
    let mut lab = Lab::new();
    lab.template("devin-included", "devin", &[], serde_json::Value::Null);
    lab.template("grok-paid", "grok", &[], serde_json::Value::Null);
    lab.candidates.get_mut("grok-paid").unwrap()["spend"] = serde_json::json!({
        "prefer_included": false,
        "paid": {"authorization": "standing", "enforcement": "none"},
        "saved_reset": {"capability": "unsupported", "authorization": "denied"}
    });
    let policy_path = lab.policy(&["devin-included", "grok-paid"], "next", "allow");
    let mut policy: serde_json::Value =
        serde_json::from_str(&fs::read_to_string(&policy_path).unwrap()).unwrap();
    policy["roles"]["build"]["quota"] = "prefer-headroom".into();
    fs::write(&policy_path, serde_json::to_string(&policy).unwrap()).unwrap();
    let devin_file = lab.write_json("devin-included.json", observation("devin"));
    let grok_file = lab.write_json("grok-paid.json", observation("grok"));
    let base = vec![
        "--remainder-file".into(),
        devin_file.to_string_lossy().into_owned(),
        "--remainder-file".into(),
        grok_file.to_string_lossy().into_owned(),
        "--allowance-preference".into(),
        "balance-included-capacity".into(),
    ];
    let (code, decision, stderr) = lab.select(&policy_path, &base);
    assert_eq!(code, 0, "{stderr}: {decision}");
    assert_eq!(decision["template"], "devin-included", "{decision}");
    assert_eq!(
        candidate(&decision, "devin-included")["spend"]["route"],
        "included-allowance"
    );
    assert_eq!(candidate(&decision, "grok-paid")["spend"]["route"], "paid");

    let mut preferred = base.clone();
    preferred.extend(["--prefer-template".into(), "grok-paid".into()]);
    let (code, decision, stderr) = lab.select(&policy_path, &preferred);
    assert_eq!(code, 0, "{stderr}: {decision}");
    assert_eq!(decision["template"], "grok-paid", "{decision}");
    assert!(
        decision["reasons"]
            .as_array()
            .unwrap()
            .iter()
            .any(|reason| reason == "caller-preference"),
        "{decision}"
    );
}
