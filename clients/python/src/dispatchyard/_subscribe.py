"""The subscribe tool: events arrive as progress notifications on the
call's own token, each with its position in the log; the result's _meta
says where the call read up to, and the next call resumes there (see the
broker's internal/transport/mcp/subscribe.go)."""

import json
import queue
import threading
from dataclasses import dataclass

from .errors import ConnectionLost, ProtocolError

KINDS = ("agent", "blocker", "answer", "lease")
META_AFTER = "dev.dispatchyard/after"
META_POSITION = "dev.dispatchyard/position"
MAX_POSITION = 1 << 53
MAX_QUEUED = 10000  # a broker sends at most 100 a call
_EVENT_FIELDS = ("subscription_id", "position", "kind", "type", "id", "subject", "time", "actor", "data")


@dataclass(frozen=True)
class Event:
    """One event of the broker's log, as subscribe delivers it. Nothing in
    it is signed: it is the broker's word, so act on an answer only through
    wait_for_answer, which checks it. position is the event's place in the
    log: pass the last one handled as after to resume after it."""

    subscription_id: str
    position: int
    kind: str
    type: str
    id: str
    subject: str
    time: str
    actor: str
    data: object


class Router:
    """Hands the progress notifications of the client's connections to the
    subscription whose token they carry."""

    def __init__(self):
        self._mu = threading.Lock()
        self._next = 0
        self._queues: dict[str, queue.Queue] = {}

    def open(self) -> tuple[str, queue.Queue]:
        with self._mu:
            self._next += 1
            tok = f"dispatchyard-subscribe-{self._next}"
            q = self._queues[tok] = queue.Queue()
        return tok, q

    def close(self, tok: str) -> None:
        with self._mu:
            self._queues.pop(tok, None)

    def handle(self, m: dict) -> None:
        params = m.get("params")
        if m.get("method") != "notifications/progress" or not isinstance(params, dict):
            return
        with self._mu:
            q = self._queues.get(params.get("progressToken"))
        if q is None:
            return
        if q.qsize() >= MAX_QUEUED:
            q.put(("error", ProtocolError(f"dispatchyard: subscribe: more than {MAX_QUEUED} events at once")))
        else:
            q.put(("event", params))


def _event(params: dict) -> Event:
    try:
        e = json.loads(params.get("message"))
    except (TypeError, ValueError):
        e = None
    pos = e.get("position") if isinstance(e, dict) else None
    if not isinstance(pos, int) or isinstance(pos, bool) or not 0 <= pos <= MAX_POSITION or \
            params.get("progress") != pos or not isinstance(e.get("kind"), str):
        raise ProtocolError("dispatchyard: subscribe: an event that does not decode, or whose position "
                            "is not its progress")
    return Event(**{f: e.get(f, "" if f != "data" else None) for f in _EVENT_FIELDS})


def _position(res: dict, after: int | None) -> int:
    meta = res.get("_meta") if isinstance(res, dict) else None
    pos = meta.get(META_POSITION) if isinstance(meta, dict) else None
    if not isinstance(pos, int) or isinstance(pos, bool) or not 0 <= pos <= MAX_POSITION or \
            (after is not None and pos < after):
        raise ProtocolError("dispatchyard: subscribe: the position read up to is missing or before the last")
    return pos


class Subscription:
    """The state of one subscribe: where the next call starts (after), and
    the position of the last event delivered, or skipped as of another kind
    (seen)."""

    def __init__(self, client, kinds, fn, after, stop):
        self.c, self.kinds, self.fn, self.stop = client, list(kinds), fn, stop
        self.after = self.seen = after

    def run(self) -> None:
        tok, q = self.c._router.open()
        try:
            while not self.stop.is_set():
                start = self.c._now_s()
                try:
                    n = self.round(tok, q)
                except ConnectionLost:
                    self.c._router.close(tok)
                    tok, q = self.c._router.open()
                    self.after, n = self.seen, 0
                if n == 0 and self.c._now_s() - start < 1:
                    self.c._sleep(self.c._backoff.initial)
        finally:
            self.c._router.close(tok)

    def round(self, tok: str, q: queue.Queue) -> int:
        """One subscribe call, delivering its events as they come. Return
        how many it delivered."""
        meta = {"progressToken": tok}
        if self.after is not None:
            meta[META_AFTER] = self.after

        def call():
            try:
                q.put(("done", self.c._call("subscribe", {"kinds": self.kinds}, repeat=False, meta=meta,
                                            full=True)))
            except BaseException as e:  # handed to the subscribing thread
                q.put(("error", e))

        threading.Thread(target=call, daemon=True, name="dispatchyard-subscribe").start()
        n = 0
        while True:
            try:
                what, v = q.get(timeout=0.2)
            except queue.Empty:
                if self.stop.is_set():
                    return n
                continue
            if what == "error":
                raise v
            if what == "done":
                self.after = _position(v, self.after)
                return n
            e = _event(v)
            if self.seen is not None and e.position <= self.seen:
                continue
            self.seen = e.position
            if e.kind in self.kinds:
                n += 1
                self.fn(e)
