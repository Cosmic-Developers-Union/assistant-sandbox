mod archive;
mod assets;
mod block;
mod boot;
mod migration;
mod share;

use std::{
    collections::BTreeSet,
    fs::{self, File, OpenOptions},
    io::{self, BufRead, BufReader, Read, Write},
    net::Shutdown,
    os::{
        fd::{AsRawFd, FromRawFd, RawFd},
        unix::{fs::OpenOptionsExt, net::UnixStream, process::CommandExt},
    },
    path::{Component, Path, PathBuf},
    process::{Child, Command, ExitCode, Stdio},
    sync::atomic::{AtomicBool, Ordering::Relaxed},
    thread,
    time::Duration,
};

use assets::Assets;
use assistant_sandbox_protocol::{Launch, Mode};
use block::Disk;
use migration::Migration;

static STOP: AtomicBool = AtomicBool::new(false);

extern "C" fn stop(_: libc::c_int) {
    STOP.store(true, Relaxed);
}

fn main() -> ExitCode {
    if std::env::args_os().nth(1).as_deref() == Some(std::ffi::OsStr::new("--describe-sdk")) {
        println!("{}", assistant_sandbox_protocol::describe());
        return ExitCode::SUCCESS;
    }
    // The runner is single-purpose. Its signal handlers only set a flag.
    unsafe {
        libc::signal(libc::SIGINT, stop as *const () as libc::sighandler_t);
        libc::signal(libc::SIGTERM, stop as *const () as libc::sighandler_t);
    }
    match run() {
        Ok(code) => ExitCode::from(u8::try_from(code).unwrap_or(1)),
        Err(error) => {
            if let Some(path) = std::env::args_os().nth(3) {
                let _ = OpenOptions::new()
                    .write(true)
                    .create_new(true)
                    .mode(0o600)
                    .open(path)
                    .and_then(|mut file| file.write_all(error.to_string().as_bytes()));
            }
            eprintln!("assistant-sandbox-core: {error}");
            ExitCode::from(125)
        }
    }
}

