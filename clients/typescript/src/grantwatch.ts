// A lease helper's wait for a queued lease's grant, heard through
// subscribe's lease kind (see the shared fixtures' wait_cases, described in
// testdata/clients/README.md).

import type { Event, EventKind } from "./subscribe.ts";

const LEASE_GRANTED = "dev.dispatchyard.lease.granted";
const LEASE_RELEASED = "dev.dispatchyard.lease.released";
/** Milliseconds between heartbeats until the subscription delivers an event. */
const MARK_EVERY_MS = 500;

/** The calls a watch makes: the client's own. */
export interface Watched {
  subscribe(kinds: EventKind[], fn: (e: Event) => void, opts: { signal: AbortSignal }): Promise<void>;
  heartbeat(sessionId: string, doing?: string, opts?: { signal?: AbortSignal }): Promise<unknown>;
}

interface LeaseState { leaseId: string; state: string; reason: string }

/** Subscribes to agent and lease events for up to waitMs, before the lease
 * is asked for, so that its grant cannot come before the subscription
 * starts. To know that it has started, it sends heartbeats for the
 * session, each of which the broker records as an event, until the
 * subscription delivers its first event: every event after that one, the
 * lease's included, reaches it. If none comes in the wait, or a heartbeat
 * fails, the watch stops, and a queued lease is given up at once, as with
 * no wait. */
export class GrantWatch {
  readonly #stop = new AbortController();
  readonly #signal: AbortSignal;
  readonly #events: Event[] = [];
  #ended = false;
  #wake: (() => void) | null = null;
  #done: Promise<void> = Promise.resolve();

  private constructor(waitMs: number, signal?: AbortSignal) {
    const ends = [this.#stop.signal, AbortSignal.timeout(waitMs)];
    this.#signal = AbortSignal.any(signal ? [...ends, signal] : ends);
  }

  static async start(c: Watched, sessionId: string, waitMs: number, signal?: AbortSignal): Promise<GrantWatch> {
    const w = new GrantWatch(waitMs, signal);
    w.#done = c.subscribe(["agent", "lease"], (e) => {
      w.#events.push(e);
      w.#poke();
    }, { signal: w.#signal }).catch(() => undefined).finally(() => {
      w.#ended = true;
      w.#poke();
    });
    while (w.#events.length === 0 && !w.#ended) {
      try {
        await c.heartbeat(sessionId, undefined, { signal: w.#signal });
      } catch {
        break;
      }
      await w.#next(MARK_EVERY_MS);
    }
    if (w.#events.length === 0) await w.stop();
    return w;
  }

  #poke(): void {
    const wake = this.#wake;
    this.#wake = null;
    wake?.();
  }

  /** Wait for an event or the watch's end, at most ms when it is given. */
  #next(ms?: number): Promise<void> {
    return new Promise((resolve) => {
      const timer = ms === undefined ? undefined : setTimeout(() => this.#poke(), ms);
      this.#wake = () => (clearTimeout(timer), resolve());
    });
  }

  /** held, as it is once an event says it was granted or released;
   * unchanged when the watch ends first. */
  async until<L extends LeaseState>(held: L): Promise<L> {
    for (let seen = 0; ; ) {
      for (const e of this.#events.slice(seen)) {
        if (e.kind !== "lease" || e.subject !== held.leaseId) continue;
        if (e.type === LEASE_GRANTED) return { ...held, state: "granted", reason: "" };
        if (e.type === LEASE_RELEASED) {
          const reason = (e.data as { reason?: unknown } | undefined)?.reason;
          return { ...held, state: "released", reason: typeof reason === "string" ? reason : "" };
        }
      }
      seen = this.#events.length;
      if (this.#ended) return held;
      await this.#next();
    }
  }

  /** End the subscription and wait for it. It may be called again. */
  async stop(): Promise<void> {
    this.#stop.abort(new Error("dispatchyard: the lease's wait ended"));
    await this.#done;
  }
}
