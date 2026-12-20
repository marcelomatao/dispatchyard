// The small part of MCP the client speaks: JSON-RPC 2.0 messages, and the
// initialize handshake, of the protocol version the broker's Go SDK serves.

import { ProtocolError, RPCError } from "./errors.ts";

export const PROTOCOL_VERSION = "2025-11-25";
// Versions the client can work with if the broker answers with another.
export const SUPPORTED_VERSIONS = ["2025-11-25", "2025-06-18"];
const METHOD_NOT_FOUND = -32601;

/** A JSON-RPC 2.0 message as JSON gives it. */
export type Message = Record<string, unknown>;

/** A connection to a broker, made by an endpoint: transports implement it. */
export interface Connection {
  request(method: string, params: unknown, signal?: AbortSignal): Promise<unknown>;
  notify(method: string, params?: unknown): Promise<void>;
  close(): Promise<void>;
}

/** Where a broker is: each connection, the first and every reconnect, is
 * opened afresh from it. Messages the broker sends that are not responses
 * go to onNotification. */
export interface Endpoint {
  readonly name: string;
  open(onNotification: (m: Message) => void): Promise<Connection>;
}

/** One message as compact JSON with no line break in it: JSON.stringify
 * escapes every control character in a string. */
export function encode(m: Message): string {
  return JSON.stringify(m);
}

export function decode(data: string): Message {
  let m: unknown;
  try {
    m = JSON.parse(data);
  } catch {
    throw new ProtocolError("dispatchyard: a message that is not JSON");
  }
  if (typeof m !== "object" || m === null || Array.isArray(m) || (m as Message).jsonrpc !== "2.0") {
    throw new ProtocolError("dispatchyard: a message that is not JSON-RPC 2.0");
  }
  return m as Message;
}

/** The result of a response, or its error thrown. */
export function resultOf(m: Message): unknown {
  if ("error" in m) {
    const err = (typeof m.error === "object" && m.error !== null ? m.error : {}) as Message;
    throw new RPCError(typeof err.code === "number" ? err.code : 0, typeof err.message === "string" ? err.message : "");
  }
  if (!("result" in m)) {
    throw new ProtocolError("dispatchyard: a response with neither result nor error");
  }
  return m.result;
}

/** The client's answer to a request the broker sends it: ping is the one it
 * knows. */
export function replyTo(m: Message): Message {
  if (m.method === "ping") {
    return { jsonrpc: "2.0", id: m.id, result: {} };
  }
  return { jsonrpc: "2.0", id: m.id, error: { code: METHOD_NOT_FOUND, message: "the client serves no requests" } };
}

export function kindOf(m: Message): "response" | "request" | "notification" {
  if ("method" in m) {
    return "id" in m ? "request" : "notification";
  }
  if ("id" in m) {
    return "response";
  }
  throw new ProtocolError("dispatchyard: a message that is neither a request nor a response");
}

/** Open an MCP session on conn and return the protocol version agreed. */
export async function initialize(conn: Connection, version: string): Promise<string> {
  const res = (await conn.request("initialize", {
    protocolVersion: PROTOCOL_VERSION,
    capabilities: {},
    clientInfo: { name: "dispatchyard-client-typescript", version: version || "0" },
  })) as Message | null;
  const agreed = typeof res === "object" && res !== null ? res.protocolVersion : undefined;
  if (typeof agreed !== "string" || !SUPPORTED_VERSIONS.includes(agreed)) {
    throw new ProtocolError(`dispatchyard: the broker speaks MCP ${JSON.stringify(agreed)}, not ${PROTOCOL_VERSION}`);
  }
  await conn.notify("notifications/initialized");
  return agreed;
}
