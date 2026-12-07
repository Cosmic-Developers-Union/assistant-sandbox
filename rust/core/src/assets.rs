// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use std::{
    collections::BTreeMap,
    fs::{File, Metadata},
    io::{self, Read, Seek, SeekFrom, Write},
    path::Path,
};

use serde::Deserialize;
use sha2::{Digest, Sha256};

const MAGIC: &[u8; 8] = b"ASBPACK1";
#[cfg(target_os = "linux")]
const FRAME_SIZE: usize = 4 << 20;

#[derive(Clone, Copy, Deserialize)]
struct Entry {
    offset: u64,
    len: u64,
}

pub struct Assets {
    file: File,
    pub cache_key: String,
    start: u64,
    entries: BTreeMap<String, Entry>,
}

impl Assets {
    pub fn open(path: &Path) -> io::Result<Self> {
        let path = path.canonicalize()?;
        let mut file = File::open(&path)?;
        let metadata = file.metadata()?;
        let size = metadata.len();
        let end = size.checked_sub(24).ok_or_else(invalid)?;
        let mut footer = [0; 24];
        file.seek(SeekFrom::Start(end))?;
        file.read_exact(&mut footer)?;
        if &footer[16..] != MAGIC {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "missing sandbox image bundle",
            ));
        }
        let start = number(&footer[..8]);
        let length = number(&footer[8..16]);
        let index = end
            .checked_sub(length)
            .filter(|index| *index >= start)
            .ok_or_else(invalid)?;
        if length > 64 << 10 {
            return Err(invalid());
        }
        let mut data = vec![0; length as usize];
        file.seek(SeekFrom::Start(index))?;
        file.read_exact(&mut data)?;
        let entries: BTreeMap<String, Entry> = serde_json::from_slice(&data)?;
        if entries
            .values()
            .any(|entry| entry.offset > index - start || entry.len > index - start - entry.offset)
        {
            return Err(invalid());
        }
        Ok(Self {
            file,
            cache_key: file_key(&path, &metadata)?,
            start,
            entries,
        })
    }

    pub fn bytes(&self, name: &str) -> io::Result<Vec<u8>> {
        let entry = self.entry(name)?;
        if entry.len > 32 << 20 {
            return Err(invalid());
        }
        let mut data = vec![0; entry.len as usize];
        self.reader(entry)?.read_exact(&mut data)?;
        Ok(data)
    }

    pub fn unpack(&self, name: &str, limit: usize) -> io::Result<Vec<u8>> {
        let source = self.bytes(name)?;
        let mut output = Vec::new();
        zstd::stream::read::Decoder::new(source.as_slice())?
            .take(limit as u64 + 1)
            .read_to_end(&mut output)?;
        if output.len() > limit {
            return Err(invalid());
        }
        Ok(output)
    }

    pub fn copy_root(&self, mut output: impl Write) -> io::Result<()> {
        let size = number(&self.bytes("root_size")?);
        if size < 512 || size > 16 << 30 {
            return Err(invalid());
        }
        let source = self.reader(self.entry("debian")?)?;
        let mut frames = zstd::stream::read::Decoder::new(source)?.take(size + 1);
        if io::copy(&mut frames, &mut output)? != size {
            return Err(invalid());
        }
        Ok(())
    }

    fn reader(&self, entry: Entry) -> io::Result<io::Take<File>> {
        let mut file = self.file.try_clone()?;
        file.seek(SeekFrom::Start(self.start + entry.offset))?;
        Ok(file.take(entry.len))
    }

    #[cfg(target_os = "linux")]
    pub fn root(&self) -> io::Result<Frames> {
        let packed = self.entry("debian")?;
        let index = self.bytes("index")?;
        let size = number(&self.bytes("root_size")?);
        if size < 512 || index.len() != size.div_ceil(FRAME_SIZE as u64) as usize * 4 {
            return Err(invalid());
        }
        let mut offsets = vec![self.start + packed.offset];
        for &count in index.as_chunks::<4>().0 {
            let count = u32::from_le_bytes(count) as u64;
            if !(1..=(2 * FRAME_SIZE) as u64).contains(&count) {
                return Err(invalid());
            }
            offsets.push(offsets.last().unwrap() + count);
        }
        if *offsets.last().unwrap() != offsets[0] + packed.len {
            return Err(invalid());
        }
        Ok(Frames {
            file: self.file.try_clone()?,
            offsets,
            size,
            cache: std::array::from_fn(|_| (usize::MAX, Vec::new())),
            decoder: zstd::bulk::Decompressor::new()?,
            packed: Vec::new(),
        })
    }

    fn entry(&self, name: &str) -> io::Result<Entry> {
        self.entries
            .get(name)
            .copied()
            .ok_or_else(|| io::Error::other(format!("missing asset {name}")))
    }
}

pub fn file_key(path: &Path, metadata: &Metadata) -> io::Result<String> {
    let mut hash = Sha256::new();
    hash.update(path.as_os_str().as_encoded_bytes());
    hash.update(metadata.len().to_le_bytes());
    hash.update(format!("{:?}", metadata.modified()?).as_bytes());
    if let Ok(creation) = metadata.created() {
        hash.update(format!("{creation:?}").as_bytes());
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::MetadataExt;
        hash.update(metadata.ino().to_le_bytes());
        hash.update(metadata.ctime().to_le_bytes());
        hash.update(metadata.ctime_nsec().to_le_bytes());
    }
    Ok(format!("{:x}", hash.finalize()))
}

#[cfg(target_os = "linux")]
pub struct Frames {
    file: File,
    offsets: Vec<u64>,
    size: u64,
    cache: [(usize, Vec<u8>); 32],
    decoder: zstd::bulk::Decompressor<'static>,
    packed: Vec<u8>,
}

#[cfg(target_os = "linux")]
impl Frames {
    pub fn read(&mut self, mut output: &mut [u8], mut offset: u64) -> io::Result<usize> {
        use std::os::unix::fs::FileExt;

        let mut total = 0;
        while !output.is_empty() && offset < self.size {
            let number = (offset / FRAME_SIZE as u64) as usize;
            let start = (offset % FRAME_SIZE as u64) as usize;
            let expected =
                (self.size - number as u64 * FRAME_SIZE as u64).min(FRAME_SIZE as u64) as usize;
            let slot = number % self.cache.len();
            let (cached, frame) = &mut self.cache[slot];
            if *cached != number {
                let begin = self.offsets[number];
                let length = (self.offsets[number + 1] - begin) as usize;
                self.packed.resize(length, 0);
                self.file.read_exact_at(&mut self.packed, begin)?;
                frame.resize(expected, 0);
                *cached = usize::MAX;
                if self
                    .decoder
                    .decompress_to_buffer(&self.packed, frame.as_mut_slice())?
                    != expected
                {
                    return Err(invalid());
                }
                *cached = number;
            }
            let count = (expected - start).min(output.len());
            output[..count].copy_from_slice(&frame[start..start + count]);
            output = &mut output[count..];
            offset += count as u64;
            total += count;
        }
        Ok(total)
    }
}

fn number(data: &[u8]) -> u64 {
    data.try_into().map(u64::from_le_bytes).unwrap_or(0)
}

fn invalid() -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, "invalid sandbox image bundle")
}
