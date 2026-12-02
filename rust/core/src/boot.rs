use std::{
    fmt::Write as _,
    fs,
    io::{self, BufWriter, Write},
    os::unix::fs::{OpenOptionsExt, PermissionsExt},
    path::Path,
};

use assistant_sandbox_protocol::{Launch, Mode, Shell};

use crate::assets::Assets;

pub const WORKSPACE: &str = "/root/workspace";

pub fn write(
    assets: &Assets,
    work: &Path,
    launch: &Launch,
    filesystem: &str,
    mounts: &[(&str, &str)],
    imported: Option<&[u8]>,
) -> io::Result<()> {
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

    let mut image = Archive {
        writer: BufWriter::new(fs::File::create(work.join("guest.cpio"))?),
        inode: 0,
    };
    for dir in ["bin", "dev", "root", "lower", "state"] {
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
    if let Some(data) = imported {
        image.add("assistant-import.tar", 0o100600, 0, 0, data)?;
    }

    let mut init = String::from(
        "#!/bin/busybox sh\nset -e\n/bin/busybox mount -t ext4 -o ro,noload /dev/ubda /lower\n",
    );
    if filesystem == "btrfs" {
        init.push_str("/bin/busybox mount -t btrfs -o subvolid=5 /dev/ubdb /state\n/bin/busybox mkdir -p /state/assistant-system/upper /state/assistant-system/work\n/bin/busybox mount -t overlay -o lowerdir=/lower,upperdir=/state/assistant-system/upper,workdir=/state/assistant-system/work overlay /root\n");
    } else {
        init.push_str("/bin/busybox mount -t ext4 /dev/ubdb /state\n/bin/busybox mount -t overlay -o lowerdir=/lower,upperdir=/state/upper,workdir=/state/work overlay /root\n");
    }
    init.push_str(include_str!("init.sh"));
    image.add(
        "assistant-session",
        0o100600,
        0,
        0,
        session(launch, mounts, imported.is_some()).as_bytes(),
    )?;
    image.add("init", 0o100755, 0, 0, init.as_bytes())?;
    image.add("TRAILER!!!", 0, 0, 0, &[])?;
    image.writer.flush()
}

fn session(launch: &Launch, mounts: &[(&str, &str)], migration: bool) -> String {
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
    let mut script = String::from(include_str!("session.sh"));
    writeln!(script, "export SHELL={} TERM={}", quote(shell), quote(term)).unwrap();
    if launch.directory.is_some() {
        let ro = if launch.read_only { ",ro" } else { "" };
        writeln!(script, "exec 7<>/dev/assistant-share\nbb mount -t 9p -o trans=fd,rfdno=7,wfdno=7,version=9p2000.L,access=any,cache=none,msize=16384,nodev,nosuid{ro} workspace {WORKSPACE}\nexec 7>&-").unwrap();
    } else if !mounts.iter().any(|(target, _)| *target == WORKSPACE) {
        writeln!(
            script,
            "bb mount -t tmpfs -o mode=0755,nosuid,nodev workspace {WORKSPACE}"
        )
        .unwrap();
    }
    if !mounts.iter().any(|(target, _)| *target == "/tmp") {
        script.push_str("bb mount -t tmpfs -o mode=1777,nosuid,nodev tmpfs /tmp\n");
    }
    for (index, (target, filesystem)) in mounts.iter().enumerate() {
        let target = quote(target);
        let drive = (b'c' + index as u8) as char;
        writeln!(script, "bb mkdir -p {target}\nbb mount -t {filesystem} -o nosuid,nodev /dev/ubd{drive} {target}").unwrap();
    }
    script.push_str("bb mkdir -p \"$XDG_CONFIG_HOME\" \"$XDG_DATA_HOME\" \"$XDG_STATE_HOME/bash\" \"$XDG_CACHE_HOME\"\n");
    script.push_str("bb ip link set lo up\n/run/assistant-sandbox/agent --apt &\nwhile [ ! -f /run/assistant-sandbox/apt-ready ]; do kill -0 \"$!\" || exit 125; bb sleep 0.02; done\nexport http_proxy=http://127.0.0.1:18443\n");
    if launch.mode != Mode::Terminal {
        script.push_str("export DEBIAN_FRONTEND=noninteractive\nbb stty -F /dev/tty1 -opost\nbb stty -F /dev/tty2 -opost\n");
    }
    writeln!(script, "cd {WORKSPACE}\nprintf 'READY\\n' >/dev/tty3").unwrap();
    if migration {
        script.push_str("IFS= read -r activation </dev/tty3\n[ \"$activation\" = COMMITTED ]\n");
    }
    let flags = if launch.shell == Shell::Bash {
        " --noprofile --norc"
    } else {
        ""
    };
    script.push_str("set +e\n");
    match launch.mode {
        Mode::Terminal => writeln!(script, "bb setsid -c {shell}{flags} -i <>/dev/tty1 >&0 2>&0").unwrap(),
        Mode::Command => writeln!(script, "{shell}{flags} -c {} </dev/null >/dev/tty1 2>/dev/tty2", quote(&launch.script)).unwrap(),
        Mode::Script => writeln!(script, "{shell}{flags} -s </dev/assistant-input >/dev/tty1 2>/dev/tty2").unwrap(),
        Mode::Exec => script.push_str("/run/assistant-sandbox/agent </dev/assistant-input >/dev/tty1 2>/dev/tty2\n"),
        Mode::Work => script.push_str("dbus-run-session -- /run/assistant-sandbox/agent --work </dev/assistant-input >/dev/tty1 2>/dev/tty2\n"),
    }
    script.push_str("code=$?\nbb sync\nprintf '%s\\n' \"$code\" >/proc/exitcode\nbb poweroff -f\n");
    script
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
