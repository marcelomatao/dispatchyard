// raiseBlocker and waitForAnswer against a broker that serves the shared
// fixtures: an agent gets an answer only when every check passes.
import { test } from "node:test";
import assert from "node:assert/strict";

import { AnswerRefused, BlockerExpired, Client, ConnectionLost, parseKey } from "../src/index.ts";
import { rfc3339 } from "../src/client.ts";
import { parseRfc3339 } from "../src/wire.ts";
import { FakeBroker, toolResult } from "./fakebroker.ts";
import { load } from "./fixtures.ts";

const F = load();
const GOOD = F.cases[0];

/** Serves case: raise_blocker gives its blocker id, and wait_for_answer the
 * states in states, then the answer, with the copy. */
class Broker extends FakeBroker {
  states: string[] = [];
  waits: any[] = [];
  raised: any[] = [];
  constructor(c: any) {
    super((tool, args) => {
      if (tool === "raise_blocker") {
        this.raised.push(args);
        return toolResult({ blocker_id: c.blocker_id });
      }
      this.waits.push(args);
      const state = this.states.shift() ?? "answered";
      return toolResult({ blocker_id: c.blocker_id, state, blocker: c.blocker, ...(state === "answered" ? { answer: c.answer } : {}) });
    });
  }
}

async function client(b: Broker, c: any): Promise<Client> {
  const cl: any = new Client({
    endpoint: b, trustedKeys: c.trusted_keys.map((k: any) => parseKey(k.id, k.public_key)),
    clock: () => parseRfc3339(c.now)!,
  });
  cl.sleep = async () => {};
  return cl.connect();
}

function raise(cl: Client, c: any, more: { kind?: string; repo?: string } = {}) {
  const b = c.blocker;
  return cl.raiseBlocker({
    sessionId: "s1", question: b.question, holdsUp: b.holds_up, level: b.level, options: b.options,
    evidence: (b.evidence ?? []).map((e: any) => ({ seenAt: e.seen_at, text: e.text, source: e.source })),
    ...more,
  });
}

test("kind and repo are sent only when given", async () => {
  const b = new Broker(GOOD);
  const cl = await client(b, GOOD);
  await raise(cl, GOOD);
  await raise(cl, GOOD, { kind: "deploy", repo: "acme/shop" });
  assert.deepEqual(b.raised.map((a) => [a.kind, a.repo]), [[undefined, undefined], ["deploy", "acme/shop"]]);
  assert.ok(!("kind" in b.raised[0]));
});

test("every case is handed over only when its verdict is accept", async () => {
  for (const c of F.cases) {
    if (c.trusted_keys.length === 0) continue; // Client refuses to trust no key; answer.test.ts covers the case
    const cl = await client(new Broker(structuredClone(c)), c);
    let verdict = "accept";
    let got: any = null;
    try {
      got = await cl.waitForAnswer({ id: c.blocker_id, raised: {} as any, copy: c.blocker });
    } catch (e) {
      if (!(e instanceof AnswerRefused)) throw e;
      verdict = e.verdict;
    }
    assert.equal(verdict, c.verdict, c.name);
    if (verdict === "accept") assert.equal(got.signature, c.answer.signature);
    else assert.equal(got, null);
  }
});

test("a byte changed on the way is refused", async () => {
  const sig: string = GOOD.answer.signature;
  for (let i = "dya1.".length; i < sig.length; i += 37) {
    const c = structuredClone(GOOD);
    c.answer.signature = sig.slice(0, i) + (sig[i] === "A" ? "B" : "A") + sig.slice(i + 1);
    const cl = await client(new Broker(c), c);
    await assert.rejects(cl.waitForAnswer({ id: c.blocker_id, raised: {} as any, copy: c.blocker }), AnswerRefused);
  }
});

test("raise, then wait through pending to the answer", async () => {
  const b = new Broker(GOOD);
  b.states = ["pending", "pending"];
  const cl = await client(b, GOOD);
  const blk = await raise(cl, GOOD);
  assert.equal(blk.id, GOOD.blocker_id);
  assert.deepEqual(blk.copy, GOOD.blocker);
  const v = await cl.waitForAnswer(blk);
  assert.deepEqual([v.option, v.answeredBy], ["deploy", "ana@example.com"]);
  assert.equal(b.calls[0]![1].evidence[0].seen_at, GOOD.blocker.evidence[0].seen_at);
  assert.ok(b.waits.every((w) => w.output_version === "v2"));
  assert.equal(b.waits[0].timeout_seconds, 1);
});

test("a copy that says something else is refused, with the blocker's id", async () => {
  const cl = await client(new Broker(GOOD), GOOD);
  const b = GOOD.blocker;
  await assert.rejects(cl.raiseBlocker({
    sessionId: "s1", question: "Deploy 2.4 instead?", holdsUp: b.holds_up, level: "C", options: b.options,
    evidence: b.evidence.map((e: any) => ({ seenAt: e.seen_at, text: e.text, source: e.source })),
  }), (e: any) => e instanceof AnswerRefused && e.verdict === "changed_blocker" && (e.blocker as any).id === GOOD.blocker_id);
});

test("raise reports a lost connection; a wait is asked again", async () => {
  const b = new Broker(GOOD);
  const cl = await client(b, GOOD);
  b.drops = ["after"];
  await assert.rejects(raise(cl, GOOD), ConnectionLost);
  const blk = await raise(cl, GOOD);
  b.drops = ["before", "after"];
  assert.equal((await cl.waitForAnswer(blk)).signature, GOOD.answer.signature);
  assert.equal(b.dials, 4);
});

test("an expired blocker, and a wait stopped by its signal", async () => {
  const b = new Broker(GOOD);
  b.states = ["pending", "expired"];
  const cl = await client(b, GOOD);
  const blk = { id: GOOD.blocker_id, raised: {} as any, copy: GOOD.blocker };
  await assert.rejects(cl.waitForAnswer(blk), BlockerExpired);
  b.states = Array(1000).fill("pending");
  (cl as any).sleep = (ms: number, signal: AbortSignal) => new Promise((_, reject) =>
    signal.addEventListener("abort", () => reject(signal.reason)));
  const stop = new AbortController();
  setTimeout(() => stop.abort(new Error("stopped")), 20);
  await assert.rejects(cl.waitForAnswer(blk, { signal: stop.signal }), /stopped/);
});

test("times are RFC 3339", () => {
  assert.equal(rfc3339(new Date("2026-12-18T09:00:00.120+01:00")), "2026-12-18T08:00:00.12Z");
  assert.equal(rfc3339(new Date("2026-12-18T08:00:00Z")), "2026-12-18T08:00:00Z");
  assert.equal(rfc3339(new Date("2026-12-18T08:00:10.500Z")), "2026-12-18T08:00:10.5Z");
  assert.equal(rfc3339("2026-12-18T09:00:00.123456789+01:00"), "2026-12-18T09:00:00.123456789+01:00");
  assert.throws(() => rfc3339("yesterday"), TypeError);
  assert.throws(() => rfc3339(new Date("nope")), TypeError);
});
