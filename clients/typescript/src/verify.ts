// Checks of a broker's signed answers, as internal/blocker/answer/SPEC.md
// gives them: a fourth implementation of the spec, beside the broker's, the
// Go SDK's verifier and the Python client's, that imports nothing of any.

import { createHash, createPublicKey, verify, type KeyObject } from "node:crypto";

import { AnswerRefused, BadKey, type Verdict } from "./errors.ts";
import {
  Encoder, SECOND, getStrs, parseAnswerTime, parseRfc3339, stdB64Decode, urlB64Decode, utf8, validText,
} from "./wire.ts";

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

const MARKER = /\[masked:[a-z0-9-]+\]/g;

/** What an agent sent to raise_blocker: the content its copy must be. */
export interface Raised {
  question: string;
  holds_up: string;
  level: string;
  options?: string[];
  evidence?: { seen_at: string; text: string; source?: string }[];
}

/** Check that the broker's copy of a blocker is what the agent raised, apart
 * from the secrets the broker masked, and refuse it as changed_blocker
 * otherwise. Call checkBlocker on the copy first.
 *
 * The copy must have the same level, the same options and evidence in the
 * same order, each evidence time the same instant, and each text the same
 * except where a marker [masked:<kind>] stands for one or more characters
 * of what was raised. The agent cannot tell from a marker what it hid, so
 * this catches a copy that says something else, not a broker that masks too
 * much. */
export function checkRaised(raised: Raised, copy: BlockerCopy): void {
  const rOpts = raised.options ?? [];
  const bOpts = (copy.options ?? []) as string[];
  const rEv = raised.evidence ?? [];
  const bEv = (copy.evidence ?? []) as Record<string, unknown>[];
  if (raised.level !== copy.level) {
    throw refuse("changed_blocker", "the copy's level is not the level raised");
  }
  if (!matchesMasked(raised.question, copy.question)) {
    throw refuse("changed_blocker", "the copy's question is not the question raised");
  }
  if (!matchesMasked(raised.holds_up, copy.holds_up)) {
    throw refuse("changed_blocker", "the copy's holds_up is not what was raised");
  }
  if (rOpts.length !== bOpts.length) {
    throw refuse("changed_blocker", "the copy has another number of options");
  }
  if (rEv.length !== bEv.length) {
    throw refuse("changed_blocker", "the copy has another number of evidence items");
  }
  rOpts.forEach((r, i) => {
    if (!matchesMasked(r, bOpts[i])) {
      throw refuse("changed_blocker", `the copy's option ${i} is not the option raised`);
    }
  });
  rEv.forEach((r, i) => {
    const b = bEv[i]!;
    const at = parseRfc3339(r.seen_at);
    if (at === null) {
      throw refuse("changed_blocker", `evidence ${i} was raised with a time that is not RFC 3339`);
    }
    if (at !== parseRfc3339(b.seen_at)) {
      throw refuse("changed_blocker", `the copy's evidence ${i} was seen at another time`);
    }
    if (!matchesMasked(r.text, b.text)) {
      throw refuse("changed_blocker", `the copy's evidence ${i} text is not what was raised`);
    }
    const rSrc = r.source || "";
    const bSrc = (b.source as string) || "";
    if ((rSrc === "") !== (bSrc === "") || !matchesMasked(rSrc, bSrc)) {
      throw refuse("changed_blocker", `the copy's evidence ${i} source is not what was raised`);
    }
  });
}

/** Whether recorded is raised with zero or more parts of one or more
 * characters each replaced by a marker. Each marker stands for any text, so
 * taking each literal part at its leftmost place after the one before finds
 * a match whenever there is one. Indexes count UTF-16 units; a part begins
 * with a whole character, so a match never starts inside a pair. */
