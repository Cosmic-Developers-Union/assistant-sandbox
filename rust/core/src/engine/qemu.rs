// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use std::{
    fs::{self, File},
    io::{self, BufRead, BufReader, Read, Write},
    net::{Shutdown, TcpListener, TcpStream},
    path::{Path, PathBuf},
    process::{Child, Command, Stdio},
    sync::{
        Arc,
        atomic::{AtomicBool, Ordering::Relaxed},
    },
    thread,
    time::{Duration, Instant},
};

use assistant_sandbox_protocol::{Launch, Mode};

use crate::{
    archive, assets::Assets, boot, collect_log, copy_output, invalid, network::Network, workspace,
};

const BOOT_TIMEOUT: Duration = Duration::from_secs(45);
const ACCELERATOR_ENV: &str = "ASSISTANT_SANDBOX_QEMU_ACCELERATOR";

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum Accelerator {
    PreferWhpx,
    Whpx,
    Tcg,
}

impl Accelerator {
    fn select(value: &str, windows: bool) -> io::Result<Self> {
        match value {
            "" | "auto" if windows => Ok(Self::PreferWhpx),
            "" | "auto" | "tcg" => Ok(Self::Tcg),
            "whpx" if windows => Ok(Self::Whpx),
            "whpx" => Err(invalid("the WHPX accelerator is only available on Windows")),
            _ => Err(invalid(format!(
                "{ACCELERATOR_ENV} must be auto, whpx, or tcg"
            ))),
        }
    }

    fn machine(self) -> &'static str {
        match self {
            Self::PreferWhpx => "q35,accel=whpx:tcg",
            Self::Whpx => "q35,accel=whpx",
            Self::Tcg => "q35,accel=tcg",
        }
    }
}

pub(super) fn run(
    assets: &Assets,
    launch: &Launch,
    memory: u32,
    scratch: &Path,
    mut console: crate::runtime::GuestIo,
) -> io::Result<i32> {
    let accelerator = Accelerator::select(
        &std::env::var(ACCELERATOR_ENV).unwrap_or_default(),
        cfg!(windows),
    )?;
    let network = Network::open(launch)?;
    let mut attempt = Attempt::new(accelerator);
    if accelerator != Accelerator::PreferWhpx {
        return run_once(
            assets,
            launch,
            memory,
            scratch,
            console,
            network,
            &mut attempt,
        );
    }

    let first_console = crate::runtime::GuestIo {
        input: console.input.try_clone()?,
        output: console.output.try_clone()?,
        diagnostics: console.diagnostics.try_clone()?,
        stop: console.stop.clone(),
    };
    let first_network = network.as_ref().map(Network::try_clone).transpose()?;
    let first = run_once(
        assets,
        launch,
        memory,
        scratch,
        first_console,
        first_network,
        &mut attempt,
    );
    match first {
        Err(error) if attempt.can_retry(&console.stop) => {
            writeln!(
                console.diagnostics,
                "warning: WHPX unavailable: the virtual processor exited during startup; retrying with TCG."
            )?;
            let mut fallback = Attempt {
                started: attempt.started,
                ..Attempt::new(Accelerator::Tcg)
            };
            run_once(
                assets,
                launch,
                memory,
                scratch,
                console,
                network,
                &mut fallback,
            )
            .map_err(|fallback_error| {
                io::Error::other(format!("{fallback_error}\nWHPX startup failure: {error}"))
            })
        }
        result => result,
    }
}

struct Attempt {
    accelerator: Accelerator,
    started: Instant,
    ready: bool,
    whpx_failed: Arc<AtomicBool>,
}

impl Attempt {
    fn new(accelerator: Accelerator) -> Self {
        Self {
            accelerator,
            started: Instant::now(),
            ready: false,
            whpx_failed: Arc::new(AtomicBool::new(false)),
        }
    }

    fn can_retry(&self, stop: &AtomicBool) -> bool {
        self.accelerator == Accelerator::PreferWhpx
            && !self.ready
            && self.whpx_failed.load(Relaxed)
            && !stop.load(Relaxed)
    }
}

