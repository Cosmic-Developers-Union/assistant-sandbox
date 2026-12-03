mod archive;
mod assets;
#[cfg(target_os = "linux")]
mod block;
mod boot;
#[cfg(target_os = "linux")]
mod migration;
mod network;
mod qemu;
#[cfg_attr(windows, path = "share_windows.rs")]
mod share;
mod share_wire;
#[cfg(target_os = "linux")]
mod uml;

use std::{
    collections::BTreeSet,
    fs::{self, File, OpenOptions},
    io::{self, Read, Write},
    path::{Component, Path, PathBuf},
    process::ExitCode,
    sync::atomic::{AtomicBool, Ordering::Relaxed},
};

use assets::Assets;
use assistant_sandbox_protocol::Launch;

static STOP: AtomicBool = AtomicBool::new(false);

#[cfg(unix)]
extern "C" fn stop(_: libc::c_int) {
    STOP.store(true, Relaxed);
}

fn stopped() -> bool {
    STOP.load(Relaxed)
}

fn main() -> ExitCode {
    if std::env::args_os().nth(1).as_deref() == Some(std::ffi::OsStr::new("--describe-sdk")) {
        println!("{}", assistant_sandbox_protocol::describe());
        return ExitCode::SUCCESS;
    }
    // The runner is single-purpose. Its signal handlers only set a flag.
    #[cfg(unix)]
    unsafe {
        libc::signal(libc::SIGINT, stop as *const () as libc::sighandler_t);
        libc::signal(libc::SIGTERM, stop as *const () as libc::sighandler_t);
    }
    match run() {
        Ok(code) => ExitCode::from(u8::try_from(code).unwrap_or(1)),
        Err(error) => {
            if let Some(path) = std::env::args_os().nth(3) {
                let mut options = OpenOptions::new();
                options.write(true).create_new(true);
                #[cfg(unix)]
                {
                    use std::os::unix::fs::OpenOptionsExt;
                    options.mode(0o600);
                }
                let _ = options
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
    let configuration = Path::new(&configuration);
    let scratch = configuration
        .parent()
        .filter(|path| !path.as_os_str().is_empty())
        .unwrap_or(Path::new("."));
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
    match engine(&launch.engine)? {
        #[cfg(target_os = "linux")]
        "uml" => uml::run(&assets, &launch, memory, scratch),
        _ => qemu::run(&assets, &launch, memory, scratch),
    }
}

fn engine(requested: &str) -> io::Result<&str> {
    match requested {
        "" | "auto" if cfg!(target_os = "linux") => Ok("uml"),
        "" | "auto" | "qemu" => Ok("qemu"),
        "uml" if cfg!(target_os = "linux") => Ok("uml"),
        _ => Err(invalid("unavailable sandbox engine")),
    }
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

fn collect_log(mut reader: impl Read) -> Vec<u8> {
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

fn copy_output(mut reader: impl Read, mut writer: impl Write) -> io::Result<()> {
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

fn invalid(message: impl Into<String>) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidInput, message.into())
}
