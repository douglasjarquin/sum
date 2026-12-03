use crate::{
    Answerer, AnswererAttempt, AnswererKind, CancellationToken, Deadline, ExtraUsage,
    FailureDetail, FailureKind, JudgmentRequest,
};
use serde::Deserialize;
use serde_json::{json, Map, Value};
use std::collections::BTreeMap;
use std::fmt;
use std::io::Read;
use std::sync::Arc;
use url::Url;

const DEFAULT_ENDPOINT: &str = "https://api.typesafe.ai/v1/systemone";
const DEFAULT_MODEL: &str = "jev-latest";
const MAX_RESPONSE_BYTES: u64 = 32 * 1024;

type EnvReader = Arc<dyn Fn(&str) -> Option<String> + Send + Sync>;

pub struct JevAnswerer {
    env: EnvReader,
}

impl fmt::Debug for JevAnswerer {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("JevAnswerer { endpoint: runtime, key: [redacted] }")
    }
}

impl JevAnswerer {
    pub fn production() -> Self {
        Self::with_env_reader(Arc::new(|name| std::env::var(name).ok()))
    }

    pub fn with_env_reader(env: EnvReader) -> Self {
        Self { env }
    }

    fn read_env(&self, name: &str) -> Option<String> {
        (self.env)(name).and_then(|value| {
            let value = value.trim().to_string();
            (!value.is_empty()).then_some(value)
        })
    }
}

impl Answerer for JevAnswerer {
    fn kind(&self) -> AnswererKind {
        AnswererKind::Jev
    }

