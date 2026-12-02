use std::{
    collections::HashMap,
    ffi::{CString, OsStr, OsString},
    fs::{self, File, Metadata},
    io::{self, Read, Write},
    os::{
        fd::{AsRawFd, FromRawFd, RawFd},
        unix::{
            ffi::OsStrExt,
            fs::{FileExt, MetadataExt},
        },
    },
    path::{Path, PathBuf},
};

const MAX_MESSAGE: usize = 16 << 10;
const RESOLVE_BENEATH: u64 = 0x08;
const RESOLVE_NO_SYMLINKS: u64 = 0x04;

pub fn serve(mut stream: impl Read + Write, root: File, read_only: bool) -> io::Result<()> {
    let mut share = Share {
        root,
        fids: HashMap::new(),
        read_only,
        size: MAX_MESSAGE,
    };
    let mut size = [0; 4];
    while stream.read(&mut size[..1])? != 0 {
        stream.read_exact(&mut size[1..])?;
        let length = u32::from_le_bytes(size) as usize;
        if length < 7 || length > share.size {
            return Err(errno(libc::EPROTO));
        }
        let mut message = vec![0; length - 4];
        stream.read_exact(&mut message)?;
        let kind = message[0];
        let tag = &message[1..3];
        let (response, reply) = match share.request(kind, Wire(&message[3..])) {
            Ok(data) => (kind + 1, data),
            Err(error) => (
                7,
                error
                    .raw_os_error()
                    .unwrap_or(libc::EIO)
                    .to_le_bytes()
                    .to_vec(),
            ),
        };
        let length = (reply.len() + 7) as u32;
        stream.write_all(&length.to_le_bytes())?;
        stream.write_all(&[response, tag[0], tag[1]])?;
        stream.write_all(&reply)?;
    }
    Ok(())
}

struct Fid {
    path: PathBuf,
    opened: Option<File>,
}

struct Share {
    root: File,
    fids: HashMap<u32, Fid>,
    read_only: bool,
    size: usize,
}

