use std::{
    io::{self, BufWriter, Write},
    process::{Child, Command, Stdio},
    thread,
    time::{Duration, Instant},
};

use assistant_sandbox_protocol::{Outcome, read_frame};
use base64::{Engine as _, engine::general_purpose::STANDARD};
use serde::Deserialize;
use serde_json::{Value, json};

use crate::capture_shell;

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

#[derive(Clone, Copy, Default, Deserialize)]
struct Point {
    #[serde(default)]
    x: i32,
    #[serde(default)]
    y: i32,
}

#[derive(Deserialize)]
struct Action {
    #[serde(rename = "type")]
    kind: String,
    #[serde(flatten)]
    point: Point,
    #[serde(default)]
    button: String,
    #[serde(default)]
    keys: Vec<String>,
    #[serde(default)]
    path: Vec<Point>,
    #[serde(default)]
    text: String,
    #[serde(default)]
    scroll_x: i32,
    #[serde(default)]
    scroll_y: i32,
}

pub fn serve() -> io::Result<()> {
    // The guest sets its desktop environment before starting any subprocesses or threads.
    unsafe {
        std::env::set_var("DISPLAY", ":0");
        for flag in [
            "MOZ_DISABLE_CONTENT_SANDBOX",
            "MOZ_DISABLE_RDD_SANDBOX",
            "MOZ_DISABLE_GPU_SANDBOX",
        ] {
            std::env::set_var(flag, "1");
        }
    }
    let _desktop = desktop()?;
    let mut input = io::stdin().lock();
    let mut output = BufWriter::new(io::stdout());
    while let Some(raw) = read_frame::<Value>(&mut input)? {
        let id = raw["call_id"].clone();
        let response = match serde_json::from_value::<Request>(raw) {
            Ok(call) if !call.call_id.is_empty() => handle(call),
            Ok(_) => error(&id, "invalid_request", "call_id is required"),
            Err(err) => error(&id, "invalid_request", &err.to_string()),
        };
        serde_json::to_writer(&mut output, &response)?;
        output.write_all(b"\n")?;
        output.flush()?;
    }
    Ok(())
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
            computer(actions)
                .map(|image| {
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

fn desktop() -> io::Result<Desktop> {
    let mut desktop = Desktop(Vec::new());
    desktop.start(
        "Xvfb",
        &[":0", "-screen", "0", "1280x800x24", "-nolisten", "tcp"],
    )?;
    let deadline = Instant::now() + Duration::from_secs(8);
    while input(&["getmouselocation".into()], None, deadline).is_err() {
        if Instant::now() >= deadline {
            return Err(io::Error::other("desktop did not start"));
        }
        thread::sleep(Duration::from_millis(40));
    }
    desktop.start("openbox", &[])?;
    desktop.start(
        "xterm",
        &[
            "-title",
            "Workspace",
            "-fa",
            "DejaVu Sans Mono",
            "-fs",
            "12",
            "-geometry",
            "100x28+28+28",
        ],
    )?;
    Ok(desktop)
}

struct Desktop(Vec<Child>);

impl Desktop {
    fn start(&mut self, program: &str, args: &[&str]) -> io::Result<()> {
        self.0.push(
            Command::new(program)
                .args(args)
                .stdin(Stdio::null())
                .stdout(Stdio::null())
                .spawn()?,
        );
        Ok(())
    }
}

impl Drop for Desktop {
    fn drop(&mut self) {
        for child in self.0.iter_mut().rev() {
            let _ = child.kill();
            let _ = child.wait();
        }
    }
}

fn computer(actions: Vec<Action>) -> io::Result<String> {
    let deadline = Instant::now() + Duration::from_secs(30);
    for action in actions {
        if action.keys.len() > 8 {
            return Err(io::Error::other("at most 8 keys are supported"));
        }
        if action.keys.is_empty() || action.kind == "keypress" {
            perform(&action, deadline)?;
        } else {
            let keys = combo(&action.keys);
            let result = input(
                &["keydown".into(), "--".into(), keys.clone()],
                None,
                deadline,
            )
            .and_then(|_| perform(&action, deadline));
            let cleanup = input(
                &["keyup".into(), "--".into(), keys],
                None,
                Instant::now() + Duration::from_secs(1),
            );
            result.and(cleanup)?;
        }
    }
    let png = command(
        "import",
        &["-window".into(), "root".into(), "png:-".into()],
        None,
        deadline,
    )?;
    Ok(format!("data:image/png;base64,{}", STANDARD.encode(&png)))
}

fn perform(action: &Action, deadline: Instant) -> io::Result<()> {
    let mut position = movement(action.point);
    match action.kind.as_str() {
        "screenshot" => Ok(()),
        "move" => input(&position, None, deadline),
        "click" | "double_click" => {
            let button = match action.button.as_str() {
                "" | "left" => "1",
                "middle" => "2",
                "right" => "3",
                "back" => "8",
                "forward" => "9",
                _ => return Err(io::Error::other("unsupported mouse button")),
            };
            position.push("click".into());
            if action.kind == "double_click" {
                position.extend(["--repeat", "2", "--delay", "90"].map(str::to_owned));
            }
            position.push(button.into());
            input(&position, None, deadline)
        }
        "scroll" => {
            for (delta, negative, positive) in
                [(action.scroll_x, "6", "7"), (action.scroll_y, "4", "5")]
            {
                if delta != 0 {
                    let units = (delta.unsigned_abs() / 100).clamp(1, 20).to_string();
                    position.extend([
                        "click".into(),
                        "--repeat".into(),
                        units,
                        if delta < 0 { negative } else { positive }.into(),
                    ]);
                }
            }
            input(&position, None, deadline)
        }
        "drag" => {
            if !(2..=256).contains(&action.path.len()) {
                return Err(io::Error::other("drag requires 2 to 256 points"));
            }
            let mut args = movement(action.path[0]);
            args.extend(["mousedown".into(), "1".into()]);
            for point in &action.path[1..] {
                args.extend(movement(*point));
            }
            args.extend(["mouseup".into(), "1".into()]);
            let result = input(&args, None, deadline);
            if result.is_err() {
                let _ = input(
                    &["mouseup".into(), "1".into()],
                    None,
                    Instant::now() + Duration::from_secs(1),
                );
            }
            result
        }
        "keypress" if !action.keys.is_empty() => input(
            &[
                "key".into(),
                "--clearmodifiers".into(),
                "--".into(),
                combo(&action.keys),
            ],
            None,
            deadline,
        ),
        "type" => input(
            &["type", "--clearmodifiers", "--delay", "0", "--file", "-"].map(str::to_owned),
            Some(action.text.as_bytes()),
            deadline,
        ),
        "wait" if Instant::now() + Duration::from_secs(1) <= deadline => {
            thread::sleep(Duration::from_secs(1));
            Ok(())
        }
        _ => Err(io::Error::other(
            "invalid desktop action or deadline exceeded",
        )),
    }
}

fn movement(point: Point) -> Vec<String> {
    vec!["mousemove".into(), point.x.to_string(), point.y.to_string()]
}

fn combo(keys: &[String]) -> String {
    keys.iter()
        .map(|key| {
            match key.to_ascii_uppercase().as_str() {
                "ALT" => "Alt",
                "ARROWDOWN" | "DOWN" => "Down",
                "ARROWLEFT" | "LEFT" => "Left",
                "ARROWRIGHT" | "RIGHT" => "Right",
                "ARROWUP" | "UP" => "Up",
                "BACKSPACE" => "BackSpace",
                "CMD" | "COMMAND" | "META" | "SUPER" => "Super",
                "CTRL" | "CONTROL" => "Control",
                "DELETE" => "Delete",
                "END" => "End",
                "ENTER" | "RETURN" => "Return",
                "ESC" | "ESCAPE" => "Escape",
                "HOME" => "Home",
                "PAGEDOWN" => "Page_Down",
                "PAGEUP" => "Page_Up",
                "SHIFT" => "Shift",
                "SPACE" => "space",
                "TAB" => "Tab",
                _ if key.len() == 1 => return key.to_ascii_lowercase(),
                _ => key,
            }
            .to_owned()
        })
        .collect::<Vec<_>>()
        .join("+")
}

fn input(args: &[String], data: Option<&[u8]>, deadline: Instant) -> io::Result<()> {
    command("xdotool", args, data, deadline).map(|_| ())
}

fn command(
    program: &str,
    args: &[String],
    data: Option<&[u8]>,
    deadline: Instant,
) -> io::Result<Vec<u8>> {
    let available = deadline.saturating_duration_since(Instant::now());
    if available.is_zero() {
        return Err(io::ErrorKind::TimedOut.into());
    }
    let mut child = Command::new("timeout")
        .arg("--signal=KILL")
        .arg(format!("{:.3}s", available.as_secs_f64().max(0.001)))
        .arg(program)
        .args(args)
        .stdin(if data.is_some() {
            Stdio::piped()
        } else {
            Stdio::null()
        })
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()?;
    if let Some(data) = data {
        let result = child.stdin.take().unwrap().write_all(data);
        if let Err(error) = result {
            let _ = child.kill();
            let _ = child.wait();
            return Err(error);
        }
    }
    let output = child.wait_with_output()?;
    if output.status.success() {
        Ok(output.stdout)
    } else {
        Err(io::Error::other(format!(
            "{program}: {}",
            String::from_utf8_lossy(&output.stderr)
        )))
    }
}
