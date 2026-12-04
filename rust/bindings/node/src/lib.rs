// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use std::{io, path::Path, sync::Arc, time::Duration};

use assistant_sandbox_core as core;
use napi::{Error, Result, bindgen_prelude::Buffer};
use napi_derive::napi;

const CONTROL_TIMEOUT: Duration = Duration::from_secs(30);

fn error(error: impl std::fmt::Display) -> Error {
    Error::from_reason(error.to_string())
}

async fn blocking<T: Send + 'static>(
    action: impl FnOnce() -> io::Result<T> + Send + 'static,
) -> Result<T> {
    tokio::task::spawn_blocking(action)
        .await
        .map_err(error)?
        .map_err(error)
}

fn options(timeout_ms: Option<u32>, output_limit: u32) -> core::ExecOptions {
    core::ExecOptions {
        timeout_ms: timeout_ms.map(u64::from),
        output_limit: output_limit as usize,
    }
}

#[napi]
pub async fn create(bundle: String, config: String) -> Result<Sandbox> {
    let launch = serde_json::from_str(&config).map_err(error)?;
    blocking(move || core::Sandbox::create(Path::new(&bundle), launch))
        .await
        .map(|sandbox| Sandbox(Arc::new(sandbox)))
}

#[napi(object)]
pub struct Completed {
    pub code: i32,
    pub stdout: Buffer,
    pub stderr: Buffer,
}

#[napi]
pub async fn run(bundle: String, config: String, input: Buffer) -> Result<Completed> {
    let launch = serde_json::from_str(&config).map_err(error)?;
    let input = input.to_vec();
    let result = blocking(move || core::capture(Path::new(&bundle), launch, &input)).await?;
    Ok(Completed {
        code: result.code,
        stdout: result.stdout.into(),
        stderr: result.stderr.into(),
    })
}

#[napi]
pub struct Sandbox(Arc<core::Sandbox>);

#[napi]
impl Sandbox {
    #[napi]
    pub async fn exec(
        &self,
        script: String,
        timeout_ms: Option<u32>,
        output_limit: u32,
    ) -> Result<Execution> {
        let sandbox = self.0.clone();
        blocking(move || sandbox.exec(script, options(timeout_ms, output_limit)))
            .await
            .map(Execution)
    }

    #[napi]
    pub async fn cancel(&self, id: i64) -> Result<()> {
        let sandbox = self.0.clone();
        blocking(move || sandbox.cancel(id.try_into().map_err(io::Error::other)?)).await
    }

    #[napi]
    pub async fn open_shell(&self) -> Result<ShellSession> {
        let sandbox = self.0.clone();
        blocking(move || sandbox.open_shell(CONTROL_TIMEOUT))
            .await
            .map(|shell| ShellSession(Arc::new(shell)))
    }

    #[napi]
    pub async fn desktop(&self) -> Result<Desktop> {
        let sandbox = self.0.clone();
        blocking(move || sandbox.desktop(CONTROL_TIMEOUT))
            .await
            .map(|desktop| Desktop(Arc::new(desktop)))
    }

    #[napi]
    pub async fn destroy(&self) -> Result<()> {
        let sandbox = self.0.clone();
        blocking(move || sandbox.destroy()).await
    }
}

#[napi]
pub struct ShellSession(Arc<core::ShellSession>);

#[napi]
impl ShellSession {
    #[napi(getter)]
    pub fn id(&self) -> i64 {
        self.0.id() as i64
    }

    #[napi]
    pub async fn run(
        &self,
        script: String,
        timeout_ms: Option<u32>,
        output_limit: u32,
    ) -> Result<Execution> {
        let shell = self.0.clone();
        blocking(move || shell.run(script, options(timeout_ms, output_limit)))
            .await
            .map(Execution)
    }

    #[napi]
    pub async fn interrupt(&self, id: i64) -> Result<()> {
        let shell = self.0.clone();
        blocking(move || shell.interrupt(id.try_into().map_err(io::Error::other)?)).await
    }