impl Share {
    fn request(&mut self, kind: u8, mut wire: Wire<'_>) -> io::Result<Vec<u8>> {
        let mut reply = Vec::new();
        match kind {
            100 => {
                let size = wire.u32()? as usize;
                let version = wire.string()?;
                if size < 256 {
                    return Err(errno(libc::EINVAL));
                }
                self.size = size.min(MAX_MESSAGE);
                self.fids.clear();
                reply.u32(self.size as u32);
                reply.string(if version == b"9P2000.L" {
                    version
                } else {
                    b"unknown"
                });
            }
            104 => {
                let id = wire.u32()?;
                let afid = wire.u32()?;
                let _user = wire.string()?;
                let name = wire.string()?;
                let _uid = wire.u32()?;
                if afid != u32::MAX || (!name.is_empty() && name != b"/") {
                    return Err(errno(libc::EINVAL));
                }
                self.insert(id, PathBuf::new())?;
                reply.qid(&self.root.metadata()?);
            }
            108 => {}
            110 => {
                let source = wire.u32()?;
                let target = wire.u32()?;
                let count = wire.u16()?;
                if count > 16 || (target != source && self.fids.contains_key(&target)) {
                    return Err(errno(libc::EINVAL));
                }
                let mut path = self.fid(source)?.path.clone();
                let mut qids = Vec::new();
                let mut walked = 0;
                for _ in 0..count {
                    let name = wire.string()?;
                    match name {
                        b"." => {}
                        b".." => {
                            path.pop();
                        }
                        _ => path.push(component(name)?),
                    }
                    match self.pin(&path).and_then(|file| file.metadata()) {
                        Ok(metadata) => qids.qid(&metadata),
                        Err(err) if walked == 0 => return Err(err),
                        Err(_) => break,
                    }
                    walked += 1;
                }
                if walked == count {
                    self.fids.insert(target, Fid { path, opened: None });
                }
                reply.extend(walked.to_le_bytes());
                reply.extend(qids);
            }
            12 => {
                let id = wire.u32()?;
                let flags = wire.u32()? as i32;
                if flags & (libc::O_ACCMODE | libc::O_TRUNC) != 0 {
                    self.writable()?;
                }
                let pinned = self.pin(&self.fid(id)?.path)?;
                let file = reopen(&pinned, flags)?;
                reply.qid(&file.metadata()?);
                reply.u32(0);
                self.fids.get_mut(&id).unwrap().opened = Some(file);
            }
            14 => {
                self.writable()?;
                let id = wire.u32()?;
                let name = component(wire.string()?)?;
                let flags = wire.u32()? as i32 & allowed_flags();
                let mode = wire.u32()? & 0o777;
                let path = self.fid(id)?.path.join(name);
                let (parent, name) = self.parent(&path)?;
                let file = open_at(
                    parent.as_raw_fd(),
                    &name,
                    flags | libc::O_EXCL | libc::O_CREAT | libc::O_NOFOLLOW,
                    mode,
                )?;
                reply.qid(&file.metadata()?);
                reply.u32(0);
                self.fids.insert(
                    id,
                    Fid {
                        path,
                        opened: Some(file),
                    },
                );
            }
            116 | 118 => {
                if kind == 118 {
                    self.writable()?;
                }
                let file = self.opened(wire.u32()?)?;
                let offset = wire.u64()?;
                let count = wire.u32()? as usize;
                if !file.metadata()?.is_file() || count > self.size - 24 {
                    return Err(errno(libc::EINVAL));
                }
                if kind == 116 {
                    let mut data = vec![0; count];
                    let read = file.read_at(&mut data, offset)?;
                    reply.u32(read as u32);
                    reply.extend_from_slice(&data[..read]);
                } else {
                    reply.u32(file.write_at(wire.take(count)?, offset)? as u32);
                }
            }
            50 => {
                self.opened(wire.u32()?)?.sync_all()?;
            }
            120 => {
                self.fids.remove(&wire.u32()?).ok_or_else(bad_fid)?;
            }
            24 => {
                let fid = self.fid(wire.u32()?)?;
                let metadata = match &fid.opened {
                    Some(file) => file.metadata()?,
                    None => self.pin(&fid.path)?.metadata()?,
                };
                reply.u64(0x7ff);
                reply.qid(&metadata);
                reply.u32(metadata.mode());
                // The workspace is owned by the guest's user. Host IDs stay on the host.
                reply.u32(0);
                reply.u32(0);
                for value in [
                    metadata.nlink(),
                    metadata.rdev(),
                    metadata.size(),
                    metadata.blksize(),
                    metadata.blocks(),
                    metadata.atime() as u64,
                    metadata.atime_nsec() as u64,
                    metadata.mtime() as u64,
                    metadata.mtime_nsec() as u64,
                    metadata.ctime() as u64,
                    metadata.ctime_nsec() as u64,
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
                let fid = self.fid(wire.u32()?)?;
                let offset = wire.u64()?;
                let budget = self.size.saturating_sub(11).min(wire.u32()? as usize);
                let pinned = self.pin(&fid.path)?;
                if !pinned.metadata()?.is_dir() {
                    return Err(errno(libc::ENOTDIR));
                }
                let mut entries =
                    fs::read_dir(handle_path(&pinned))?.collect::<io::Result<Vec<_>>>()?;
                entries.sort_by_key(|entry| entry.file_name());
                let mut data = Vec::new();
                for (index, entry) in entries
                    .iter()
                    .enumerate()
                    .skip(offset.min(entries.len() as u64) as usize)
                {
                    let name = entry.file_name();
                    if data.len() + 24 + name.as_bytes().len() > budget {
                        break;
                    }
                    let metadata = entry.metadata()?;
                    data.qid(&metadata);
                    data.u64(index as u64 + 1);
                    data.push(((metadata.mode() & libc::S_IFMT) >> 12) as u8);
                    data.string(name.as_bytes());
                }
                reply.u32(data.len() as u32);
                reply.extend(data);
            }
            8 => {
                let fd = self.pin(&self.fid(wire.u32()?)?.path)?;
                let mut stats: libc::statfs = unsafe { std::mem::zeroed() };
                checked(unsafe { libc::fstatfs(fd.as_raw_fd(), &mut stats) })?;
                reply.u32(stats.f_type as u32);
                let block_size = if stats.f_frsize > 0 {
                    stats.f_frsize
                } else {
                    stats.f_bsize
                };
                reply.u32(block_size as u32);
                for value in [
                    stats.f_blocks,
                    stats.f_bfree,
                    stats.f_bavail,
                    stats.f_files,
                    stats.f_ffree,
                    0,
                ] {
                    reply.u64(value);
                }
                reply.u32(stats.f_namelen as u32);
            }
            16 | 72 => {
                self.writable()?;
                let path = self.fid(wire.u32()?)?.path.join(component(wire.string()?)?);
                let (parent, name) = self.parent(&path)?;
                if kind == 16 {
                    let target = cstr(wire.string()?)?;
                    checked(unsafe {
                        libc::symlinkat(target.as_ptr(), parent.as_raw_fd(), name.as_ptr())
                    })?;
                } else {
                    let mode = wire.u32()? & 0o777;
                    checked(unsafe { libc::mkdirat(parent.as_raw_fd(), name.as_ptr(), mode) })?;
                }
                reply.qid(&self.pin(&path)?.metadata()?);
            }
            22 => {
                let path = &self.fid(wire.u32()?)?.path;
                let (parent, name) = self.parent(path)?;
                let mut data = vec![0; 4096];
                let length = unsafe {
                    libc::readlinkat(
                        parent.as_raw_fd(),
                        name.as_ptr(),
                        data.as_mut_ptr().cast(),
                        data.len(),
                    )
                };
                if length < 0 {
                    return Err(io::Error::last_os_error());
                }
                if length as usize == data.len() {
                    return Err(errno(libc::ENAMETOOLONG));
                }
                reply.string(&data[..length as usize]);
            }
            76 | 122 => {
                self.writable()?;
                let id = wire.u32()?;
                let fid = self.fid(id)?;
                let (path, flags) = if kind == 76 {
                    let path = fid.path.join(component(wire.string()?)?);
                    (path, wire.u32()? as i32)
                } else {
                    let flags = if self.pin(&fid.path)?.metadata()?.is_dir() {
                        libc::AT_REMOVEDIR
                    } else {
                        0
                    };
                    (fid.path.clone(), flags)
                };
                let (parent, name) = self.parent(&path)?;
                checked(unsafe {
                    libc::unlinkat(
                        parent.as_raw_fd(),
                        name.as_ptr(),
                        flags & libc::AT_REMOVEDIR,
                    )
                })?;
                if kind == 122 {
                    self.fids.remove(&id);
                }
            }
            20 | 74 => {
                self.writable()?;
                let mut old = self.fid(wire.u32()?)?.path.clone();
                if kind == 74 {
                    old.push(component(wire.string()?)?);
                }
                let new = self.fid(wire.u32()?)?.path.join(component(wire.string()?)?);
                let (old_parent, old_name) = self.parent(&old)?;
                let (new_parent, new_name) = self.parent(&new)?;
                checked(unsafe {
                    libc::renameat(
                        old_parent.as_raw_fd(),
                        old_name.as_ptr(),
                        new_parent.as_raw_fd(),
                        new_name.as_ptr(),
                    )
                })?;
                for fid in self.fids.values_mut() {
                    if let Ok(suffix) = fid.path.strip_prefix(&old) {
                        fid.path = new.join(suffix);
                    }
                }
            }
            70 => {
                self.writable()?;
                let parent = self.pin(&self.fid(wire.u32()?)?.path)?;
                let source = self.pin(&self.fid(wire.u32()?)?.path)?;
                if !source.metadata()?.is_file() {
                    return Err(errno(libc::EINVAL));
                }
                let name = cstr(component(wire.string()?)?.as_bytes())?;
                let source_name = cstr(handle_path(&source).as_os_str().as_bytes())?;
                checked(unsafe {
                    libc::linkat(
                        libc::AT_FDCWD,
                        source_name.as_ptr(),
                        parent.as_raw_fd(),
                        name.as_ptr(),
                        libc::AT_SYMLINK_FOLLOW,
                    )
                })?;
            }
            30 => return Err(errno(libc::EOPNOTSUPP)),
            _ => return Err(errno(libc::EOPNOTSUPP)),
        }
        Ok(reply)
    }

    fn set_attributes(&self, mut wire: Wire<'_>) -> io::Result<()> {
        let fid = self.fid(wire.u32()?)?;
        let valid = wire.u32()?;
        let mode = wire.u32()?;
        let uid = wire.u32()?;
        let gid = wire.u32()?;
        let size = wire.u64()?;
        let atime = (wire.u64()?, wire.u64()?);
        let mtime = (wire.u64()?, wire.u64()?);
        let file = self.pin(&fid.path)?;
        let metadata = file.metadata()?;
        if !metadata.is_file() && !metadata.is_dir() {
            return Err(errno(libc::EINVAL));
        }
        let name = cstr(handle_path(&file).as_os_str().as_bytes())?;
        if valid & 1 != 0 {
            checked(unsafe { libc::chmod(name.as_ptr(), mode & 0o777) })?;
        }
        if valid & 2 != 0 && uid != 0 || valid & 4 != 0 && gid != 0 {
            return Err(errno(libc::EPERM));
        }
        if valid & 8 != 0 {
            reopen(&file, libc::O_WRONLY)?.set_len(size)?;
        }
        if valid & 0x30 != 0 {
            let time = |present, exact, value: (u64, u64)| libc::timespec {
                tv_sec: value.0 as i64,
                tv_nsec: if valid & present == 0 {
                    libc::UTIME_OMIT
                } else if valid & exact == 0 {
                    libc::UTIME_NOW
                } else {
                    value.1 as i64
                },
            };
            let times = [time(0x10, 0x80, atime), time(0x20, 0x100, mtime)];
            checked(unsafe { libc::utimensat(libc::AT_FDCWD, name.as_ptr(), times.as_ptr(), 0) })?;
        }
        Ok(())
    }

    fn pin(&self, path: &Path) -> io::Result<File> {
        let name = cstr(if path.as_os_str().is_empty() {
            b"."
        } else {
            path.as_os_str().as_bytes()
        })?;
        let how = [
            (libc::O_PATH | libc::O_CLOEXEC | libc::O_NOFOLLOW) as u64,
            0,
            RESOLVE_BENEATH | RESOLVE_NO_SYMLINKS,
        ];
        let fd = unsafe {
            libc::syscall(
                libc::SYS_openat2,
                self.root.as_raw_fd(),
                name.as_ptr(),
                how.as_ptr(),
                std::mem::size_of_val(&how),
            )
        };
        Ok(unsafe { File::from_raw_fd(checked(fd as i32)?) })
    }

    fn parent(&self, path: &Path) -> io::Result<(File, CString)> {
        let name = path.file_name().ok_or_else(|| errno(libc::EPERM))?;
        let dir = self.pin(path.parent().unwrap_or(Path::new("")))?;
        if !dir.metadata()?.is_dir() {
            return Err(errno(libc::ENOTDIR));
        }
        Ok((dir, cstr(name.as_bytes())?))
    }

    fn fid(&self, id: u32) -> io::Result<&Fid> {
        self.fids.get(&id).ok_or_else(bad_fid)
    }

    fn opened(&self, id: u32) -> io::Result<&File> {
        self.fid(id)?.opened.as_ref().ok_or_else(bad_fid)
    }

    fn insert(&mut self, id: u32, path: PathBuf) -> io::Result<()> {
        if self.fids.contains_key(&id) || self.fids.len() >= 4096 {
            return Err(bad_fid());
        }
        self.fids.insert(id, Fid { path, opened: None });
        Ok(())
    }

    fn writable(&self) -> io::Result<()> {
        if self.read_only {
            Err(errno(libc::EROFS))
        } else {
            Ok(())
        }
    }
}

fn allowed_flags() -> i32 {
    libc::O_ACCMODE | libc::O_APPEND | libc::O_TRUNC | libc::O_DIRECTORY | libc::O_SYNC
}

fn reopen(file: &File, flags: i32) -> io::Result<File> {
    let info = file.metadata()?;
    if !info.is_file() && !info.is_dir() {
        return Err(errno(libc::EACCES));
    }
    let name = cstr(handle_path(file).as_os_str().as_bytes())?;
    open_at(libc::AT_FDCWD, &name, flags & allowed_flags(), 0)
}

fn open_at(parent: RawFd, name: &CString, flags: i32, mode: u32) -> io::Result<File> {
    let fd = checked(unsafe {
        libc::openat(
            parent,
            name.as_ptr(),
            flags | libc::O_CLOEXEC | libc::O_NONBLOCK,
            mode,
        )
    })?;
    Ok(unsafe { File::from_raw_fd(fd) })
}

fn handle_path(file: &File) -> PathBuf {
    format!("/proc/self/fd/{}", file.as_raw_fd()).into()
}
fn checked(code: i32) -> io::Result<i32> {
    if code < 0 {
        Err(io::Error::last_os_error())
    } else {
        Ok(code)
    }
}
fn errno(code: i32) -> io::Error {
    io::Error::from_raw_os_error(code)
}
fn bad_fid() -> io::Error {
    errno(libc::EBADF)
}
fn cstr(bytes: &[u8]) -> io::Result<CString> {
    CString::new(bytes).map_err(|_| errno(libc::EINVAL))
}

fn component(name: &[u8]) -> io::Result<OsString> {
    if name.is_empty()
        || name.len() > 255
        || matches!(name, b"." | b"..")
        || name.contains(&b'/')
        || name.contains(&0)
    {
        return Err(errno(libc::EINVAL));
    }
    Ok(OsStr::from_bytes(name).to_os_string())
}

struct Wire<'a>(&'a [u8]);

