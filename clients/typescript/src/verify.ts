// Checks of a broker's signed answers, as internal/blocker/answer/SPEC.md
// gives them: a fourth implementation of the spec, beside the broker's, the
// Go SDK's verifier and the Python client's, that imports nothing of any.

import { createHash, createPublicKey, type KeyObject } from "node:crypto";

import { BadKey } from "./errors.ts";
import { stdB64Decode } from "./wire.ts";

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