    fn answer(
        &self,
        request: &JudgmentRequest,
        deadline: &Deadline,
        cancellation: &CancellationToken,
    ) -> AnswererAttempt {
        let started = std::time::Instant::now();
        if cancellation.is_cancelled() {
            return AnswererAttempt::failed(
                FailureDetail::new(FailureKind::Cancelled, "cancelled before Jev invocation"),
                0,
                ExtraUsage::Unknown,
            );
        }
        let Some(key) = self.read_env("TYPESAFE_API_KEY") else {
            return AnswererAttempt::failed(
                FailureDetail::new(
                    FailureKind::Unavailable,
                    "TYPESAFE_API_KEY is unset or empty",
                ),
                0,
                ExtraUsage::Unknown,
            );
        };
        let endpoint_text = self
            .read_env("SUM_JEV_ENDPOINT")
            .unwrap_or_else(|| DEFAULT_ENDPOINT.to_string());
        let Some(endpoint) = approved_endpoint(&endpoint_text) else {
            return AnswererAttempt::failed(
                FailureDetail::new(
                    FailureKind::Unavailable,
                    "SUM_JEV_ENDPOINT is not the approved API endpoint or a loopback fixture",
                ),
                0,
                ExtraUsage::Unknown,
            );
        };
        if key.bytes().any(|byte| !(0x21..=0x7e).contains(&byte)) {
            return AnswererAttempt::failed(
                FailureDetail::new(
                    FailureKind::InvalidRequest,
                    "TYPESAFE_API_KEY cannot be represented as an authorization header value",
                ),
                0,
                ExtraUsage::Unknown,
            );
        }
        let model = DEFAULT_MODEL.to_string();
        let Some(remaining) = deadline.remaining() else {
            return AnswererAttempt::failed(
                FailureDetail::new(
                    FailureKind::DeadlineExceeded,
                    "deadline expired before Jev invocation",
                ),
                deadline.elapsed_ms(),
                ExtraUsage::Unknown,
            );
        };

        let body = system_one_body(request, &model);
        let agent = ureq::AgentBuilder::new()
            .timeout_connect(remaining)
            .timeout_read(remaining)
            .redirects(0)
            .max_idle_connections(0)
            .build();
        let response = agent
            .post(endpoint.as_str())
            .timeout(remaining)
            .set("authorization", &format!("Bearer {key}"))
            .set("content-type", "application/json")
            .set("accept", "application/json")
            .set(
                "user-agent",
                concat!("sum-judge/", env!("CARGO_PKG_VERSION")),
            )
            .send_string(&body.to_string());

        let elapsed = started.elapsed().as_millis().min(u128::from(u64::MAX)) as u64;
        let response = match response {
            Ok(response) => response,
            Err(ureq::Error::Status(code, _)) => {
                let kind = if code == 401 || code == 403 {
                    FailureKind::Authentication
                } else {
                    FailureKind::Transport
                };
                return AnswererAttempt::failed(
                    FailureDetail::new(kind, format!("Jev HTTP status {code}")),
                    elapsed,
                    ExtraUsage::Unknown,
                )
                .with_provider_request();
            }
            Err(error) => {
                let kind = if deadline.expired()
                    || error.to_string().to_ascii_lowercase().contains("timed out")
                {
                    FailureKind::Timeout
                } else {
                    FailureKind::Transport
                };
                return AnswererAttempt::failed(
                    FailureDetail::new(kind, crate::redact(&error.to_string(), Some(&key))),
                    elapsed,
                    ExtraUsage::Unknown,
                )
                .with_provider_request();
            }
        };

        let mut body_text = String::new();
        let read_result = response
            .into_reader()
            .take(MAX_RESPONSE_BYTES + 1)
            .read_to_string(&mut body_text);
        if read_result.is_err() || body_text.len() as u64 > MAX_RESPONSE_BYTES {
            return AnswererAttempt::failed(
                FailureDetail::new(
                    FailureKind::MalformedResponse,
                    "Jev response body was unreadable or too large",
                ),
                started.elapsed().as_millis().min(u128::from(u64::MAX)) as u64,
                ExtraUsage::Unknown,
            )
            .with_provider_request();
        }
        let parsed: Result<JevResponse, _> = serde_json::from_str(&body_text);
        let Ok(parsed) = parsed else {
            return AnswererAttempt::failed(
                FailureDetail::new(
                    FailureKind::MalformedResponse,
                    "Jev response was not valid SystemOne JSON",
                ),
                started.elapsed().as_millis().min(u128::from(u64::MAX)) as u64,
                ExtraUsage::Unknown,
            )
            .with_provider_request();
        };
        let extra_usage = observed_usage(parsed.usage.as_ref());
        let Some(answer) = parsed.answers.get("judgment") else {
            return AnswererAttempt::failed(
                FailureDetail::new(
                    FailureKind::MalformedResponse,
                    "Jev response omitted the judgment answer",
                ),
                started.elapsed().as_millis().min(u128::from(u64::MAX)) as u64,
                extra_usage,
            )
            .with_provider_request();
        };
        if answer.kind != "choice" {
            return AnswererAttempt::failed(
                FailureDetail::new(
                    FailureKind::MalformedResponse,
                    "Jev judgment answer was not a choice",
                ),
                started.elapsed().as_millis().min(u128::from(u64::MAX)) as u64,
                extra_usage,
            )
            .with_provider_request();
        }
        let Some(choice) = answer.choice.as_deref() else {
            return AnswererAttempt::failed(
                FailureDetail::new(
                    FailureKind::MalformedResponse,
                    "Jev choice answer omitted its choice",
                ),
                started.elapsed().as_millis().min(u128::from(u64::MAX)) as u64,
                extra_usage,
            )
            .with_provider_request();
        };
        let confidence_valid = answer
            .confidence
            .is_some_and(|value| value.is_finite() && (0.0..=1.0).contains(&value));
        let probabilities_valid = answer.probabilities.as_ref().is_some_and(|probabilities| {
            !probabilities.is_empty()
                && probabilities
                    .values()
                    .all(|value| value.is_finite() && (0.0..=1.0).contains(value))
        });
        if !confidence_valid || !probabilities_valid {
            return AnswererAttempt::failed(
                FailureDetail::new(
                    FailureKind::MalformedResponse,
                    "Jev choice answer had missing or out-of-range confidence/probabilities",
                ),
                started.elapsed().as_millis().min(u128::from(u64::MAX)) as u64,
                extra_usage,
            )
            .with_provider_request();
        }
        let elapsed = started.elapsed().as_millis().min(u128::from(u64::MAX)) as u64;
        if choice == request.abstention_value {
            AnswererAttempt::abstained(elapsed, extra_usage).with_provider_request()
        } else if request
            .allowed_answers
            .iter()
            .any(|allowed| allowed == choice)
        {
            AnswererAttempt::answered(choice, elapsed, extra_usage).with_provider_request()
        } else {
            AnswererAttempt::failed(
                FailureDetail::new(
                    FailureKind::MalformedResponse,
                    "Jev returned a choice outside the supplied answer set",
                ),
                elapsed,
                extra_usage,
            )
            .with_provider_request()
        }
    }
}

