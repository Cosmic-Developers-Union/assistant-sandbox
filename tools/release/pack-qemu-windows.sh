#!/bin/sh
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

# Package the Windows x64 QEMU executable, its imported DLLs and PC boot ROMs.
set -eu
if [ "$#" -ne 1 ]; then
    echo "usage: $0 OUTPUT.tar.gz" >&2
    exit 2
fi
output=$1
stage=$(mktemp -d "${TMPDIR:-/tmp}/assistant-qemu-windows.XXXXXX")
trap 'rm -rf "$stage"' EXIT
name=qemu-w64-setup-20260811.exe
installer="$stage/$name"
# This installer is authenticated by its pinned SHA-512 before extraction.
curl -kfsSL --retry 3 "https://qemu.weilnetz.de/w64/2026/$name" -o "$installer"
printf '%s  %s\n' 5bcf9eed634e8575a37b74f445af41a2fe4106da512d0c30c368301d4c105037fdfab40a5287367a28a957624cddebbc8c07e16c88ab6634f554cdf3d16bf543 "$installer" | sha512sum -c -
7z x -y "-o$stage/full" "$installer" 'qemu-system-x86_64.exe' '*.dll' VERSION COPYING COPYING.LIB README.rst \
    'share/bios-256k.bin' 'share/linuxboot_dma.bin' 'share/kvmvapic.bin' >/dev/null
python3 - "$stage/full" "$output" <<'PY'
import gzip
from pathlib import Path
import re
import subprocess
import sys
import tarfile

root = Path(sys.argv[1])
dlls = {p.name.lower(): p.name for p in root.glob("*.dll")}
files = {
    "VERSION", "COPYING", "COPYING.LIB", "README.rst",
    "share/bios-256k.bin", "share/linuxboot_dma.bin", "share/kvmvapic.bin",
}
pending = ["qemu-system-x86_64.exe"]
while pending:
    member = pending.pop()
    if member in files:
        continue
    files.add(member)
    pe = subprocess.check_output(["objdump", "-p", root / member], text=True)
    for dependency in re.findall(r"DLL Name: (\S+)", pe):
        path = dlls.get(dependency.lower())
        if path:
            pending.append(path)

def normalize(entry):
    entry.uid = entry.gid = entry.mtime = 0
    entry.uname = entry.gname = ""
    return entry

with open(sys.argv[2], "wb") as output, gzip.GzipFile(fileobj=output, mode="wb", filename="", mtime=0) as compressed, \
        tarfile.open(fileobj=compressed, mode="w") as archive:
    for member in sorted(files):
        archive.add(root / member, arcname=member, recursive=False, filter=normalize)
PY
