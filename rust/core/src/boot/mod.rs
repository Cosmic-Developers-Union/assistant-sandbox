// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use std::{
    fmt::Write as _,
    fs,
    io::{self, BufWriter, Write},
    path::Path,
};

use assistant_sandbox_protocol::{Launch, Mode, Shell};

use crate::assets::Assets;

pub const WORKSPACE: &str = "/root/workspace";
const SHELL_PROMPT: &str = "sandbox:${PWD}\\$ ";

#[derive(Clone, Copy)]
pub enum Machine<'a> {
    #[cfg(target_os = "linux")]
    Uml,
    Qemu {
        share_token: Option<&'a str>,
        network_token: Option<&'a str>,
    },
}

#[cfg(target_os = "linux")]
pub fn write_kernel(assets: &Assets, work: &Path) -> io::Result<()> {
    use std::os::unix::fs::{OpenOptionsExt, PermissionsExt};
    let mut kernel = assets.unpack("kernel", 32 << 20)?;
    let interpreter = b"/lib64/ld-linux-x86-64.so.2\0";
    let mut offsets = kernel
        .windows(interpreter.len())
        .enumerate()
        .filter_map(|(index, value)| (value == interpreter).then_some(index));
    let start = offsets
        .next()
        .filter(|_| offsets.next().is_none())
        .ok_or_else(|| io::Error::other("invalid UML interpreter"))?;
    kernel[start..start + interpreter.len()].fill(0);
    kernel[start..start + b"./assistant-ld.so".len()].copy_from_slice(b"./assistant-ld.so");
    for (name, contents, mode) in [
        ("linux", kernel, 0o700),
        ("assistant-ld.so", assets.unpack("loader", 2 << 20)?, 0o700),
        ("libc.so.6", assets.unpack("libc", 4 << 20)?, 0o600),
    ] {
        fs::OpenOptions::new()
            .write(true)
            .create_new(true)
            .mode(mode)
            .open(work.join(name))?
            .write_all(&contents)?;
        fs::set_permissions(work.join(name), fs::Permissions::from_mode(mode))?;
    }

    Ok(())
}

