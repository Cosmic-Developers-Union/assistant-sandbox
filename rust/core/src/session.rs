// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use std::{
    collections::{HashMap, VecDeque},
    io::{self, BufReader, PipeReader},
    path::Path,
    sync::{
        Arc, Condvar, Mutex, Weak,
        atomic::{AtomicBool, Ordering::Relaxed},
    },
    thread,
    time::Duration,
};

use assistant_sandbox_protocol::{self as protocol, Event, ExecId, Launch, Mode, Outcome, Request};
use serde_json::Value;

use crate::{invalid, runtime::Runtime};

pub struct ExecOptions {
    pub timeout_ms: Option<u64>,
    pub output_limit: usize,
}

impl Default for ExecOptions {
    fn default() -> Self {
        Self {
            timeout_ms: None,
            output_limit: 64 << 10,
        }
    }
}

#[derive(Clone)]
pub struct Execution {
    id: ExecId,
    mailbox: Arc<Mailbox>,
}

#[derive(Default)]
struct Mailbox {
    queue: Mutex<Queue>,
    changed: Condvar,
}

#[derive(Default)]
struct Queue {
    events: VecDeque<Event>,
    finished: bool,
}

impl Execution {
    pub fn id(&self) -> ExecId {
        self.id
    }

    pub fn next(&self, timeout: Option<Duration>) -> io::Result<Event> {
        let queue = self.mailbox.queue.lock().unwrap();
        let pending = |queue: &mut Queue| queue.events.is_empty() && !queue.finished;
        let mut queue = if let Some(timeout) = timeout {
            self.mailbox
                .changed
                .wait_timeout_while(queue, timeout, pending)
                .unwrap()
                .0
        } else {
            self.mailbox.changed.wait_while(queue, pending).unwrap()
        };
        queue.events.pop_front().ok_or_else(|| {
            if queue.finished {
                io::ErrorKind::UnexpectedEof.into()
            } else {
                io::ErrorKind::TimedOut.into()
            }
        })
    }

    fn push(&self, event: Event, finished: bool) {
        let mut queue = self.mailbox.queue.lock().unwrap();
        queue.events.push_back(event);
        queue.finished = finished;
        self.mailbox.changed.notify_all();
    }

    fn fail(&self, error: &str) {
        self.push(
            Event::Finished {
                id: self.id,
                outcome: Outcome::Failed {
                    message: error.into(),
                },
                stdout_truncated: false,
                stderr_truncated: false,
                shell_closed: false,
            },
            true,
        );
    }
}

struct Pending {
    execution: Execution,
    command: bool,
}

#[derive(Default)]
struct State {
    next: ExecId,
    ready: bool,
    closed: Option<String>,
    pending: HashMap<ExecId, Pending>,
}

struct Guest {
    runtime: Arc<Runtime>,
    state: Mutex<State>,
    changed: Condvar,
}

impl Guest {
    fn send(&self, request: Request) -> io::Result<()> {
        let mut encoded = Vec::new();
        protocol::write_frame(&mut encoded, &request)?;
        self.runtime.write(&encoded)
    }

    fn submit(
        &self,
        command: bool,
        request: impl FnOnce(ExecId) -> Request,
    ) -> io::Result<Execution> {
        let execution = {
            let mut state = self.state.lock().unwrap();
            if let Some(error) = &state.closed {
                return Err(io::Error::other(error.clone()));
            }
            if !state.ready {
                return Err(io::Error::other("sandbox is still starting"));
            }
            if command
                && state
                    .pending
                    .values()
                    .filter(|pending| pending.command)
                    .count()
                    >= protocol::MAX_RUNNING
            {
                return Err(io::Error::other(
                    "sandbox command concurrency limit reached",
                ));
            }
            state.next += 1;
            let execution = Execution {
                id: state.next,
                mailbox: Arc::default(),
            };
            state.pending.insert(
                execution.id,
                Pending {
                    execution: execution.clone(),
                    command,
                },
            );
            execution
        };
        if let Err(error) = self.send(request(execution.id)) {
            self.forget(execution.id);
            return Err(error);
        }
        Ok(execution)
    }

    fn forget(&self, id: ExecId) {
        self.state.lock().unwrap().pending.remove(&id);
    }

    fn call(
        &self,
        timeout: Duration,
        request: impl FnOnce(ExecId) -> Request,
    ) -> io::Result<(ExecId, Value)> {
        let call = self.submit(false, request)?;
        let event = call.next(Some(timeout));
        self.forget(call.id);
        match event? {
            Event::Reply {
                error: Some(error), ..
            }
            | Event::Finished {
                outcome: Outcome::Failed { message: error },
                ..
            } => Err(io::Error::other(error)),
            Event::Reply { value, .. } => Ok((call.id, value.unwrap_or(Value::Null))),
            _ => Err(io::ErrorKind::UnexpectedEof.into()),
        }
    }

