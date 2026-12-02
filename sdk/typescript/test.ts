import assert from "node:assert/strict";
import { test } from "node:test";
import { Runtime } from "./src/index.ts";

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
