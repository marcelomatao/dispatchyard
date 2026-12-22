"""An in-memory broker for the client's unit tests: it speaks the client's
connection interface (request, notify, close) and lets a test drop the
connection before or after the broker acts on a call."""

import threading

from dispatchyard.errors import RPCError, TransportError


class FakeBroker:
    """handler(tool, args, meta, notify) returns a tools/call result. Each
    entry of drops is "before" (the call never reached the broker) or
    "after" (it acted, and the result was lost), and is used up by the next
    call; dial_failures fails that many connection attempts."""

    def __init__(self, handler, version="2025-11-25"):
        self.handler = handler
        self.version = version
        self.drops: list[str] = []
        self.dial_failures = 0
        self.dials = 0
        self.calls: list[tuple[str, dict]] = []
        self.name = "the fake broker"
        self.lock = threading.Lock()

    def open(self, on_notification):
        with self.lock:
            self.dials += 1
            if self.dial_failures:
                self.dial_failures -= 1
                raise TransportError("no broker yet")
        return FakeConn(self, on_notification)


def tool_result(structured):
    return {"content": [], "structuredContent": structured}


class FakeConn:
    def __init__(self, broker, on_notification):
        self.broker = broker
        self.on_notification = on_notification
        self.closed = False
        self.initialized = False

    def request(self, method, params):
        if self.closed:
            raise TransportError("closed")
        if method == "initialize":
            return {"protocolVersion": self.broker.version, "capabilities": {"tools": {}},
                    "serverInfo": {"name": "fake", "version": "0"}}
        if method != "tools/call" or not self.initialized:
            raise RPCError(-32601, "not served")
        with self.broker.lock:
            drop = self.broker.drops.pop(0) if self.broker.drops else None
        if drop == "before":
            raise TransportError("dropped")
        tool, args = params["name"], params["arguments"]
        self.broker.calls.append((tool, args))
        res = self.broker.handler(tool, args, params.get("_meta", {}), self.on_notification)
        if drop == "after":
            raise TransportError("dropped")
        return res

    def notify(self, method, params):
        if method == "notifications/initialized":
            self.initialized = True

    def close(self):
        self.closed = True
