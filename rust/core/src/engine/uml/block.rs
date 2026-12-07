// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use std::{
    collections::BTreeMap,
    fs::{File, OpenOptions},
    io::{self, Read, Write},
    os::{
        fd::AsRawFd,
        unix::fs::{FileExt, OpenOptionsExt},
    },
    path::Path,
    sync::Mutex,
};

use futures::executor::block_on;
use qcow2_rs::{
    dev::{Qcow2Dev, Qcow2DevParams},
    error::Qcow2Result,
    meta::Qcow2Header,
    ops::Qcow2IoOps,
};

use crate::assets::Frames;

const SECTOR: usize = 512;
const PAGE: usize = 65536;
const MAX_SIZE: u64 = 16 << 30;

pub struct Disk {
    image: Qcow2Dev<Backing>,
    pub read_only: bool,
}

enum Backing {
    File(File),
    Memory(Mutex<Memory>),
    Frames(Box<Mutex<Frames>>),
}

struct Memory {
    template: Vec<u8>,
    pages: BTreeMap<u64, Vec<u8>>,
    capacity: usize,
}

impl Disk {
    pub fn root(frames: Frames) -> io::Result<Self> {
        Self::open(Backing::Frames(Box::new(Mutex::new(frames))), true)
    }

    pub fn temporary(template: Vec<u8>, capacity: usize) -> io::Result<Self> {
        Self::open(
            Backing::Memory(Mutex::new(Memory {
                template,
                pages: BTreeMap::new(),
                capacity: capacity / PAGE,
            })),
            false,
        )
    }

    pub fn updates(path: &Path) -> io::Result<Self> {
        let file = OpenOptions::new()
            .read(true)
            .custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK)
            .open(path)?;
        if !file.metadata()?.is_file() {
            return Err(io::Error::new(
                io::ErrorKind::InvalidInput,
                "expected an update layer file",
            ));
        }
        Self::open(Backing::File(file), true)
    }

    pub fn persistent(path: &Path, template: &[u8]) -> io::Result<Self> {
        let file = match lease(path) {
            Err(err) if err.kind() == io::ErrorKind::NotFound => {
                let parent = path
                    .parent()
                    .filter(|p| !p.as_os_str().is_empty())
                    .unwrap_or(Path::new("."));
                let mut stage = tempfile::NamedTempFile::new_in(parent)?;
                stage.write_all(template)?;
                stage.as_file().sync_all()?;
                if let Err(err) = stage.persist_noclobber(path)
                    && err.error.kind() != io::ErrorKind::AlreadyExists
                {
                    return Err(err.error);
                }
                File::open(parent)?.sync_all()?;
                lease(path)?
            }
            result => result?,
        };
        Self::open(Backing::File(file), false)
    }

    fn open(backing: Backing, read_only: bool) -> io::Result<Self> {
        let mut header = vec![0; 65536];
        let count = block_on(backing.read_to(0, &mut header)).map_err(error)?;
        if count < 104 || &header[..4] != b"QFI\xfb" {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "expected a QCOW2 image",
            ));
        }
        let size = u64::from_be_bytes(header[24..32].try_into().unwrap());
        let bits = u32::from_be_bytes(header[20..24].try_into().unwrap());
        let refcount_clusters = u32::from_be_bytes(header[56..60].try_into().unwrap());
        let l1_entries = u32::from_be_bytes(header[36..40].try_into().unwrap());
        let incompat = u64::from_be_bytes(header[72..80].try_into().unwrap());
        if size == 0
            || size > MAX_SIZE
            || size % SECTOR as u64 != 0
            || !(12..=20).contains(&bits)
            || refcount_clusters == 0
            || refcount_clusters > 64
            || l1_entries > 32768
            || header[8..20].iter().any(|value| *value != 0)
            || header[32..36].iter().any(|value| *value != 0)
            || header[60..72].iter().any(|value| *value != 0)
            || incompat != 0
        {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "unsupported QCOW2 image features",
            ));
        }
        let header = Qcow2Header::from_buf(&header).map_err(error)?;
        let options = Qcow2DevParams::new(9, None, None, read_only, false);
        let image =
            Qcow2Dev::new(Path::new("sandbox disk"), header, &options, backing).map_err(error)?;
        block_on(image.qcow2_prep_io()).map_err(error)?;
        Ok(Self { image, read_only })
    }

    pub fn size(&self) -> u64 {
        self.image.info.virtual_size()
    }

    pub fn read(&self, data: &mut [u8], offset: u64) -> io::Result<()> {
        if block_on(self.image.read_at(data, offset)).map_err(error)? != data.len() {
            return Err(io::ErrorKind::UnexpectedEof.into());
        }
        Ok(())
    }

    pub fn write(&self, data: &[u8], offset: u64) -> io::Result<()> {
        block_on(self.image.write_at(data, offset)).map_err(error)
    }

    pub fn flush(&self) -> io::Result<()> {
        if !self.read_only {
            block_on(self.image.flush_meta()).map_err(error)?;
            block_on(self.image.fsync_range(0, 0)).map_err(error)?;
        }
        Ok(())
    }

    pub fn filesystem(&self, system: bool) -> io::Result<&'static str> {
        let mut sector = [0; SECTOR];
        self.read(&mut sector, 64 << 10)?;
        if &sector[0x40..0x48] == b"_BHRfS_M" {
            if u64::from_le_bytes(sector[0x88..0x90].try_into().unwrap()) != 1 {
                return Err(io::Error::other(
                    "a single-device Btrfs filesystem is required",
                ));
            }
            return Ok("btrfs");
        }
        self.read(&mut sector, 1024)?;
        if sector[56..58] != [0x53, 0xef] {
            return Err(io::Error::other(
                "QCOW2 requires ext4 or Btrfs on the whole virtual disk",
            ));
        }
        if system && &sector[120..135] != b"assistant-upper" {
            return Err(io::Error::other(
                "ext4 system layers require the assistant-upper label",
            ));
        }
        Ok("ext4")
    }
}

