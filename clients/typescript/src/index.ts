// Dispatchyard's TypeScript client, which checks every answer for an agent.
export { AnswerRefused, BadKey, DispatchyardError, VERDICTS, type Verdict } from "./errors.ts";
export { checkBlocker, checkRaised, keyId, Keys, parseKey, type BlockerCopy, type Key, type Raised } from "./verify.ts";