export function matchesMasked(raised: unknown, recorded: unknown): boolean {
  if (typeof raised !== "string" || typeof recorded !== "string") {
    return false;
  }
  const parts = recorded.split(MARKER);
  if (parts.length === 1) {
    return raised === recorded;
  }
  const first = parts[0]!;
  if (!raised.startsWith(first)) {
    return false;
  }
  let pos = first.length;
  for (const p of parts.slice(1, -1)) {
    // The marker before p stands for at least one character.
    const i = raised.indexOf(p, pos + 1);
    if (i < 0) {
      return false;
    }
    pos = i + p.length;
  }
  const last = parts.at(-1)!;
  return raised.length - last.length >= pos + 1 && raised.endsWith(last);
}

// The limits of an answer, as SPEC.md and the output schema set them.
const MAX_OPTION = 200; // characters
const MAX_TEXT = 4000; // characters
const MAX_NAME = 256; // characters
const MAX_NAME_SIZE = 1000; // bytes
const MAX_ISSUER = 512; // characters and bytes
const MAX_SUBJECT = 255; // characters and bytes
const MAX_BLOCKER_ID = 128; // bytes
const MAX_CUSTOMER_SIZE = 1024; // bytes
const MAX_TOKEN = 4096;
const TOKEN_PREFIX = "dya1.";
const ANSWER_FIELDS = new Set(["option", "text", "level", "answered_by", "answered_at", "expires_at", "signature"]);
const KEY_ID = /^ak_[0-9a-f]{24}$/;
/** The ways each kind of answerer signs in. */
const SIGN_IN = new Map([["person", ["oidc", "local-socket"]], ["agent", ["agent-token"]],
  ["rule", ["confirmed-rule"]], ["judgment", ["checked-proposal"]]]);
const METHODS = new Set([...SIGN_IN.values()].flat());
/** The levels each kind may answer, fixed in the broker's code; the last is
 * the highest it may hold. */
const MAY = new Map([["person", "ABCD"], ["agent", "C"], ["rule", "A"], ["judgment", "AB"]]);
const TOKEN_FIELDS = ["keyId", "blockerId", "customer", "fingerprint", "kind", "issuer", "subject",
  "maxLevel", "method", "signInRaw", "signature"] as const;

/** An answer as read from the wire, its token's fields included. The
 * token's text fields stay bytes until checked, as in Go. */
export interface ReadAnswer {
  option: string;
  text: string;
  level: string;
  answeredBy: string;
  answeredAtRaw: string;
  expiresAtRaw: string;
  answeredAt: bigint;
  expiresAt: bigint;
  signInAt: bigint;
  signatureToken: string;
  token: Record<(typeof TOKEN_FIELDS)[number], Uint8Array>;
}

const latin1 = (b: Uint8Array) => Buffer.from(b).toString("latin1");

/** Read the answer and its token in the exact form SPEC.md gives, refusing
 * anything else as malformed. */
