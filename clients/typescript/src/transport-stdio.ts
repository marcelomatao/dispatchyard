// The stdio transport: the client starts the broker's command, such as
// `dispatchyard mcp --socket <path>`, and speaks MCP on its stdin and
// stdout, one JSON-RPC message a line.

import { spawn, type ChildProcess } from "node:child_process";

import { ProtocolError, TransportError } from "./errors.ts";
import { decode, encode, kindOf, replyTo, resultOf, type Connection, type Endpoint, type Message } from "./mcp.ts";

const MAX_LINE = 4 << 20; // bytes; a result is far smaller

/** A broker reached by starting command with args, such as
 * stdio("dispatchyard", ["mcp", "--socket", path]). The command is started
 * again on each reconnect. Its stderr, where its log goes, is discarded
 * unless stderr is "inherit". */
export function stdio(command: string, args: string[] = [], stderr: "ignore" | "inherit" = "ignore"): Endpoint {
  return {
    name: "the command " + command,
    async open(onNotification) {
      // The command and its arguments are the agent's own configuration.
      const proc = spawn(command, args, { stdio: ["pipe", "pipe", stderr] });
      await new Promise<void>((resolve, reject) => {
        proc.once("spawn", resolve);
        proc.once("error", (e: Error) => reject(new TransportError(`dispatchyard: start ${command}: ${e.message}`)));
      });
      return new StdioConn(proc, onNotification);
    },
  };
}

type Pending = { resolve: (m: Message | null) => void };

class StdioConn implements Connection {
  readonly #proc: ChildProcess;
  readonly #onNotification: (m: Message) => void;
  readonly #pending = new Map<number, Pending>();
  #nextId = 0;
  #closed = false;
  #buf: Uint8Array = new Uint8Array(0);

  constructor(proc: ChildProcess, onNotification: (m: Message) => void) {
    this.#proc = proc;
    this.#onNotification = onNotification;
    // The connection ends when stdout does, once every message it holds
    // has been read, or when the process or its stdin fails.
    proc.on("error", () => this.#end());
    proc.stdin.on("error", () => this.#end());
    proc.stdout.on("data", (chunk: Buffer) => this.#read(chunk));
    proc.stdout.on("end", () => this.#end());
  }

  async request(method: string, params: unknown, signal?: AbortSignal): Promise<unknown> {
    if (this.#closed) {
      throw new TransportError("dispatchyard: the broker's command has ended");
    }
    signal?.throwIfAborted();
    const id = ++this.#nextId;
    const m = await new Promise<Message | null>((resolve, reject) => {
      const onAbort = () => (this.#pending.delete(id), reject(signal!.reason));
      signal?.addEventListener("abort", onAbort, { once: true });
      this.#pending.set(id, { resolve: (m) => (signal?.removeEventListener("abort", onAbort), resolve(m)) });
      this.#send({ jsonrpc: "2.0", id, method, params });
    });
    if (m === null) {
      throw new TransportError("dispatchyard: the broker's command ended before it answered");
    }
    return resultOf(m);
  }

  async notify(method: string, params?: unknown): Promise<void> {
    if (this.#closed) {
      throw new TransportError("dispatchyard: the broker's command has ended");
    }
    this.#send(params === undefined ? { jsonrpc: "2.0", method } : { jsonrpc: "2.0", method, params });
  }

  #send(m: Message): void {
    if (!this.#proc.stdin.destroyed) {
      this.#proc.stdin.write(encode(m) + "\n", (err) => err && this.#end());
    }
  }

  #read(chunk: Buffer): void {
    // Lines are split as bytes, so a character cut between chunks is whole.
    this.#buf = Buffer.concat([this.#buf, chunk]);
    let nl: number;
    try {
      while ((nl = this.#buf.indexOf(10)) >= 0) {
        const line = Buffer.from(this.#buf.subarray(0, nl)).toString("utf8");
        this.#buf = this.#buf.subarray(nl + 1);
        this.#take(decode(line));
      }
      if (this.#buf.length > MAX_LINE) {
        throw new ProtocolError("dispatchyard: a line over the limit");
      }
    } catch {
      this.#end(); // a broker that sends what is not MCP is dropped; the client reconnects
    }
  }

  #take(m: Message): void {
    const kind = kindOf(m);
    if (kind === "response") {
      const p = typeof m.id === "number" ? this.#pending.get(m.id) : undefined;
      this.#pending.delete(m.id as number);
      p?.resolve(m);
    } else if (kind === "notification") {
      this.#onNotification(m);
    } else {
      this.#send(replyTo(m));
    }
  }

  /** Fail every call still waiting: the connection is gone. */
  #end(): void {
    this.#closed = true;
    for (const p of this.#pending.values()) {
      p.resolve(null);
    }
    this.#pending.clear();
  }

  async close(): Promise<void> {
    this.#end();
    this.#proc.stdin.end();
    if (this.#proc.exitCode === null) {
      const exited = new Promise<void>((resolve) => this.#proc.once("exit", () => resolve()));
      const timer = setTimeout(() => this.#proc.kill("SIGKILL"), 2000);
      await exited;
      clearTimeout(timer);
    }
  }
}
