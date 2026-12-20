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
