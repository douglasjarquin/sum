use sum_route::remainder::{AllowancePolicy, AllowanceStatus, AllowanceValue, EvidenceSet};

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
    let assessment =
        sum_route::remainder::assess(&set, "codex", None, "build", &Default::default());
    assert_eq!(assessment.status, AllowanceStatus::Unavailable);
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

fn current_observation(provider: &str, windows: serde_json::Value) -> String {
    serde_json::json!({
        "schema_version":"v1","provider":provider,"profile":"default",
        "account":{"binding":"verified","last_observed":"acct"},
        "source":{"kind":"fixture","name":"context"},
        "observed_at":sum_route::remainder::current_time(),"freshness":"fresh","outcome":"complete",
        "windows":windows
    })
    .to_string()
}

#[test]
fn standalone_v1_cannot_attach_v2_metadata_and_producer_unavailable_is_preserved() {
    let nested = serde_json::json!({
        "schema_version":"v1","provider":"codex","profile":"default",
        "account":{"binding":"verified","last_observed":"acct"},
        "source":{"kind":"fixture","name":"context"},
        "observed_at":sum_route::remainder::current_time(),"freshness":"fresh","outcome":"complete",
        "windows":[],
        "observation_metadata":{"provider":"codex","profile":"default","observed_at":sum_route::remainder::current_time()}
    }).to_string();
    let set = EvidenceSet::parse(nested.as_bytes(), "nested");
    assert!(set.observations.is_empty());
    assert!(
        set.diagnostics
            .iter()
            .any(|d| d.contains("evidence-malformed"))
    );
}

#[test]
fn grok_shared_credits_percentage_is_included_while_prepaid_balance_is_paid() {
    let windows = serde_json::json!([
        {"id":"credits","scope":"account","unit":"percent","limits":[{"id":"credits_remaining","field":"remaining","state":"defined","amount":100,"reset_at":"2999-01-01T00:00:00Z"}]},
        {"id":"prepaid","scope":"account","unit":"credits","limits":[{"id":"prepaid_remaining","field":"remaining","state":"defined","amount":12}]}
    ]);
    let set = EvidenceSet::parse(current_observation("grok", windows).as_bytes(), "grok");
    let assessment = sum_route::remainder::assess(&set, "grok", None, "build", &Default::default());
    assert_eq!(assessment.windows, ["credits"]);
    assert_eq!(assessment.value, AllowanceValue::Defined);
    assert_eq!(assessment.remaining, Some(100.0));
}

#[test]
fn unknown_jointly_limiting_window_preserves_uncertainty() {
    let windows = serde_json::json!([
        {"id":"daily","scope":"account","unit":"percent","limits":[{"id":"daily_remaining","field":"remaining","state":"unknown"},{"id":"daily_reset","field":"reset","state":"unknown","reset_at":"2999-01-01T00:00:00Z"}]},
        {"id":"weekly","scope":"account","unit":"percent","limits":[{"id":"weekly_remaining","field":"remaining","state":"defined","amount":80,"reset_at":"2999-01-02T00:00:00Z"}]}
    ]);
    let set = EvidenceSet::parse(current_observation("devin", windows).as_bytes(), "joint");
    let assessment =
        sum_route::remainder::assess(&set, "devin", None, "build", &Default::default());
    assert_eq!(assessment.status, AllowanceStatus::Fresh);
    assert_eq!(assessment.value, AllowanceValue::Unknown);
}

