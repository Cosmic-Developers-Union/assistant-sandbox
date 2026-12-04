// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use std::io::{self, Read, Write};

pub const MAX_MESSAGE: usize = 16 << 10;

pub fn serve(
    mut stream: impl Read + Write,
    mut request: impl FnMut(u8, Wire<'_>) -> Result<Vec<u8>, u32>,
) -> io::Result<()> {
    let mut size = [0; 4];
    while stream.read(&mut size[..1])? != 0 {
        stream.read_exact(&mut size[1..])?;
        let length = u32::from_le_bytes(size) as usize;
        if length < 7 || length > MAX_MESSAGE {
            return Err(io::ErrorKind::InvalidData.into());
        }
        let mut message = vec![0; length - 4];
        stream.read_exact(&mut message)?;
        let kind = message[0];
        let tag = &message[1..3];
        let (response, reply) = match request(kind, Wire(&message[3..])) {
            Ok(data) => (kind + 1, data),
            Err(code) => (7, code.to_le_bytes().to_vec()),
        };
        let length = (reply.len() + 7) as u32;
        stream.write_all(&length.to_le_bytes())?;
        stream.write_all(&[response, tag[0], tag[1]])?;
        stream.write_all(&reply)?;
    }
    Ok(())
}

pub struct Wire<'a>(&'a [u8]);

impl<'a> Wire<'a> {
    pub fn len(&self) -> usize {
        self.0.len()
    }

    pub fn take(&mut self, count: usize) -> io::Result<&'a [u8]> {
        if count > self.0.len() {
            return Err(io::ErrorKind::InvalidData.into());
        }
        let (value, tail) = self.0.split_at(count);
        self.0 = tail;
        Ok(value)
    }
    pub fn u16(&mut self) -> io::Result<u16> {
        Ok(u16::from_le_bytes(self.take(2)?.try_into().unwrap()))
    }
    pub fn u32(&mut self) -> io::Result<u32> {
        Ok(u32::from_le_bytes(self.take(4)?.try_into().unwrap()))
    }
    pub fn u64(&mut self) -> io::Result<u64> {
        Ok(u64::from_le_bytes(self.take(8)?.try_into().unwrap()))
    }
    pub fn string(&mut self) -> io::Result<&'a [u8]> {
        let length = self.u16()?;
        self.take(length as usize)
    }
}

pub trait Reply {
    fn u32(&mut self, value: u32);
    fn u64(&mut self, value: u64);
    fn string(&mut self, value: &[u8]);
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
}
