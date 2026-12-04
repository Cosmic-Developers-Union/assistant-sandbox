// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use std::collections::HashMap;
use std::io::{self, BufWriter, Read, Write};
use std::net::Shutdown;
use std::os::fd::{AsRawFd, RawFd};
use std::os::unix::net::UnixStream;
use std::os::unix::process::{CommandExt, ExitStatusExt};
use std::process::{Child, Command, Stdio};
use std::sync::atomic::{AtomicBool, Ordering::Relaxed};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::{Duration, Instant};

use assistant_sandbox_protocol::{
    Event, ExecId, MAX_OUTPUT_BYTES, MAX_RUNNING, MAX_SCRIPT_BYTES, Outcome, Request, Stream,
    VERSION, read_frame, write_frame,
};

const CHUNK_BYTES: usize = 4096;

fn main() -> io::Result<()> {
    match std::env::args().nth(1).as_deref() {
        Some("--input") => receive_input(),
        Some("--apt") => apt::serve(),
        Some("--network") => network::serve(std::env::args().nth(2).as_deref()),
        Some("--share") => share_channel(std::env::args().nth(2).as_deref()),
        _ => serve_exec(),
    }
}

fn share_channel(token: Option<&str>) -> io::Result<()> {
    use std::{fs::OpenOptions, os::unix::net::UnixListener};
    let mut channel = OpenOptions::new()
        .read(true)
        .write(true)
        .open("/dev/assistant-share")?;
    if let Some(token) = token {
        channel.write_all(token.as_bytes())?;
    }
    let mut output = channel.try_clone()?;
    let listener = UnixListener::bind("/run/assistant-sandbox/workspace.9p")?;
    let (mut client, _) = listener.accept()?;
    let mut remote = client.try_clone()?;
    thread::spawn(move || {
        let _ = io::copy(&mut channel, &mut remote);
        let _ = remote.shutdown(Shutdown::Write);
    });
    io::copy(&mut client, &mut output)?;
    Ok(())
}

fn receive_input() -> io::Result<()> {
    let mut header = [0; 2];
    let mut data = [0; 8192];
    let mut input = io::stdin().lock();
    let mut output = io::stdout().lock();
    loop {
        input.read_exact(&mut header)?;
        let length = usize::from(u16::from_le_bytes(header));
        if length == 0 {
            return Ok(());
        }
        let chunk = data
            .get_mut(..length)
            .ok_or_else(|| io::Error::other("invalid console input frame"))?;
        input.read_exact(chunk)?;
        output.write_all(chunk)?;
        output.flush()?;
    }
}

