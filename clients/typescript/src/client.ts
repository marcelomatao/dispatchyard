// An agent's connection to a broker over MCP, which checks every answer
// before handing it to the agent.

import {
  AnswerRefused, BlockerExpired, ClientClosed, ConnectionLost, LeaseQueued, ProtocolError, RPCError, ToolError,
  TransportError,
} from "./errors.ts";
import { changeSince, head, type Change } from "./change.ts";
import { initialize, type Connection, type Endpoint, type Message } from "./mcp.ts";
import { GrantWatch } from "./grantwatch.ts";
import { eventOf, KINDS, META_AFTER, positionOf, Router, type Event, type EventKind, type Queue } from "./subscribe.ts";
import {
  checkAnswer, checkBlocker, checkRaised, Keys, type BlockerCopy, type Key, type Raised, type Verified,
} from "./verify.ts";
import { parseRfc3339 } from "./wire.ts";

/** An agent's session with the broker. */
export interface Session {
  sessionId: string;
  heartbeatSeconds: number; // how often to call heartbeat
  staleAt: string; // when the session is marked stale unless a heartbeat comes
}

/** How much of each thing a step needs or used; a field left out is not
 * known. */
export interface Amounts {
  memoryBytes?: number;
  diskBytes?: number;
  cpuMillis?: number;
  tokens?: number;
}

/** A request for room for one step: its kind (build, test, render or
 * model_call), repository and command, and, if known, what it needs. */
export interface RequestLeaseInput {
  sessionId: string;
  kind: string;
  repo: string;
  command: string;
  estimate?: Amounts;
  /** The step's working copy, which is not sent. When it is set, withLease
   * reads from git the size of the change made by the commits under the
   * lease and sends it with the release. */
  dir?: string;
  /** How many milliseconds withLease waits for a queued lease's grant,
   * which it hears through subscribe; it is not sent. Without it, a queued
   * lease is given up at once. */
  wait?: number;
}

/** A lease as the broker holds it. state is requested, queued, granted,
 * running, released or taken_back; reason is why it waits, was taken back
 * or was released. startToken is the lease's start token, which
 * request_lease gives once (empty when the broker gave none): a step on a
 * node agent's machine starts only with it, in DISPATCHYARD_START_TOKEN for
 * dispatchyard exec. Keep it secret. */
export interface Lease {
  leaseId: string;
  state: string;
  reason: string;
  startToken: string;
}

/** Where dispatchyard exec reads a lease's start token. */
export const START_TOKEN_ENV = "DISPATCHYARD_START_TOKEN";

/** The broker's decision on a manager agent's answer. */
export interface AnswerResult {
  blockerId: string;
  accepted: boolean;
}

/** One thing the agent saw that its question rests on. seenAt is a Date or
 * an RFC 3339 string, kept as given to the nanosecond. */
export interface Evidence {
  seenAt: Date | string;
  text: string;
  source?: string;
}

export interface RaiseBlockerInput {
  sessionId: string;
  question: string;
  holdsUp: string;
  level: "A" | "B" | "C" | "D";
  options?: string[];
  evidence?: Evidence[];
  deadline?: Date | string;
  /** A short name for this kind of question, in lower-case letters, digits
   * and -, the same each time it comes up. A rule answers only a blocker
   * that has both kind and repo; they need a broker with version 3 of
   * raise_blocker. */
  kind?: string;
  /** The repository the question is about, as a lease has it. */
  repo?: string;
}

/** A blocker the agent raised: its id, what it raised, and the broker's copy
 * of it, checked against what was raised. Every answer is checked against
 * that copy. It is plain data: an agent that keeps it can wait for the
 * answer again after a restart. */
export interface Blocker {
  id: string;
  raised: Raised;
  copy: BlockerCopy | null;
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
  readonly #router = new Router();
  /** Receives the broker's notifications; subscribe's router takes them. */
  protected onNotification: (m: Message) => void = (m) => this.#router.handle(m);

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

