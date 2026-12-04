#!/usr/bin/env python3
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

"""Exercise the local resource API and noVNC entry points."""

import base64
import json
from pathlib import Path
import select
import signal
import socket
import struct
import subprocess
import sys
from urllib.error import HTTPError
from urllib.parse import urlsplit
from urllib.request import Request, urlopen


def check_viewer(url: str) -> None:
    with urlopen(url, timeout=20) as viewer:
        assert b"./viewer/novnc.js" in viewer.read()
    endpoint = urlsplit(url)
    with socket.create_connection((endpoint.hostname, endpoint.port), timeout=25) as sock, sock.makefile("rb") as wire:
        sock.sendall((
            f"GET {endpoint.path}vnc HTTP/1.1\r\n"
            f"Host: {endpoint.netloc}\r\nOrigin: {endpoint.scheme}://{endpoint.netloc}\r\n"
            "Connection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\n"
            "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Protocol: binary\r\n\r\n"
        ).encode())
        status = wire.readline()
        assert status.startswith(b"HTTP/1.1 101"), status
        while line := wire.readline():
            if line == b"\r\n":
                break
        banner = bytearray()
        while len(banner) < 12:
            head = wire.read(2)
            assert len(head) == 2 and (head[0] & 0x0f) in (0, 2), head
            count = head[1] & 0x7f
            if count == 126:
                count = struct.unpack(">H", wire.read(2))[0]
            assert 0 < count <= 4096, count
            banner.extend(wire.read(count))
        assert banner == b"RFB 003.008\n", banner


def check(binary: Path, engine: str) -> None:
    with subprocess.Popen([str(binary), "serve"], stdout=subprocess.PIPE) as server:
        try:
            host = json.loads(server.stdout.readline())

            def call(method, path, value=None):
                body = None if value is None else json.dumps(value).encode()
                request = Request(host["url"] + "/v1/sandboxes" + path, method=method, data=body)
                request.add_header("Authorization", f"Bearer {host['token']}")
                request.add_header("Content-Type", "application/json")
                with urlopen(request, timeout=70) as response:
                    if response.headers["Content-Type"] == "application/x-ndjson":
                        return [json.loads(line) for line in response]
                    raw = response.read()
                    return json.loads(raw) if raw else None

            sandbox = call("POST", "", {"engine": engine, "memory_mib": 768})
            path = "/" + sandbox["id"]
            shell = call("POST", path + "/shells")["id"]

            def run(script):
                run_id = call("POST", f"{path}/shells/{shell}/runs", {"script": script})["id"]
                return f"{path}/runs/{run_id}/events"

            first = call("GET", run("cd /tmp; export VALUE=retained"))
            assert first[-1]["outcome"]["code"] == 0, first
            info = call("GET", path)
            assert info["id"] == sandbox["id"] and info["shells"] == [shell], info
            events_url = run("printf '%s %s' \"$PWD\" \"$VALUE\"")
            events = call("GET", events_url)
            assert events[-1]["outcome"]["code"] == 0, events
            stdout = b"".join(base64.b64decode(event["data"]) for event in events if event["stream"] == "stdout")
            assert stdout == b"/tmp retained", stdout
            replay = call("GET", events_url + "?after=" + str(events[0]["sequence"]))
            assert replay == events[1:], replay
            viewer = host["url"] + call("POST", path + "/desktop/view")["url"]
            check_viewer(viewer)
            call("DELETE", f"{path}/shells/{shell}")
            call("DELETE", path)
            assert call("GET", "") == []
            try:
                urlopen(viewer, timeout=5).close()
            except HTTPError as error:
                assert error.code == 404, error
            else:
                raise AssertionError("viewer was still accessible after destroying the sandbox")
        finally:
            server.send_signal(signal.SIGINT)
            assert server.wait(timeout=10) == 0


def check_desktop_flag(binary: Path, engine: str) -> None:
    with subprocess.Popen(
        [str(binary), "--desktop", "--engine", engine, "--memory", "768m"], stdout=subprocess.PIPE
    ) as server:
        try:
            assert select.select([server.stdout], [], [], 65)[0], "no desktop URL"
            check_viewer(server.stdout.readline().decode().strip())
        finally:
            if server.poll() is None:
                server.send_signal(signal.SIGINT)
            assert server.wait(timeout=10) == 0


if __name__ == "__main__":
    binary = Path(sys.argv[1]).resolve()
    engine = sys.argv[2] if len(sys.argv) > 2 else "auto"
    check(binary, engine)
    check_desktop_flag(binary, engine)
    print("Host lifecycle, stateful shell, stream replay and noVNC entry points passed")
