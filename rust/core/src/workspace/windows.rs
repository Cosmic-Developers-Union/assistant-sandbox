// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use cap_fs_ext::{
    DirExt, FollowSymlinks, MetadataExt, OpenOptionsFollowExt, OpenOptionsMaybeDirExt,
    SystemTimeSpec,
};
use cap_std::{
    ambient_authority,
    fs::{Dir, File, FileExt, Metadata, OpenOptions},
    time::SystemTime,
};
use std::{
    collections::HashMap,
    io::{self, Read, Write},
    os::windows::ffi::OsStrExt,
    path::{Path, PathBuf},
    time::{Duration, UNIX_EPOCH},
};
use windows_sys::Win32::Storage::FileSystem::FILE_ATTRIBUTE_REPARSE_POINT;
use windows_sys::Win32::Storage::FileSystem::GetDiskFreeSpaceExW;

use super::wire::{self, MAX_MESSAGE, Reply, Wire};

const WRITE_FLAGS: u32 = 3 | 0x200 | 0x400;
const REMOVE_DIR: u32 = 0x200;

pub struct Root {
    dir: Dir,
    path: PathBuf,
}

pub fn open(path: &Path) -> io::Result<Root> {
    Ok(Root {
        dir: Dir::open_ambient_dir(path, ambient_authority())?,
        path: path.to_owned(),
    })
}

pub fn serve(stream: impl Read + Write, root: Root, read_only: bool) -> io::Result<()> {
    let mut share = Share {
        root,
        read_only,
        fids: HashMap::new(),
        size: MAX_MESSAGE,
    };
    wire::serve(stream, |kind, wire| {
        share.request(kind, wire).map_err(linux_error)
    })
}

struct Fid {
    path: PathBuf,
    file: Option<File>,
}

struct Share {
    root: Root,
    read_only: bool,
    fids: HashMap<u32, Fid>,
    size: usize,
}