  /** Ask for a lease, with its start token: output version 3, which the
   * broker must have. It is not made again after a dropped connection,
   * which throws ConnectionLost: calling again asks for a second lease. */
  async requestLease(input: RequestLeaseInput, opts: CallOptions = {}): Promise<Lease> {
    const args: Message = {
      session_id: input.sessionId, kind: input.kind, repo: input.repo, command: input.command, output_version: "v3",
    };
    if (input.estimate) args.estimate = amounts(input.estimate);
    return leaseOf("request_lease", await this.call("request_lease", args, false, opts));
  }

  /** Hand back a lease's room, with what its step used and the size of the
   * change it made, as far as the agent knows them. It is not made again
   * after a dropped connection, which throws ConnectionLost. */
  async release(leaseId: string, used?: Amounts, opts: CallOptions & { change?: Change | null } = {}): Promise<Lease> {
    const args: Message = { lease_id: leaseId };
    if (used) args.used = amounts(used);
    const change = opts.change ? changeArgs(opts.change) : {};
    if (Object.keys(change).length > 0) args.change = change;
    return leaseOf("release", await this.call("release", args, false, opts));
  }

  /** Hold a lease for the length of step, and always release it, however
   * step ends. When the broker queues the lease, it is given up and
   * LeaseQueued is thrown without running step, unless input.wait gives it
   * time: step then runs once the lease is granted, heard through
   * subscribe. When the wait ends first, the lease is given up; when its
   * owner releases it meanwhile, nothing more is released; either way
   * LeaseQueued is thrown. Waiting needs a broker whose subscribe has the
   * lease kind (version 2), and the socket or https endpoint. A failing step's error is
   * thrown as it is, even if the release fails too; otherwise a failed
   * release is thrown. The release is sent even after opts.signal aborts.
   * With input.dir, the release carries the change made by the commits
   * under the lease, each count git could not give left out. */
  async withLease<T>(input: RequestLeaseInput, step: (lease: Lease) => T | Promise<T>,
    opts: CallOptions = {}): Promise<T> {
    const watch = input.wait !== undefined && input.wait > 0
      ? await GrantWatch.start(this, input.sessionId, input.wait, opts.signal) : null;
    let held: Lease;
    try {
      held = await this.requestLease(input, opts);
      if (watch && held.state !== "granted" && held.state !== "running") held = await watch.until(held);
    } finally {
      await watch?.stop();
    }
    if (held.state === "released") throw new LeaseQueued(held.leaseId, held.reason, { released: true });
    if (held.state !== "granted" && held.state !== "running") {
      await this.release(held.leaseId).catch(() => undefined);
      throw new LeaseQueued(held.leaseId, held.reason);
    }
    const base = input.dir ? await head(input.dir) : "";
    const changed = async () => (input.dir ? changeSince(input.dir, base) : null);
    let out: T;
    try {
      out = await step(held);
    } catch (e) {
      await changed().then((change) => this.release(held.leaseId, undefined, { change })).catch(() => undefined);
      throw e;
    }
    await this.release(held.leaseId, undefined, { change: await changed() });
    return out;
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

  /** Raise a blocker, then read the broker's copy of it and check that the
   * copy is what was raised (AnswerRefused otherwise, whose blocker still
   * holds the id). It is not made again after a dropped connection, which
   * throws ConnectionLost: calling again raises another blocker. */
  async raiseBlocker(input: RaiseBlockerInput, opts: CallOptions = {}): Promise<Blocker> {
    const raised: Raised = { question: input.question, holds_up: input.holdsUp, level: input.level };
    if (input.options?.length) raised.options = [...input.options];
    if (input.evidence?.length) {
      raised.evidence = input.evidence.map((e) => ({
        seen_at: rfc3339(e.seenAt), text: e.text, ...(e.source ? { source: e.source } : {}),
      }));
    }
    const args: Message = { ...raised, session_id: input.sessionId };
    if (input.deadline !== undefined) args.deadline = rfc3339(input.deadline);
    if (input.kind !== undefined) args.kind = input.kind;
    if (input.repo !== undefined) args.repo = input.repo;
    const b: Blocker = { id: str(await this.call("raise_blocker", args, false, opts), "blocker_id"), raised, copy: null };
    try {
      await this.#readCopy(b, opts);
    } catch (e) {
      if (e instanceof AnswerRefused) e.blocker = b;
      throw e;
    }
    return b;
  }

  /** Wait for the answer to blocker and return it once it has passed every
   * check against the blocker's copy: signed by a trusted key, for this
   * blocker and the content raised, by an answerer who may answer its
   * level, and not expired. An answer that fails a check is never returned:
   * AnswerRefused names the check. BlockerExpired means the blocker's
   * deadline passed with no answer; opts.signal bounds the wait. A dropped
   * connection is reconnected and the wait asked again: the broker sends the
   * one answer, the same each time. A Blocker with no copy has its copy read
   * and checked against what was raised first. */
  async waitForAnswer(blocker: Blocker, opts: CallOptions = {}): Promise<Verified> {
    let out: Message = blocker.copy === null ? await this.#readCopy(blocker, opts) : { state: "pending" };
    for (;;) {
      if (out.state === "answered") {
        if (typeof out.answer !== "object" || out.answer === null) {
          throw new ProtocolError(`dispatchyard: wait_for_answer ${blocker.id}: answered with no answer`);
        }
        return checkAnswer(blocker.id, blocker.copy, out.answer, this.clock(), this.keys);
      }
      if (out.state === "expired") {
        throw new BlockerExpired(`dispatchyard: blocker ${blocker.id}: its deadline passed with no answer`);
      }
      if (out.state !== "pending") {
        throw new ProtocolError(`dispatchyard: wait_for_answer ${blocker.id}: state ${JSON.stringify(out.state)}`);
      }
      const start = Date.now();
      out = await this.#wait(blocker.id, 0, opts);
      // A wait is a long poll; one that comes back pending at once is not
      // asked again at once.
      if (out.state === "pending" && Date.now() - start < 1000) {
        await this.sleep(this.backoff.initialMs, opts.signal);
      }
    }
  }

  /** Call fn with each event of kinds, in the log's order and each once,
   * until opts.signal stops it (it then throws the signal's reason), fn
   * throws (which it throws) or the client is closed. It calls subscribe
   * again as each call returns, after the position the last one read up to;
   * after a dropped connection it reconnects with backoff and resumes after
   * the last event delivered. after is the position of the last event the
   * agent handled; without it, it starts with the events that come next.
   * The broker's stdio command does not pass subscribe's progress
   * notifications on, so subscribe needs the socket or https endpoint. */
  async subscribe(kinds: EventKind[], fn: (e: Event) => void | Promise<void>,
    opts: CallOptions & { after?: number } = {}): Promise<void> {
    if (!kinds.length || kinds.some((k) => !KINDS.includes(k))) {
      throw new TypeError("dispatchyard: subscribe needs one or more of the kinds agent, blocker, answer, lease");
    }
    if (typeof fn !== "function") {
      throw new TypeError("dispatchyard: subscribe needs a function to call with the events");
    }
    const s = { after: opts.after ?? null, seen: opts.after ?? null };
    let [tok, q] = this.#router.open();
    try {
      for (;;) {
        const start = Date.now();
        let n = 0;
        try {
          n = await this.#subscribeRound(kinds, fn, s, tok, q, opts.signal);
        } catch (e) {
          if (!(e instanceof ConnectionLost)) throw e;
          this.#router.close(tok);
          [tok, q] = this.#router.open();
          s.after = s.seen;
        }
        if (n === 0 && Date.now() - start < 1000) {
          await this.sleep(this.backoff.initialMs, opts.signal);
        }
      }
    } finally {
      this.#router.close(tok);
    }
  }

  /** One subscribe call, delivering its events as they come. Return how many
   * it delivered. */
  async #subscribeRound(kinds: EventKind[], fn: (e: Event) => void | Promise<void>,
    s: { after: number | null; seen: number | null }, tok: string, q: Queue, signal?: AbortSignal): Promise<number> {
    const meta: Message = { progressToken: tok };
    if (s.after !== null) meta[META_AFTER] = s.after;
    const stop = new AbortController();
    const onAbort = () => (stop.abort(signal!.reason), q.wake());
    signal?.addEventListener("abort", onAbort, { once: true });
    let outcome: { res?: Message; error?: unknown } | null = null;
    void this.call("subscribe", { kinds }, false, { meta, full: true, signal: stop.signal }).then(
      (res) => (outcome = { res }), (error) => (outcome = { error })).finally(() => q.wake());
    let n = 0;
    try {
      for (;;) {
        while (q.items.length) {
          const e = eventOf(q.items.shift()!);
          if (s.seen !== null && e.position <= s.seen) continue;
          s.seen = e.position;
          if (kinds.includes(e.kind)) {
            n++;
            await fn(e);
          }
        }
        if (q.error) throw q.error;
        if (signal?.aborted) throw signal.reason;
        const o = outcome as { res?: Message; error?: unknown } | null;
        if (o !== null) {
          if (o.res === undefined) throw o.error;
          s.after = positionOf(o.res, s.after);
          return n;
        }
        await q.next();
      }
    } finally {
      signal?.removeEventListener("abort", onAbort);
      stop.abort(new Error("dispatchyard: the subscription stopped"));
    }
  }

