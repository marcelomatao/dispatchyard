"""An agent's connection to a broker over MCP, which checks every answer
before handing it to the agent."""

import threading
import time
from dataclasses import dataclass

from . import _mcp
from .errors import (
    ClientClosed, ConnectionLost, DispatchyardError, ProtocolError, RPCError, ToolError, TransportError,
)
from .verify import Key, Keys


@dataclass(frozen=True)
class Backoff:
    """How reconnecting is paced after a dropped connection: the first wait
    is initial seconds, each next one doubles, up to most, until a
    connection opens or the client is closed."""

    initial: float = 0.1
    most: float = 10.0


@dataclass(frozen=True)
class Session:
    """An agent's session with the broker."""

    session_id: str
    heartbeat_seconds: int  # how often to call heartbeat
    stale_at: str  # when the session is marked stale unless a heartbeat comes


@dataclass(frozen=True)
class Heartbeat:
    session_id: str
    stale_at: str


@dataclass(frozen=True)
class AnswerResult:
    """The broker's decision on a manager agent's answer."""

    blocker_id: str
    accepted: bool


class Client:
    """An agent's connection to a broker, safe for use from several threads.

    endpoint is where the broker is: stdio, socket or https. trusted_keys
    are the broker's answer-signing keys the agent trusts, pinned in its
    configuration; at least one is required, and an answer signed by any
    other key is refused. clock is the agent's clock, which answers are
    checked against, returning nanoseconds since the epoch or an aware
    datetime (default time.time_ns).
    """

    def __init__(self, endpoint, trusted_keys: list[Key], *, clock=None, backoff: Backoff | None = None,
                 version: str = ""):
        if endpoint is None:
            raise ValueError("dispatchyard: no endpoint: give stdio, socket or https")
        if not trusted_keys:
            raise ValueError("dispatchyard: no broker key is trusted: give trusted_keys")
        self._keys = Keys(trusted_keys)
        self._endpoint = endpoint
        self._clock = clock or time.time_ns
        self._backoff = backoff or Backoff()
        self._version = version
        self._mu = threading.Lock()  # held while connecting, so one caller reconnects
        self._conn = None
        self._closed = threading.Event()
        self._notify = None  # set by subscribe's progress router
        self._sleep = self._closed.wait  # waits, or returns early once closed; tests replace it

    def connect(self) -> "Client":
        """Open the first connection, raising its error if it fails."""
        with self._mu:
            if self._conn is None:
                self._conn = self._dial()
        return self

    def close(self) -> None:
        """End the client's session with the broker. A reconnect under way
        stops."""
        self._closed.set()
        with self._mu:
            conn, self._conn = self._conn, None
        if conn is not None:
            conn.close()

    def __enter__(self):
        return self.connect()

    def __exit__(self, *exc):
        self.close()

    def _dial(self):
        conn = self._endpoint.open(self._on_notification)
        try:
            _mcp.initialize(conn, self._version)
        except BaseException:
            conn.close()
            raise
        return conn

    def _on_notification(self, m: dict) -> None:
        if self._notify is not None:
            self._notify(m)

    def _session(self):
        """The open connection, reconnecting with backoff when the last one
        dropped."""
        with self._mu:
            wait = self._backoff.initial
            while self._conn is None:
                if self._closed.is_set():
                    raise ClientClosed("dispatchyard: the client is closed")
                try:
                    self._conn = self._dial()
                except (TransportError, OSError):
                    self._sleep(wait)
                    wait = min(2 * wait, self._backoff.most)
            if self._closed.is_set():
                raise ClientClosed("dispatchyard: the client is closed")
            return self._conn

    def _drop(self, conn) -> None:
        """Forget conn after it failed, so the next call reconnects."""
        with self._mu:
            if self._conn is conn:
                self._conn = None
        conn.close()

    def _call(self, tool: str, args: dict, repeat: bool, meta: dict | None = None) -> dict:
        """Call tool and return its structured result. When the connection
        drops, a call that is safe to repeat is made again on a new one; any
        other raises ConnectionLost."""
        params = {"name": tool, "arguments": args}
        if meta:
            params["_meta"] = meta
        while True:
            conn = self._session()
            try:
                res = conn.request("tools/call", params)
            except RPCError as e:
                raise ToolError(tool, e.message) from None
            except TransportError as e:
                self._drop(conn)
                if self._closed.is_set():
                    raise ClientClosed("dispatchyard: the client is closed") from e
                if not repeat:
                    raise ConnectionLost(f"dispatchyard: {tool}: the connection dropped before the result "
                                         "came; the broker may or may not have acted on the call") from e
                continue
            return _decode(tool, res)

    def register(self, label: str | None = None) -> Session:
        """Start a session. It is not made again after a dropped connection,
        which raises ConnectionLost: calling again starts another session."""
        out = self._call("register", {"label": label} if label else {}, repeat=False)
        try:
            return Session(_s(out, "session_id"), _i(out, "heartbeat_seconds"), _s(out, "stale_at"))
        except DispatchyardError as e:
            raise ProtocolError(f"dispatchyard: register: {e}") from None

    def heartbeat(self, session_id: str, doing: str | None = None) -> Heartbeat:
        """Tell the broker the session is alive; doing says what the agent is
        doing, in a few words. It is made again after a dropped connection."""
        args = {"session_id": session_id}
        if doing:
            args["doing"] = doing
        out = self._call("heartbeat", args, repeat=True)
        return Heartbeat(_s(out, "session_id"), _s(out, "stale_at"))

    def answer(self, blocker_id: str, reason: str, *, option: str | None = None,
               text: str | None = None) -> AnswerResult:
        """Answer a blocker as a manager agent, within the level and scope an
        admin delegated to it. It is not made again after a dropped
        connection, which raises ConnectionLost."""
        args = {"blocker_id": blocker_id, "reason": reason}
        if option:
            args["option"] = option
        if text:
            args["text"] = text
        out = self._call("answer", args, repeat=False)
        accepted = out.get("accepted")
        if not isinstance(accepted, bool):
            raise ProtocolError("dispatchyard: answer: the result has no accepted")
        return AnswerResult(_s(out, "blocker_id"), accepted)


def _decode(tool: str, res) -> dict:
    """The structured result of a tools/call result, or the tool's refusal."""
    if not isinstance(res, dict):
        raise ProtocolError(f"dispatchyard: {tool}: the result is not an object")
    if res.get("isError") is True:
        content = res.get("content") if isinstance(res.get("content"), list) else []
        msg = " ".join(c["text"] for c in content
                       if isinstance(c, dict) and c.get("type") == "text" and isinstance(c.get("text"), str))
        raise ToolError(tool, msg)
    out = res.get("structuredContent")
    if not isinstance(out, dict):
        raise ProtocolError(f"dispatchyard: {tool}: the result has no structured content")
    return out


def _s(out: dict, field: str) -> str:
    v = out.get(field)
    if not isinstance(v, str) or not v:
        raise ProtocolError(f"dispatchyard: the result has no {field}")
    return v


def _i(out: dict, field: str) -> int:
    v = out.get(field)
    if not isinstance(v, int) or isinstance(v, bool):
        raise ProtocolError(f"dispatchyard: the result has no {field}")
    return v