impl Share {
    fn request(&mut self, kind: u8, mut wire: Wire<'_>) -> io::Result<Vec<u8>> {
        if wire.len() + 7 > self.size {
            return Err(io::ErrorKind::InvalidData.into());
        }
        let mut reply = Vec::new();
        match kind {
            100 => {
                let size = wire.u32()? as usize;
                if size < 256 {
                    return Err(io::ErrorKind::InvalidInput.into());
                }
                self.size = size.min(MAX_MESSAGE);
                self.fids.clear();
                reply.u32(self.size as u32);
                let requested = wire.string()?;
                reply.string(if requested == b"9P2000.L" {
                    requested
                } else {
                    b"unknown"
                });
            }
            104 => {
                let id = wire.u32()?;
                let afid = wire.u32()?;
                let _ = wire.string()?;
                let name = wire.string()?;
                let _ = wire.u32()?;
                if afid != u32::MAX || !matches!(name, b"" | b"/") || self.fids.contains_key(&id) {
                    return Err(io::ErrorKind::InvalidInput.into());
                }
                self.insert(id, PathBuf::new(), None)?;
                qid(&mut reply, &self.root.dir.dir_metadata()?);
            }
            108 => {}
            110 => {
                let source = wire.u32()?;
                let target = wire.u32()?;
                let count = wire.u16()?;
                if count > 16 || (target != source && self.fids.contains_key(&target)) {
                    return Err(io::ErrorKind::InvalidInput.into());
                }
                let mut path = self.entry(source)?.path.clone();
                let mut ids = Vec::new();
                let mut walked = 0;
                for _ in 0..count {
                    match wire.string()? {
                        b"." => {}
                        b".." => {
                            path.pop();
                        }
                        value => path.push(component(value)?),
                    }
                    match self.info(&path) {
                        Ok(info) => qid(&mut ids, &info),
                        Err(err) if walked == 0 => return Err(err),
                        Err(_) => break,
                    }
                    walked += 1;
                }
                if walked == count {
                    self.insert(target, path, None)?;
                }
                reply.extend(walked.to_le_bytes());
                reply.extend(ids);
            }
            12 | 14 => {
                let id = wire.u32()?;
                let mut path = self.entry(id)?.path.clone();
                if kind == 14 {
                    path.push(component(wire.string()?)?);
                }
                let flags = wire.u32()?;
                let create = kind == 14;
                if create || flags & WRITE_FLAGS != 0 {
                    self.writable()?;
                }
                let (parent, name) = self.parent(&path)?;
                let access = flags & 3;
                let mut options = OpenOptions::new();
                options
                    .read(access != 1)
                    .write(access != 0)
                    .append(flags & 0x400 != 0)
                    .truncate(flags & 0x200 != 0)
                    .create_new(create)
                    .follow(FollowSymlinks::No)
                    .maybe_dir(!create && flags & WRITE_FLAGS == 0);
                let file = parent.open_with(name, &options)?;
                let info = file.metadata()?;
                if reparse(&info) || !info.is_dir() && !info.is_file() {
                    return Err(io::ErrorKind::PermissionDenied.into());
                }
                qid(&mut reply, &info);
                reply.u32(0);
                self.insert(id, path, Some(file))?;
            }
            116 | 118 => {
                if kind == 118 {
                    self.writable()?;
                }
                let file = self.file(wire.u32()?)?;
                let offset = wire.u64()?;
                let count = wire.u32()? as usize;
                if count > self.size - 24 || !file.metadata()?.is_file() {
                    return Err(io::ErrorKind::InvalidInput.into());
                }
                if kind == 116 {
                    let mut data = vec![0; count];
                    let read = file.seek_read(&mut data, offset)?;
                    reply.u32(read as u32);
                    reply.extend_from_slice(&data[..read]);
                } else {
                    reply.u32(file.seek_write(wire.take(count)?, offset)? as u32);
                }
            }
            50 => self.file(wire.u32()?)?.sync_all()?,
            120 => {
                self.fids.remove(&wire.u32()?).ok_or_else(bad_fid)?;
            }
            24 => {
                let entry = self.entry(wire.u32()?)?;
                let info = match &entry.file {
                    Some(file) => file.metadata()?,
                    None => self.info(&entry.path)?,
                };
                let atime = info
                    .accessed()
                    .map(|value| {
                        value
                            .into_std()
                            .duration_since(UNIX_EPOCH)
                            .unwrap_or_default()
                    })
                    .unwrap_or_default();
                let mtime = info
                    .modified()
                    .map(|value| {
                        value
                            .into_std()
                            .duration_since(UNIX_EPOCH)
                            .unwrap_or_default()
                    })
                    .unwrap_or_default();
                reply.u64(0x7ff);
                qid(&mut reply, &info);
                reply.u32(mode(&info));
                reply.u32(0);
                reply.u32(0);
                for value in [
                    info.nlink(),
                    0,
                    info.len(),
                    4096,
                    info.len().div_ceil(512),
                    atime.as_secs(),
                    atime.subsec_nanos().into(),
                    mtime.as_secs(),
                    mtime.subsec_nanos().into(),
                    mtime.as_secs(),
                    mtime.subsec_nanos().into(),
                    0,
                    0,
                    0,
                    0,
                ] {
                    reply.u64(value);
                }
            }
            26 => {
                self.writable()?;
                self.set_attributes(wire)?;
            }
            40 => {
                let path = &self.entry(wire.u32()?)?.path;
                let offset = wire.u64()?;
                let budget = self.size.saturating_sub(11).min(wire.u32()? as usize);
                let directory = self.directory(path)?;
                let mut entries = directory.entries()?.collect::<io::Result<Vec<_>>>()?;
                entries.sort_by_key(|entry| entry.file_name());
                let mut data = Vec::new();
                for (index, entry) in entries
                    .iter()
                    .enumerate()
                    .skip(offset.min(entries.len() as u64) as usize)
                {
                    let raw = entry.file_name();
                    let Some(name) = raw.to_str() else { continue };
                    if component(name.as_bytes()).is_err() {
                        continue;
                    }
                    if data.len() + 24 + name.len() > budget {
                        break;
                    }
                    let Ok(info) = self.info(&path.join(name)) else {
                        continue;
                    };
                    qid(&mut data, &info);
                    data.u64(index as u64 + 1);
                    data.push((mode(&info) >> 12) as u8);
                    data.string(name.as_bytes());
                }
                reply.u32(data.len() as u32);
                reply.extend(data);
            }
            8 => {
                self.entry(wire.u32()?)?;
                self.statfs(&mut reply)?;
            }
            72 => {
                self.writable()?;
                let path = self
                    .entry(wire.u32()?)?
                    .path
                    .join(component(wire.string()?)?);
                let (parent, name) = self.parent(&path)?;
                parent.create_dir(name)?;
                qid(&mut reply, &self.info(&path)?);
            }
            76 | 122 => {
                self.writable()?;
                let id = wire.u32()?;
                let mut path = self.entry(id)?.path.clone();
                let directory = if kind == 76 {
                    path.push(component(wire.string()?)?);
                    wire.u32()? & REMOVE_DIR != 0
                } else {
                    self.info(&path)?.is_dir()
                };
                if path.as_os_str().is_empty() {
                    return Err(io::ErrorKind::PermissionDenied.into());
                }
                let (parent, name) = self.parent(&path)?;
                if directory {
                    parent.remove_dir(name)?;
                } else {
                    parent.remove_file(name)?;
                }
                if kind == 122 {
                    self.fids.remove(&id);
                }
            }
            20 | 74 => {
                self.writable()?;
                let mut old = self.entry(wire.u32()?)?.path.clone();
                if kind == 74 {
                    old.push(component(wire.string()?)?);
                }
                if old.as_os_str().is_empty() {
                    return Err(io::ErrorKind::PermissionDenied.into());
                }
                let new = self
                    .entry(wire.u32()?)?
                    .path
                    .join(component(wire.string()?)?);
                let (old_parent, old_name) = self.parent(&old)?;
                let (new_parent, new_name) = self.parent(&new)?;
                old_parent.rename(old_name, &new_parent, new_name)?;
                for entry in self.fids.values_mut() {
                    if let Ok(suffix) = entry.path.strip_prefix(&old) {
                        entry.path = if suffix.as_os_str().is_empty() {
                            new.clone()
                        } else {
                            new.join(suffix)
                        };
                    }
                }
            }
            70 => {
                self.writable()?;
                let parent = self.directory(&self.entry(wire.u32()?)?.path)?;
                let source = &self.entry(wire.u32()?)?.path;
                let (source_parent, source_name) = self.parent(source)?;
                if !self.info(source)?.is_file() {
                    return Err(io::ErrorKind::InvalidInput.into());
                }
                source_parent.hard_link(source_name, &parent, component(wire.string()?)?)?;
            }
            _ => return Err(io::ErrorKind::Unsupported.into()),
        }
        Ok(reply)
    }