fn serve_exec() -> io::Result<()> {
    let mut input = io::stdin().lock();
    let output = Mutex::new(BufWriter::new(io::stdout()));
    let active = Mutex::new(HashMap::<ExecId, Arc<AtomicBool>>::new());
    let mut shells = HashMap::<ExecId, shell::Queue>::new();
    let desktop = Mutex::new(None);
    let mut viewers = HashMap::<ExecId, UnixStream>::new();
    emit(&output, Event::Ready { version: VERSION })?;
    thread::scope(|scope| {
        let result = (|| {
            while let Some(request) = read_frame(&mut input)? {
                match request {
                    Request::Exec {
                        id,
                        script,
                        timeout_ms,
                        output_limit,
                    } => {
                        let active = &active;
                        let output = &output;
                        let mut jobs = active.lock().unwrap();
                        if jobs.contains_key(&id) {
                            return Err(io::Error::new(
                                io::ErrorKind::InvalidData,
                                "duplicate execution ID",
                            ));
                        }
                        let rejection = if jobs.len() >= MAX_RUNNING {
                            Some("guest command concurrency limit reached")
                        } else if script.len() > MAX_SCRIPT_BYTES || output_limit > MAX_OUTPUT_BYTES
                        {
                            Some("guest command exceeds script or output limit")
                        } else {
                            None
                        };
                        if let Some(message) = rejection {
                            emit(
                                output,
                                finished(
                                    id,
                                    Outcome::Failed {
                                        message: message.into(),
                                    },
                                ),
                            )?;
                            continue;
                        }
                        let cancelled = Arc::new(AtomicBool::new(false));
                        jobs.insert(id, Arc::clone(&cancelled));
                        scope.spawn(move || {
                            let event = run(
                                id,
                                &script,
                                timeout_ms,
                                output_limit,
                                &cancelled,
                                |stream, data| emit(output, Event::Output { id, stream, data }),
                            );
                            active.lock().unwrap().remove(&id);
                            let _ = emit(output, event);
                        });
                    }
                    Request::ShellOpen { id } => {
                        if shells.len() >= MAX_RUNNING {
                            reply(
                                &output,
                                id,
                                Err(io::Error::other("shell session limit reached")),
                            )?;
                            continue;
                        }
                        match shell::Shell::start() {
                            Ok(mut shell) => {
                                let (queue, tasks) = shell::Shell::queue();
                                let closing = Arc::clone(&queue.closing);
                                shells.insert(id, queue);
                                let output = &output;
                                let active = &active;
                                scope.spawn(move || {
                                    for job in tasks {
                                        let event = shell.run(&job, &closing, |stream, data| {
                                            emit(
                                                output,
                                                Event::Output {
                                                    id: job.id,
                                                    stream,
                                                    data,
                                                },
                                            )
                                        });
                                        active.lock().unwrap().remove(&job.id);
                                        let _ = emit(output, event);
                                    }
                                });
                                reply(&output, id, Ok(serde_json::json!({"session":id})))?;
                            }
                            Err(error) => reply(&output, id, Err(error))?,
                        }
                    }
                    Request::ShellRun {
                        id,
                        session,
                        script,
                        timeout_ms,
                        output_limit,
                    } => {
                        let mut jobs = active.lock().unwrap();
                        if jobs.contains_key(&id) {
                            return Err(io::Error::other("duplicate execution ID"));
                        }
                        let rejection = if jobs.len() >= MAX_RUNNING {
                            Some("guest command concurrency limit reached")
                        } else if script.len() > MAX_SCRIPT_BYTES || output_limit > MAX_OUTPUT_BYTES
                        {
                            Some("guest command exceeds script or output limit")
                        } else if !shells.contains_key(&session) {
                            Some("shell session is closed")
                        } else {
                            None
                        };
                        if let Some(message) = rejection {
                            emit(
                                &output,
                                finished(
                                    id,
                                    Outcome::Failed {
                                        message: message.into(),
                                    },
                                ),
                            )?;
                            continue;
                        }
                        let cancelled = Arc::new(AtomicBool::new(false));
                        jobs.insert(id, Arc::clone(&cancelled));
                        let invocation = shell::Invocation {
                            id,
                            script,
                            timeout_ms,
                            output_limit,
                            cancelled,
                        };
                        if shells[&session].sender.try_send(invocation).is_err() {
                            jobs.remove(&id);
                            emit(
                                &output,
                                finished(
                                    id,
                                    Outcome::Failed {
                                        message: "shell command queue is full".into(),
                                    },
                                ),
                            )?;
                        }
                    }
                    Request::ShellClose { id, session } => {
                        if let Some(queue) = shells.remove(&session) {
                            queue.closing.store(true, Relaxed);
                        }
                        reply(&output, id, Ok(serde_json::Value::Null))?;
                    }
                    Request::DesktopOpen { id } => {
                        let mut display = desktop.lock().unwrap();
                        let result = desktop_ready(&mut display).map(|_| serde_json::Value::Null);
                        reply(&output, id, result)?;
                    }
                    Request::DesktopFrame { id, actions } => {
                        let desktop = &desktop;
                        let output = &output;
                        scope.spawn(move || {
                            let mut display = desktop.lock().unwrap();
                            let result = desktop_ready(&mut display)
                                .and_then(|_| desktop::frame(actions))
                                .map(|png| serde_json::json!({"png":png}));
                            let _ = reply(output, id, result);
                        });
                    }
                    Request::VncOpen { id } => {
                        let stream = if viewers.len() >= MAX_RUNNING {
                            Err(io::Error::other("VNC connection limit reached"))
                        } else {
                            let mut display = desktop.lock().unwrap();
                            desktop_ready(&mut display)
                                .and_then(|_| UnixStream::connect(desktop::RFB_SOCKET))
                        };
                        match stream {
                            Ok(stream) => {
                                stream.set_write_timeout(Some(Duration::from_secs(5)))?;
                                let mut input = stream.try_clone()?;
                                viewers.insert(id, stream);
                                let output = &output;
                                scope.spawn(move || {
                                    let mut buffer = [0; CHUNK_BYTES];
                                    while let Ok(count) = input.read(&mut buffer) {
                                        if count == 0
                                            || emit(
                                                output,
                                                Event::Output {
                                                    id,
                                                    stream: Stream::Stdout,
                                                    data: buffer[..count].to_vec(),
                                                },
                                            )
                                            .is_err()
                                        {
                                            break;
                                        }
                                    }
                                    let _ = emit(output, finished(id, Outcome::Exited { code: 0 }));
                                });
                            }
                            Err(error) => emit(
                                &output,
                                finished(
                                    id,
                                    Outcome::Failed {
                                        message: error.to_string(),
                                    },
                                ),
                            )?,
                        }
                    }
                    Request::VncWrite { id, data } => {
                        if let Some(stream) = viewers.get_mut(&id)
                            && (data.len() > 8192 || stream.write_all(&data).is_err())
                        {
                            let _ = stream.shutdown(Shutdown::Both);
                        }
                    }
                    Request::VncClose { id } => {
                        if let Some(stream) = viewers.remove(&id) {
                            let _ = stream.shutdown(Shutdown::Both);
                        }
                    }
                    Request::Cancel { id } => {
                        if let Some(cancelled) = active.lock().unwrap().get(&id) {
                            cancelled.store(true, Relaxed);
                        }
                    }
                }
            }
            Ok(())
        })();
        for cancelled in active.lock().unwrap().values() {
            cancelled.store(true, Relaxed);
        }
        for (_, queue) in shells.drain() {
            queue.closing.store(true, Relaxed);
        }
        for (_, viewer) in viewers.drain() {
            let _ = viewer.shutdown(Shutdown::Both);
        }
        result
    })
}

