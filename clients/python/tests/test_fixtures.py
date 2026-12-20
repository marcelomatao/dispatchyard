"""Every case of the shared client fixtures reaches its verdict."""

import unittest

import fixtures
from dispatchyard import AnswerRefused, BadKey, Keys, parse_key
from dispatchyard.verify import _parse, check_blocker, check_raised

FIXTURES = fixtures.load()


def trust(keys):
    return Keys(parse_key(k["id"], k["public_key"]) for k in keys)


class KeyCases(unittest.TestCase):
    def test_key_cases(self):
        for case in FIXTURES["key_cases"]:
            with self.subTest(case["name"]):
                try:
                    trust([case["key"]])
                    got = "accept"
                except BadKey:
                    got = "refused"
                self.assertEqual(got, case["verdict"], case["name"])


def verdict_of(fn):
    """The fixtures' name for what fn did: accept, or its refusal's verdict."""
    try:
        fn()
    except AnswerRefused as e:
        return e.verdict
    return "accept"


class RaisedCases(unittest.TestCase):
    def test_raised_cases(self):
        for case in FIXTURES["raised_cases"]:
            def run(c=case):
                check_blocker(c["blocker_id"], c["blocker"])
                check_raised(c["raised"], c["blocker"])
            with self.subTest(case["name"]):
                self.assertEqual(verdict_of(run), case["verdict"], case["name"])


class CasesForm(unittest.TestCase):
    """The answer's form alone: the malformed cases whose copy is good are
    refused when the answer is read, and every other answer reads."""

    def test_cases_form(self):
        for case in FIXTURES["cases"]:
            def run(c=case):
                check_blocker(c["blocker_id"], c["blocker"])
                _parse(c["answer"])
            with self.subTest(case["name"]):
                got = verdict_of(run)
                want = "malformed" if case["verdict"] == "malformed" else "accept"
                if got == "changed_blocker" == case["verdict"]:
                    want = got  # the copy itself does not have its fingerprint
                self.assertEqual(got, want, case["name"])

if __name__ == "__main__":
    unittest.main()