fn run() -> io::Result<i32> {
    let mut args = std::env::args_os().skip(1);
    let path = args
        .next()
        .ok_or_else(|| invalid("expected sandbox image bundle"))?;
    let configuration = args
        .next()
        .ok_or_else(|| invalid("expected sandbox launch configuration"))?;
    let _status = args.next();
    let mut config = Vec::new();
    File::open(configuration)?
        .take((512 << 10) + 1)
        .read_to_end(&mut config)?;
    if config.len() > 512 << 10 || args.next().is_some() {
        return Err(invalid("invalid sandbox launch configuration"));
    }
    let mut launch: Launch = serde_json::from_slice(&config)?;
    let memory = prepare(&mut launch)?;
    let assets = Assets::open(Path::new(&path))?;
    let root = Disk::root(assets.root()?)?;
    let template = assets.unpack("system", 32 << 20)?;
    let (state, migration) = match &launch.system {
        Some(path) => Migration::load(path, Disk::persistent(path, &template)?, &template)?,
        None => (Disk::temporary(template, (memory as usize) << 18)?, None),
    };
    let system = state.filesystem(true)?;
    let mut disks = vec![root, state];
    let mut mounts = Vec::new();
    if !launch.mounts.is_empty() {
        let seed = assets.unpack("data", 32 << 20)?;
        for volume in &launch.mounts {
            let image = Disk::persistent(&volume.image, &seed)?;
            mounts.push((volume.target.as_str(), image.filesystem(false)?));
            disks.push(image);
        }
    }

    let work = tempfile::Builder::new()
        .prefix("assistant-uml-")
        .tempdir()?;
    boot::write(
        &assets,
        work.path(),
        &launch,
        system,
        &mounts,
        migration
            .as_ref()
            .map(|migration| migration.imported.as_slice()),
    )?;
    let (stdout, guest_stdout) = UnixStream::pair()?;
    let (stderr, guest_stderr) = UnixStream::pair()?;
    let (mut boot, guest_boot) = UnixStream::pair()?;
    let terminal = launch.mode == Mode::Terminal;
    let mut passed = vec![guest_stdout, guest_stderr, guest_boot];
    let mut block = Vec::new();
    let mut kernel = Command::new(work.path().join("linux"));
    kernel
        .args([
            "initrd=guest.cpio",
            "rdinit=/init",
            &format!("mem={memory}M"),
            "quiet",
            "console=tty0",
            "con=null",
        ])
        .arg(if terminal {
            "con1=fd:3"
        } else {
            "con1=null,fd:3"
        })
        .args(["con2=null,fd:4", "con3=fd:5"])
        .current_dir(work.path())
        .env_clear()
        .env("HOME", work.path())
        .env("TMPDIR", work.path())
        .env("LANG", "C")
        .env("LD_LIBRARY_PATH", ".")
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::piped())
        .arg("con0=fd:2");
    for (index, disk) in disks.into_iter().enumerate() {
        let (host, guest) = UnixStream::pair()?;
        let mode = if disk.read_only { "r" } else { "" };
        kernel.arg(format!(
            "ubd{index}{mode}=blockfd-{}-{}",
            passed.len() + 3,
            disk.size()
        ));
        passed.push(guest);
        block.push((host, disk));
    }
    let archive = channel(&mut kernel, &mut passed, "assistant_archive")?;
    let workspace = if let Some(path) = &launch.directory {
        let directory = OpenOptions::new()
            .read(true)
            .custom_flags(libc::O_DIRECTORY | libc::O_PATH)
            .open(path)?;
        Some((
            channel(&mut kernel, &mut passed, "assistant_share")?,
            directory,
        ))
    } else {
        None
    };
    let input = match launch.mode {
        Mode::Terminal => Some(stdout.try_clone()?),
        Mode::Command => None,
        _ => Some(channel(&mut kernel, &mut passed, "assistant_input")?),
    };

    let mut child = Kernel(launch_kernel(kernel, passed)?);
    let kernel_stderr = child.0.stderr.take().unwrap();
    let kernel_log = thread::spawn(move || collect_kernel_log(kernel_stderr));
    let block = block
        .into_iter()
        .map(|(host, disk)| thread::spawn(move || block::serve(host, disk)))
        .collect::<Vec<_>>();
    thread::spawn(move || archive::serve(archive));
    if let Some((workspace, directory)) = workspace {
        let read_only = launch.read_only;
        thread::spawn(move || share::serve(workspace, directory, read_only));
    }
    if let Some(mut input) = input {
        thread::spawn(move || {
            let _ = io::copy(&mut io::stdin().lock(), &mut input);
            let _ = input.shutdown(Shutdown::Write);
        });
    }
    let output = thread::spawn(move || copy_output(stdout, io::stdout().lock()));
    let diagnostics = thread::spawn(move || copy_output(stderr, io::stderr().lock()));
    if let Err(error) = ready(&mut boot, migration) {
        child.kill();
        let log = kernel_log.join().unwrap_or_default();
        let log = String::from_utf8_lossy(&log);
        if !log.trim().is_empty() {
            return Err(io::Error::other(format!("{error}: {}", log.trim())));
        }
        return Err(error);
    }
    let status = loop {
        if STOP.load(Relaxed) {
            child.kill();
            break 130;
        }
        if let Some(status) = child.0.try_wait()? {
            break status.code().unwrap_or(1);
        }
        thread::sleep(Duration::from_millis(5));
    };
    for disk in block {
        let result = disk
            .join()
            .map_err(|_| io::Error::other("disk worker stopped"))?;
        if status != 130 {
            result?;
        }
    }
    for pipe in [output, diagnostics] {
        let result = pipe
            .join()
            .map_err(|_| io::Error::other("console copy stopped"))?;
        if status != 130 {
            result?;
        }
    }
    let log = kernel_log.join().unwrap_or_default();
    if launch.debug {
        io::stderr().write_all(&log)?;
    }
    Ok(status)
}

fn collect_kernel_log(mut reader: impl Read) -> Vec<u8> {
    let mut kept = Vec::new();
    let mut buffer = [0; 8192];
    while let Ok(count) = reader.read(&mut buffer) {
        if count == 0 {
            break;
        }
        kept.extend_from_slice(&buffer[..count]);
        if kept.len() > 64 << 10 {
            kept.drain(..kept.len() - (64 << 10));
        }
    }
    kept
}

fn prepare(launch: &mut Launch) -> io::Result<u32> {
    let memory = launch.memory_mib.unwrap_or(4096);
    if !(256..=16_384).contains(&memory)
        || launch.mounts.len() > 14
        || launch.script.len() > 64 << 10
        || launch.script.contains('\0')
        || launch.term.len() > 256
        || launch.term.contains('\0')
    {
        return Err(invalid(
            "invalid guest memory, disk count, script or terminal",
        ));
    }
    if launch.read_only && launch.directory.is_none() {
        return Err(invalid("read-only requires a host workspace"));
    }
    if let Some(directory) = &mut launch.directory {
        *directory = directory.canonicalize()?;
        if !directory.is_dir() {
            return Err(invalid("workspace must be a directory"));
        }
    }
    let mut targets = BTreeSet::new();
    for volume in &mut launch.mounts {
        if volume.target == "/work" {
            volume.target = boot::WORKSPACE.into();
        }
        let target = &volume.target;
        if !target.starts_with('/')
            || target.ends_with('/')
            || target.contains('\0')
            || target
                .split('/')
                .skip(1)
                .any(|part| part.is_empty() || matches!(part, "." | ".."))
            || target == "/root"
            || (target == boot::WORKSPACE && launch.directory.is_some())
            || ["/dev", "/proc", "/run", "/sys"].iter().any(|reserved| {
                target == *reserved
                    || target
                        .strip_prefix(reserved)
                        .is_some_and(|suffix| suffix.starts_with('/'))
            })
            || !targets.insert(target.clone())
        {
            return Err(invalid(format!(
                "invalid or conflicting disk mount {target}"
            )));
        }
    }
    launch.mounts.sort_by(|a, b| a.target.cmp(&b.target));
    for disk in launch
        .system
        .iter_mut()
        .chain(launch.mounts.iter_mut().map(|mount| &mut mount.image))
    {
        *disk = disk_path(disk)?;
        if let Some(workspace) = &launch.directory
            && disk.starts_with(workspace)
        {
            return Err(invalid("disk image must be outside the shared workspace"));
        }
    }
    Ok(memory)
}