fn emit(output: &Mutex<impl Write>, event: Event) -> io::Result<()> {
    write_frame(&mut *output.lock().unwrap(), &event)
}

fn finished(id: ExecId, outcome: Outcome) -> Event {
    Event::Finished {
        id,
        outcome,
        stdout_truncated: false,
        stderr_truncated: false,
        shell_closed: false,
    }
}

fn run(
    id: ExecId,
    script: &str,
    timeout_ms: Option<u64>,
    output_limit: usize,
    cancelled: &AtomicBool,
    mut send: impl FnMut(Stream, Vec<u8>) -> io::Result<()>,
) -> Event {
    let mut child = match Command::new("/bin/bash")
        .args(["--noprofile", "--norc", "-c", script])
        .process_group(0)
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
    {
        Ok(child) => child,
        Err(error) => {
            return finished(
                id,
                Outcome::Failed {
                    message: error.to_string(),
                },
            );
        }
    };
    let stdout = child.stdout.take().unwrap();
    let stderr = child.stderr.take().unwrap();
    let mut streams = [
        Pipe::new(stdout, Stream::Stdout, output_limit),
        Pipe::new(stderr, Stream::Stderr, output_limit),
    ];
    let started = Instant::now();
    let outcome = (|| {
        for pipe in &streams {
            set_nonblocking(pipe.fd())?;
        }
        loop {
            if exited(&child)? {
                return Ok(None);
            }
            if cancelled.load(Relaxed) {
                return Ok(Some(Outcome::Cancelled));
            }
            if timeout_ms.is_some_and(|ms| started.elapsed() >= Duration::from_millis(ms)) {
                return Ok(Some(Outcome::TimedOut));
            }
            let mut fds = streams.each_ref().map(|pipe| libc::pollfd {
                fd: pipe.fd(),
                events: libc::POLLIN,
                revents: 0,
            });
            // SAFETY: fds points to the initialized polling array for this call.
            let ready = unsafe { libc::poll(fds.as_mut_ptr(), fds.len() as libc::nfds_t, 10) };
            if ready < 0 && io::Error::last_os_error().kind() != io::ErrorKind::Interrupted {
                return Err(io::Error::last_os_error());
            }
            for (pipe, fd) in streams.iter_mut().zip(fds) {
                if fd.revents != 0 {
                    pipe.drain(4, &mut send)?;
                }
            }
        }
    })();
    // Keep the group leader unreaped until signalling its group so its PID cannot be recycled.
    // SAFETY: process_group(0) created the child's group with this ID.
    unsafe { libc::kill(-(child.id() as libc::pid_t), libc::SIGKILL) };
    let status = child.wait();
    let mut outcome = match (outcome, status) {
        (Ok(Some(outcome)), Ok(_)) => outcome,
        (Ok(None), Ok(status)) => Outcome::Exited {
            code: status
                .code()
                .unwrap_or_else(|| 128 + status.signal().unwrap_or(0)),
        },
        (Err(error), _) | (_, Err(error)) => Outcome::Failed {
            message: error.to_string(),
        },
    };
    if !matches!(outcome, Outcome::Failed { .. }) {
        for pipe in &mut streams {
            let chunks = pipe.remaining.div_ceil(CHUNK_BYTES) + 1;
            if let Err(error) = pipe.drain(chunks, &mut send) {
                outcome = Outcome::Failed {
                    message: error.to_string(),
                };
            }
        }
    }
    Event::Finished {
        id,
        outcome,
        stdout_truncated: streams[0].truncated,
        stderr_truncated: streams[1].truncated,
        shell_closed: false,
    }
}

