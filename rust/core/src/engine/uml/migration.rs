// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use std::{
    collections::BTreeMap,
    ffi::OsString,
    fs::{self, File},
    io::{self, Cursor, Read, Write},
    os::unix::fs::MetadataExt,
    path::{Path, PathBuf},
};

use base64::{Engine as _, engine::general_purpose::STANDARD};
use serde::Deserialize;
use serde_json::value::RawValue;
use sha2::{Digest, Sha256};

use super::block::Disk;

const LIMIT: usize = 1 << 30;

pub struct Migration {
    original: PathBuf,
    original_identity: (u64, u64),
    staged: tempfile::NamedTempFile,
    _lease: Disk,
    pub imported: Vec<u8>,
}

impl Migration {
    pub fn load(
        original: &Path,
        source: Disk,
        template: &[u8],
    ) -> io::Result<(Disk, Option<Self>)> {
        let mut first = [0; 512];
        source.read(&mut first, 0)?;
        if &first[..8] != b"ASQCOW01" {
            return Ok((source, None));
        }
        let metadata = fs::symlink_metadata(original)?;
        let length = u64::from_be_bytes(first[8..16].try_into().unwrap());
        if length == 0
            || length > LIMIT as u64
            || (length + 16).next_multiple_of(512) > source.size()
        {
            return Err(invalid());
        }
        let mut packed = vec![0; (length + 16).next_multiple_of(512) as usize];
        source.read(&mut packed, 0)?;
        let mut decoded = Vec::new();
        zstd::stream::read::Decoder::new(&packed[16..16 + length as usize])?
            .take(LIMIT as u64 + 1)
            .read_to_end(&mut decoded)?;
        if decoded.len() > LIMIT {
            return Err(invalid());
        }
        let imported = archive(&decoded)?;
        let mut staged = tempfile::Builder::new()
            .prefix(".assistant-qcow2-")
            .suffix(".tmp")
            .tempfile_in(parent(original))?;
        staged.write_all(template)?;
        staged.as_file().sync_all()?;
        let image = Disk::persistent(staged.path(), template)?;
        Ok((
            image,
            Some(Self {
                original: original.to_path_buf(),
                original_identity: (metadata.dev(), metadata.ino()),
                staged,
                _lease: source,
                imported,
            }),
        ))
    }

    pub fn commit(self) -> io::Result<()> {
        let current = fs::symlink_metadata(&self.original)?;
        if !current.is_file() || (current.dev(), current.ino()) != self.original_identity {
            return Err(io::Error::other("QCOW2 disk changed during migration"));
        }
        let mut backup: OsString = self.original.as_os_str().to_owned();
        backup.push(".riscv64.bak");
        let backup = PathBuf::from(backup);
        let directory = File::open(parent(&self.original))?;
        let created = match fs::hard_link(&self.original, &backup) {
            Ok(()) => true,
            Err(error) if error.kind() == io::ErrorKind::AlreadyExists => false,
            Err(error) => return Err(error),
        };
        let publish = (|| {
            let metadata = fs::symlink_metadata(&backup)?;
            if !metadata.is_file() || (metadata.dev(), metadata.ino()) != self.original_identity {
                return Err(io::Error::other("backup path is already in use"));
            }
            directory.sync_all()?;
            self.staged
                .persist(&self.original)
                .map_err(|error| error.error)?;
            Ok(())
        })();
        if publish.is_err() && created {
            let _ = fs::remove_file(backup);
        }
        publish?;
        directory.sync_all()
    }
}

fn parent(path: &Path) -> &Path {
    path.parent()
        .filter(|parent| !parent.as_os_str().is_empty())
        .unwrap_or(Path::new("."))
}

#[derive(Deserialize)]
struct Payload<'a> {
    format: &'a str,
    #[serde(borrow)]
    nodes: &'a RawValue,
    digest: &'a str,
}

#[derive(Deserialize)]
struct Node {
    path: String,
    kind: String,
    mode: u32,
    mtime: i64,
    #[serde(default)]
    uid: u32,
    #[serde(default)]
    gid: u32,
    #[serde(default)]
    data: String,
    #[serde(default)]
    target: String,
}

fn archive(data: &[u8]) -> io::Result<Vec<u8>> {
    let payload: Payload<'_> = serde_json::from_slice(data)?;
    if payload.format != "assistant-sandbox-memfs-snapshot-1"
        || payload.digest
            != format!(
                "sha256:{:x}",
                Sha256::digest(payload.nodes.get().as_bytes())
            )
    {
        return Err(invalid());
    }
    let mut entries = BTreeMap::<String, Node>::new();
    for node in serde_json::from_str::<Vec<Node>>(payload.nodes.get())? {
        let path = node.path.strip_prefix('/').ok_or_else(invalid)?;
        if path.is_empty() {
            if node.kind != "dir" {
                return Err(invalid());
            }
            continue;
        }
        let root = path.split('/').next().unwrap();
        if !matches!(root, "root" | "home" | "work") {
            continue;
        }
        if path
            .split('/')
            .any(|part| part.is_empty() || matches!(part, "." | "..") || part.contains('\0'))
            || entries.insert(path.to_owned(), node).is_some()
        {
            return Err(invalid());
        }
    }
    let mut tar = tar::Builder::new(Vec::new());
    for (path, node) in &entries {
        if let Some((parent, _)) = path.rsplit_once('/') {
            if entries.get(parent).is_none_or(|node| node.kind != "dir") {
                return Err(invalid());
            }
        } else if node.kind != "dir" {
            return Err(invalid());
        }
        let name = if path == "work" || path.starts_with("work/") {
            format!("var/lib/assistant/legacy-{path}")
        } else {
            path.clone()
        };
        let mut header = tar::Header::new_gnu();
        header.set_mode(node.mode & 0o777);
        header.set_uid(u64::from(node.uid));
        header.set_gid(u64::from(node.gid));
        header.set_mtime(node.mtime.max(0) as u64 / 1_000_000_000);
        match node.kind.as_str() {
            "dir" => {
                header.set_entry_type(tar::EntryType::Directory);
                header.set_size(0);
                tar.append_data(&mut header, name, io::empty())?;
            }
            "symlink" => {
                header.set_entry_type(tar::EntryType::Symlink);
                header.set_size(0);
                tar.append_link(&mut header, name, &node.target)?;
            }
            "file" => {
                let data = STANDARD.decode(&node.data).map_err(io::Error::other)?;
                header.set_entry_type(tar::EntryType::Regular);
                header.set_size(data.len() as u64);
                tar.append_data(&mut header, name, Cursor::new(data))?;
            }
            "fifo" => {}
            _ => return Err(invalid()),
        }
    }
    tar.into_inner()
}

fn invalid() -> io::Error {
    io::Error::new(
        io::ErrorKind::InvalidData,
        "invalid portable QCOW2 snapshot",
    )
}
