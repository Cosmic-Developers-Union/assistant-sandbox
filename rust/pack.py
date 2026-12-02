#!/usr/bin/env python3
"""Append the unchanged Debian image frames and the Rust runner to one artifact."""

import argparse
import json
from pathlib import Path
import re
import shutil
import struct


def pack(output: Path, core: Path, agent: Path, qemu: Path | None = None) -> None:
    root = Path(__file__).resolve().parent.parent / "guest" / "hostroot"
    parts = sorted(root.glob("uml-debian-amd64.qcow2.zst.part*"))
    if not parts:
        raise ValueError("missing Debian image frames")
    size_match = re.search(r"^const debianQCOWBytes = (\d+)$",
                           (root / "archive_digest.go").read_text(), re.M)
    if size_match is None:
        raise ValueError("missing Debian image size")
    size = int(size_match[1])
    sources = {
        "core": [core],
        "agent": [agent],
        "kernel": [root / "uml-kernel-amd64.zst"],
        "qemu_kernel": [root / "qemu-kernel-amd64.zst"],
        "loader": [root / "uml-loader-amd64.zst"],
        "libc": [root / "uml-libc-amd64.zst"],
        "bootstrap": [root / "uml-bootstrap-amd64.zst"],
        "terminfo": [root / "xterm-ghostty.terminfo"],
        "system": [root / "uml-system-amd64.qcow2.zst"],
        "data": [root / "uml-data-amd64.qcow2.zst"],
        "index": [root / "uml-debian-amd64.index"],
        "debian": parts,
    }
    if qemu is not None:
        sources["qemu_runtime"] = [qemu]
    with output.open("ab") as bundle:
        start = bundle.tell()
        entries = {}
        for key, files in sources.items():
            offset = bundle.tell()
            for file in files:
                with file.open("rb") as source:
                    shutil.copyfileobj(source, bundle, 1 << 20)
            entries[key] = {"offset": offset - start, "len": bundle.tell() - offset}
        entries["root_size"] = {"offset": bundle.tell() - start, "len": 8}
        bundle.write(struct.pack("<Q", size))
        index = json.dumps(entries, separators=(",", ":")).encode()
        bundle.write(index)
        bundle.write(struct.pack("<QQ8s", start, len(index), b"ASBPACK1"))


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path)
    parser.add_argument("core", type=Path)
    parser.add_argument("agent", type=Path)
    parser.add_argument("--qemu", type=Path)
    config = parser.parse_args()
    pack(config.output, config.core, config.agent, config.qemu)


if __name__ == "__main__":
    main()
