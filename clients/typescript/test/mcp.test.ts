// JSON-RPC 2.0 messages and the MCP handshake.
import { test } from "node:test";
import assert from "node:assert/strict";

import { ProtocolError } from "../src/index.ts";
import { RPCError } from "../src/errors.ts";
import { decode, encode, initialize, kindOf, replyTo, resultOf, type Connection } from "../src/mcp.ts";

function conn(version: unknown, sent: unknown[][]): Connection {
  return {
    async request(method, params) {
      sent.push([method, params]);
      return { protocolVersion: version, capabilities: {} };
    },
    async notify(method, params) {
      sent.push([method, params]);
    },
    async close() {},
  };
}

test("encode has no line break", () => {
  const s = encode({ jsonrpc: "2.0", id: 1, method: "x", params: { t: "a\nb é\u2028" } });
  assert.ok(!/[\n\r]/.test(s));
  assert.equal((decode(s).params as any).t, "a\nb é\u2028");
});

test("decode refuses what is not JSON-RPC 2.0", () => {
  for (const d of ["nope", "[1]", '{"id": 1}', '{"jsonrpc": "1.0"}', "null"]) {
    assert.throws(() => decode(d), ProtocolError, d);
  }
});

test("results and errors", () => {
  assert.deepEqual(resultOf({ jsonrpc: "2.0", id: 1, result: { a: 1 } }), { a: 1 });
  assert.throws(() => resultOf({ jsonrpc: "2.0", id: 1, error: { code: -32602, message: "bad" } }),
    (e: any) => e instanceof RPCError && e.code === -32602 && e.reason === "bad");
  assert.throws(() => resultOf({ jsonrpc: "2.0", id: 1 }), ProtocolError);
});

test("kinds and replies", () => {
  assert.equal(kindOf({ id: 1, result: {} }), "response");
  assert.equal(kindOf({ id: 1, method: "ping" }), "request");
  assert.equal(kindOf({ method: "notifications/progress" }), "notification");
  assert.throws(() => kindOf({}), ProtocolError);
  assert.deepEqual(replyTo({ id: 7, method: "ping" }).result, {});
  assert.equal((replyTo({ id: 8, method: "roots/list" }).error as any).code, -32601);
});

test("the handshake, and a version it does not speak", async () => {
  const sent: unknown[][] = [];
  assert.equal(await initialize(conn("2025-11-25", sent), "1.2"), "2025-11-25");
  assert.equal(sent[0]![0], "initialize");
  assert.equal((sent[0]![1] as any).protocolVersion, "2025-11-25");
  assert.deepEqual(sent[1], ["notifications/initialized", undefined]);
  for (const v of ["2024-11-05", null, 3]) {
    await assert.rejects(initialize(conn(v, []), ""), ProtocolError);
  }
});