    #[napi]
    pub async fn close(&self) -> Result<()> {
        let shell = self.0.clone();
        blocking(move || shell.close(CONTROL_TIMEOUT)).await
    }
}

#[napi]
pub struct Execution(core::Execution);

#[napi(object)]
pub struct Outcome {
    pub kind: String,
    pub code: Option<i32>,
    pub message: Option<String>,
}

#[napi(object)]
pub struct Event {
    pub kind: String,
    pub stream: Option<String>,
    pub data: Option<Buffer>,
    pub outcome: Option<Outcome>,
    pub stdout_truncated: bool,
    pub stderr_truncated: bool,
    pub shell_closed: bool,
}

#[napi]
impl Execution {
    #[napi(getter)]
    pub fn id(&self) -> i64 {
        self.0.id() as i64
    }

    #[napi]
    pub async fn next(&self) -> Result<Event> {
        let execution = self.0.clone();
        let event = blocking(move || execution.next(None)).await?;
        match event {
            core::Event::Output { stream, data, .. } => Ok(Event {
                kind: "output".into(),
                stream: Some(
                    if stream == core::Stream::Stdout {
                        "stdout"
                    } else {
                        "stderr"
                    }
                    .into(),
                ),
                data: Some(data.into()),
                outcome: None,
                stdout_truncated: false,
                stderr_truncated: false,
                shell_closed: false,
            }),
            core::Event::Finished {
                outcome,
                stdout_truncated,
                stderr_truncated,
                shell_closed,
                ..
            } => {
                let (kind, code, message) = match outcome {
                    core::Outcome::Exited { code } => ("exited", Some(code), None),
                    core::Outcome::TimedOut => ("timed_out", None, None),
                    core::Outcome::Cancelled => ("cancelled", None, None),
                    core::Outcome::Failed { message } => ("failed", None, Some(message)),
                };
                Ok(Event {
                    kind: "finished".into(),
                    stream: None,
                    data: None,
                    outcome: Some(Outcome {
                        kind: kind.into(),
                        code,
                        message,
                    }),
                    stdout_truncated,
                    stderr_truncated,
                    shell_closed,
                })
            }
            _ => Err(error("unexpected sandbox execution event")),
        }
    }
}

#[napi]
pub struct Desktop(Arc<core::Desktop>);

#[napi]
impl Desktop {
    #[napi]
    pub async fn frame(&self, actions: String) -> Result<Buffer> {
        let actions = serde_json::from_str(&actions).map_err(error)?;
        let desktop = self.0.clone();
        blocking(move || desktop.frame(actions, CONTROL_TIMEOUT))
            .await
            .map(Into::into)
    }

    #[napi]
    pub async fn open_vnc(&self) -> Result<Vnc> {
        let desktop = self.0.clone();
        blocking(move || desktop.open_vnc())
            .await
            .map(|vnc| Vnc(Arc::new(vnc)))
    }

    #[napi]
    pub fn close(&self) {
        self.0.close();
    }
}

#[napi]
pub struct Vnc(Arc<core::Vnc>);

#[napi]
impl Vnc {
    #[napi]
    pub async fn read(&self, timeout_ms: Option<u32>) -> Result<Buffer> {
        let vnc = self.0.clone();
        blocking(move || {
            match vnc.read(Duration::from_millis(u64::from(
                timeout_ms.unwrap_or(30_000),
            ))) {
                Err(error) if error.kind() == io::ErrorKind::UnexpectedEof => Ok(Vec::new()),
                result => result,
            }
        })
        .await
        .map(Into::into)
    }

    #[napi]
    pub async fn write(&self, data: Buffer) -> Result<()> {
        let vnc = self.0.clone();
        let data = data.to_vec();
        blocking(move || vnc.write(&data)).await
    }

    #[napi]
    pub async fn close(&self) -> Result<()> {
        let vnc = self.0.clone();
        blocking(move || vnc.close()).await
    }
}
