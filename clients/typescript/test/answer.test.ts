// An answer and its token: read in their one exact form, then checked in
// SPEC.md's order on every case of the shared fixtures.
import { test } from "node:test";
import assert from "node:assert/strict";

import { AnswerRefused, checkAnswer, checkBlocker, Keys, parseKey, VERDICTS, type Verified } from "../src/index.ts";
import { readAnswer } from "../src/verify.ts";
import { parseRfc3339, urlB64Decode } from "../src/wire.ts";
import { load } from "./fixtures.ts";

const F = load();
const GOOD = F.cases[0];
const B64: string = GOOD.answer.signature.slice("dya1.".length);
const RAW = Buffer.from(B64, "base64url");

function verdictOf(fn: () => void): string {
  try {
    fn();
  } catch (e) {
    if (!(e instanceof AnswerRefused)) throw e;
    return e.verdict;
  }
  return "accept";
}

const withToken = (token: unknown) => ({ ...GOOD.answer, signature: token });

test("the malformed fixture cases are refused, every other answer reads", () => {
  for (const c of F.cases) {
    const got = verdictOf(() => {
      checkBlocker(c.blocker_id, c.blocker);
      readAnswer(c.answer);
    });
    let want = c.verdict === "malformed" ? "malformed" : "accept";
    if (got === "changed_blocker" && c.verdict === "changed_blocker") {
      want = got; // the copy itself does not have its fingerprint
    }
    assert.equal(got, want, c.name);
  }
});

test("refuses every other written form of the token", () => {
  // Node's Buffer forgives most of these; the client refuses each.
  const forms: Record<string, unknown> = {
    "a line feed": "dya1." + B64.slice(0, 40) + "\n" + B64.slice(40),
    "a carriage return": "dya1." + B64.slice(0, 40) + "\r" + B64.slice(40),
    "a trailing line feed": "dya1." + B64 + "\n",
    "a space": "dya1." + B64.slice(0, 40) + " " + B64.slice(40),
    "padding": "dya1." + B64 + "=".repeat((4 - (B64.length % 4)) % 4 || 4),
    "the standard alphabet": "dya1." + Buffer.from(RAW).toString("base64").replace(/=+$/, ""),
    "one character too many": "dya1." + B64 + "A",
    "a non-ASCII letter": "dya1." + B64.slice(0, 40) + "é" + B64.slice(41),
    "another prefix": "dya2." + B64,
    "an upper-case prefix": "DYA1." + B64,
    "not a string": 12,
  };
  for (const [name, token] of Object.entries(forms)) {
    assert.equal(verdictOf(() => readAnswer(withToken(token))), "malformed", name);
  }
});

test("refuses bits left over", () => {
  assert.deepEqual(urlB64Decode("QQ"), new Uint8Array([65]));
  assert.equal(urlB64Decode("QR"), null);
  assert.equal(urlB64Decode("Q"), null);
});

test("refuses fields out of form", () => {
  const changes: Record<string, (a: any) => void> = {
    "an unknown field": (a) => { a.extra = "x"; },
    "an option that is a number": (a) => { a.option = 3; },
    "no option and an empty text": (a) => { delete a.option; a.text = ""; },
    "no answered_by": (a) => { delete a.answered_by; },
    "answered_by of 257 characters": (a) => { a.answered_by = "a".repeat(257); },
    "answered_at with a fraction": (a) => { a.answered_at = "2026-12-18T10:00:00.5Z"; },
    "expires_at in lower case": (a) => { a.expires_at = "2026-12-19t10:00:00z"; },
    "a lone surrogate in the text": (a) => { a.text = "go \udc00"; },
  };
  for (const [name, change] of Object.entries(changes)) {
    const a = structuredClone(GOOD.answer);
    change(a);
    assert.equal(verdictOf(() => readAnswer(a)), "malformed", name);
  }
  assert.equal(verdictOf(() => readAnswer(["no"])), "malformed");
});

function trust(keys: any[]) {
  return new Keys(keys.map((k) => parseKey(k.id, k.public_key)));
}

test("every case reaches its verdict, and every verdict is reached", () => {
  for (const c of F.cases) {
    const got: Verified[] = [];
    const verdict = verdictOf(() => {
      got.push(checkAnswer(c.blocker_id, c.blocker, c.answer, parseRfc3339(c.now)!, trust(c.trusted_keys)));
    });
    assert.ok(VERDICTS.includes(c.verdict) || c.verdict === "accept", c.name);
    assert.equal(verdict, c.verdict, c.name);
    if (verdict === "accept") {
      const v = got[0]!;
      assert.deepEqual([v.signature, v.blockerId, v.level, v.option, v.text],
        [c.answer.signature, c.blocker_id, c.blocker.level, c.answer.option ?? "", c.answer.text ?? ""], c.name);
    } else {
      assert.equal(got.length, 0, "a refused answer came back: " + c.name);
    }
  }
  const reached = new Set(F.cases.map((c: any) => c.verdict));
  assert.deepEqual([...reached].sort(), ["accept", ...VERDICTS].sort());
});

test("the verified answer holds the signed fields", () => {
  const v = checkAnswer(GOOD.blocker_id, GOOD.blocker, GOOD.answer, new Date("2026-12-18T10:01:00Z"),
    trust(GOOD.trusted_keys));
  assert.deepEqual(v.answerer, { kind: "person", issuer: "https://id.example.com", subject: "user-123", maxLevel: "D" });
  assert.equal(v.signInMethod, "oidc");
  assert.equal(v.signInAt, "2026-12-18T09:50:00Z");
  assert.equal(v.keyId, GOOD.trusted_keys[0].id);
  assert.equal(v.customer, "acme");
});