fn lease(path: &Path) -> io::Result<File> {
    let file = OpenOptions::new()
        .read(true)
        .write(true)
        .custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK)
        .open(path)?;
    if !file.metadata()?.is_file() {
        return Err(io::Error::other("QCOW2 path must be a regular file"));
    }
    // The exclusive lease is held by the same descriptor used for I/O.
    if unsafe { libc::flock(file.as_raw_fd(), libc::LOCK_EX | libc::LOCK_NB) } != 0 {
        return Err(io::Error::other(format!(
            "lease QCOW2 image {}: {}",
            path.display(),
            io::Error::last_os_error()
        )));
    }
    Ok(file)
}

impl Qcow2IoOps for Backing {
    async fn read_to(&self, offset: u64, data: &mut [u8]) -> Qcow2Result<usize> {
        Ok(match self {
            Self::File(file) => file.read_at(data, offset)?,
            Self::Frames(frames) => frames.lock().unwrap().read(data, offset)?,
            Self::Memory(memory) => {
                memory.lock().unwrap().read(data, offset);
                data.len()
            }
        })
    }

    async fn write_from(&self, offset: u64, data: &[u8]) -> Qcow2Result<()> {
        match self {
            Self::File(file) => file.write_all_at(data, offset)?,
            Self::Memory(memory) => memory.lock().unwrap().write(data, offset)?,
            Self::Frames(_) => return Err(io::Error::from_raw_os_error(libc::EROFS).into()),
        }
        Ok(())
    }

    async fn fallocate(&self, offset: u64, length: usize, _flags: u32) -> Qcow2Result<()> {
        if length == 0 {
            return Ok(());
        }
        // qcow2-rs expects new or recycled clusters to read as zero for their whole
        // length, including the sectors beyond the first write to a new cluster.
        if let Self::File(file) = self {
            let end = offset
                .checked_add(length as u64)
                .ok_or(io::ErrorKind::InvalidInput)?;
            if end > MAX_SIZE + (1 << 30) {
                return Err(io::ErrorKind::InvalidData.into());
            }
            let result = unsafe {
                libc::fallocate(
                    file.as_raw_fd(),
                    libc::FALLOC_FL_ZERO_RANGE,
                    offset as i64,
                    length as i64,
                )
            };
            if result == 0 {
                return Ok(());
            }
            let err = io::Error::last_os_error();
            if !matches!(
                err.raw_os_error(),
                Some(libc::EOPNOTSUPP | libc::ENOSYS | libc::EINVAL)
            ) {
                return Err(err.into());
            }
        }
        let zero = [0; PAGE];
        for step in (0..length).step_by(PAGE) {
            self.write_from(offset + step as u64, &zero[..PAGE.min(length - step)])
                .await?;
        }
        Ok(())
    }

    async fn fsync(&self, _offset: u64, _length: usize, _flags: u32) -> Qcow2Result<()> {
        if let Self::File(file) = self {
            file.sync_all()?;
        }
        Ok(())
    }
}

impl Memory {
    fn read(&self, data: &mut [u8], mut offset: u64) {
        let mut tail = data;
        while !tail.is_empty() {
            let page = offset / PAGE as u64;
            let start = (offset % PAGE as u64) as usize;
            let count = tail.len().min(PAGE - start);
            if let Some(source) = self.pages.get(&page) {
                tail[..count].copy_from_slice(&source[start..start + count]);
            } else {
                tail[..count].fill(0);
                let count = count.min(self.template.len().saturating_sub(offset as usize));
                if count != 0 {
                    tail[..count]
                        .copy_from_slice(&self.template[offset as usize..offset as usize + count]);
                }
            }
            tail = &mut tail[count..];
            offset += count as u64;
        }
    }

