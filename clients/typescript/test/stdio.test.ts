// The stdio transport, against a small MCP server run as a command.
import { test } from "node:test";
import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { Client, ConnectionLost, parseKey, stdio } from "../src/index.ts";
import { TransportError } from "../src/errors.ts";
import { load } from "./fixtures.ts";

const KEY = load().keys[0];
const SERVER = new URL("./stdio-server.ts", import.meta.url).pathname;

async function setup(t: any): Promise<[any, () => number]> {
  const dir = mkdtempSync(join(tmpdir(), "dy-stdio-"));
  const starts = join(dir, "starts");
  const c: any = new Client({ endpoint: stdio(process.execPath, [SERVER, starts]), trustedKeys: [parseKey(KEY.id, KEY.public_key)] });
  c.sleep = async () => {};
  t.after(async () => {
    await c.close();
    rmSync(dir, { recursive: true, force: true });
  });
  await c.connect();
  return [c, () => readFileSync(starts, "utf8").split("\n").length - 1];
}

test("calls carry text outside ASCII, cut between reads too", async (t: any) => {
  const [c] = await setup(t);
  assert.equal((await c.heartbeat("s1", "déployer 🚀")).sessionId, "s1");
  assert.equal((await c.call("heartbeat", { session_id: "s1", doing: "a\nb" }, true)).args.doing, "a\nb");
  assert.equal((await c.call("split", { word: "é" }, true)).args.word, "é");
});

test("answers the broker's ping and takes notifications", async (t: any) => {
  const [c] = await setup(t);
  const seen: any[] = [];
  c.onNotification = (m: any) => seen.push(m);
  await c.call("ping_first", {}, true);
  await c.call("progress", {}, true);
  assert.equal(seen[0].params.progressToken, "t1");
});

test("a command that dies is started again", async (t: any) => {
  const [c, started] = await setup(t);
  await assert.rejects(c.call("die", {}, false), ConnectionLost);
  assert.equal((await c.heartbeat("s1")).sessionId, "s1");
  assert.equal(started(), 2);
});

test("calls side by side share one process", async (t: any) => {
  const [c, started] = await setup(t);
  const got = await Promise.all(Array.from({ length: 40 }, (_, i) => c.heartbeat("s1", `n${i}`)));
  assert.equal(got.length, 40);
  assert.equal(started(), 1);
});

test("a missing command", async () => {
  await assert.rejects(stdio("/nonexistent/dispatchyard", ["mcp"]).open(() => {}), TransportError);
});
