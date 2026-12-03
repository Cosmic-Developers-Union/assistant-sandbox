use std::{
    fs::{self, File},
    io::{self, BufRead, BufReader, Read, Write},
    net::{Shutdown, TcpListener, TcpStream},
    path::{Path, PathBuf},
    process::{Child, Command, Stdio},
    thread,
    time::{Duration, Instant},
};

use assistant_sandbox_protocol::{Launch, Mode};

use crate::{
    archive, assets::Assets, boot, collect_log, copy_output, invalid, network::Network, workspace,
};

const BOOT_TIMEOUT: Duration = Duration::from_secs(45);

pub(super) fn run(
    assets: &Assets,
    launch: &Launch,
    memory: u32,
    scratch: &Path,
    console: crate::runtime::GuestIo,
) -> io::Result<i32> {
    let crate::runtime::GuestIo {
        input: mut host_input,
        output: host_output,
        diagnostics,
        stop,
    } = console;
    let mut host_diagnostics = diagnostics.try_clone()?;
    let kernel_diagnostics = launch
        .debug
        .then(|| host_diagnostics.try_clone())
        .transpose()?;
    let qemu_diagnostics = launch
        .debug
        .then(|| host_diagnostics.try_clone())
        .transpose()?;
    let started = Instant::now();
    let mut trace = |message: &str| {
        if launch.debug {
            let _ = writeln!(
                host_diagnostics,
                "debug: qemu +{:.3}s {message}",
                started.elapsed().as_secs_f64()
            );
        }
    };
    trace("preparing guest assets");
    let workspace = launch
        .directory
        .as_deref()
        .map(workspace::open)
        .transpose()?;
    let network = Network::open(launch)?;
    let work = tempfile::Builder::new()
        .prefix("assistant-qemu-")
        .tempdir_in(scratch)?;
    let path = work.path();
    let share_token = workspace.as_ref().map(|_| token()).transpose()?;
    let network_token = network.as_ref().map(|_| token()).transpose()?;
    let program = executable(assets, path)?;
    trace("QEMU executable ready");
    fs::write(
        path.join("bzImage"),
        assets.unpack("qemu_kernel", 32 << 20)?,
    )?;
    // Each VM receives its own immutable base and write layer. QEMU opens the
    // base image read-only and uses its own locking for persistent QCOW2 files.
    assets.copy_root(File::create(path.join("root.qcow2"))?)?;
    trace("root image ready");
    let system = launch
        .system
        .clone()
        .unwrap_or_else(|| path.join("system.qcow2"));
    prepare_disk(&system, &assets.unpack("system", 32 << 20)?)?;
    let mut disks = vec![path.join("root.qcow2"), system];
    if !launch.mounts.is_empty() {
        let seed = assets.unpack("data", 32 << 20)?;
        for mount in &launch.mounts {
            prepare_disk(&mount.image, &seed)?;
            disks.push(mount.image.clone());
        }
    }
    let mounts = launch
        .mounts
        .iter()
        .map(|mount| (mount.target.as_str(), "auto"))
        .collect::<Vec<_>>();
    boot::write(
        assets,
        boot::Machine::Qemu {
            share_token: share_token.as_deref(),
            network_token: network_token.as_deref(),
        },
        path,
        launch,
        "auto",
        &mounts,
        None,
    )?;

    let terminal = launch.mode == Mode::Terminal;
    let cpu = if cfg!(windows) && launch.debug {
        std::env::var("ASSISTANT_SANDBOX_DIAG_CPU").unwrap_or_else(|_| "max".into())
    } else {
        "max".into()
    };
    let acceleration = if cfg!(windows)
        && launch.debug
        && std::env::var_os("ASSISTANT_SANDBOX_DIAG_SINGLE_TCG").is_some()
    {
        "tcg,thread=single"
    } else {
        "tcg"
    };
    let mut command = Command::new(&program);
    command
        .current_dir(path)
        .args([
            "-machine",
            "q35",
            "-accel",
            acceleration,
            "-cpu",
            &cpu,
            "-m",
            &memory.to_string(),
            "-nodefaults",
            "-no-reboot",
            "-display",
            "none",
            "-monitor",
            "none",
            "-nic",
            "none",
            "-kernel",
            "bzImage",
            "-initrd",
            "guest.cpio",
            "-append",
            "rdinit=/init console=ttyS1 panic=-1 loglevel=4",
            "-device",
            "virtio-serial-pci,id=ports",
        ])
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::piped());
    if let Some(firmware) = firmware_path(&program) {
        command.arg("-L").arg(firmware);
    }
    if cfg!(windows) && launch.debug {
        command.args([
            "-trace",
            "enable=virtio_serial_handle_control_message*",
            "-trace",
            "enable=virtio_console_flush_buf",
        ]);
    }
    let stdout = Channel::add(&mut command, "output", terminal)?;
    if !terminal {
        command.args(["-serial", "null"]);
    }
    let kernel_log = Channel::add(&mut command, "kernel-log", true)?;
    let stderr = Channel::add(&mut command, "error", false)?;
    let control = Channel::add(&mut command, "control", false)?;
    let archive = Channel::add(&mut command, "archive", false)?;
    let share = share_token
        .as_ref()
        .map(|_| Channel::add(&mut command, "share", false))
        .transpose()?;
    let network_channel = network_token
        .as_ref()
        .map(|_| Channel::add(&mut command, "network", false))
        .transpose()?;
    let input = match launch.mode {
        Mode::Terminal | Mode::Command => None,
        _ => Some(Channel::add(&mut command, "input", false)?),
    };
    for (index, disk) in disks.iter().enumerate() {
        attach_disk(&mut command, disk, index, index == 0);
    }
    trace("starting QEMU");
    let mut child = Machine::spawn(command)?;
    trace("QEMU started");
    let qemu_log = child.0.stderr.take().unwrap();
    let qemu_log = thread::spawn(move || {
        if let Some(output) = qemu_diagnostics {
            let _ = copy_output(qemu_log, output);
            Vec::new()
        } else {
            collect_log(qemu_log)
        }
    });
    let mut kernel_log_worker = None;
    let result = (|| {
        let until = Instant::now() + BOOT_TIMEOUT;
        let kernel_log = kernel_log.connect(&mut child.0, until, &stop)?;
        kernel_log_worker = Some(thread::spawn(move || {
            if let Some(output) = kernel_diagnostics {
                let _ = copy_output(kernel_log, output);
                Vec::new()
            } else {
                collect_log(kernel_log)
            }
        }));
        let stdout = stdout.connect(&mut child.0, until, &stop)?;
        let stderr = stderr.connect(&mut child.0, until, &stop)?;
        let mut control = BufReader::new(control.connect(&mut child.0, until, &stop)?);
        let apt = archive.connect(&mut child.0, until, &stop)?;
        if let (Some(share), Some(workspace), Some(secret)) = (share, workspace, share_token) {
            let socket = share.connect(&mut child.0, until, &stop)?;
            let read_only = launch.read_only;
            thread::spawn(move || {
                workspace::serve(authenticate(socket, &secret)?, workspace, read_only)
            });
        }
        if let (Some(network), Some(channel), Some(secret)) =
            (network, network_channel, network_token)
        {
            let socket = channel.connect(&mut child.0, until, &stop)?;
            thread::spawn(move || {
                let socket = authenticate(socket, &secret)?;
                let output = socket.try_clone()?;
                network.serve(socket, output)
            });
        }
        let input = if terminal {
            Some(stdout.try_clone()?)
        } else {
            input
                .map(|channel| channel.connect(&mut child.0, until, &stop))
                .transpose()?
        };
        trace("guest channels connected");
        thread::spawn(|| archive::serve(apt));
        let output = thread::spawn(|| copy_output(stdout, host_output));
        let diagnostics = thread::spawn(|| copy_output(stderr, diagnostics));

        control
            .get_ref()
            .set_read_timeout(Some(Duration::from_millis(200)))?;
        let outcome = (|| {
            if line(&mut control, &mut child.0, Some(until), &stop)? != "READY" {
                return Err(io::Error::other("QEMU guest did not become ready"));
            }
            trace("guest ready");
            if let Some(mut input) = input {
                thread::spawn(move || {
                    if terminal {
                        let _ = io::copy(&mut host_input, &mut input);
                        let _ = input.shutdown(Shutdown::Write);
                    } else {
                        let _ = send_input(host_input, &mut input);
                    }
                });
            }
            let status = loop {
                let message = line(&mut control, &mut child.0, None, &stop)?;
                if let Some(details) = message.strip_prefix("TRACE ").filter(|_| launch.debug) {
                    trace(details);
                } else {
                    break message;
                }
            };
            let code = status
                .strip_prefix("EXIT ")
                .and_then(|code| code.parse::<u8>().ok())
                .ok_or_else(|| io::Error::other("invalid QEMU guest exit status"))?;
            trace("guest reported exit");
            let deadline = Instant::now() + Duration::from_secs(5);
            while child.0.try_wait()?.is_none()
                && Instant::now() < deadline
                && !stop.load(std::sync::atomic::Ordering::Relaxed)
            {
                thread::sleep(Duration::from_millis(10));
            }
            Ok(i32::from(code))
        })();
        child.stop();
        trace("QEMU stopped");
        for worker in [output, diagnostics] {
            let result = worker
                .join()
                .map_err(|_| io::Error::other("QEMU console copy stopped"))?;
            if outcome.is_ok() {
                result?;
            }
        }
        outcome
    })();
    child.stop();
    trace("collecting QEMU diagnostics");
    let qemu_log = qemu_log.join().unwrap_or_default();
    let kernel_log =
        kernel_log_worker.map_or_else(Vec::new, |worker| worker.join().unwrap_or_default());
    if launch.debug || result.is_err() {
        let details = format!(
            "{}{}",
            String::from_utf8_lossy(&qemu_log),
            String::from_utf8_lossy(&kernel_log)
        );
        if !details.trim().is_empty() {
            if let Err(error) = result {
                return Err(io::Error::other(format!("{error}\n{}", details.trim_end())));
            }
            host_diagnostics.write_all(details.as_bytes())?;
        }
    }
    result
}

