// Checks of a broker's signed answers, as internal/blocker/answer/SPEC.md
// gives them: a fourth implementation of the spec, beside the broker's, the
// Go SDK's verifier and the Python client's, that imports nothing of any.

import { createHash, createPublicKey, type KeyObject } from "node:crypto";

import { AnswerRefused, BadKey, type Verdict } from "./errors.ts";
import { Encoder, parseRfc3339, stdB64Decode, validText } from "./wire.ts";

const PUBLIC_KEY_SIZE = 32;

/** The id of a raw 32-byte public key: "ak_" and the first 12 bytes of its
 * SHA-256 hash, in lower-case hex. */
export function keyId(publicKey: Uint8Array): string {
  return "ak_" + createHash("sha256").update(publicKey).digest().subarray(0, 12).toString("hex");
}

/** A broker's answer-signing public key and its id, as the agent's
 * configuration pins them. */
export interface Key {
  readonly id: string;
  readonly publicKey: Uint8Array;
}

/** The key with id and the public key in standard base64, as a configuration
 * file holds them. Keys checks that id is the key's. */
export function parseKey(id: string, publicKey: string): Key {
  const raw = stdB64Decode(publicKey);
  if (raw === null) {
    throw new BadKey(`dispatchyard: key ${JSON.stringify(id)} is not standard base64`);
  }
  return { id, publicKey: raw };
}

/** The set of broker keys an agent trusts, by id. It recomputes each key's
 * id and refuses (BadKey) a key that is not 32 bytes or whose id is not its
 * own, so an id can never name another key. */
export class Keys {
  readonly #keys = new Map<string, KeyObject>();

  constructor(keys: Iterable<Key> = []) {
    for (const k of keys) {
      if (!(k.publicKey instanceof Uint8Array) || k.publicKey.length !== PUBLIC_KEY_SIZE) {
        throw new BadKey(`dispatchyard: key ${JSON.stringify(k.id)} is not ${PUBLIC_KEY_SIZE} bytes`);
      }
      if (keyId(k.publicKey) !== k.id) {
        throw new BadKey(`dispatchyard: ${JSON.stringify(k.id)} is not the id of its key`);
      }
      const x = Buffer.from(k.publicKey).toString("base64url");
      this.#keys.set(k.id, createPublicKey({ key: { kty: "OKP", crv: "Ed25519", x }, format: "jwk" }));
    }
  }

  get size(): number { return this.#keys.size; }

  lookup(id: string): KeyObject | undefined {
    return this.#keys.get(id);
  }
}

/** A broker's copy of a blocker, the blocker object of wait_for_answer's
 * output version 2, as JSON gives it. */
export type BlockerCopy = Record<string, unknown>;

// The limits of a broker's copy of a blocker, as version 2 of
// wait_for_answer's output schema sets them.
const MAX_CUSTOMER = 1024; // characters
const MAX_COPY_TEXT = 262144; // characters; masking can make a text longer
const MAX_TIME = 64; // characters
const MAX_OPTIONS = 10;
const MAX_EVIDENCE = 20;
const LEVELS = new Set(["A", "B", "C", "D"]);
const BLOCKER_FIELDS = new Set(["customer", "level", "question", "options", "holds_up", "evidence", "fingerprint"]);
const EVIDENCE_FIELDS = new Set(["seen_at", "text", "source"]);

function refuse(verdict: Verdict, detail: string): AnswerRefused {
  return new AnswerRefused(verdict, detail);
}

/** Whether v is an object whose fields are all in allowed. */
function objectOf(v: unknown, allowed: Set<string>): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v) && Object.keys(v).every((k) => allowed.has(k));
}

function absent(v: unknown): boolean {
  return v === undefined || v === null || v === "";
}

/** Check the broker's copy of blocker blockerId: refuse one not in its
 * schema's form (malformed) and one whose content does not have the
 * fingerprint it gives (changed_blocker). Return the fingerprint's bytes. */
export function checkBlocker(blockerId: string, copy: unknown): Uint8Array {
  const [b, seen] = checkCopyForm(copy);
  const e = new Encoder().str("dispatchyard blocker fingerprint v1");
  for (const s of [blockerId, b.customer, b.level, b.question, b.holds_up]) {
    e.str(s as string);
  }
  const options = (b.options ?? []) as string[];
  e.count(options.length);
  options.forEach((o) => e.str(o));
  const evidence = (b.evidence ?? []) as Record<string, unknown>[];
  e.count(evidence.length);
  evidence.forEach((ev, i) => e.time(seen[i]!).str(ev.text as string).str((ev.source as string) || ""));
  const fp = createHash("sha256").update(e.done()).digest();
  if (fp.toString("hex") !== b.fingerprint) {
    throw refuse("changed_blocker", "the copy's content does not have the fingerprint it gives");
  }
  return new Uint8Array(fp);
}

/** Check the copy's form and return it with its evidence times. */
function checkCopyForm(b: unknown): [Record<string, unknown>, bigint[]] {
  if (!objectOf(b, BLOCKER_FIELDS)) {
    throw refuse("malformed", "blocker fields");
  }
  const { options, evidence, fingerprint: fp } = b;
  if (!LEVELS.has(b.level as string)) {
    throw refuse("malformed", "blocker level");
  }
  for (const [field, most] of [["customer", MAX_CUSTOMER], ["question", MAX_COPY_TEXT],
    ["holds_up", MAX_COPY_TEXT]] as const) {
    if (!validText(b[field], most)) {
      throw refuse("malformed", "blocker " + field);
    }
  }
  if (options != null && (!Array.isArray(options) || options.length === 0 || options.length > MAX_OPTIONS)) {
    throw refuse("malformed", "blocker options");
  }
  if (evidence != null && (!Array.isArray(evidence) || evidence.length > MAX_EVIDENCE)) {
    throw refuse("malformed", "blocker evidence");
  }
  if (typeof fp !== "string" || !/^[0-9a-f]{64}$/.test(fp)) {
    throw refuse("malformed", "blocker fingerprint");
  }
  ((options ?? []) as unknown[]).forEach((o, i) => {
    if (!validText(o, MAX_COPY_TEXT)) {
      throw refuse("malformed", `blocker option ${i}`);
    }
  });
  const seen = ((evidence ?? []) as unknown[]).map((ev, i) => {
    if (!objectOf(ev, EVIDENCE_FIELDS)) {
      throw refuse("malformed", `blocker evidence ${i} fields`);
    }
    const ns = parseRfc3339(ev.seen_at);
    if (ns === null || (ev.seen_at as string).length > MAX_TIME) {
      throw refuse("malformed", `blocker evidence ${i} seen_at`);
    }
    if (!validText(ev.text, MAX_COPY_TEXT)) {
      throw refuse("malformed", `blocker evidence ${i} text`);
    }
    if (!absent(ev.source) && !validText(ev.source, MAX_COPY_TEXT)) {
      throw refuse("malformed", `blocker evidence ${i} source`);
    }
    return ns;
  });
  return [b, seen];
}
