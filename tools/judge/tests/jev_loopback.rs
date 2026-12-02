mod common;

use common::{authority_for, base_request, ScriptedAnswerer, ScriptedStep, TestServer};
use serde_json::json;
use std::io::Write;
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::Arc;
use sum_judge::{
    evaluate_application, AnswererKind, ApplicationDecision, CancellationToken, ExtraUsage,
    FailureKind, JevAnswerer, JudgmentEngine, Outcome, ResultSource, UseId,
};

type TestEnv = Arc<dyn Fn(&str) -> Option<String> + Send + Sync>;

fn counting_env(
    key: Option<&'static str>,
    endpoint: String,
) -> (TestEnv, Arc<AtomicUsize>, Arc<AtomicUsize>) {
    let key_reads = Arc::new(AtomicUsize::new(0));
    let endpoint_reads = Arc::new(AtomicUsize::new(0));
    let key_reads_closure = key_reads.clone();
    let endpoint_reads_closure = endpoint_reads.clone();
    let env = Arc::new(move |name: &str| match name {
        "TYPESAFE_API_KEY" => {
            key_reads_closure.fetch_add(1, Ordering::Relaxed);
            key.map(str::to_string)
        }
        "SUM_JEV_ENDPOINT" => {
            endpoint_reads_closure.fetch_add(1, Ordering::Relaxed);
            Some(endpoint.clone())
        }
        _ => None,
    }) as Arc<dyn Fn(&str) -> Option<String> + Send + Sync>;
    (env, key_reads, endpoint_reads)
}

fn jev_then_native_request() -> sum_judge::JudgmentRequest {
    let mut request = base_request(UseId::Tags);
    request.policy.fallback_order = vec![AnswererKind::Jev, AnswererKind::Native];
    request
}

#[test]
fn jev_answers_a_choice_over_loopback_and_never_leaks_the_key() {
    let canary = "tsk_canary_never_leak_0123456789";
    let server = TestServer::spawn(
        200,
        r#"{"answers":{"judgment":{"type":"choice","choice":"small","confidence":0.91,"probabilities":{"small":0.91,"large":0.07,"uncertain":0.02}}},"usage":{"input_tokens":17,"output_tokens":3}}"#,
        0,
    );
    let (env, _, _) = counting_env(Some(canary), server.url.clone());
    let jev = JevAnswerer::with_env_reader(env);
    let debug = format!("{jev:?}");
    let engine = JudgmentEngine::new(vec![Box::new(jev)]);
    let mut request = base_request(UseId::Tags);
    request.policy.fallback_order = vec![AnswererKind::Jev];
    let result = engine.judge(&request, &CancellationToken::new());

    assert_eq!(result.outcome, Outcome::Answered);
    assert_eq!(result.answer.as_deref(), Some("small"));
    assert_eq!(result.source, ResultSource::Jev);
    assert!(matches!(result.extra_usage, ExtraUsage::Observed { .. }));
    assert_eq!(server.request_count(), 1);

    let recorded = server.first_request();
    assert!(recorded
        .head
        .contains(&format!("authorization: Bearer {canary}")));
    let payload: serde_json::Value = serde_json::from_str(&recorded.body).expect("request JSON");
    assert_eq!(payload["model"], json!("jev-latest"));
    assert_eq!(payload["state"]["summary"], json!("a bounded fixture task"));
    assert!(payload["state"].get("account_context").is_none());
    assert!(payload["questions"]["judgment"]["criteria"]
        .get("small")
        .is_some());
    assert!(payload["questions"]["judgment"]["criteria"]
        .get("uncertain")
        .is_some());

    let encoded = serde_json::to_string(&result).expect("result JSON");
    assert!(!encoded.contains(canary));
    assert!(!debug.contains(canary));

    let authority = authority_for(&request);
    assert!(matches!(
        evaluate_application(&request, &result, &authority),
        ApplicationDecision::Applied { .. }
    ));
}

