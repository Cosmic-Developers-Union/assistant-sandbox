// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//! Multiplexed TCP streams carried by the dedicated guest character port.
use std::{
    collections::HashMap,
    io::{self, BufReader, Read, Write},
    net::{Shutdown, TcpStream},
    sync::{
        Arc, Mutex,
        atomic::{AtomicU32, Ordering::Relaxed},
    },
    thread,
    time::Duration,
};

const MAX_DATA: usize = 16 << 10;
const MAX_STREAMS: usize = 32;
const OPEN: u8 = 1;
const READY: u8 = 2;
const DENIED: u8 = 3;
const DATA: u8 = 4;
const EOF: u8 = 5;
const RESET: u8 = 6;
const FAILED: u8 = 7;

#[derive(Clone)]
pub struct Relay(Arc<Inner>);

struct Inner {
    output: Mutex<Box<dyn Write + Send>>,
    streams: Mutex<Option<HashMap<u32, Stream>>>,
    next: AtomicU32,
    parity: u32,
}

struct Stream {
    socket: TcpStream,
    pending: bool,
    http: bool,
    eof: u8,
}

impl Relay {
    pub fn new(output: impl Write + Send + 'static, guest: bool) -> Self {
        let parity = u32::from(guest);
        Self(Arc::new(Inner {
            output: Mutex::new(Box::new(output)),
            streams: Mutex::new(Some(HashMap::new())),
            next: AtomicU32::new(2 + parity),
            parity,
        }))
    }

    pub fn is_open(&self) -> bool {
        self.0.streams.lock().unwrap().is_some()
    }

    pub fn open(&self, socket: TcpStream, target: &[u8], http: bool) -> io::Result<()> {
        let id = self.0.next.fetch_add(2, Relaxed);
        self.insert(id, socket, true, http)?;
        if let Err(err) = self.send(OPEN, id, target) {
            self.reset(id);
            return Err(err);
        }
        Ok(())
    }

    pub fn serve(
        &self,
        input: impl Read,
        connect: impl Fn(&[u8]) -> io::Result<TcpStream> + Send + Sync + 'static,
    ) -> io::Result<()> {
        let mut input = BufReader::with_capacity(MAX_DATA + 9, input);
        let result = (|| {
            let mut header = [0; 9];
            loop {
                if input.read(&mut header[..1])? == 0 {
                    return Ok(());
                }
                input.read_exact(&mut header[1..])?;
                let kind = header[0];
                let id = u32::from_le_bytes(header[1..5].try_into().unwrap());
                let length = u32::from_le_bytes(header[5..9].try_into().unwrap()) as usize;
                if length > MAX_DATA || (length != 0 && !matches!(kind, OPEN | DATA)) {
                    return Err(io::ErrorKind::InvalidData.into());
                }
                let mut data = vec![0; length];
                input.read_exact(&mut data)?;
                match kind {
                    OPEN if id % 2 != self.0.parity => {
                        let streams = self.0.streams.lock().unwrap();
                        let table = streams.as_ref().ok_or(io::ErrorKind::BrokenPipe)?;
                        if table.len() >= MAX_STREAMS || table.contains_key(&id) {
                            drop(streams);
                            self.send(FAILED, id, &[])?;
                            continue;
                        }
                        drop(streams);
                        let result = connect(&data).and_then(|socket| {
                            let reader = socket.try_clone()?;
                            self.insert(id, socket, false, false)?;
                            Ok(reader)
                        });
                        match result {
                            Ok(reader) => {
                                self.send(READY, id, &[])?;
                                self.pump(id, reader);
                            }
                            Err(err) => self.send(
                                if err.kind() == io::ErrorKind::PermissionDenied {
                                    DENIED
                                } else {
                                    FAILED
                                },
                                id,
                                &[],
                            )?,
                        }
                    }
                    READY => {
                        if let Some((mut socket, http)) = self.activate(id)? {
                            if http
                                && socket
                                    .write_all(b"HTTP/1.1 200 Connection Established\r\n\r\n")
                                    .is_err()
                            {
                                self.reset(id);
                                self.send(RESET, id, &[])?;
                                continue;
                            }
                            self.pump(id, socket);
                        }
                    }
                    DENIED | FAILED => {
                        if let Some(mut stream) = self.remove(id) {
                            if stream.http {
                                let text = if kind == DENIED {
                                    "403 Forbidden"
                                } else {
                                    "502 Bad Gateway"
                                };
                                let _ = write!(
                                    stream.socket,
                                    "HTTP/1.1 {text}\r\nConnection: close\r\nContent-Length: 0\r\n\r\n"
                                );
                            }
                            let _ = stream.socket.shutdown(Shutdown::Both);
                        }
                    }
                    DATA => {
                        let socket = {
                            let streams = self.0.streams.lock().unwrap();
                            streams
                                .as_ref()
                                .and_then(|table| table.get(&id))
                                .filter(|stream| !stream.pending && stream.eof & 2 == 0)
                                .map(|stream| stream.socket.try_clone())
                                .transpose()?
                        };
                        if let Some(mut socket) = socket
                            && socket.write_all(&data).is_err()
                        {
                            self.reset(id);
                            self.send(RESET, id, &[])?;
                        }
                    }
                    EOF => self.eof(id, 2),
                    RESET => self.reset(id),
                    _ => return Err(io::ErrorKind::InvalidData.into()),
                }
            }
        })();
        if let Some(streams) = self.0.streams.lock().unwrap().take() {
            for stream in streams.values() {
                let _ = stream.socket.shutdown(Shutdown::Both);
            }
        }
        result
    }

