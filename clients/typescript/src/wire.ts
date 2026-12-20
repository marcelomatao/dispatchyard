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
