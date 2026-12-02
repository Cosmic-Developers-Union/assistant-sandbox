#!/usr/bin/env python3
"""Drive the release CLI through a real PTY and retain a complete transcript."""

from __future__ import annotations

import argparse
import re
from pathlib import Path

from node_pty import HarnessError, PTYSession, interrupt_node
from perf_samples import NATIVE_LATENCY_LIMITS

BENCHMARK = "console.time('bench'); let s = 0; for (let i = 0; i < 1e8; i++) s += Math.sqrt(i); console.timeEnd('bench'); console.log(s);"
RESULT = "666666661666.567"


def run_case(
    binary: Path,
    transcript: Path,
    strict: bool,
    expect_backend: str | None,
    expect_arch: str | None,
    backend: str | None,
    interrupt_only: bool,
) -> None:
    command = [str(binary)]
    if backend is not None:
        command.append("--backend=" + backend)
    if strict:
        command.append("--allow-guest-rwx=false")
    shell_timeout = node_timeout = 180.0
    interrupt_timeout = exit_timeout = 15.0
    if expect_backend == "linux/amd64":
        shell_timeout = 2 * NATIVE_LATENCY_LIMITS["shell_ready_seconds"]
        node_timeout = 2 * NATIVE_LATENCY_LIMITS["node_ready_seconds"]
        interrupt_timeout = 2 * NATIVE_LATENCY_LIMITS["interrupt_seconds"]
        exit_timeout = 2 * NATIVE_LATENCY_LIMITS["exit_seconds"]
    elif expect_backend == "riscv64" and interrupt_only:
        shell_timeout = 3.0
        node_timeout = 10.0
    session = PTYSession(command, transcript, controlling=True)
    try:
        startup = session.expect(b"sandbox:/work# ", shell_timeout, "initial shell prompt")
        banners = re.findall(rb"(?m)^assistant-sandbox [^ \r\n]+ \((linux/amd64|riscv64)\)\r?$", startup)
        if len(banners) != 1 or (expect_backend is not None and banners[0] != expect_backend.encode()):
            raise HarnessError(f"unexpected startup banner: {startup!r}")
        warnings = startup.count(b"assistant-sandbox: warning: using the slower RISC-V compatibility backend")
        if warnings != int(banners[0] == b"riscv64" and backend is None):
            raise HarnessError(f"unexpected fallback warnings: {startup!r}")
        if any(marker.encode() in startup for marker in ("进入交互会话", "执行后端=")):
            raise HarnessError(f"legacy startup text: {startup!r}")
        if expect_backend == "linux/amd64":
            if b"cannot set terminal process group" in startup or b"no job control in this shell" in startup:
                raise HarnessError(f"Bash did not acquire its controlling terminal: {startup!r}")
            session.send("if [[ $- == *m* ]]; then printf 'job-control-%s\\n' on; fi\n")
            session.expect(b"job-control-on\r\n", 5, "Bash job control")
            session.expect(b"sandbox:/work# ", 5, "shell prompt after checking job control")
            session.send("printf 'line-edit-%s\\n' ac\x1b[Db\n")
            session.expect(b"line-edit-abc\r\n", 15, "Bash left-arrow editing")
            session.expect(b"sandbox:/work# ", 15, "shell prompt after editing")
        session.send("node\n")
        session.expect(b"> ", node_timeout, "first Node prompt")
        if strict:
            session.send("console.log(process.version, process.arch, 6 * 7)\n")
            session.expect(b"42", 60, "strict Node arithmetic")
            session.expect(b"> ", 10, "strict Node prompt after arithmetic")
        else:
            session.send("process.version\n")
            session.expect(b"v22.", 30, "guest Node version")
            session.expect(b"> ", 10, "Node prompt after version")
            if expect_arch is not None:
                session.send("process.arch\n")
                session.expect(expect_arch.encode(), 30, "guest Node architecture")
                session.expect(b"> ", 10, "Node prompt after architecture")
            if expect_backend is not None:
                session.send("process.env.ASSISTANT_SANDBOX_BACKEND\n")
                session.expect(expect_backend.encode(), 30, "actual guest backend")
                session.expect(b"> ", 10, "Node prompt after backend")
            if not interrupt_only:
                session.send(BENCHMARK + "\n")
                session.expect(b"bench:", 600, "benchmark timing")
                session.expect(RESULT.encode(), 60, "benchmark result")
                session.expect(b"> ", 60, "Node prompt after benchmark")
                session.send("s\n")
                session.expect(RESULT.encode(), 30, "persistent s variable")
                session.expect(b"> ", 10, "Node prompt after variable readback")
            recovery = interrupt_node(session, interrupt_timeout)
            if recovery > interrupt_timeout:
                raise HarnessError(f"Node Ctrl-C recovery took {recovery:.3f}s")
        session.send(".exit\n")
        session.expect(b"sandbox:/work# ", exit_timeout, "shell prompt after Node")
        session.send("printf 'shell-recovered-%s\\n' yes\n")
        session.expect(b"shell-recovered-yes\r\n", 15, "usable Bash after Node exit")
        session.expect(b"sandbox:/work# ", 15, "Bash prompt after command")
        if expect_backend == "linux/amd64":
            session.send("printf 'pty-tail-%s' verified; exit\n")
            session.expect(b"pty-tail-verified", 15, "final output before Bash exits")
        else:
            session.send("exit\n")
        code = session.finish()
        if code != 0:
            raise RuntimeError(f"CLI exited with {code}")
    finally:
        session.close()


def run_no_pty_case(binary: Path, transcript: Path) -> None:
    session = PTYSession([str(binary), "--no-pty", "--session"], transcript, controlling=True)
    try:
        session.send("printf 'no-pty-%s\\n' \"$ASSISTANT_SANDBOX_BACKEND\"; exit\n")
        session.expect(b"no-pty-linux/amd64\r\n", 30, "native no-PTY output")
        code = session.finish()
        if code != 0:
            raise RuntimeError(f"no-PTY CLI exited with {code}")
    finally:
        session.close()


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("binary", type=Path)
    parser.add_argument("transcript", type=Path)
    parser.add_argument("--strict", action="store_true")
    parser.add_argument("--expect-backend")
    parser.add_argument("--expect-arch")
    parser.add_argument("--backend", choices=("linux/amd64", "riscv64"))
    parser.add_argument("--interrupt-only", action="store_true", help="skip the slow compute benchmark")
    args = parser.parse_args()
    args.transcript.parent.mkdir(parents=True, exist_ok=True)
    args.transcript.write_bytes(b"")
    run_case(
        args.binary.resolve(), args.transcript, args.strict, args.expect_backend,
        args.expect_arch, args.backend, args.interrupt_only,
    )
    if args.expect_backend == "linux/amd64":
        no_pty_log = args.transcript.with_suffix(".no-pty.log")
        run_no_pty_case(args.binary.resolve(), no_pty_log)
    print(f"PTY acceptance passed: {'strict' if args.strict else 'default'}; transcript={args.transcript}")


if __name__ == "__main__":
    main()
