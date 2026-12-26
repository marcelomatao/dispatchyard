"""An agent's connection to a broker over MCP, which checks every answer
before handing it to the agent."""

import contextlib
import datetime
import threading
import time
from dataclasses import dataclass, field

from . import _change, _grantwatch, _mcp, _subscribe, _wire
from .errors import (
    AnswerRefused, BlockerExpired, ClientClosed, ConnectionLost, DispatchyardError, LeaseQueued, ProtocolError,
    RPCError, ToolError, TransportError,
)
from .verify import Key, Keys, Verified, check_answer, check_blocker, check_raised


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
class Lease:
    """A lease as the broker holds it. state is requested, queued, granted,
    running, released or taken_back; reason is why it waits, was taken back
    or was released. start_token is the lease's start token, which
    request_lease gives once: a step on a node agent's machine starts only
    with it, in DISPATCHYARD_START_TOKEN for dispatchyard exec. Keep it
    secret."""

    lease_id: str
    state: str
    reason: str = ""
    start_token: str = field(default="", repr=False)


@dataclass(frozen=True)
class AnswerResult:
    """The broker's decision on a manager agent's answer."""

    blocker_id: str
    accepted: bool


@dataclass(frozen=True)
class Evidence:
    """One thing the agent saw that its question rests on. seen_at is an
    aware datetime or an RFC 3339 string, kept as given to the
    nanosecond."""

    seen_at: datetime.datetime | str
    text: str
    source: str | None = None


