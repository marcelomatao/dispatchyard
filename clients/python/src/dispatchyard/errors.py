"""The errors of the Dispatchyard client.

A refused answer, or a broker's copy of a blocker that is refused, is an
AnswerRefused whose verdict is one of the names below: the verdicts of the
shared client fixtures (testdata/clients/answers.json), in the order the
checks look for them.
"""

MALFORMED = "malformed"  # not in the exact form SPEC.md describes
UNKNOWN_KEY = "unknown_key"  # signed by a key the agent does not trust
OTHER_BLOCKER = "other_blocker"  # the answer is to another blocker or customer
CHANGED_BLOCKER = "changed_blocker"  # not the content answered or raised
BAD_SIGNATURE = "bad_signature"  # the signature does not verify
NOT_ALLOWED = "not_allowed"  # the answerer may not answer the blocker's level
INVALID = "invalid"  # the answer breaks a rule the broker signs by
NOT_YET_VALID = "not_yet_valid"  # given more than a minute after the agent's clock
EXPIRED = "expired"  # the agent's clock is at or after the expiry

VERDICTS = (
    MALFORMED, UNKNOWN_KEY, OTHER_BLOCKER, CHANGED_BLOCKER, BAD_SIGNATURE,
    NOT_ALLOWED, INVALID, NOT_YET_VALID, EXPIRED,
)


class DispatchyardError(Exception):
    """The base of every error the client raises."""


class AnswerRefused(DispatchyardError):
    """An answer, or a broker's copy of a blocker, that failed a check.

    verdict names the check; detail names fields, never their text.
    """

    def __init__(self, verdict: str, detail: str = ""):
        self.verdict = verdict
        self.detail = detail
        msg = "dispatchyard: answer refused: " + verdict
        super().__init__(msg + ": " + detail if detail else msg)


class BadKey(DispatchyardError, ValueError):
    """A key the agent is told to trust that is not an Ed25519 public key
    under its own id."""
