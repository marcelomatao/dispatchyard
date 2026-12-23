// The subscribe tool: events arrive as progress notifications on the
// call's own token, each with its position in the log; the result's _meta
// says where the call read up to, and the next call resumes there (see the
// broker's internal/transport/mcp/subscribe.go).

import { ProtocolError } from "./errors.ts";
import type { Message } from "./mcp.ts";

export const KINDS = ["agent", "blocker", "answer", "lease"] as const;
export type EventKind = (typeof KINDS)[number];
export const META_AFTER = "dev.dispatchyard/after";
export const META_POSITION = "dev.dispatchyard/position";
const MAX_POSITION = 2 ** 53;
const MAX_QUEUED = 10000; // a broker sends at most 100 a call

/** One event of the broker's log, as subscribe delivers it. Nothing in it
 * is signed: it is the broker's word, so act on an answer only through
 * waitForAnswer, which checks it. position is the event's place in the log:
 * pass the last one handled as after to resume after it. */
export interface Event {
  subscription_id: string;
  position: number;
  kind: EventKind;
  type: string;
  id: string;
  subject?: string;
  time: string;
  actor: string;
  data?: unknown;
}

/** The notifications of one token, until a subscription takes them. */
export class Queue {
  items: Message[] = [];
  error: Error | null = null;
  #wake: (() => void) | null = null;

  push(params: Message): void {
    if (this.items.length >= MAX_QUEUED) {
      this.error ??= new ProtocolError(`dispatchyard: subscribe: more than ${MAX_QUEUED} events at once`);
    } else {
      this.items.push(params);
    }
    this.wake();
  }

  wake(): void {
    this.#wake?.();
    this.#wake = null;
  }

  /** Resolve at the next push or wake. */
  next(): Promise<void> {
    return new Promise((resolve) => (this.#wake = resolve));
  }
}

/** Hands the progress notifications of the client's connections to the
 * subscription whose token they carry. */
export class Router {
  #next = 0;
  readonly #queues = new Map<string, Queue>();

  open(): [string, Queue] {
    const tok = `dispatchyard-subscribe-${++this.#next}`;
    const q = new Queue();
    this.#queues.set(tok, q);
    return [tok, q];
  }

  close(tok: string): void {
    this.#queues.delete(tok);
  }

  handle(m: Message): void {
    const params = m.params as Message | undefined;
    if (m.method !== "notifications/progress" || typeof params !== "object" || params === null) {
      return;
    }
    this.#queues.get(params.progressToken as string)?.push(params);
  }
}

function isPosition(v: unknown): v is number {
  return typeof v === "number" && Number.isInteger(v) && v >= 0 && v <= MAX_POSITION;
}

/** The event a progress notification carries. */
export function eventOf(params: Message): Event {
  let e: any;
  try {
    e = JSON.parse(params.message as string);
  } catch {
    e = null;
  }
  if (typeof e !== "object" || e === null || !isPosition(e.position) || params.progress !== e.position ||
      typeof e.kind !== "string") {
    throw new ProtocolError("dispatchyard: subscribe: an event that does not decode, or whose position is not its progress");
  }
  return e as Event;
}

/** The position a subscribe result read up to, never before after. */
export function positionOf(res: Message, after: number | null): number {
  const meta = res._meta as Message | undefined;
  const pos = typeof meta === "object" && meta !== null ? meta[META_POSITION] : undefined;
  if (!isPosition(pos) || (after !== null && pos < after)) {
    throw new ProtocolError("dispatchyard: subscribe: the position read up to is missing or before the last");
  }
  return pos;
}
