// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use std::{
    io,
    path::Path,
    time::{Duration, Instant},
};

use assistant_sandbox_core as core;
use pyo3::{
    exceptions::{PyTimeoutError, PyValueError},
    prelude::*,
    types::{PyBytes, PyType},
};

const CONTROL_TIMEOUT: Duration = Duration::from_secs(30);

fn error_class(py: Python<'_>) -> PyResult<Bound<'_, PyType>> {
    Ok(py
        .import("assistant_sandbox.runtime")?
        .getattr("SandboxError")?
        .cast_into()?)
}

fn sandbox_error(message: String) -> PyErr {
    Python::attach(|py| {
        error_class(py)
            .map(|class| PyErr::from_type(class, (message,)))
            .unwrap_or_else(|error| error)
    })
}

fn error(error: io::Error) -> PyErr {
    match error.kind() {
        io::ErrorKind::InvalidInput => PyValueError::new_err(error.to_string()),
        io::ErrorKind::TimedOut => PyTimeoutError::new_err(error.to_string()),
        _ => sandbox_error(error.to_string()),
    }
}

fn json<T: serde::de::DeserializeOwned>(data: &str) -> PyResult<T> {
    serde_json::from_str(data).map_err(|error| PyValueError::new_err(error.to_string()))
}

#[pyfunction]
fn create(py: Python<'_>, bundle: String, config: &str) -> PyResult<Sandbox> {
    let launch = json(config)?;
    py.detach(move || core::Sandbox::create(Path::new(&bundle), launch))
        .map(Sandbox)
        .map_err(error)
}

type CompletedPy = (i32, Py<PyBytes>, Py<PyBytes>);

#[pyfunction]
fn run(py: Python<'_>, bundle: String, config: &str, input: &[u8]) -> PyResult<CompletedPy> {
    let launch = json(config)?;
    let result = py
        .detach(move || core::capture(Path::new(&bundle), launch, input))
        .map_err(error)?;
    Ok((
        result.code,
        PyBytes::new(py, &result.stdout).unbind(),
        PyBytes::new(py, &result.stderr).unbind(),
    ))
}

#[pyclass(frozen)]
struct Sandbox(core::Sandbox);

#[pymethods]
impl Sandbox {
    fn exec(
        &self,
        py: Python<'_>,
        script: String,
        timeout_ms: Option<u64>,
        output_limit: usize,
    ) -> PyResult<Execution> {
        py.detach(|| {
            self.0.exec(
                script,
                core::ExecOptions {
                    timeout_ms,
                    output_limit,
                },
            )
        })
        .map(Execution)
        .map_err(error)
    }

    fn cancel(&self, py: Python<'_>, id: u64) -> PyResult<()> {
        py.detach(|| self.0.cancel(id)).map_err(error)
    }

    fn open_shell(&self, py: Python<'_>) -> PyResult<ShellSession> {
        py.detach(|| self.0.open_shell(CONTROL_TIMEOUT))
            .map(ShellSession)
            .map_err(error)
    }

    fn desktop(&self, py: Python<'_>) -> PyResult<Desktop> {
        py.detach(|| self.0.desktop(CONTROL_TIMEOUT))
            .map(Desktop)
            .map_err(error)
    }

    fn destroy(&self, py: Python<'_>) -> PyResult<()> {
        py.detach(|| self.0.destroy()).map_err(error)
    }
}

#[pyclass(frozen)]
struct ShellSession(core::ShellSession);

#[pymethods]
impl ShellSession {
    #[getter]
    fn id(&self) -> u64 {
        self.0.id()
    }

    fn run(
        &self,
        py: Python<'_>,
        script: String,
        timeout_ms: Option<u64>,
        output_limit: usize,
    ) -> PyResult<Execution> {
        py.detach(|| {
            self.0.run(
                script,
                core::ExecOptions {
                    timeout_ms,
                    output_limit,
                },
            )
        })
        .map(Execution)
        .map_err(error)
    }

    fn interrupt(&self, py: Python<'_>, id: u64) -> PyResult<()> {
        py.detach(|| self.0.interrupt(id)).map_err(error)
    }

    fn close(&self, py: Python<'_>) -> PyResult<()> {
        py.detach(|| self.0.close(CONTROL_TIMEOUT)).map_err(error)
    }
}

#[pyclass(frozen)]
struct Execution(core::Execution);

#[pyclass(frozen, get_all)]
struct Outcome {
    kind: &'static str,
    code: Option<i32>,
    message: Option<String>,
}

#[pyclass(frozen, get_all)]
struct Event {
    kind: &'static str,
    stream: Option<&'static str>,
    data: Py<PyBytes>,
    outcome: Option<Py<Outcome>>,
    stdout_truncated: bool,
    stderr_truncated: bool,
    shell_closed: bool,
}

#[pymethods]
impl Execution {
    #[getter]
    fn id(&self) -> u64 {
        self.0.id()
    }

    #[pyo3(signature = (timeout=None))]
    fn next(&self, py: Python<'_>, timeout: Option<f64>) -> PyResult<Event> {
        let timeout = timeout
            .map(Duration::try_from_secs_f64)
            .transpose()
            .map_err(|error| PyValueError::new_err(error.to_string()))?;
        let started = Instant::now();
        let quantum = Duration::from_millis(100);
        let event = loop {
            let remaining = timeout.map(|timeout| timeout.saturating_sub(started.elapsed()));
            let wait = remaining.map_or(quantum, |remaining| remaining.min(quantum));
            match py.detach(|| self.0.next(Some(wait))) {
                Err(error)
                    if error.kind() == io::ErrorKind::TimedOut
                        && remaining.is_none_or(|remaining| remaining > quantum) =>
                {
                    py.check_signals()?
                }
                result => break result.map_err(error)?,
            }
        };
        match event {
            core::Event::Output { stream, data, .. } => Ok(Event {
                kind: "output",
                stream: Some(if stream == core::Stream::Stdout {
                    "stdout"
                } else {
                    "stderr"
                }),
                data: PyBytes::new(py, &data).unbind(),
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
                    kind: "finished",
                    stream: None,
                    data: PyBytes::new(py, &[]).unbind(),
                    outcome: Some(Py::new(
                        py,
                        Outcome {
                            kind,
                            code,
                            message,
                        },
                    )?),
                    stdout_truncated,
                    stderr_truncated,
                    shell_closed,
                })
            }
            _ => Err(sandbox_error("unexpected sandbox execution event".into())),
        }
    }
}

