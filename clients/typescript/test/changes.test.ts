// Every case of the shared change fixtures: the release under withLease
// carries what git says of the commits made under the lease.
import { test } from "node:test";
import assert from "node:assert/strict";
import * as childProcess from "node:child_process";
import * as fs from "node:fs";
import * as os from "node:os";
import { join } from "node:path";

import { client } from "./client.test.ts";
import { FakeBroker, toolResult } from "./fakebroker.ts";

const PATH = new URL("../../../testdata/clients/changes.json", import.meta.url);
const cp = childProcess as any;
const ENV = {
  ...process.env, GIT_AUTHOR_NAME: "test", GIT_AUTHOR_EMAIL: "test@example.invalid", GIT_COMMITTER_NAME: "test",
  GIT_COMMITTER_EMAIL: "test@example.invalid", GIT_CONFIG_GLOBAL: "/dev/null",
};
const hasGit = cp.spawnSync("git", ["--version"]).status === 0;

function git(dir: string, ...args: string[]) {
  const res = cp.spawnSync("git", ["-C", dir, "-c", "commit.gpgsign=false", ...args], { env: ENV, encoding: "utf8" });
  if (res.status !== 0) throw new Error(`git ${args.join(" ")}: ${res.stderr}`);
}

function writeLines(path: string, n: number) {
  let text = "";
  for (let i = 0; i < n; i++) text += `line ${String.fromCharCode(49 + i)}\n`;
  fs.writeFileSync(path, text);
}

function seed(tc: any): string {
  const dir = fs.mkdtempSync(join(os.tmpdir(), "dy-change-"));
  if (!tc.not_a_repository) {
    git(dir, "init", "-q");
    writeLines(join(dir, "README.md"), 2);
    git(dir, "add", "-A");
    git(dir, "commit", "-q", "-m", "start");
  }
  return dir;
}

function apply(dir: string, step: any) {
  if ("write" in step) writeLines(join(dir, step.write), step.lines);
  else if ("binary" in step) fs.writeFileSync(join(dir, step.binary), Uint8Array.from({ length: 256 }, (_, i) => i));
  else if ("delete" in step) fs.rmSync(join(dir, step.delete));
  else if ("commit" in step) {
    git(dir, "add", "-A");
    git(dir, "commit", "-q", "-m", step.commit);
  } else if ("rewrite" in step) {
    git(dir, "checkout", "-q", "--orphan", "rewritten");
    git(dir, "add", "-A");
    git(dir, "commit", "-q", "-m", step.rewrite);
  } else throw new Error(`unknown step ${JSON.stringify(step)}`);
}

for (const tc of JSON.parse(fs.readFileSync(PATH, "utf8")).cases) {
  test(`change fixture: ${tc.name}`, { skip: !hasGit && "no git" }, async () => {
    const dir = seed(tc);
    try {
      const b = new FakeBroker((tool: string) =>
        toolResult({ lease_id: "lse_1", state: tool === "request_lease" ? "granted" : "released" }));
      const c = await client(b);
      await c.withLease({ sessionId: "ses_1", kind: "build", repo: "r", command: "make", dir }, () => {
        for (const s of tc.steps) apply(dir, s);
      });
      const releases = b.calls.filter(([t]) => t === "release").map(([, a]) => a);
      assert.equal(releases.length, 1);
      assert.equal("dir" in releases[0], false);
      assert.deepEqual(releases[0].change ?? null, tc.change);
      await c.close();
    } finally {
      fs.rmSync(dir, { recursive: true, force: true });
    }
  });
}
