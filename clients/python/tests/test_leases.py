"""Every case of the shared lease fixtures, through with_lease."""

import json
import pathlib
import unittest

from fakebroker import FakeBroker, tool_result
from test_client import client
from dispatchyard import LeaseQueued, ToolError

PATH = pathlib.Path(__file__).resolve().parents[1] / "../../testdata/clients/leases.json"


def load_cases() -> list:
    with open(PATH, encoding="utf-8") as f:
        cases = json.load(f).get("cases")
    if not cases:
        raise AssertionError("the lease fixtures file has no cases")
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
                                             "command": "make check"}])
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
