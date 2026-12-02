use std::{
    io::{self, BufWriter, Write},
    process::{Child, Command, Stdio},
    thread,
    time::{Duration, Instant},
};

use assistant_sandbox_protocol::read_frame;
use base64::{Engine as _, engine::general_purpose::STANDARD};
use serde::Deserialize;
use serde_json::{Value, json};

#[derive(Clone, Copy, Default, Deserialize)]
struct Point {
    #[serde(default)]
    x: i32,
    #[serde(default)]
    y: i32,
}

#[derive(Deserialize)]
pub struct Action {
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

pub fn start() -> io::Result<Desktop> {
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
    desktop()
}

#[derive(Deserialize)]
struct Request {
    #[serde(rename = "type")]
    kind: String,
    #[serde(default)]
    actions: Vec<Action>,
}

pub fn serve() -> io::Result<()> {
    let _desktop = start()?;
    let mut input = io::stdin().lock();
    let mut output = BufWriter::new(io::stdout());
    respond(&mut output, json!({"type":"ready"}))?;
    while let Some(request) = read_frame::<Request>(&mut input)? {
        if request.kind == "shutdown" {
            return Ok(());
        }
        let result = if request.kind == "desktop" && request.actions.len() <= 64 {
            capture(request.actions)
        } else {
            Err(io::Error::other("invalid desktop request"))
        };
        match result {
            Ok(png) => respond(
                &mut output,
                json!({"type":"frame","png":STANDARD.encode(png)}),
            )?,
            Err(error) => respond(
                &mut output,
                json!({"type":"error","message":error.to_string()}),
            )?,
        }
    }
    Ok(())
}

fn respond(output: &mut impl Write, value: Value) -> io::Result<()> {
    serde_json::to_writer(&mut *output, &value)?;
    output.write_all(b"\n")?;
    output.flush()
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

pub struct Desktop(Vec<Child>);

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

pub fn capture(actions: Vec<Action>) -> io::Result<Vec<u8>> {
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
    command(
        "import",
        &["-window".into(), "root".into(), "png:-".into()],
        None,
        deadline,
    )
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
