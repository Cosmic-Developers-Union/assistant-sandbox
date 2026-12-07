// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use assistant_sandbox_protocol::{Launch, relay::Relay};
use std::{
    collections::HashSet,
    io::{self, Read, Write},
    net::{IpAddr, TcpListener, TcpStream, ToSocketAddrs},
    thread,
    time::Duration,
};

pub struct Network {
    allow: HashSet<(String, u16)>,
    preview: Vec<(TcpListener, u16)>,
}

impl Network {
    pub fn try_clone(&self) -> io::Result<Self> {
        let preview = self
            .preview
            .iter()
            .map(|(listener, guest)| Ok((listener.try_clone()?, *guest)))
            .collect::<io::Result<_>>()?;
        Ok(Self {
            allow: self.allow.clone(),
            preview,
        })
    }

    pub fn open(launch: &Launch) -> io::Result<Option<Self>> {
        if launch.allow_egress.is_empty() && launch.publish.is_empty() {
            return Ok(None);
        }
        if launch.allow_egress.len() > 128 || launch.publish.len() > 16 {
            return Err(crate::invalid("too many sandbox network rules"));
        }
        let mut allow = HashSet::new();
        for entry in &launch.allow_egress {
            let entry = if entry.contains(':') {
                entry.clone()
            } else {
                format!("{entry}:443")
            };
            allow.insert(authority(&entry)?);
        }
        let mut preview = Vec::new();
        for entry in &launch.publish {
            let (host, guest) = entry
                .split_once(':')
                .ok_or_else(|| crate::invalid("publish expects HOST_PORT:GUEST_PORT"))?;
            let host = host
                .parse::<u16>()
                .map_err(|_| crate::invalid("invalid host port"))?;
            let guest = port(guest)?;
            let listener = TcpListener::bind(("127.0.0.1", host))?;
            listener.set_nonblocking(true)?;
            preview.push((listener, guest));
        }
        Ok(Some(Self { allow, preview }))
    }

    pub fn serve(self, input: impl Read, output: impl Write + Send + 'static) -> io::Result<()> {
        let relay = Relay::new(output, false);
        for (listener, guest) in self.preview {
            eprintln!("sandbox port {guest} at http://{}", listener.local_addr()?);
            let relay = relay.clone();
            thread::spawn(move || {
                while relay.is_open() {
                    match listener.accept() {
                        Ok((socket, _)) => {
                            let _ = relay.open(socket, &guest.to_le_bytes(), false);
                        }
                        Err(err) if err.kind() == io::ErrorKind::WouldBlock => {
                            thread::sleep(Duration::from_millis(20))
                        }
                        Err(_) => break,
                    }
                }
            });
        }
        let allow = self.allow;
        relay.serve(input, move |target| {
            let (host, port) = authority(
                std::str::from_utf8(target).map_err(|_| io::ErrorKind::PermissionDenied)?,
            )
            .map_err(|_| io::ErrorKind::PermissionDenied)?;
            if !allow.contains(&(host.clone(), port)) {
                return Err(io::ErrorKind::PermissionDenied.into());
            }
            let mut error = io::Error::new(
                io::ErrorKind::PermissionDenied,
                "no public address for egress target",
            );
            for address in (host.as_str(), port)
                .to_socket_addrs()?
                .filter(|address| public(address.ip()))
                .take(2)
            {
                match TcpStream::connect_timeout(&address, Duration::from_secs(3)) {
                    Ok(socket) => return Ok(socket),
                    Err(err) => error = err,
                }
            }
            Err(error)
        })
    }
}

fn port(value: &str) -> io::Result<u16> {
    value
        .parse::<u16>()
        .ok()
        .filter(|port| *port != 0)
        .ok_or_else(|| crate::invalid("expected a port between 1 and 65535"))
}

fn authority(value: &str) -> io::Result<(String, u16)> {
    let (host, value) = value
        .rsplit_once(':')
        .ok_or_else(|| crate::invalid("egress expects a DNS hostname and port"))?;
    let host = host.trim_end_matches('.').to_ascii_lowercase();
    if host.len() > 253
        || !host.contains('.')
        || host.parse::<IpAddr>().is_ok()
        || host.split('.').any(|label| {
            label.is_empty()
                || label.len() > 63
                || label.starts_with('-')
                || label.ends_with('-')
                || !label
                    .bytes()
                    .all(|byte| byte.is_ascii_alphanumeric() || byte == b'-')
        })
    {
        return Err(crate::invalid("egress expects a DNS hostname"));
    }
    Ok((host, port(value)?))
}

fn public(address: IpAddr) -> bool {
    match address {
        IpAddr::V4(ip) => {
            let [first, second, third, _] = ip.octets();
            first != 0
                && first < 224
                && !ip.is_loopback()
                && !ip.is_private()
                && !ip.is_link_local()
                && !ip.is_documentation()
                && !(first == 100 && (64..128).contains(&second))
                && !(first == 198 && (18..20).contains(&second))
                && !(first == 192 && second == 0 && matches!(third, 0 | 2))
        }
        IpAddr::V6(ip) => {
            let [first, second, ..] = ip.segments();
            first & 0xe000 == 0x2000
                && first != 0x2002
                && !(first == 0x2001 && (second < 0x0200 || second == 0x0db8))
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn bounds_egress_to_named_public_destinations() {
        assert_eq!(
            authority("Pypi.org.:443").unwrap(),
            ("pypi.org".into(), 443)
        );
        for value in [
            "https://pypi.org",
            "127.0.0.1:443",
            "host:0",
            "*.example.org:443",
        ] {
            assert!(authority(value).is_err(), "{value}");
        }
        for value in [
            "127.0.0.1",
            "169.254.169.254",
            "100.64.1.1",
            "::ffff:10.1.2.3",
            "fc00::1",
            "2002::1",
        ] {
            assert!(!public(value.parse().unwrap()), "{value}");
        }
        assert!(public("1.1.1.1".parse().unwrap()));
        assert!(public("2606:4700::1111".parse().unwrap()));
    }
}
