// Every case of the shared lease fixtures, through withLease.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

import { LeaseQueued, ToolError } from "../src/index.ts";
import { META_AFTER, META_POSITION } from "../src/subscribe.ts";
import { client } from "./client.test.ts";
import { FakeBroker, toolResult } from "./fakebroker.ts";

const PATH = new URL("../../../testdata/clients/leases.json", import.meta.url);

function loadCases(key = "cases"): any[] {
  const cases = JSON.parse(readFileSync(PATH, "utf8"))[key];
  if (!Array.isArray(cases) || cases.length === 0) {
    throw new Error(`the lease fixtures file has no ${key}`);
  }
  return cases;
}

function answer(call: any) {
  if (call.error) {
    return { content: [{ type: "text", text: call.error }], isError: true };
  }
  return toolResult(call.result);
}

for (const tc of loadCases()) {
  test(`lease fixture: ${tc.name}`, async () => {
    const b = new FakeBroker((tool: string) => answer(tc[tool]));
    const c = await client(b);
    const stepError = new Error("the step failed");
    let ran = false;
    let got: unknown;
    let thrown: unknown;
    try {
      got = await c.withLease({ sessionId: "ses_1", kind: "test", repo: "r", command: "make check" }, async () => {
        ran = true;
        if (tc.step === "fails") {
          return Promise.reject(stepError);
        }
        if (tc.step === "throws") {
          throw stepError;
        }
        return "done";
      });
    } catch (e) {
      thrown = e;
    }
    assert.equal(ran, tc.step_runs);
    assert.deepEqual(b.calls.filter(([t]) => t === "request_lease").map(([, a]) => a),
      [{ session_id: "ses_1", kind: "test", repo: "r", command: "make check", output_version: "v3" }]);
    assert.deepEqual(b.calls.filter(([t]) => t === "release").map(([, a]) => a.lease_id),
      tc.released ? [tc.released] : []);
    switch (tc.result) {
      case "ok":
        assert.equal(thrown, undefined);
        assert.equal(got, "done");
        break;
      case "step_error":
        assert.equal(thrown, stepError);
        break;
      case "queued":
        assert.ok(thrown instanceof LeaseQueued);
        assert.equal((thrown as LeaseQueued).reason, tc.reason);
        break;
      case "request_error":
      case "release_error":
        assert.ok(thrown instanceof ToolError);
        assert.equal((thrown as ToolError).tool, tc.result === "request_error" ? "request_lease" : "release");
        break;
      default:
        assert.fail(`unknown result ${tc.result}`);
    }
    await c.close();
  });
}

test("an estimate and what was used go in the broker's names", async () => {
  const b = new FakeBroker((tool: string) =>
    toolResult({ lease_id: "lse_1", state: tool === "request_lease" ? "granted" : "released" }));
  const c = await client(b);
  await c.requestLease({ sessionId: "s", kind: "build", repo: "r", command: "c", estimate: { memoryBytes: 1024 } });
  assert.deepEqual(await c.release("lse_1", { cpuMillis: 500, tokens: 0 }), { leaseId: "lse_1", state: "released", reason: "", startToken: "" });
  assert.deepEqual(b.calls.map(([, a]) => a.estimate ?? a.used),
    [{ memory_bytes: 1024 }, { cpu_millis: 500, tokens: 0 }]);
  await c.close();
});

/** The fixtures' fake broker for a helper given a wait: a log of events, as
 * testdata/clients/README.md describes it. */
class WaitBroker extends FakeBroker {
  log: any[] = [];
  constructor(tc: any) {
    super((tool, args, meta, notify) => {
      if (tool === "heartbeat") {
        this.add({ kind: "agent", type: "dev.dispatchyard.agent.heartbeat", subject: args.session_id,
          data: { session_id: args.session_id } });
        return toolResult({ session_id: args.session_id, stale_at: "2026-12-23T10:01:00Z" });
      }
      if (tool === "request_lease") {
        for (const e of tc.events) this.add(e);
        return answer(tc.request_lease);
      }
      if (tool === "release") return answer(tc.release);
      assert.equal(tool, "subscribe");
      const after = meta[META_AFTER] ?? this.log.length;
      for (const e of this.log.filter((e) => e.position > after && args.kinds.includes(e.kind))) {
        notify({ jsonrpc: "2.0", method: "notifications/progress", params: {
          progressToken: meta.progressToken, progress: e.position, message: JSON.stringify(e) } });
      }
      return { ...toolResult({ subscription_id: "sub_1" }), _meta: { [META_POSITION]: this.log.length } };
    });
  }

  add(e: any): void {
    const position = this.log.length + 1;
    this.log.push({ ...e, position, id: `ev${position}`, time: "2026-12-23T10:00:00Z", actor: "broker" });
  }
}

/** A test client whose subscription pauses between empty calls, so that its
 * loop leaves room for timers. */
async function waitingClient(b: FakeBroker) {
  const c: any = await client(b);
  c.sleep = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, Math.min(ms, 10)));
  return c;
}

for (const tc of loadCases("wait_cases")) {
  test(`lease wait fixture: ${tc.name}`, async () => {
    const b = new WaitBroker(tc);
    const c = await waitingClient(b);
    const ran: any[] = [];
    let thrown: unknown;
    try {
      await c.withLease({ sessionId: "ses_1", kind: "test", repo: "r", command: "make check", wait: tc.wait_ms },
        (lease: any) => void ran.push(lease));
    } catch (e) {
      thrown = e;
    }
    assert.equal(ran.length > 0, tc.step_runs);
    if (ran.length) {
      assert.equal(ran[0].state, "granted");
      assert.equal(ran[0].startToken, tc.request_lease.result.start_token ?? "");
    }
    assert.deepEqual(b.calls.filter(([t]) => t === "release").map(([, a]) => a.lease_id),
      tc.released ? [tc.released] : []);
    assert.ok(b.calls.some(([t]) => t === "heartbeat"));
    if (tc.result === "ok") {
      assert.equal(thrown, undefined);
    } else {
      assert.ok(thrown instanceof LeaseQueued, String(thrown));
      assert.equal((thrown as LeaseQueued).reason, tc.reason);
    }
    await c.close();
  });
}

test("a refused heartbeat gives the lease up at once", async () => {
  const b = new FakeBroker((tool: string) => {
    if (tool === "heartbeat") return { content: [{ type: "text", text: "no such session" }], isError: true };
    if (tool === "subscribe") return { ...toolResult({ subscription_id: "sub_1" }), _meta: { [META_POSITION]: 0 } };
    return toolResult({ lease_id: "lse_1", state: tool === "request_lease" ? "queued" : "released",
      reason: "every machine is tight" });
  });
  const c = await waitingClient(b);
  const start = Date.now();
  await assert.rejects(c.withLease({ sessionId: "ses_1", kind: "test", repo: "r", command: "make check", wait: 30000 },
    () => undefined), LeaseQueued);
  assert.ok(Date.now() - start < 5000);
  assert.deepEqual(b.calls.filter(([t]) => t === "release").map(([, a]) => a.lease_id), ["lse_1"]);
  await c.close();
});
