// The parts of Node's built-in modules and globals this client uses, typed
// here because the only approved dependency is TypeScript itself (no
// @types/node). Keep each declaration to what the code calls.

declare class Buffer extends Uint8Array {
  static from(data: string, encoding: "base64" | "base64url" | "utf8" | "hex"): Buffer;
  static from(data: Uint8Array): Buffer;
  toString(encoding?: "base64" | "base64url" | "utf8" | "hex" | "latin1"): string;
  subarray(start?: number, end?: number): Buffer;
}

declare module "node:crypto" {
  interface Hash {
    update(data: Uint8Array | string): Hash;
    digest(): Buffer;
  }
  interface KeyObject {
    readonly type: string;
  }
  function createHash(algorithm: "sha256"): Hash;
  function createPublicKey(key: { key: { kty: "OKP"; crv: "Ed25519"; x: string }; format: "jwk" }): KeyObject;
}
