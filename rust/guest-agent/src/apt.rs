// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use std::{
    fs::{self, File, OpenOptions},
    io::{self, BufRead, BufReader, Read, Write},
    net::{TcpListener, TcpStream},
    thread,
    time::Duration,
};

pub fn serve() -> io::Result<()> {
    let mut channel = OpenOptions::new()
        .read(true)
        .write(true)
        .open("/dev/assistant-archive")?;
    let mut response = BufReader::new(channel.try_clone()?);
    let listener = TcpListener::bind(("127.0.0.1", 18443))?;
    fs::write("/run/assistant-sandbox/apt-ready", [])?;
    for client in listener.incoming() {
        let mut client = client?;
        client.set_read_timeout(Some(Duration::from_secs(10)))?;
        client.set_write_timeout(Some(Duration::from_secs(30)))?;
        match request(&client) {
            Ok(request) => {
                channel.write_all(&request)?;
                forward(&mut response, &mut client, request.starts_with(b"HEAD "))?;
            }
            Err(_) => {
                let _ = client.write_all(
                    b"HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n",
                );
            }
        }
        // APT may open its next TCP connection before the previous one is closed.
        let _ = client.shutdown(std::net::Shutdown::Write);
        thread::yield_now();
    }
    Ok(())
}

fn request(client: &TcpStream) -> io::Result<Vec<u8>> {
    let mut read = BufReader::new(client).take(16 << 10);
    let mut line = Vec::new();
    read.read_until(b'\n', &mut line)?;
    let request = std::str::from_utf8(&line).map_err(io::Error::other)?;
    let mut words = request.split_ascii_whitespace();
    let method = words.next().unwrap_or_default();
    let path = words.next().unwrap_or_default();
    if !matches!(method, "GET" | "HEAD") || words.next().is_none() {
        return Err(io::ErrorKind::InvalidData.into());
    }
    let path = path.strip_prefix("http://deb.debian.org").unwrap_or(path);
    if !path.starts_with('/') || path.starts_with("//") {
        return Err(io::ErrorKind::InvalidData.into());
    }
    let mut buffer = Vec::new();
    write!(buffer, "{method} {path} HTTP/1.1\r\n")?;
    loop {
        line.clear();
        if read.read_until(b'\n', &mut line)? == 0 {
            return Err(io::ErrorKind::UnexpectedEof.into());
        }
        if line == b"\r\n" || line == b"\n" {
            break;
        }
        if let Some(separator) = line.iter().position(|byte| *byte == b':') {
            let name = &line[..separator];
            if [
                b"range".as_slice(),
                b"if-modified-since",
                b"if-none-match",
                b"if-range",
                b"user-agent",
            ]
            .iter()
            .any(|allowed| name.eq_ignore_ascii_case(allowed))
            {
                buffer.extend_from_slice(&line);
            }
        }
    }
    buffer.extend_from_slice(b"\r\n");
    Ok(buffer)
}

fn forward(upstream: &mut BufReader<File>, client: &mut TcpStream, head: bool) -> io::Result<()> {
    let mut response = Vec::new();
    (&mut *upstream)
        .take(16 << 10)
        .read_until(b'\n', &mut response)?;
    let line = std::str::from_utf8(&response).map_err(io::Error::other)?;
    let code = line
        .split_ascii_whitespace()
        .nth(1)
        .ok_or(io::ErrorKind::InvalidData)?;
    let has_body = !head && !matches!(code, "204" | "304");
    let mut line = Vec::new();
    let mut length = None;
    let mut chunked = false;
    let mut headers = (&mut *upstream).take(16 << 10);
    loop {
        line.clear();
        if headers.read_until(b'\n', &mut line)? == 0 {
            return Err(io::ErrorKind::UnexpectedEof.into());
        }
        if line == b"\r\n" {
            break;
        }
        let text = std::str::from_utf8(&line).map_err(io::Error::other)?;
        let (name, value) = text.split_once(':').ok_or(io::ErrorKind::InvalidData)?;
        if name.eq_ignore_ascii_case("content-length") {
            length = Some(value.trim().parse::<u64>().map_err(io::Error::other)?);
        } else if name.eq_ignore_ascii_case("transfer-encoding") {
            chunked = value.trim().eq_ignore_ascii_case("chunked");
        }
        response.extend_from_slice(&line);
    }
    response.extend_from_slice(b"Connection: close\r\n\r\n");
    // Continue draining the host archive reply when an APT client cancels a request.
    let mut downstream = Drain {
        destination: client,
        disconnected: false,
    };
    downstream.write_all(&response)?;
    if has_body {
        if let Some(size) = length {
            copy_exact(upstream, &mut downstream, size)?;
        } else if chunked {
            loop {
                line.clear();
                (&mut *upstream).take(64).read_until(b'\n', &mut line)?;
                let size = u64::from_str_radix(
                    std::str::from_utf8(&line).map_err(io::Error::other)?.trim(),
                    16,
                )
                .map_err(io::Error::other)?;
                downstream.write_all(&line)?;
                copy_exact(upstream, &mut downstream, size + 2)?;
                if size == 0 {
                    break;
                }
            }
        } else {
            return Err(io::ErrorKind::InvalidData.into());
        }
    }
    Ok(())
}

fn copy_exact(source: &mut impl Read, destination: &mut impl Write, count: u64) -> io::Result<()> {
    if io::copy(&mut source.take(count), destination)? == count {
        Ok(())
    } else {
        Err(io::ErrorKind::UnexpectedEof.into())
    }
}

struct Drain<'a> {
    destination: &'a mut TcpStream,
    disconnected: bool,
}

impl Write for Drain<'_> {
    fn write(&mut self, data: &[u8]) -> io::Result<usize> {
        if !self.disconnected && self.destination.write_all(data).is_err() {
            self.disconnected = true;
        }
        Ok(data.len())
    }
    fn flush(&mut self) -> io::Result<()> {
        Ok(())
    }
}
