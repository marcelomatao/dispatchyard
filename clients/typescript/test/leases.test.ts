// Every case of the shared lease fixtures, through withLease.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

import { LeaseQueued, ToolError } from "../src/index.ts";
import { client } from "./client.test.ts";
import { FakeBroker, toolResult } from "./fakebroker.ts";

const PATH = new URL("../../../testdata/clients/leases.json", import.meta.url);

function loadCases(): any[] {
  const cases = JSON.parse(readFileSync(PATH, "utf8")).cases;
  if (!Array.isArray(cases) || cases.length === 0) {
    throw new Error("the lease fixtures file has no cases");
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
      [{ session_id: "ses_1", kind: "test", repo: "r", command: "make check" }]);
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
  assert.deepEqual(await c.release("lse_1", { cpuMillis: 500, tokens: 0 }), { leaseId: "lse_1", state: "released", reason: "" });
  assert.deepEqual(b.calls.map(([, a]) => a.estimate ?? a.used),
    [{ memory_bytes: 1024 }, { cpu_millis: 500, tokens: 0 }]);
  await c.close();
});
