use std::io::{self, Read, Write};
use sum_judge::{
    run_consumer, validate_request, CancellationToken, ConsumerInvocation, InputErrorEnvelope,
    JudgmentEngine, JudgmentRequest, MAX_REQUEST_BYTES,
};

fn main() {
    let args: Vec<String> = std::env::args().collect();
    if args.iter().any(|arg| arg == "--help" || arg == "-h") {
        println!("sum-judge: read one bounded judgment request as JSON on stdin and write one judgment result as JSON on stdout");
        println!("sum-judge consumer: read one bounded consumer invocation as JSON on stdin and write one typed consumer report as JSON on stdout");
        return;
    }

    let input = match read_stdin() {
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

    let request: JudgmentRequest = match serde_json::from_slice(&input) {
        Ok(request) => request,
        Err(error) => {
            write_invalid(format!("request is not valid judgment JSON: {error}"));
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

fn read_stdin() -> Result<Vec<u8>, String> {
    let mut input = Vec::new();
    io::stdin()
        .take((MAX_REQUEST_BYTES + 1) as u64)
        .read_to_end(&mut input)
        .map_err(|error| format!("could not read stdin: {error}"))?;
    if input.len() > MAX_REQUEST_BYTES {
        return Err(format!("request exceeds {MAX_REQUEST_BYTES} bytes"));
    }
    Ok(input)
}

fn run_consumer_cli(input: &[u8]) {
    let invocation: ConsumerInvocation = match serde_json::from_slice(input) {
        Ok(invocation) => invocation,
        Err(error) => {
            write_invalid(format!(
                "request is not valid consumer invocation JSON: {error}"
            ));
            std::process::exit(2);
        }
    };
    let report = run_consumer(
        &invocation,
        &JudgmentEngine::production(),
        &CancellationToken::new(),
    );
    match serde_json::to_string(&report) {
        Ok(encoded) => println!("{encoded}"),
        Err(error) => {
            write_invalid(format!("could not encode consumer report: {error}"));
            std::process::exit(2);
        }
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