@dataclass
class Blocker:
    """A blocker the agent raised: its id, what it raised (the arguments of
    raise_blocker, without the session and deadline), and the broker's copy
    of it, checked against what was raised. Every answer is checked against
    that copy. It is plain data: an agent that keeps it can wait for the
    answer again after a restart."""

    id: str
    raised: dict
    copy: dict | None = field(default=None)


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
        self._router = _subscribe.Router()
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
        self._router.handle(m)

    def _now_s(self) -> float:
        return time.monotonic()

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

    def _call(self, tool: str, args: dict, repeat: bool, meta: dict | None = None, full: bool = False) -> dict:
        """Call tool and return its structured result, or with full the
        whole result once it is checked. When the connection
        drops, a call that is safe to repeat is made again on a new one; any
        other raises ConnectionLost."""
        params = {"name": tool, "arguments": args}
        if meta:
            params["_meta"] = meta
        wait = None
        while True:
            if wait is not None:
                # A call that keeps failing on fresh connections, such as one
                # behind a broker answering 503, is not asked again at once.
                self._sleep(wait)
                wait = min(2 * wait, self._backoff.most)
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
                wait = wait or self._backoff.initial
                continue
            out = _decode(tool, res)
            return res if full else out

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

    def request_lease(self, session_id: str, kind: str, repo: str, command: str, *,
                      estimate: dict | None = None) -> Lease:
        """Ask for room for one step: its kind (build, test, render or
        model_call), repository and command, and, if known, what it needs
        (memory_bytes, disk_bytes, cpu_millis, tokens). It is not made again
        after a dropped connection, which raises ConnectionLost: calling
        again asks for a second lease. It asks for output version 3, which
        gives the lease's start token, so it needs a broker that has it."""
        args = {"session_id": session_id, "kind": kind, "repo": repo, "command": command, "output_version": "v3"}
        if estimate:
            args["estimate"] = estimate
        return _lease("request_lease", self._call("request_lease", args, repeat=False))

    def release(self, lease_id: str, *, used: dict | None = None, change: dict | None = None) -> Lease:
        """Hand back a lease's room, with what its step used and the size of
        the change it made (commits, lines_added, lines_removed, files), as
        far as the agent knows them. It is not made again after a dropped
        connection, which raises ConnectionLost."""
        args: dict = {"lease_id": lease_id}
        if used:
            args["used"] = used
        if change:
            args["change"] = change
        return _lease("release", self._call("release", args, repeat=False))

    @contextlib.contextmanager
    def lease(self, session_id: str, kind: str, repo: str, command: str, *, estimate: dict | None = None,
              repo_dir: str | None = None, wait: float | None = None):
        """Hold a lease for the length of a with block, and always release
        it, however the block ends. When the broker queues the lease, it is
        given up and LeaseQueued is raised before the block runs, unless
        wait gives it that many seconds: the block then runs once the lease
        is granted, heard through subscribe. When the wait ends first, the
        lease is given up; when its owner releases it meanwhile, nothing
        more is released; either way LeaseQueued is raised. Waiting needs a
        broker whose subscribe has the lease kind (version 2), and the
        socket or https endpoint. An
        exception from the block is raised as it is, even if the release
        fails too; otherwise a failed release is raised. With repo_dir, the
        step's working copy, the release carries the size of the change made
        by the commits under the lease, read from git, each count git cannot
        give left out."""
        watch = _grantwatch.GrantWatch(self, session_id, wait) if wait is not None and wait > 0 else None
        try:
            held = self.request_lease(session_id, kind, repo, command, estimate=estimate)
            if held.state not in ("granted", "running") and watch is not None:
                held = watch.until(held)
        finally:
            if watch is not None:
                watch.stop()
        if held.state == "released":
            raise LeaseQueued(held.lease_id, held.reason, released=True)
        if held.state not in ("granted", "running"):
            with contextlib.suppress(DispatchyardError):
                self.release(held.lease_id)
            raise LeaseQueued(held.lease_id, held.reason)
        base = _change.head(repo_dir) if repo_dir else ""
        try:
            yield held
        except BaseException:
            with contextlib.suppress(DispatchyardError):
                self.release(held.lease_id, change=_change.change_since(repo_dir, base) if repo_dir else None)
            raise
        self.release(held.lease_id, change=_change.change_since(repo_dir, base) if repo_dir else None)

    def with_lease(self, session_id: str, kind: str, repo: str, command: str, step, *,
                   estimate: dict | None = None, repo_dir: str | None = None, wait: float | None = None):
        """Run step(lease) under a lease, as lease does, and return what it
        returns."""
        with self.lease(session_id, kind, repo, command, estimate=estimate, repo_dir=repo_dir,
                        wait=wait) as held:
            return step(held)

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


    def raise_blocker(self, session_id: str, question: str, holds_up: str, level: str, *,
                      options: list[str] | None = None, evidence: list[Evidence] | None = None,
                      deadline: datetime.datetime | str | None = None,
                      kind: str | None = None, repo: str | None = None) -> Blocker:
        """Raise a blocker, then read the broker's copy of it and check that
        the copy is what was raised (AnswerRefused otherwise, whose blocker
        attribute still holds the id). It is not made again after a dropped
        connection, which raises ConnectionLost: calling again raises
        another blocker. kind is a short name for this kind of question, in
        lower-case letters, digits and -, and repo the repository it is
        about, as lease has it: a rule answers only a blocker that has both,
        and they need a broker with version 3 of raise_blocker."""
        raised = {"question": question, "holds_up": holds_up, "level": level}
        if options:
            raised["options"] = list(options)
        if evidence:
            raised["evidence"] = [_evidence(e) for e in evidence]
        args = dict(raised, session_id=session_id)
        if deadline is not None:
            args["deadline"] = _rfc3339(deadline)
        if kind is not None:
            args["kind"] = kind
        if repo is not None:
            args["repo"] = repo
        b = Blocker(id=_s(self._call("raise_blocker", args, repeat=False), "blocker_id"), raised=raised)
        try:
            self._read_copy(b)
        except AnswerRefused as e:
            e.blocker = b
            raise
        return b

    def wait_for_answer(self, blocker: Blocker, timeout: float | None = None) -> Verified:
        """Wait for the answer to blocker and return it once it has passed
        every check against the blocker's copy: signed by a trusted key, for
        this blocker and the content raised, by an answerer who may answer
        its level, and not expired. An answer that fails a check is never
        returned: AnswerRefused names the check. BlockerExpired means the
        blocker's deadline passed with no answer; TimeoutError that timeout
        seconds passed first. A dropped connection is reconnected and the
        wait asked again: the broker sends the one answer, the same each
        time.

        A Blocker with no copy, such as one kept from before a restart
        without it, has its copy read and checked against what was raised
        first."""
        end = None if timeout is None else time.monotonic() + timeout
        out = self._read_copy(blocker) if blocker.copy is None else {"state": "pending"}
        while True:
            state = out.get("state")
            if state == "answered":
                if not isinstance(out.get("answer"), dict):
                    raise ProtocolError(f"dispatchyard: wait_for_answer {blocker.id}: answered with no answer")
                return check_answer(blocker.id, blocker.copy, out["answer"], self._clock(), self._keys)
            if state == "expired":
                raise BlockerExpired(f"dispatchyard: blocker {blocker.id}: its deadline passed with no answer")
            if state != "pending":
                raise ProtocolError(f"dispatchyard: wait_for_answer {blocker.id}: state {state!r}")
            wait = None
            if end is not None:
                left = end - time.monotonic()
                if left <= 0:
                    raise TimeoutError(f"dispatchyard: no answer to blocker {blocker.id} in {timeout} s")
                wait = max(1, int(left))
            start = time.monotonic()
            out = self._wait(blocker.id, wait)
            # A wait is a long poll; one that comes back pending at once is
            # not asked again at once.
            if out.get("state") == "pending" and time.monotonic() - start < 1:
                self._sleep(self._backoff.initial)

    def _read_copy(self, b: Blocker) -> dict:
        """Read the broker's copy of b, check that it is consistent and what
        was raised, and keep it in b. Return the call's result."""
        if not b.raised.get("question"):
            raise ValueError("dispatchyard: a blocker with no copy needs what was raised to check one")
        out = self._wait(b.id, 1)
        if not isinstance(out.get("blocker"), dict):
            raise ProtocolError(f"dispatchyard: wait_for_answer {b.id}: no copy of the blocker")
        check_blocker(b.id, out["blocker"])
        check_raised(b.raised, out["blocker"])
        b.copy = out["blocker"]
        return out

    def _wait(self, blocker_id: str, timeout_seconds: int | None) -> dict:
        """Call wait_for_answer with version 2's output. It is made again
        after a dropped connection."""
        args = {"blocker_id": blocker_id, "output_version": "v2"}
        if timeout_seconds:
            args["timeout_seconds"] = timeout_seconds
        out = self._call("wait_for_answer", args, repeat=True)
        if out.get("blocker_id") != blocker_id:
            raise ProtocolError(f"dispatchyard: wait_for_answer {blocker_id}: the result is about another blocker")
        return out


    def subscribe(self, kinds: list[str], fn, *, after: int | None = None,
                  stop: threading.Event | None = None) -> None:
        """Call fn with each event of kinds ("agent", "blocker", "answer",
        "lease"; a broker answers lease from version 2), in
        the log's order and each once, until stop is set (then it returns),
        fn raises (which it raises) or the client is closed (ClientClosed).
        It calls subscribe again as each call returns, after the position the
        last one read up to; after a dropped connection it reconnects with
        backoff and resumes after the last event delivered. after is the
        position of the last event the agent handled; None starts with the
        events that come next. The broker's stdio command does not pass
        subscribe's progress notifications on, so subscribe needs the
        socket or https endpoint."""
        if not kinds or any(k not in _subscribe.KINDS for k in kinds):
            raise ValueError("dispatchyard: subscribe needs one or more of the kinds agent, blocker, answer, "
                             "lease")
        if not callable(fn):
            raise ValueError("dispatchyard: subscribe needs a function to call with the events")
        _subscribe.Subscription(self, kinds, fn, after, stop or threading.Event()).run()

