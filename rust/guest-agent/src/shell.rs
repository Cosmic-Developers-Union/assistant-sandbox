// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use std::{
    ffi::CString,
    fs::{self, File},
    io::{self, Read, Write},
    os::{
        fd::AsRawFd,
        unix::{
            ffi::OsStrExt,
            fs::OpenOptionsExt,
            net::UnixStream,
            process::{CommandExt, ExitStatusExt},
        },
    },
    path::Path,
    process::{Child, ChildStdin, Command, Stdio},
    sync::{
        Arc,
        atomic::{AtomicBool, Ordering::Relaxed},
        mpsc::{self, Receiver, SyncSender},
    },
    time::{Duration, Instant},
};

use assistant_sandbox_protocol::{Event, ExecId, MAX_RUNNING, Outcome, Stream};

const CONTROL_FD: libc::c_int = 253;
const INTERRUPT_GRACE: Duration = Duration::from_millis(500);

use crate::{CHUNK_BYTES, Pipe, exited, finished, set_nonblocking};

pub struct Invocation {
    pub id: ExecId,
    pub script: String,
    pub timeout_ms: Option<u64>,
    pub output_limit: usize,
    pub cancelled: Arc<AtomicBool>,
}

pub struct Queue {
    pub sender: SyncSender<Invocation>,
    pub closing: Arc<AtomicBool>,
}

pub struct Shell {
    child: Child,
    input: ChildStdin,
    status: UnixStream,
    directory: tempfile::TempDir,
    state: Vec<u8>,
}

impl Shell {
    pub fn start() -> io::Result<Self> {
        let directory = tempfile::Builder::new()
            .prefix("shell-")
            .tempdir_in("/run/assistant-sandbox")?;
        let (status, writer) = UnixStream::pair()?;
        let mut command = Command::new("/bin/bash");
        command
            .args(["--noprofile", "--norc", "-s"])
            .process_group(0)
            .stdin(Stdio::piped())
            .stdout(Stdio::null())
            .stderr(Stdio::null());
        unsafe {
            command.pre_exec(move || {
                let fd = writer.as_raw_fd();
                // A high descriptor is reserved for per-command completion, outside stdout and stderr.
                if libc::dup2(fd, CONTROL_FD) < 0 || libc::fcntl(CONTROL_FD, libc::F_SETFD, 0) < 0 {
                    return Err(io::Error::last_os_error());
                }
                Ok(())
            });
        }
        let mut child = command.spawn()?;
        let input = child.stdin.take().unwrap();
        let mut shell = Self {
            child,
            input,
            status,
            directory,
            state: Vec::new(),
        };
        writeln!(shell.input, "trap 'builtin return 130' INT")?;
        set_nonblocking(shell.status.as_raw_fd())?;
        Ok(shell)
    }

    pub fn queue() -> (Queue, Receiver<Invocation>) {
        let (sender, receiver) = mpsc::sync_channel(MAX_RUNNING);
        let closing = Arc::new(AtomicBool::new(false));
        (Queue { sender, closing }, receiver)
    }

    pub fn run(
        &mut self,
        job: &Invocation,
        closing: &AtomicBool,
        mut send: impl FnMut(Stream, Vec<u8>) -> io::Result<()>,
    ) -> Event {
        if job.cancelled.load(Relaxed) || closing.load(Relaxed) {
            return finished(job.id, Outcome::Cancelled);
        }
        let result = self.execute(job, closing, &mut send);
        if result.is_err() {
            self.kill();
        }
        let (outcome, stdout_truncated, stderr_truncated) = result.unwrap_or_else(|error| {
            (
                Outcome::Failed {
                    message: error.to_string(),
                },
                false,
                false,
            )
        });
        Event::Finished {
            id: job.id,
            outcome,
            stdout_truncated,
            stderr_truncated,
            shell_closed: self.child.try_wait().is_ok_and(|status| status.is_some()),
        }
    }

