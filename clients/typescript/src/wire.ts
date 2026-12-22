// The byte-level pieces of SPEC.md, read strictly: one written form each.

const STD_B64 = /^[A-Za-z0-9+/]*={0,2}$/;

/** Decode standard base64 with its padding, or return null for any other
 * form: line breaks, missing or misplaced padding, other alphabets, or bits
 * left over in the last character. Node's decoder forgives all of these,
 * so the bytes are encoded again and compared. */
export function stdB64Decode(s: unknown): Uint8Array | null {
  if (typeof s !== "string" || s.length % 4 !== 0 || !STD_B64.test(s)) {
    return null;
  }
  const raw = Buffer.from(s, "base64");
  return raw.toString("base64") === s ? new Uint8Array(raw) : null;
}

/** A growing byte string in SPEC.md's encodings. */
export class Encoder {
  #parts: Uint8Array[] = [];

  /** str(s): its length in bytes as 4 bytes big-endian, then its bytes. */
  str(s: string | Uint8Array): this {
    const b = typeof s === "string" ? Buffer.from(s, "utf8") : s;
    return this.count(b.length).bytes(b);
  }

  count(n: number): this {
    const b = Buffer.alloc(4);
    b.writeUInt32BE(n, 0);
    return this.bytes(b);
  }

  /** time(t): whole seconds since the epoch as 8 bytes big-endian two's
   * complement, then the nanoseconds within that second as 4 bytes. */
  time(ns: bigint): this {
    const secs = ns >= 0n || ns % SECOND === 0n ? ns / SECOND : ns / SECOND - 1n;
    const b = Buffer.alloc(12);
    b.writeBigInt64BE(secs, 0);
    b.writeUInt32BE(Number(ns - secs * SECOND), 8);
    return this.bytes(b);
  }

  bytes(b: Uint8Array): this {
    this.#parts.push(b);
    return this;
  }

  done(): Uint8Array {
    return Buffer.concat(this.#parts);
  }
}

export const SECOND = 1_000_000_000n;

/** Whether s is text of 1 to most characters (code points) that UTF-8 can
 * carry: a lone surrogate, which JSON can spell, cannot. */
export function validText(s: unknown, most: number): s is string {
  if (typeof s !== "string" || s.length === 0 || !s.isWellFormed()) {
    return false;
  }
  let n = 0;
  for (const _ of s) {
    if (++n > most) {
      return false;
    }
  }
  return true;
}

// RFC 3339, in its one strict form: upper-case T and Z, two-digit fields, a
// fraction of 1 to 9 digits, an offset of hours and minutes. Go's parser
// also takes some looser spellings; this one takes none of them.
const RFC3339 = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?(?:Z|([+-])(\d{2}):(\d{2}))$/;
const DAYS = [31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31];

/** Days since 1970-01-01 of a proleptic Gregorian date. */
function daysFromCivil(y: number, m: number, d: number): number {
  y -= m <= 2 ? 1 : 0;
  const era = Math.floor(y / 400);
  const yoe = y - era * 400;
  const doy = Math.floor((153 * (m + (m > 2 ? -3 : 9)) + 2) / 5) + d - 1;
  const doe = yoe * 365 + Math.floor(yoe / 4) - Math.floor(yoe / 100) + doy;
  return era * 146097 + doe - 719468;
}

/** The instant s names, in nanoseconds since the epoch, keeping every digit
 * of its fraction; null for anything that is not RFC 3339. */
export function parseRfc3339(s: unknown): bigint | null {
  const m = typeof s === "string" ? RFC3339.exec(s) : null;
  if (m === null) {
    return null;
  }
  const [y, mo, d, h, mi, sec] = [1, 2, 3, 4, 5, 6].map((i) => Number(m[i]));
  const leap = y! % 4 === 0 && (y! % 100 !== 0 || y! % 400 === 0);
  if (mo! < 1 || mo! > 12 || d! < 1 || d! > DAYS[mo! - 1]! + (mo === 2 && leap ? 1 : 0)) {
    return null;
  }
  if (h! > 23 || mi! > 59 || sec! > 59) {
    return null;
  }
  let offset = 0;
  if (m[8] !== undefined) {
    const oh = Number(m[9]);
    const om = Number(m[10]);
    if (oh > 23 || om > 59) {
      return null;
    }
    offset = (oh * 60 + om) * 60 * (m[8] === "+" ? 1 : -1);
  }
  const secs = daysFromCivil(y!, mo!, d!) * 86400 + h! * 3600 + mi! * 60 + sec! - offset;
  return BigInt(secs) * SECOND + BigInt((m[7] ?? "").padEnd(9, "0"));
}

/** An answer's time, in the one form SPEC.md allows: RFC 3339 in UTC with
 * whole seconds and a Z, 20 characters. */
export function parseAnswerTime(s: unknown): bigint | null {
  if (typeof s !== "string" || s.length !== 20 || !s.endsWith("Z") || s.includes(".")) {
    return null;
  }
  return parseRfc3339(s);
}

const URL_B64 = /^[A-Za-z0-9_-]*$/;

/** Decode base64url without padding (RFC 4648 section 5), or return null
 * for any other form: padding, line breaks, the standard alphabet, or bits
 * left over in the last character. */
export function urlB64Decode(s: string): Uint8Array | null {
  if (!URL_B64.test(s) || s.length % 4 === 1) {
    return null;
  }
  const raw = Buffer.from(s, "base64url");
  return raw.toString("base64url") === s ? new Uint8Array(raw) : null;
}

/** Read exactly n length-prefixed strings that fill b, or null. */
export function getStrs(b: Uint8Array, n: number): Uint8Array[] | null {
  const buf = Buffer.from(b);
  const out: Uint8Array[] = [];
  let pos = 0;
  for (let i = 0; i < n; i++) {
    if (buf.length - pos < 4) {
      return null;
    }
    const size = buf.readUInt32BE(pos);
    pos += 4;
    if (size > buf.length - pos) {
      return null;
    }
    out.push(buf.subarray(pos, pos + size));
    pos += size;
  }
  return pos === buf.length ? out : null;
}

/** The text of b if it is UTF-8, or null. */
export function utf8(b: Uint8Array): string | null {
  const s = Buffer.from(b).toString("utf8");
  return Buffer.from(s, "utf8").equals(b) ? s : null;
}
