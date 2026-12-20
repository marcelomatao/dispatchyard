// subscribe: events in order and each once, resumed after a dropped
// connection from the last event delivered.
import { test } from "node:test";
import assert from "node:assert/strict";

import { ProtocolError, type Event } from "../src/index.ts";
import { META_AFTER, META_POSITION } from "../src/subscribe.ts";
import { client } from "./client.test.ts";
import { FakeBroker, toolResult } from "./fakebroker.ts";

const event = (position: number, kind: string) => ({
  subscription_id: "sub_1", position, kind, type: `dev.dispatchyard.${kind}.x`, id: `ev${position}`,
  time: "2026-12-18T10:00:00Z", actor: "agent:a", data: { n: position },
});
const LOG = [event(1, "agent"), event(2, "blocker"), event(3, "answer"), event(4, "blocker"), event(5, "answer")];

/** A log of events; each subscribe call sends those after its after, at most
 * perCall of them, as progress notifications, then its position. */
class LogBroker extends FakeBroker {
  metas: any[] = [];
  badProgress = false;
  constructor(perCall = 2) {
    super((tool, args, meta, notify) => {
      this.metas.push({ ...meta });
      const after = meta[META_AFTER] ?? 0;
      const sent = LOG.filter((e) => e.position > after).slice(0, perCall);
      for (const e of sent) {
        notify({ jsonrpc: "2.0", method: "notifications/progress", params: {
          progressToken: meta.progressToken, progress: e.position + (this.badProgress ? 1 : 0), message: JSON.stringify(e) } });
      }
      return { ...toolResult({ subscription_id: "sub_1" }), _meta: { [META_POSITION]: sent.at(-1)?.position ?? after } };
    });
  }
}

async function collect(b: LogBroker, kinds: any[], until: number, after?: number): Promise<Event[]> {
  const c = await client(b);
  const got: Event[] = [];
  const stop = new AbortController();
  await assert.rejects(c.subscribe(kinds, (e) => {
    got.push(e);
    if (got.length >= until) stop.abort(new Error("enough"));
  }, { after, signal: stop.signal }), /enough/);
  return got;
}

test("in order, of its kinds, resuming where each call read up to", async () => {
  const b = new LogBroker();
  const got = await collect(b, ["blocker", "answer"], 4, 0);
  assert.deepEqual(got.map((e) => e.position), [2, 3, 4, 5]);
  assert.deepEqual(got[0]!.data, { n: 2 });
  assert.deepEqual(b.metas.slice(0, 3).map((m) => m[META_AFTER]), [0, 2, 4]);
  assert.ok(b.metas.every((m) => m.progressToken));
});

test("resumes after the last event delivered when the connection drops", async () => {
  const b = new LogBroker(3);
  b.drops = ["after"]; // the first call's events arrive, its result is lost
  const got = await collect(b, ["agent", "blocker", "answer"], 5, 0);
  assert.deepEqual(got.map((e) => e.position), [1, 2, 3, 4, 5]);
  assert.equal(b.metas[1][META_AFTER], 3);
  assert.notEqual(b.metas[0].progressToken, b.metas[1].progressToken);
  assert.equal(b.dials, 2);
});

test("without after it starts at the end", async () => {
  const b = new LogBroker();
  await collect(b, ["agent"], 1);
  assert.ok(!(META_AFTER in b.metas[0]));
});

test("an event whose position is not its progress", async () => {
  const b = new LogBroker();
  b.badProgress = true;
  const c = await client(b);
  await assert.rejects(c.subscribe(["agent"], () => {}, { after: 0 }), ProtocolError);
});

test("fn throwing stops it; kinds and fn are needed", async () => {
  const c = await client(new LogBroker());
  await assert.rejects(c.subscribe(["agent"], () => { throw new RangeError("stop here"); }, { after: 0 }), RangeError);
  await assert.rejects(c.subscribe([], () => {}), TypeError);
  await assert.rejects(c.subscribe(["lease" as any], () => {}), TypeError);
  await assert.rejects(c.subscribe(["agent"], null as any), TypeError);
});
