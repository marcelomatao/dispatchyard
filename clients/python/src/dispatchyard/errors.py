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


class ConnectionLost(DispatchyardError):
    """A call that is not safe to make twice (register, raise_blocker,
    answer) whose connection dropped before its result came: the broker
    may or may not have acted on it. The client reconnects for the next
    call."""


class ClientClosed(DispatchyardError):
    """A call on a closed client."""


class BlockerExpired(DispatchyardError):
    """The blocker's deadline passed with no answer."""


class LeaseQueued(DispatchyardError):
    """The broker had no room for a step: its lease was given up, or
    released while it waited (released), and the step did not run."""

    def __init__(self, lease_id: str, reason: str, *, released: bool = False):
        self.lease_id = lease_id
        self.reason = reason
        self.released = released
        if released:
            super().__init__(f"dispatchyard: lease {lease_id} was released while queued ({reason}); "
                             "the step did not run")
        else:
            super().__init__(f"dispatchyard: lease {lease_id} was queued ({reason}) and given up; "
                             "the step did not run")


class ProtocolError(DispatchyardError):
    """A message or result that is not what MCP or the tool's schema says."""


class ToolError(DispatchyardError):
    """The broker's refusal of a tool call: it was reached and said no, and
    calling again the same way will not help."""

    def __init__(self, tool: str, message: str):
        self.tool = tool
        self.message = message
        super().__init__(f"dispatchyard: {tool}: {message}")


class TransportError(DispatchyardError):
    """A connection that failed or dropped. Transports raise it; the client
    reconnects, and turns it into ConnectionLost for a call it may not
    repeat."""


class RPCError(DispatchyardError):
    """A JSON-RPC error response."""

    def __init__(self, code: int, message: str):
        self.code = code
        self.message = message
        super().__init__(f"dispatchyard: JSON-RPC error {code}: {message}")
