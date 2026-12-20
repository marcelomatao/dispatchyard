// An agent's connection to a broker over MCP, which checks every answer
// before handing it to the agent.

import { ClientClosed, ConnectionLost, ProtocolError, RPCError, ToolError, TransportError } from "./errors.ts";
import { initialize, type Connection, type Endpoint, type Message } from "./mcp.ts";
import { Keys, type Key } from "./verify.ts";

/** An agent's session with the broker. */
export interface Session {
  sessionId: string;
  heartbeatSeconds: number; // how often to call heartbeat
  staleAt: string; // when the session is marked stale unless a heartbeat comes
}

/** The broker's decision on a manager agent's answer. */
export interface AnswerResult {
  blockerId: string;
  accepted: boolean;
}


/** How reconnecting is paced after a dropped connection: the first wait is
 * initialMs, each next one doubles, up to maxMs. */
export interface Backoff {
  initialMs: number;
  maxMs: number;
}

/** endpoint is where the broker is: stdio, socket or https. trustedKeys
 * are the broker's answer-signing keys the agent trusts, pinned in its
 * configuration: at least one, and an answer signed by any other is refused.
 * clock is the agent's clock, which answers are checked against. */
export interface ClientOptions {
  endpoint: Endpoint;
  trustedKeys: Key[];
  clock?: () => Date | bigint;
  backoff?: Partial<Backoff>;
  version?: string;
}

/** Per-call options: signal stops the call, a reconnect or a wait. */
export interface CallOptions { signal?: AbortSignal }

/** An agent's connection to a broker. Calls may run side by side. */
export class Client {
  protected readonly keys: Keys;
  protected readonly clock: () => Date | bigint;
  protected readonly backoff: Backoff;
  readonly #endpoint: Endpoint;
  readonly #version: string;
  #conn: Promise<Connection> | null = null;
  #closed = false;
  readonly #closing = new AbortController();
  /** Receives the broker's notifications; subscribe routes them. */
  protected onNotification: (m: Message) => void = () => {};

  constructor(opts: ClientOptions) {
    if (!opts.endpoint) {
      throw new TypeError("dispatchyard: no endpoint: give stdio, socket or https");
    }
    if (!opts.trustedKeys || opts.trustedKeys.length === 0) {
      throw new TypeError("dispatchyard: no broker key is trusted: give trustedKeys");
    }
    this.keys = new Keys(opts.trustedKeys);
    this.#endpoint = opts.endpoint;
    this.#version = opts.version ?? "";
    this.clock = opts.clock ?? (() => new Date());
    const initialMs = opts.backoff?.initialMs ?? 100;
    this.backoff = { initialMs, maxMs: Math.max(opts.backoff?.maxMs ?? 10_000, initialMs) };
  }

  /** A client connected to the broker, or the first connection's error. */
  static connect(opts: ClientOptions): Promise<Client> {
    return new Client(opts).connect();
  }

  /** Open the first connection, throwing its error if it fails. */
  async connect(): Promise<this> {
    this.#conn ??= this.#dial();
    try {
      await this.#conn;
    } catch (e) {
      this.#conn = null;
      throw e;
    }
    return this;
  }

  /** End the client's session with the broker. A reconnect under way stops. */
  async close(): Promise<void> {
    this.#closed = true;
    this.#closing.abort(new ClientClosed("dispatchyard: the client is closed"));
    const conn = this.#conn;
    this.#conn = null;
    await conn?.then((c) => c.close(), () => undefined);
  }

  async #dial(): Promise<Connection> {
    const conn = await this.#endpoint.open((m) => this.onNotification(m));
    try {
      await initialize(conn, this.#version);
    } catch (e) {
      await conn.close();
      throw e;
    }
    return conn;
  }

  /** The open connection, reconnecting with backoff when the last one
   * dropped. Concurrent callers share one reconnect. */
  async #session(signal?: AbortSignal): Promise<Connection> {
    let wait = this.backoff.initialMs;
    for (;;) {
      if (this.#closed) {
        throw new ClientClosed("dispatchyard: the client is closed");
      }
      const pending = (this.#conn ??= this.#dial());
      try {
        return await pending;
      } catch (e) {
        if (!(e instanceof TransportError)) {
          throw e;
        }
        if (this.#conn === pending) this.#conn = null;
        await this.sleep(wait, signal);
        wait = Math.min(2 * wait, this.backoff.maxMs);
      }
    }
  }

  /** Forget conn after it failed, so the next call reconnects. */
  #drop(conn: Connection): void {
    void this.#conn?.then((c) => c === conn && (this.#conn = null), () => undefined);
    void conn.close();
  }

