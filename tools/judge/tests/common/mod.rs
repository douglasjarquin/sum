#![allow(dead_code)]

use serde_json::json;
use std::collections::{BTreeMap, BTreeSet, VecDeque};
use std::io::{Read, Write};
use std::net::{TcpListener, TcpStream};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::Duration;
use sum_judge::{
    Answerer, AnswererAttempt, AnswererKind, ApplicationAuthority, CancellationToken, Deadline,
    ExtraUsage, Fact, FailureDetail, FailureKind, JudgmentPolicy, JudgmentRequest, UseId,
};

pub struct TestServer {
    pub url: String,
    pub requests: Arc<Mutex<Vec<RecordedRequest>>>,
}

#[derive(Clone, Debug)]
pub struct RecordedRequest {
    pub head: String,
    pub body: String,
}

impl TestServer {
    pub fn spawn(status: u16, body: &'static str, delay_ms: u64) -> Self {
        let listener = TcpListener::bind("127.0.0.1:0").expect("bind loopback");
        let addr = listener.local_addr().expect("loopback address");
        let requests = Arc::new(Mutex::new(Vec::new()));
        let thread_requests = requests.clone();
        thread::spawn(move || {
            for stream in listener.incoming() {
                let Ok(mut stream) = stream else { continue };
                let thread_requests = thread_requests.clone();
                thread::spawn(move || {
                    if let Some(recorded) = read_request(&mut stream) {
                        thread_requests
                            .lock()
                            .expect("requests lock")
                            .push(recorded);
                    }
                    if delay_ms > 0 {
                        thread::sleep(Duration::from_millis(delay_ms));
                    }
                    let reason = match status {
                        200 => "OK",
                        401 => "Unauthorized",
                        500 => "Internal Server Error",
                        _ => "Status",
                    };
                    let response = format!(
                        "HTTP/1.1 {status} {reason}\r\ncontent-type: application/json\r\ncontent-length: {}\r\nconnection: close\r\n\r\n{}",
                        body.len(),
                        body
                    );
                    let _ = stream.write_all(response.as_bytes());
                });
            }
        });
        Self {
            url: format!("http://{addr}/v1/systemone"),
            requests,
        }
    }

    pub fn request_count(&self) -> usize {
        self.requests.lock().expect("requests lock").len()
    }

    pub fn first_request(&self) -> RecordedRequest {
        self.requests.lock().expect("requests lock")[0].clone()
    }
}

fn read_request(stream: &mut TcpStream) -> Option<RecordedRequest> {
    stream.set_read_timeout(Some(Duration::from_secs(2))).ok()?;
    let mut data = Vec::new();
    let mut chunk = [0u8; 1024];
    loop {
        let count = stream.read(&mut chunk).ok()?;
        if count == 0 {
            return None;
        }
        data.extend_from_slice(&chunk[..count]);
        if let Some(head_end) = find_header_end(&data) {
            let head = String::from_utf8_lossy(&data[..head_end]).to_string();
            let length = content_length(&head).unwrap_or(0);
            if data.len() >= head_end + 4 + length {
                let body =
                    String::from_utf8_lossy(&data[head_end + 4..head_end + 4 + length]).to_string();
                return Some(RecordedRequest { head, body });
            }
        }
        if data.len() > 64 * 1024 {
            return None;
        }
    }
}

fn find_header_end(data: &[u8]) -> Option<usize> {
    data.windows(4).position(|window| window == b"\r\n\r\n")
}

fn content_length(head: &str) -> Option<usize> {
    head.lines().find_map(|line| {
        let (name, value) = line.split_once(':')?;
        name.eq_ignore_ascii_case("content-length")
            .then(|| value.trim().parse().ok())
            .flatten()
    })
}

