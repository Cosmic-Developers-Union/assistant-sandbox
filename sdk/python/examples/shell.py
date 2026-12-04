# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

import sys

from assistant_sandbox import Runtime

if len(sys.argv) != 2:
    raise SystemExit("usage: shell.py BUNDLE")

with Runtime(sys.argv[1]).create() as sandbox, sandbox.open_shell() as shell:
    for script in ("cd /tmp; greeting=hello", r'''printf '%s from %s\n' "$greeting" "$PWD"'''):
        for event in shell.run(script):
            if event.type == "output":
                stream = sys.stderr if event.stream == "stderr" else sys.stdout
                stream.buffer.write(event.data)
            elif event.outcome is None or event.outcome.type != "exited" or event.outcome.code != 0:
                raise RuntimeError(f"script failed: {event.outcome}")
