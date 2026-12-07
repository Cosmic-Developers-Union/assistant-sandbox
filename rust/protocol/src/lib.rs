// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use std::io::{self, BufRead, Read, Write};

use schemars::{JsonSchema, schema_for};
use serde::{Deserialize, Serialize, de::DeserializeOwned};

pub mod relay;

pub const VERSION: u32 = 2;
pub const MAX_FRAME_BYTES: usize = 8 << 20;
pub const MAX_SCRIPT_BYTES: usize = 64 << 10;
pub const MAX_OUTPUT_BYTES: usize = 1 << 20;
pub const MAX_RUNNING: usize = 8;

pub type ExecId = u64;

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Serialize, Deserialize, JsonSchema)]
#[serde(rename_all = "snake_case")]
pub enum Mode {
    #[default]
    Exec,
    Command,
    Script,
    Terminal,
}

#[derive(Debug, Default, Serialize, Deserialize, JsonSchema)]
#[serde(default, deny_unknown_fields)]
pub struct Launch {
    pub mode: Mode,
    pub engine: String,
    pub qemu_engine: Option<std::path::PathBuf>,
    pub memory_mib: Option<u32>,
    pub directory: Option<std::path::PathBuf>,
    pub read_only: bool,
    pub system: Option<std::path::PathBuf>,
    pub update_layer: Option<std::path::PathBuf>,
    pub mounts: Vec<Mount>,
    pub script: String,
    pub shell: Shell,
    pub term: String,
    pub debug: bool,
    pub allow_egress: Vec<String>,
    pub publish: Vec<String>,
}

#[derive(Debug, Serialize, Deserialize, JsonSchema)]
pub struct Mount {
    pub target: String,
    pub image: std::path::PathBuf,
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Serialize, Deserialize, JsonSchema)]
#[serde(rename_all = "snake_case")]
pub enum Shell {
    #[default]
    Bash,
    Sh,
}

pub fn describe() -> serde_json::Value {
    serde_json::json!({
        "version": VERSION,
        "max_frame": MAX_FRAME_BYTES,
        "max_script": MAX_SCRIPT_BYTES,
        "max_output": MAX_OUTPUT_BYTES,
        "max_running": MAX_RUNNING,
        "launch": schema_for!(Launch),
    })
}

#[derive(Debug, Serialize, Deserialize)]
#[serde(tag = "type", rename_all = "snake_case")]
pub enum Request {
    Exec {
        id: ExecId,
        script: String,
        timeout_ms: Option<u64>,
        output_limit: usize,
    },
    ShellOpen {
        id: ExecId,
    },
    ShellRun {
        id: ExecId,
        session: ExecId,
        script: String,
        timeout_ms: Option<u64>,
        output_limit: usize,
    },
    ShellClose {
        id: ExecId,
        session: ExecId,
    },
    DesktopOpen {
        id: ExecId,
    },
    DesktopFrame {
        id: ExecId,
        actions: Vec<serde_json::Value>,
    },
    VncOpen {
        id: ExecId,
    },
    VncWrite {
        id: ExecId,
        data: Vec<u8>,
    },
    VncClose {
        id: ExecId,
    },
    Cancel {
        id: ExecId,
    },
}

#[derive(Debug, Clone, Copy, Eq, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Stream {
    Stdout,
    Stderr,
}

#[derive(Debug, Clone, Eq, PartialEq, Serialize, Deserialize)]
#[serde(tag = "type", rename_all = "snake_case")]
pub enum Outcome {
    Exited { code: i32 },
    TimedOut,
    Cancelled,
    Failed { message: String },
}

#[derive(Debug, Serialize, Deserialize)]
#[serde(tag = "type", rename_all = "snake_case")]
pub enum Event {
    Ready {
        version: u32,
    },
    Output {
        id: ExecId,
        stream: Stream,
        data: Vec<u8>,
    },
    Reply {
        id: ExecId,
        #[serde(skip_serializing_if = "Option::is_none")]
        value: Option<serde_json::Value>,
        #[serde(skip_serializing_if = "Option::is_none")]
        error: Option<String>,
    },
    Finished {
        id: ExecId,
        outcome: Outcome,
        stdout_truncated: bool,
        stderr_truncated: bool,
        #[serde(default, skip_serializing_if = "std::ops::Not::not")]
        shell_closed: bool,
    },
}

pub fn read_frame<T: DeserializeOwned>(input: &mut impl BufRead) -> io::Result<Option<T>> {
    let mut frame = Vec::new();
    if input
        .take((MAX_FRAME_BYTES + 1) as u64)
        .read_until(b'\n', &mut frame)?
        == 0
    {
        return Ok(None);
    }
    if frame.len() > MAX_FRAME_BYTES || frame.last() != Some(&b'\n') {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            "invalid SDK frame length",
        ));
    }
    serde_json::from_slice(&frame)
        .map(Some)
        .map_err(io::Error::other)
}

pub fn write_frame(output: &mut impl Write, frame: &impl Serialize) -> io::Result<()> {
    let mut data = serde_json::to_vec(frame)?;
    if data.len() >= MAX_FRAME_BYTES {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "SDK frame is too large",
        ));
    }
    data.push(b'\n');
    output.write_all(&data)?;
    output.flush()
}