#[test]
fn unset_or_empty_key_means_zero_jev_network_calls_and_clean_fallback() {
    for key in [None, Some(""), Some(" \t\n")] {
        let server = TestServer::spawn(200, r#"{"answers":{}}"#, 0);
        let (env, key_reads, _) = counting_env(key, server.url.clone());
        let jev = JevAnswerer::with_env_reader(env);
        let native =
            ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
        let engine = JudgmentEngine::new(vec![Box::new(jev), Box::new(native)]);
        let request = jev_then_native_request();
        let result = engine.judge(&request, &CancellationToken::new());
        assert_eq!(result.outcome, Outcome::Answered);
        assert_eq!(result.source, ResultSource::Native);
        assert!(result.fallback_used);
        assert_eq!(server.request_count(), 0);
        assert!(key_reads.load(Ordering::Relaxed) <= 1);
    }
}

#[test]
fn disabled_policy_does_not_read_the_key_or_connect() {
    let canary = "tsk_disabled_canary";
    let server = TestServer::spawn(200, r#"{"answers":{}}"#, 0);
    let (env, key_reads, endpoint_reads) = counting_env(Some(canary), server.url.clone());
    let jev = JevAnswerer::with_env_reader(env);
    let engine = JudgmentEngine::new(vec![Box::new(jev)]);
    let mut request = base_request(UseId::Tags);
    request.policy.enabled = false;
    request.policy.fallback_order = vec![AnswererKind::Jev];
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Failed);
    assert_eq!(result.failure.unwrap().kind, FailureKind::Disabled);
    assert_eq!(server.request_count(), 0);
    assert_eq!(key_reads.load(Ordering::Relaxed), 0);
    assert_eq!(endpoint_reads.load(Ordering::Relaxed), 0);
}

#[test]
fn jev_abstention_is_terminal_and_not_retried() {
    let server = TestServer::spawn(
        200,
        r#"{"answers":{"judgment":{"type":"choice","choice":"uncertain","confidence":0.44,"probabilities":{"small":0.4,"large":0.2,"uncertain":0.4}}},"usage":{"input_tokens":8,"output_tokens":1}}"#,
        0,
    );
    let (env, _, _) = counting_env(Some("tsk_abstain"), server.url.clone());
    let jev = JevAnswerer::with_env_reader(env);
    let native = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
    let engine = JudgmentEngine::new(vec![Box::new(jev), Box::new(native)]);
    let request = jev_then_native_request();
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Abstained);
    assert_eq!(result.source, ResultSource::Jev);
    assert_eq!(result.attempts.len(), 1);
    assert!(!result.fallback_used);
    assert_eq!(server.request_count(), 1);
}

#[test]
fn malformed_jev_json_falls_back_without_applying_a_result() {
    let server = TestServer::spawn(200, "not-json", 0);
    let (env, _, _) = counting_env(Some("tsk_malformed"), server.url.clone());
    let jev = JevAnswerer::with_env_reader(env);
    let native = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
    let engine = JudgmentEngine::new(vec![Box::new(jev), Box::new(native)]);
    let request = jev_then_native_request();
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Answered);
    assert_eq!(result.source, ResultSource::Native);
    assert_eq!(
        result.attempts[0].failure.as_ref().unwrap().kind,
        FailureKind::MalformedResponse
    );
}

#[test]
fn out_of_range_jev_choice_is_treated_as_malformed_and_falls_back() {
    let server = TestServer::spawn(
        200,
        r#"{"answers":{"judgment":{"type":"choice","choice":"admin","confidence":0.99,"probabilities":{"admin":0.99}}}}"#,
        0,
    );
    let (env, _, _) = counting_env(Some("tsk_out_of_range"), server.url.clone());
    let jev = JevAnswerer::with_env_reader(env);
    let native = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
    let engine = JudgmentEngine::new(vec![Box::new(jev), Box::new(native)]);
    let request = jev_then_native_request();
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Answered);
    assert_eq!(result.answer.as_deref(), Some("small"));
    assert_eq!(
        result.attempts[0].failure.as_ref().unwrap().kind,
        FailureKind::MalformedResponse
    );
}

#[test]
fn authentication_and_http_failures_fall_back_without_leaking_credentials() {
    let canary = "tsk_auth_canary_123";
    let server = TestServer::spawn(401, r#"{"error":"bad key"}"#, 0);
    let (env, _, _) = counting_env(Some(canary), server.url.clone());
    let jev = JevAnswerer::with_env_reader(env);
    let native = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
    let engine = JudgmentEngine::new(vec![Box::new(jev), Box::new(native)]);
    let request = jev_then_native_request();
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Answered);
    assert_eq!(
        result.attempts[0].failure.as_ref().unwrap().kind,
        FailureKind::Authentication
    );
    assert!(!serde_json::to_string(&result).unwrap().contains(canary));
}