pub fn write(
    assets: &Assets,
    machine: Machine<'_>,
    work: &Path,
    launch: &Launch,
    filesystem: &str,
    mounts: &[(&str, &str)],
    imported: Option<&[u8]>,
) -> io::Result<()> {
    let mut image = Archive {
        writer: BufWriter::new(fs::File::create(work.join("guest.cpio"))?),
        inode: 0,
    };
    for dir in [
        "bin", "dev", "root", "lower", "state", "defaults", "updates",
    ] {
        image.add(dir, 0o040755, 0, 0, &[])?;
    }
    image.add(
        "bin/busybox",
        0o100755,
        0,
        0,
        &assets.unpack("bootstrap", 8 << 20)?,
    )?;
    image.add("assistant-agent", 0o100755, 0, 0, &assets.bytes("agent")?)?;
    let prompt = format!("\nPS1={}\n", quote(SHELL_PROMPT));
    image.add("assistant-prompt", 0o100644, 0, 0, prompt.as_bytes())?;
    image.add("xterm-ghostty", 0o100644, 0, 0, &assets.bytes("terminfo")?)?;
    for (name, major, minor) in [
        ("console", 5, 1),
        ("tty", 5, 0),
        ("tty1", 4, 1),
        ("tty2", 4, 2),
        ("tty3", 4, 3),
        ("null", 1, 3),
        ("zero", 1, 5),
        ("full", 1, 7),
        ("random", 1, 8),
        ("urandom", 1, 9),
    ] {
        image.add(&format!("dev/{name}"), 0o020666, major, minor, &[])?;
    }
    image.add("dev/ubda", 0o060600, 98, 0, &[])?;
    image.add("dev/ubdb", 0o060600, 98, 16, &[])?;
    let trace = launch.debug && matches!(machine, Machine::Qemu { .. });
    if trace {
        image.add("dev/kmsg", 0o020600, 1, 11, &[])?;
    }
    #[cfg(target_os = "linux")]
    if launch.update_layer.is_some() && matches!(machine, Machine::Uml) {
        let index = mounts.len() + 2;
        let letter = (b'a' + index as u8) as char;
        image.add(
            &format!("dev/ubd{letter}"),
            0o060600,
            98,
            16 * index as u32,
            &[],
        )?;
    }
    if let Some(data) = imported {
        image.add("assistant-import.tar", 0o100600, 0, 0, data)?;
    }

    let mut init = String::from("#!/bin/busybox sh\nset -e\n");
    phase(&mut init, trace, "initramfs entry");
    let drive = match machine {
        #[cfg(target_os = "linux")]
        Machine::Uml => "ubd",
        Machine::Qemu { .. } => {
            init.push_str("/bin/busybox mount -t devtmpfs devtmpfs /dev\n");
            "vd"
        }
    };
    phase(&mut init, trace, "early device mount ready");
    writeln!(
        init,
        "/bin/busybox mount -t ext4 -o ro,noload /dev/{drive}a /lower"
    )
    .unwrap();
    phase(&mut init, trace, "base root mounted");
    init.push_str(include_str!("shell-defaults.sh"));
    phase(&mut init, trace, "shell defaults ready");
    match filesystem {
        "btrfs" | "auto" => {
            if filesystem == "auto" {
                writeln!(init, "if /bin/busybox mount -t ext4 /dev/{drive}b /state 2>/dev/null; then\n    upper=/state/upper\n    work=/state/work\nelse").unwrap();
            }
            writeln!(init, "/bin/busybox mount -t btrfs -o subvolid=5 /dev/{drive}b /state\nupper=/state/assistant-system/upper\nwork=/state/assistant-system/work").unwrap();
            if filesystem == "auto" {
                init.push_str("fi\n");
            }
        }
        _ => {
            writeln!(init, "/bin/busybox mount -t ext4 /dev/{drive}b /state\nupper=/state/upper\nwork=/state/work").unwrap();
        }
    }
    phase(&mut init, trace, "writable system layer mounted");
    init.push_str("layers=/defaults:/lower\nagent=/assistant-agent\n");
    if launch.update_layer.is_some() {
        let letter = (b'c' + mounts.len() as u8) as char;
        writeln!(init, "/bin/busybox mount -t ext4 -o ro,noload /dev/{drive}{letter} /updates 2>/dev/null || /bin/busybox mount -t btrfs -o ro,nologreplay,subvolid=5 /dev/{drive}{letter} /updates").unwrap();
        init.push_str("updates=/updates/upper\n[ -d \"$updates\" ] || updates=/updates/assistant-system/upper\n[ -d \"$updates\" ]\nlayers=/defaults:$updates:/lower\nif [ -x \"$updates/usr/lib/assistant-sandbox/guest-agent\" ]; then\n    agent=$updates/usr/lib/assistant-sandbox/guest-agent\nfi\n");
        phase(&mut init, trace, "APT update layer mounted");
    }
    init.push_str("/bin/busybox mkdir -p \"$upper\" \"$work\"\n/bin/busybox mount -t overlay -o lowerdir=$layers,upperdir=$upper,workdir=$work overlay /root\n");
    phase(&mut init, trace, "overlay root mounted");
    init.push_str(include_str!("init.sh"));
    phase(&mut init, trace, "guest bootstrap files ready");
    init.push_str("exec /bin/busybox switch_root /root /bin/sh /run/assistant-sandbox/session\n");
    image.add(
        "assistant-session",
        0o100600,
        0,
        0,
        session(machine, launch, mounts, imported.is_some(), trace).as_bytes(),
    )?;
    image.add("init", 0o100755, 0, 0, init.as_bytes())?;
    image.add("TRAILER!!!", 0, 0, 0, &[])?;
    image.writer.flush()
}