#[pyclass(frozen)]
struct Desktop(core::Desktop);

#[pymethods]
impl Desktop {
    fn frame(&self, py: Python<'_>, actions: &str) -> PyResult<Py<PyBytes>> {
        let actions = json(actions)?;
        let frame = py
            .detach(|| self.0.frame(actions, CONTROL_TIMEOUT))
            .map_err(error)?;
        Ok(PyBytes::new(py, &frame).unbind())
    }

    fn open_vnc(&self, py: Python<'_>) -> PyResult<Vnc> {
        py.detach(|| self.0.open_vnc()).map(Vnc).map_err(error)
    }

    fn close(&self) {
        self.0.close();
    }
}

#[pyclass(frozen)]
struct Vnc(core::Vnc);

#[pymethods]
impl Vnc {
    #[pyo3(signature = (timeout=30.0))]
    fn read(&self, py: Python<'_>, timeout: f64) -> PyResult<Py<PyBytes>> {
        let timeout = Duration::try_from_secs_f64(timeout)
            .map_err(|error| PyValueError::new_err(error.to_string()))?;
        let data = py.detach(|| self.0.read(timeout));
        let data = match data {
            Err(error) if error.kind() == io::ErrorKind::UnexpectedEof => Vec::new(),
            result => result.map_err(error)?,
        };
        Ok(PyBytes::new(py, &data).unbind())
    }

    fn write(&self, py: Python<'_>, data: &[u8]) -> PyResult<()> {
        py.detach(|| self.0.write(data)).map_err(error)
    }

    fn close(&self, py: Python<'_>) -> PyResult<()> {
        py.detach(|| self.0.close()).map_err(error)
    }
}

#[pymodule]
fn _native(module: &Bound<'_, PyModule>) -> PyResult<()> {
    module.add("SandboxError", error_class(module.py())?)?;
    module.add_function(wrap_pyfunction!(create, module)?)?;
    module.add_function(wrap_pyfunction!(run, module)?)?;
    module.add_class::<Sandbox>()?;
    module.add_class::<ShellSession>()?;
    module.add_class::<Execution>()?;
    module.add_class::<Desktop>()?;
    module.add_class::<Vnc>()?;
    Ok(())
}
