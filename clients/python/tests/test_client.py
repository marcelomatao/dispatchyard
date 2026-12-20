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


class Calls(unittest.TestCase):
    def test_register_heartbeat_answer(self):
        b = FakeBroker(handler)
        c = client(b)
        s = c.register("deploy bot")
        self.assertEqual((s.session_id, s.heartbeat_seconds), ("s1", 30))
        self.assertEqual(c.heartbeat("s1", doing="testing").stale_at, "2026-12-18T10:01:00Z")
        self.assertTrue(c.answer("blk_1", "the tests pass", option="yes").accepted)
        self.assertEqual(b.calls, [("register", {"label": "deploy bot"}),
                                   ("heartbeat", {"session_id": "s1", "doing": "testing"}),
                                   ("answer", {"blocker_id": "blk_1", "reason": "the tests pass", "option": "yes"})])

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
            c.register()


class Reconnecting(unittest.TestCase):
    def test_heartbeat_is_asked_again(self):
        for when in ("before", "after"):
            with self.subTest(when):
                b = FakeBroker(handler)
                c = client(b)
                b.drops = [when]
                self.assertEqual(c.heartbeat("s1").session_id, "s1")
                self.assertEqual(b.dials, 2)

    def test_register_and_answer_report_the_lost_connection(self):
        for tool, call in (("register", lambda c: c.register()),
                           ("answer", lambda c: c.answer("blk_1", "why", text="go"))):
            for when in ("before", "after"):
                with self.subTest(tool=tool, when=when):
                    b = FakeBroker(handler)
                    c = client(b)
                    b.drops = [when]
                    with self.assertRaises(ConnectionLost):
                        call(c)
                    # The next call reconnects.
                    self.assertEqual(c.heartbeat("s1").session_id, "s1")
                    self.assertEqual(b.dials, 2)

    def test_reconnects_with_backoff(self):
        b = FakeBroker(handler)
        c = client(b, backoff=Backoff(initial=0.1, most=0.3))
        b.drops = ["before"]
        b.dial_failures = 4
        self.assertEqual(c.heartbeat("s1").session_id, "s1")
        self.assertEqual(c.slept, [0.1, 0.1, 0.2, 0.3, 0.3])
        self.assertEqual(b.dials, 6)

    def test_a_call_that_keeps_failing_backs_off_too(self):
        b = FakeBroker(handler)
        c = client(b, backoff=Backoff(initial=0.1, most=1))
        b.drops = ["before"] * 4
        self.assertEqual(c.heartbeat("s1").session_id, "s1")
        self.assertEqual(c.slept, [0.1, 0.2, 0.4, 0.8])


if __name__ == "__main__":
    unittest.main()