    fn statfs(&self, reply: &mut Vec<u8>) -> io::Result<()> {
        let path = self
            .root
            .path
            .as_os_str()
            .encode_wide()
            .chain([0])
            .collect::<Vec<_>>();
        let (mut available, mut total, mut free) = (0, 0, 0);
        if unsafe { GetDiskFreeSpaceExW(path.as_ptr(), &mut available, &mut total, &mut free) } == 0
        {
            return Err(io::Error::last_os_error());
        }
        reply.u32(0x0102_1997);
        reply.u32(4096);
        for value in [total / 4096, free / 4096, available / 4096, 0, 0, 0] {
            reply.u64(value);
        }
        reply.u32(255);
        Ok(())
    }

    fn set_attributes(&self, mut wire: Wire<'_>) -> io::Result<()> {
        let path = &self.entry(wire.u32()?)?.path;
        let valid = wire.u32()?;
        let mode = wire.u32()?;
        let uid = wire.u32()?;
        let gid = wire.u32()?;
        let length = wire.u64()?;
        let atime = (wire.u64()?, wire.u64()?);
        let mtime = (wire.u64()?, wire.u64()?);
        if (valid & 2 != 0 && uid != 0) || (valid & 4 != 0 && gid != 0) {
            return Err(io::ErrorKind::PermissionDenied.into());
        }
        let (parent, name) = self.parent(path)?;
        let info = self.info(path)?;
        if valid & 8 != 0 {
            let mut options = OpenOptions::new();
            options.write(true).follow(FollowSymlinks::No);
            parent.open_with(name, &options)?.set_len(length)?;
        }
        if valid & 1 != 0 && !info.is_dir() {
            let mut permissions = info.permissions();
            permissions.set_readonly(mode & 0o222 == 0);
            parent.set_permissions(name, permissions)?;
        }
        if valid & 0x30 != 0 {
            let time = |present, exact, (seconds, nanos)| {
                if valid & present == 0 {
                    return Ok(None);
                }
                if valid & exact == 0 {
                    return Ok(Some(SystemTimeSpec::SymbolicNow));
                }
                if nanos >= 1_000_000_000 {
                    return Err(io::ErrorKind::InvalidInput);
                }
                let value = UNIX_EPOCH
                    .checked_add(Duration::new(seconds, nanos as u32))
                    .ok_or(io::ErrorKind::InvalidInput)?;
                Ok(Some(SystemTimeSpec::Absolute(SystemTime::from_std(value))))
            };
            parent.set_times(name, time(0x10, 0x80, atime)?, time(0x20, 0x100, mtime)?)?;
        }
        Ok(())
    }

