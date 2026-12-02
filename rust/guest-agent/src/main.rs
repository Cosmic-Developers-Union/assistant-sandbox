use std::collections::HashMap;
use std::io::{self, BufWriter, Read, Write};
use std::os::fd::{AsRawFd, RawFd};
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
        Some("--work") => responses::serve(),
        Some("--desktop") => desktop::serve(),
        _ => serve_exec(),
    }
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
                                false,
                                |stream, data| emit(output, Event::Output { id, stream, data }),
                            );
                            active.lock().unwrap().remove(&id);
                            let _ = emit(output, event);
                        });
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
    }
}

fn run(
    id: ExecId,
    script: &str,
    timeout_ms: Option<u64>,
    output_limit: usize,
    cancelled: &AtomicBool,
    keep_background: bool,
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
    if !keep_background || !matches!(outcome, Ok(None)) {
        unsafe { libc::kill(-(child.id() as libc::pid_t), libc::SIGKILL) };
    }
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
    }
}

fn capture_shell(script: &str, timeout: Duration, limit: usize) -> (Outcome, Vec<u8>, Vec<u8>) {
    let (mut stdout, mut stderr) = (Vec::new(), Vec::new());
    let result = run(
        0,
        script,
        Some(timeout.as_millis() as u64),
        limit,
        &AtomicBool::new(false),
        true,
        |stream, data| {
            match stream {
                Stream::Stdout => stdout.extend(data),
                Stream::Stderr => stderr.extend(data),
            }
            Ok(())
        },
    );
    let Event::Finished { outcome, .. } = result else {
        unreachable!()
    };
    (outcome, stdout, stderr)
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

trait ProcessPipe: Read + AsRawFd {}
impl<T: Read + AsRawFd> ProcessPipe for T {}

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
#[path = "adapters/responses.rs"]
mod responses;
