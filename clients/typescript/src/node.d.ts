// The parts of Node's built-in modules and globals this client uses, typed
// here because the only approved dependency is TypeScript itself (no
// @types/node). Keep each declaration to what the code calls.

declare class Buffer extends Uint8Array {
  static from(data: string, encoding: "base64" | "base64url" | "utf8" | "hex"): Buffer;
  static from(data: Uint8Array): Buffer;
  static alloc(size: number): Buffer;
  static concat(list: readonly Uint8Array[]): Buffer;
  static byteLength(s: string, encoding: "utf8"): number;
  toString(encoding?: "base64" | "base64url" | "utf8" | "hex" | "latin1"): string;
  subarray(start?: number, end?: number): Buffer;
  readUInt32BE(offset: number): number;
  writeUInt32BE(value: number, offset: number): number;
  writeBigInt64BE(value: bigint, offset: number): number;
  equals(other: Uint8Array): boolean;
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
  function verify(algorithm: null, data: Uint8Array, key: KeyObject, signature: Uint8Array): boolean;
}

declare function setTimeout(callback: () => void, ms: number): unknown;
declare function clearTimeout(handle: unknown): void;

interface AbortSignal {
  readonly aborted: boolean;
  readonly reason: unknown;
  addEventListener(type: "abort", listener: () => void, options?: { once?: boolean }): void;
  removeEventListener(type: "abort", listener: () => void): void;
}
declare var AbortSignal: {
  timeout(ms: number): AbortSignal;
  any(signals: AbortSignal[]): AbortSignal;
};
declare class AbortController {
  readonly signal: AbortSignal;
  abort(reason?: unknown): void;
}
