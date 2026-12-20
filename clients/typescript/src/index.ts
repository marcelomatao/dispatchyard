// Dispatchyard's TypeScript client, which checks every answer for an agent.
export { AnswerRefused, BadKey, DispatchyardError, VERDICTS, type Verdict } from "./errors.ts";
export {
  checkAnswer, checkBlocker, checkRaised, keyId, Keys, parseKey, type Answerer, type BlockerCopy, type Key, type Raised,
  type Verified,
} from "./verify.ts";
