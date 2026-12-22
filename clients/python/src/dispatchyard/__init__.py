"""Dispatchyard's Python client: an agent's connection to a broker, which
checks every answer before handing it to the agent."""

from ._subscribe import Event
from .client import AnswerResult, Backoff, Blocker, Client, Evidence, Heartbeat, Lease, Session
from .errors import (
    AnswerRefused, BadKey, BlockerExpired, ClientClosed, ConnectionLost, DispatchyardError, LeaseQueued, ProtocolError,
    ToolError,
)
from .transport_https import https, socket
from .transport_stdio import stdio
from .verify import Key, Keys, Verified, key_id, parse_key

__all__ = [
    "AnswerRefused", "AnswerResult", "Backoff", "BadKey", "Blocker", "BlockerExpired", "Client", "ClientClosed",
    "ConnectionLost", "DispatchyardError", "Event", "Evidence", "Heartbeat", "Key", "Keys", "Lease", "LeaseQueued",
    "ProtocolError", "Session",
    "ToolError", "Verified",
    "https", "key_id", "parse_key", "socket", "stdio",
]
