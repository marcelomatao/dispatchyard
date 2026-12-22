// The parts of Node's built-in modules and globals this client uses, typed
// here because the only approved dependency is TypeScript itself (no
// @types/node). Keep each declaration to what the code calls.

declare class Buffer extends Uint8Array {
  static from(data: string, encoding: "base64" | "base64url" | "utf8" | "hex" | "latin1"): Buffer;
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
  throwIfAborted(): void;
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

interface NodeEmitter {
  on(event: string, listener: (...args: any[]) => void): this;
  once(event: string, listener: (...args: any[]) => void): this;
}

declare module "node:child_process" {
  interface Writable extends NodeEmitter {
    write(chunk: string, callback?: (err?: Error | null) => void): boolean;
    end(): void;
    readonly destroyed: boolean;
  }
  interface ChildProcess extends NodeEmitter {
    readonly stdin: Writable;
    readonly stdout: NodeEmitter;
    readonly exitCode: number | null;
    kill(signal?: string): boolean;
  }
  function spawn(command: string, args: readonly string[],
    options: { stdio: ["pipe", "pipe", "ignore" | "inherit" | "pipe"] }): ChildProcess;
  function execFile(file: string, args: readonly string[], options: { timeout: number; encoding: "utf8" },
    callback: (err: Error | null, stdout: string, stderr: string) => void): unknown;
}

interface NodeIncomingMessage extends NodeEmitter {
  readonly statusCode?: number;
  readonly headers: Record<string, string | string[] | undefined>;
  destroy(): void;
  resume(): void;
}
interface NodeClientRequest extends NodeEmitter {
  end(body?: string): void;
  destroy(err?: unknown): void;
}
interface NodeRequestOptions {
  method: string;
  headers: Record<string, string | number>;
  socketPath?: string;
  path?: string;
  ca?: string | string[];
  timeout?: number;
}
declare module "node:http" {
  function request(options: NodeRequestOptions, cb: (res: NodeIncomingMessage) => void): NodeClientRequest;
}
declare module "node:https" {
  function request(url: string, options: NodeRequestOptions, cb: (res: NodeIncomingMessage) => void): NodeClientRequest;
}

declare class URL {
  constructor(url: string, base?: string | URL);
  readonly protocol: string;
  readonly hostname: string;
  readonly username: string;
  readonly password: string;
  readonly pathname: string;
}
