use std::{
    io::{self, BufRead, BufReader, Read, Write},
    os::unix::net::UnixStream,
    time::Duration,
};

pub fn serve(mut channel: UnixStream) -> io::Result<()> {
    let agent = ureq::AgentBuilder::new()
        .redirects(0)
        .timeout_connect(Duration::from_secs(10))
        .timeout_read(Duration::from_secs(30))
        .timeout_write(Duration::from_secs(30))
        .build();
    let mut requests = BufReader::new(channel.try_clone()?);
    loop {
        let mut header = Vec::new();
        let mut input = (&mut requests).take(16 << 10);
        if input.read_until(b'\n', &mut header)? == 0 {
            return Ok(());
        }
        let request = std::str::from_utf8(&header).map_err(io::Error::other)?;
        let mut words = request.split_ascii_whitespace();
        let method = words.next().unwrap_or_default();
        let path = words.next().unwrap_or_default();
        let version = words.next();
        if !matches!(method, "GET" | "HEAD")
            || version != Some("HTTP/1.1")
            || words.next().is_some()
            || !allowed(path)
        {
            return forbidden(&mut channel);
        }
        let mut upstream = agent
            .request(method, &format!("https://deb.debian.org{path}"))
            .set("Accept-Encoding", "identity");
        let head = method == "HEAD";
        loop {
            header.clear();
            if input.read_until(b'\n', &mut header)? == 0 {
                return Ok(());
            }
            if header == b"\r\n" || header == b"\n" {
                break;
            }
            let header = std::str::from_utf8(&header)
                .map_err(io::Error::other)?
                .trim_end();
            let (name, value) = header.split_once(':').ok_or(io::ErrorKind::InvalidData)?;
            let value = value.trim();
            match name.to_ascii_lowercase().as_str() {
                "content-length" if value != "0" => return forbidden(&mut channel),
                "transfer-encoding" => return forbidden(&mut channel),
                "if-none-match" | "if-modified-since" | "if-range" | "range" | "user-agent" => {
                    upstream = upstream.set(name, value);
                }
                _ => {}
            }
        }
        let response = match upstream.call() {
            Ok(response) | Err(ureq::Error::Status(_, response)) => response,
            Err(_) => {
                channel.write_all(b"HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")?;
                continue;
            }
        };
        let size = response
            .header("Content-Length")
            .and_then(|value| value.parse::<u64>().ok());
        let body = !head && !matches!(response.status(), 204 | 304);
        write!(
            channel,
            "HTTP/1.1 {} {}\r\n",
            response.status(),
            response.status_text()
        )?;
        for name in [
            "Content-Type",
            "Last-Modified",
            "ETag",
            "Content-Range",
            "Accept-Ranges",
            "Cache-Control",
            "Date",
        ] {
            if let Some(value) = response
                .header(name)
                .filter(|value| !value.contains(['\r', '\n']))
            {
                write!(channel, "{name}: {value}\r\n")?;
            }
        }
        if let Some(size) = size {
            write!(channel, "Content-Length: {size}\r\n")?;
        } else if body {
            channel.write_all(b"Transfer-Encoding: chunked\r\n")?;
        }
        channel.write_all(b"\r\n")?;
        if body {
            let mut content = response.into_reader();
            if size.is_some() {
                io::copy(&mut content, &mut channel)?;
            } else {
                let mut buffer = [0; 32 << 10];
                loop {
                    let length = content.read(&mut buffer)?;
                    write!(channel, "{length:x}\r\n")?;
                    channel.write_all(&buffer[..length])?;
                    channel.write_all(b"\r\n")?;
                    if length == 0 {
                        break;
                    }
                }
            }
        }
    }
}

fn allowed(path: &str) -> bool {
    (path.starts_with("/debian/") || path.starts_with("/debian-security/"))
        && path.split('/').skip(1).all(|part| {
            !part.is_empty()
                && !matches!(part, "." | "..")
                && part.bytes().all(|ch| {
                    ch.is_ascii_alphanumeric() || matches!(ch, b'.' | b'+' | b'_' | b'-' | b'~')
                })
        })
}

fn forbidden(channel: &mut UnixStream) -> io::Result<()> {
    channel.write_all(b"HTTP/1.1 403 Forbidden\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
}
