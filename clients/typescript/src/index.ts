// Dispatchyard's TypeScript client, which checks every answer for an agent.
export { AnswerRefused, BadKey, DispatchyardError, VERDICTS, type Verdict } from "./errors.ts";
export { checkBlocker, keyId, Keys, parseKey, type BlockerCopy, type Key } from "./verify.ts";