fn desktop_ready(desktop: &mut Option<desktop::Desktop>) -> io::Result<()> {
    if desktop.is_none() {
        *desktop = Some(desktop::start()?);
    }
    Ok(())
}

fn reply(
    output: &Mutex<impl Write>,
    id: ExecId,
    result: io::Result<serde_json::Value>,
) -> io::Result<()> {
    let (value, error) = match result {
        Ok(value) => (Some(value), None),
        Err(error) => (None, Some(error.to_string())),
    };
    emit(output, Event::Reply { id, value, error })
}

fn exited(child: &Child) -> io::Result<bool> {
    // SAFETY: zero is a valid initial siginfo_t, and waitid writes to it before returning.
    let mut info: libc::siginfo_t = unsafe { std::mem::zeroed() };
    let result = unsafe {
        libc::waitid(
            libc::P_PID,
            child.id(),
            &mut info,
            libc::WEXITED | libc::WNOHANG | libc::WNOWAIT,
        )
    };
    if result < 0 {
        let error = io::Error::last_os_error();
        if error.kind() == io::ErrorKind::Interrupted {
            return Ok(false);
        }
        return Err(error);
    }
    // SAFETY: waitid with WEXITED returns child process information (or leaves it zero).
    Ok(unsafe { info.si_pid() } != 0)
}

fn set_nonblocking(fd: RawFd) -> io::Result<()> {
    // SAFETY: the descriptor is owned by the caller throughout this call.
    if unsafe { libc::fcntl(fd, libc::F_SETFL, libc::O_NONBLOCK) } == -1 {
        return Err(io::Error::last_os_error());
    }
    Ok(())
}

trait ProcessPipe: Read + AsRawFd + Send {}
impl<T: Read + AsRawFd + Send> ProcessPipe for T {}

struct Pipe {
    reader: Box<dyn ProcessPipe>,
    stream: Stream,
    remaining: usize,
    truncated: bool,
    eof: bool,
}

impl Pipe {
    fn new(reader: impl ProcessPipe + 'static, stream: Stream, remaining: usize) -> Self {
        Self {
            reader: Box::new(reader),
            stream,
            remaining,
            truncated: false,
            eof: false,
        }
    }

    fn fd(&self) -> RawFd {
        if self.eof {
            -1
        } else {
            self.reader.as_raw_fd()
        }
    }

    fn drain(
        &mut self,
        chunks: usize,
        send: &mut impl FnMut(Stream, Vec<u8>) -> io::Result<()>,
    ) -> io::Result<()> {
        if self.eof {
            return Ok(());
        }
        let mut buffer = [0; CHUNK_BYTES];
        for _ in 0..chunks {
            match self.reader.read(&mut buffer) {
                Ok(0) => {
                    self.eof = true;
                    break;
                }
                Ok(count) => {
                    let delivered = self.remaining.min(count);
                    self.truncated |= delivered < count;
                    self.remaining -= delivered;
                    if delivered != 0 {
                        send(self.stream, buffer[..delivered].to_vec())?;
                    }
                }
                Err(error) if error.kind() == io::ErrorKind::Interrupted => continue,
                Err(error) if error.kind() == io::ErrorKind::WouldBlock => break,
                Err(error) => return Err(error),
            }
        }
        Ok(())
    }
}
mod apt;
mod desktop;
mod network;
mod shell;
