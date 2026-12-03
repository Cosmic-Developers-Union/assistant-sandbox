"""Run the same versioned Rust core used by the CLI."""

from __future__ import annotations

from base64 import b64decode
from dataclasses import asdict, dataclass
import json
import os
from pathlib import Path
import platform
from queue import Queue
import struct
import subprocess
from tempfile import TemporaryDirectory
from threading import Lock, Thread
from typing import TypedDict
from ._contract import MAX_FRAME, MAX_OUTPUT, MAX_RUNNING, MAX_SCRIPT, PROTOCOL_VERSION, Mount, Options


class SandboxError(RuntimeError):
    pass


@dataclass
class Outcome:
    type: str
    code: int | None = None
    message: str | None = None


@dataclass
class Event:
    type: str
    stream: str | None = None
    data: bytes = b""
    outcome: Outcome | None = None
    stdout_truncated: bool = False
    stderr_truncated: bool = False
    shell_closed: bool = False


class Execution:
    def __init__(self, identifier: int) -> None:
        self.id = identifier
        self._events: Queue[Event] = Queue()

    def next(self, timeout: float | None = None) -> Event:
        return self._events.get(timeout=timeout)

    def __iter__(self):
        while True:
            event = self.next()
            yield event
            if event.type == "finished":
                return


class Runtime:
    def __init__(self, bundle: str | os.PathLike[str]) -> None:
        self.bundle = Path(bundle).resolve(strict=True)

    def create(self, options: Options | None = None) -> Sandbox:
        return Sandbox(self, options or Options())

    def open(self, options: Options | None = None) -> Sandbox:
        return self.create(options)

    def run(
        self, script: str | None = None, options: Options | None = None, *, input: bytes = b"",
    ) -> subprocess.CompletedProcess[bytes]:
        options = options or Options()
        overrides = {"mode": options.mode or "command"}
        if script is not None:
            overrides["script"] = script
        with TemporaryDirectory(prefix="assistant-runtime-") as temporary:
            location = Path(temporary)
            arguments = self._prepare(location, options, **overrides)
            process = subprocess.run(arguments, input=input, capture_output=True, check=False)
            check_result(location)
            return process

    def _prepare(self, location: Path, options: Options, **mode) -> list[str]:
        system = platform.system()
        if system not in ("Linux", "Windows") or platform.machine().lower() not in ("x86_64", "amd64"):
            raise SandboxError("the current runtime requires Linux or Windows amd64")
        runner = location / ("core.exe" if system == "Windows" else "core")
        runner.write_bytes(read_core(self.bundle))
        runner.chmod(0o700)
        configuration = location / "config.json"
        with configuration.open("x", encoding="utf-8") as stream:
            json.dump({name: value for name, value in asdict(options).items() if value is not None} | mode, stream)
        return [str(runner), str(self.bundle), str(configuration), str(location / "result")]


