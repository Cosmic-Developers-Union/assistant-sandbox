// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//! C ABI for the in-process Go bindings. Handles and buffers are owned by Rust.
#![allow(clippy::missing_safety_doc)]

use std::{
    ffi::{CStr, c_char, c_int},
    io::{self, PipeReader, Read},
    path::Path,
    ptr, slice,
    time::Duration,
};

use assistant_sandbox_core::{
    Console, Desktop, Event, ExecOptions, Execution, Launch, Outcome, Sandbox, ShellSession,
    Stream, Vnc,
};

#[repr(C)]
pub struct Bytes {
    data: *mut u8,
    len: usize,
}

impl From<Vec<u8>> for Bytes {
    fn from(value: Vec<u8>) -> Self {
        let mut value = value.into_boxed_slice();
        let bytes = Self {
            data: value.as_mut_ptr(),
            len: value.len(),
        };
        std::mem::forget(value);
        bytes
    }
}

#[repr(C)]
pub struct Error {
    status: c_int,
    message: Bytes,
}

fn result(value: io::Result<()>) -> Error {
    match value {
        Ok(()) => Error {
            status: 0,
            message: Bytes {
                data: ptr::null_mut(),
                len: 0,
            },
        },
        Err(error) => {
            let status = match error.kind() {
                io::ErrorKind::TimedOut => 2,
                io::ErrorKind::UnexpectedEof => 3,
                _ => 1,
            };
            Error {
                status,
                message: error.to_string().into_bytes().into(),
            }
        }
    }
}

unsafe fn string<'a>(value: *const c_char) -> io::Result<&'a str> {
    unsafe { CStr::from_ptr(value) }
        .to_str()
        .map_err(io::Error::other)
}

unsafe fn launch(bundle: *const c_char, config: *const c_char) -> io::Result<(String, Launch)> {
    Ok((
        unsafe { string(bundle)? }.into(),
        serde_json::from_str(unsafe { string(config)? })?,
    ))
}

unsafe fn handle<T>(output: *mut *mut T, value: io::Result<T>) -> Error {
    result(value.map(|value| unsafe { output.write(Box::into_raw(Box::new(value))) }))
}

fn options(timeout: u64, limit: usize) -> ExecOptions {
    ExecOptions {
        timeout_ms: (timeout != 0).then_some(timeout),
        output_limit: limit,
    }
}

unsafe fn input<'a>(data: *const u8, size: usize) -> &'a [u8] {
    if size == 0 {
        &[]
    } else {
        unsafe { slice::from_raw_parts(data, size) }
    }
}

