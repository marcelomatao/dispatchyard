// An in-memory broker for the client's unit tests: an Endpoint whose
// connections let a test drop a call before or after the broker acts on it.
import { RPCError, TransportError } from "../src/errors.ts";
import type { Connection, Endpoint, Message } from "../src/mcp.ts";

export type Handler = (tool: string, args: any, meta: any, notify: (m: Message) => void) => Promise<any> | any;

export function toolResult(structured: unknown): Message {
  return { content: [], structuredContent: structured };
}

export class FakeBroker implements Endpoint {
  readonly name = "the fake broker";
  /** Each entry is used by the next call: "before" never reaches the
   * broker, "after" is acted on and its result lost. */
  drops: ("before" | "after")[] = [];
  dialFailures = 0;
  dials = 0;
  calls: [string, any][] = [];
  version: unknown = "2025-11-25";
  handler: Handler;

  constructor(handler: Handler) {
    this.handler = handler;
  }

  async open(onNotification: (m: Message) => void): Promise<Connection> {
    this.dials++;
    if (this.dialFailures > 0) {
      this.dialFailures--;
      throw new TransportError("no broker yet");
    }
    let closed = false;
    let initialized = false;
    return {
      request: async (method: string, params: any) => {
        if (closed) {
          throw new TransportError("closed");
        }
        if (method === "initialize") {
          return { protocolVersion: this.version, capabilities: { tools: {} } };
        }
        if (method !== "tools/call" || !initialized) {
          throw new RPCError(-32601, "not served");
        }
        const drop = this.drops.shift();
        if (drop === "before") {
          throw new TransportError("dropped");
        }
        this.calls.push([params.name, params.arguments]);
        const res = await this.handler(params.name, params.arguments, params._meta ?? {}, onNotification);
        if (drop === "after") {
          throw new TransportError("dropped");
        }
        return res;
      },
      notify: async (method: string) => {
        initialized ||= method === "notifications/initialized";
      },
      close: async () => {
        closed = true;
      },
    };
  }
}