class Sandbox:
    def __init__(self, runtime: Runtime, options: Options) -> None:
        self._temporary = TemporaryDirectory(prefix="assistant-runtime-")
        location = Path(self._temporary.name)
        self._lock = Lock()
        self._send = Lock()
        self._jobs: dict[int, Execution] = {}
        self._calls: dict[int, Queue] = {}
        self._counter = 0
        self._closed: SandboxError | None = None
        self._ready: Queue[SandboxError | None] = Queue(1)
        try:
            arguments = runtime._prepare(location, options, mode="exec")
            self._process = subprocess.Popen(arguments, stdin=subprocess.PIPE, stdout=subprocess.PIPE)
        except BaseException:
            self._temporary.cleanup()
            raise
        self._reader = Thread(target=self._read, name="assistant-sandbox-events", daemon=True)
        self._reader.start()
        try:
            error = self._ready.get(timeout=60 if platform.system() == "Windows" or options.engine == "qemu" else 12)
            if error is not None:
                raise error
        except BaseException:
            self.close()
            raise

    def exec(self, script: str, *, timeout_ms: int | None = None, output_limit: int = 64 << 10) -> Execution:
        return self._exec(script, timeout_ms=timeout_ms, output_limit=output_limit)

    def _exec(self, script: str, *, timeout_ms: int | None, output_limit: int, session: int | None = None) -> Execution:
        if len(script.encode()) > MAX_SCRIPT or not 0 <= output_limit <= MAX_OUTPUT or (
            timeout_ms is not None and timeout_ms <= 0
        ):
            raise ValueError("invalid script, timeout or output limit")
        with self._lock:
            if self._closed:
                raise self._closed
            if len(self._jobs) >= MAX_RUNNING:
                raise SandboxError("sandbox command concurrency limit reached")
            self._counter += 1
            job = Execution(self._counter)
            self._jobs[job.id] = job
        try:
            request = {"type": "exec", "id": job.id, "script": script, "timeout_ms": timeout_ms, "output_limit": output_limit}
            if session is not None:
                request.update(type="shell_run", session=session)
            self._request(**request)
        except BaseException:
            with self._lock:
                self._jobs.pop(job.id, None)
            raise
        return job

    def open_shell(self) -> ShellSession:
        opened = self._call("shell_open")
        return ShellSession(self, opened["session"])

    def desktop(self) -> Desktop:
        self._call("desktop_open")
        return Desktop(self)

    def _call(self, action: str, **params):
        inbox: Queue = Queue(1)
        with self._lock:
            if self._closed:
                raise self._closed
            self._counter += 1
            identifier = self._counter
            self._calls[identifier] = inbox
        try:
            self._request(type=action, id=identifier, **params)
            response = inbox.get()
            if "error" in response:
                raise SandboxError(response["error"])
            return response.get("value")
        finally:
            with self._lock:
                self._calls.pop(identifier, None)

    def cancel(self, identifier: int) -> None:
        self._request(type="cancel", id=identifier)

    def close(self) -> None:
        self.destroy()

    def destroy(self) -> None:
        with self._send:
            if not self._process.stdin.closed:
                self._process.stdin.close()
        try:
            self._process.wait(timeout=6)
        except subprocess.TimeoutExpired:
            self._process.kill()
            self._process.wait()
        finally:
            self._reader.join(timeout=2)
            self._temporary.cleanup()

    def __enter__(self) -> Sandbox:
        return self

    def __exit__(self, *_info) -> None:
        self.close()

    def _request(self, **request) -> None:
        with self._send:
            if self._process.stdin.closed:
                raise SandboxError("sandbox session is closed")
            self._process.stdin.write(json.dumps(request, ensure_ascii=False).encode() + b"\n")
            self._process.stdin.flush()

    def _read(self) -> None:
        started = False
        try:
            with self._process.stdout as stream:
                first = stream.readline(MAX_FRAME + 1)
                if not first:
                    self._process.wait()
                    check_result(Path(self._temporary.name))
                if not first or json.loads(first) != {"type": "ready", "version": PROTOCOL_VERSION}:
                    raise SandboxError("sandbox did not send a compatible startup event")
                self._ready.put(None)
                started = True
                while line := stream.readline(MAX_FRAME + 1):
                    if len(line) > MAX_FRAME or not line.endswith(b"\n"):
                        raise SandboxError("invalid sandbox event frame")
                    message = json.loads(line)
                    identifier = message.pop("id")
                    if message["type"] == "reply":
                        with self._lock:
                            inbox = self._calls.pop(identifier, None)
                            if inbox is not None:
                                inbox.put_nowait(message)
                        continue
                    if message["type"] == "output":
                        message["data"] = bytes(message["data"])
                    elif message["type"] == "finished":
                        message["outcome"] = Outcome(**message["outcome"])
                    else:
                        raise SandboxError("unknown sandbox event")
                    event = Event(**message)
                    with self._lock:
                        job = self._jobs.get(identifier)
                        if job is not None:
                            job._events.put(event)
                            if event.type == "finished":
                                del self._jobs[identifier]
            error = SandboxError("sandbox event stream closed")
        except (SandboxError, OSError, ValueError, TypeError, KeyError) as cause:
            error = SandboxError(str(cause))
        if not started:
            self._ready.put(error)
        with self._lock:
            self._closed = error
            for job in self._jobs.values():
                job._events.put(Event("finished", outcome=Outcome("failed", message=str(error))))
            self._jobs.clear()
            for call in self._calls.values():
                call.put_nowait({"error": str(error)})
            self._calls.clear()



class ShellSession:
    def __init__(self, sandbox: Sandbox, identifier: int) -> None:
        self.id = identifier
        self._sandbox = sandbox
        self._closed = False

    def run(self, script: str, *, timeout_ms: int | None = None, output_limit: int = 64 << 10) -> Execution:
        if self._closed:
            raise SandboxError("shell session is closed")
        return self._sandbox._exec(script, timeout_ms=timeout_ms, output_limit=output_limit, session=self.id)

    def interrupt(self, identifier: int) -> None:
        self._sandbox.cancel(identifier)

    def close(self) -> None:
        if not self._closed:
            self._sandbox._call("shell_close", session=self.id)
            self._closed = True

    def __enter__(self) -> ShellSession:
        return self

    def __exit__(self, *_info) -> None:
        self.close()


class Point(TypedDict):
    x: int
    y: int


class _RequiredAction(TypedDict):
    type: str


class DesktopAction(_RequiredAction, total=False):
    x: int
    y: int
    button: str
    keys: list[str]
    path: list[Point]
    text: str
    scroll_x: int
    scroll_y: int


class Desktop:
    def __init__(self, sandbox: Sandbox) -> None:
        self._sandbox = sandbox
        self._closed = False

    def frame(self, actions: list[DesktopAction] | None = None) -> bytes:
        if self._closed:
            raise SandboxError("desktop is closed")
        result = self._sandbox._call("desktop_frame", actions=actions or [])
        return b64decode(result["png"], validate=True)

    def close(self) -> None:
        self._closed = True


def read_core(bundle: Path) -> bytes:
    with bundle.open("rb") as stream:
        size = os.fstat(stream.fileno()).st_size
        if size < 24:
            raise SandboxError("missing sandbox image bundle")
        stream.seek(size - 24)
        start, length, magic = struct.unpack("<QQ8s", stream.read(24))
        index = size - 24 - length
        if magic != b"ASBPACK1" or length > 64 << 10 or not 0 <= start <= index:
            raise SandboxError("invalid sandbox image bundle")
        stream.seek(index)
        entry = json.loads(stream.read(length)).get("core", {})
        offset, count = entry.get("offset", -1), entry.get("len", 0)
        if not 0 < count <= 32 << 20 or not 0 <= offset <= index - start - count:
            raise SandboxError("invalid sandbox runtime entry")
        stream.seek(start + offset)
        core = stream.read(count)
        if len(core) != count:
            raise SandboxError("incomplete sandbox runtime entry")
        return core


def check_result(location: Path) -> None:
    result = location / "result"
    if result.exists():
        raise SandboxError(result.read_text())


# Retain the historical SDK name.
Session = Sandbox
