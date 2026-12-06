#!/usr/bin/env python3
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

"""Verify the standalone CLI, shared guest, and latency on a real backend."""
import argparse
import base64
import importlib.util
import json
import os
from pathlib import Path
from queue import Queue
import signal
import socket
import subprocess
import sys
import tempfile
from threading import Thread
from time import monotonic, sleep
from urllib.request import urlopen

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "sdk/python/src"))
from assistant_sandbox import Host, Options

viewer_spec = importlib.util.spec_from_file_location("viewer_check", Path(__file__).with_name("host-check.py"))
viewer_check = importlib.util.module_from_spec(viewer_spec)
viewer_spec.loader.exec_module(viewer_check)

BROWSER_TIMEOUT_SECONDS = 150


class Process:
    def __init__(self, argv, env=None):
        flags = subprocess.CREATE_NEW_PROCESS_GROUP if os.name == "nt" else 0
        self.child = subprocess.Popen(argv, env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE, creationflags=flags)
        self.lines = Queue()
        Thread(target=self._read, daemon=True).start()

    def _read(self):
        for line in self.child.stdout:
            self.lines.put(line)
        self.lines.put(b"")

    def read(self, seconds=65):
        line = self.lines.get(timeout=seconds)
        assert line, f"process exited with {self.child.poll()}"
        return json.loads(line)

    def stop(self, *, protocol=False):
        if self.child.poll() is None:
            if protocol:
                self.child.stdin.close()
            else:
                stop = signal.CTRL_BREAK_EVENT if os.name == "nt" else signal.SIGINT
                self.child.send_signal(stop)
            try:
                assert self.child.wait(timeout=15) == 0
            except subprocess.TimeoutExpired:
                self.child.kill()
                self.child.wait(timeout=5)
                raise


def invoke_mcp(binary, host, guest, shell, token):
    env = os.environ | {"ASSISTANT_SANDBOX_HOST_TOKEN": token}
    attach = ["--host", host, "--sandbox", guest]
    process = Process([binary, "mcp", "--desktop", *attach, "--shell-id", str(shell)], env)
    next_id = 0

    def call(method, params, result=True):
        nonlocal next_id
        request = {"jsonrpc": "2.0", "method": method, "params": params}
        if result:
            next_id += 1
            request["id"] = next_id
        process.child.stdin.write((json.dumps(request) + "\n").encode())
        process.child.stdin.flush()
        if result:
            reply = process.read()
            assert reply.get("id") == next_id and "result" in reply, reply
            value = reply["result"]
            assert not value.get("isError"), value
            return value

    try:
        call("initialize", {"protocolVersion": "2025-11-25", "capabilities": {},
                            "clientInfo": {"name": "platform-check", "version": "1"}})
        call("notifications/initialized", {}, result=False)
        result = call("tools/call", {"name": "shell_run", "arguments": {"script": 'printf "%s" "$SAME_SHELL"'}})
        check = result["structuredContent"]
        assert check["exit_code"] == 0 and check["stdout"] == "attached", check
        result = call("tools/call", {"name": "desktop_frame", "arguments": {
            "actions": [{"type": "move", "x": 900, "y": 650}],
        }})
        image = base64.b64decode(result["content"][0]["data"], validate=True)
        assert image.startswith(b"\x89PNG\r\n\x1a\n")
    finally:
        process.stop(protocol=True)
    return subprocess.check_output([binary, "--desktop", *attach], env=env, text=True, timeout=20).strip()


def read_run(guest, script, shell=None, timeout_ms=None):
    run = guest.run(script, shell=shell, timeout_ms=timeout_ms)
    events = list(guest.events(run))
    stderr = b"".join(base64.b64decode(event["data"]) for event in events if event["stream"] == "stderr")
    assert events[-1]["outcome"].get("code") == 0, (events[-1], stderr.decode(errors="replace"))
    return b"".join(base64.b64decode(event["data"]) for event in events if event["stream"] == "stdout")


def check_browser(guest, shell):
    # Firefox preview is a functional check. Its cold-start time is recorded separately
    # from the VM and desktop latency budgets on shared runners.
    result = read_run(guest, f"python3 - {BROWSER_TIMEOUT_SECONDS} <<'PY'\n" + r'''
import json
from pathlib import Path
import subprocess
import sys
import time

timeout = int(sys.argv[1])
title_pattern = 'Sandbox Platform Preview'
profile = Path('/tmp/browser-check-profile')
profile.mkdir(exist_ok=True)
# Keep first-run UI and speculative processes out of the single-page test.
(profile / 'user.js').write_text("""
user_pref("browser.shell.checkDefaultBrowser", false);
user_pref("browser.aboutwelcome.enabled", false);
user_pref("browser.newtab.preload", false);
user_pref("dom.ipc.processPrelaunch.enabled", false);
""")
log_path = Path('/tmp/firefox-check.log')
with log_path.open('wb') as log:
    started = time.monotonic()
    browser = subprocess.Popen([
        'firefox-esr', '--no-remote', '--profile', str(profile), 'http://127.0.0.1:8080/?browser=firefox',
    ], stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT)

deadline = started + timeout
while (remaining := deadline - time.monotonic()) > 0 and browser.poll() is None:
    try:
        window = subprocess.run([
            'xdotool', 'search', '--sync', '--onlyvisible', '--limit', '1', '--name', title_pattern,
            'getwindowname',
        ], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True, timeout=min(remaining, 5))
    except subprocess.TimeoutExpired:
        continue
    elapsed = time.monotonic() - started
    if window.returncode == 0 and title_pattern in window.stdout and elapsed < timeout:
        print(json.dumps({'title': window.stdout.strip(), 'seconds': elapsed}))
        break
    time.sleep(min(0.1, max(0, deadline - time.monotonic())))
else:
    status = browser.poll()
    print(f'Firefox did not show the preview within {timeout}s (process exit: {status}).', file=sys.stderr)
    for path in (log_path, Path('/tmp/http-check.log')):
        with path.open('rb') as log:
            log.seek(max(0, path.stat().st_size - 4096))
            print(f'{path.name}:\n{log.read().decode(errors="replace")}', file=sys.stderr)
    try:
        processes = subprocess.run([
            'ps', '-o', 'pid,stat,time,etime,args', '-p', str(browser.pid), '--ppid', str(browser.pid),
        ], capture_output=True, text=True, timeout=2)
        print(processes.stdout, file=sys.stderr)
    except subprocess.TimeoutExpired:
        pass
    sys.exit(1)
PY
''', shell, timeout_ms=(BROWSER_TIMEOUT_SECONDS + 5) * 1000)
    ready = json.loads(result)
    assert "Sandbox Platform Preview" in ready["title"] and ready["seconds"] < BROWSER_TIMEOUT_SECONDS, ready
    return ready["seconds"]


