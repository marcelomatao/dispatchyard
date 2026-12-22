// The broker's copy of a blocker: its form and its fingerprint.
import { test } from "node:test";
import assert from "node:assert/strict";

import { AnswerRefused, checkBlocker } from "../src/index.ts";
import { load } from "./fixtures.ts";

const F = load();
const good = () => structuredClone(F.raised_cases[0]);

function verdict(id: string, blocker: unknown): string {
  try {
    checkBlocker(id, blocker);
  } catch (e) {
    if (!(e instanceof AnswerRefused)) throw e;
    return e.verdict;
  }
  return "accept";
}

test("the fixture copy is accepted, and refused under another id", () => {
  const c = good();
  assert.equal(Buffer.from(checkBlocker(c.blocker_id, c.blocker)).toString("hex"), c.blocker.fingerprint);
  assert.equal(verdict("blk_OTHER", c.blocker), "changed_blocker");
});

test("refuses fields out of form", () => {
  const changes: Record<string, (b: any) => void> = {
    "an unknown field": (b) => { b.extra = 1; },
    "customer a number": (b) => { b.customer = 7; },
    "options empty": (b) => { b.options = []; },
    "options not a list": (b) => { b.options = "yes"; },
    "an option empty": (b) => { b.options[0] = ""; },
    "eleven options": (b) => { b.options = Array.from({ length: 11 }, (_, i) => String(i)); },
    "21 evidence items": (b) => { b.evidence = Array(11).fill(b.evidence).flat(); },
    "an evidence field unknown": (b) => { b.evidence[0].extra = "x"; },
    "an evidence text empty": (b) => { b.evidence[0].text = ""; },
    "an evidence time with a lower-case z": (b) => { b.evidence[1].seen_at = "2026-12-18T08:30:00z"; },
    "a lone surrogate": (b) => { b.question = "a \ud800 b"; },
    "no level": (b) => { delete b.level; },
  };
  for (const [name, change] of Object.entries(changes)) {
    const c = good();
    change(c.blocker);
    assert.equal(verdict(c.blocker_id, c.blocker), "malformed", name);
  }
  assert.equal(verdict("blk_RAISED1", []), "malformed");
  assert.equal(verdict("blk_RAISED1", null), "malformed");
});

test("a null source is absent", () => {
  const c = good();
  c.blocker.evidence[1].source = null;
  assert.equal(verdict(c.blocker_id, c.blocker), "accept");
});
