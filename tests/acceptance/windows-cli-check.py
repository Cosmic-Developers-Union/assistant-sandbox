#!/usr/bin/env python3
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

"""Verify the Windows CLI and retain its startup diagnostics on timeout."""

from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory, TemporaryFile


def check(binary, arguments, expected, *, expected_code=0, expected_stderr=None, stdout_contains=False):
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
            output.seek(0)
            diagnostics.seek(0)
            stdout, stderr = output.read(), diagnostics.read()
            for data, destination in ((stdout, sys.stdout), (stderr, sys.stderr)):
                if data:
                    print(data.decode("utf-8", errors="replace").rstrip("\n"), file=destination, flush=True)
        assert result.returncode == expected_code, (result.returncode, stdout, stderr)
        if stdout_contains:
            assert expected in stdout, (stdout, stderr)
        else:
            assert stdout.strip() == expected, (stdout, stderr)
        if expected_stderr is not None:
            assert expected_stderr in stderr, stderr


if __name__ == "__main__":
    binary = Path(sys.argv[1]).resolve(strict=True)
    check(
        binary,
        ["--debug", "-c", "sleep 1; uname -m; printf stderr-ok >&2; exit 7", "--memory", "768m"],
        b"x86_64",
        expected_code=7,
        expected_stderr=b"stderr-ok",
    )
    check(binary, ["exec", "--memory", "768m", "printf sdk-ok"], b"sdk-ok")
    check(binary, ["nano", "-c", "echo nano-ok > test; cat test"], b"nano-ok")
    with TemporaryDirectory(prefix="sandbox workspace ") as workspace:
        check(
            binary, ["doctor", "--memory", "768m", "--dir", workspace],
            b"[ok] Guest shutdown", stdout_contains=True,
        )
        check(
            binary, ["doctor", "--dir", str(Path(workspace) / "missing")],
            b"[ok] Host:", expected_code=1, expected_stderr=b"workspace: pass an existing",
            stdout_contains=True,
        )