def check(binary, engine, browser, online):
    budgets = {"uml": (6, 12), "qemu": (25, 30)}
    limits = (48, 50) if os.name == "nt" else budgets[engine]
    with tempfile.TemporaryDirectory(prefix="assistant platform ") as temporary:
        directory = Path(temporary) / "shared workspace"
        directory.mkdir()
        (directory / "seed.txt").write_text("host-seed", encoding="utf-8")
        disk = Path(temporary) / "system.qcow2"
        with socket.socket() as candidate:
            candidate.bind(("127.0.0.1", 0))
            port = candidate.getsockname()[1]
        proc = Process([binary, "serve"])
        try:
            identity = proc.read(15)
            host = Host(identity["url"], identity["token"])
            start = monotonic()
            guest = host.create(Options(engine=engine, memory_mib=1536, directory=str(directory), system=str(disk),
                                        publish=[f"{port}:8080"], allow_egress=["registry.npmjs.org"]))
            try:
                shell = guest.open_shell()
                start_result = read_run(guest, 'export SAME_SHELL=attached; cat seed.txt', shell)
                first = monotonic() - start
                assert start_result == b"host-seed" and first < limits[0], first
                persisted = read_run(guest, """set -e
mkdir scratch
printf guest-write > scratch/output
mv scratch/output written.txt
rmdir scratch
printf retained >/var/tmp/platform-check
df -T "$PWD"
""")
                assert b"9p" in persisted, persisted
                assert (directory / "written.txt").read_bytes() == b"guest-write"

                started = monotonic()
                image = guest.desktop_frame()
                desktop = monotonic() - started
                assert image.startswith(b"\x89PNG\r\n\x1a\n") and desktop < limits[1], desktop
                viewer = invoke_mcp(binary, identity["url"], guest.id, shell, identity["token"])
                assert viewer == guest.desktop_url(), (viewer, guest.desktop_url())
                viewer_check.check_viewer(viewer)
                assert read_run(guest, "xdotool getmouselocation --shell", shell).startswith(b"X=900\nY=650\n")

                read_run(guest, """printf '<title>Sandbox Platform Preview</title><p>preview-ready</p>' > /tmp/index.html
python3 -m http.server --bind 127.0.0.1 --directory /tmp 8080 >/tmp/http-check.log 2>&1 &
""", shell)
                deadline = monotonic() + 20
                while True:
                    try:
                        with urlopen(f"http://127.0.0.1:{port}/", timeout=2) as response:
                            assert b"preview-ready" in response.read()
                        break
                    except (OSError, ValueError):
                        if monotonic() >= deadline:
                            raise
                        sleep(0.2)
                blocked = read_run(guest, "curl -fsS https://example.org 2>&1 || true", shell)
                assert b"403" in blocked, blocked
                if online:
                    assert b'"name":"npm"' in read_run(guest, "curl -fsS https://registry.npmjs.org/npm/latest", shell)
                browser_ready = check_browser(guest, shell) if browser else None
                print(json.dumps({"engine": engine, "first_command_seconds": first,
                                  "desktop_ready_seconds": desktop, "firefox_ready_seconds": browser_ready}))
            finally:
                guest.destroy()
            other = host.create(Options(engine=engine, memory_mib=768, directory=str(directory), read_only=True, system=str(disk)))
            try:
                assert read_run(other, """test -r written.txt && test "$(cat /var/tmp/platform-check)" = retained
if touch should-not-exist 2>/dev/null; then exit 1; fi
printf safe""") == b"safe"
            finally:
                other.destroy()
            assert not (directory / "should-not-exist").exists()
        finally:
            proc.stop()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    parser.add_argument("engine", choices=["uml", "qemu"])
    parser.add_argument("--browser", action="store_true")
    parser.add_argument("--online", action="store_true")
    parser.add_argument("--standard-user", action="store_true")
    args = parser.parse_args()
    binary = str(args.binary.resolve())
    if args.standard_user:
        import ctypes

        assert os.name == "nt" and not ctypes.windll.shell32.IsUserAnAdmin(), "an elevated token cannot verify standard-user operation"
        if not ctypes.windll.kernel32.GetConsoleCP():
            assert ctypes.windll.kernel32.AllocConsole(), "a console is required for CTRL_BREAK cleanup"
        with tempfile.TemporaryDirectory(prefix="sandbox doctor ") as workspace:
            subprocess.run(
                [binary, "doctor", "--memory", "768m", "--dir", workspace],
                stdin=subprocess.DEVNULL, check=True, timeout=100,
            )
    check(binary, args.engine, args.browser, args.online)