export function readAnswer(answer: unknown): ReadAnswer {
  if (!objectOf(answer, ANSWER_FIELDS)) {
    throw refuse("malformed", "answer fields");
  }
  const option = answer.option ?? "";
  const text = answer.text ?? "";
  if (!LEVELS.has(answer.level as string)) {
    throw refuse("malformed", "level");
  }
  if (typeof option !== "string" || typeof text !== "string" || (option === "" && text === "") ||
      (option !== "" && !validText(option, MAX_OPTION)) || (text !== "" && !validText(text, MAX_TEXT))) {
    throw refuse("malformed", "option or text");
  }
  const by = answer.answered_by;
  if (!validText(by, MAX_NAME) || Buffer.byteLength(by, "utf8") > MAX_NAME_SIZE) {
    throw refuse("malformed", "answered_by");
  }
  const answeredAt = parseAnswerTime(answer.answered_at);
  if (answeredAt === null) {
    throw refuse("malformed", "answered_at");
  }
  const expiresAt = parseAnswerTime(answer.expires_at);
  if (expiresAt === null) {
    throw refuse("malformed", "expires_at");
  }
  const sig = answer.signature;
  if (typeof sig !== "string" || !sig.startsWith(TOKEN_PREFIX) || sig.length > MAX_TOKEN) {
    throw refuse("malformed", "signature is not a dya1 token of at most 4096 characters");
  }
  const payload = urlB64Decode(sig.slice(TOKEN_PREFIX.length));
  if (payload === null) {
    throw refuse("malformed", "signature is not unpadded base64url");
  }
  const f = getStrs(payload, TOKEN_FIELDS.length);
  if (f === null) {
    throw refuse("malformed", "signature token is cut short or has bytes after its fields");
  }
  const tk = Object.fromEntries(TOKEN_FIELDS.map((n, i) => [n, f[i]!])) as ReadAnswer["token"];
  const signInAt = parseAnswerTime(latin1(tk.signInRaw));
  if (signInAt === null) {
    throw refuse("malformed", "sign-in time");
  }
  if (!KEY_ID.test(latin1(tk.keyId))) {
    throw refuse("malformed", "key id");
  }
  if (tk.blockerId.length === 0 || tk.blockerId.length > MAX_BLOCKER_ID ||
      tk.customer.length === 0 || tk.customer.length > MAX_CUSTOMER_SIZE) {
    throw refuse("malformed", "blocker id or customer");
  }
  if (tk.fingerprint.length !== 32 || tk.signature.length !== 64) {
    throw refuse("malformed", "fingerprint or signature size");
  }
  if (!SIGN_IN.has(latin1(tk.kind)) || !LEVELS.has(latin1(tk.maxLevel)) || !METHODS.has(latin1(tk.method))) {
    throw refuse("malformed", "answerer kind, level or sign-in method");
  }
  for (const [field, most] of [["issuer", MAX_ISSUER], ["subject", MAX_SUBJECT]] as const) {
    if (tk[field].length > most || !validText(utf8(tk[field]), most)) {
      throw refuse("malformed", "answerer issuer or subject");
    }
  }
  return {
    option, text, level: answer.level as string, answeredBy: by, answeredAtRaw: answer.answered_at as string,
    expiresAtRaw: answer.expires_at as string, answeredAt, expiresAt, signInAt, signatureToken: sig, token: tk,
  };
}

const MAX_SKEW = 60n * SECOND;
const MAX_TTL = 7n * 86400n * SECOND;
const ZERO_TIME = parseRfc3339("0001-01-01T00:00:00Z"); // Go's zero time, never a sign-in

/** Who answered, as the broker signed it. */
export interface Answerer {
  kind: string; // "person", "agent", "rule" or "judgment", the broker's model
  issuer: string; // an OpenID Connect issuer, "local", an agent token's issuer, or "dispatchyard"
  subject: string; // their subject there
  maxLevel: string; // the highest level they could answer, "A" to "D"
}

/** An answer that passed every check: the agent may act on it. signature is
 * the answer's token, the same for every delivery of the one answer; an
 * agent that remembers it acts on the answer at most once. Times are the
 * strings the broker signed. */
export interface Verified {
  blockerId: string;
  customer: string;
  level: string;
  option: string;
  text: string;
  answeredBy: string;
  answerer: Answerer;
  signInMethod: string;
  signInAt: string;
  answeredAt: string;
  expiresAt: string;
  keyId: string;
  signature: string;
}

/** Check answer, the answer object of wait_for_answer's output, to blocker
 * blockerId whose broker's copy is copy, at the agent's time now (a Date, or
 * nanoseconds since the epoch), trusting keys only.
 *
 * Return it only when every step of SPEC.md's "Checking an answer" passes;
 * otherwise throw AnswerRefused naming the first that fails. The signature is
 * checked over blockerId, the copy's customer and the fingerprint computed
 * from the copy, never the ones the token carries. The caller checks
 * separately that the copy is what it raised (checkRaised). */
