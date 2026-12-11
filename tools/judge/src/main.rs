use serde::Deserialize;
use std::io::{self, Read, Write};
use sum_judge::{
    apply_consumer_report, ensure_consumer_apply_shape, ensure_consumer_invocation_shape,
    ensure_judgment_request_shape, parse_strict_json, run_consumer, validate_request,
    ActivationState, CancellationToken, ConsumerAuthoritySnapshot, ConsumerInvocation,
    ConsumerReport, Deadline, InputErrorEnvelope, JudgmentEngine, JudgmentRequest,
    MAX_CONSUMER_APPLY_BYTES, MAX_REQUEST_BYTES,
};

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct ConsumerApplyInput {
    invocation: ConsumerInvocation,
    report: ConsumerReport,
    current_authority: ConsumerAuthoritySnapshot,
    deadline_ms: u64,
    elapsed_ms: u64,
}

fn main() {
    let args: Vec<String> = std::env::args().collect();
    if args.get(1).is_some_and(|arg| arg == "digest") {
        let input = match read_stdin(MAX_REQUEST_BYTES) {
            Ok(input) => input,
            Err(error) => {
                write_invalid(error);
                std::process::exit(2);
            }
        };
        let value = match parse_strict_json(&input) {
            Ok(value) => value,
            Err(error) => {
                write_invalid(error.to_string());
                std::process::exit(2);
            }
        };
        let invocation: ConsumerInvocation = match serde_json::from_value(value) {
            Ok(invocation) => invocation,
            Err(error) => {
                write_invalid(format!(
                    "request does not match the consumer invocation schema: {error}"
                ));
                std::process::exit(2);
            }
        };
        println!("{}", sum_judge::consumer_invocation_digest(&invocation));
        return;
    }
    if args.get(1).is_some_and(|arg| arg == "contract") {
        match serde_json::to_string(&sum_judge::contract_document()) {
            Ok(encoded) => println!("{encoded}"),
            Err(error) => {
                write_invalid(format!("could not encode contract: {error}"));
                std::process::exit(2);
            }
        }
        return;
    }
    if args.iter().any(|arg| arg == "--help" || arg == "-h") {
        println!("sum-judge contract: print the read-only registry, including cli_contract_version, without reading a key");
        println!("sum-judge digest: read one consumer invocation as JSON on stdin and print its canonical fnv1a64 digest without reading a key");
        println!("sum-judge: read one bounded judgment request as JSON on stdin and write one judgment result as JSON on stdout");
        println!("sum-judge consumer: read one bounded consumer invocation as JSON on stdin and write one typed consumer report as JSON on stdout");
        return;
    }

    let is_consumer_apply = args.get(1).is_some_and(|arg| arg == "consumer-apply");
    let max_input_bytes = if is_consumer_apply {
        MAX_CONSUMER_APPLY_BYTES
    } else {
        MAX_REQUEST_BYTES
    };
    let input = match read_stdin(max_input_bytes) {
        Ok(input) => input,
        Err(error) => {
            write_invalid(error);
            std::process::exit(2);
        }
    };
    if args.get(1).is_some_and(|arg| arg == "consumer") {
        run_consumer_cli(&input);
        return;
    }
    if is_consumer_apply {
        run_consumer_apply_cli(&input);
        return;
    }

    let value = match parse_strict_json(&input) {
        Ok(value) => value,
        Err(error) => {
            write_invalid(format!(
                "request is not valid strict judgment JSON: {error}"
            ));
            std::process::exit(2);
        }
    };
    if let Err(error) = ensure_judgment_request_shape(&value) {
        write_invalid(format!(
            "request does not use object-shaped judgment JSON: {error}"
        ));
        std::process::exit(2);
    }
    let request: JudgmentRequest = match serde_json::from_value(value) {
        Ok(request) => request,
        Err(error) => {
            write_invalid(format!(
                "request does not match the judgment schema: {error}"
            ));
            std::process::exit(2);
        }
    };
    let errors = validate_request(&request);
    if !errors.is_empty() {
        let result = JudgmentEngine::new(vec![]).judge(&request, &CancellationToken::new());
        match serde_json::to_string(&result) {
            Ok(encoded) => println!("{encoded}"),
            Err(error) => write_invalid(format!("could not encode result: {error}")),
        }
        std::process::exit(2);
    }

    let result = JudgmentEngine::production().judge(&request, &CancellationToken::new());
    match serde_json::to_string(&result) {
        Ok(encoded) => println!("{encoded}"),
        Err(error) => {
            write_invalid(format!("could not encode result: {error}"));
            std::process::exit(2);
        }
    }
}