fn approved_endpoint(endpoint: &str) -> Option<Url> {
    let parsed = Url::parse(endpoint).ok()?;
    if !parsed.username().is_empty() || parsed.password().is_some() {
        return None;
    }
    if parsed.as_str() == DEFAULT_ENDPOINT {
        return Some(parsed);
    }
    if !matches!(parsed.scheme(), "http" | "https") {
        return None;
    }
    let loopback = match parsed.host()? {
        url::Host::Ipv4(address) => address.is_loopback(),
        url::Host::Ipv6(address) => address.is_loopback(),
        url::Host::Domain(domain) => domain == "localhost",
    };
    loopback.then_some(parsed)
}

fn system_one_body(request: &JudgmentRequest, model: &str) -> Value {
    let mut facts = serde_json::Map::new();
    for (name, fact) in &request.facts {
        facts.insert(name.clone(), fact.value().clone());
    }
    let mut criteria = Map::new();
    for answer in &request.allowed_answers {
        criteria.insert(
            answer.clone(),
            Value::String(format!("Permitted answer `{answer}`")),
        );
    }
    criteria.insert(
        request.abstention_value.clone(),
        Value::String(
            "Use only when the supplied facts do not justify any permitted answer".to_string(),
        ),
    );
    json!({
        "model": model,
        "state": facts,
        "questions": {
            "judgment": {
                "type": "choice",
                "instructions": format!("{}\nChoose exactly one key from the criteria object.", request.question),
                "criteria": criteria,
            }
        }
    })
}

#[derive(Debug, Deserialize)]
struct JevResponse {
    #[serde(default)]
    answers: BTreeMap<String, JevAnswer>,
    #[serde(default)]
    usage: Option<JevUsage>,
}

#[derive(Debug, Deserialize)]
struct JevUsage {
    input_tokens: u64,
    output_tokens: u64,
}

#[derive(Debug, Deserialize)]
struct JevAnswer {
    #[serde(rename = "type")]
    kind: String,
    #[serde(default)]
    choice: Option<String>,
    #[serde(default)]
    confidence: Option<f64>,
    #[serde(default)]
    probabilities: Option<BTreeMap<String, f64>>,
}

fn observed_usage(usage: Option<&JevUsage>) -> ExtraUsage {
    let Some(usage) = usage else {
        return ExtraUsage::Unknown;
    };
    let fields = BTreeMap::from([
        ("input_tokens".to_string(), Value::from(usage.input_tokens)),
        (
            "output_tokens".to_string(),
            Value::from(usage.output_tokens),
        ),
    ]);
    ExtraUsage::Observed { fields }
}

pub struct NativeAnswerer {
    reason: &'static str,
}

impl fmt::Debug for NativeAnswerer {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "NativeAnswerer {{ qualified: false }}")
    }
}

impl NativeAnswerer {
    pub fn unavailable() -> Self {
        Self {
            reason: "no qualified native one-shot structured output capability is configured",
        }
    }
}

impl Answerer for NativeAnswerer {
    fn kind(&self) -> AnswererKind {
        AnswererKind::Native
    }

    fn answer(&self, _: &JudgmentRequest, _: &Deadline, _: &CancellationToken) -> AnswererAttempt {
        AnswererAttempt::failed(
            FailureDetail::new(FailureKind::Unavailable, self.reason),
            0,
            ExtraUsage::Unknown,
        )
    }
}

pub struct ProviderAnswerer {
    reason: &'static str,
}

impl fmt::Debug for ProviderAnswerer {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "ProviderAnswerer {{ qualified: false }}")
    }
}

impl ProviderAnswerer {
    pub fn unavailable() -> Self {
        Self {
            reason: "no qualified provider answerer is configured",
        }
    }
}

impl Answerer for ProviderAnswerer {
    fn kind(&self) -> AnswererKind {
        AnswererKind::Provider
    }

    fn answer(&self, _: &JudgmentRequest, _: &Deadline, _: &CancellationToken) -> AnswererAttempt {
        AnswererAttempt::failed(
            FailureDetail::new(FailureKind::Unavailable, self.reason),
            0,
            ExtraUsage::Unknown,
        )
    }
}