export function checkAnswer(blockerId: string, copy: unknown, answer: unknown, now: Date | bigint,
  keys: Keys): Verified {
  const nowNs = typeof now === "bigint" ? now : BigInt(now.getTime()) * 1_000_000n;
  const fp = checkBlocker(blockerId, copy);
  const b = copy as BlockerCopy;
  const a = readAnswer(answer);
  const tk = a.token;
  const id = latin1(tk.keyId);
  const pub = keys.lookup(id);
  if (pub === undefined) {
    throw refuse("unknown_key", "key " + id);
  }
  if (!Buffer.from(blockerId, "utf8").equals(tk.blockerId) || !Buffer.from(b.customer as string, "utf8").equals(tk.customer)) {
    throw refuse("other_blocker", "the answer names another blocker or customer");
  }
  if (!Buffer.from(fp).equals(tk.fingerprint)) {
    throw refuse("changed_blocker", "the answer is to another version of the blocker");
  }
  const signed = new Encoder().str("dispatchyard answer signature v1");
  for (const s of [tk.keyId, blockerId, b.customer as string, fp, a.level, a.option, a.text, a.answeredBy,
    tk.kind, tk.issuer, tk.subject, tk.maxLevel, tk.method, tk.signInRaw, a.answeredAtRaw, a.expiresAtRaw]) {
    signed.str(s);
  }
  if (!verify(null, signed.done(), pub, tk.signature)) {
    throw refuse("bad_signature", "key " + id);
  }
  const kind = latin1(tk.kind);
  const maxLevel = latin1(tk.maxLevel);
  if (a.level !== b.level || !mayAnswer(kind, maxLevel, a.level)) {
    throw refuse("not_allowed", `a ${kind} up to level ${maxLevel}, at level ${a.level} of a level ${b.level} blocker`);
  }
  checkRules(b, a, kind);
  if (a.answeredAt - nowNs > MAX_SKEW) {
    throw refuse("not_yet_valid", "answered at " + a.answeredAtRaw);
  }
  if (nowNs >= a.expiresAt) {
    throw refuse("expired", "at " + a.expiresAtRaw);
  }
  return {
    blockerId, customer: b.customer as string, level: a.level, option: a.option, text: a.text,
    answeredBy: a.answeredBy, answerer: { kind, issuer: utf8(tk.issuer)!, subject: utf8(tk.subject)!, maxLevel },
    signInMethod: latin1(tk.method), signInAt: latin1(tk.signInRaw), answeredAt: a.answeredAtRaw,
    expiresAt: a.expiresAtRaw, keyId: id, signature: a.signatureToken,
  };
}

/** Whether an answerer of kind whose highest level is upTo may answer level:
 * its kind may, and upTo is no higher than its kind may hold and at least
 * the level. Levels compare as letters. */
function mayAnswer(kind: string, upTo: string, level: string): boolean {
  const may = MAY.get(kind)!;
  return may.includes(level) && upTo <= may[may.length - 1]! && level <= upTo;
}

/** The rules the broker signs by, so an answer it should never have signed
 * is refused all the same. */
function checkRules(b: BlockerCopy, a: ReadAnswer, kind: string): void {
  const method = latin1(a.token.method);
  if (!SIGN_IN.get(kind)!.includes(method)) {
    throw refuse("invalid", `a ${kind} may not sign in by ${method}`);
  }
  if (a.signInAt === ZERO_TIME || a.signInAt - a.answeredAt > MAX_SKEW) {
    throw refuse("invalid", "the sign-in is after the answer");
  }
  if (a.option !== "" && !((b.options ?? []) as string[]).includes(a.option)) {
    throw refuse("invalid", "the option is not one the blocker offers");
  }
  const ttl = a.expiresAt - a.answeredAt;
  if (ttl < SECOND || ttl > MAX_TTL) {
    throw refuse("invalid", `the answer holds for ${ttl / SECOND}s`);
  }
}