fn read_stdin(max_bytes: usize) -> Result<Vec<u8>, String> {
    let mut input = Vec::new();
    io::stdin()
        .take((max_bytes + 1) as u64)
        .read_to_end(&mut input)
        .map_err(|error| format!("could not read stdin: {error}"))?;
    if input.len() > max_bytes {
        return Err(format!("request exceeds {max_bytes} bytes"));
    }
    Ok(input)
}

fn run_consumer_cli(input: &[u8]) {
    let value = match parse_strict_json(input) {
        Ok(value) => value,
        Err(error) => {
            write_invalid(format!(
                "request is not valid strict consumer invocation JSON: {error}"
            ));
            std::process::exit(2);
        }
    };
    if let Err(error) = ensure_consumer_invocation_shape(&value) {
        write_invalid(format!(
            "request does not use object-shaped consumer invocation JSON: {error}"
        ));
        std::process::exit(2);
    }
    let invocation: ConsumerInvocation = match serde_json::from_value(value) {
        Ok(invocation) => invocation,
        Err(error) => {
            write_invalid(format!(
                "request does not match the consumer invocation schema: {error}"
            ));
            std::process::exit(2);
        }
    };
    let report = run_consumer(
        &invocation,
        &JudgmentEngine::production(),
        &CancellationToken::new(),
    );
    let invalid_input = report.activation.state == ActivationState::InvalidInput;
    match serde_json::to_string(&report) {
        Ok(encoded) => println!("{encoded}"),
        Err(error) => {
            write_invalid(format!("could not encode consumer report: {error}"));
            std::process::exit(2);
        }
    }
    if invalid_input {
        std::process::exit(2);
    }
}

fn run_consumer_apply_cli(input: &[u8]) {
    let value = match parse_strict_json(input) {
        Ok(value) => value,
        Err(error) => {
            write_invalid(format!(
                "request is not valid strict consumer application JSON: {error}"
            ));
            std::process::exit(2);
        }
    };
    if let Err(error) = ensure_consumer_apply_shape(&value) {
        write_invalid(format!(
            "request does not use object-shaped consumer application JSON: {error}"
        ));
        std::process::exit(2);
    }
    let apply: ConsumerApplyInput = match serde_json::from_value(value) {
        Ok(apply) => apply,
        Err(error) => {
            write_invalid(format!(
                "request does not match the consumer application schema: {error}"
            ));
            std::process::exit(2);
        }
    };
    if apply.deadline_ms == 0 || apply.deadline_ms > 30_000 {
        write_invalid("consumer application deadline_ms must be between 1 and 30000".to_string());
        std::process::exit(2);
    }
    if apply.deadline_ms != apply.report.deadline_ms {
        write_invalid(
            "consumer application deadline_ms must exactly match the bound report deadline_ms"
                .to_string(),
        );
        std::process::exit(2);
    }
    let deadline = Deadline::at_elapsed(apply.elapsed_ms, apply.deadline_ms);
    let report = apply_consumer_report(
        &apply.invocation,
        &apply.report,
        &apply.current_authority,
        &deadline,
    );
    let invalid_input = report.activation.state == ActivationState::InvalidInput;
    match serde_json::to_string(&report) {
        Ok(encoded) => println!("{encoded}"),
        Err(error) => {
            write_invalid(format!(
                "could not encode consumer application report: {error}"
            ));
            std::process::exit(2);
        }
    }
    if invalid_input {
        std::process::exit(2);
    }
}

fn write_invalid(detail: String) {
    let body = InputErrorEnvelope::invalid_request(detail);
    match serde_json::to_string(&body) {
        Ok(encoded) => {
            let _ = writeln!(io::stdout(), "{encoded}");
        }
        Err(_) => {
            let _ = io::stdout().write_all(
                br#"{"error":"invalid_request","failure":{"kind":"invalid_request","detail":"input error envelope could not be encoded"}}
"#,
            );
        }
    }
}
