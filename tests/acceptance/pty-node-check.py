#!/usr/bin/env python3
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

"""Verify Bash and Node in the Linux guest using a real PTY."""

from __future__ import annotations

import argparse
import os
import re
from pathlib import Path
from time import monotonic

from node_pty import HarnessError, PTYSession, interrupt_node
from perf_samples import NATIVE_LATENCY_LIMITS

PROMPT = b"sandbox:/root/workspace# "
BACKEND = b"(linux/amd64)"
BENCHMARK = "console.time('bench'); let s = 0; for (let i = 0; i < 1e8; i++) s += Math.sqrt(i); console.timeEnd('bench'); console.log(s);"
RESULT = b"666666661666.567"


def run_case(binary: Path, transcript: Path) -> None:
    environment = os.environ | {"TERM": "xterm-ghostty", "TERMINFO": "/host-only/terminfo"}
    session = PTYSession([str(binary)], transcript, controlling=True, env=environment)
    try:
        startup = session.expect(PROMPT, 2 * NATIVE_LATENCY_LIMITS["shell_ready_seconds"], "initial shell prompt")
        shell_ready = monotonic() - session.launch_started
        if BACKEND + b"\r\n" not in startup or b"no job control in this shell" in startup:
            raise HarnessError(f"unexpected startup output: {startup!r}")
        session.send("bash\n")
        session.expect(PROMPT, 5, "nested Bash prompt")
        session.send("cd /tmp\n")
        session.expect(b"sandbox:/tmp# ", 5, "nested Bash prompt after cd")
        session.send("exit\n")
        session.expect(PROMPT, 5, "initial Bash prompt after exiting nested Bash")
        session.send("if [[ $TERM == xterm-ghostty ]] && clear; then printf 'ghostty-%s\\n' ok; fi\n")
        session.expect(b"ghostty-ok\r\n", 5, "Ghostty terminfo and clear")
        session.expect(PROMPT, 5, "shell prompt after clear")
        session.send("if [[ $- == *m* ]]; then printf 'job-control-%s\\n' on; fi\n")
        session.expect(b"job-control-on\r\n", 5, "Bash job control")
        session.expect(PROMPT, 5, "shell prompt after job control")
        session.send("printf 'line-edit-%s\\n' ac\x1b[Db\n")
        session.expect(b"line-edit-abc\r\n", 15, "Bash left-arrow editing")
        session.expect(PROMPT, 15, "shell prompt after editing")

        node_started = monotonic()
        session.send("node\n")
        # This timeout checks functionality. perf-node-check.py enforces the latency budget.
        session.expect(b"> ", 5, "first Node prompt")
        node_ready = monotonic() - node_started
        session.send("console.log(process.version, process.platform, process.arch)\n")
        session.expect_match(re.compile(rb"v\d+\.\d+\.\d+ linux x64"), 10, "Node runtime")
        session.expect(b"> ", 10, "Node prompt after runtime")
        session.send(BENCHMARK + "\n")
        session.expect(b"bench:", 30, "benchmark timing")
        session.expect(RESULT, 10, "benchmark result")
        session.expect(b"> ", 10, "Node prompt after benchmark")
        interrupt_node(session, 2 * NATIVE_LATENCY_LIMITS["interrupt_seconds"])
        session.send(".exit\n")
        session.expect(PROMPT, 2 * NATIVE_LATENCY_LIMITS["exit_seconds"], "shell prompt after Node")
        session.send("printf 'pty-tail-%s' verified; exit\n")
        session.expect(b"pty-tail-verified", 15, "final output before Bash exits")
        if session.finish() != 0:
            raise HarnessError("interactive CLI exited unsuccessfully")
        print(f"Bash ready in {shell_ready:.3f}s, Node ready in {node_ready:.3f}s")
    finally:
        session.close()


def run_no_pty_case(binary: Path, transcript: Path) -> None:
    session = PTYSession([str(binary), "--no-pty", "--session"], transcript, controlling=True)
    try:
        session.send("printf 'no-pty-%s\\n' \"$ASSISTANT_SANDBOX_BACKEND\"; exit\n")
        session.expect(b"no-pty-linux/amd64\r\n", 30, "no-PTY output")
        if session.finish() != 0:
            raise HarnessError("no-PTY CLI exited unsuccessfully")
    finally:
        session.close()


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("binary", type=Path)
    parser.add_argument("transcript", type=Path)
    args = parser.parse_args()
    binary = args.binary.resolve()
    run_case(binary, args.transcript)
    run_no_pty_case(binary, args.transcript.with_suffix(".no-pty.log"))
    print(f"PTY acceptance passed. Transcript {args.transcript}")


if __name__ == "__main__":
    main()
