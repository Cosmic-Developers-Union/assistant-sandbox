import { spawn, type ChildProcessByStdio } from "node:child_process";
import { once } from "node:events";
import { chmod, mkdtemp, open, readFile, realpath, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type Readable, type Writable } from "node:stream";
import { MAX_FRAME, MAX_OUTPUT, MAX_RUNNING, MAX_SCRIPT, PROTOCOL_VERSION, type Options } from "./contract.ts";

export type { Mount, Options } from "./contract.ts";
export { Host, HostSandbox, type HostEvent, type HostInfo } from "./host.ts";
export interface ExecOptions {
  timeout_ms?: number;
  output_limit?: number;
}
export type Outcome =
  | { type: "exited"; code: number }
  | { type: "cancelled" | "timed_out" }
  | { type: "failed"; message: string };
export type Event =
  | { type: "output"; stream: "stdout" | "stderr"; data: Buffer }
  | { type: "finished"; outcome: Outcome; stdout_truncated: boolean; stderr_truncated: boolean; shell_closed?: boolean };

type Reply = { type: "reply"; id: number; value?: unknown; error?: string };

type WireEvent = { type: "ready"; version: number } | Reply |
  ({ id: number; type: "output"; stream: "stdout" | "stderr"; data: number[] }) |
  ({ id: number } & Extract<Event, { type: "finished" }>);

type Worker = {
  process: ChildProcessByStdio<Writable, Readable, Readable>;
  exit: Promise<number | null>;
  directory: string;
};

export class Execution {
  readonly id: number;
  #events: Event[] = [];
  #waiters: Array<(event: Event) => void> = [];
  #finished = false;

  constructor(id: number) { this.id = id; }