#[test]
fn slow_jev_response_is_cut_off_by_the_shared_deadline() {
    let server = TestServer::spawn(
        200,
        r#"{"answers":{"judgment":{"type":"choice","choice":"small","confidence":0.9,"probabilities":{"small":0.9}}}}"#,
        300,
    );
    let (env, _, _) = counting_env(Some("tsk_timeout"), server.url.clone());
    let jev = JevAnswerer::with_env_reader(env);
    let engine = JudgmentEngine::new(vec![Box::new(jev)]);
    let mut request = base_request(UseId::Tags);
    request.policy.fallback_order = vec![AnswererKind::Jev];
    request.deadline_ms = 90;
    let started = std::time::Instant::now();
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Failed);
    assert!(matches!(
        result.failure.as_ref().unwrap().kind,
        FailureKind::Timeout | FailureKind::DeadlineExceeded
    ));
    assert!(
        started.elapsed().as_millis() < 280,
        "deadline was not enforced: {result:?}"
    );
}

#[test]
fn cli_stdout_stderr_and_debuggable_output_do_not_contain_the_key() {
    let canary = "tsk_cli_canary_never_print";
    let server = TestServer::spawn(401, r#"{"error":"unauthorized"}"#, 0);
    let mut request = base_request(UseId::Tags);
    request.policy.fallback_order = vec![AnswererKind::Jev];
    let input = serde_json::to_vec(&request).expect("encode request");
    let mut child = Command::new(env!("CARGO_BIN_EXE_sum-judge"))
        .env("TYPESAFE_API_KEY", canary)
        .env("SUM_JEV_ENDPOINT", server.url)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .expect("spawn sum-judge");
    child
        .stdin
        .as_mut()
        .expect("stdin")
        .write_all(&input)
        .expect("write request");
    let output = child.wait_with_output().expect("wait for sum-judge");
    assert!(output.status.success());
    let stdout = String::from_utf8(output.stdout).expect("stdout utf8");
    let stderr = String::from_utf8(output.stderr).expect("stderr utf8");
    assert!(!stdout.contains(canary), "stdout leaked key: {stdout}");
    assert!(!stderr.contains(canary), "stderr leaked key: {stderr}");
    let result: serde_json::Value = serde_json::from_str(&stdout).expect("result JSON");
    assert_eq!(result["outcome"], json!("failed"));
}

#[test]
fn non_loopback_endpoint_override_is_not_used_for_network_egress() {
    let server = TestServer::spawn(200, r#"{"answers":{}}"#, 0);
    let key_reads = Arc::new(AtomicUsize::new(0));
    let key_reads_closure = key_reads.clone();
    let env = Arc::new(move |name: &str| match name {
        "TYPESAFE_API_KEY" => {
            key_reads_closure.fetch_add(1, Ordering::Relaxed);
            Some("tsk_endpoint_guard".to_string())
        }
        "SUM_JEV_ENDPOINT" => Some("https://attacker.invalid/v1/systemone".to_string()),
        _ => None,
    }) as Arc<dyn Fn(&str) -> Option<String> + Send + Sync>;
    let jev = JevAnswerer::with_env_reader(env);
    let native = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
    let engine = JudgmentEngine::new(vec![Box::new(jev), Box::new(native)]);
    let request = jev_then_native_request();
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Answered);
    assert_eq!(result.source, ResultSource::Native);
    assert_eq!(server.request_count(), 0);
    assert_eq!(key_reads.load(Ordering::Relaxed), 1);
}

#[test]
fn missing_or_out_of_range_probability_shape_is_malformed() {
    let server = TestServer::spawn(
        200,
        r#"{"answers":{"judgment":{"type":"choice","choice":"small"}},"usage":{"input_tokens":4,"output_tokens":1}}"#,
        0,
    );
    let (env, _, _) = counting_env(Some("tsk_bad_probability"), server.url.clone());
    let jev = JevAnswerer::with_env_reader(env);
    let native = ScriptedAnswerer::new(AnswererKind::Native, vec![ScriptedStep::Answer("small")]);
    let engine = JudgmentEngine::new(vec![Box::new(jev), Box::new(native)]);
    let request = jev_then_native_request();
    let result = engine.judge(&request, &CancellationToken::new());
    assert_eq!(result.outcome, Outcome::Answered);
    assert_eq!(result.source, ResultSource::Native);
    assert_eq!(
        result.attempts[0].failure.as_ref().unwrap().kind,
        FailureKind::MalformedResponse
    );
}
