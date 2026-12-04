// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

import type { Options } from "./contract.ts";
import type { DesktopAction, Outcome } from "./runtime.ts";

export interface HostInfo {
  id: string;
  created_at: string;
  shells?: number[];
}

export type HostEvent = { sequence: number } & (
  { type: "output"; stream: "stdout" | "stderr"; data: string } |
  { type: "finished"; outcome: Outcome; shell_closed?: boolean; stdout_truncated: boolean; stderr_truncated: boolean }
);

export class Host {
  readonly url: string;
  #token: string;

  constructor(url: string, token: string) {
    if (!/^http:\/\/127\.0\.0\.1:[0-9]{1,5}\/?$/.test(url) || !token) {
      throw new Error("a local sandbox Host URL and token are required");
    }
    this.url = url.replace(/\/$/, "");
    this.#token = token;
  }

  list(): Promise<HostInfo[]> {
    return this.json("GET", "/v1/sandboxes");
  }

  async create(options: Options = {}): Promise<HostSandbox> {
    const { id } = await this.json<HostInfo>("POST", "/v1/sandboxes", options);
    return new HostSandbox(this, id);
  }

  async attach(id: string): Promise<HostSandbox> {
    const sandbox = new HostSandbox(this, id);
    await sandbox.info();
    return sandbox;
  }

  /** @internal */
  async request(method: string, path: string, value?: unknown, signal?: AbortSignal): Promise<Response> {
    const response = await fetch(this.url + path, {
      method, signal, redirect: "error",
      body: value === undefined ? undefined : JSON.stringify(value),
      headers: { Authorization: `Bearer ${this.#token}`, "Content-Type": "application/json" },
    });
    if (!response.ok) throw new Error(`sandbox Host returned ${response.status}: ${await response.text()}`);
    return response;
  }

  /** @internal */
  async json<T>(method: string, path: string, value?: unknown): Promise<T> {
    const response = await this.request(method, path, value);
    return response.status === 204 ? undefined as T : await response.json() as T;
  }
}

export class HostSandbox {
  readonly id: string;
  #host: Host;
  #path: string;

  constructor(host: Host, id: string) {
    if (!/^[0-9a-f]{32}$/.test(id)) throw new Error("invalid sandbox ID");
    this.id = id;
    this.#host = host;
    this.#path = `/v1/sandboxes/${id}`;
  }

  info(): Promise<HostInfo> { return this.#host.json("GET", this.#path); }
  destroy(): Promise<void> { return this.#host.json("DELETE", this.#path); }

  async openShell(): Promise<number> {
    return (await this.#host.json<{ id: number }>("POST", this.#path + "/shells")).id;
  }

  closeShell(shell: number): Promise<void> { return this.#host.json("DELETE", this.#path + `/shells/${shell}`); }

  async run(script: string, options: { shell?: number; timeout_ms?: number; output_limit?: number } = {}): Promise<number> {
    const { shell, ...limits } = options;
    const path = shell === undefined ? this.#path : this.#path + `/shells/${shell}`;
    return (await this.#host.json<{ id: number }>("POST", path + "/runs", { script, ...limits })).id;
  }

  async *events(run: number, after = 0, signal?: AbortSignal): AsyncGenerator<HostEvent> {
    const response = await this.#host.request("GET", this.#path + `/runs/${run}/events?after=${after}`, undefined, signal);
    const reader = response.body!.pipeThrough(new TextDecoderStream()).getReader();
    let buffered = "";
    try {
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        const lines = (buffered + value).split("\n");
        buffered = lines.pop() ?? "";
        for (const line of lines) yield JSON.parse(line) as HostEvent;
      }
    } finally {
      await reader.cancel();
    }
  }

  async cancel(run: number): Promise<void> {
    await this.#host.request("POST", this.#path + `/runs/${run}/cancel`);
  }

  async desktopURL(): Promise<string> {
    return this.#host.url + (await this.#host.json<{ url: string }>("POST", this.#path + "/desktop/view")).url;
  }

  async desktopFrame(actions: DesktopAction[] = []): Promise<Buffer> {
    const response = await this.#host.request("POST", this.#path + "/desktop/frames", actions);
    return Buffer.from(await response.arrayBuffer());
  }
}