def _evidence(e) -> dict:
    if not isinstance(e, Evidence):
        e = Evidence(**e)
    out = {"seen_at": _rfc3339(e.seen_at), "text": e.text}
    if e.source:
        out["source"] = e.source
    return out


def _rfc3339(t) -> str:
    """t as RFC 3339: a string is checked and kept as it is; an aware
    datetime is written in UTC."""
    if isinstance(t, str):
        if _wire.parse_rfc3339(t) is None:
            raise ValueError(f"dispatchyard: {t!r} is not an RFC 3339 time")
        return t
    if isinstance(t, datetime.datetime) and t.tzinfo is not None:
        u = t.astimezone(datetime.timezone.utc)
        s = f"{u.year:04d}-{u.month:02d}-{u.day:02d}T{u.hour:02d}:{u.minute:02d}:{u.second:02d}"
        if u.microsecond:
            s += "." + f"{u.microsecond:06d}".rstrip("0")
        return s + "Z"
    raise TypeError("dispatchyard: a time must be an aware datetime or an RFC 3339 string")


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


def _lease(tool: str, out: dict) -> Lease:
    try:
        reason = out.get("reason", "")
        if not isinstance(reason, str):
            raise ProtocolError("dispatchyard: the result has no reason")
        token = out.get("start_token", "")
        if not isinstance(token, str):
            raise ProtocolError("dispatchyard: the result's start_token is not text")
        return Lease(_s(out, "lease_id"), _s(out, "state"), reason, token)
    except DispatchyardError as e:
        raise ProtocolError(f"dispatchyard: {tool}: {e}") from None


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
