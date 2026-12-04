# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

"""Real-PTY driver and Node interruption probe used by release checks."""

from __future__ import annotations

import errno
import fcntl
import os
from pathlib import Path
import pty
import re
import select
import signal
import struct
import subprocess
import termios
import time


class HarnessError(RuntimeError):
    pass


class PTYSession:
    """A small reusable real-PTY session with byte-exact transcript capture."""

    def __init__(
        self, command: list[str], transcript: Path, *, controlling: bool = False,
        env: dict[str, str] | None = None,
    ) -> None:
        self.transcript = transcript
        self.transcript.parent.mkdir(parents=True, exist_ok=True)
        self.transcript.write_bytes(b"")
        self.master, slave = pty.openpty()
        fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 24, 120, 0, 0))
        def acquire_terminal() -> None:
            fcntl.ioctl(0, termios.TIOCSCTTY, 0)

        try:
            self.launch_started = time.monotonic()
            self.process = subprocess.Popen(
                command,
                stdin=slave,
                stdout=slave,
                stderr=slave,
                start_new_session=True,
                close_fds=True,
                preexec_fn=acquire_terminal if controlling else None,
                env=env,
            )
        except BaseException:
            os.close(slave)
            os.close(self.master)
            raise
        os.close(slave)
        self.pending = bytearray()
        self.closed = False
        self._released = False

    def read(self, timeout: float) -> bytes:
        ready, _, _ = select.select([self.master], [], [], timeout)
        if not ready:
            return b""
        try:
            chunk = os.read(self.master, 65536)
        except OSError as exc:
            if exc.errno == errno.EIO:
                self.closed = True
                return b""
            raise
        if not chunk:
            self.closed = True
            return b""
        with self.transcript.open("ab") as output:
            output.write(chunk)
        self.pending.extend(chunk)
        return chunk

    def expect(self, needle: bytes, timeout: float, description: str) -> bytes:
        deadline = time.monotonic() + timeout
        start = 0
        while time.monotonic() < deadline:
            found = self.pending.find(needle, start)
            if found >= 0:
                end = found + len(needle)
                data = bytes(self.pending[start:end])
                del self.pending[:end]
                return data
            self.read(min(0.25, max(0.0, deadline - time.monotonic())))
            if self.closed and self.process.poll() is not None:
                break
        raise HarnessError(
            f"timeout waiting for {description}; tail={bytes(self.pending[-2000:])!r}"
        )

    def expect_match(
        self, pattern: re.Pattern[bytes], timeout: float, description: str
    ) -> re.Match[bytes]:
        deadline = time.monotonic() + timeout
        start = 0
        while time.monotonic() < deadline:
            found = pattern.search(bytes(self.pending), start)
            if found is not None:
                end = found.end()
                del self.pending[:end]
                return found
            self.read(min(0.25, max(0.0, deadline - time.monotonic())))
            if self.closed and self.process.poll() is not None:
                break
        raise HarnessError(
            f"timeout waiting for {description}; tail={bytes(self.pending[-2000:])!r}"
        )

    def send(self, data: str) -> None:
        encoded = data.encode()
        while encoded:
            written = os.write(self.master, encoded)
            encoded = encoded[written:]

    def finish(self, timeout: float = 15) -> int:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            self.read(min(0.25, max(0.0, deadline - time.monotonic())))
            if self.process.poll() is not None:
                return self.process.returncode
        raise HarnessError("process did not exit after shell/REPL exit")

    def close(self) -> None:
        if self._released:
            return
        self._released = True
        try:
            if self.process.poll() is None:
                try:
                    os.killpg(self.process.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                try:
                    self.process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    self.process.kill()
                    self.process.wait(timeout=5)
        finally:
            os.close(self.master)


def interrupt_node(session: PTYSession, timeout: float) -> float:
    # The record separator appears only in the evaluated output. Wait for
    # it before sending Ctrl-C so the signal always lands during evaluation.
    session.send("console.log(String.fromCharCode(30) + 'node-running'); for (;;) {}\n")
    session.expect(b"\x1enode-running\r\n", timeout, "executing JavaScript before Ctrl-C")
    started = time.monotonic()
    session.send("\x03")
    session.expect(b"ERR_SCRIPT_EXECUTION_INTERRUPTED", timeout, "Node SIGINT response")
    session.expect(b"> ", timeout, "Node prompt after Ctrl-C")
    return time.monotonic() - started
