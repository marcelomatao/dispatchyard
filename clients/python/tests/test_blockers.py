"""raise_blocker and wait_for_answer against a broker that serves the shared
fixtures: an agent gets an answer only when every check passes."""

import copy
import datetime
import time
import unittest

import fixtures
from fakebroker import FakeBroker, tool_result
from dispatchyard import AnswerRefused, Blocker, BlockerExpired, Client, ConnectionLost, Evidence, parse_key
from dispatchyard._wire import parse_rfc3339
from dispatchyard.client import _rfc3339

FIXTURES = fixtures.load()
GOOD = FIXTURES["cases"][0]


def keys_of(case):
    return [parse_key(k["id"], k["public_key"]) for k in case["trusted_keys"]]


class Broker(FakeBroker):
    """Serves case: raise_blocker gives its blocker id, and wait_for_answer
    gives the states in self.states, then the answer, with the copy."""

    def __init__(self, case):
        super().__init__(self.serve)
        self.case = copy.deepcopy(case)
        self.states = []
        self.waits = []

    def serve(self, tool, args, meta, notify):
        c = self.case
        if tool == "raise_blocker":
            return tool_result({"blocker_id": c["blocker_id"]})
        assert tool == "wait_for_answer", tool
        self.waits.append(args)
        state = self.states.pop(0) if self.states else "answered"
        out = {"blocker_id": c["blocker_id"], "state": state, "blocker": c["blocker"]}
        if state == "answered":
            out["answer"] = c["answer"]
        return tool_result(out)


def client(broker, case):
    c = Client(broker, keys_of(case), clock=lambda: parse_rfc3339(case["now"]))
    c._sleep = lambda s: None
    return c.connect()


def raise_case(c, case):
    b = case["blocker"]
    return c.raise_blocker("s1", b["question"], b["holds_up"], b["level"], options=b.get("options"),
                           evidence=[Evidence(e["seen_at"], e["text"], e.get("source")) for e in b.get("evidence", [])])


class OnTheFixtures(unittest.TestCase):
    def test_every_case_is_handed_over_only_when_accepted(self):
        for case in FIXTURES["cases"]:
            if not case["trusted_keys"]:
                continue  # Client refuses to trust no key; test_fixtures covers the case
            with self.subTest(case["name"]):
                c = client(Broker(case), case)
                got = None
                try:
                    got = c.wait_for_answer(Blocker(case["blocker_id"], raised={}, copy=case["blocker"]))
                    verdict = "accept"
                except AnswerRefused as e:
                    verdict = e.verdict
                self.assertEqual(verdict, case["verdict"], case["name"])
                if verdict == "accept":
                    self.assertEqual(got.signature, case["answer"]["signature"])

    def test_kind_and_repo_are_sent_only_when_given(self):
        broker = Broker(GOOD)
        c, b = client(broker, GOOD), GOOD["blocker"]
        raise_case(c, GOOD)
        c.raise_blocker("s1", b["question"], b["holds_up"], b["level"], options=b.get("options"),
                        evidence=[Evidence(e["seen_at"], e["text"], e.get("source")) for e in b.get("evidence", [])],
                        kind="deploy", repo="acme/shop")
        sent = [args for tool, args in ((x[0], x[1]) for x in broker.calls) if tool == "raise_blocker"]
        self.assertEqual([(a.get("kind"), a.get("repo")) for a in sent], [(None, None), ("deploy", "acme/shop")])
        self.assertNotIn("kind", sent[0])

    def test_a_byte_changed_on_the_way_is_refused(self):
        sig = GOOD["answer"]["signature"]
        for i in range(len("dya1."), len(sig), 37):
            ch = "A" if sig[i] != "A" else "B"
            case = copy.deepcopy(GOOD)
            case["answer"]["signature"] = sig[:i] + ch + sig[i + 1:]
            with self.subTest(i), self.assertRaises(AnswerRefused):
                client(Broker(case), case).wait_for_answer(Blocker(case["blocker_id"], {}, case["blocker"]))


class Raising(unittest.TestCase):
    def test_raise_then_wait(self):
        b = Broker(GOOD)
        b.states = ["pending", "pending"]
        c = client(b, GOOD)
        blk = raise_case(c, GOOD)
        self.assertEqual(blk.id, GOOD["blocker_id"])
        self.assertEqual(blk.copy, GOOD["blocker"])
        v = c.wait_for_answer(blk)
        self.assertEqual((v.option, v.answered_by), ("deploy", "ana@example.com"))
        self.assertEqual(b.calls[0][1]["evidence"][0]["seen_at"], GOOD["blocker"]["evidence"][0]["seen_at"])
        self.assertTrue(all(w["output_version"] == "v2" for w in b.waits))
        self.assertEqual(b.waits[0]["timeout_seconds"], 1)

    def test_a_copy_that_says_something_else_is_refused(self):
        case = copy.deepcopy(GOOD)
        b = Broker(case)
        c = client(b, case)
        with self.assertRaises(AnswerRefused) as e:
            c.raise_blocker("s1", "Deploy 2.4 instead?", case["blocker"]["holds_up"], "C",
                            options=case["blocker"]["options"],
                            evidence=[Evidence(**ev) for ev in case["blocker"]["evidence"]])
        self.assertEqual(e.exception.verdict, "changed_blocker")
        self.assertEqual(e.exception.blocker.id, case["blocker_id"])

    def test_raise_reports_a_lost_connection(self):
        b = Broker(GOOD)
        b.drops = ["after"]
        with self.assertRaises(ConnectionLost):
            raise_case(client(b, GOOD), GOOD)

    def test_wait_is_asked_again_after_a_drop(self):
        for when in ("before", "after"):
            with self.subTest(when):
                b = Broker(GOOD)
                c = client(b, GOOD)
                blk = raise_case(c, GOOD)
                b.drops = [when, when]
                self.assertEqual(c.wait_for_answer(blk).signature, GOOD["answer"]["signature"])
                self.assertEqual(b.dials, 3)

    def test_expired_and_timeout(self):
        b = Broker(GOOD)
        b.states = ["pending", "expired"]
        c = client(b, GOOD)
        with self.assertRaises(BlockerExpired):
            c.wait_for_answer(Blocker(GOOD["blocker_id"], {}, GOOD["blocker"]))
        b.states = ["pending"] * 100
        c._sleep = time.sleep  # the backoff after a quick pending outlasts the timeout
        with self.assertRaises(TimeoutError):
            c.wait_for_answer(Blocker(GOOD["blocker_id"], {}, GOOD["blocker"]), timeout=0.01)


class Times(unittest.TestCase):
    def test_rfc3339(self):
        t = datetime.datetime(2026, 12, 18, 9, 0, 0, 120000, tzinfo=datetime.timezone(datetime.timedelta(hours=1)))
        self.assertEqual(_rfc3339(t), "2026-12-18T08:00:00.12Z")
        self.assertEqual(_rfc3339(t.replace(microsecond=0)), "2026-12-18T08:00:00Z")
        self.assertEqual(_rfc3339("2026-12-18T09:00:00.123456789+01:00"), "2026-12-18T09:00:00.123456789+01:00")
        with self.assertRaises(TypeError):
            _rfc3339(datetime.datetime(2026, 12, 18))
        with self.assertRaises(ValueError):
            _rfc3339("yesterday")


if __name__ == "__main__":
    unittest.main()
