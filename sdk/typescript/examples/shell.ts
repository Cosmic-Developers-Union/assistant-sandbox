// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

import { Runtime } from "assistant-sandbox";

const bundle = process.argv[2];
if (!bundle) throw new Error("usage: shell.ts BUNDLE");

const sandbox = await new Runtime(bundle).create();
try {
  const shell = await sandbox.openShell();
  for (const script of ["cd /tmp; greeting=hello", String.raw`printf '%s from %s\n' "$greeting" "$PWD"`]) {
    for await (const event of await shell.run(script)) {
      if (event.type === "output") {
        (event.stream === "stderr" ? process.stderr : process.stdout).write(event.data);
      } else if (event.outcome.type !== "exited" || event.outcome.code !== 0) {
        throw new Error(`script failed: ${JSON.stringify(event.outcome)}`);
      }
    }
  }
} finally {
  await sandbox.destroy();
}
