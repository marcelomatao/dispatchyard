// Dispatchyard's TypeScript client, which checks every answer for an agent.
export {
  Client, START_TOKEN_ENV, type Amounts, type AnswerResult, type Backoff, type Blocker, type CallOptions, type ClientOptions,
  type Evidence, type Lease, type RaiseBlockerInput, type RequestLeaseInput, type Session,
} from "./client.ts";
export type { Change } from "./change.ts";
export {
  AnswerRefused, BadKey, BlockerExpired, ClientClosed, ConnectionLost, DispatchyardError, LeaseQueued, ProtocolError,
  ToolError, VERDICTS, type Verdict,
} from "./errors.ts";
export type { Connection, Endpoint, Message } from "./mcp.ts";
export type { Event, EventKind } from "./subscribe.ts";
export { https, socket } from "./transport-http.ts";
export { stdio } from "./transport-stdio.ts";
export {
  checkAnswer, checkBlocker, checkRaised, keyId, Keys, parseKey, type Answerer, type BlockerCopy, type Key, type Raised,
  type Verified,
} from "./verify.ts";
