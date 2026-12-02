use sum_route::remainder::{AllowanceValue, EvidenceSet};

fn fixture(name: &str) -> EvidenceSet {
    let path = format!("{}/tests/fixtures/{name}", env!("CARGO_MANIFEST_DIR"));
    EvidenceSet::parse(&std::fs::read(path).unwrap(), name)
}

#[test]
fn tagged_v2_complete_and_legacy_metadata_parse_exactly() {
    for (name, binding) in [
        ("json-v2-complete.json", "verified"),
        ("json-v2-legacy-metadata.json", "historical"),
    ] {
        let set = fixture(name);
        assert_eq!(set.envelope_outcome.as_deref(), Some("complete"));
        assert_eq!(set.diagnostics, Vec::<String>::new());
        assert_eq!(set.observations.len(), 1);
        let observation = &set.observations[0];
        assert_eq!(observation.schema_version, "v1");
        assert_eq!(observation.account.binding, binding);
        let metadata = observation.observation_metadata.as_ref().unwrap();
        assert_eq!(metadata.provider, observation.provider);
        assert_eq!(metadata.profile, observation.profile);
        assert_eq!(metadata.observed_at, observation.observed_at);
        assert_eq!(metadata.source_binding.status, "unknown");
        assert!(metadata.windows.contains_key("weekly"));
        let controls = metadata.availability_controls.as_ref().unwrap();
        assert_eq!(controls.credits_has_credits, "unknown");
    }
}

#[test]
fn tagged_v2_source_context_preserves_established_binding_and_window_metadata() {
    let set = fixture("json-v2-source-context.json");
    assert_eq!(set.observations.len(), 1);
    let observation = &set.observations[0];
    let metadata = observation.observation_metadata.as_ref().unwrap();
    assert_eq!(metadata.source_binding.status, "established");
    let reference = metadata.source_binding.reference.as_deref().unwrap();
    assert!(reference.starts_with("sbv1_"));
    let window = &metadata.windows["model_raw_metered_feature_window_3600"];
    assert_eq!(window.category, "restriction");
    assert_eq!(window.applicability.execution, "unknown");
    assert_eq!(window.pool.status, "unknown");
    assert_eq!(window.provider_identifiers.len(), 2);
}

#[test]
fn tagged_v2_partial_accepts_null_windows_and_preserves_all_diagnostics() {
    let set = fixture("json-v2-partial-cache-warning.json");
    assert_eq!(set.envelope_outcome.as_deref(), Some("partial"));
    assert_eq!(set.observations.len(), 1);
    assert!(set.observations[0].windows.is_empty());
    assert_eq!(set.observations[0].outcome, "partial");
    assert_eq!(set.typed_diagnostics.len(), 2);
    assert!(
        set.typed_diagnostics
            .iter()
            .any(|d| d.category == "cache_warning")
    );
    assert!(
        set.typed_diagnostics
            .iter()
            .any(|d| d.category == "quota_collection_failure")
    );
}

#[test]
fn tagged_v2_unavailable_preserves_backoff_without_inventing_observations() {
    let set = fixture("json-v2-unavailable-backoff.json");
    assert_eq!(set.envelope_outcome.as_deref(), Some("unavailable"));
    assert!(set.observations.is_empty());
    assert_eq!(set.typed_diagnostics.len(), 1);
    assert_eq!(
        set.typed_diagnostics[0].retry_at.as_deref(),
        Some("2026-09-09T16:00:30Z")
    );
    assert_eq!(
        set.typed_diagnostics[0].failure_kind.as_deref(),
        Some("transient")
    );
}

#[test]
fn tagged_v2_forward_compatibility_preserves_additive_diagnostics() {
    let set = fixture("json-v2-forward-compat.json");
    assert!(set.observations.is_empty());
    assert_eq!(set.typed_diagnostics.len(), 1);
    assert_eq!(set.typed_diagnostics[0].category, "future_provider_hint");
    assert!(
        set.typed_diagnostics[0]
            .extra
            .contains_key("future_optional_field")
    );
}

#[test]
fn malformed_flat_v2_duplicate_keys_and_misaligned_metadata_are_unknown() {
    let flat = br#"{"schema_version":"v2","provider":"codex","profile":"default","account":{"binding":"verified","last_observed":"a"},"source":{"kind":"x","name":"y"},"observed_at":"2026-01-01T00:00:00Z","freshness":"fresh","outcome":"complete","windows":[]}"#;
    let set = EvidenceSet::parse(flat, "flat");
    assert!(set.observations.is_empty());
    assert!(
        set.diagnostics
            .iter()
            .any(|d| d.contains("unsupported-schema"))
    );
    let duplicate = br#"{"schema_version":"v1","schema_version":"v1","provider":"codex"}"#;
    assert!(EvidenceSet::parse(duplicate, "dup").observations.is_empty());
    let mut misaligned = fixture("json-v2-complete.json");
    let raw = std::fs::read(format!(
        "{}/tests/fixtures/json-v2-complete.json",
        env!("CARGO_MANIFEST_DIR")
    ))
    .unwrap();
    let mut value: serde_json::Value = serde_json::from_slice(&raw).unwrap();
    value["observation_metadata"][0]["observed_at"] = "2026-09-09T16:00:01Z".into();
    let set = EvidenceSet::parse(value.to_string().as_bytes(), "misaligned");
    assert!(set.observations.is_empty());
    misaligned.observations.clear();
}

#[test]
fn stale_replay_does_not_become_zero_or_unavailable_collection_truth() {
    let set = fixture("json-v2-complete.json");
    let assessment =
        sum_route::remainder::assess(&set, "codex", None, "build", &Default::default());
    assert_eq!(
        assessment.status,
        sum_route::remainder::AllowanceStatus::Stale
    );
    assert_eq!(assessment.value, AllowanceValue::Defined);
}
