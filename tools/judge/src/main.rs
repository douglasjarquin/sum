use std::io::{self, Read, Write};
use sum_judge::{
    validate_request, CancellationToken, InputErrorEnvelope, JudgmentEngine, JudgmentRequest,
    MAX_REQUEST_BYTES,
};

fn main() {
    if std::env::args().any(|arg| arg == "--help" || arg == "-h") {
        println!("sum-judge: read one bounded judgment request as JSON on stdin and write one judgment result as JSON on stdout");
        return;
    }

    let mut input = Vec::new();
    if let Err(error) = io::stdin()
        .take((MAX_REQUEST_BYTES + 1) as u64)
        .read_to_end(&mut input)
    {
        write_invalid(format!("could not read stdin: {error}"));
        std::process::exit(2);
    }
    if input.len() > MAX_REQUEST_BYTES {
        write_invalid(format!("request exceeds {MAX_REQUEST_BYTES} bytes"));
        std::process::exit(2);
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