fn token() -> io::Result<String> {
    use std::fmt::Write as _;
    let mut bytes = [0; 32];
    getrandom::fill(&mut bytes).map_err(io::Error::other)?;
    let mut secret = String::with_capacity(64);
    for byte in bytes {
        write!(secret, "{byte:02x}").unwrap();
    }
    Ok(secret)
}

fn authenticate(mut socket: TcpStream, secret: &str) -> io::Result<TcpStream> {
    socket.set_read_timeout(Some(BOOT_TIMEOUT))?;
    let mut received = [0; 64];
    socket.read_exact(&mut received)?;
    let difference = received
        .iter()
        .zip(secret.bytes())
        .fold(0, |difference, (a, b)| difference | (a ^ b));
    if difference != 0 {
        return Err(io::ErrorKind::PermissionDenied.into());
    }
    socket.set_read_timeout(None)?;
    Ok(socket)
}

// A zero-sized frame carries EOF across a virtio port without disconnecting it.
fn send_input(mut source: impl Read, mut output: impl Write) -> io::Result<()> {
    let mut data = [0; 8192];
    loop {
        let length = source.read(&mut data)?;
        output.write_all(&(length as u16).to_le_bytes())?;
        output.write_all(&data[..length])?;
        if length == 0 {
            return Ok(());
        }
    }
}