impl<'a> Wire<'a> {
    fn take(&mut self, count: usize) -> io::Result<&'a [u8]> {
        if count > self.0.len() {
            return Err(errno(libc::EPROTO));
        }
        let (value, tail) = self.0.split_at(count);
        self.0 = tail;
        Ok(value)
    }
    fn u16(&mut self) -> io::Result<u16> {
        Ok(u16::from_le_bytes(self.take(2)?.try_into().unwrap()))
    }
    fn u32(&mut self) -> io::Result<u32> {
        Ok(u32::from_le_bytes(self.take(4)?.try_into().unwrap()))
    }
    fn u64(&mut self) -> io::Result<u64> {
        Ok(u64::from_le_bytes(self.take(8)?.try_into().unwrap()))
    }
    fn string(&mut self) -> io::Result<&'a [u8]> {
        let length = self.u16()?;
        self.take(length as usize)
    }
}

trait Reply {
    fn u32(&mut self, value: u32);
    fn u64(&mut self, value: u64);
    fn string(&mut self, value: &[u8]);
    fn qid(&mut self, info: &Metadata);
}

impl Reply for Vec<u8> {
    fn u32(&mut self, value: u32) {
        self.extend(value.to_le_bytes());
    }
    fn u64(&mut self, value: u64) {
        self.extend(value.to_le_bytes());
    }
    fn string(&mut self, value: &[u8]) {
        self.extend((value.len() as u16).to_le_bytes());
        self.extend_from_slice(value);
    }
    fn qid(&mut self, info: &Metadata) {
        self.push(if info.is_dir() {
            0x80
        } else if info.is_symlink() {
            0x02
        } else {
            0
        });
        self.u32(0);
        self.u64(info.ino());
    }
}