#[test]
fn stale_source_at_and_any_passed_applicable_reset_make_collection_stale() {
    let windows = serde_json::json!([
        {"id":"daily","scope":"account","unit":"percent","limits":[{"id":"daily_remaining","field":"remaining","state":"defined","amount":50,"reset_at":"2999-01-01T00:00:00Z"}]},
        {"id":"weekly","scope":"account","unit":"percent","limits":[{"id":"weekly_remaining","field":"remaining","state":"defined","amount":80},{"id":"weekly_reset","field":"reset","state":"unknown","reset_at":"2000-01-01T00:00:00Z"}]}
    ]);
    let mut value: serde_json::Value =
        serde_json::from_str(&current_observation("devin", windows)).unwrap();
    let set = EvidenceSet::parse(value.to_string().as_bytes(), "reset");
    let assessment =
        sum_route::remainder::assess(&set, "devin", None, "build", &Default::default());
    assert_eq!(assessment.status, AllowanceStatus::Stale);

    value["windows"][1]["limits"][0]["reset_at"] = "2999-01-02T00:00:00Z".into();
    value["source_at"] = "2000-01-01T00:00:00Z".into();
    let set = EvidenceSet::parse(value.to_string().as_bytes(), "source");
    let assessment =
        sum_route::remainder::assess(&set, "devin", None, "build", &Default::default());
    assert_eq!(assessment.status, AllowanceStatus::Stale);
}