fn run_once(
    assets: &Assets,
    launch: &Launch,
    memory: u32,
    scratch: &Path,
    console: crate::runtime::GuestIo,
    network: Option<Network>,
    attempt: &mut Attempt,
) -> io::Result<i32> {
    let crate::runtime::GuestIo {
        input: mut host_input,
        output: host_output,
        diagnostics,
        stop,
    } = console;
    let accelerator = attempt.accelerator;
    let mut host_diagnostics = diagnostics.try_clone()?;
    let startup_diagnostics = diagnostics.try_clone()?;
    let started = attempt.started;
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
    let work = tempfile::Builder::new()
        .prefix("assistant-qemu-")
        .tempdir_in(scratch)?;
    let path = work.path();
    let share_token = workspace.as_ref().map(|_| token()).transpose()?;
    let network_token = network.as_ref().map(|_| token()).transpose()?;
    let cache = cache_home()
        .map(|cache| {
            fs::create_dir_all(&cache)?;
            cache.canonicalize()
        })
        .transpose()?;
    if let (false, Some(directory), Some(cache)) = (
        launch.read_only,
        launch.directory.as_deref(),
        cache.as_deref(),
    ) && (cache.starts_with(directory) || directory.starts_with(cache))
    {
        return Err(invalid(
            "the QEMU cache must be outside the writable workspace",
        ));
    }
    let program = executable(launch, cache.as_deref())?;
    trace("QEMU executable ready");
    let base = if let Some(cache) = cache.as_deref() {
        prepare_image(assets, cache)?
    } else {
        write_base(assets, path)?;
        path.to_path_buf()
    };
    trace("root image ready");
    let system = launch
        .system
        .clone()
        .unwrap_or_else(|| path.join("system.qcow2"));
    prepare_disk(&system, &assets.unpack("system", 32 << 20)?)?;
    let mut disks = vec![base.join("root.qcow2"), system];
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
    trace("guest disks ready");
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
    trace("guest initramfs ready");

    let terminal = launch.mode == Mode::Terminal;
    let mut kernel_args = String::from("rdinit=/init console=ttyS1 panic=-1 printk.time=1");
    if launch.debug {
        // The second legacy serial port is also wired to the kernel log socket.
        kernel_args
            .push_str(" loglevel=6 earlyprintk=serial,ttyS1,115200 initcall_debug log_buf_len=1M");
    } else {
        kernel_args.push_str(" loglevel=4");
    }
    let mut command = Command::new(&program);
    command
        .current_dir(path)
        .args([
            "-machine",
            accelerator.machine(),
            "-cpu",
            "max",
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
        ])
        .arg("-kernel")
        .arg(base.join("bzImage"))
        .args([
            "-initrd",
            "guest.cpio",
            "-append",
            &kernel_args,
            "-device",
            "virtio-serial-pci,id=ports",
        ])
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::piped());
    if let Some(firmware) = firmware_path(&program) {
        command.arg("-L").arg(firmware);
    }
    let stdout = Channel::add(&mut command, "output", terminal)?;
    if !terminal {
        command.args(["-serial", "null"]);
    }
    let kernel_log = Channel::add(&mut command, "kernel-log", true)?;
    let firmware_log = launch
        .debug
        .then(|| Channel::firmware(&mut command))
        .transpose()?;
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
    if let Some(layer) = &launch.update_layer {
        validate_disk(layer)?;
        attach_disk(&mut command, layer, disks.len(), true);
    }
    trace("starting QEMU");
    let mut child = Machine::spawn(command)?;
    trace("QEMU started");
    let qemu_log = child.0.stderr.take().unwrap();
    let whpx_failed = attempt.whpx_failed.clone();
    let qemu_log = thread::spawn(move || {
        qemu_diagnostics(qemu_log, startup_diagnostics, accelerator, &whpx_failed)
    });
    let mut kernel_log_worker = None;
    let mut firmware_log_worker = None;
    let result = (|| {
        let until = Instant::now() + BOOT_TIMEOUT;
        let kernel_log = kernel_log.connect(&mut child.0, until, &stop)?;
        let kernel_diagnostics = launch.debug.then(|| diagnostics.try_clone()).transpose()?;
        kernel_log_worker = Some(thread::spawn(move || match kernel_diagnostics {
            Some(diagnostics) => trace_kernel_log(kernel_log, diagnostics, started),
            None => collect_log(kernel_log),
        }));
        if let Some(firmware_log) = firmware_log {
            let socket = firmware_log.connect(&mut child.0, until, &stop)?;
            let firmware_diagnostics = diagnostics.try_clone()?;
            firmware_log_worker = Some(thread::spawn(move || {
                trace_firmware_log(socket, firmware_diagnostics, started);
            }));
        }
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
            if line(
                &mut control,
                &mut child.0,
                Some(until),
                &stop,
                &attempt.whpx_failed,
            )? != "READY"
            {
                return Err(io::Error::other("QEMU guest did not become ready"));
            }
            attempt.ready = true;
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
            let status = line(
                &mut control,
                &mut child.0,
                None,
                &stop,
                &attempt.whpx_failed,
            )?;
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
            // QEMU's Windows sockets can reset when the VM powers off
            // normally. The guest has already reported its exit status.
            if let Err(error) = result
                && outcome.is_ok()
                && (!cfg!(windows) || error.kind() != io::ErrorKind::ConnectionReset)
            {
                return Err(error);
            }
        }
        outcome
    })();
    child.stop();
    trace("collecting QEMU diagnostics");
    let (qemu_log, fell_back) = qemu_log.join().unwrap_or_default();
    if result.is_ok() && launch.debug && accelerator != Accelerator::Tcg && !fell_back {
        trace("using WHPX hardware acceleration");
    }
    let kernel_log =
        kernel_log_worker.map_or_else(Vec::new, |worker| worker.join().unwrap_or_default());
    if let Some(worker) = firmware_log_worker {
        let _ = worker.join();
    }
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

