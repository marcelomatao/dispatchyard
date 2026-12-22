// MCP's streamable HTTP transport: each message is POSTed to the broker's
// MCP endpoint, which answers with JSON or with an event stream that carries
// the call's notifications and then its response. https reaches a cluster's
// broker with a bearer token; socket reaches a local broker's MCP socket.

import * as http from "node:http";
import * as https_ from "node:https";

import { ProtocolError, TransportError } from "./errors.ts";
import { decode, encode, kindOf, replyTo, resultOf, type Connection, type Endpoint, type Message } from "./mcp.ts";

const MAX_BODY = 4 << 20; // bytes; a result is far smaller
const RETRY_STATUS = [502, 503, 504]; // a broker restarting or a proxy in between

type Send = (opts: NodeRequestOptions, cb: (res: NodeIncomingMessage) => void) => NodeClientRequest;
type Token = () => string | Promise<string>;

/** A broker in cluster mode at its MCP resource URL, such as
 * https://broker.example.com/mcp. token is called before each request and
 * gives the bearer token to send, an OAuth 2.1 access token issued for that
 * resource, which the agent's own code gets and refreshes. Only https URLs
 * are allowed, so a token is never sent in clear. ca may trust a private
 * CA, in PEM. */
export function https(url: string, token: Token, opts: { ca?: string } = {}): Endpoint {
  let u: URL;
  try {
    u = new URL(url);
  } catch {
    throw new TypeError("dispatchyard: the broker's URL must be https://host/path");
  }
  if (u.protocol !== "https:" || !u.hostname || u.username || u.password) {
    throw new TypeError("dispatchyard: the broker's URL must be https://host/path");
  }
  if (typeof token !== "function") {
    throw new TypeError("dispatchyard: https needs a function that gives the bearer token");
  }
  const send: Send = (o, cb) => https_.request(url, opts.ca ? { ...o, ca: opts.ca } : o, cb);
  return endpoint(url, send, token);
}

/** A local broker reached on its MCP socket at path, as given to
 * `dispatchyard server --mcp-socket`. The broker serves only processes of
 * its own user there, so no token is sent. */
export function socket(path: string): Endpoint {
  const send: Send = (o, cb) => http.request({ ...o, socketPath: path, path: "/mcp",
    headers: { ...o.headers, Host: "localhost" } }, cb);
  return endpoint("the socket " + path, send, null);
}

function endpoint(name: string, send: Send, token: Token | null): Endpoint {
  return { name, open: async (onNotification) => new HTTPConn(name, send, token, onNotification) };
}

/** One MCP session over streamable HTTP; each POST is its own request. */
class HTTPConn implements Connection {
  #nextId = 0;
  #session: string | null = null;
  #version: string | null = null;

  readonly name: string;
  readonly send: Send;
  readonly token: Token | null;
  readonly onNotification: (m: Message) => void;

  constructor(name: string, send: Send, token: Token | null, onNotification: (m: Message) => void) {
    [this.name, this.send, this.token, this.onNotification] = [name, send, token, onNotification];
  }