    fn execute(
        &self,
        session: Option<ExecId>,
        script: String,
        options: ExecOptions,
    ) -> io::Result<Execution> {
        if script.len() > protocol::MAX_SCRIPT_BYTES
            || script.contains('\0')
            || options.output_limit > protocol::MAX_OUTPUT_BYTES
            || options.timeout_ms == Some(0)
        {
            return Err(invalid("invalid script, output limit or timeout"));
        }
        let ExecOptions {
            timeout_ms,
            output_limit,
        } = options;
        self.submit(true, |id| match session {
            None => Request::Exec {
                id,
                script,
                timeout_ms,
                output_limit,
            },
            Some(session) => Request::ShellRun {
                id,
                session,
                script,
                timeout_ms,
                output_limit,
            },
        })
    }
}

impl Drop for Guest {
    fn drop(&mut self) {
        self.runtime.stop();
        self.runtime.close_input();
    }
}

pub struct Sandbox {
    guest: Arc<Guest>,
    diagnostics: Mutex<Option<PipeReader>>,
}

impl Sandbox {
    pub fn start(bundle: &Path, mut launch: Launch) -> io::Result<Self> {
        launch.mode = Mode::Exec;
        let (runtime, output, diagnostics) = Runtime::start(bundle, launch)?;
        let guest = Arc::new(Guest {
            runtime,
            state: Mutex::default(),
            changed: Condvar::new(),
        });
        let owner = Arc::downgrade(&guest);
        thread::Builder::new()
            .name("sandbox-events".into())
            .spawn(move || receive(owner, output))?;
        Ok(Self {
            guest,
            diagnostics: Mutex::new(Some(diagnostics)),
        })
    }

    pub fn create(bundle: &Path, launch: Launch) -> io::Result<Self> {
        let timeout = if cfg!(windows) || launch.engine == "qemu" {
            60
        } else {
            12
        };
        let sandbox = Self::start(bundle, launch)?;
        if let Some(mut diagnostics) = sandbox.take_diagnostics() {
            thread::Builder::new()
                .name("sandbox-diagnostics".into())
                .spawn(move || {
                    let _ = io::copy(&mut diagnostics, &mut io::stderr());
                })?;
        }
        if sandbox.ready(Duration::from_secs(timeout))? {
            Ok(sandbox)
        } else {
            sandbox.stop();
            let _ = sandbox.destroy();
            Err(io::Error::new(
                io::ErrorKind::TimedOut,
                "sandbox did not become ready",
            ))
        }
    }

    pub fn take_diagnostics(&self) -> Option<PipeReader> {
        self.diagnostics.lock().unwrap().take()
    }

    pub fn ready(&self, timeout: Duration) -> io::Result<bool> {
        let state = self.guest.state.lock().unwrap();
        let state = self
            .guest
            .changed
            .wait_timeout_while(state, timeout, |state| {
                !state.ready && state.closed.is_none()
            })
            .unwrap()
            .0;
        if let Some(error) = &state.closed {
            return Err(io::Error::other(error.clone()));
        }
        Ok(state.ready)
    }

    pub fn exec(&self, script: String, options: ExecOptions) -> io::Result<Execution> {
        self.guest.execute(None, script, options)
    }

    pub fn cancel(&self, id: ExecId) -> io::Result<()> {
        self.guest.send(Request::Cancel { id })
    }

    pub fn open_shell(&self, timeout: Duration) -> io::Result<ShellSession> {
        let mut session = 0;
        let result = self.guest.call(timeout, |id| {
            session = id;
            Request::ShellOpen { id }
        });
        if let Err(error) = result {
            if session != 0 && error.kind() == io::ErrorKind::TimedOut {
                let _ = self.guest.send(Request::ShellClose { id: 0, session });
            }
            return Err(error);
        }
        Ok(ShellSession {
            guest: self.guest.clone(),
            id: session,
            closed: AtomicBool::new(false),
        })
    }

    pub fn desktop(&self, timeout: Duration) -> io::Result<Desktop> {
        self.guest.call(timeout, |id| Request::DesktopOpen { id })?;
        Ok(Desktop {
            guest: self.guest.clone(),
            closed: AtomicBool::new(false),
        })
    }

    pub fn destroy(&self) -> io::Result<()> {
        self.guest.runtime.close_input();
        if self
            .guest
            .runtime
            .wait(Some(Duration::from_secs(6)))?
            .is_none()
        {
            self.guest.runtime.stop();
            if self
                .guest
                .runtime
                .wait(Some(Duration::from_secs(10)))?
                .is_none()
            {
                return Err(io::Error::other("sandbox did not shut down"));
            }
        }
        Ok(())
    }

    pub fn stop(&self) {
        self.guest.runtime.stop();
    }
}

fn receive(owner: Weak<Guest>, output: PipeReader) {
    let mut output = BufReader::new(output);
    let result = receive_events(&owner, &mut output);
    drop(output);
    if let Some(guest) = owner.upgrade() {
        guest.runtime.close_input();
        let wait = guest.runtime.wait(None);
        let message = wait.err().or_else(|| result.err()).map_or_else(
            || "sandbox event stream closed".into(),
            |error| error.to_string(),
        );
        let mut state = guest.state.lock().unwrap();
        state.closed = Some(message.clone());
        for (_, pending) in state.pending.drain() {
            pending.execution.fail(&message);
        }
        guest.changed.notify_all();
    }
}

