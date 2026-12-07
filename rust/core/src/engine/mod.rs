// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

mod qemu;
#[cfg(target_os = "linux")]
mod uml;

use std::{io, path::Path};

use assistant_sandbox_protocol::Launch;

use crate::{assets::Assets, invalid};

pub(super) fn prepare_qemu(bundle: Option<&Path>, engine: Option<&Path>) -> io::Result<()> {
    qemu::prepare_cached(bundle, engine)
}

pub(super) fn run(
    assets: &Assets,
    launch: &Launch,
    memory: u32,
    scratch: &Path,
    console: crate::runtime::GuestIo,
) -> io::Result<i32> {
    match launch.engine.as_str() {
        #[cfg(target_os = "linux")]
        "" | "auto" | "uml" => uml::run(assets, launch, memory, scratch, console),
        #[cfg(not(target_os = "linux"))]
        "" | "auto" => qemu::run(assets, launch, memory, scratch, console),
        "qemu" => qemu::run(assets, launch, memory, scratch, console),
        _ => Err(invalid("unavailable sandbox engine")),
    }
}