#[test]
fn leap_second_reset_remains_fresh_until_the_projected_midnight_instant() {
    let observation = serde_json::json!({
        "schema_version":"v1","provider":"devin","profile":"default",
        "account":{"binding":"verified","last_observed":"acct"},
        "source":{"kind":"fixture","name":"context"},
        "observed_at":"2016-12-31T23:59:58Z","freshness":"fresh","outcome":"complete",
        "windows":[{"id":"daily","scope":"account","unit":"percent","limits":[{"id":"r","field":"remaining","state":"defined","amount":50,"reset_at":"2016-12-31T23:59:60Z"}]}]
    })
    .to_string();
    let set = EvidenceSet::parse(
        format!(r#"{{"observations":[{observation}]}}"#).as_bytes(),
        "leap-reset",
    );
    for now in ["2016-12-31T23:59:58Z", "2016-12-31T23:59:59Z"] {
        let assessment = sum_route::remainder::assess_at(
            &set,
            "devin",
            None,
            "build",
            &Default::default(),
            (&[], None, None),
            sum_route::remainder::parse_time(now).unwrap(),
        );
        assert_eq!(assessment.status, AllowanceStatus::Fresh, "{now}");
        assert_eq!(assessment.value, AllowanceValue::Defined, "{now}");
    }
    let assessment = sum_route::remainder::assess_at(
        &set,
        "devin",
        None,
        "build",
        &Default::default(),
        (&[], None, None),
        sum_route::remainder::parse_time("2017-01-01T00:00:00Z").unwrap(),
    );
    assert_eq!(assessment.status, AllowanceStatus::Stale);
}

#[test]
fn operator_product_labels_do_not_change_verified_account_pool_key() {
    let windows = serde_json::json!([
        {"id":"weekly","scope":"account","unit":"percent","limits":[{"id":"weekly_remaining","field":"remaining","state":"defined","amount":80,"reset_at":"2999-01-02T00:00:00Z"}]}
    ]);
    let set = EvidenceSet::parse(current_observation("devin", windows).as_bytes(), "pool");
    let first_policy = AllowancePolicy {
        product: Some("first-operator-label".into()),
        ..AllowancePolicy::default()
    };
    let second_policy = AllowancePolicy {
        product: Some("second-operator-label".into()),
        ..AllowancePolicy::default()
    };
    let first = sum_route::remainder::assess(
        &set,
        "devin",
        Some(&first_policy),
        "build",
        &Default::default(),
    );
    let second = sum_route::remainder::assess(
        &set,
        "devin",
        Some(&second_policy),
        "build",
        &Default::default(),
    );
    assert!(first.pool_key.is_some());
    assert_eq!(first.pool_key, second.pool_key);
}

#[test]
fn reset_ranking_is_chronological_across_offsets_and_fractional_seconds() {
    fn ranked(reset: &str) -> sum_route::remainder::AllowanceAssessment {
        let windows = serde_json::json!([
            {"id":"weekly","scope":"account","unit":"percent","limits":[{"id":"weekly_remaining","field":"remaining","state":"defined","amount":80,"reset_at":reset}]}
        ]);
        let set = EvidenceSet::parse(current_observation("devin", windows).as_bytes(), "rank");
        sum_route::remainder::assess(&set, "devin", None, "build", &Default::default())
    }
    let offset = ranked("2999-03-08T12:00:00+02:00");
    let fractional = ranked("2999-03-08T10:00:00.500Z");
    assert!(sum_route::remainder::rank_key(&offset) < sum_route::remainder::rank_key(&fractional));
}

#[test]
fn malformed_timestamp_bytes_are_rejected_without_panicking() {
    for timestamp in ["\u{1}", "2026-01-01T00:00:0\nZ", "----"] {
        let mut value: serde_json::Value =
            serde_json::from_str(&current_observation("devin", serde_json::json!([]))).unwrap();
        value["observed_at"] = timestamp.into();
        let set = EvidenceSet::parse(value.to_string().as_bytes(), "time");
        assert!(set.observations.is_empty());
        assert!(
            set.diagnostics
                .iter()
                .any(|d| d.contains("evidence-malformed"))
        );
    }
}

#[test]
fn exit_130_envelope_preserves_cancellation_and_unrelated_exit2_never_falls_back() {
    use std::os::unix::fs::PermissionsExt;
    let root = std::path::Path::new(env!("CARGO_TARGET_TMPDIR"))
        .join(format!("remainder-invoke-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&root);
    std::fs::create_dir_all(&root).unwrap();
    let cancel = root.join("cancel-remainder");
    let envelope = serde_json::json!({
        "schema_version":"v2","outcome":"unavailable","observations":[],"observation_metadata":[],
        "diagnostics":[{"category":"cancellation","origin":"producer","provider":"codex","profile":"default","failure_kind":"transient","retry_at":"2999-01-01T00:00:00Z","provider_retry_at":"2999-01-01T00:00:30Z","message":"cancelled"}]
    }).to_string();
    std::fs::write(
        &cancel,
        format!("#!/bin/sh\nprintf '%s' '{}' \nexit 130\n", envelope),
    )
    .unwrap();
    std::fs::set_permissions(&cancel, std::fs::Permissions::from_mode(0o755)).unwrap();
    let set = sum_route::remainder::invoke_with_context("codex", &cancel, "default", &[]);
    assert_eq!(set.envelope_outcome.as_deref(), Some("unavailable"));
    assert_eq!(set.typed_diagnostics[0].category, "cancellation");
    assert_eq!(
        set.typed_diagnostics[0].retry_at.as_deref(),
        Some("2999-01-01T00:00:00Z")
    );

    let usage = root.join("usage-remainder");
    let count = root.join("count");
    std::fs::write(
        &usage,
        format!(
            "#!/bin/sh\necho \"$6\" >> '{}'\necho 'invalid command usage: invalid profile --format json-v2' >&2\nexit 2\n",
            count.display()
        ),
    )
    .unwrap();
    std::fs::set_permissions(&usage, std::fs::Permissions::from_mode(0o755)).unwrap();
    let set = sum_route::remainder::invoke_with_context("codex", &usage, "default", &[]);
    assert!(set.observations.is_empty());
    assert_eq!(
        set.typed_diagnostics[0].category,
        "quota_collection_failure"
    );
    assert_eq!(std::fs::read_to_string(&count).unwrap().lines().count(), 1);
    let _ = std::fs::remove_dir_all(&root);
}

fn v2_envelope(mut observation: serde_json::Value, metadata_windows: serde_json::Value) -> String {
    let metadata = serde_json::json!({
        "provider": observation["provider"], "profile": observation["profile"],
        "observed_at": observation["observed_at"], "windows": metadata_windows
    });
    observation
        .as_object_mut()
        .unwrap()
        .remove("observation_metadata");
    serde_json::json!({"schema_version":"v2","outcome":"complete","observations":[observation],"observation_metadata":[metadata],"diagnostics":[]}).to_string()
}

#[test]
fn linked_constraint_set_preserves_zero_and_applies_linked_reset() {
    let windows = serde_json::json!([
        {"id":"weekly","scope":"account","unit":"percent","limits":[{"id":"w","field":"remaining","state":"defined","amount":80,"reset_at":"2999-01-02T00:00:00Z"}]},
        {"id":"daily","scope":"account","unit":"percent","limits":[{"id":"d","field":"remaining","state":"zero","amount":0},{"id":"dr","field":"reset","state":"unknown","reset_at":"2999-01-01T00:00:00Z"}]},
        {"id":"hourly","scope":"account","unit":"percent","limits":[{"id":"h","field":"remaining","state":"unknown","reset_at":"2999-01-01T00:00:00Z"}]}
    ]);
    let observation: serde_json::Value =
        serde_json::from_str(&current_observation("devin", windows)).unwrap();
    let metadata = serde_json::json!({"weekly":{"category":"quota","applicability":{"kind":"account","execution":"true"},"pool":{"status":"established","jointly_limits":["daily"]}},"daily":{"category":"quota","applicability":{"kind":"account","execution":"true"},"pool":{"status":"established","jointly_limits":["hourly"]}},"hourly":{"category":"quota","applicability":{"kind":"account","execution":"true"},"pool":{"status":"established"}}});
    let set = EvidenceSet::parse(
        v2_envelope(observation, metadata.clone()).as_bytes(),
        "linked",
    );
    let policy = AllowancePolicy {
        windows: vec!["weekly".into()],
        ..Default::default()
    };
    let assessment =
        sum_route::remainder::assess(&set, "devin", Some(&policy), "build", &Default::default());
    assert_eq!(
        assessment.value,
        AllowanceValue::Zero,
        "{assessment:?} diagnostics {:?} obs {}",
        set.diagnostics,
        set.observations.len()
    );

    let windows = serde_json::json!([
        {"id":"weekly","scope":"account","unit":"percent","limits":[{"id":"w","field":"remaining","state":"defined","amount":80,"reset_at":"2999-01-02T00:00:00Z"}]},
        {"id":"daily","scope":"account","unit":"percent","limits":[{"id":"d","field":"remaining","state":"defined","amount":10},{"id":"dr","field":"reset","state":"unknown","reset_at":"2000-01-01T00:00:00Z"}]},
        {"id":"hourly","scope":"account","unit":"percent","limits":[{"id":"h","field":"remaining","state":"defined","amount":20,"reset_at":"2999-01-01T00:00:00Z"}]}
    ]);
    let observation: serde_json::Value =
        serde_json::from_str(&current_observation("devin", windows)).unwrap();
    let set = EvidenceSet::parse(
        v2_envelope(observation, metadata).as_bytes(),
        "linked-reset",
    );
    let assessment =
        sum_route::remainder::assess(&set, "devin", Some(&policy), "build", &Default::default());
    assert_eq!(assessment.status, AllowanceStatus::Stale);
}

#[test]
fn shared_account_pool_key_ignores_extra_product_window_mappings() {
    let account = serde_json::json!({"id":"credits","scope":"account","unit":"percent","limits":[{"id":"c","field":"remaining","state":"defined","amount":80,"reset_at":"2999-01-02T00:00:00Z"}]});
    let product = serde_json::json!({"id":"feature","scope":"product","unit":"percent","limits":[{"id":"f","field":"remaining","state":"defined","amount":50,"reset_at":"2999-01-02T00:00:00Z"}]});
    let set = EvidenceSet::parse(
        current_observation("grok", serde_json::json!([account, product])).as_bytes(),
        "pool",
    );
    let shared = sum_route::remainder::assess(
        &set,
        "grok",
        Some(&AllowancePolicy {
            windows: vec!["credits".into()],
            ..Default::default()
        }),
        "build",
        &Default::default(),
    );
    let extended = sum_route::remainder::assess(
        &set,
        "grok",
        Some(&AllowancePolicy {
            windows: vec!["credits".into(), "feature".into()],
            ..Default::default()
        }),
        "build",
        &Default::default(),
    );
    assert!(shared.pool_key.is_some());
    assert_eq!(shared.pool_key, extended.pool_key);
}

#[test]
fn unavailable_outcomes_stay_scoped_and_fractional_observed_at_orders_newest() {
    let unavailable = serde_json::json!({"schema_version":"v2","outcome":"unavailable","observations":[],"observation_metadata":[],"diagnostics":[{"category":"quota_collection_failure","origin":"producer","provider":"grok","profile":"default","message":"down"}]}).to_string();
    let set = EvidenceSet::parse(unavailable.as_bytes(), "unavailable");
    assert_eq!(
        sum_route::remainder::assess(&set, "grok", None, "build", &Default::default()).status,
        AllowanceStatus::Unavailable
    );
    assert_eq!(
        sum_route::remainder::assess(&set, "devin", None, "build", &Default::default()).status,
        AllowanceStatus::Unknown
    );

    let stem = "2026-03-10T12:00:00";
    let now = sum_route::remainder::parse_time(&format!("{stem}.200Z")).unwrap();
    let observation = |amount: u32, state: &str, observed_at: String| {
        serde_json::json!({
            "schema_version":"v1","provider":"devin","profile":"default",
            "account":{"binding":"verified","last_observed":"acct"},
            "source":{"kind":"fixture","name":"context"},
            "observed_at":observed_at,"freshness":"fresh","outcome":"complete",
            "windows":[{"id":"daily","scope":"account","unit":"percent","limits":[{"id":"r","field":"remaining","state":state,"amount":amount,"reset_at":"2999-01-02T00:00:00Z"}]}]
        })
        .to_string()
    };
    let older = observation(80, "defined", format!("{stem}.100Z"));
    let newer = observation(0, "zero", format!("{stem}.200Z"));
    let set = EvidenceSet::parse(
        format!(r#"{{"observations":[{older},{newer}]}}"#).as_bytes(),
        "fractional",
    );
    let assessment = sum_route::remainder::assess_at(
        &set,
        "devin",
        None,
        "build",
        &Default::default(),
        (&[], None, None),
        now,
    );
    assert_eq!(assessment.value, AllowanceValue::Zero);
}

#[test]
fn pace_reserve_requires_documented_uniform_percent_calculation() {
    for (calculation, expected) in [
        ("uniform_percent_reserve_v1", Some(-8.0)),
        ("different", None),
    ] {
        let windows = serde_json::json!([{"id":"daily","scope":"account","unit":"percent","limits":[{"id":"r","field":"remaining","state":"defined","amount":42,"reset_at":"2999-01-02T00:00:00Z"}],"pace":{"status":"ahead","calculation":calculation,"reserve_percent_points":-8}}]);
        let set = EvidenceSet::parse(current_observation("devin", windows).as_bytes(), "pace");
        let assessment =
            sum_route::remainder::assess(&set, "devin", None, "build", &Default::default());
        assert_eq!(assessment.pace_reserve_percent_points, expected);
    }
}

#[test]
fn exact_source_reference_still_requires_exact_launch_profile() {
    let mut set = fixture("json-v2-source-context.json");
    let reference = "sbv1_afa728b6ded5c77b58e629fab65b4b0462a7d0874707f94a9298e0c676eddb98";
    let policy = AllowancePolicy {
        context: Some(reference.into()),
        windows: vec!["model_raw_metered_feature_window_3600".into()],
        ..Default::default()
    };
    let untagged = sum_route::remainder::assess_for_launch(
        &set,
        "codex",
        Some(&policy),
        "build",
        &Default::default(),
        (&[], Some("default"), None),
    );
    assert_eq!(untagged.status, AllowanceStatus::Unknown);
    let context = sum_route::remainder::collection_context_id("codex", "default", &[]);
    for observation in &mut set.observations {
        observation.collection_context = Some(context.clone());
    }
    let matched = sum_route::remainder::assess_for_launch(
        &set,
        "codex",
        Some(&policy),
        "build",
        &Default::default(),
        (&[], Some("default"), Some(context.as_str())),
    );
    assert!(!matched.windows.is_empty());
    let mismatched = sum_route::remainder::assess_for_launch(
        &set,
        "codex",
        Some(&policy),
        "build",
        &Default::default(),
        (&[], Some("profile-b"), None),
    );
    assert_eq!(mismatched.status, AllowanceStatus::Unknown);
    assert!(mismatched.windows.is_empty());
}
