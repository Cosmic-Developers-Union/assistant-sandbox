#!/usr/bin/env python3
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0
import json
import os
import platform
import re
import shutil
import statistics
import struct
import subprocess
import sys
from pathlib import Path

CODECS = ("gzip", "lz4")
SAMPLES = 12
MEMORY = "4g"
FOOTER = struct.Struct("<QQ8s")
METRICS = {
    "spawn_to_decompressor_ms": ("qemu", "starting QEMU", "kernel decompressor output received"),
    "decompressor_to_handoff_ms": ("qemu", "kernel decompressor output received", "kernel decompressor handoff received"),
    "kernel_to_initramfs_ms": ("qemu", "first kernel serial line received", "initramfs entry received"),
    "spawn_to_guest_ready_ms": ("qemu", "starting QEMU", "guest ready"),
}


def replace_kernel(template, destination, kernel):
    with template.open("rb") as source, destination.open("wb") as output:
        source.seek(-FOOTER.size, os.SEEK_END)
        end = source.tell()
        base, index_length, magic = FOOTER.unpack(source.read(FOOTER.size))
        assert magic == b"ASBPACK1" and base == 0 and 0 < index_length <= 65536
        index_offset = end - index_length
        source.seek(index_offset)
        index = json.loads(source.read(index_length))
        source.seek(0)
        shutil.copyfileobj(source, output, length=1 << 20)
        output.truncate(index_offset)
        output.seek(index_offset)
        kernel_data = kernel.read_bytes()
        index["qemu_kernel"] = {"offset": index_offset, "len": len(kernel_data)}
        output.write(kernel_data)
        encoded_index = json.dumps(index, separators=(",", ":")).encode()
        output.write(encoded_index)
        output.write(FOOTER.pack(base, len(encoded_index), magic))


def run(cli, args, env, log):
    with log.open("wb") as output:
        process = subprocess.run([cli, *args], env=env, stdout=output, stderr=subprocess.STDOUT, timeout=100)
    text = log.read_text(encoding="utf-8", errors="replace")
    if process.returncode:
        raise RuntimeError(f"{cli.name} {args} exited {process.returncode}\n{text}")
    return text


def parse(text):
    if "using WHPX hardware acceleration" not in text or "[ok] Guest shutdown" not in text:
        raise ValueError(text)

    def timestamp(source, label):
        match = re.search(rf"^debug: {source} \+([0-9.]+)s {re.escape(label)}(?:\b|$)", text, re.MULTILINE)
        if not match:
            raise ValueError(f"missing {label}")
        return float(match[1])

    rows = {}
    for metric, (source, first, last) in METRICS.items():
        duration = (timestamp(source, last) - timestamp(source, first)) * 1000
        if duration < 0:
            raise ValueError(f"negative interval for {metric}")
        rows[metric] = round(duration, 1)
    rows["launch_to_agent_ready_ms"] = round(timestamp("doctor", "guest agent protocol ready") * 1000, 1)
    return rows


def summarize(samples, sizes):
    lines = [
        f"{platform.platform()} · WHPX · {MEMORY} · {SAMPLES} paired cold VM boots with prepared assets",
        "",
        "| Metric | gzip median | LZ4 median | Median paired saving | LZ4 faster |",
        "| --- | ---: | ---: | ---: | ---: |",
    ]
    for metric in samples["gzip"][0]:
        gzip = [row[metric] for row in samples["gzip"]]
        lz4 = [row[metric] for row in samples["lz4"]]
        savings = [a - b for a, b in zip(gzip, lz4)]
        lines.append(
            f"| {metric} | {statistics.median(gzip):.1f} | {statistics.median(lz4):.1f} "
            f"| {statistics.median(savings):+.1f} | {sum(value > 0 for value in savings)}/{SAMPLES} |"
        )
    lines += ["", "| Asset | gzip | LZ4 |", "| --- | ---: | ---: |"]
    for metric in sizes["gzip"]:
        lines.append(f"| {metric} | {sizes['gzip'][metric]:,} | {sizes['lz4'][metric]:,} |")
    return "\n".join(lines) + "\n"


def main():
    baseline, kernels, results = (Path(arg).resolve() for arg in sys.argv[1:])
    results.mkdir(parents=True, exist_ok=True)
    cli = baseline / "assistant-sandbox-cli-windows-amd64.exe"
    engine = baseline / "assistant-sandbox-engine-qemu-windows-amd64.tar.gz"
    template = baseline / "assistant-sandbox-core-windows-amd64.bundle"
    env = os.environ | {
        "ASSISTANT_SANDBOX_QEMU_ENGINE": str(engine),
        "ASSISTANT_SANDBOX_QEMU_ACCELERATOR": "whpx",
    }
    run(cli, ["engines", "pull", "qemu"], env, results / "prepare-engine.log")
    bundles = {}
    for codec in CODECS:
        bundles[codec] = baseline / f"{codec}.bundle"
        replace_kernel(template, bundles[codec], kernels / f"{codec}.bzImage.zst")
        guest = env | {"ASSISTANT_SANDBOX_BUNDLE": str(bundles[codec])}
        run(cli, ["images", "pull"], guest, results / f"prepare-{codec}.log")
    samples = {codec: [] for codec in CODECS}
    for index in range(SAMPLES + 2):
        for codec in CODECS if index % 2 == 0 else reversed(CODECS):
            guest = env | {"ASSISTANT_SANDBOX_BUNDLE": str(bundles[codec])}
            text = run(cli, ["doctor", "--memory", MEMORY, "--debug"], guest, results / f"{index:02}-{codec}.log")
            metrics = parse(text)
            print(f"{index:02} {codec} {metrics}", flush=True)
            if index >= 2:
                samples[codec].append(metrics)
    sizes = json.loads((kernels / "sizes.json").read_text())
    (results / "samples.json").write_text(json.dumps({"samples": samples, "sizes": sizes}, indent=2), encoding="utf-8")
    report = summarize(samples, sizes)
    (results / "summary.md").write_text(report, encoding="utf-8")
    if summary := os.environ.get("GITHUB_STEP_SUMMARY"):
        with open(summary, "a", encoding="utf-8") as output:
            output.write(report)
    print(report)


if __name__ == "__main__":
    main()
