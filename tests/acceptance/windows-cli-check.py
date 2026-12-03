#!/usr/bin/env python3
"""Verify the Windows CLI and retain its startup diagnostics on timeout."""

from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryFile


def check(binary, arguments, expected):
    print(f"Running {arguments!r}", flush=True)
    with TemporaryFile() as output, TemporaryFile() as diagnostics:
        try:
            result = subprocess.run(
                [str(binary), *arguments],
                stdin=subprocess.DEVNULL,
                stdout=output,
                stderr=diagnostics,
                timeout=100,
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
    probe = (
        "printf 'debug: command entered\\n' >/dev/console; "
        "uname -m; code=$?; "
        "printf 'debug: uname returned %s\\n' \"$code\" >/dev/console; exit \"$code\""
    )
    check(binary, ["--debug", "-c", probe, "--memory", "768m"], b"x86_64")
    check(binary, ["exec", "--memory", "768m", "printf sdk-ok"], b"sdk-ok")
    check(binary, ["nano", "-c", "echo nano-ok > test; cat test"], b"nano-ok")
