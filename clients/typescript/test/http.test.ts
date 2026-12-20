// The streamable HTTP transport: over a Unix socket, and over TLS with a
// bearer token.
import { test } from "node:test";
import assert from "node:assert/strict";
import * as childProcess from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { Client, ConnectionLost, https, parseKey, socket } from "../src/index.ts";
import { serveSocket, serveTLS } from "./httpserver.ts";
import { load } from "./fixtures.ts";

const KEY = load().keys[0];
const keys = () => [parseKey(KEY.id, KEY.public_key)];

async function onSocket(t: any): Promise<[any, any]> {
  const dir = mkdtempSync(join(tmpdir(), "dy-http-"));
  const [srv, st] = await serveSocket(join(dir, "mcp.sock"));
  const c: any = new Client({ endpoint: socket(join(dir, "mcp.sock")), trustedKeys: keys() });
  c.sleep = async () => {};
  t.after(async () => {
    await c.close();
    await new Promise((r) => srv.close(r));
    rmSync(dir, { recursive: true, force: true });
  });
  await c.connect();
  return [c, st];
}

test("a session with its headers, over the socket", async (t: any) => {
  const [c, st] = await onSocket(t);
  assert.equal((await c.heartbeat("s1", "ü")).sessionId, "s1");
  const [method, headers] = st.requests.at(-1);
  assert.equal(method, "tools/call");
  assert.equal(headers["mcp-session-id"], "sess-1");
  assert.equal(headers["mcp-protocol-version"], "2025-11-25");
  assert.equal(headers.host, "localhost");
  assert.match(headers.accept, /text\/event-stream/);
  assert.equal(headers.authorization, undefined);
  assert.deepEqual(st.requests.slice(0, 2).map((r: any) => r[0]), ["initialize", "notifications/initialized"]);
});

test("JSON responses, notifications and pings", async (t: any) => {
  const [c, st] = await onSocket(t);
  const seen: any[] = [];
  c.onNotification = (m: any) => seen.push(m);
  assert.equal((await c.call("json", {}, true)).session_id, "s1");
  await c.call("progress", {}, true);
  await c.call("ping_first", {}, true);
  assert.equal(seen[0].params.progressToken, "t1");
  for (let i = 0; i < 50 && !st.requests.some((r: any) => r[2].id === "srv-1"); i++) await new Promise<void>((r) => setTimeout(() => r(), 10));
  assert.deepEqual(st.requests.filter((r: any) => r[2].id === "srv-1").map((r: any) => r[2]), [{ jsonrpc: "2.0", id: "srv-1", result: {} }]);
});

test("a stream that ends early, or a 503, is a lost connection", async (t: any) => {
  const [c] = await onSocket(t);
  await assert.rejects(c.call("drop", {}, false), ConnectionLost);
  await assert.rejects(c.call("unavailable", {}, false), ConnectionLost);
});

test("a forgotten session is opened again, and close ends it", async (t: any) => {
  const [c, st] = await onSocket(t);
  await c.call("forget", {}, true);
  assert.equal((await c.heartbeat("s1")).sessionId, "s1");
  assert.equal(st.requests.at(-1)[1]["mcp-session-id"], "sess-2");
  await c.close();
  assert.equal(st.sessions.size, 0);
});

function selfSigned(dir: string): [string, string] {
  (childProcess as any).execFileSync("openssl", ["req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256", "-nodes",
    "-days", "1", "-subj", "/CN=localhost", "-addext", "subjectAltName=IP:127.0.0.1",
    "-keyout", join(dir, "k"), "-out", join(dir, "c")], { stdio: "ignore" });
  return [readFileSync(join(dir, "k"), "utf8"), readFileSync(join(dir, "c"), "utf8")];
}

test("over TLS, a fresh bearer token on each request; only https", async (t: any) => {
  const dir = mkdtempSync(join(tmpdir(), "dy-tls-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const [key, cert] = selfSigned(dir);
  const [srv, st, port] = await serveTLS(key, cert);
  t.after(() => new Promise((r) => srv.close(r)));
  const url = `https://127.0.0.1:${port}/mcp`;
  let n = 0;
  const c = await Client.connect({ endpoint: https(url, () => `token-${n++}`, { ca: cert }), trustedKeys: keys() });
  assert.equal((await c.heartbeat("s1")).sessionId, "s1");
  await c.close();
  assert.deepEqual(st.requests.map((r: any) => r[1].authorization), ["Bearer token-0", "Bearer token-1", "Bearer token-2"]);

  await assert.rejects(Client.connect({ endpoint: https(url, () => "t"), trustedKeys: keys() }), /self.signed|certificate/i);
  for (const bad of ["http://127.0.0.1/mcp", "https://u:p@host/mcp", "ftp://host", "nope"]) {
    assert.throws(() => https(bad, () => "t"), TypeError, bad);
  }
  assert.throws(() => https(url, "a token" as any), TypeError);
  await assert.rejects(Client.connect({ endpoint: https(url, () => "bad\r\nX-Injected: 1", { ca: cert }), trustedKeys: keys() }), TypeError);
});