  /** Wait ms, or throw once signal or the client's close stops it. Tests
   * replace it. */
  protected sleep(ms: number, signal?: AbortSignal): Promise<void> {
    const stop = signal ? AbortSignal.any([signal, this.#closing.signal]) : this.#closing.signal;
    return new Promise((resolve, reject) => {
      if (stop.aborted) {
        return reject(stop.reason);
      }
      const onAbort = () => (clearTimeout(timer), reject(stop.reason));
      const timer = setTimeout(() => (stop.removeEventListener("abort", onAbort), resolve()), ms);
      stop.addEventListener("abort", onAbort, { once: true });
    });
  }

  /** Call tool and return its structured result, or with full the whole
   * result once it is checked. When the connection drops, a call that is
   * safe to repeat is made again on a new one, after a backoff; any other
   * throws ConnectionLost. */
  protected async call(tool: string, args: Message, repeat: boolean,
    opts: CallOptions & { meta?: Message; full?: boolean } = {}): Promise<Message> {
    const params: Message = { name: tool, arguments: args };
    if (opts.meta) {
      params._meta = opts.meta;
    }
    let wait: number | null = null;
    for (;;) {
      if (wait !== null) {
        await this.sleep(wait, opts.signal);
        wait = Math.min(2 * wait, this.backoff.maxMs);
      }
      const conn = await this.#session(opts.signal);
      let res: unknown;
      try {
        res = await conn.request("tools/call", params, opts.signal);
      } catch (e) {
        if (e instanceof RPCError) {
          throw new ToolError(tool, e.reason);
        }
        if (!(e instanceof TransportError)) {
          throw e;
        }
        this.#drop(conn);
        if (this.#closed) {
          throw new ClientClosed("dispatchyard: the client is closed", { cause: e });
        }
        if (!repeat) {
          throw new ConnectionLost(`dispatchyard: ${tool}: the connection dropped before the result came; ` +
            "the broker may or may not have acted on the call", { cause: e });
        }
        wait ??= this.backoff.initialMs;
        continue;
      }
      const out = decodeResult(tool, res);
      return opts.full ? (res as Message) : out;
    }
  }

  /** Start a session. It is not made again after a dropped connection,
   * which throws ConnectionLost: calling again starts another session. */
  async register(label?: string, opts: CallOptions = {}): Promise<Session> {
    const out = await this.call("register", label ? { label } : {}, false, opts);
    const hb = out.heartbeat_seconds;
    if (typeof hb !== "number" || !Number.isInteger(hb)) {
      throw new ProtocolError("dispatchyard: register: the result has no heartbeat_seconds");
    }
    return { sessionId: str(out, "session_id"), heartbeatSeconds: hb, staleAt: str(out, "stale_at") };
  }

  /** Tell the broker the session is alive; doing says what the agent is
   * doing, in a few words. It is made again after a dropped connection. */
  async heartbeat(sessionId: string, doing?: string, opts: CallOptions = {}): Promise<{ sessionId: string; staleAt: string }> {
    const out = await this.call("heartbeat", doing ? { session_id: sessionId, doing } : { session_id: sessionId }, true, opts);
    return { sessionId: str(out, "session_id"), staleAt: str(out, "stale_at") };
  }

  /** Answer a blocker as a manager agent, within the level and scope an
   * admin delegated to it. It is not made again after a dropped connection,
   * which throws ConnectionLost. */
  async answer(input: { blockerId: string; reason: string; option?: string; text?: string },
    opts: CallOptions = {}): Promise<AnswerResult> {
    const args: Message = { blocker_id: input.blockerId, reason: input.reason };
    if (input.option) args.option = input.option;
    if (input.text) args.text = input.text;
    const out = await this.call("answer", args, false, opts);
    if (typeof out.accepted !== "boolean") {
      throw new ProtocolError("dispatchyard: answer: the result has no accepted");
    }
    return { blockerId: str(out, "blocker_id"), accepted: out.accepted };
  }

}

/** The structured result of a tools/call result, or the tool's refusal. */
function decodeResult(tool: string, res: unknown): Message {
  if (typeof res !== "object" || res === null || Array.isArray(res)) {
    throw new ProtocolError(`dispatchyard: ${tool}: the result is not an object`);
  }
  const r = res as Message;
  if (r.isError === true) {
    const content = Array.isArray(r.content) ? r.content : [];
    const msg = content.filter((c) => c?.type === "text" && typeof c.text === "string").map((c) => c.text).join(" ");
    throw new ToolError(tool, msg);
  }
  const out = r.structuredContent;
  if (typeof out !== "object" || out === null || Array.isArray(out)) {
    throw new ProtocolError(`dispatchyard: ${tool}: the result has no structured content`);
  }
  return out as Message;
}

/** A non-empty string field of a result. */
export function str(out: Message, field: string): string {
  const v = out[field];
  if (typeof v !== "string" || v === "") {
    throw new ProtocolError(`dispatchyard: the result has no ${field}`);
  }
  return v;
}