fn receive_events(owner: &Weak<Guest>, output: &mut BufReader<PipeReader>) -> io::Result<()> {
    if !matches!(
        protocol::read_frame(output)?,
        Some(Event::Ready {
            version: protocol::VERSION
        })
    ) {
        return Err(io::Error::other(
            "sandbox guest protocol did not become ready",
        ));
    }
    if let Some(guest) = owner.upgrade() {
        guest.state.lock().unwrap().ready = true;
        guest.changed.notify_all();
    }
    while let Some(event) = protocol::read_frame(output)? {
        let (id, finished) = match &event {
            Event::Output { id, .. } => (*id, false),
            Event::Finished { id, .. } | Event::Reply { id, .. } => (*id, true),
            _ => return Err(io::Error::other("unexpected guest protocol event")),
        };
        let Some(guest) = owner.upgrade() else { break };
        let mut state = guest.state.lock().unwrap();
        if let Some(pending) = state.pending.get(&id) {
            pending.execution.push(event, finished);
        }
        if finished {
            state.pending.remove(&id);
        }
    }
    Ok(())
}

pub struct ShellSession {
    guest: Arc<Guest>,
    id: ExecId,
    closed: AtomicBool,
}

impl ShellSession {
    pub fn id(&self) -> ExecId {
        self.id
    }

    pub fn run(&self, script: String, options: ExecOptions) -> io::Result<Execution> {
        if self.closed.load(Relaxed) {
            return Err(io::Error::other("shell session is closed"));
        }
        self.guest.execute(Some(self.id), script, options)
    }

    pub fn interrupt(&self, id: ExecId) -> io::Result<()> {
        self.guest.send(Request::Cancel { id })
    }

    pub fn close(&self, timeout: Duration) -> io::Result<()> {
        if !self.closed.swap(true, Relaxed) {
            self.guest.call(timeout, |id| Request::ShellClose {
                id,
                session: self.id,
            })?;
        }
        Ok(())
    }
}

impl Drop for ShellSession {
    fn drop(&mut self) {
        if !self.closed.swap(true, Relaxed) {
            let _ = self.guest.send(Request::ShellClose {
                id: 0,
                session: self.id,
            });
        }
    }
}

pub struct Desktop {
    guest: Arc<Guest>,
    closed: AtomicBool,
}

impl Desktop {
    fn check_open(&self) -> io::Result<()> {
        if self.closed.load(Relaxed) {
            return Err(io::Error::other("desktop is closed"));
        }
        Ok(())
    }

    pub fn frame(&self, actions: Vec<Value>, timeout: Duration) -> io::Result<Vec<u8>> {
        self.check_open()?;
        let (_, value) = self
            .guest
            .call(timeout, |id| Request::DesktopFrame { id, actions })?;
        let png = value["png"]
            .as_str()
            .ok_or_else(|| invalid("missing desktop frame"))?;
        use base64::{Engine, engine::general_purpose::STANDARD};
        STANDARD.decode(png).map_err(io::Error::other)
    }

    pub fn open_vnc(&self) -> io::Result<Vnc> {
        self.check_open()?;
        let execution = self.guest.submit(false, |id| Request::VncOpen { id })?;
        Ok(Vnc {
            guest: self.guest.clone(),
            execution,
            closed: AtomicBool::new(false),
        })
    }

    pub fn close(&self) {
        self.closed.store(true, Relaxed);
    }
}

pub struct Vnc {
    guest: Arc<Guest>,
    execution: Execution,
    closed: AtomicBool,
}

impl Vnc {
    pub fn read(&self, timeout: Duration) -> io::Result<Vec<u8>> {
        match self.execution.next(Some(timeout))? {
            Event::Output { data, .. } => Ok(data),
            Event::Finished {
                outcome: Outcome::Failed { message },
                ..
            } => Err(io::Error::other(message)),
            _ => Err(io::ErrorKind::UnexpectedEof.into()),
        }
    }

    pub fn write(&self, data: &[u8]) -> io::Result<()> {
        if self.closed.load(Relaxed) {
            return Err(io::ErrorKind::BrokenPipe.into());
        }
        for chunk in data.chunks(8192) {
            self.guest.send(Request::VncWrite {
                id: self.execution.id,
                data: chunk.to_vec(),
            })?;
        }
        Ok(())
    }

    pub fn close(&self) -> io::Result<()> {
        if !self.closed.swap(true, Relaxed) {
            self.guest.forget(self.execution.id);
            self.execution.fail("VNC connection closed");
            self.guest.send(Request::VncClose {
                id: self.execution.id,
            })?;
        }
        Ok(())
    }
}

impl Drop for Vnc {
    fn drop(&mut self) {
        let _ = self.close();
    }
}