    fn write(&mut self, mut source: &[u8], mut offset: u64) -> io::Result<()> {
        while !source.is_empty() {
            let number = offset / PAGE as u64;
            let start = offset as usize % PAGE;
            let count = source.len().min(PAGE - start);
            if !self.pages.contains_key(&number) {
                if self.pages.len() >= self.capacity {
                    return Err(io::Error::from_raw_os_error(libc::ENOSPC));
                }
                let mut data = vec![0; PAGE];
                self.read(&mut data, number * PAGE as u64);
                self.pages.insert(number, data);
            }
            self.pages.get_mut(&number).unwrap()[start..start + count]
                .copy_from_slice(&source[..count]);
            source = &source[count..];
            offset += count as u64;
        }
        Ok(())
    }
}

pub fn serve(mut channel: impl Read + Write, disk: Disk) -> io::Result<()> {
    let result = serve_requests(&mut channel, &disk);
    disk.flush()
        .map_err(|error| io::Error::other(format!("flush QCOW2: {error}")))
        .and(result)
}

fn serve_requests(channel: &mut (impl Read + Write), disk: &Disk) -> io::Result<()> {
    let mut header = [0; 16];
    let mut data = vec![0; 1 << 20];
    loop {
        match channel.read(&mut header[..1]) {
            Ok(0) => return Ok(()),
            Ok(_) => {}
            Err(error) if error.kind() == io::ErrorKind::Interrupted => continue,
            Err(error) if peer_closed(&error) => return Ok(()),
            Err(error) => return Err(error),
        }
        channel.read_exact(&mut header[1..])?;
        let offset = u64::from_le_bytes(header[..8].try_into().unwrap());
        let length = u32::from_le_bytes(header[8..12].try_into().unwrap()) as usize;
        let operation = u32::from_le_bytes(header[12..16].try_into().unwrap());
        if length > data.len()
            || offset > disk.size()
            || length as u64 > disk.size() - offset
            || offset % SECTOR as u64 != 0
            || !length.is_multiple_of(SECTOR)
            || operation > 3
            || (operation == 2) != (length == 0)
        {
            return Err(io::Error::other("invalid UML block request"));
        }
        let data = &mut data[..length];
        if operation == 1 {
            channel.read_exact(data)?;
        }
        let result = match operation {
            0 => disk.read(data, offset),
            2 => disk.flush(),
            _ if disk.read_only => Err(io::Error::from_raw_os_error(libc::EROFS)),
            _ => {
                if operation == 3 {
                    data.fill(0);
                }
                disk.write(data, offset)
            }
        };
        let status = match &result {
            Ok(()) => 0,
            Err(err) => match err.raw_os_error() {
                Some(libc::EROFS) => libc::EROFS,
                Some(libc::ENOSPC) => libc::ENOSPC,
                _ => libc::EIO,
            },
        };
        let reply = channel.write_all(&status.to_le_bytes()).and_then(|()| {
            if status == 0 && operation == 0 {
                channel.write_all(data)
            } else {
                Ok(())
            }
        });
        if status == libc::EIO {
            return result;
        }
        // UML can power off with a reply still in flight after the guest has
        // synced its filesystems. The completed request needs no reply then.
        if let Err(error) = reply {
            return if peer_closed(&error) {
                Ok(())
            } else {
                Err(error)
            };
        }
    }
}

fn peer_closed(error: &io::Error) -> bool {
    matches!(
        error.kind(),
        io::ErrorKind::ConnectionReset | io::ErrorKind::BrokenPipe
    )
}

fn error(error: qcow2_rs::error::Qcow2Error) -> io::Error {
    if let Some(code) = error.get_inner().raw_os_error() {
        io::Error::from_raw_os_error(code)
    } else {
        io::Error::new(error.get_inner().kind(), error.to_string())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::{net::Shutdown, os::unix::net::UnixStream};

    #[test]
    fn shutdown_during_reply_keeps_the_completed_write() {
        // The unoptimized qcow2-rs futures need more than the test thread's
        // default stack for allocating a cluster.
        std::thread::Builder::new()
            .stack_size(8 << 20)
            .spawn(check_shutdown_during_reply)
            .unwrap()
            .join()
            .unwrap();
    }

    fn check_shutdown_during_reply() {
        let mut template = vec![0; 4 * PAGE];
        Qcow2Header::format_qcow2(&mut template, 1 << 20, 16, 4, SECTOR).unwrap();
        let directory = tempfile::tempdir().unwrap();
        let image = directory.path().join("disk.qcow2");
        let disk = Disk::persistent(&image, &template).unwrap();
        let (host, mut guest) = UnixStream::pair().unwrap();
        let mut header = [0; 16];
        header[8..12].copy_from_slice(&(SECTOR as u32).to_le_bytes());
        header[12..16].copy_from_slice(&1u32.to_le_bytes());
        let payload = [42; SECTOR];
        guest.write_all(&header).unwrap();
        guest.write_all(&payload).unwrap();
        guest.shutdown(Shutdown::Both).unwrap();

        serve(host, disk).unwrap();
        let disk = Disk::persistent(&image, &[]).unwrap();
        let mut result = [0; SECTOR];
        disk.read(&mut result, 0).unwrap();
        assert_eq!(result, payload);
    }
}