    fn info(&self, path: &Path) -> io::Result<Metadata> {
        if path.as_os_str().is_empty() {
            return self.root.dir.dir_metadata();
        }
        let (parent, name) = self.parent(path)?;
        let mut options = OpenOptions::new();
        options
            .read(true)
            .follow(FollowSymlinks::No)
            .maybe_dir(true);
        let info = parent.open_with(name, &options)?.metadata()?;
        if reparse(&info) {
            return Err(io::ErrorKind::PermissionDenied.into());
        }
        Ok(info)
    }

    fn directory(&self, path: &Path) -> io::Result<Dir> {
        let mut directory = self.root.dir.try_clone()?;
        for component in path.components() {
            directory = directory.open_dir_nofollow(component.as_os_str())?;
            if reparse(&directory.dir_metadata()?) {
                return Err(io::ErrorKind::PermissionDenied.into());
            }
        }
        Ok(directory)
    }

    fn parent<'p>(&self, path: &'p Path) -> io::Result<(Dir, &'p Path)> {
        if path.as_os_str().is_empty() {
            return Ok((self.root.dir.try_clone()?, Path::new(".")));
        }
        let name = path.file_name().ok_or(io::ErrorKind::InvalidInput)?;
        Ok((
            self.directory(path.parent().unwrap_or(Path::new("")))?,
            Path::new(name),
        ))
    }

    fn entry(&self, id: u32) -> io::Result<&Fid> {
        self.fids.get(&id).ok_or_else(bad_fid)
    }

    fn file(&self, id: u32) -> io::Result<&File> {
        self.entry(id)?.file.as_ref().ok_or_else(bad_fid)
    }

    fn insert(&mut self, id: u32, path: PathBuf, file: Option<File>) -> io::Result<()> {
        if self.fids.len() >= 4096 && !self.fids.contains_key(&id) {
            return Err(bad_fid());
        }
        self.fids.insert(id, Fid { path, file });
        Ok(())
    }

    fn writable(&self) -> io::Result<()> {
        if self.read_only {
            Err(io::ErrorKind::ReadOnlyFilesystem.into())
        } else {
            Ok(())
        }
    }
}

fn component(name: &[u8]) -> io::Result<&str> {
    let value = std::str::from_utf8(name).map_err(|_| io::ErrorKind::InvalidInput)?;
    let prefix = value
        .split('.')
        .next()
        .unwrap_or_default()
        .trim_end()
        .to_ascii_uppercase();
    if value.is_empty()
        || name.len() > 255
        || value.ends_with([' ', '.'])
        || value
            .chars()
            .any(|ch| ch.is_control() || r#"\/:*?"<>|"#.contains(ch))
        || matches!(
            prefix.as_str(),
            "CON" | "PRN" | "AUX" | "NUL" | "CONIN$" | "CONOUT$"
        )
        || (prefix.starts_with("COM") || prefix.starts_with("LPT"))
            && prefix[3..].chars().count() == 1
            && prefix[3..]
                .chars()
                .all(|ch| ch.is_ascii_digit() || "¹²³".contains(ch))
    {
        return Err(io::ErrorKind::InvalidInput.into());
    }
    Ok(value)
}

fn qid(output: &mut Vec<u8>, info: &Metadata) {
    output.push(if info.is_dir() { 0x80 } else { 0 });
    output.u32(0);
    output.u64(info.ino());
}

fn mode(info: &Metadata) -> u32 {
    let kind = if info.is_dir() { 0o040000 } else { 0o100000 };
    kind | if info.permissions().readonly() {
        0o555
    } else {
        0o777
    }
}

fn reparse(info: &Metadata) -> bool {
    cap_std::fs::MetadataExt::file_attributes(info) & FILE_ATTRIBUTE_REPARSE_POINT != 0
}

fn bad_fid() -> io::Error {
    io::ErrorKind::InvalidInput.into()
}

fn linux_error(error: io::Error) -> u32 {
    match error.kind() {
        io::ErrorKind::NotFound => 2,
        io::ErrorKind::PermissionDenied => 13,
        io::ErrorKind::AlreadyExists => 17,
        io::ErrorKind::NotADirectory => 20,
        io::ErrorKind::IsADirectory => 21,
        io::ErrorKind::InvalidInput | io::ErrorKind::InvalidData => 22,
        io::ErrorKind::StorageFull => 28,
        io::ErrorKind::ReadOnlyFilesystem => 30,
        io::ErrorKind::DirectoryNotEmpty => 39,
        io::ErrorKind::Unsupported => 95,
        _ => 5,
    }
}
