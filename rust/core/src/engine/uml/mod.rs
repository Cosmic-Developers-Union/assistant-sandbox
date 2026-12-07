// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

mod block;
mod migration;

use std::{
    fs::File,
    io::{self, BufRead, BufReader, Read, Write},
    net::Shutdown,
    os::{
        fd::{AsRawFd, FromRawFd, RawFd},
        unix::{net::UnixStream, process::CommandExt},
    },
    path::Path,
    process::{Child, Command, Stdio},
    thread,
    time::Duration,
};

use assistant_sandbox_protocol::{Launch, Mode};

use crate::{archive, assets::Assets, boot, collect_log, copy_output, workspace};

use self::{block::Disk, migration::Migration};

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
    let network = crate::network::Network::open(launch)?;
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
    if let Some(layer) = &launch.update_layer {
        disks.push(Disk::updates(layer)?);
    }

    let work = tempfile::Builder::new()
        .prefix("assistant-uml-")
        .tempdir_in(scratch)?;
    boot::write_kernel(assets, work.path())?;
    boot::write(
        assets,
        boot::Machine::Uml,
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
    let network = network
        .map(|network| {
            Ok::<_, io::Error>((
                network,
                channel(&mut kernel, &mut passed, "assistant_network")?,
            ))
        })
        .transpose()?;
    let workspace = if let Some(path) = &launch.directory {
        let directory = workspace::open(path)?;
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
    let kernel_log = thread::spawn(move || collect_log(kernel_stderr));
    let block = block
        .into_iter()
        .map(|(host, disk)| thread::spawn(move || block::serve(host, disk)))
        .collect::<Vec<_>>();
    thread::spawn(move || archive::serve(archive));
    if let Some((network, socket)) = network {
        let output = socket.try_clone()?;
        thread::spawn(move || network.serve(socket, output));
    }
    if let Some((workspace, directory)) = workspace {
        let read_only = launch.read_only;
        thread::spawn(move || workspace::serve(workspace, directory, read_only));
    }
    if let Some(mut input) = input {
        thread::spawn(move || {
            let _ = io::copy(&mut host_input, &mut input);
            let _ = input.shutdown(Shutdown::Write);
        });
    }
    let output = thread::spawn(move || copy_output(stdout, host_output));
    let diagnostics = thread::spawn(move || copy_output(stderr, diagnostics));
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
        if stop.load(std::sync::atomic::Ordering::Relaxed) {
            child.kill();
            break 130;
        }
        if let Some(status) = child.0.try_wait()? {
            break status.code().unwrap_or(1);
        }
        thread::sleep(Duration::from_millis(5));
    };
    for (index, disk) in block.into_iter().enumerate() {
        let result = disk
            .join()
            .map_err(|_| io::Error::other("disk worker stopped"))?;
        if status != 130 {
            result.map_err(|error| io::Error::other(format!("UML disk {index}: {error}")))?;
        }
    }
    for (stream, pipe) in [("stdout", output), ("stderr", diagnostics)] {
        let result = pipe
            .join()
            .map_err(|_| io::Error::other("console copy stopped"))?;
        if status != 130 {
            result.map_err(|error| io::Error::other(format!("UML {stream}: {error}")))?;
        }
    }
    let log = kernel_log.join().unwrap_or_default();
    if launch.debug {
        host_diagnostics.write_all(&log)?;
    }
    Ok(status)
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
