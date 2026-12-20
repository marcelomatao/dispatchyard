"""The client's calls and how each behaves when the connection drops."""

import unittest

import fixtures
from fakebroker import FakeBroker, tool_result
from dispatchyard import Client, parse_key
from dispatchyard.client import Backoff
from dispatchyard.errors import ClientClosed, ConnectionLost, ProtocolError, RPCError, ToolError

KEY = fixtures.load()["keys"][0]


def handler(tool, args, meta, notify):
    if tool == "register":
        return tool_result({"session_id": "s1", "heartbeat_seconds": 30, "stale_at": "2026-12-18T10:00:30Z"})
    if tool == "heartbeat":
        return tool_result({"session_id": args["session_id"], "stale_at": "2026-12-18T10:01:00Z"})
    if tool == "answer":
        return tool_result({"blocker_id": args["blocker_id"], "accepted": True})
    if tool == "refused":
        return {"content": [{"type": "text", "text": "no session nope"}], "isError": True}
    raise RPCError(-32602, f"unknown tool {tool!r}")


def client(broker, **kw):
    c = Client(broker, [parse_key(KEY["id"], KEY["public_key"])], **kw)
    c.slept = []
    c._sleep = c.slept.append
    return c.connect()


def heartbeat(c):
    return c._call("heartbeat", {"session_id": "s1"}, repeat=True)


class Calls(unittest.TestCase):
    def test_a_call_returns_the_structured_result(self):
        b = FakeBroker(handler)
        c = client(b)
        self.assertEqual(c._call("heartbeat", {"session_id": "s1"}, repeat=True)["session_id"], "s1")
        self.assertEqual(b.calls, [("heartbeat", {"session_id": "s1"})])

    def test_refusals_are_tool_errors(self):
        c = client(FakeBroker(handler))
        with self.assertRaises(ToolError) as e:
            c._call("refused", {}, repeat=True)
        self.assertEqual(e.exception.message, "no session nope")
        with self.assertRaises(ToolError):
            c._call("nosuch", {}, repeat=True)

    def test_needs_a_key_and_an_endpoint(self):
        with self.assertRaises(ValueError):
            Client(FakeBroker(handler), [])
        with self.assertRaises(ValueError):
            Client(None, [parse_key(KEY["id"], KEY["public_key"])])

    def test_refuses_another_protocol_version(self):
        with self.assertRaises(ProtocolError):
            client(FakeBroker(handler, version="2024-11-05"))

    def test_a_closed_client_refuses_calls(self):
        c = client(FakeBroker(handler))
        c.close()
        with self.assertRaises(ClientClosed):
            c._call("register", {}, repeat=False)


class Reconnecting(unittest.TestCase):
    def test_a_repeatable_call_is_asked_again(self):
        for when in ("before", "after"):
            with self.subTest(when):
                b = FakeBroker(handler)
                c = client(b)
                b.drops = [when]
                self.assertEqual(heartbeat(c)["session_id"], "s1")
                self.assertEqual(b.dials, 2)

    def test_another_call_reports_the_lost_connection(self):
        for when in ("before", "after"):
            with self.subTest(when=when):
                b = FakeBroker(handler)
                c = client(b)
                b.drops = [when]
                with self.assertRaises(ConnectionLost):
                    c._call("register", {}, repeat=False)
                # The next call reconnects.
                self.assertEqual(heartbeat(c)["session_id"], "s1")
                self.assertEqual(b.dials, 2)

    def test_reconnects_with_backoff(self):
        b = FakeBroker(handler)
        c = client(b, backoff=Backoff(initial=0.1, most=0.3))
        b.drops = ["before"]
        b.dial_failures = 4
        self.assertEqual(heartbeat(c)["session_id"], "s1")
        self.assertEqual(c.slept, [0.1, 0.2, 0.3, 0.3])
        self.assertEqual(b.dials, 6)


if __name__ == "__main__":
    unittest.main()
