// Text and the strict RFC 3339 times SPEC.md's fields are read with.
import { test } from "node:test";
import assert from "node:assert/strict";

import { parseAnswerTime, parseRfc3339, validText } from "../src/wire.ts";

const NS = 1_000_000_000n;

test("text is 1 to most code points that UTF-8 can carry", () => {
  assert.ok(validText("é🚀", 2));
  assert.ok(!validText("é🚀x", 2));
  assert.ok(!validText("", 2));
  assert.ok(!validText("a\udc00", 9));
  assert.ok(!validText(7, 9));
});

test("keeps all nine digits and the offset", () => {
  assert.equal(parseRfc3339("2026-12-18T09:00:00.123456789+01:00"), 1797580800n * NS + 123456789n);
  assert.equal(parseRfc3339("2026-12-18T08:00:00.123456789Z"), 1797580800n * NS + 123456789n);
  assert.equal(parseRfc3339("2026-12-18T09:00:00.5Z"), 1797584400n * NS + 500000000n);
  assert.equal(parseRfc3339("2026-12-18T09:00:00-00:30"), (1797584400n + 1800n) * NS);
});

test("before the epoch and far years", () => {
  assert.equal(parseRfc3339("1969-12-31T23:59:59.5Z"), -NS / 2n);
  assert.equal(parseRfc3339("0000-01-01T00:00:00Z"), -62167219200n * NS);
  assert.equal(parseRfc3339("2024-02-29T00:00:00Z"), 1709164800n * NS);
  assert.equal(parseRfc3339("9999-12-31T23:59:59Z"), 253402300799n * NS);
});

test("refuses other forms of RFC 3339", () => {
  for (const s of ["2026-12-18t09:00:00z", "2026-12-18T09:00:00.Z", "2026-12-18T09:00:00,5Z",
    "2026-12-18T24:00:00Z", "2026-12-18T09:00:60Z", "2026-02-30T09:00:00Z", "2025-02-29T00:00:00Z",
    "2026-13-01T00:00:00Z", "2026-12-18 09:00:00Z", "2026-12-18T09:00:00+0100", "2026-12-18T9:00:00Z",
    " 2026-12-18T09:00:00Z", "2026-12-18T09:00:00Z\n", "2026-12-18T09:00:00.1234567891Z",
    "2026-12-18T09:00:00+24:00", "2026-12-18T09:00:00+01:60", "2026-12-18T09:00:00", "２026-12-18T09:00:00Z",
    "", null, 5]) {
    assert.equal(parseRfc3339(s), null, String(s));
  }
});

test("answer times are whole seconds in UTC", () => {
  assert.equal(parseAnswerTime("2026-12-18T10:00:00Z"), 1797588000n * NS);
  for (const s of ["2026-12-18T10:00:00.0Z", "2026-12-18T11:00:00+01:00", "2026-12-18T10:00:00z"]) {
    assert.equal(parseAnswerTime(s), null, s);
  }
});
