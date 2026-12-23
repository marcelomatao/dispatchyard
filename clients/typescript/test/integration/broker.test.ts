// The client against a real local broker: the binary built from this
// repository, started on a temp data dir, its blockers answered by an
// operator with `dispatchyard blockers answer`. DISPATCHYARD_BIN names the
// binary (`go build -o <path> ./cmd/dispatchyard`); without it these tests
// skip, except under CI=true, where they fail.
import { test } from "node:test";
import assert from "node:assert/strict";
import * as childProcess from "node:child_process";
import * as fs from "node:fs";
import * as http from "node:http";
import { join } from "node:path";

import {
  AnswerRefused, Client, keyId, LeaseQueued, parseKey, socket, stdio, ToolError, type Endpoint, type Key,
} from "../../src/index.ts";

const BIN = process.env.DISPATCHYARD_BIN ?? "";
const cp = childProcess as any;
if (!BIN && process.env.CI === "true") {
  throw new Error("DISPATCHYARD_BIN is not set: CI must run the integration tests");
}
const sleep = (ms: number) => new Promise<void>((r) => setTimeout(() => r(), ms));

/** A broker on a temp data dir, stopped when the test ends. */
async function broker(t: any): Promise<{ mcp: string; admin: string; key: Key }> {
  // A short path: a Unix socket's path is limited to about 100 bytes.
  const dir = (fs as any).mkdtempSync("/tmp/dy-");
  const admin = join(dir, "s", "admin.sock");
  const mcp = join(dir, "s", "mcp.sock");
  const server = cp.spawn(BIN, ["server", "--data-dir", join(dir, "data"), "--socket", admin, "--mcp-socket", mcp,
    "--grpc-addr", "127.0.0.1:0", "--http-addr", "127.0.0.1:0", "--metrics-addr", ""], { stdio: "ignore" });
  t.after(async () => {
    server.kill("SIGTERM");
    await new Promise((r) => (server.exitCode !== null ? r(null) : server.once("exit", r)));
    (fs as any).rmSync(dir, { recursive: true, force: true });
  });
  for (let i = 0; !((fs as any).existsSync(mcp) && (fs as any).existsSync(admin)); i++) {
    assert.ok(i < 400 && server.exitCode === null, "the broker did not start");
    await sleep(50);
  }
  // The broker's answer key, read from its key set on the MCP socket as an
  // operator would to pin it; the client itself never fetches it.
  const set: any = await new Promise((resolve, reject) => {
    (http as any).get({ socketPath: mcp, path: "/.well-known/dispatchyard-answer-keys", headers: { Host: "localhost" } },
      (res: any) => {
        let body = "";
        res.on("data", (c: any) => (body += c));
        res.on("end", () => resolve(JSON.parse(body)));
      }).on("error", reject);
  });
  const raw = Buffer.from(set.keys[0].public_key, "base64url");
  assert.equal(keyId(raw), set.keys[0].key_id);
  return { mcp, admin, key: parseKey(set.keys[0].key_id, raw.toString("base64")) };
}

function answer(admin: string, id: string) {
  cp.execFileSync(BIN, ["blockers", "answer", id, "--option", "1", "--socket", admin], { stdio: "ignore" });
}

async function connect(t: any, endpoint: Endpoint, key: Key): Promise<Client> {
  const c = await Client.connect({ endpoint, trustedKeys: [key], version: "test" });
  t.after(() => c.close());
  return c;
}

async function raise(c: Client, question = "Deploy with password=hunter2-correct-horse?") {
  const s = await c.register("typescript client test");
  return c.raiseBlocker({ sessionId: s.sessionId, question, holdsUp: "the staging deploy", level: "C",
    options: ["yes", "no"], evidence: [{ seenAt: new Date(Date.now() - 60_000), text: "all tests pass", source: "go test ./..." }] });
}

/** An endpoint that records its connections, so a test can drop one, and
 * that changes each answer on the way when change is given. */
function wrap(inner: Endpoint, change?: (a: any) => void): Endpoint & { conns: any[] } {
  const conns: any[] = [];
  return { name: "wrapped " + inner.name, conns, async open(onNotification) {
    const conn = await inner.open(onNotification);
    conns.push(conn);
    const request = conn.request.bind(conn);
    conn.request = async (method, params, signal) => {
      const res: any = await request(method, params, signal);
      if (change && method === "tools/call" && res?.structuredContent?.answer) change(res.structuredContent.answer);
      return res;
    };
    return conn;
  } };
}

const opts = { skip: BIN ? false : "set DISPATCHYARD_BIN to a dispatchyard binary to run the integration tests" };

