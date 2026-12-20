// The test runner and the other built-ins the tests use, typed loosely:
// TypeScript is the only approved dependency, so there is no @types/node.
declare module "node:test";
declare module "node:assert/strict";
declare module "node:fs";
declare module "node:path";
declare module "node:url";
declare module "node:os";
declare module "node:http";
declare module "node:https";
declare module "node:net";
declare module "node:child_process";
declare var process: { env: Record<string, string | undefined>; execPath: string; argv: string[] };
interface ImportMeta {
  readonly url: string;
}
declare function structuredClone<T>(value: T): T;
declare class URL {
  constructor(url: string, base?: string | URL);
  readonly pathname: string;
}