    fn insert(&self, id: u32, socket: TcpStream, pending: bool, http: bool) -> io::Result<()> {
        // Accepted sockets can inherit nonblocking mode from their listener.
        socket.set_nonblocking(false)?;
        socket.set_nodelay(true)?;
        socket.set_read_timeout(None)?;
        socket.set_write_timeout(Some(Duration::from_secs(3)))?;
        let mut streams = self.0.streams.lock().unwrap();
        let table = streams.as_mut().ok_or(io::ErrorKind::BrokenPipe)?;
        if table.len() >= MAX_STREAMS || table.contains_key(&id) {
            return Err(io::Error::other("too many sandbox connections"));
        }
        table.insert(
            id,
            Stream {
                socket,
                pending,
                http,
                eof: 0,
            },
        );
        Ok(())
    }

    fn activate(&self, id: u32) -> io::Result<Option<(TcpStream, bool)>> {
        let mut streams = self.0.streams.lock().unwrap();
        if let Some(stream) = streams.as_mut().and_then(|table| table.get_mut(&id))
            && stream.pending
        {
            stream.pending = false;
            return Ok(Some((stream.socket.try_clone()?, stream.http)));
        }
        Ok(None)
    }

    fn pump(&self, id: u32, mut socket: TcpStream) {
        let relay = self.clone();
        thread::spawn(move || {
            let mut buffer = [0; MAX_DATA];
            loop {
                match socket.read(&mut buffer) {
                    Ok(0) => {
                        let _ = relay.send(EOF, id, &[]);
                        relay.eof(id, 1);
                        break;
                    }
                    Ok(count) => {
                        if relay.send(DATA, id, &buffer[..count]).is_err() {
                            relay.reset(id);
                            break;
                        }
                    }
                    Err(err) if err.kind() == io::ErrorKind::Interrupted => continue,
                    Err(_) => {
                        relay.reset(id);
                        let _ = relay.send(RESET, id, &[]);
                        break;
                    }
                }
            }
        });
    }

    fn eof(&self, id: u32, bit: u8) {
        let mut streams = self.0.streams.lock().unwrap();
        if let Some(table) = streams.as_mut()
            && let Some(stream) = table.get_mut(&id)
        {
            stream.eof |= bit;
            if bit == 2 {
                let _ = stream.socket.shutdown(Shutdown::Write);
            }
            if stream.eof == 3 {
                table.remove(&id);
            }
        }
    }

    fn remove(&self, id: u32) -> Option<Stream> {
        self.0.streams.lock().unwrap().as_mut()?.remove(&id)
    }

    fn reset(&self, id: u32) {
        if let Some(stream) = self.remove(id) {
            let _ = stream.socket.shutdown(Shutdown::Both);
        }
    }

    fn send(&self, kind: u8, id: u32, data: &[u8]) -> io::Result<()> {
        let mut output = self.0.output.lock().unwrap();
        let mut frame = Vec::with_capacity(9 + data.len());
        frame.push(kind);
        frame.extend_from_slice(&id.to_le_bytes());
        frame.extend_from_slice(&(data.len() as u32).to_le_bytes());
        frame.extend_from_slice(data);
        output.write_all(&frame)?;
        output.flush()
    }
}