  next(): Promise<Event> {
    const event = this.#events.shift();
    if (event) return Promise.resolve(event);
    if (this.#finished) return Promise.reject(new Error("execution has finished"));
    return new Promise(resolve => this.#waiters.push(resolve));
  }

  /** @internal */
  push(event: Event): void {
    this.#finished = event.type === "finished";
    const waiter = this.#waiters.shift();
    if (waiter) waiter(event);
    else this.#events.push(event);
  }

  async *[Symbol.asyncIterator](): AsyncGenerator<Event> {
    while (true) {
      const event = await this.next();
      yield event;
      if (event.type === "finished") return;
    }
  }
}

export class Runtime {
  readonly bundle: string;

  constructor(bundle: string) { this.bundle = bundle; }

  open(options: Options = {}): Promise<Sandbox> {
    return this.create(options);
  }

  async create(options: Options = {}): Promise<Sandbox> {
    const session = new Sandbox(await this.#spawn({ ...options, mode: "exec" }));
    try {
      await within(session.ready, process.platform === "win32" || options.engine === "qemu" ? 60_000 : 12_000);
      return session;
    } catch (error) {
      await session.close();
      throw error;
    }
  }

  async run(script?: string, options: Options = {}, input?: Uint8Array): Promise<{ code: number; stdout: Buffer; stderr: Buffer }> {
    const worker = await this.#spawn({ ...options, mode: options.mode ?? "command", script: script ?? options.script });
    worker.process.stdin.end(input);
    try {
      const [stdout, stderr, code] = await Promise.all([
        collect(worker.process.stdout), collect(worker.process.stderr), worker.exit,
      ]);
      await checkResult(worker.directory);
      if (code === null) throw new Error("sandbox runtime was interrupted");
      return { code, stdout, stderr };
    } finally {
      await rm(worker.directory, { recursive: true, force: true });
    }
  }

  async #spawn(config: Options): Promise<Worker> {
    if (!["linux", "win32"].includes(process.platform) || process.arch !== "x64") {
      throw new Error("the current runtime requires Linux or Windows amd64");
    }
    const bundle = await realpath(this.bundle);
    const directory = await mkdtemp(join(tmpdir(), "assistant-runtime-"));
    try {
      const runner = join(directory, process.platform === "win32" ? "core.exe" : "core");
      await writeFile(runner, await readCore(bundle), { mode: 0o700, flag: "wx" });
      await chmod(runner, 0o700);
      const configuration = join(directory, "config.json");
      await writeFile(configuration, JSON.stringify(config), { mode: 0o600, flag: "wx" });
      const child = spawn(runner, [bundle, configuration, join(directory, "result")], { stdio: ["pipe", "pipe", "pipe"] });
      const exit = once(child, "close").then(([status]) => status as number | null);
      void exit.catch(() => {});
      child.stdin.on("error", () => {});
      return { process: child, exit, directory };
    } catch (error) {
      await rm(directory, { recursive: true, force: true });
      throw error;
    }
  }
}

export class Sandbox {
  #worker: Worker;
  #counter = 0;
  #jobs = new Map<number, Execution>();
  #calls = new Map<number, { resolve: (value: unknown) => void; reject: (error: Error) => void }>();
  #error?: Error;
  #closing?: Promise<void>;
  readonly ready: Promise<void>;

  /** @internal */
  constructor(worker: Worker) {
    this.#worker = worker;
    worker.process.stderr.pipe(process.stderr, { end: false });
    this.ready = new Promise((resolve, reject) => { void this.#read(resolve, reject); });
  }

  async exec(script: string, options: ExecOptions = {}): Promise<Execution> {
    return this.execute(script, options);
  }

  /** @internal */
  async execute(script: string, options: ExecOptions, session?: number): Promise<Execution> {
    const limit = options.output_limit ?? (64 << 10);
    const timeout = options.timeout_ms;
    if (Buffer.byteLength(script) > MAX_SCRIPT || !Number.isInteger(limit) || limit < 0 || limit > MAX_OUTPUT ||
        (timeout !== undefined && (!Number.isSafeInteger(timeout) || timeout <= 0))) {
      throw new RangeError("invalid script, timeout or output limit");
    }
    if (this.#error) throw this.#error;
    if (this.#jobs.size >= MAX_RUNNING) throw new Error("sandbox command concurrency limit reached");
    const job = new Execution(++this.#counter);
    this.#jobs.set(job.id, job);
    try {
      await this.#request({ type: session === undefined ? "exec" : "shell_run", id: job.id, session, script, output_limit: limit, timeout_ms: timeout ?? null });
      return job;
    } catch (error) {
      this.#jobs.delete(job.id);
      throw error;
    }
  }

  async openShell(): Promise<ShellSession> {
    const opened = await this.call<{ session: number }>("shell_open");
    return new ShellSession(this, opened.session);
  }

  async desktop(): Promise<Desktop> {
    await this.call("desktop_open");
    return new Desktop(this);
  }

  /** @internal */
  async call<T>(action: string, params: object = {}): Promise<T> {
    const id = ++this.#counter;
    const result = new Promise<unknown>((resolve, reject) => {
      this.#calls.set(id, { resolve, reject });
    });
    try {
      const [, value] = await Promise.all([this.#request({ ...params, type: action, id }), result]);
      return value as T;
    } finally {
      this.#calls.delete(id);
    }
  }

  cancel(id: number): Promise<void> { return this.#request({ type: "cancel", id }); }

  close(): Promise<void> { return this.destroy(); }

  destroy(): Promise<void> { return this.#closing ??= this.#close(); }

  async #close(): Promise<void> {
    this.#worker.process.stdin.end();
    try {
      await within(this.#worker.exit, 6000);
    } catch {
      this.#worker.process.kill("SIGKILL");
      await this.#worker.exit.catch(() => {});
    } finally {
      await rm(this.#worker.directory, { recursive: true, force: true });
    }
  }

  #request(message: object): Promise<void> {
    if (this.#closing || this.#error) return Promise.reject(new Error("sandbox session is closed"));
    const input = JSON.stringify(message) + "\n";
    return new Promise((resolve, reject) => {
      this.#worker.process.stdin.write(input, error => error ? reject(error) : resolve());
    });
  }

  async #read(onReady: () => void, onFailure: (error: Error) => void): Promise<void> {
    let started = false;
    try {
      for await (const event of frames(this.#worker.process.stdout)) {
        if (!started) {
          if (event.type !== "ready" || event.version !== PROTOCOL_VERSION) throw new Error("incompatible sandbox protocol");
          started = true;
          onReady();
          continue;
        }
        if (event.type === "ready") throw new Error("unexpected sandbox startup event");
        if (event.type === "reply") {
          const reply = this.#calls.get(event.id);
          if (event.error) reply?.reject(new Error(event.error));
          else reply?.resolve(event.value);
          continue;
        }
        const job = this.#jobs.get(event.id);
        if (!job) continue;
        if (event.type === "output") job.push({ type: "output", stream: event.stream, data: Buffer.from(event.data) });
        else {
          this.#jobs.delete(event.id);
          job.push({ type: "finished", outcome: event.outcome, stdout_truncated: event.stdout_truncated, stderr_truncated: event.stderr_truncated, shell_closed: event.shell_closed });
        }
      }
      await this.#worker.exit;
      await checkResult(this.#worker.directory);
      throw new Error("sandbox event stream closed");
    } catch (cause) {
      const error = cause instanceof Error ? cause : new Error(String(cause));
      this.#error = error;
      if (!started) onFailure(error);
      for (const job of this.#jobs.values()) {
        job.push({ type: "finished", outcome: { type: "failed", message: error.message }, stdout_truncated: false, stderr_truncated: false });
      }
      this.#jobs.clear();
      for (const reply of this.#calls.values()) reply.reject(error);
      this.#calls.clear();
    }
  }
}

export class ShellSession {
  #closed = false;
  readonly id: number;
  #sandbox: Sandbox;

  constructor(sandbox: Sandbox, id: number) {
    this.#sandbox = sandbox;
    this.id = id;
  }

  run(script: string, options: ExecOptions = {}): Promise<Execution> {
    if (this.#closed) return Promise.reject(new Error("shell session is closed"));
    return this.#sandbox.execute(script, options, this.id);
  }

  interrupt(id: number): Promise<void> { return this.#sandbox.cancel(id); }

  async close(): Promise<void> {
    if (this.#closed) return;
    await this.#sandbox.call("shell_close", { session: this.id });
    this.#closed = true;
  }
}

export interface Point { x: number; y: number; }
export interface DesktopAction {
  type: string;
  x?: number;
  y?: number;
  button?: string;
  keys?: string[];
  path?: Point[];
  text?: string;
  scroll_x?: number;
  scroll_y?: number;
}

export class Desktop {
  #closed = false;
  #sandbox: Sandbox;

  constructor(sandbox: Sandbox) { this.#sandbox = sandbox; }

  async frame(actions: DesktopAction[] = []): Promise<Buffer> {
    if (this.#closed) throw new Error("desktop is closed");
    const result = await this.#sandbox.call<{ png: string }>("desktop_frame", { actions });
    return Buffer.from(result.png, "base64");
  }

  close(): void { this.#closed = true; }
}

async function collect(stream: Readable): Promise<Buffer> {
  const chunks: Buffer[] = [];
  for await (const chunk of stream) chunks.push(chunk as Buffer);
  return Buffer.concat(chunks);
}

async function* frames(input: Readable): AsyncGenerator<WireEvent> {
  let frame: Buffer = Buffer.alloc(0);
  for await (const chunk of input) {
    let tail = chunk as Buffer;
    while (tail.length) {
      const newline = tail.indexOf(10);
      const end = newline < 0 ? tail.length : newline;
      if (frame.length + end >= MAX_FRAME) throw new Error("sandbox event is too large");
      frame = Buffer.concat([frame, tail.subarray(0, end)]);
      if (newline < 0) break;
      const event = JSON.parse(frame.toString("utf8")) as WireEvent;
      if (!["ready", "output", "finished", "reply"].includes(event.type)) throw new Error("unknown sandbox event");
      yield event;
      frame = Buffer.alloc(0);
      tail = tail.subarray(end + 1);
    }
  }
  if (frame.length) throw new Error("incomplete sandbox event");
}

async function within<T>(result: Promise<T>, timeout: number): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    return await Promise.race([result, new Promise<never>((_, reject) => {
      timer = setTimeout(() => reject(new Error("sandbox runtime deadline expired")), timeout);
    })]);
  } finally {
    clearTimeout(timer);
  }
}

async function readCore(bundle: string): Promise<Buffer> {
  const file = await open(bundle, "r");
  try {
    const size = (await file.stat()).size;
    if (size < 24) throw new Error("missing sandbox image bundle");
    const footer = (await file.read(Buffer.alloc(24), 0, 24, size - 24)).buffer;
    const start = Number(footer.readBigUInt64LE(0));
    const length = Number(footer.readBigUInt64LE(8));
    const index = size - 24 - length;
    if (footer.subarray(16).toString() !== "ASBPACK1" || length > (64 << 10) || start > index) {
      throw new Error("invalid sandbox image bundle");
    }
    const data = (await file.read(Buffer.alloc(length), 0, length, index)).buffer;
    const { offset, len } = JSON.parse(data.toString()).core;
    if (!Number.isSafeInteger(offset) || !Number.isSafeInteger(len) || offset < 0 || len <= 0 ||
        len > (32 << 20) || offset > index - start - len) {
      throw new Error("invalid sandbox runtime entry");
    }
    const image = await file.read(Buffer.alloc(len), 0, len, start + offset);
    if (image.bytesRead !== len) throw new Error("incomplete sandbox runtime entry");
    return image.buffer;
  } finally {
    await file.close();
  }
}

async function checkResult(directory: string): Promise<void> {
  const message = await readFile(join(directory, "result"), "utf8").catch(error => {
    if (error.code !== "ENOENT") throw error;
    return "";
  });
  if (message) throw new Error(message);
}

export { Sandbox as Session };
