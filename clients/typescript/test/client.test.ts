// The client's calls, and how each behaves when the connection drops.
import { test } from "node:test";
import assert from "node:assert/strict";

import { Client, ClientClosed, ConnectionLost, parseKey, ProtocolError, ToolError } from "../src/index.ts";
import { RPCError } from "../src/errors.ts";
import { FakeBroker, toolResult } from "./fakebroker.ts";
import { load } from "./fixtures.ts";

const KEY = load().keys[0];

function handler(tool: string, args: any) {
  switch (tool) {
    case "heartbeat":
      return toolResult({ session_id: args.session_id, stale_at: "2026-12-18T10:01:00Z" });
    case "refused":
      return { content: [{ type: "text", text: "no session nope" }], isError: true };
    default:
      throw new RPCError(-32602, `unknown tool ${tool}`);
  }
}

/** A client whose backoff waits are recorded, not slept. */
export async function client(broker: FakeBroker, backoff = {}): Promise<Client & { slept: number[] }> {
  const c = new Client({ endpoint: broker, trustedKeys: [parseKey(KEY.id, KEY.public_key)], backoff }) as any;
  c.slept = [];
  c.sleep = async (ms: number) => {
    c.slept.push(ms);
  };
  return c.connect();
}

const heartbeat = (c: any) => c.call("heartbeat", { session_id: "s1" }, true);

test("a call returns the structured result", async () => {
  const b = new FakeBroker(handler);
  const c = await client(b);
  assert.equal((await heartbeat(c)).session_id, "s1");
  assert.deepEqual(b.calls, [["heartbeat", { session_id: "s1" }]]);
});

test("refusals are tool errors", async () => {
  const c: any = await client(new FakeBroker(handler));
  await assert.rejects(c.call("refused", {}, true), (e: any) => e instanceof ToolError && e.reason === "no session nope");
  await assert.rejects(c.call("nosuch", {}, true), ToolError);
});

test("needs a key and an endpoint, and a version it speaks", async () => {
  assert.throws(() => new Client({ endpoint: new FakeBroker(handler), trustedKeys: [] }), TypeError);
  assert.throws(() => new Client({ endpoint: undefined as any, trustedKeys: [parseKey(KEY.id, KEY.public_key)] }), TypeError);
  const b = new FakeBroker(handler);
  b.version = "2024-11-05";
  await assert.rejects(client(b), ProtocolError);
});

test("a closed client refuses calls", async () => {
  const c: any = await client(new FakeBroker(handler));
  await c.close();
  await assert.rejects(c.call("register", {}, false), ClientClosed);
});

test("a repeatable call is asked again after a drop", async () => {
  for (const when of ["before", "after"] as const) {
    const b = new FakeBroker(handler);
    const c = await client(b);
    b.drops = [when];
    assert.equal((await heartbeat(c)).session_id, "s1");
    assert.equal(b.dials, 2, when);
  }
});

test("another call reports the lost connection, and the next reconnects", async () => {
  for (const when of ["before", "after"] as const) {
    const b = new FakeBroker((tool) => tool === "register" ? toolResult({}) : handler(tool, { session_id: "s1" }));
    const c: any = await client(b);
    b.drops = [when];
    await assert.rejects(c.call("register", {}, false), ConnectionLost);
    assert.equal((await heartbeat(c)).session_id, "s1");
    assert.equal(b.dials, 2, when);
  }
});

test("reconnects with backoff, and backs off a call that keeps failing", async () => {
  const b = new FakeBroker(handler);
  const c = await client(b, { initialMs: 100, maxMs: 300 });
  b.drops = ["before"];
  b.dialFailures = 4;
  await heartbeat(c);
  assert.deepEqual(c.slept, [100, 100, 200, 300, 300]);
  assert.equal(b.dials, 6);
  const b2 = new FakeBroker(handler);
  const c2 = await client(b2, { initialMs: 100, maxMs: 1000 });
  b2.drops = ["before", "before", "before", "before"];
  await heartbeat(c2);
  assert.deepEqual(c2.slept, [100, 200, 400, 800]);
});
