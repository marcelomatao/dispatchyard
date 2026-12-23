"""A lease helper's wait for a queued lease's grant, heard through
subscribe's lease kind (see the shared fixtures' wait_cases, described in
testdata/clients/README.md)."""

import dataclasses
import threading

from .errors import DispatchyardError

LEASE_GRANTED = "dev.dispatchyard.lease.granted"
LEASE_RELEASED = "dev.dispatchyard.lease.released"
MARK_EVERY = 0.5  # seconds between heartbeats until the subscription delivers an event


class GrantWatch:
    """Subscribes to agent and lease events for up to wait seconds, before
    the lease is asked for, so that its grant cannot come before the
    subscription starts. To know that it has started, it sends heartbeats
    for the session, each of which the broker records as an event, until
    the subscription delivers its first event: every event after that one,
    the lease's included, reaches it. If none comes in the wait, or a
    heartbeat fails, the watch stops, and a queued lease is given up at
    once, as with no wait."""

    def __init__(self, client, session_id: str, wait: float):
        self.c = client
        self.deadline = client._now_s() + wait
        self.cond = threading.Condition()
        self.events: list = []
        self.ended = False
        self.stopping = threading.Event()
        self.thread = threading.Thread(target=self._subscribe, daemon=True, name="dispatchyard-grant-watch")
        self.thread.start()
        self._mark(session_id)

    def _subscribe(self) -> None:
        try:
            self.c.subscribe(["agent", "lease"], self._add, stop=self.stopping)
        except Exception:  # the watch ends, and a queued lease is given up
            pass
        finally:
            with self.cond:
                self.ended = True
                self.cond.notify_all()

    def _add(self, e) -> None:
        with self.cond:
            self.events.append(e)
            self.cond.notify_all()

    def _left(self, until: float) -> float:
        return min(until, self.deadline) - self.c._now_s()

    def _mark(self, session_id: str) -> None:
        while True:
            try:
                self.c.heartbeat(session_id)
            except DispatchyardError:
                self.stop()
                return
            mark_at = self.c._now_s() + MARK_EVERY
            with self.cond:
                while not self.events and not self.ended and self._left(mark_at) > 0:
                    self.cond.wait(self._left(mark_at))
                if self.events:
                    return
                done = self.ended or self._left(self.deadline) <= 0
            if done:
                self.stop()
                return

    def until(self, held):
        """held, as it is once an event says it was granted or released;
        unchanged when the watch ends first."""
        seen = 0
        with self.cond:
            while True:
                for e in self.events[seen:]:
                    if e.kind != "lease" or e.subject != held.lease_id:
                        continue
                    if e.type == LEASE_GRANTED:
                        return dataclasses.replace(held, state="granted", reason="")
                    if e.type == LEASE_RELEASED:
                        reason = e.data.get("reason") if isinstance(e.data, dict) else None
                        return dataclasses.replace(held, state="released",
                                                   reason=reason if isinstance(reason, str) else "")
                seen = len(self.events)
                if self.ended or self.stopping.is_set() or self._left(self.deadline) <= 0:
                    return held
                self.cond.wait(self._left(self.deadline))

    def stop(self) -> None:
        """End the subscription and wait for it. It may be called again."""
        self.stopping.set()
        if self.thread is not threading.current_thread():
            self.thread.join()