  /** Read the broker's copy of b, check that it is consistent and what was
   * raised, and keep it in b. Return the call's result. */
  async #readCopy(b: Blocker, opts: CallOptions): Promise<Message> {
    if (!b.raised?.question) {
      throw new TypeError("dispatchyard: a blocker with no copy needs what was raised to check one");
    }
    const out = await this.#wait(b.id, 1, opts);
    if (typeof out.blocker !== "object" || out.blocker === null) {
      throw new ProtocolError(`dispatchyard: wait_for_answer ${b.id}: no copy of the blocker`);
    }
    checkBlocker(b.id, out.blocker);
    checkRaised(b.raised, out.blocker as BlockerCopy);
    b.copy = out.blocker as BlockerCopy;
    return out;
  }

  /** Call wait_for_answer with version 2's output. It is made again after a
   * dropped connection. */
  async #wait(id: string, timeoutSeconds: number, opts: CallOptions): Promise<Message> {
    const args: Message = { blocker_id: id, output_version: "v2" };
    if (timeoutSeconds) args.timeout_seconds = timeoutSeconds;
    const out = await this.call("wait_for_answer", args, true, opts);
    if (out.blocker_id !== id) {
      throw new ProtocolError(`dispatchyard: wait_for_answer ${id}: the result is about another blocker`);
    }
    return out;
  }
}

