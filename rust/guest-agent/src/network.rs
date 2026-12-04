// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

use assistant_sandbox_protocol::relay::Relay;
use std::{
    fs::{self, OpenOptions},
    io::{self, Read, Write},
    net::{TcpListener, TcpStream},
    thread,
    time::Duration,
};

pub fn serve(token: Option<&str>) -> io::Result<()> {
    let mut channel = OpenOptions::new()
        .read(true)
        .write(true)
        .open("/dev/assistant-network")?;
    if let Some(token) = token {
        channel.write_all(token.as_bytes())?;
    }
    let relay = Relay::new(channel.try_clone()?, true);
    if std::env::var_os("ASSISTANT_SANDBOX_HTTPS").is_some() {
        let listener = TcpListener::bind(("127.0.0.1", 18444))?;
        let relay = relay.clone();
        thread::spawn(move || {
            for socket in listener.incoming() {
                let Ok(mut socket) = socket else { break };
                if let Ok(target) = connect_target(&mut socket) {
                    let _ = relay.open(socket, &target, true);
                } else {
                    let _ = socket.write_all(b"HTTP/1.1 400 Bad Request\r\nConnection: close\r\nContent-Length: 0\r\n\r\n");
                }
            }
        });
    }
    fs::write("/run/assistant-sandbox/network-ready", [])?;
    relay.serve(channel, |target| {
        let target: [u8; 2] = target.try_into().map_err(|_| io::ErrorKind::InvalidInput)?;
        let address = ([127, 0, 0, 1], u16::from_le_bytes(target)).into();
        TcpStream::connect_timeout(&address, Duration::from_secs(2))
    })
}

fn connect_target(socket: &mut TcpStream) -> io::Result<Vec<u8>> {
    socket.set_read_timeout(Some(Duration::from_secs(3)))?;
    let mut header = Vec::new();
    for _ in 0..8192 {
        let mut byte = [0];
        socket.read_exact(&mut byte)?;
        header.push(byte[0]);
        if header.ends_with(b"\r\n\r\n") {
            let header = std::str::from_utf8(&header).map_err(io::Error::other)?;
            let mut words = header
                .lines()
                .next()
                .unwrap_or_default()
                .split_ascii_whitespace();
            if words.next() == Some("CONNECT")
                && let Some(target) = words.next()
                && target.len() <= 260
                && matches!(words.next(), Some("HTTP/1.0" | "HTTP/1.1"))
                && words.next().is_none()
            {
                return Ok(target.as_bytes().to_vec());
            }
            break;
        }
    }
    Err(io::ErrorKind::InvalidData.into())
}