  async request(method: string, params: unknown, signal?: AbortSignal): Promise<unknown> {
    const id = ++this.#nextId;
    const res = resultOf((await this.#post({ jsonrpc: "2.0", id, method, params }, id, signal))!);
    if (method === "initialize") this.#version = String((res as Message).protocolVersion);
    return res;
  }

  async notify(method: string, params?: unknown): Promise<void> {
    await this.#post(params === undefined ? { jsonrpc: "2.0", method } : { jsonrpc: "2.0", method, params }, null);
  }

  async close(): Promise<void> {
    if (this.#session === null) return;
    try { // ending the session is a courtesy; it times out on the broker too
      const headers = await this.#headers();
      await new Promise<void>((resolve) => {
        const req = this.send({ method: "DELETE", headers, timeout: 2000 }, (res) => (res.resume(), resolve()));
        req.on("error", () => resolve());
        req.on("timeout", () => (req.destroy(), resolve()));
        req.end();
      });
    } catch {
      // a token function that fails here changes nothing
    }
    this.#session = null;
  }

  async #headers(): Promise<Record<string, string>> {
    const h: Record<string, string> = { Accept: "application/json, text/event-stream" };
    if (this.#session) h["Mcp-Session-Id"] = this.#session;
    if (this.#version) h["MCP-Protocol-Version"] = this.#version;
    if (this.token) {
      const tok = await this.token();
      if (typeof tok !== "string" || tok === "" || /[\r\n]/.test(tok)) throw new TypeError("dispatchyard: no usable bearer token");
      h.Authorization = "Bearer " + tok;
    }
    return h;
  }

  /** POST m and resolve with the response with id, handing on what comes
   * before it; null for a notification. */
  async #post(m: Message, id: number | null, signal?: AbortSignal): Promise<Message | null> {
    const body = encode(m);
    const headers = { ...(await this.#headers()), "Content-Type": "application/json",
      "Content-Length": Buffer.byteLength(body, "utf8") };
    return new Promise((resolve, reject) => {
      let done = false;
      const finish = (err: unknown, v: Message | null = null) => {
        if (done) return;
        done = true;
        signal?.removeEventListener("abort", onAbort);
        req.destroy();
        err ? reject(err) : resolve(v);
      };
      const onAbort = () => finish(signal!.reason);
      const req = this.send({ method: "POST", headers }, (res) => {
        try {
          this.#response(res, id, finish);
        } catch (e) {
          finish(e);
        }
      });
      req.on("error", (e: Error) => finish(new TransportError(`dispatchyard: ${this.name}: ${e.message}`)));
      signal?.aborted ? onAbort() : signal?.addEventListener("abort", onAbort, { once: true });
      req.end(body);
    });
  }

  #response(res: NodeIncomingMessage, id: number | null, finish: (err: unknown, v?: Message | null) => void): void {
    const status = res.statusCode ?? 0;
    // A session the broker no longer knows, or a broker restarting, is a
    // dropped connection; any other status is not.
    if ((status === 404 && this.#session) || RETRY_STATUS.includes(status)) {
      throw new TransportError(`dispatchyard: the broker answered HTTP ${status}`);
    }
    if (status !== 200 && status !== 202) throw new ProtocolError(`dispatchyard: the broker answered HTTP ${status}`);
    const sid = res.headers["mcp-session-id"];
    if (this.#session === null && typeof sid === "string" && sid) this.#session = sid;
    if (id === null) {
      res.resume();
      return finish(null, null);
    }
    const ctype = String(res.headers["content-type"] ?? "").split(";")[0]!.trim().toLowerCase();
    if (ctype !== "application/json" && ctype !== "text/event-stream") {
      throw new ProtocolError(`dispatchyard: the broker answered with ${ctype || "no content type"}`);
    }
    let buf: Uint8Array = new Uint8Array(0);
    const take = (data: Uint8Array) => {
      const got = this.#take(decode(Buffer.from(data).toString("utf8")), id);
      if (got) finish(null, got);
    };
    res.on("data", (chunk: Buffer) => {
      try {
        buf = Buffer.concat([buf, chunk]);
        if (buf.length > MAX_BODY) throw new ProtocolError("dispatchyard: a response over the limit");
        if (ctype === "text/event-stream") buf = events(buf, take);
      } catch (e) {
        finish(e);
      }
    });
    res.on("end", () => {
      try {
        if (ctype === "application/json") take(buf);
      } catch (e) {
        finish(e);
      }
      finish(new TransportError("dispatchyard: the broker's stream ended before the response"));
    });
    res.on("error", (e: Error) => finish(new TransportError(`dispatchyard: ${this.name}: ${e.message}`)));
  }

  #take(m: Message, id: number): Message | null {
    const kind = kindOf(m);
    if (kind === "response") return m.id === id ? m : null;
    if (kind === "notification") this.onNotification(m);
    else void this.#post(replyTo(m), null).catch(() => undefined);
    return null;
  }
}

/** Hand take each whole event's data in buf, an event stream; return the rest. */
function events(buf: Uint8Array, take: (data: Uint8Array) => void): Uint8Array {
  const text = Buffer.from(buf).toString("latin1"); // bytes as they are; the data is decoded as UTF-8 later
  let start = 0;
  for (let end = text.search(/\r?\n\r?\n/); end >= 0; end = text.slice(start).search(/\r?\n\r?\n/)) {
    const block = text.slice(start, start + end);
    start += end + (text.slice(start + end).match(/^\r?\n\r?\n/)![0].length);
    const data = block.split(/\r?\n/).filter((l) => l.startsWith("data:"))
      .map((l) => l.slice(l.startsWith("data: ") ? 6 : 5));
    if (data.length) take(Buffer.from(data.join("\n"), "latin1"));
  }
  return buf.subarray(start);
}
