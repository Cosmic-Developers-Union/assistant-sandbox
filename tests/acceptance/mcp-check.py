#!/usr/bin/env python3
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

"""Check MCP tool discovery, persistent Bash, and the shared guest desktop."""

import base64
import json
from pathlib import Path
import select
import struct
import subprocess
import sys
import tempfile

from browser_preview import (
    BROWSER_COMMAND_TIMEOUT_MS,
    PREVIEW_SERVER_SCRIPT,
    browser_preview_script,
    preview_ready_seconds,
)


def check(binary: Path, engine: str, desktop: bool) -> None:
    command = [str(binary), "mcp", "--engine", engine, "--memory", "1g" if desktop else "768m"]
    if desktop:
        command.append("--desktop")
    with tempfile.TemporaryFile() as diagnostics, subprocess.Popen(
        command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=diagnostics
    ) as session:
        request_id = 0

        def send(method, params, response=True, timeout=65):
            nonlocal request_id
            message = {"jsonrpc": "2.0", "method": method, "params": params}
            if response:
                request_id += 1
                message["id"] = request_id
            session.stdin.write((json.dumps(message) + "\n").encode())
            session.stdin.flush()
            if response:
                assert select.select([session.stdout], [], [], timeout)[0], method
                line = session.stdout.readline()
                assert line, f"MCP server closed before responding to {method}"
                reply = json.loads(line)
                assert reply["id"] == request_id and "result" in reply, reply
                return reply["result"]

        def call(name, **arguments):
            timeout = max(65, arguments.get("timeout_ms", 0) / 1000 + 5)
            result = send("tools/call", {"name": name, "arguments": arguments}, timeout=timeout)
            assert not result.get("isError"), result
            return result

        def shell(script, **options):
            return call("shell_run", script=script, **options)["structuredContent"]

        try:
            protocol = "2025-11-25"
            init = send("initialize", {
                "protocolVersion": protocol, "capabilities": {},
                "clientInfo": {"name": "release-check", "version": "1"},
            })
            assert init["protocolVersion"] == protocol and "tools" in init["capabilities"], init
            send("notifications/initialized", {}, response=False)
            tools = {tool["name"] for tool in send("tools/list", {})["tools"]}
            assert tools == ({"shell_run", "desktop_frame"} if desktop else {"shell_run"}), tools

            state = shell("cd /tmp; export VALUE=retained; sample() { printf '%s %s' \"$PWD\" \"$VALUE\"; }")
            assert state["exit_code"] == 0, state
            timed = shell("printf partial; sleep 10", timeout_ms=1200)
            assert timed["status"] == "timed_out" and timed["stdout"] == "partial", timed
            display = "test -S" if desktop else "test ! -S"
            retained = shell(f"sample; {display} /run/assistant-sandbox/desktop.rfb")
            assert retained["stdout"] == "/tmp retained" and retained["exit_code"] == 0, retained
            exited = shell("printf bad >&2; exit 7")
            assert exited["stderr"] == "bad" and exited["exit_code"] == 7 and exited["shell_closed"], exited
            assert shell("pwd")["stdout"] == "/root/workspace\n"
            if desktop:
                call("desktop_frame", actions=[{"type": "move", "x": 1050, "y": 700}])
                cursor = shell("xdotool getmouselocation --shell")
                assert cursor["stdout"].startswith("X=1050\nY=700\n"), cursor
                editor = shell(
                    "printf before > note.txt; mousepad \"$PWD/note.txt\" >/tmp/editor.log 2>&1 & "
                    "xdotool search --sync --onlyvisible --class mousepad windowactivate --sync",
                    timeout_ms=12000,
                )
                assert editor["exit_code"] == 0, editor
                result = call("desktop_frame", actions=[
                    {"type": "keypress", "keys": ["CTRL", "A"]},
                    {"type": "type", "text": "saved by the desktop"},
                    {"type": "keypress", "keys": ["CTRL", "S"]},
                ])
                frame, = result["content"]
                assert frame["type"] == "image" and frame["mimeType"] == "image/png", frame.keys()
                image = base64.b64decode(frame["data"], validate=True)
                assert image[:8] == b"\x89PNG\r\n\x1a\n", image[:8]
                assert struct.unpack(">II", image[16:24]) == (1280, 800)
                saved = shell(
                    "for i in $(seq 1 20); do grep -qx 'saved by the desktop' note.txt && break; sleep .1; done; cat note.txt"
                )
                assert saved["stdout"].strip() == "saved by the desktop", saved
                preview_server = shell(PREVIEW_SERVER_SCRIPT)
                assert preview_server["exit_code"] == 0, preview_server
                browser = shell(browser_preview_script(), timeout_ms=BROWSER_COMMAND_TIMEOUT_MS)
                assert browser["exit_code"] == 0, browser
                print(f'Firefox preview ready in {preview_ready_seconds(browser["stdout"]):.2f}s', flush=True)
            session.stdin.close()
            assert session.wait(timeout=15) == 0
        except BaseException:
            session.kill()
            session.wait(timeout=5)
            diagnostics.seek(0)
            print(diagnostics.read().decode(errors="replace"), file=sys.stderr)
            raise


if __name__ == "__main__":
    binary = Path(sys.argv[1]).resolve()
    engine = sys.argv[2] if len(sys.argv) > 2 else "auto"
    check(binary, engine, desktop=False)
    check(binary, engine, desktop=True)
    print("MCP discovery, stateful Bash, timeout, desktop input and PNG passed")
