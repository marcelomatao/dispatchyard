"""Every case of the shared lease fixtures, through with_lease."""

import json
import pathlib
import threading
import time
import unittest

from fakebroker import FakeBroker, tool_result
from test_client import client
from dispatchyard import LeaseQueued, ToolError
from dispatchyard._subscribe import META_AFTER, META_POSITION

PATH = pathlib.Path(__file__).resolve().parents[1] / "../../testdata/clients/leases.json"


def load_cases(key="cases") -> list:
    with open(PATH, encoding="utf-8") as f:
        cases = json.load(f).get(key)
    if not cases:
        raise AssertionError(f"the lease fixtures file has no {key}")
    return cases


def answer(call):
    if call.get("error"):
        return {"content": [{"type": "text", "text": call["error"]}], "isError": True}
    return tool_result(call["result"])


class StepFailed(Exception):
    pass


class Fixtures(unittest.TestCase):
    def test_lease_cases(self):
        for case in load_cases():
            with self.subTest(case["name"]):
                b = FakeBroker(lambda tool, args, meta, notify, case=case: answer(case[tool]))
                c = client(b)
                ran = []
                err = StepFailed("the step failed")

                def step(lease, case=case, ran=ran, err=err):
                    ran.append(lease)
                    if case["step"] in ("fails", "throws"):
                        raise err
                    return "done"

                try:
                    got, raised = c.with_lease("ses_1", "test", "r", "make check", step), None
                except Exception as e:  # the fixtures say which, below
                    got, raised = None, e
                self.assertEqual(bool(ran), case["step_runs"])
                requests = [a for t, a in b.calls if t == "request_lease"]
                releases = [a["lease_id"] for t, a in b.calls if t == "release"]
                self.assertEqual(requests, [{"session_id": "ses_1", "kind": "test", "repo": "r",
                                             "command": "make check", "output_version": "v3"}])
                self.assertEqual(releases, [case["released"]] if case["released"] else [])
                result = case["result"]
                if result == "ok":
                    self.assertIsNone(raised)
                    self.assertEqual(got, "done")
                elif result == "step_error":
                    self.assertIs(raised, err)
                elif result == "queued":
                    self.assertIsInstance(raised, LeaseQueued)
                    self.assertEqual(raised.reason, case["reason"])
                elif result in ("request_error", "release_error"):
                    self.assertIsInstance(raised, ToolError)
                    self.assertEqual(raised.tool, {"request_error": "request_lease",
                                                   "release_error": "release"}[result])
                else:
                    self.fail(f"unknown result {result!r}")
                c.close()


class WaitBroker(FakeBroker):
    """The fixtures' fake broker for a helper given a wait: a log of
    events, as testdata/clients/README.md describes it."""

    def __init__(self, case):
        super().__init__(self.serve)
        self.case, self.log, self.mu = case, [], threading.Lock()

    def add(self, e):
        with self.mu:
            self.log.append(dict(e, position=len(self.log) + 1, id=f"ev{len(self.log) + 1}",
                                 time="2026-12-23T10:00:00Z", actor="broker"))

    def serve(self, tool, args, meta, notify):
        if tool == "heartbeat":
            self.add({"kind": "agent", "type": "dev.dispatchyard.agent.heartbeat", "subject": args["session_id"],
                      "data": {"session_id": args["session_id"]}})
            return tool_result({"session_id": args["session_id"], "stale_at": "2026-12-23T10:01:00Z"})
        if tool == "request_lease":
            for e in self.case["events"]:
                self.add(e)
            return answer(self.case["request_lease"])
        if tool == "release":
            return answer(self.case["release"])
        assert tool == "subscribe", tool
        with self.mu:
            after = meta.get(META_AFTER, len(self.log))
            sent = [e for e in self.log if e["position"] > after and e["kind"] in args["kinds"]]
            last = len(self.log)
        for e in sent:
            notify({"jsonrpc": "2.0", "method": "notifications/progress", "params": {
                "progressToken": meta["progressToken"], "progress": e["position"], "message": json.dumps(e)}})
        res = tool_result({"subscription_id": "sub_1"})
        res["_meta"] = {META_POSITION: last}
        return res


class Wait(unittest.TestCase):
    def test_wait_cases(self):
        for case in load_cases("wait_cases"):
            with self.subTest(case["name"]):
                b = WaitBroker(case)
                c = client(b)
                c._sleep = lambda s: time.sleep(0.01)  # the subscription's pause between empty calls
                ran = []
                try:
                    got, raised = c.with_lease("ses_1", "test", "r", "make check", ran.append,
                                               wait=case["wait_ms"] / 1000), None
                except Exception as e:  # the fixtures say which, below
                    got, raised = None, e
                self.assertEqual(bool(ran), case["step_runs"])
                if ran:
                    self.assertEqual(ran[0].state, "granted")
                    self.assertEqual(ran[0].start_token, case["request_lease"]["result"].get("start_token", ""))
                releases = [a["lease_id"] for t, a in b.calls if t == "release"]
                self.assertEqual(releases, [case["released"]] if case["released"] else [])
                self.assertIn("heartbeat", [t for t, _ in b.calls])
                if case["result"] == "ok":
                    self.assertIsNone(raised)
                else:
                    self.assertIsInstance(raised, LeaseQueued)
                    self.assertEqual(raised.reason, case["reason"])
                c.close()

    def test_a_refused_heartbeat_gives_the_lease_up_at_once(self):
        def handler(tool, args, meta, notify):
            if tool == "heartbeat":
                return {"content": [{"type": "text", "text": "no such session"}], "isError": True}
            if tool == "subscribe":
                res = tool_result({"subscription_id": "sub_1"})
                res["_meta"] = {META_POSITION: 0}
                return res
            return tool_result({"lease_id": "lse_1", "state": "queued" if tool == "request_lease" else "released",
                                "reason": "every machine is tight"})
        b = FakeBroker(handler)
        c = client(b)
        c._sleep = lambda s: time.sleep(0.01)
        start = time.monotonic()
        with self.assertRaises(LeaseQueued):
            c.with_lease("ses_1", "test", "r", "make check", lambda lease: None, wait=30)
        self.assertLess(time.monotonic() - start, 5)
        self.assertEqual([a["lease_id"] for t, a in b.calls if t == "release"], ["lse_1"])
        c.close()


class Context(unittest.TestCase):
    def test_the_with_block_holds_the_lease(self):
        def handler(tool, args, meta, notify):
            return tool_result({"lease_id": "lse_1", "state": "granted" if tool == "request_lease" else "released"})
        b = FakeBroker(handler)
        c = client(b)
        with c.lease("ses_1", "build", "r", "make", estimate={"memory_bytes": 1024}) as held:
            self.assertEqual(held.lease_id, "lse_1")
            self.assertEqual([t for t, _ in b.calls], ["request_lease"])
        self.assertEqual(b.calls[0][1]["estimate"], {"memory_bytes": 1024})
        self.assertEqual([t for t, _ in b.calls], ["request_lease", "release"])
        c.close()


if __name__ == "__main__":
    unittest.main()