fn trace_kernel_log(
    mut reader: impl Read,
    mut diagnostics: impl Write,
    started: Instant,
) -> Vec<u8> {
    let mut buffer = [0; 8192];
    let mut line = Vec::new();
    let mut log = Vec::new();
    let mut first = true;
    let mut previous_phase = 0.0;
    let mut markers = [
        (
            b"Decompressing Linux...".as_slice(),
            "kernel decompressor output received",
            false,
        ),
        (
            b"Booting the kernel".as_slice(),
            "kernel decompressor handoff received",
            false,
        ),
    ];
    while let Ok(count) = reader.read(&mut buffer) {
        if count == 0 {
            break;
        }
        let received = started.elapsed().as_secs_f64();
        for fragment in buffer[..count].split_inclusive(|byte| *byte == b'\n') {
            line.extend_from_slice(fragment);
            for (marker, label, seen) in &mut markers {
                if !*seen && line.windows(marker.len()).any(|part| part == *marker) {
                    *seen = true;
                    let _ = diagnostics
                        .write_all(format!("debug: qemu +{received:.3}s {label}\n").as_bytes());
                }
            }
            if !fragment.ends_with(b"\n") && line.len() < 8192 {
                continue;
            }
            let text = String::from_utf8_lossy(&line);
            if let Some((guest_time, message)) = kernel_log_entry(text.trim_end()) {
                if first {
                    first = false;
                    let _ = diagnostics.write_all(format!(
                    "debug: qemu +{received:.3}s first kernel serial line received (guest +{guest_time:.3}s)\n"
                ).as_bytes());
                }
                if let Some(phase) = message.strip_prefix("assistant-boot: ") {
                    if phase == "initramfs entry" {
                        let _ = diagnostics.write_all(
                            format!("debug: qemu +{received:.3}s initramfs entry received\n")
                                .as_bytes(),
                        );
                    }
                    let gap_ms = (guest_time - previous_phase) * 1000.0;
                    let _ = diagnostics.write_all(format!(
                    "debug: guest +{guest_time:.3}s ({gap_ms:+.1} ms) {phase} [host +{received:.3}s]\n"
                ).as_bytes());
                    previous_phase = guest_time;
                    line.clear();
                    continue;
                }
                if let Some(profile) = message.strip_prefix("assistant-boot-profile: ") {
                    let _ = diagnostics
                        .write_all(format!("debug: boot-profile {profile}\n").as_bytes());
                    line.clear();
                    continue;
                }
            }
            log.extend_from_slice(&line);
            if log.len() > 64 << 10 {
                log.drain(..log.len() - (64 << 10));
            }
            line.clear();
        }
    }
    log.extend_from_slice(&line);
    for (_, label, seen) in markers {
        if !seen {
            let _ = diagnostics
                .write_all(format!("debug: boot-profile marker unavailable: {label}\n").as_bytes());
        }
    }
    log
}

