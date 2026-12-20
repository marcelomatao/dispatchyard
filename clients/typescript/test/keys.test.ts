// Pinned keys: standard base64 in its one written form, under their own id,
// and the shared fixtures' key_cases.
import { test } from "node:test";
import assert from "node:assert/strict";
import { createHash } from "node:crypto";

import { BadKey, keyId, Keys, parseKey } from "../src/index.ts";
import { load } from "./fixtures.ts";

const F = load();
const RAW = Uint8Array.from({ length: 32 }, (_, i) => i);
const GOOD = Buffer.from(RAW).toString("base64");

test("every key case reaches its verdict", (t: any) => {
  for (const c of F.key_cases) {
    let got = "accept";
    try {
      new Keys([parseKey(c.key.id, c.key.public_key)]);
    } catch (e) {
      assert.ok(e instanceof BadKey, String(e));
      got = "refused";
    }
    assert.equal(got, c.verdict, c.name);
  }
});

test("the id is the hash's first 12 bytes", () => {
  assert.equal(keyId(RAW), "ak_" + createHash("sha256").update(RAW).digest().toString("hex").slice(0, 24));
  assert.equal(new Keys([parseKey(keyId(RAW), GOOD)]).size, 1);
});

test("refuses every other written form of base64", () => {
  const bad: Record<string, unknown> = {
    "a line break": GOOD.slice(0, 10) + "\n" + GOOD.slice(10),
    "a carriage return": GOOD.slice(0, 10) + "\r" + GOOD.slice(10),
    "a trailing line feed": GOOD + "\n",
    "no padding": GOOD.replace(/=+$/, ""),
    "extra padding": GOOD + "==",
    "the url alphabet": Buffer.from(new Uint8Array(32).fill(0xfb)).toString("base64url") + "=",
    "a space": " " + GOOD,
    "bits left over": GOOD.slice(0, -2) + String.fromCharCode(GOOD.charCodeAt(GOOD.length - 2) + 1) + "=",
    "a non-ASCII digit": GOOD.slice(0, -2) + "\u0661=",
    "not a string": 42,
  };
  for (const [name, s] of Object.entries(bad)) {
    assert.throws(() => parseKey("ak_x", s as string), BadKey, name);
  }
});

test("refuses another id or size", () => {
  assert.throws(() => new Keys([parseKey(keyId(new Uint8Array(32)), GOOD)]), BadKey);
  const short = RAW.slice(0, 31);
  assert.throws(() => new Keys([parseKey(keyId(short), Buffer.from(short).toString("base64"))]), BadKey);
  const ks = new Keys([parseKey(keyId(RAW), GOOD)]);
  assert.ok(ks.lookup(keyId(RAW)));
  assert.equal(ks.lookup(keyId(new Uint8Array(32))), undefined);
});
