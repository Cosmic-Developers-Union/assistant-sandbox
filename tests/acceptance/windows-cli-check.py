#!/usr/bin/env python3
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

"""Verify the Windows CLI and retain its startup diagnostics on timeout."""

import os
from pathlib import Path
import re
import subprocess
import sys
from tempfile import TemporaryDirectory, TemporaryFile


def check(binary, arguments, expected, *, expected_code=0, expected_stderr=None, stdout_contains=False, env=None):
    print(f"Running {arguments!r}", flush=True)
    with TemporaryFile() as output, TemporaryFile() as diagnostics:
        try:
            result = subprocess.run(
                [str(binary), *arguments],
                stdin=subprocess.DEVNULL,
                stdout=output,
                stderr=diagnostics,
                timeout=100,
                env=env,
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
        return stderr


if __name__ == "__main__":
    binary = Path(sys.argv[1]).resolve(strict=True)
    auto = dict(os.environ, ASSISTANT_SANDBOX_QEMU_ACCELERATOR="auto")
    diagnostics = check(
        binary,
        ["--debug", "-c", "sleep 1; uname -m; printf stderr-ok >&2; exit 7", "--memory", "768m"],
        b"x86_64",
        expected_code=7,
        expected_stderr=b"stderr-ok",
        env=auto,
    )
    assert (
        b"using WHPX hardware acceleration" in diagnostics
        or (b"TCG software emulation" in diagnostics and b"WHPX unavailable:" in diagnostics)
    ), diagnostics
    host_times = []
    for point in (b"starting QEMU", b"first kernel serial line received", b"initramfs entry received", b"guest ready"):
        matches = re.findall(rb"debug: qemu \+([0-9.]+)s " + point, diagnostics)
        assert matches, (point, diagnostics)
        host_times.append(float(matches[-1]))
    assert host_times == sorted(host_times), (host_times, diagnostics)
    for point in (b"kernel decompressor output received", b"kernel decompressor handoff received"):
        assert re.search(rb"debug: qemu \+[0-9.]+s " + point, diagnostics), diagnostics
    assert b"debug: firmware " in diagnostics, diagnostics
    assert re.search(rb"debug: boot-profile initcalls captured [1-9][0-9]*", diagnostics), diagnostics
    assert re.search(rb"debug: boot-profile initcall +[0-9.]+ ms ", diagnostics), diagnostics
    for phase in (
        b"initramfs entry", b"base root mounted", b"overlay root mounted",
        b"guest shell entered", b"workspace setup complete", b"APT relay ready",
        b"guest control channel ready",
    ):
        assert any(b"debug: guest" in line and phase in line for line in diagnostics.splitlines()), diagnostics
    check(
        binary, ["-c", "printf tcg-ok", "--memory", "768m"], b"tcg-ok",
        expected_stderr=b"TCG software emulation",
        env=dict(os.environ, ASSISTANT_SANDBOX_QEMU_ACCELERATOR="tcg"),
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
