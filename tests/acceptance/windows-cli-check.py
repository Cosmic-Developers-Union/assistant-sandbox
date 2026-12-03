#!/usr/bin/env python3
"""Verify the Windows CLI and retain its startup diagnostics on timeout."""

import os
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryFile


def check(binary, arguments, expected, *, timeout=100, environment=None):
    print(f"Running {arguments!r}", flush=True)
    with TemporaryFile() as output, TemporaryFile() as diagnostics:
        try:
            result = subprocess.run(
                [str(binary), *arguments],
                stdin=subprocess.DEVNULL,
                stdout=output,
                stderr=diagnostics,
                timeout=timeout,
                env=environment,
            )
        finally:
            for stream, destination in ((output, sys.stdout), (diagnostics, sys.stderr)):
                stream.seek(0)
                destination.write(stream.read().decode("utf-8", errors="replace"))
                destination.flush()
        output.seek(0)
        assert (result.returncode, output.read().strip()) == (0, expected)


if __name__ == "__main__":
    binary = Path(sys.argv[1]).resolve(strict=True)
    command = ["--debug", "-c", "uname -m", "--memory", "768m"]
    failures = []
    for name, arguments, extra in (
        ("default", command, {}),
        ("POSIX shell", [*command, "--shell", "sh"], {}),
        ("qemu64 CPU", command, {"ASSISTANT_SANDBOX_DIAG_CPU": "qemu64"}),
        ("single-threaded TCG", command, {"ASSISTANT_SANDBOX_DIAG_SINGLE_TCG": "1"}),
    ):
        print(f"Case {name}", flush=True)
        try:
            check(binary, arguments, b"x86_64", timeout=55, environment=os.environ | extra)
        except (AssertionError, subprocess.TimeoutExpired) as error:
            failures.append(name)
            print(f"Failed {name}, {error}", flush=True)
    assert not failures, failures
    check(binary, ["exec", "--memory", "768m", "printf sdk-ok"], b"sdk-ok")
    check(binary, ["nano", "-c", "echo nano-ok > test; cat test"], b"nano-ok")
