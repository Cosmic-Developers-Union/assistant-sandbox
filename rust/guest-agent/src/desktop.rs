// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use std::{
    io::{self, Read, Seek, Write},
    process::{Child, Command, Stdio},
    thread,
    time::{Duration, Instant},
};

use base64::{Engine as _, engine::general_purpose::STANDARD};
use serde::Deserialize;
use serde_json::Value;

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

pub const RFB_SOCKET: &str = "/run/assistant-sandbox/desktop.rfb";

pub fn start() -> io::Result<Desktop> {
    desktop()
}

fn desktop() -> io::Result<Desktop> {
    let mut desktop = Desktop(Vec::new());
    let mut log = tempfile::tempfile_in("/run/assistant-sandbox")?;
    desktop.start(
        "Xtigervnc",
        &[
            ":0",
            "-geometry",
            "1280x800",
            "-depth",
            "24",
            "-nolisten",
            "tcp",
            "-rfbport",
            "-1",
            "-rfbunixpath",
            RFB_SOCKET,
            "-rfbunixmode",
            "0600",
            "-SecurityTypes",
            "None",
            "-AlwaysShared",
            "-Log",
            "*:stderr:10",
        ],
        Stdio::from(log.try_clone()?),
    )?;
    let deadline = Instant::now() + Duration::from_secs(8);
    while input(&["getmouselocation".into()], None, deadline).is_err() {
        if desktop.0[0].try_wait()?.is_some() || Instant::now() >= deadline {
            let mut diagnostic = Vec::new();
            log.rewind()?;
            log.take(32 << 10).read_to_end(&mut diagnostic)?;
            return Err(io::Error::other(format!(
                "desktop did not start: {}",
                String::from_utf8_lossy(&diagnostic).trim()
            )));
        }
        thread::sleep(Duration::from_millis(40));
    }
    desktop.start("openbox", &[], Stdio::inherit())?;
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
        Stdio::inherit(),
    )?;
    Ok(desktop)
}

pub struct Desktop(Vec<Child>);

impl Desktop {
    fn start(&mut self, program: &str, args: &[&str], stderr: Stdio) -> io::Result<()> {
        self.0.push(
            Command::new(program)
                .args(args)
                .stdin(Stdio::null())
                .stdout(Stdio::null())
                .stderr(stderr)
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

pub fn frame(actions: Vec<Value>) -> io::Result<String> {
    if actions.len() > 64 {
        return Err(io::Error::other("at most 64 desktop actions per frame"));
    }
    let actions = actions
        .into_iter()
        .map(serde_json::from_value::<Action>)
        .collect::<Result<Vec<_>, _>>()?;
    Ok(STANDARD.encode(capture(actions)?))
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
