# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

"""Python interface to the embedded Rust runtime."""

from __future__ import annotations

from dataclasses import asdict, dataclass
import json
from os import PathLike
from pathlib import Path
from typing import TYPE_CHECKING, Iterator, Protocol, TypedDict, runtime_checkable

from ._contract import Options

if TYPE_CHECKING:
    from . import _native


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


@dataclass
class Completed:
    returncode: int
    stdout: bytes
    stderr: bytes


def _launch(options: Options, **overrides: object) -> str:
    return json.dumps({key: value for key, value in asdict(options).items() if value is not None} | overrides)


class Execution:
    def __init__(self, handle: _native.Execution) -> None:
        self._handle = handle

    @property
    def id(self) -> int:
        return self._handle.id

    def next(self, timeout: float | None = None) -> Event:
        event = self._handle.next(timeout)
        outcome = event.outcome
        return Event(
            type=event.kind, stream=event.stream, data=event.data,
            outcome=Outcome(outcome.kind, outcome.code, outcome.message) if outcome is not None else None,
            stdout_truncated=event.stdout_truncated, stderr_truncated=event.stderr_truncated,
            shell_closed=event.shell_closed,
        )

    def __iter__(self) -> Iterator[Event]:
        while True:
            event = self.next()
            yield event
            if event.type == "finished":
                return


class Runtime:
    def __init__(self, bundle: str | PathLike[str]) -> None:
        self.bundle = Path(bundle).resolve(strict=True)

    def create(self, options: Options | None = None) -> Sandbox:
        from . import _native

        return Sandbox(_native.create(str(self.bundle), _launch(options or Options())))

    open = create

    def run(
        self, script: str | None = None, options: Options | None = None, *, input: bytes = b"",
    ) -> Completed:
        from . import _native

        options = options or Options()
        configuration = _launch(options, mode=options.mode or "command", script=(options.script or "") if script is None else script)
        return Completed(*_native.run(str(self.bundle), configuration, input))


class Sandbox:
    def __init__(self, handle: _native.Sandbox) -> None:
        self._handle = handle

    def exec(self, script: str, *, timeout_ms: int | None = None, output_limit: int = 64 << 10) -> Execution:
        return Execution(self._handle.exec(script, timeout_ms, output_limit))

    def open_shell(self) -> ShellSession:
        return ShellSession(self._handle.open_shell())

    def desktop(self) -> Desktop:
        return Desktop(self._handle.desktop())

    def cancel(self, identifier: int) -> None:
        self._handle.cancel(identifier)

    def destroy(self) -> None:
        self._handle.destroy()

    close = destroy

    def __enter__(self) -> Sandbox:
        return self

    def __exit__(self, *_info: object) -> None:
        self.destroy()


class ShellSession:
    def __init__(self, handle: _native.ShellSession) -> None:
        self._handle = handle

    @property
    def id(self) -> int:
        return self._handle.id

    def run(self, script: str, *, timeout_ms: int | None = None, output_limit: int = 64 << 10) -> Execution:
        return Execution(self._handle.run(script, timeout_ms, output_limit))

    def interrupt(self, identifier: int) -> None:
        self._handle.interrupt(identifier)

    def close(self) -> None:
        self._handle.close()

    def __enter__(self) -> ShellSession:
        return self

    def __exit__(self, *_info: object) -> None:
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


@runtime_checkable
class Vnc(Protocol):
    def read(self, timeout: float = 30.0) -> bytes: ...
    def write(self, data: bytes) -> None: ...
    def close(self) -> None: ...


class Desktop:
    def __init__(self, handle: _native.Desktop) -> None:
        self._handle = handle

    def frame(self, actions: list[DesktopAction] | None = None) -> bytes:
        return self._handle.frame(json.dumps(actions or []))

    def open_vnc(self) -> Vnc:
        return self._handle.open_vnc()

    def close(self) -> None:
        self._handle.close()


Session = Sandbox