test("raise, answer and wait over stdio", opts, async (t: any) => {
  const b = await broker(t);
  const c = await connect(t, stdio(BIN, ["mcp", "--socket", b.mcp]), b.key);
  const blk = await raise(c);
  assert.ok(!String(blk.copy!.question).includes("hunter2"));
  assert.match(String(blk.copy!.question), /\[masked:/);
  const waited = c.waitForAnswer(blk);
  await sleep(500);
  answer(b.admin, blk.id);
  const v = await waited;
  assert.deepEqual([v.blockerId, v.option, v.level, v.keyId], [blk.id, "yes", "C", b.key.id]);
  assert.deepEqual([v.answerer.kind, v.signInMethod], ["person", "local-socket"]);
  assert.equal((await c.waitForAnswer(blk)).signature, v.signature); // the one answer, byte for byte
});

test("the stdio command ended while a wait is open", opts, async (t: any) => {
  const b = await broker(t);
  const ep = wrap(stdio(BIN, ["mcp", "--socket", b.mcp]));
  const c = await connect(t, ep, b.key);
  const blk = await raise(c);
  const waited = c.waitForAnswer(blk);
  await sleep(500);
  await ep.conns[0].close(); // the command goes, and the wait with it
  await sleep(300);
  answer(b.admin, blk.id);
  assert.equal((await waited).option, "yes");
  assert.equal(ep.conns.length, 2);
});

test("the socket, with subscribe", opts, async (t: any) => {
  const b = await broker(t);
  const c = await connect(t, socket(b.mcp), b.key);
  const events: any[] = [];
  const stop = new AbortController();
  const sub = c.subscribe(["blocker", "answer"], (e) => {
    events.push(e);
    if (e.kind === "answer") stop.abort(new Error("seen"));
  }, { after: 0, signal: stop.signal }).then(() => null, (e: Error) => e);
  const blk = await raise(c);
  const waited = c.waitForAnswer(blk);
  answer(b.admin, blk.id);
  assert.equal((await waited).option, "yes");
  assert.equal((await sub)?.message, "seen");
  assert.deepEqual([events[0].kind, events.at(-1).kind], ["blocker", "answer"]);
  const positions = events.map((e) => e.position);
  assert.deepEqual(positions, [...new Set(positions)].sort((x, y) => x - y));
});

test("a queued lease is given up", opts, async (t: any) => {
  // No machine has reported its room to a fresh broker, so the lease is
  // queued: the step never runs, and the lease is released.
  const b = await broker(t);
  const c = await connect(t, socket(b.mcp), b.key);
  const s = await c.register("typescript lease test");
  let ran = false;
  const err = await c.withLease({ sessionId: s.sessionId, kind: "test", repo: "dispatchyard", command: "make check" },
    () => { ran = true; }).then(() => null, (e: Error) => e);
  assert.ok(err instanceof LeaseQueued, String(err));
  const queued = err as LeaseQueued;
  assert.equal(ran, false);
  assert.match(queued.reason, /no machine/);
  await assert.rejects(c.release(queued.leaseId), ToolError);
});

test("a queued lease waits, then is given up", opts, async (t: any) => {
  // Given a wait, the helper hears the broker's events through subscribe's
  // lease kind, the lease's own queuing among them, and keeps the lease
  // queued until the wait ends; with no machine reported, it then gives the
  // lease up.
  const b = await broker(t);
  const c: any = await connect(t, socket(b.mcp), b.key);
  const s = await c.register("typescript lease wait test");
  const heard: any[] = [];
  const subscribe = c.subscribe.bind(c);
  c.subscribe = (kinds: any, fn: any, o: any) => subscribe(kinds, (e: any) => (heard.push(e), fn(e)), o);
  let ran = false;
  const start = Date.now();
  const err = await c.withLease({ sessionId: s.sessionId, kind: "test", repo: "dispatchyard", command: "make check",
    wait: 2000 }, () => { ran = true; }).then(() => null, (e: Error) => e);
  assert.ok(err instanceof LeaseQueued, String(err));
  const queued = err as LeaseQueued;
  assert.ok(Date.now() - start >= 1500);
  assert.equal(ran, false);
  assert.equal(queued.released, false);
  assert.ok(heard.some((e) => e.kind === "lease" && e.subject === queued.leaseId &&
    e.type === "dev.dispatchyard.lease.queued"), JSON.stringify(heard.map((e) => [e.kind, e.type])));
  await assert.rejects(c.release(queued.leaseId), ToolError);
});

test("subscribe over stdio is refused by the broker", opts, async (t: any) => {
  const b = await broker(t);
  const c = await connect(t, stdio(BIN, ["mcp", "--socket", b.mcp]), b.key);
  await assert.rejects(c.subscribe(["blocker"], () => {}, { after: 0 }), ToolError);
});

test("an answer by a key not pinned is refused", opts, async (t: any) => {
  const b = await broker(t);
  const other = new Uint8Array(32).fill(7);
  const c = await connect(t, socket(b.mcp), { id: keyId(other), publicKey: other });
  const blk = await raise(c);
  answer(b.admin, blk.id);
  await assert.rejects(c.waitForAnswer(blk), (e: any) => e instanceof AnswerRefused && e.verdict === "unknown_key");
});

test("a tampered or moved answer never comes back", opts, async (t: any) => {
  const b = await broker(t);
  const c = await connect(t, socket(b.mcp), b.key);
  const b1 = await raise(c);
  const b2 = await raise(c, "Deploy the second build?");
  answer(b.admin, b1.id);
  answer(b.admin, b2.id);
  const a2 = await c.waitForAnswer(b2);
  const cases: [string, (a: any) => void, string][] = [
    ["one byte of the signature changed", (a) => {
      const i = a.signature.length - 10;
      a.signature = a.signature.slice(0, i) + (a.signature[i] === "A" ? "B" : "A") + a.signature.slice(i + 1);
    }, "bad_signature"],
    ["another option", (a) => (a.option = "no"), "bad_signature"],
    ["the answer to the other blocker", (a) => Object.assign(a, {
      signature: a2.signature, answered_at: a2.answeredAt, expires_at: a2.expiresAt }), "other_blocker"],
  ];
  for (const [name, change, verdict] of cases) {
    const tc = await connect(t, wrap(socket(b.mcp), change), b.key);
    await assert.rejects(tc.waitForAnswer(b1), (e: any) => e instanceof AnswerRefused && e.verdict === verdict, name);
  }
});
