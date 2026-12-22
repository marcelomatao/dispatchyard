// The broker's copy of a blocker is what the agent raised, apart from
// masked secrets; and the shared fixtures' raised_cases.
import { test } from "node:test";
import assert from "node:assert/strict";

import { AnswerRefused, checkBlocker, checkRaised } from "../src/index.ts";
import { matchesMasked } from "../src/verify.ts";
import { load } from "./fixtures.ts";

const F = load();

function verdictOf(fn: () => void): string {
  try {
    fn();
  } catch (e) {
    if (!(e instanceof AnswerRefused)) throw e;
    return e.verdict;
  }
  return "accept";
}

test("every raised case reaches its verdict", () => {
  for (const c of F.raised_cases) {
    const got = verdictOf(() => {
      checkBlocker(c.blocker_id, c.blocker);
      checkRaised(c.raised, c.blocker);
    });
    assert.equal(got, c.verdict, c.name);
  }
});

test("matchesMasked agrees with the Go verifier's table", () => {
  const table: [string, string, boolean][] = [
    ["same", "same", true], ["", "", true],
    ["a password=hunter2 b", "a password=[masked:password] b", true],
    ["key=abc", "key=[masked:credential]", true], ["[masked:x]", "[masked:x]", true],
    ["x", "[masked:a][masked:b]", false], ["xy", "[masked:a][masked:b]", true],
    ["ab", "a[masked:x]b", false], ["aXb", "a[masked:x]b", true],
    ["aXbYb", "a[masked:x]b", true], ["aXbYc", "a[masked:x]b", false],
    ["one SECRET two SECRET three", "one [masked:k] two [masked:k] three", true],
    ["one SECRET three", "one [masked:k] two [masked:k] three", false],
    ["prefix", "[masked:k]", true], ["secret at the end: s", "secret at the end: [masked:k]", true],
    ["secret at the end: ", "secret at the end: [masked:k]", false],
    ["Deploy?", "Deploy? [masked:password]", false], ["Deploy?", "Deploy to prod?", false],
    ["[masked:UPPER]", "[masked:UPPER]", true], ["z", "[masked:UPPER]", false],
    ["é secret ü", "é [masked:k] ü", true], ["é ü", "é [masked:k] ü", false],
    ["🚀", "[masked:k]", true], ["a🚀b", "a[masked:k]b", true],
  ];
  for (const [raised, recorded, want] of table) {
    assert.equal(matchesMasked(raised, recorded), want, `${raised} / ${recorded}`);
  }
});

test("a raised time that is not RFC 3339 is refused", () => {
  const c = structuredClone(F.raised_cases[0]);
  c.raised.evidence[0].seen_at = "yesterday";
  assert.equal(verdictOf(() => checkRaised(c.raised, c.blocker)), "changed_blocker");
});