fn executable(assets: &Assets, workspace: &Path) -> io::Result<PathBuf> {
    if let Some(path) = std::env::var_os("ASSISTANT_SANDBOX_QEMU") {
        if !path.is_empty() {
            return PathBuf::from(path).canonicalize();
        }
    }
    if cfg!(windows) {
        let directory = workspace.join("qemu");
        assets.unpack_qemu(&directory)?;
        Ok(directory.join("qemu-system-x86_64.exe"))
    } else {
        // Resolve before changing the VM working directory.
        std::env::var_os("PATH")
            .and_then(|paths| {
                std::env::split_paths(&paths)
                    .map(|dir| dir.join("qemu-system-x86_64"))
                    .find(|path| path.is_file())
            })
            .ok_or_else(|| {
                io::Error::new(
                    io::ErrorKind::NotFound,
                    "qemu-system-x86_64 is required for --engine=qemu",
                )
            })?
            .canonicalize()
    }
}

fn firmware_path(program: &Path) -> Option<PathBuf> {
    let parent = program.parent()?;
    [parent.join("share"), parent.join("share").join("qemu")]
        .into_iter()
        .find(|path| path.join("bios-256k.bin").is_file())
}

fn prepare_disk(path: &Path, seed: &[u8]) -> io::Result<()> {
    if !path.exists() {
        let parent = path
            .parent()
            .ok_or_else(|| invalid("expected a QCOW2 path"))?;
        let mut stage = tempfile::NamedTempFile::new_in(parent)?;
        stage.write_all(seed)?;
        stage.as_file().sync_all()?;
        if let Err(error) = stage.persist_noclobber(path)
            && error.error.kind() != io::ErrorKind::AlreadyExists
        {
            return Err(error.error);
        }
    }
    let metadata = fs::symlink_metadata(path)?;
    if !metadata.is_file() {
        return Err(invalid("expected a regular QCOW2 disk"));
    }
    let mut header = [0; 104];
    File::open(path)?.read_exact(&mut header)?;
    let features = u64::from_be_bytes(header[72..80].try_into().unwrap());
    if &header[..8] != b"QFI\xfb\0\0\0\x03"
        || header[8..20].iter().any(|&byte| byte != 0)
        || features & !0b11 != 0
    {
        return Err(invalid("expected a standalone QCOW2 version 3 disk"));
    }
    let size = u64::from_be_bytes(header[24..32].try_into().unwrap());
    if size == 0 || size > 16 << 30 {
        return Err(invalid(
            "QCOW2 virtual size must be between 1 byte and 16 GiB",
        ));
    }
    Ok(())
}

