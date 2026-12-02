use std::{
    io::{self, BufWriter, Write},
    time::{Duration, Instant},
};

use assistant_sandbox_protocol::{Outcome, read_frame};
use base64::{Engine as _, engine::general_purpose::STANDARD};
use serde::Deserialize;
use serde_json::{Value, json};

use crate::{
    capture_shell,
    desktop::{self, Action},
};

#[derive(Deserialize)]
struct Request {
    #[serde(rename = "type")]
    kind: String,
    call_id: String,
    #[serde(default)]
    action: Value,
    #[serde(default)]
    actions: Vec<Action>,
    #[serde(default)]
    pending_safety_checks: Vec<Value>,
}

#[derive(Deserialize)]
struct Shell {
    commands: Vec<String>,
    timeout_ms: Option<u64>,
    max_output_length: Option<usize>,
}

pub fn serve() -> io::Result<()> {
    let _desktop = desktop::start()?;
    let mut input = io::stdin().lock();
    let mut output = BufWriter::new(io::stdout());
    loop {
        let response = match read_frame::<Value>(&mut input) {
            Ok(Some(raw)) => {
                let id = raw["call_id"].clone();
                match serde_json::from_value::<Request>(raw) {
                    Ok(call) if !call.call_id.is_empty() => handle(call),
                    Ok(_) => error(&id, "invalid_request", "call_id is required"),
                    Err(err) => error(&id, "invalid_request", &err.to_string()),
                }
            }
            Ok(None) => return Ok(()),
            Err(err)
                if err
                    .get_ref()
                    .is_some_and(|cause| cause.is::<serde_json::Error>()) =>
            {
                error(&json!(""), "invalid_request", &err.to_string())
            }
            Err(err) => return Err(err),
        };
        serde_json::to_writer(&mut output, &response)?;
        output.write_all(b"\n")?;
        output.flush()?;
    }
}

fn handle(call: Request) -> Value {
    let id = json!(call.call_id);
    match call.kind.as_str() {
        "shell_call" => {
            let result = serde_json::from_value::<Shell>(call.action)
                .map_err(|error| error.to_string())
                .and_then(shell);
            result
                .map(|(results, limit)| {
                    let mut response =
                        json!({"type": "shell_call_output", "call_id": id, "output": results});
                    if let Some(limit) = limit {
                        response["max_output_length"] = json!(limit);
                    }
                    response
                })
                .unwrap_or_else(|err| error(&id, "invalid_request", &err))
        }
        "computer_call" if !call.pending_safety_checks.is_empty() => error(
            &id,
            "approval_required",
            "computer call has pending safety checks",
        ),
        "computer_call" => {
            let mut actions = call.actions;
            if actions.is_empty() && !call.action.is_null() {
                match serde_json::from_value(call.action) {
                    Ok(action) => actions.push(action),
                    Err(err) => return error(&id, "invalid_request", &err.to_string()),
                }
            }
            if actions.is_empty() || actions.len() > 64 {
                return error(
                    &id,
                    "invalid_request",
                    "computer call requires 1 to 64 actions",
                );
            }
            desktop::capture(actions)
                .map(|png| {
                    let image = format!("data:image/png;base64,{}", STANDARD.encode(png));
                    json!({"type": "computer_call_output", "call_id": id,
                "output": {"type": "computer_screenshot", "image_url": image}})
                })
                .unwrap_or_else(|err| error(&id, "computer_error", &err.to_string()))
        }
        _ => error(&id, "invalid_request", "unsupported tool call"),
    }
}

fn shell(action: Shell) -> Result<(Vec<Value>, Option<usize>), String> {
    if action.commands.is_empty() || action.commands.len() > 32 || action.timeout_ms == Some(0) {
        return Err("expected 1 to 32 scripts and a positive timeout".into());
    }
    let timeout = Duration::from_millis(action.timeout_ms.unwrap_or(60_000).min(300_000));
    let limit = action.max_output_length.unwrap_or(4096).min(64 << 10);
    let start = Instant::now();
    let results = action.commands.iter().map(|script| {
        let available = timeout.saturating_sub(start.elapsed());
        let (outcome, stdout, mut stderr) = if available.is_zero() {
            (Outcome::TimedOut, Vec::new(), Vec::new())
        } else {
            capture_shell(script, available, limit)
        };
        let outcome = match outcome {
            Outcome::Exited { code } => json!({"type": "exit", "exit_code": code}),
            Outcome::TimedOut => json!({"type": "timeout"}),
            Outcome::Failed { message } => {
                if stderr.is_empty() { stderr.extend(message.bytes().take(limit)); }
                json!({"type": "exit", "exit_code": 1})
            }
            Outcome::Cancelled => json!({"type": "exit", "exit_code": 130}),
        };
        json!({"stdout": String::from_utf8_lossy(&stdout), "stderr": String::from_utf8_lossy(&stderr), "outcome": outcome})
    }).collect();
    Ok((results, action.max_output_length))
}

fn error(id: &Value, code: &str, message: &str) -> Value {
    json!({"type": "error", "call_id": id, "code": code, "message": message})
}
