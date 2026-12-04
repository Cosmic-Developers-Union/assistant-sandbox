// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use std::{
    io::{self, PipeReader, PipeWriter, Write},
    path::Path,
    sync::{
        Arc, Condvar, Mutex,
        atomic::{AtomicBool, Ordering::Relaxed},
    },
    thread,
    time::Duration,
};

use crate::{Assets, Launch, engine, prepare};

pub(crate) struct GuestIo {
    pub input: PipeReader,
    pub output: PipeWriter,
    pub diagnostics: PipeWriter,
    pub stop: Arc<AtomicBool>,
}

type Status = Result<i32, String>;

pub(crate) struct Runtime {
    input: Mutex<Option<PipeWriter>>,
    writing: Mutex<()>,
    stop: Arc<AtomicBool>,
    result: Mutex<Option<Status>>,
    finished: Condvar,
}

impl Runtime {
    pub(crate) fn start(
        bundle: &Path,
        mut launch: Launch,
    ) -> io::Result<(Arc<Self>, PipeReader, PipeReader)> {
        let memory = prepare(&mut launch)?;
        let assets = Assets::open(bundle)?;
        let scratch = tempfile::Builder::new()
            .prefix("assistant-runtime-")
            .tempdir()?;
        let (input, send) = io::pipe()?;
        let (receive, output) = io::pipe()?;
        let (diagnostic, diagnostics) = io::pipe()?;
        let runtime = Arc::new(Self {
            input: Mutex::new(Some(send)),
            writing: Mutex::new(()),
            stop: Arc::new(AtomicBool::new(false)),
            result: Mutex::new(None),
            finished: Condvar::new(),
        });
        let running = runtime.clone();
        thread::Builder::new()
            .name("sandbox-vm".into())
            .spawn(move || {
                let stop = running.stop.clone();
                let result = std::panic::catch_unwind(|| {
                    engine::run(
                        &assets,
                        &launch,
                        memory,
                        scratch.path(),
                        GuestIo {
                            input,
                            output,
                            diagnostics,
                            stop,
                        },
                    )
                })
                .map_or_else(
                    |_| Err("sandbox runtime panicked".into()),
                    |result| result.map_err(|error| error.to_string()),
                );
                drop(scratch);
                *running.result.lock().unwrap() = Some(result);
                running.finished.notify_all();
            })?;
        Ok((runtime, receive, diagnostic))
    }

    pub fn write(&self, bytes: &[u8]) -> io::Result<()> {
        let _writing = self.writing.lock().unwrap();
        let mut input = self
            .input
            .lock()
            .unwrap()
            .as_ref()
            .ok_or_else(|| io::Error::from(io::ErrorKind::BrokenPipe))?
            .try_clone()?;
        input.write_all(bytes)
    }

    pub fn close_input(&self) {
        self.input.lock().unwrap().take();
    }

    pub fn stop(&self) {
        self.stop.store(true, Relaxed);
    }

    pub fn wait(&self, timeout: Option<Duration>) -> io::Result<Option<i32>> {
        let result = self.result.lock().unwrap();
        let result = if let Some(timeout) = timeout {
            self.finished
                .wait_timeout_while(result, timeout, |result| result.is_none())
                .unwrap()
                .0
        } else {
            self.finished
                .wait_while(result, |result| result.is_none())
                .unwrap()
        };
        match result.as_ref() {
            None => Ok(None),
            Some(Ok(status)) => Ok(Some(*status)),
            Some(Err(error)) => Err(io::Error::other(error.clone())),
        }
    }
}

/// A single guest with byte streams for a command, script, or interactive terminal.
pub struct Console {
    runtime: Arc<Runtime>,
    output: Mutex<PipeReader>,
    diagnostics: Mutex<PipeReader>,
}

impl Console {
    pub fn start(bundle: &Path, launch: Launch) -> io::Result<Self> {
        let (runtime, output, diagnostics) = Runtime::start(bundle, launch)?;
        Ok(Self {
            runtime,
            output: Mutex::new(output),
            diagnostics: Mutex::new(diagnostics),
        })
    }

    pub fn read(&self, stream: u8, output: &mut [u8]) -> io::Result<usize> {
        use std::io::Read;
        match stream {
            1 => self.output.lock().unwrap().read(output),
            2 => self.diagnostics.lock().unwrap().read(output),
            _ => Err(crate::invalid("unknown console stream")),
        }
    }

    pub fn write(&self, data: &[u8]) -> io::Result<()> {
        self.runtime.write(data)
    }

    pub fn close_input(&self) {
        self.runtime.close_input();
    }

    pub fn stop(&self) {
        self.runtime.stop();
    }

    pub fn wait(&self, timeout: Option<Duration>) -> io::Result<Option<i32>> {
        self.runtime.wait(timeout)
    }
}

impl Drop for Console {
    fn drop(&mut self) {
        self.stop();
        self.close_input();
    }
}

/// Buffered result for language APIs that run one command at a time.
pub struct Completed {
    pub code: i32,
    pub stdout: Vec<u8>,
    pub stderr: Vec<u8>,
}

pub fn capture(bundle: &Path, launch: Launch, input: &[u8]) -> io::Result<Completed> {
    use std::io::Read;
    let command = launch.mode == crate::Mode::Command;
    let (runtime, stdout, stderr) = Runtime::start(bundle, launch)?;
    thread::scope(|scope| {
        let buffer = |mut stream: PipeReader| -> io::Result<Vec<u8>> {
            let mut output = Vec::new();
            stream.read_to_end(&mut output)?;
            Ok(output)
        };
        let diagnostic = scope.spawn(move || buffer(stderr));
        let send = scope.spawn(|| {
            if !command && !input.is_empty() {
                let _ = runtime.write(input);
            }
            runtime.close_input();
        });
        let output = buffer(stdout);
        send.join()
            .map_err(|_| io::Error::other("sandbox input stopped"))?;
        let stderr = diagnostic
            .join()
            .map_err(|_| io::Error::other("sandbox diagnostics stopped"))??;
        let code = runtime.wait(None)?.unwrap_or(1);
        Ok(Completed {
            code,
            stdout: output?,
            stderr,
        })
    })
}
