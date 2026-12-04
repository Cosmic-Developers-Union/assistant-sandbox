// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use std::{
    env,
    io::{self, BufRead, BufReader, Read, Write},
    time::Duration,
};

use percent_encoding::percent_decode_str;

const HOST: &str = "deb.debian.org";

pub fn serve(channel: impl Read + Write) -> io::Result<()> {
    let mut proxy = None;
    if !bypass_proxy(&proxy_env("NO_PROXY", "no_proxy").unwrap_or_default())
        && let Some(address) = proxy_env("HTTPS_PROXY", "https_proxy")
    {
        proxy = Some(ureq::Proxy::new(&address).map_err(|_| {
            io::Error::new(
                io::ErrorKind::InvalidInput,
                "invalid HTTPS proxy configuration",
            )
        })?);
    }
    let agent: ureq::Agent = ureq::Agent::config_builder()
        .proxy(proxy)
        .max_redirects(0)
        .http_status_as_error(false)
        .timeout_connect(Some(Duration::from_secs(10)))
        .timeout_recv_response(Some(Duration::from_secs(30)))
        .timeout_recv_body(Some(Duration::from_secs(30)))
        .build()
        .into();
    let mut requests = BufReader::new(channel);
    loop {
        let Some(Request { line, headers }) = request_headers(&mut requests)? else {
            return Ok(());
        };
        let channel = requests.get_mut();
        let mut words = line.split_ascii_whitespace();
        let method = words.next().unwrap_or_default();
        let path = words.next().unwrap_or_default();
        let version = words.next();
        let Some(headers) = headers.filter(|_| {
            matches!(method, "GET" | "HEAD")
                && version == Some("HTTP/1.1")
                && words.next().is_none()
                && allowed(path)
        }) else {
            forbidden(channel)?;
            continue;
        };
        let head = method == "HEAD";
        let url = format!("https://{HOST}{path}");
        let mut upstream = if head {
            agent.head(url)
        } else {
            agent.get(url)
        }
        .header("Accept-Encoding", "identity");
        for (name, value) in headers {
            upstream = upstream.header(name, value);
        }
        let mut response = match upstream.call() {
            Ok(response) => response,
            Err(_) => {
                channel.write_all(b"HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")?;
                continue;
            }
        };
        let size = response
            .headers()
            .get("Content-Length")
            .and_then(|value| value.to_str().ok())
            .and_then(|value| value.parse::<u64>().ok());
        let status = response.status();
        let body = !head && !matches!(status.as_u16(), 204 | 304);
        write!(channel, "HTTP/1.1 {status}\r\n")?;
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
                .headers()
                .get(name)
                .and_then(|value| value.to_str().ok())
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
            let mut content = response.body_mut().as_reader();
            if size.is_some() {
                io::copy(&mut content, channel)?;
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

struct Request {
    line: String,
    headers: Option<Vec<(String, String)>>,
}

// The guest relay sends bodyless requests. Read their complete header block
// before applying policy so rejection leaves the next request on a boundary.
fn request_headers(input: &mut impl BufRead) -> io::Result<Option<Request>> {
    let mut input = input.take(16 << 10);
    let mut line = Vec::new();
    if input.read_until(b'\n', &mut line)? == 0 {
        return Ok(None);
    }
    let request = String::from_utf8(std::mem::take(&mut line)).unwrap_or_default();
    let mut headers = Vec::new();
    let mut valid = true;
    loop {
        line.clear();
        if input.read_until(b'\n', &mut line)? == 0 || !line.ends_with(b"\n") {
            return Err(io::ErrorKind::InvalidData.into());
        }
        if line == b"\r\n" || line == b"\n" {
            return Ok(Some(Request {
                line: request,
                headers: valid.then_some(headers),
            }));
        }
        let Some((name, value)) = std::str::from_utf8(&line)
            .ok()
            .and_then(|line| line.trim_end().split_once(':'))
        else {
            valid = false;
            continue;
        };
        let value = value.trim();
        match name.to_ascii_lowercase().as_str() {
            "content-length" if value != "0" => valid = false,
            "transfer-encoding" => valid = false,
            "if-none-match" | "if-modified-since" | "if-range" | "range" | "user-agent" => {
                headers.push((name.to_owned(), value.to_owned()));
            }
            _ => {}
        }
    }
}

fn allowed(path: &str) -> bool {
    let Some((archive, path)) = path.strip_prefix('/').and_then(|path| path.split_once('/')) else {
        return false;
    };
    matches!(
        percent_decode_str(archive).decode_utf8().as_deref(),
        Ok("debian" | "debian-security")
    ) && path.split('/').all(|part| {
        percent_decode_str(part).decode_utf8().is_ok_and(|part| {
            !part.is_empty()
                && !matches!(part.as_ref(), "." | "..")
                && part.bytes().all(|ch| {
                    ch.is_ascii_alphanumeric() || matches!(ch, b'.' | b'+' | b'_' | b'-' | b'~')
                })
        })
    })
}

fn proxy_env(upper: &str, lower: &str) -> Option<String> {
    [upper, lower]
        .into_iter()
        .find_map(|key| env::var(key).ok().filter(|s| !s.is_empty()))
}

fn bypass_proxy(exclusions: &str) -> bool {
    exclusions.split(',').any(|entry| {
        let entry = entry.trim().to_ascii_lowercase();
        let host = match entry.rsplit_once(':') {
            Some((host, "443")) => host,
            Some(_) => return false,
            None => entry.as_str(),
        };
        host == "*"
            || HOST == host
            || HOST.strip_suffix(host).is_some_and(|prefix| {
                !prefix.is_empty() && (host.starts_with('.') || prefix.ends_with('.'))
            })
    })
}

fn forbidden(channel: &mut impl Write) -> io::Result<()> {
    channel.write_all(b"HTTP/1.1 403 Forbidden\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn validates_encoded_archive_paths_by_component() {
        assert!(allowed("/debian/pool/main/g/gcc-14/g%2b%2B-14_amd64.deb"));
        assert!(allowed("/debian-security/dists/trixie-security/InRelease"));
        for path in [
            "/debian/%2e%2e/etc",
            "/debian/pool%2fprivate",
            "/debian/pkg%5cname",
            "/debian/pkg%252b",
            "/debian/pkg%2",
            "/debian/pkg%00",
            "/debian/pkg?query",
            "/debian/pkg#fragment",
            "/other/pkg",
        ] {
            assert!(!allowed(path), "{path}");
        }
    }

    #[test]
    fn respects_host_proxy_exclusions_for_the_archive() {
        for exclusions in ["*", "example.org, .debian.org", "deb.debian.org:443"] {
            assert!(bypass_proxy(exclusions), "{exclusions}");
        }
        for exclusions in ["", "notdebian.org", ".deb.debian.org", "deb.debian.org:80"] {
            assert!(!bypass_proxy(exclusions), "{exclusions}");
        }
    }
}