unsafe fn output<'a>(data: *mut u8, size: usize) -> &'a mut [u8] {
    if size == 0 {
        &mut []
    } else {
        unsafe { slice::from_raw_parts_mut(data, size) }
    }
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn asb_free_bytes(bytes: Bytes) {
    if !bytes.data.is_null() {
        drop(unsafe { Box::from_raw(ptr::slice_from_raw_parts_mut(bytes.data, bytes.len)) });
    }
}

macro_rules! free {
    ($name:ident, $kind:ty) => {
        #[unsafe(no_mangle)]
        pub unsafe extern "C" fn $name(value: *mut $kind) {
            if !value.is_null() {
                drop(unsafe { Box::from_raw(value) });
            }
        }
    };
}

free!(asb_free_console, Console);
free!(asb_free_sandbox, Sandbox);
free!(asb_free_diagnostics, PipeReader);
free!(asb_free_shell, ShellSession);
free!(asb_free_execution, Execution);
free!(asb_free_desktop, Desktop);
free!(asb_free_vnc, Vnc);

#[unsafe(no_mangle)]
pub unsafe extern "C" fn asb_prepare_qemu(bundle: *const c_char, engine: *const c_char) -> Error {
    let prepare = || {
        let bundle = unsafe { string(bundle)? };
        let engine = unsafe { string(engine)? };
        assistant_sandbox_core::prepare_qemu_assets(
            (!bundle.is_empty()).then(|| Path::new(bundle)),
            (!engine.is_empty()).then(|| Path::new(engine)),
        )
    };
    result(prepare())
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn asb_console_start(
    bundle: *const c_char,
    config: *const c_char,
    out: *mut *mut Console,
) -> Error {
    let start = unsafe { launch(bundle, config) }
        .and_then(|(bundle, config)| Console::start(Path::new(&bundle), config));
    unsafe { handle(out, start) }
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn asb_console_read(
    console: &Console,
    stream: u8,
    data: *mut u8,
    size: usize,
    count: &mut usize,
) -> Error {
    result(
        console
            .read(stream, unsafe { output(data, size) })
            .map(|length| *count = length),
    )
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn asb_console_write(
    console: &Console,
    data: *const u8,
    size: usize,
) -> Error {
    result(console.write(unsafe { input(data, size) }))
}

#[unsafe(no_mangle)]
pub extern "C" fn asb_console_wait(console: &Console, code: &mut c_int) -> Error {
    result(console.wait(None).map(|status| *code = status.unwrap_or(1)))
}

#[unsafe(no_mangle)]
pub extern "C" fn asb_console_eof(console: &Console) {
    console.close_input();
}
#[unsafe(no_mangle)]
pub extern "C" fn asb_console_stop(console: &Console) {
    console.stop();
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn asb_sandbox_start(
    bundle: *const c_char,
    config: *const c_char,
    out: *mut *mut Sandbox,
) -> Error {
    let start = unsafe { launch(bundle, config) }
        .and_then(|(bundle, config)| Sandbox::start(Path::new(&bundle), config));
    unsafe { handle(out, start) }
}

#[unsafe(no_mangle)]
pub extern "C" fn asb_sandbox_ready(sandbox: &Sandbox, timeout: u64) -> Error {
    result(
        sandbox
            .ready(Duration::from_millis(timeout))
            .and_then(|ready| {
                if ready {
                    Ok(())
                } else {
                    Err(io::ErrorKind::TimedOut.into())
                }
            }),
    )
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn asb_sandbox_diagnostics(
    sandbox: &Sandbox,
    out: *mut *mut PipeReader,
) -> Error {
    unsafe {
        handle(
            out,
            sandbox
                .take_diagnostics()
                .ok_or_else(|| io::Error::other("sandbox diagnostics already taken")),
        )
    }
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn asb_diagnostics_read(
    reader: &mut PipeReader,
    data: *mut u8,
    size: usize,
    count: &mut usize,
) -> Error {
    result(
        reader
            .read(unsafe { output(data, size) })
            .map(|length| *count = length),
    )
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn asb_sandbox_exec(
    sandbox: &Sandbox,
    script: *const c_char,
    timeout: u64,
    limit: usize,
    out: *mut *mut Execution,
) -> Error {
    let execution = unsafe { string(script) }
        .and_then(|script| sandbox.exec(script.into(), options(timeout, limit)));
    unsafe { handle(out, execution) }
}

#[unsafe(no_mangle)]
pub extern "C" fn asb_sandbox_cancel(sandbox: &Sandbox, id: u64) -> Error {
    result(sandbox.cancel(id))
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn asb_sandbox_open_shell(
    sandbox: &Sandbox,
    timeout: u64,
    out: *mut *mut ShellSession,
) -> Error {
    unsafe { handle(out, sandbox.open_shell(Duration::from_millis(timeout))) }
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn asb_sandbox_desktop(
    sandbox: &Sandbox,
    timeout: u64,
    out: *mut *mut Desktop,
) -> Error {
    unsafe { handle(out, sandbox.desktop(Duration::from_millis(timeout))) }
}

#[unsafe(no_mangle)]
pub extern "C" fn asb_sandbox_destroy(sandbox: &Sandbox) -> Error {
    result(sandbox.destroy())
}
#[unsafe(no_mangle)]
pub extern "C" fn asb_sandbox_stop(sandbox: &Sandbox) {
    sandbox.stop();
}

#[unsafe(no_mangle)]
pub extern "C" fn asb_shell_id(shell: &ShellSession) -> u64 {
    shell.id()
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn asb_shell_run(
    shell: &ShellSession,
    script: *const c_char,
    timeout: u64,
    limit: usize,
    out: *mut *mut Execution,
) -> Error {
    let execution = unsafe { string(script) }
        .and_then(|script| shell.run(script.into(), options(timeout, limit)));
    unsafe { handle(out, execution) }
}

#[unsafe(no_mangle)]
pub extern "C" fn asb_shell_interrupt(shell: &ShellSession, id: u64) -> Error {
    result(shell.interrupt(id))
}

#[unsafe(no_mangle)]
pub extern "C" fn asb_shell_close(shell: &ShellSession, timeout: u64) -> Error {
    result(shell.close(Duration::from_millis(timeout)))
}

#[unsafe(no_mangle)]
pub extern "C" fn asb_execution_id(execution: &Execution) -> u64 {
    execution.id()
}

#[repr(C)]
pub struct AsbEvent {
    kind: c_int,
    stream: c_int,
    outcome: c_int,
    code: c_int,
    stdout_truncated: u8,
    stderr_truncated: u8,
    shell_closed: u8,
    data: Bytes,
}

#[unsafe(no_mangle)]
pub extern "C" fn asb_execution_next(
    execution: &Execution,
    timeout: u64,
    output: &mut AsbEvent,
) -> Error {
    result(
        execution
            .next(Some(Duration::from_millis(timeout)))
            .and_then(|event| {
                let event = match event {
                    Event::Output { stream, data, .. } => AsbEvent {
                        kind: 1,
                        stream: if stream == Stream::Stdout { 1 } else { 2 },
                        outcome: 0,
                        code: 0,
                        stdout_truncated: 0,
                        stderr_truncated: 0,
                        shell_closed: 0,
                        data: data.into(),
                    },
                    Event::Finished {
                        outcome,
                        stdout_truncated,
                        stderr_truncated,
                        shell_closed,
                        ..
                    } => {
                        let (outcome, code, data) = match outcome {
                            Outcome::Exited { code } => (1, code, Vec::new()),
                            Outcome::Cancelled => (2, 0, Vec::new()),
                            Outcome::TimedOut => (3, 0, Vec::new()),
                            Outcome::Failed { message } => (4, 0, message.into_bytes()),
                        };
                        AsbEvent {
                            kind: 2,
                            stream: 0,
                            outcome,
                            code,
                            stdout_truncated: stdout_truncated.into(),
                            stderr_truncated: stderr_truncated.into(),
                            shell_closed: shell_closed.into(),
                            data: data.into(),
                        }
                    }
                    _ => return Err(io::Error::other("unexpected execution event")),
                };
                *output = event;
                Ok(())
            }),
    )
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn asb_desktop_frame(
    desktop: &Desktop,
    actions: *const c_char,
    timeout: u64,
    out: &mut Bytes,
) -> Error {
    let frame = unsafe { string(actions) }.and_then(|actions| {
        desktop.frame(
            serde_json::from_str(actions)?,
            Duration::from_millis(timeout),
        )
    });
    result(frame.map(|frame| *out = frame.into()))
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn asb_desktop_open_vnc(desktop: &Desktop, out: *mut *mut Vnc) -> Error {
    unsafe { handle(out, desktop.open_vnc()) }
}

#[unsafe(no_mangle)]
pub extern "C" fn asb_desktop_close(desktop: &Desktop) {
    desktop.close();
}

#[unsafe(no_mangle)]
pub extern "C" fn asb_vnc_read(vnc: &Vnc, timeout: u64, out: &mut Bytes) -> Error {
    result(
        vnc.read(Duration::from_millis(timeout))
            .map(|bytes| *out = bytes.into()),
    )
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn asb_vnc_write(vnc: &Vnc, data: *const u8, size: usize) -> Error {
    result(vnc.write(unsafe { input(data, size) }))
}

#[unsafe(no_mangle)]
pub extern "C" fn asb_vnc_close(vnc: &Vnc) -> Error {
    result(vnc.close())
}
