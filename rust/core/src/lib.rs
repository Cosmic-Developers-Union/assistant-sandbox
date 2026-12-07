// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

mod archive;
mod assets;
mod boot;
mod engine;
mod network;
mod runtime;
mod session;
mod workspace;

use std::{
    collections::BTreeSet,
    fs,
    io::{self, Read, Write},
    path::{Component, Path, PathBuf},
};

use assets::Assets;
pub use assistant_sandbox_protocol::{Event, Launch, Mode, Outcome, Stream};
pub use runtime::{Completed, Console, capture};
pub use session::{Desktop, ExecOptions, Execution, Sandbox, ShellSession, Vnc};

pub fn prepare_qemu_assets(bundle: Option<&Path>, engine: Option<&Path>) -> io::Result<()> {
    engine::prepare_qemu(bundle, engine)
}

fn prepare(launch: &mut Launch) -> io::Result<u32> {
    let memory = launch.memory_mib.unwrap_or(4096);
    if !(256..=16_384).contains(&memory)
        || launch.mounts.len() + usize::from(launch.update_layer.is_some()) > 14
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
        .chain(launch.update_layer.iter_mut())
    {
        *disk = disk_path(disk)?;
        if let Some(workspace) = &launch.directory
            && disk.starts_with(workspace)
        {
            return Err(invalid("disk image must be outside the shared workspace"));
        }
    }
    if let Some(layer) = &launch.update_layer
        && (launch.system.as_ref() == Some(layer)
            || launch.mounts.iter().any(|mount| &mount.image == layer))
    {
        return Err(invalid("the update layer cannot also be a writable disk"));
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