/** t as RFC 3339: a string is checked and kept as it is; a Date is written in
 * UTC, to the millisecond it holds. */
export function rfc3339(t: Date | string): string {
  if (typeof t === "string") {
    if (parseRfc3339(t) === null) {
      throw new TypeError(`dispatchyard: ${JSON.stringify(t)} is not an RFC 3339 time`);
    }
    return t;
  }
  if (!(t instanceof Date) || Number.isNaN(t.getTime())) {
    throw new TypeError("dispatchyard: a time must be a Date or an RFC 3339 string");
  }
  return t.toISOString().replace(/\.?0+Z$/, "Z");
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
function amounts(a: Amounts): Message {
  const out: Message = {};
  if (a.memoryBytes !== undefined) out.memory_bytes = a.memoryBytes;
  if (a.diskBytes !== undefined) out.disk_bytes = a.diskBytes;
  if (a.cpuMillis !== undefined) out.cpu_millis = a.cpuMillis;
  if (a.tokens !== undefined) out.tokens = a.tokens;
  return out;
}

function changeArgs(c: Change): Message {
  const out: Message = {};
  if (c.commits !== undefined) out.commits = c.commits;
  if (c.linesAdded !== undefined) out.lines_added = c.linesAdded;
  if (c.linesRemoved !== undefined) out.lines_removed = c.linesRemoved;
  if (c.files !== undefined) out.files = c.files;
  return out;
}

function leaseOf(tool: string, out: Message): Lease {
  const reason = out.reason ?? "";
  const startToken = out.start_token ?? "";
  if (typeof reason !== "string" || typeof out.lease_id !== "string" || !out.lease_id ||
    typeof out.state !== "string" || !out.state || typeof startToken !== "string") {
    throw new ProtocolError(`dispatchyard: ${tool}: the result is not a lease`);
  }
  return { leaseId: out.lease_id, state: out.state, reason, startToken };
}

export function str(out: Message, field: string): string {
  const v = out[field];
  if (typeof v !== "string" || v === "") {
    throw new ProtocolError(`dispatchyard: the result has no ${field}`);
  }
  return v;
}
