import assert from "node:assert/strict";
import { test } from "node:test";
import { Runtime } from "assistant-sandbox";

test("Rust core streams and cancels independent commands", { timeout: 20_000 }, async () => {
  const session = await new Runtime(process.env.ASSISTANT_SANDBOX_BUNDLE!).create();
  try {
    const slow = await session.exec("printf ready; sleep 30");
    const started = await slow.next();
    assert.equal(started.type, "output");
    assert.equal(started.data.toString(), "ready");
    const fast = await session.exec("printf fast; printf '\\000\\377' >&2; exit 7");
    const output: Record<"stdout" | "stderr", Buffer[]> = { stdout: [], stderr: [] };
    for await (const event of fast) {
      if (event.type === "output") output[event.stream].push(event.data);
      else assert.deepEqual(event.outcome, { type: "exited", code: 7 });
    }
    assert.equal(Buffer.concat(output.stdout).toString(), "fast");
    assert.deepEqual(Buffer.concat(output.stderr), Buffer.from([0, 255]));
    await session.cancel(slow.id);
    const cancelled = await slow.next();
    assert.equal(cancelled.type, "finished");
    assert.deepEqual(cancelled.outcome, { type: "cancelled" });
  } finally {
    await session.destroy();
  }
});

test("a sandbox exposes a persistent shell and its own desktop", { timeout: 40_000 }, async () => {
  const sandbox = await new Runtime(process.env.ASSISTANT_SANDBOX_BUNDLE!).create();
  try {
    const shell = await sandbox.openShell();
    const setup = await shell.run("cd /tmp; export STATE=typescript");
    for await (const event of setup) {
      if (event.type === "finished") assert.deepEqual(event.outcome, { type: "exited", code: 0 });
    }
    const run = await shell.run("printf '%s %s' \"$PWD\" \"$STATE\"");
    const chunks: Buffer[] = [];
    for await (const event of run) {
      if (event.type === "output") chunks.push(event.data);
    }
    assert.equal(Buffer.concat(chunks).toString(), "/tmp typescript");
    await shell.close();
    const desktop = await sandbox.desktop();
    assert.deepEqual((await desktop.frame()).subarray(0, 8), Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]));
    desktop.close();
  } finally {
    await sandbox.destroy();
  }
});