fn session(
    machine: Machine<'_>,
    launch: &Launch,
    mounts: &[(&str, &str)],
    migration: bool,
    trace: bool,
) -> String {
    let shell = match launch.shell {
        Shell::Bash => "/bin/bash",
        Shell::Sh => "/bin/sh",
    };
    let term = if launch.mode == Mode::Terminal {
        if launch.term.is_empty() || launch.term == "dumb" {
            "xterm-256color"
        } else {
            &launch.term
        }
    } else {
        "dumb"
    };
    let mut script = String::from("set -e\n");
    phase(&mut script, trace, "guest shell entered");
    script.push_str(include_str!("session.sh"));
    phase(&mut script, trace, "guest system mounts ready");
    let (drive, tty) = match machine {
        #[cfg(target_os = "linux")]
        Machine::Uml => {
            script.push_str(include_str!("session-uml.sh"));
            ("ubd", "/dev/tty1")
        }
        Machine::Qemu { .. } => {
            script.push_str(include_str!("session-qemu.sh"));
            ("vd", "/dev/ttyS0")
        }
    };
    phase(&mut script, trace, "virtio ports ready");
    writeln!(script, "export PS1={}", quote(SHELL_PROMPT)).unwrap();
    writeln!(script, "export SHELL={} TERM={}", quote(shell), quote(term)).unwrap();
    if launch.directory.is_some() {
        let ro = if launch.read_only { ",ro" } else { "" };
        if let Machine::Qemu {
            share_token: Some(token),
            ..
        } = machine
        {
            writeln!(script, "/run/assistant-sandbox/agent --share {token} &\nwhile [ ! -S /run/assistant-sandbox/workspace.9p ]; do kill -0 \"$!\" || exit 125; bb sleep 0.02; done\nbb mount -t 9p -o trans=unix,version=9p2000.L,access=any,cache=none,msize=16384,nodev,nosuid{ro} /run/assistant-sandbox/workspace.9p {WORKSPACE}").unwrap();
        } else {
            writeln!(script, "exec 7<>/dev/assistant-share\nbb mount -t 9p -o trans=fd,rfdno=7,wfdno=7,version=9p2000.L,access=any,cache=none,msize=16384,nodev,nosuid{ro} workspace {WORKSPACE}\nexec 7>&-").unwrap();
        }
    } else if !mounts.iter().any(|(target, _)| *target == WORKSPACE) {
        writeln!(
            script,
            "bb mount -t tmpfs -o mode=0755,nosuid,nodev workspace {WORKSPACE}"
        )
        .unwrap();
    }
    phase(&mut script, trace, "workspace setup complete");
    if !mounts.iter().any(|(target, _)| *target == "/tmp") {
        script.push_str("bb mount -t tmpfs -o mode=1777,nosuid,nodev tmpfs /tmp\n");
    }
    for (index, (target, filesystem)) in mounts.iter().enumerate() {
        let target = quote(target);
        let letter = (b'c' + index as u8) as char;
        writeln!(script, "bb mkdir -p {target}").unwrap();
        if *filesystem == "auto" {
            writeln!(script, "bb mount -t ext4 -o nosuid,nodev /dev/{drive}{letter} {target} 2>/dev/null || bb mount -t btrfs -o nosuid,nodev /dev/{drive}{letter} {target}").unwrap();
        } else {
            writeln!(
                script,
                "bb mount -t {filesystem} -o nosuid,nodev /dev/{drive}{letter} {target}"
            )
            .unwrap();
        }
    }
    if !mounts.is_empty() {
        phase(&mut script, trace, "data volumes mounted");
    }
    script.push_str("bb mkdir -p \"$XDG_CONFIG_HOME\" \"$XDG_DATA_HOME\" \"$XDG_STATE_HOME/bash\" \"$XDG_CACHE_HOME\"\n");
    script.push_str("bb ip link set lo up\n");
    phase(&mut script, trace, "loopback ready");
    script.push_str("/run/assistant-sandbox/agent --apt &\nwhile [ ! -f /run/assistant-sandbox/apt-ready ]; do kill -0 \"$!\" || exit 125; bb sleep 0.02; done\nexport http_proxy=http://127.0.0.1:18443\n");
    phase(&mut script, trace, "APT relay ready");
    script.push_str("export no_proxy=127.0.0.1,localhost,::1 NO_PROXY=127.0.0.1,localhost,::1\n");
    if !launch.allow_egress.is_empty() {
        script.push_str("export ASSISTANT_SANDBOX_HTTPS=1 https_proxy=http://127.0.0.1:18444 HTTPS_PROXY=http://127.0.0.1:18444\n");
    }
    if !launch.allow_egress.is_empty() || !launch.publish.is_empty() {
        let token = match machine {
            Machine::Qemu {
                network_token: Some(token),
                ..
            } => token,
            _ => "",
        };
        writeln!(script, "/run/assistant-sandbox/agent --network {token} &").unwrap();
        script.push_str("while [ ! -f /run/assistant-sandbox/network-ready ]; do kill -0 \"$!\" || exit 125; bb sleep 0.02; done\n");
        phase(&mut script, trace, "network relay ready");
    }
    if launch.mode != Mode::Terminal {
        script.push_str("export DEBIAN_FRONTEND=noninteractive\n");
        #[cfg(target_os = "linux")]
        if matches!(machine, Machine::Uml) {
            script.push_str("bb stty -F /dev/tty1 -opost\nbb stty -F /dev/tty2 -opost\n");
        }
    }
    let input = if matches!(machine, Machine::Qemu { .. })
        && !matches!(launch.mode, Mode::Terminal | Mode::Command)
    {
        script.push_str("exec 6</dev/assistant-input\n");
        "/run/assistant-sandbox/agent --input <&6 | "
    } else {
        ""
    };
    let source = if input.is_empty() {
        " </dev/assistant-input"
    } else {
        ""
    };
    writeln!(script, "cd {WORKSPACE}").unwrap();
    phase(&mut script, trace, "guest control channel ready");
    script.push_str("printf 'READY\\n' >\"$control\"\n");
    if migration {
        script.push_str("IFS= read -r activation <\"$control\"\n[ \"$activation\" = COMMITTED ]\n");
    }
    let flags = if launch.shell == Shell::Bash {
        " --noprofile --norc"
    } else {
        ""
    };
    if launch.mode == Mode::Exec {
        script.push_str("export DISPLAY=:0 MOZ_DISABLE_CONTENT_SANDBOX=1 MOZ_DISABLE_RDD_SANDBOX=1 MOZ_DISABLE_GPU_SANDBOX=1\n");
    }
    script.push_str("set +e\n");
    match launch.mode {
        Mode::Terminal => writeln!(script, "bb setsid -c {shell} -i <>{tty} >&0 2>&0").unwrap(),
        Mode::Command => writeln!(script, "{shell}{flags} -c {} </dev/null >\"$output\" 2>\"$diagnostic\"", quote(&launch.script)).unwrap(),
        Mode::Script => writeln!(script, "{input}{shell}{flags} -s{source} >\"$output\" 2>\"$diagnostic\"").unwrap(),
        Mode::Exec => writeln!(script, "{input}dbus-run-session -- /run/assistant-sandbox/agent{source} >\"$output\" 2>\"$diagnostic\"").unwrap(),
    }
    script.push_str("code=$?\n");
    if trace {
        script.push_str(include_str!("boot-profile.sh"));
    }
    script.push_str("bb sync\n");
    match machine {
        #[cfg(target_os = "linux")]
        Machine::Uml => script.push_str("printf '%s\\n' \"$code\" >/proc/exitcode\n"),
        Machine::Qemu { .. } => script.push_str("printf 'EXIT %s\\n' \"$code\" >\"$control\"\n"),
    }
    script.push_str("bb poweroff -f\n");
    script
}