pub enum ScriptedStep {
    Answer(&'static str),
    Abstain,
    Fail(FailureKind, &'static str),
    DelayAnswer(u64, &'static str),
    DelayFail(u64, FailureKind, &'static str),
}

pub struct ScriptedAnswerer {
    pub kind: AnswererKind,
    pub steps: Mutex<VecDeque<ScriptedStep>>,
    pub calls: AtomicUsize,
}

impl ScriptedAnswerer {
    pub fn new(kind: AnswererKind, steps: Vec<ScriptedStep>) -> Self {
        Self {
            kind,
            steps: Mutex::new(steps.into()),
            calls: AtomicUsize::new(0),
        }
    }

    pub fn calls(&self) -> usize {
        self.calls.load(Ordering::Relaxed)
    }
}

impl Answerer for ScriptedAnswerer {
    fn kind(&self) -> AnswererKind {
        self.kind
    }

    fn answer(&self, _: &JudgmentRequest, _: &Deadline, _: &CancellationToken) -> AnswererAttempt {
        self.calls.fetch_add(1, Ordering::Relaxed);
        let step = self
            .steps
            .lock()
            .expect("script lock")
            .pop_front()
            .unwrap_or(ScriptedStep::Fail(
                FailureKind::Unavailable,
                "script exhausted",
            ));
        match step {
            ScriptedStep::Answer(answer) => {
                AnswererAttempt::answered(answer, 1, ExtraUsage::Unknown)
            }
            ScriptedStep::Abstain => AnswererAttempt::abstained(1, ExtraUsage::Unknown),
            ScriptedStep::Fail(kind, detail) => {
                AnswererAttempt::failed(FailureDetail::new(kind, detail), 1, ExtraUsage::Unknown)
            }
            ScriptedStep::DelayAnswer(delay, answer) => {
                thread::sleep(Duration::from_millis(delay));
                AnswererAttempt::answered(answer, delay, ExtraUsage::Unknown)
            }
            ScriptedStep::DelayFail(delay, kind, detail) => {
                thread::sleep(Duration::from_millis(delay));
                AnswererAttempt::failed(
                    FailureDetail::new(kind, detail),
                    delay,
                    ExtraUsage::Unknown,
                )
            }
        }
    }
}

pub fn base_request(use_id: UseId) -> JudgmentRequest {
    let mut allowed_answerers = BTreeSet::new();
    allowed_answerers.insert(AnswererKind::Jev);
    allowed_answerers.insert(AnswererKind::Native);
    allowed_answerers.insert(AnswererKind::Provider);
    let mut categories = BTreeSet::new();
    categories.insert("task".to_string());
    let mut facts = BTreeMap::new();
    facts.insert(
        "summary".to_string(),
        Fact::Categorized {
            category: "task".to_string(),
            value: json!("a bounded fixture task"),
        },
    );
    JudgmentRequest {
        use_id,
        request_id: format!("req-{use_id:?}").to_lowercase(),
        question_id: format!("question-{use_id:?}").to_lowercase(),
        question_version: 1,
        question: format!("Classify {use_id:?} from the supplied bounded facts."),
        facts,
        allowed_answers: vec!["small".to_string(), "large".to_string()],
        abstention_value: "uncertain".to_string(),
        policy: JudgmentPolicy {
            enabled: true,
            approved: true,
            allowed_answerers,
            fallback_order: vec![AnswererKind::Native],
            permitted_data_categories: categories,
            account_context: None,
            usage_cap: None,
            jev_disabled: false,
            qualified_capabilities: BTreeSet::new(),
        },
        deadline_ms: 1_000,
        task_revision: 7,
        policy_revision: 3,
        eligible_answers: vec!["small".to_string(), "large".to_string()],
    }
}

pub fn authority_for(request: &JudgmentRequest) -> ApplicationAuthority {
    ApplicationAuthority {
        deadline: Deadline::start(request.deadline_ms),
        task_revision: request.task_revision,
        policy_revision: request.policy_revision,
        revoked: false,
        cancelled: false,
        eligible_answers: request.eligible_answers.iter().cloned().collect(),
    }
}
