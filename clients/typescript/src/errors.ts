// The errors of the Dispatchyard client. A refused answer, or a broker's
// copy of a blocker that is refused, is an AnswerRefused whose verdict is
// one of the names below: the verdicts of the shared client fixtures
// (testdata/clients/answers.json), in the order the checks look for them.

export const VERDICTS = [
  "malformed", // not in the exact form SPEC.md describes
  "unknown_key", // signed by a key the agent does not trust
  "other_blocker", // the answer is to another blocker or customer
  "changed_blocker", // not the content answered or raised
  "bad_signature", // the signature does not verify
  "not_allowed", // the answerer may not answer the blocker's level
  "invalid", // the answer breaks a rule the broker signs by
  "not_yet_valid", // given more than a minute after the agent's clock
  "expired", // the agent's clock is at or after the expiry
] as const;

export type Verdict = (typeof VERDICTS)[number];

/** The base of every error the client throws. */
export class DispatchyardError extends Error {
  override name = "DispatchyardError";
}

/** An answer, or a broker's copy of a blocker, that failed a check. verdict
 * names the check; detail names fields, never their text. */
export class AnswerRefused extends DispatchyardError {
  override name = "AnswerRefused";
  readonly verdict: Verdict;
  readonly detail: string;
  /** The blocker raiseBlocker raised, when its copy was refused. */
  blocker?: unknown;

  constructor(verdict: Verdict, detail = "") {
    super("dispatchyard: answer refused: " + verdict + (detail ? ": " + detail : ""));
    this.verdict = verdict;
    this.detail = detail;
  }
}

/** A key the agent is told to trust that is not an Ed25519 public key under
 * its own id. */
export class BadKey extends DispatchyardError {
  override name = "BadKey";
}

/** A call that is not safe to make twice (register, raise_blocker, answer)
 * whose connection dropped before its result came: the broker may or may
 * not have acted on it. The client reconnects for the next call. */
export class ConnectionLost extends DispatchyardError {
  override name = "ConnectionLost";
}

/** A call on a closed client. */
export class ClientClosed extends DispatchyardError {
  override name = "ClientClosed";
}

/** The blocker's deadline passed with no answer. */
export class BlockerExpired extends DispatchyardError {
  override name = "BlockerExpired";
}

/** The broker had no room for a step: its lease was given up, or released
 * while it waited (released), and the step did not run. */
export class LeaseQueued extends DispatchyardError {
  override name = "LeaseQueued";
  readonly leaseId: string;
  readonly reason: string;
  /** Whether the lease was released while it waited, rather than given up. */
  readonly released: boolean;
  constructor(leaseId: string, reason: string, opts: { released?: boolean } = {}) {
    super(opts.released
      ? `dispatchyard: lease ${leaseId} was released while queued (${reason}); the step did not run`
      : `dispatchyard: lease ${leaseId} was queued (${reason}) and given up; the step did not run`);
    this.leaseId = leaseId;
    this.reason = reason;
    this.released = opts.released ?? false;
  }
}

/** A message or result that is not what MCP or the tool's schema says. */
export class ProtocolError extends DispatchyardError {
  override name = "ProtocolError";
}

/** The broker's refusal of a tool call: it was reached and said no, and
 * calling again the same way will not help. */
export class ToolError extends DispatchyardError {
  override name = "ToolError";
  readonly tool: string;
  readonly reason: string;
  constructor(tool: string, reason: string) {
    super(`dispatchyard: ${tool}: ${reason}`);
    this.tool = tool;
    this.reason = reason;
  }
}

/** A connection that failed or dropped. Transports throw it; the client
 * reconnects, and turns it into ConnectionLost for a call it may not
 * repeat. */
export class TransportError extends DispatchyardError {
  override name = "TransportError";
}

/** A JSON-RPC error response. */
export class RPCError extends DispatchyardError {
  override name = "RPCError";
  readonly code: number;
  readonly reason: string;
  constructor(code: number, reason: string) {
    super(`dispatchyard: JSON-RPC error ${code}: ${reason}`);
    this.code = code;
    this.reason = reason;
  }
}
