// register, heartbeat and answer, and what each does when the connection
// drops.
import { test } from "node:test";
import assert from "node:assert/strict";

import { ConnectionLost, ProtocolError } from "../src/index.ts";
import { client } from "./client.test.ts";
import { FakeBroker, toolResult } from "./fakebroker.ts";

function handler(tool: string, args: any) {
  switch (tool) {
    case "register":
      return toolResult({ session_id: "s1", heartbeat_seconds: 30, stale_at: "2026-12-18T10:00:30Z" });
    case "heartbeat":
      return toolResult({ session_id: args.session_id, stale_at: "2026-12-18T10:01:00Z" });
    case "answer":
      return toolResult({ blocker_id: args.blocker_id, accepted: true });
  }
  return toolResult({});
}

test("register, heartbeat and answer", async () => {
  const b = new FakeBroker(handler);
  const c = await client(b);
  assert.deepEqual(await c.register("deploy bot"), { sessionId: "s1", heartbeatSeconds: 30, staleAt: "2026-12-18T10:00:30Z" });
  assert.equal((await c.heartbeat("s1", "testing")).staleAt, "2026-12-18T10:01:00Z");
  assert.deepEqual(await c.answer({ blockerId: "blk_1", reason: "the tests pass", option: "yes" }),
    { blockerId: "blk_1", accepted: true });
  assert.deepEqual(b.calls, [["register", { label: "deploy bot" }], ["heartbeat", { session_id: "s1", doing: "testing" }],
    ["answer", { blocker_id: "blk_1", reason: "the tests pass", option: "yes" }]]);
});

test("heartbeat is asked again; register and answer report the lost connection", async () => {
  for (const when of ["before", "after"] as const) {
    const b = new FakeBroker(handler);
    const c = await client(b);
    b.drops = [when];
    assert.equal((await c.heartbeat("s1")).sessionId, "s1");
    b.drops = [when];
    await assert.rejects(c.register(), ConnectionLost);
    b.drops = [when];
    await assert.rejects(c.answer({ blockerId: "blk_1", reason: "why", text: "go" }), ConnectionLost);
    assert.equal(b.dials, 3, when); // the heartbeat's reconnect, then the answer's
  }
});

test("a result out of its schema's form", async () => {
  const c = await client(new FakeBroker(() => toolResult({ session_id: "s1" })));
  await assert.rejects(c.register(), ProtocolError);
  await assert.rejects(c.answer({ blockerId: "b", reason: "r", text: "t" }), ProtocolError);
});