fn attach_disk(command: &mut Command, path: &Path, index: usize, read_only: bool) {
    let file = format!("file{index}");
    let disk = format!("disk{index}");
    let storage = serde_json::json!({
        "driver": "file", "filename": path, "node-name": file, "read-only": read_only
    });
    let format = serde_json::json!({
        "driver": "qcow2", "file": file, "node-name": disk, "read-only": read_only, "backing": null
    });
    command
        .arg("-blockdev")
        .arg(storage.to_string())
        .arg("-blockdev")
        .arg(format.to_string())
        .args(["-device", &format!("virtio-blk-pci,drive={disk}")]);
}

struct Channel(TcpListener);

impl Channel {
    fn add(command: &mut Command, id: &str, serial: bool) -> io::Result<Self> {
        let socket = TcpListener::bind(("127.0.0.1", 0))?;
        socket.set_nonblocking(true)?;
        let port = socket.local_addr()?.port();
        command.args([
            "-chardev",
            &format!("socket,id={id},host=127.0.0.1,port={port},nodelay=on"),
        ]);
        if serial {
            command.args(["-serial", &format!("chardev:{id}")]);
        } else {
            command.args([
                "-device",
                &format!("virtserialport,chardev={id},name=assistant-{id}"),
            ]);
        }
        Ok(Self(socket))
    }

    fn connect(
        self,
        child: &mut Child,
        deadline: Instant,
        stop: &std::sync::atomic::AtomicBool,
    ) -> io::Result<TcpStream> {
        loop {
            match self.0.accept() {
                Ok((socket, _)) => {
                    socket.set_nodelay(true)?;
                    return Ok(socket);
                }
                Err(error) if error.kind() == io::ErrorKind::WouldBlock => {}
                Err(error) => return Err(error),
            }
            if stop.load(std::sync::atomic::Ordering::Relaxed)
                || Instant::now() >= deadline
                || child.try_wait()?.is_some()
            {
                return Err(io::Error::other("QEMU did not connect its console"));
            }
            thread::sleep(Duration::from_millis(5));
        }
    }
}