    fn execute(
        &mut self,
        job: &Invocation,
        closing: &AtomicBool,
        send: &mut impl FnMut(Stream, Vec<u8>) -> io::Result<()>,
    ) -> io::Result<(Outcome, bool, bool)> {
        if self.child.try_wait()?.is_some() {
            return Err(io::Error::other("shell session has exited"));
        }
        let scratch = tempfile::tempdir_in(self.directory.path())?;
        let script = scratch.path().join("command");
        let stdout = scratch.path().join("stdout");
        let stderr = scratch.path().join("stderr");
        fs::write(&script, &job.script)?;
        let mut output = [
            Pipe::new(fifo(&stdout)?, Stream::Stdout, job.output_limit),
            Pipe::new(fifo(&stderr)?, Stream::Stderr, job.output_limit),
        ];
        writeln!(
            self.input,
            r#"\builtin source '{}' </dev/null >'{}' 2>'{}'; \builtin printf '%s\n' "$?" >&{CONTROL_FD}"#,
            script.display(),
            stdout.display(),
            stderr.display(),
        )?;
        let start = Instant::now();
        let mut interrupt: Option<(Instant, Outcome)> = None;
        let outcome = loop {
            let mut message = [0; 32];
            match self.status.read(&mut message) {
                Ok(0) => {
                    if exited(&self.child)? {
                        let status = self.reap()?;
                        break Outcome::Exited {
                            code: status
                                .code()
                                .unwrap_or_else(|| 128 + status.signal().unwrap_or(0)),
                        };
                    }
                }
                Ok(count) => {
                    self.state.extend_from_slice(&message[..count]);
                    if let Some(line) = self.state.strip_suffix(b"\n") {
                        let code = std::str::from_utf8(line)
                            .ok()
                            .and_then(|line| line.parse::<i32>().ok())
                            .ok_or_else(|| io::Error::other("invalid shell completion message"))?;
                        self.state.clear();
                        break Outcome::Exited { code };
                    }
                    if self.state.len() >= 32 {
                        return Err(io::Error::other("shell completion message is too long"));
                    }
                }
                Err(error)
                    if matches!(
                        error.kind(),
                        io::ErrorKind::WouldBlock | io::ErrorKind::Interrupted
                    ) => {}
                Err(error) => return Err(error),
            }
            if exited(&self.child)? {
                let status = self.reap()?;
                break Outcome::Exited {
                    code: status
                        .code()
                        .unwrap_or_else(|| 128 + status.signal().unwrap_or(0)),
                };
            }
            let outcome = if job.cancelled.load(Relaxed) || closing.load(Relaxed) {
                Some(Outcome::Cancelled)
            } else if job
                .timeout_ms
                .is_some_and(|ms| start.elapsed() >= Duration::from_millis(ms))
            {
                Some(Outcome::TimedOut)
            } else {
                None
            };
            if let Some((at, _)) = &interrupt {
                if at.elapsed() >= INTERRUPT_GRACE || closing.load(Relaxed) {
                    self.kill();
                    break Outcome::Cancelled;
                }
            } else if let Some(outcome) = outcome {
                if closing.load(Relaxed) {
                    self.kill();
                    break outcome;
                }
                self.signal_group(libc::SIGINT);
                interrupt = Some((Instant::now(), outcome));
            }
            let mut fds = [
                libc::pollfd {
                    fd: self.status.as_raw_fd(),
                    events: libc::POLLIN,
                    revents: 0,
                },
                libc::pollfd {
                    fd: output[0].fd(),
                    events: libc::POLLIN,
                    revents: 0,
                },
                libc::pollfd {
                    fd: output[1].fd(),
                    events: libc::POLLIN,
                    revents: 0,
                },
            ];
            let ready = unsafe { libc::poll(fds.as_mut_ptr(), fds.len() as _, 20) };
            if ready < 0 && io::Error::last_os_error().kind() != io::ErrorKind::Interrupted {
                return Err(io::Error::last_os_error());
            }
            for (pipe, poll) in output.iter_mut().zip(&fds[1..]) {
                if poll.revents != 0 {
                    pipe.drain(4, send)?;
                }
            }
        };
        for pipe in &mut output {
            pipe.drain(pipe.remaining.div_ceil(CHUNK_BYTES) + 1, send)?;
        }
        Ok((
            interrupt.map_or(outcome, |(_, outcome)| outcome),
            output[0].truncated,
            output[1].truncated,
        ))
    }

    fn signal_group(&self, signal: libc::c_int) {
        unsafe { libc::kill(-(self.child.id() as libc::pid_t), signal) };
    }

    fn reap(&mut self) -> io::Result<std::process::ExitStatus> {
        self.signal_group(libc::SIGKILL);
        self.child.wait()
    }

    fn kill(&mut self) {
        if matches!(self.child.try_wait(), Ok(None)) {
            let _ = self.reap();
        }
    }
}

impl Drop for Shell {
    fn drop(&mut self) {
        self.kill();
    }
}

fn fifo(path: &Path) -> io::Result<File> {
    let name = CString::new(path.as_os_str().as_bytes())
        .map_err(|_| io::Error::new(io::ErrorKind::InvalidInput, "invalid shell output path"))?;
    // Reading and writing the FIFO here keeps the Bash redirection from blocking
    // at open. Each run gets new FIFOs so delayed output cannot reach a later run.
    if unsafe { libc::mkfifo(name.as_ptr(), 0o600) } < 0 {
        return Err(io::Error::last_os_error());
    }
    File::options()
        .read(true)
        .write(true)
        .custom_flags(libc::O_NONBLOCK)
        .open(path)
}