fn disk_path(path: &Path) -> io::Result<PathBuf> {
    let name = path
        .file_name()
        .ok_or_else(|| invalid("expected a QCOW2 file path"))?;
    if path
        .components()
        .next_back()
        .is_some_and(|component| !matches!(component, Component::Normal(_)))
    {
        return Err(invalid("expected a QCOW2 file path"));
    }
    let directory = path
        .parent()
        .filter(|parent| !parent.as_os_str().is_empty())
        .unwrap_or(Path::new("."));
    if fs::symlink_metadata(path).is_ok_and(|meta| meta.is_symlink()) {
        return Err(invalid("QCOW2 image paths must not be symbolic links"));
    }
    Ok(directory.canonicalize()?.join(name))
}

fn channel(
    kernel: &mut Command,
    passed: &mut Vec<UnixStream>,
    name: &str,
) -> io::Result<UnixStream> {
    let (host, guest) = UnixStream::pair()?;
    kernel.arg(format!("{name}={}", passed.len() + 3));
    passed.push(guest);
    Ok(host)
}

fn launch_kernel(mut command: Command, passed: Vec<UnixStream>) -> io::Result<Child> {
    let mut descriptors = Vec::new();
    for socket in passed {
        let fd = unsafe { libc::fcntl(socket.as_raw_fd(), libc::F_DUPFD_CLOEXEC, 64) };
        if fd < 0 {
            return Err(io::Error::last_os_error());
        }
        descriptors.push(unsafe { File::from_raw_fd(fd) });
    }
    let parent = std::process::id() as libc::pid_t;
    // pre_exec only uses async-signal-safe syscalls.
    unsafe {
        command.pre_exec(move || {
            if libc::setpgid(0, 0) < 0
                || libc::prctl(libc::PR_SET_PDEATHSIG, libc::SIGKILL) < 0
                || libc::getppid() != parent
            {
                return Err(io::Error::last_os_error());
            }
            for (index, descriptor) in descriptors.iter().enumerate() {
                if libc::dup2(descriptor.as_raw_fd(), RawFd::try_from(index + 3).unwrap()) < 0 {
                    return Err(io::Error::last_os_error());
                }
            }
            Ok(())
        });
    }
    command.spawn()
}

fn ready(channel: &mut UnixStream, migration: Option<Migration>) -> io::Result<()> {
    channel.set_read_timeout(Some(Duration::from_secs(8)))?;
    let mut channel = BufReader::new(channel);
    let mut ready = Vec::new();
    if (&mut channel)
        .take(16)
        .read_until(b'\n', &mut ready)
        .is_err()
        || ready != b"READY\n"
    {
        return Err(io::Error::other("x86-64 user-mode kernel did not start"));
    }
    if let Some(migration) = migration {
        migration
            .commit()
            .map_err(|error| io::Error::other(format!("activate migrated QCOW2: {error}")))?;
        channel.get_mut().write_all(b"COMMITTED\n")?;
    }
    Ok(())
}

fn copy_output(mut reader: UnixStream, mut writer: impl Write) -> io::Result<()> {
    let mut buffer = [0; 16 << 10];
    loop {
        let count = reader.read(&mut buffer)?;
        if count == 0 {
            return Ok(());
        }
        writer.write_all(&buffer[..count])?;
        writer.flush()?;
    }
}

struct Kernel(Child);

impl Kernel {
    fn kill(&mut self) {
        if matches!(self.0.try_wait(), Ok(None)) {
            unsafe {
                libc::kill(-(self.0.id() as libc::pid_t), libc::SIGKILL);
            }
            let _ = self.0.wait();
        }
    }
}

impl Drop for Kernel {
    fn drop(&mut self) {
        self.kill();
    }
}

fn invalid(message: impl Into<String>) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidInput, message.into())
}