fn line(
    reader: &mut BufReader<TcpStream>,
    child: &mut Child,
    deadline: Option<Instant>,
    stop: &std::sync::atomic::AtomicBool,
) -> io::Result<String> {
    let mut data = Vec::new();
    loop {
        let remaining = 32 - data.len();
        if remaining == 0 {
            return Err(io::Error::other("invalid QEMU control message"));
        }
        match reader
            .by_ref()
            .take(remaining as u64)
            .read_until(b'\n', &mut data)
        {
            Ok(0) => return Err(io::Error::other("QEMU closed its control channel")),
            Ok(_) if data.last() == Some(&b'\n') => {
                return String::from_utf8(data[..data.len() - 1].to_vec())
                    .map_err(io::Error::other);
            }
            Err(error)
                if matches!(
                    error.kind(),
                    io::ErrorKind::TimedOut | io::ErrorKind::WouldBlock
                ) => {}
            _ => return Err(io::Error::other("invalid QEMU control message")),
        }
        if stop.load(std::sync::atomic::Ordering::Relaxed)
            || deadline.is_some_and(|end| Instant::now() >= end)
            || child.try_wait()?.is_some()
        {
            return Err(io::Error::other("QEMU guest stopped responding"));
        }
    }
}

struct Machine(Child, #[cfg(windows)] std::os::windows::io::OwnedHandle);

impl Machine {
    fn spawn(mut command: Command) -> io::Result<Self> {
        #[cfg(target_os = "linux")]
        {
            use std::os::unix::process::CommandExt;
            let parent = std::process::id() as libc::pid_t;
            unsafe {
                command.pre_exec(move || {
                    if libc::prctl(libc::PR_SET_PDEATHSIG, libc::SIGKILL) != 0
                        || libc::getppid() != parent
                    {
                        return Err(io::Error::other(
                            "could not bind QEMU to its parent process",
                        ));
                    }
                    Ok(())
                });
            }
        }
        #[cfg(windows)]
        {
            let job = windows_job::new()?;
            let mut child = command.spawn()?;
            if let Err(error) = windows_job::assign(&job, &child) {
                let _ = child.kill();
                let _ = child.wait();
                return Err(error);
            }
            Ok(Self(child, job))
        }
        #[cfg(not(windows))]
        Ok(Self(command.spawn()?))
    }

    fn stop(&mut self) {
        #[cfg(windows)]
        windows_job::stop(&self.1);
        if matches!(self.0.try_wait(), Ok(None)) {
            let _ = self.0.kill();
            let _ = self.0.wait();
        }
    }
}

impl Drop for Machine {
    fn drop(&mut self) {
        self.stop();
    }
}

#[cfg(windows)]
mod windows_job {
    use std::{
        io,
        mem::size_of_val,
        os::windows::io::{AsRawHandle, FromRawHandle, OwnedHandle},
        process::Child,
        ptr::null,
    };
    use windows_sys::Win32::System::JobObjects::{
        AssignProcessToJobObject, CreateJobObjectW, JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
        JOBOBJECT_EXTENDED_LIMIT_INFORMATION, JobObjectExtendedLimitInformation,
        SetInformationJobObject, TerminateJobObject,
    };

    pub fn new() -> io::Result<OwnedHandle> {
        unsafe {
            let job = CreateJobObjectW(null(), null());
            if job.is_null() {
                return Err(io::Error::last_os_error());
            }
            let handle = OwnedHandle::from_raw_handle(job);
            let mut limits = JOBOBJECT_EXTENDED_LIMIT_INFORMATION::default();
            limits.BasicLimitInformation.LimitFlags = JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE;
            if SetInformationJobObject(
                job,
                JobObjectExtendedLimitInformation,
                (&limits as *const JOBOBJECT_EXTENDED_LIMIT_INFORMATION).cast(),
                size_of_val(&limits) as u32,
            ) == 0
            {
                return Err(io::Error::last_os_error());
            }
            Ok(handle)
        }
    }

    pub fn assign(job: &OwnedHandle, child: &Child) -> io::Result<()> {
        if unsafe { AssignProcessToJobObject(job.as_raw_handle(), child.as_raw_handle()) } == 0 {
            return Err(io::Error::last_os_error());
        }
        Ok(())
    }

    pub fn stop(job: &OwnedHandle) {
        unsafe { TerminateJobObject(job.as_raw_handle(), 1) };
    }
}
