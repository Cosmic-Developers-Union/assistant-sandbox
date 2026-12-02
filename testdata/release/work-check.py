#!/usr/bin/env python3
"""Check Responses-shaped calls against a real, shared Work desktop."""

import base64
import json
from pathlib import Path
import select
import struct
import subprocess
import sys
import tempfile


def check(binary: Path) -> None:
    with tempfile.TemporaryFile() as diagnostics, subprocess.Popen(
        [str(binary), "--work"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=diagnostics
    ) as session:
        def exchange(line: bytes, call_id: str):
            session.stdin.write(line)
            session.stdin.flush()
            ready, _, _ = select.select([session.stdout], [], [], 40)
            assert ready, f"no response for {call_id}"
            line = session.stdout.readline()
            assert line, f"guest closed before responding to {call_id}"
            response = json.loads(line)
            assert response["call_id"] == call_id, response
            return response

        def call(request_type: str, call_id: str, **fields):
            payload = {"type": request_type, "call_id": call_id, **fields}
            return exchange((json.dumps(payload) + "\n").encode(), call_id)

        try:
            malformed = exchange(b"{invalid JSON}\n", "")
            assert malformed["type"] == "error" and malformed["code"] == "invalid_request", malformed
            output = call("shell_call", "shell", action={
                "commands": ["pwd", "printf bad >&2; exit 7"], "max_output_length": 4096,
            })
            assert output["type"] == "shell_call_output", output
            assert output["max_output_length"] == 4096, output
            assert output["output"] == [
                {"stdout": "/root/workspace\n", "stderr": "", "outcome": {"type": "exit", "exit_code": 0}},
                {"stdout": "", "stderr": "bad", "outcome": {"type": "exit", "exit_code": 7}},
            ], output
            timed = call("shell_call", "timeout", action={"commands": ["printf partial; sleep 10"], "timeout_ms": 1200})
            assert timed["output"] == [{"stdout": "partial", "stderr": "", "outcome": {"type": "timeout"}}], timed

            pointer = call("computer_call", "pointer", actions=[
                {"type": "move", "x": 1050, "y": 700},
                {"type": "click", "x": 1050, "y": 700, "button": "left"},
                {"type": "double_click", "x": 1050, "y": 700},
                {"type": "scroll", "x": 1050, "y": 700, "scroll_x": -120, "scroll_y": 120},
                {"type": "drag", "path": [{"x": 1050, "y": 700}, {"x": 1100, "y": 740}]},
            ])
            assert pointer["type"] == "computer_call_output", pointer
            cursor = call("shell_call", "cursor", action={"commands": ["xdotool getmouselocation --shell"]})
            assert cursor["output"][0]["stdout"].startswith("X=1100\nY=740\n"), cursor

            editor = call("shell_call", "editor", action={"commands": [
                "set -e; test -x /usr/bin/firefox-esr; printf before > note.txt; "
                "mousepad \"$PWD/note.txt\" >/tmp/editor.log 2>&1 & "
                "xdotool search --sync --onlyvisible --class mousepad windowactivate --sync"
            ], "timeout_ms": 12000})
            assert editor["output"][0]["outcome"] == {"type": "exit", "exit_code": 0}, editor
            blocked = call("computer_call", "approval", pending_safety_checks=[{"id": "check-1"}], actions=[{"type": "screenshot"}])
            assert blocked["code"] == "approval_required", blocked
            desktop = call("computer_call", "desktop", actions=[
                {"type": "keypress", "keys": ["CTRL", "A"]},
                {"type": "type", "text": "saved by the desktop"},
                {"type": "keypress", "keys": ["CTRL", "S"]},
            ])
            assert desktop["type"] == "computer_call_output", desktop
            assert desktop["output"]["type"] == "computer_screenshot", desktop
            prefix, png = desktop["output"]["image_url"].split(",", 1)
            assert prefix == "data:image/png;base64", prefix
            image = base64.b64decode(png, validate=True)
            assert image[:8] == b"\x89PNG\r\n\x1a\n", image[:8]
            assert struct.unpack(">II", image[16:24]) == (1280, 800)
            saved = call("shell_call", "read", action={"commands": [
                "for i in $(seq 1 20); do grep -qx 'saved by the desktop' note.txt && break; sleep .1; done; cat note.txt"
            ]})
            assert saved["output"][0]["stdout"].strip() == "saved by the desktop", saved
            browser = call("shell_call", "browser", action={"commands": [
                "set -e; printf '<title>Sandbox Work Preview</title><h1>Preview</h1>' > index.html; "
                "python3 -m http.server --bind 127.0.0.1 8080 >/tmp/work-http.log 2>&1 & "
                "firefox-esr --no-remote http://127.0.0.1:8080 >/tmp/work-browser.log 2>&1 & "
                "xdotool search --sync --onlyvisible --name 'Sandbox Work Preview' getwindowname"
            ], "timeout_ms": 30000})
            assert browser["output"][0]["outcome"] == {"type": "exit", "exit_code": 0}, browser
            assert "Sandbox Work Preview" in browser["output"][0]["stdout"], browser
            session.stdin.close()
            assert session.wait(timeout=10) == 0
        except BaseException:
            session.kill()
            session.wait(timeout=5)
            diagnostics.seek(0)
            print(diagnostics.read().decode(errors="replace"), file=sys.stderr)
            raise


if __name__ == "__main__":
    check(Path(sys.argv[1]).resolve())
    print("Work acceptance passed (Shell, timeout, approval, desktop edit, screenshot and local browser)")
