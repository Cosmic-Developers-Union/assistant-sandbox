// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

import { createRequire } from "node:module";
import { resolve } from "node:path";
import { MAX_OUTPUT, type Options } from "./contract.ts";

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

interface NativeExecution {
  readonly id: number;
  next(): Promise<
    | { kind: "output"; stream: "stdout" | "stderr"; data: Buffer }
    | { kind: "finished"; outcome: { kind: Outcome["type"]; code?: number; message?: string }; stdoutTruncated: boolean; stderrTruncated: boolean; shellClosed: boolean }
  >;
}

interface NativeShell {
  readonly id: number;
  run(script: string, timeout: number | undefined, limit: number): Promise<NativeExecution>;
  interrupt(id: number): Promise<void>;
  close(): Promise<void>;
}

interface NativeDesktop {
  frame(actions: string): Promise<Buffer>;
  openVnc(): Promise<Vnc>;
  close(): void;
}

interface NativeSandbox {
  exec(script: string, timeout: number | undefined, limit: number): Promise<NativeExecution>;
  cancel(id: number): Promise<void>;
  openShell(): Promise<NativeShell>;
  desktop(): Promise<NativeDesktop>;
  destroy(): Promise<void>;
}

interface NativeBinding {
  create(bundle: string, options: string): Promise<NativeSandbox>;
  run(bundle: string, options: string, input: Buffer): Promise<Completed>;
}

export interface Completed {
  code: number;
  stdout: Buffer;
  stderr: Buffer;
}

export interface Vnc {
  read(timeoutMs?: number): Promise<Buffer>;
  write(data: Buffer): Promise<void>;
  close(): Promise<void>;
}

const require = createRequire(import.meta.url);
let binding: NativeBinding | undefined;

function native(): NativeBinding {
  const target = `${process.platform}-${process.arch}`;
  if (target !== "linux-x64" && target !== "win32-x64") {
    throw new Error(`The Assistant Sandbox native runtime is unavailable on ${target}`);
  }
  return binding ??= require(`./native/${target}.node`) as NativeBinding;
}

function execOptions(options: ExecOptions): [number | undefined, number] {
  const timeout = options.timeout_ms;
  const limit = options.output_limit ?? (64 << 10);
  if (!Number.isInteger(limit) || limit < 0 || limit > MAX_OUTPUT ||
      (timeout !== undefined && (!Number.isInteger(timeout) || timeout <= 0 || timeout > 0xffffffff))) {
    throw new RangeError("invalid timeout or output limit");
  }
  return [timeout, limit];
}

export class Execution {
  #handle: NativeExecution;

  /** @internal */
  constructor(handle: NativeExecution) { this.#handle = handle; }

  get id(): number { return this.#handle.id; }

  async next(): Promise<Event> {
    const event = await this.#handle.next();
    if (event.kind === "output") {
      return { type: "output", stream: event.stream, data: event.data };
    }
    const { kind, code, message } = event.outcome;
    let outcome: Outcome;
    if (kind === "exited") outcome = { type: kind, code: code! };
    else if (kind === "failed") outcome = { type: kind, message: message! };
    else outcome = { type: kind };
    return {
      type: "finished", outcome, stdout_truncated: event.stdoutTruncated,
      stderr_truncated: event.stderrTruncated, shell_closed: event.shellClosed,
    };
  }

  async *[Symbol.asyncIterator](): AsyncGenerator<Event> {
    for (;;) {
      const event = await this.next();
      yield event;
      if (event.type === "finished") return;
    }
  }
}

export class Runtime {
  readonly bundle: string;

  constructor(bundle: string) { this.bundle = resolve(bundle); }

  open(options: Options = {}): Promise<Sandbox> { return this.create(options); }

  async create(options: Options = {}): Promise<Sandbox> {
    return new Sandbox(await native().create(this.bundle, JSON.stringify(options)));
  }

  async run(script?: string, options: Options = {}, input?: Uint8Array): Promise<Completed> {
    const config = { ...options, mode: options.mode ?? "command", script: script ?? options.script };
    return native().run(this.bundle, JSON.stringify(config), Buffer.from(input ?? []));
  }
}

export class Sandbox {
  #handle: NativeSandbox;

  /** @internal */
  constructor(handle: NativeSandbox) { this.#handle = handle; }

  async exec(script: string, options: ExecOptions = {}): Promise<Execution> {
    return new Execution(await this.#handle.exec(script, ...execOptions(options)));
  }

  async openShell(): Promise<ShellSession> {
    return new ShellSession(await this.#handle.openShell());
  }

  async desktop(): Promise<Desktop> {
    return new Desktop(await this.#handle.desktop());
  }

  cancel(id: number): Promise<void> { return this.#handle.cancel(id); }

  destroy(): Promise<void> { return this.#handle.destroy(); }

  close(): Promise<void> { return this.destroy(); }
}

export class ShellSession {
  #handle: NativeShell;

  /** @internal */
  constructor(handle: NativeShell) { this.#handle = handle; }

  get id(): number { return this.#handle.id; }

  async run(script: string, options: ExecOptions = {}): Promise<Execution> {
    return new Execution(await this.#handle.run(script, ...execOptions(options)));
  }

  interrupt(id: number): Promise<void> { return this.#handle.interrupt(id); }

  close(): Promise<void> { return this.#handle.close(); }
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
  #handle: NativeDesktop;

  /** @internal */
  constructor(handle: NativeDesktop) { this.#handle = handle; }

  frame(actions: DesktopAction[] = []): Promise<Buffer> {
    return this.#handle.frame(JSON.stringify(actions));
  }

  openVnc(): Promise<Vnc> { return this.#handle.openVnc(); }

  close(): void { this.#handle.close(); }
}