fn trace_firmware_log(reader: impl Read, mut diagnostics: impl Write, started: Instant) {
    let mut reader = BufReader::new(reader);
    let mut line = Vec::new();
    let mut first = true;
    let mut last = None;
    while reader
        .by_ref()
        .take(8192)
        .read_until(b'\n', &mut line)
        .is_ok()
        && !line.is_empty()
    {
        let received = started.elapsed().as_secs_f64();
        let text = String::from_utf8_lossy(&line);
        let text = text.trim();
        if !text.is_empty() {
            if first || text.starts_with("Booting from ") {
                let _ = diagnostics.write_all(
                    format!("debug: firmware [host +{received:.3}s] {text}\n").as_bytes(),
                );
            }
            first = false;
            last = Some((received, text.to_owned()));
        }
        line.clear();
    }
    if let Some((received, text)) = last {
        let _ = diagnostics.write_all(
            format!("debug: firmware [host +{received:.3}s] last line: {text}\n").as_bytes(),
        );
    } else {
        let _ = diagnostics.write_all(b"debug: firmware no debug port output received\n");
    }
}

fn kernel_log_entry(line: &str) -> Option<(f64, &str)> {
    let (stamp, message) = line.trim_start().strip_prefix('[')?.split_once(']')?;
    let time: f64 = stamp.trim().parse().ok()?;
    time.is_finite().then_some((time, message.trim_start()))
}

