"""subscribe: events in order and each once, resumed after a dropped
connection from the last event delivered."""

import json
import threading
import unittest

import fixtures
from fakebroker import FakeBroker, tool_result
from dispatchyard import Client, ProtocolError, parse_key
from dispatchyard._subscribe import META_AFTER, META_POSITION

KEY = fixtures.load()["keys"][0]


def event(pos, kind):
    return {"subscription_id": "sub_1", "position": pos, "kind": kind, "type": f"dev.dispatchyard.{kind}.x",
            "id": f"ev{pos}", "time": "2026-12-18T10:00:00Z", "actor": "agent:a", "data": {"n": pos}}


class LogBroker(FakeBroker):
    """A log of events; each subscribe call sends those after its after, at
    most per_call of them, as progress notifications, then its position."""

    def __init__(self, log, per_call=2):
        super().__init__(self.serve)
        self.log, self.per_call, self.metas = log, per_call, []
        self.bad_progress = False

    def serve(self, tool, args, meta, notify):
        assert tool == "subscribe", tool
        self.metas.append(dict(meta))
        after = meta.get(META_AFTER, 0)
        sent = [e for e in self.log if e["position"] > after][:self.per_call]
        for e in sent:
            progress = e["position"] + (1 if self.bad_progress else 0)
            notify({"jsonrpc": "2.0", "method": "notifications/progress", "params": {
                "progressToken": meta["progressToken"], "progress": progress, "message": json.dumps(e)}})
        res = tool_result({"subscription_id": "sub_1"})
        res["_meta"] = {META_POSITION: sent[-1]["position"] if sent else after}
        return res


def client(broker):
    c = Client(broker, [parse_key(KEY["id"], KEY["public_key"])])
    c._sleep = lambda s: None
    return c.connect()


def collect(c, kinds, until, **kw):
    got, stop = [], threading.Event()

    def fn(e):
        got.append(e)
        if len(got) >= until:
            stop.set()
    c.subscribe(kinds, fn, stop=stop, **kw)
    return got


LOG = [event(1, "agent"), event(2, "blocker"), event(3, "answer"), event(4, "blocker"), event(5, "answer")]


class Subscribe(unittest.TestCase):
    def test_in_order_of_its_kinds_resuming_where_each_call_read_up_to(self):
        b = LogBroker(LOG)
        got = collect(client(b), ["blocker", "answer"], until=4, after=0)
        self.assertEqual([e.position for e in got], [2, 3, 4, 5])
        self.assertEqual(got[0].data, {"n": 2})
        self.assertEqual([m.get(META_AFTER) for m in b.metas[:3]], [0, 2, 4])
        self.assertTrue(all(m["progressToken"] for m in b.metas))

    def test_resumes_after_the_last_event_delivered_when_the_connection_drops(self):
        b = LogBroker(LOG, per_call=3)
        b.drops = ["after"]  # the first call's events arrive, its result is lost
        got = collect(client(b), ["agent", "blocker", "answer"], until=5, after=0)
        self.assertEqual([e.position for e in got], [1, 2, 3, 4, 5])
        self.assertEqual(b.metas[1][META_AFTER], 3)
        self.assertNotEqual(b.metas[0]["progressToken"], b.metas[1]["progressToken"])
        self.assertEqual(b.dials, 2)

    def test_without_after_it_starts_at_the_end(self):
        b = LogBroker(LOG)
        collect(client(b), ["agent"], until=1)
        self.assertNotIn(META_AFTER, b.metas[0])

    def test_an_event_whose_position_is_not_its_progress(self):
        b = LogBroker(LOG)
        b.bad_progress = True
        with self.assertRaises(ProtocolError):
            collect(client(b), ["agent"], until=1, after=0)

    def test_fn_raising_stops_it(self):
        def fn(e):
            raise KeyError("stop here")
        with self.assertRaises(KeyError):
            client(LogBroker(LOG)).subscribe(["agent"], fn, after=0)

    def test_needs_kinds_and_a_function(self):
        c = client(LogBroker(LOG))
        for kinds, fn in (([], print), (["lease"], print), (["agent"], None)):
            with self.subTest(kinds=kinds), self.assertRaises(ValueError):
                c.subscribe(kinds, fn)


if __name__ == "__main__":
    unittest.main()