fn phase(script: &mut String, enabled: bool, label: &str) {
    if enabled {
        // Kernel log timestamps provide the guest clock without spawning a timer process.
        writeln!(
            script,
            "printf '<3>assistant-boot: %s\\n' {} 2>/dev/null >/dev/kmsg || :",
            quote(label)
        )
        .unwrap();
    }
}

fn quote(value: &str) -> String {
    format!("'{}'", value.replace('\'', "'\\''"))
}

struct Archive {
    writer: BufWriter<fs::File>,
    inode: u32,
}

impl Archive {
    fn add(
        &mut self,
        name: &str,
        mode: u32,
        major: u32,
        minor: u32,
        data: &[u8],
    ) -> io::Result<()> {
        self.inode += 1;
        let name_size = name.len() + 1;
        let size = data.len();
        write!(
            self.writer,
            "070701{:08x}{mode:08x}00000000000000000000000100000000{size:08x}0000000000000000{major:08x}{minor:08x}{name_size:08x}00000000{name}\0",
            self.inode
        )?;
        let padding = [0; 3];
        self.writer
            .write_all(&padding[..(110 + name_size).wrapping_neg() & 3])?;
        self.writer.write_all(data)?;
        self.writer.write_all(&padding[..size.wrapping_neg() & 3])
    }
}