fn qemu_diagnostics(
    reader: impl Read,
    mut diagnostics: impl Write,
    accelerator: Accelerator,
    whpx_failed: &AtomicBool,
) -> (Vec<u8>, bool) {
    const TCG_WARNING: &str =
        "warning: QEMU is using TCG software emulation; CPU-intensive workloads may be slower.";
    if accelerator == Accelerator::Tcg {
        let _ = writeln!(diagnostics, "{TCG_WARNING}");
    }

    let mut reader = BufReader::new(reader);
    let mut line = Vec::new();
    let mut log = Vec::new();
    let mut whpx_error = None;
    let mut fell_back = false;
    // QEMU chooses the fallback before starting the guest. Surface that choice
    // immediately, including for sessions that stay open indefinitely.
    while reader
        .by_ref()
        .take(8192)
        .read_until(b'\n', &mut line)
        .is_ok()
        && !line.is_empty()
    {
        let text = String::from_utf8_lossy(&line);
        let text = text.trim();
        if accelerator != Accelerator::Tcg
            && !fell_back
            && text.contains("WHPX: Unexpected VP exit code")
        {
            whpx_failed.store(true, Relaxed);
        }
        if accelerator == Accelerator::PreferWhpx && !fell_back {
            if let Some((_, reason)) = text.split_once("WHPX: ") {
                whpx_error = Some(reason.to_owned());
            } else if whpx_error.is_none()
                && (text.ends_with("invalid accelerator whpx")
                    || text.contains("failed to initialize whpx:"))
            {
                whpx_error = Some(text.to_owned());
            }
            if text.ends_with("falling back to tcg") {
                fell_back = true;
                let reason = whpx_error.as_deref().unwrap_or("initialization failed");
                let _ = writeln!(diagnostics, "{TCG_WARNING} WHPX unavailable: {reason}");
            }
        }
        log.extend_from_slice(&line);
        if log.len() > 64 << 10 {
            log.drain(..log.len() - (64 << 10));
        }
        line.clear();
    }
    (log, fell_back)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reports_guest_phase_deltas_and_preserves_kernel_diagnostics() {
        let log = "firmware\r\n[    0.000000] Linux version 6.12\r\n\
                   [    1.000000] assistant-boot: initramfs entry\r\n\
                   [    1.025000] assistant-boot: base root mounted\r\n\
                   [    2.001000] reboot: Power down\r\n";
        let mut debug = Vec::new();
        let details = trace_kernel_log(log.as_bytes(), &mut debug, Instant::now());
        assert_eq!(details, b"firmware\r\n[    0.000000] Linux version 6.12\r\n[    2.001000] reboot: Power down\r\n");
        let debug = String::from_utf8(debug).unwrap();
        assert!(debug.contains("first kernel serial line received (guest +0.000s)"));
        assert!(debug.contains("initramfs entry received"));
        assert!(debug.contains("guest +1.000s (+1000.0 ms) initramfs entry"));
        assert!(debug.contains("guest +1.025s (+25.0 ms) base root mounted"));
    }

    #[test]
    fn prefers_whpx_only_on_windows() {
        assert_eq!(
            Accelerator::select("", true).unwrap().machine(),
            "q35,accel=whpx:tcg"
        );
        assert_eq!(
            Accelerator::select("auto", false).unwrap(),
            Accelerator::Tcg
        );
        assert_eq!(Accelerator::select("tcg", true).unwrap(), Accelerator::Tcg);
        assert_eq!(
            Accelerator::select("whpx", true).unwrap(),
            Accelerator::Whpx
        );
        assert!(Accelerator::select("whpx", false).is_err());
        assert!(Accelerator::select("other", true).is_err());
    }

    #[test]
    fn warns_once_and_preserves_the_whpx_failure_reason() {
        let log = b"qemu: WHPX: No accelerator found\r\nqemu: failed to initialize whpx: No space left on device\r\nqemu: falling back to tcg\r\nqemu: falling back to tcg\r\n";
        let mut warnings = Vec::new();
        let (captured, fell_back) = qemu_diagnostics(
            &log[..],
            &mut warnings,
            Accelerator::PreferWhpx,
            &AtomicBool::new(false),
        );
        assert_eq!(captured, log);
        assert!(fell_back);
        let warnings = String::from_utf8(warnings).unwrap();
        assert_eq!(warnings.matches("TCG software emulation").count(), 1);
        assert!(warnings.contains("WHPX unavailable: No accelerator found"));
    }

    #[test]
    fn warns_when_tcg_is_selected_without_whpx() {
        let log = b"other QEMU diagnostic\n";
        let mut warnings = Vec::new();
        let (_, fell_back) = qemu_diagnostics(
            &log[..],
            &mut warnings,
            Accelerator::Tcg,
            &AtomicBool::new(false),
        );
        assert!(!fell_back);
        assert!(
            String::from_utf8(warnings)
                .unwrap()
                .contains("TCG software emulation")
        );

        let mut warnings = Vec::new();
        let (_, fell_back) = qemu_diagnostics(
            &log[..],
            &mut warnings,
            Accelerator::PreferWhpx,
            &AtomicBool::new(false),
        );
        assert!(!fell_back);
        assert!(warnings.is_empty());
    }

    #[test]
    fn retries_an_automatic_whpx_failure_only_before_the_guest_is_ready() {
        let mut attempt = Attempt::new(Accelerator::PreferWhpx);
        let stop = AtomicBool::new(false);
        assert!(!attempt.can_retry(&stop));

        let log = b"qemu: WHPX: Unexpected VP exit code 4\r\n";
        qemu_diagnostics(
            &log[..],
            io::sink(),
            attempt.accelerator,
            &attempt.whpx_failed,
        );
        assert!(attempt.can_retry(&stop));
        assert!(!attempt.can_retry(&AtomicBool::new(true)));

        attempt.ready = true;
        assert!(!attempt.can_retry(&stop));
        attempt.ready = false;
        attempt.accelerator = Accelerator::Whpx;
        assert!(!attempt.can_retry(&stop));
    }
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

fn cache_home() -> Option<PathBuf> {
    #[cfg(windows)]
    return std::env::var_os("LOCALAPPDATA")
        .filter(|path| !path.is_empty())
        .map(|path| PathBuf::from(path).join("assistant-sandbox"));
    #[cfg(not(windows))]
    None
}

fn publish_assets(
    destination: &Path,
    required: &[&str],
    write: impl FnOnce(&Path) -> io::Result<()>,
) -> io::Result<PathBuf> {
    let ready = || {
        required
            .iter()
            .all(|entry| destination.join(entry).is_file())
    };
    if !ready() {
        let parent = destination
            .parent()
            .ok_or_else(|| invalid("missing cache directory"))?;
        fs::create_dir_all(parent)?;
        let stage = tempfile::Builder::new()
            .prefix(".prepare-")
            .tempdir_in(parent)?;
        write(stage.path())?;
        if !required
            .iter()
            .all(|entry| stage.path().join(entry).is_file())
        {
            return Err(invalid("incomplete QEMU assets"));
        }
        if let Err(err) = fs::rename(stage.path(), destination)
            && !ready()
        {
            return Err(err);
        }
    }
    destination.canonicalize()
}

#[cfg(test)]
#[test]
fn publishes_complete_assets_and_reuses_them() {
    let work = tempfile::tempdir().unwrap();
    let cache = work.path().join("cache");
    let write = |directory: &Path| fs::write(directory.join("root.qcow2"), b"root");

    let partial = publish_assets(&cache, &["root.qcow2", "bzImage"], write);
    assert!(partial.is_err());
    assert!(!cache.exists());

    publish_assets(&cache, &["root.qcow2", "bzImage"], |directory| {
        write(directory)?;
        fs::write(directory.join("bzImage"), b"kernel")
    })
    .unwrap();
    publish_assets(&cache, &["root.qcow2", "bzImage"], |_| {
        panic!("prepared assets should be reused")
    })
    .unwrap();
}

fn write_base(assets: &Assets, directory: &Path) -> io::Result<()> {
    fs::write(
        directory.join("bzImage"),
        assets.unpack("qemu_kernel", 32 << 20)?,
    )?;
    assets.copy_root(File::create(directory.join("root.qcow2"))?)
}

fn prepare_image(assets: &Assets, cache: &Path) -> io::Result<PathBuf> {
    publish_assets(
        &cache.join("qemu-images").join(&assets.cache_key),
        &["root.qcow2", "bzImage"],
        |directory| write_base(assets, directory),
    )
}

fn prepare_engine(engine: &Path, cache: &Path) -> io::Result<PathBuf> {
    let engine = engine.canonicalize()?;
    let file = File::open(&engine)?;
    let metadata = file.metadata()?;
    if !metadata.is_file() {
        return Err(invalid("expected a QEMU engine archive"));
    }
    let key = crate::assets::file_key(&engine, &metadata)?;
    let directory = publish_assets(
        &cache.join("qemu-engines").join(key),
        &["qemu-system-x86_64.exe", "share/bios-256k.bin"],
        |directory| {
            let mut archive = tar::Archive::new(flate2::read::GzDecoder::new(file));
            archive.set_preserve_permissions(false);
            for member in archive.entries()? {
                let mut member = member?;
                if !member.header().entry_type().is_file() || !member.unpack_in(directory)? {
                    return Err(invalid("invalid entry in QEMU engine archive"));
                }
            }
            Ok(())
        },
    )?;
    Ok(directory.join("qemu-system-x86_64.exe"))
}

pub(super) fn prepare_cached(bundle: Option<&Path>, engine: Option<&Path>) -> io::Result<()> {
    let cache = cache_home().ok_or_else(|| invalid("set LOCALAPPDATA to a writable directory"))?;
    if let Some(bundle) = bundle {
        prepare_image(&Assets::open(bundle)?, &cache)?;
    }
    if let Some(engine) = engine {
        prepare_engine(engine, &cache)?;
    }
    Ok(())
}

fn executable(launch: &Launch, cache: Option<&Path>) -> io::Result<PathBuf> {
    if let Some(path) = std::env::var_os("ASSISTANT_SANDBOX_QEMU") {
        if !path.is_empty() {
            return PathBuf::from(path).canonicalize();
        }
    }
    if cfg!(windows) {
        let engine = launch.qemu_engine.clone().or_else(|| {
            std::env::var_os("ASSISTANT_SANDBOX_QEMU_ENGINE").filter(|path| !path.is_empty()).map(PathBuf::from)
        }).ok_or_else(|| invalid("use engines pull or set ASSISTANT_SANDBOX_QEMU_ENGINE to the QEMU engine archive"))?;
        let cache = cache.ok_or_else(|| invalid("set LOCALAPPDATA to a writable directory"))?;
        prepare_engine(&engine, cache)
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
    validate_disk(path)
}

fn validate_disk(path: &Path) -> io::Result<()> {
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
    fn socket(command: &mut Command, id: &str) -> io::Result<Self> {
        let socket = TcpListener::bind(("127.0.0.1", 0))?;
        socket.set_nonblocking(true)?;
        let port = socket.local_addr()?.port();
        command.args([
            "-chardev",
            &format!("socket,id={id},host=127.0.0.1,port={port},nodelay=on"),
        ]);
        Ok(Self(socket))
    }

    fn firmware(command: &mut Command) -> io::Result<Self> {
        let channel = Self::socket(command, "firmware-log")?;
        command.args(["-device", "isa-debugcon,iobase=0x402,chardev=firmware-log"]);
        Ok(channel)
    }

    fn add(command: &mut Command, id: &str, serial: bool) -> io::Result<Self> {
        let channel = Self::socket(command, id)?;
        if serial {
            command.args(["-serial", &format!("chardev:{id}")]);
        } else {
            command.args([
                "-device",
                &format!("virtserialport,chardev={id},name=assistant-{id}"),
            ]);
        }
        Ok(channel)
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
                    // Winsock accepts sockets in the listener's nonblocking mode.
                    // The console workers require blocking reads.
                    socket.set_nonblocking(false)?;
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
    stop: &AtomicBool,
    whpx_failed: &AtomicBool,
) -> io::Result<String> {
    let mut data = Vec::new();
    loop {
        if whpx_failed.load(Relaxed) {
            return Err(io::Error::other("WHPX stopped running the guest"));
        }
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
