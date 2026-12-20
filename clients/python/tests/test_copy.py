"""The broker's copy of a blocker: its form, its fingerprint, and that it is
what the agent raised apart from masked secrets."""

import copy
import unittest

import fixtures
from dispatchyard import AnswerRefused
from dispatchyard._wire import parse_answer_time, parse_rfc3339
from dispatchyard.verify import _matches_masked, check_blocker, check_raised

FIXTURES = fixtures.load()
NS = 1_000_000_000


class RFC3339(unittest.TestCase):
    def test_keeps_all_nine_digits_and_the_offset(self):
        self.assertEqual(parse_rfc3339("2026-12-18T09:00:00.123456789+01:00"), 1797580800 * NS + 123456789)
        self.assertEqual(parse_rfc3339("2026-12-18T08:00:00.123456789Z"), 1797580800 * NS + 123456789)
        self.assertEqual(parse_rfc3339("2026-12-18T09:00:00.5Z"), 1797584400 * NS + 500000000)
        self.assertEqual(parse_rfc3339("2026-12-18T09:00:00-00:30"), (1797584400 + 1800) * NS)

    def test_before_the_epoch_and_far_years(self):
        self.assertEqual(parse_rfc3339("1969-12-31T23:59:59.5Z"), -NS // 2)
        self.assertEqual(parse_rfc3339("0000-01-01T00:00:00Z"), -62167219200 * NS)
        self.assertEqual(parse_rfc3339("2024-02-29T00:00:00Z"), 1709164800 * NS)
        self.assertEqual(parse_rfc3339("9999-12-31T23:59:59Z"), 253402300799 * NS)

    def test_refuses_other_forms(self):
        for s in ["2026-12-18t09:00:00z", "2026-12-18T09:00:00.Z", "2026-12-18T09:00:00,5Z",
                  "2026-12-18T24:00:00Z", "2026-12-18T09:00:60Z", "2026-02-30T09:00:00Z",
                  "2025-02-29T00:00:00Z", "2026-13-01T00:00:00Z", "2026-12-18 09:00:00Z",
                  "2026-12-18T09:00:00+0100", "2026-12-18T9:00:00Z", " 2026-12-18T09:00:00Z",
                  "2026-12-18T09:00:00Z\n", "2026-12-18T09:00:00.1234567891Z", "2026-12-18T09:00:00+24:00",
                  "2026-12-18T09:00:00+01:60", "2026-12-18T09:00:00", "２026-12-18T09:00:00Z", "", None, 5]:
            with self.subTest(s):
                self.assertIsNone(parse_rfc3339(s))

    def test_answer_times_are_whole_seconds_in_utc(self):
        self.assertEqual(parse_answer_time("2026-12-18T10:00:00Z"), 1797588000 * NS)
        for s in ["2026-12-18T10:00:00.0Z", "2026-12-18T11:00:00+01:00", "2026-12-18T10:00:00z"]:
            with self.subTest(s):
                self.assertIsNone(parse_answer_time(s))


class MatchesMasked(unittest.TestCase):
    def test_table(self):
        # The Go verifier's table, so the two agree.
        for raised, recorded, want in [
            ("same", "same", True), ("", "", True),
            ("a password=hunter2 b", "a password=[masked:password] b", True),
            ("key=abc", "key=[masked:credential]", True), ("[masked:x]", "[masked:x]", True),
            ("x", "[masked:a][masked:b]", False), ("xy", "[masked:a][masked:b]", True),
            ("ab", "a[masked:x]b", False), ("aXb", "a[masked:x]b", True),
            ("aXbYb", "a[masked:x]b", True), ("aXbYc", "a[masked:x]b", False),
            ("one SECRET two SECRET three", "one [masked:k] two [masked:k] three", True),
            ("one SECRET three", "one [masked:k] two [masked:k] three", False),
            ("prefix", "[masked:k]", True), ("secret at the end: s", "secret at the end: [masked:k]", True),
            ("secret at the end: ", "secret at the end: [masked:k]", False),
            ("Deploy?", "Deploy? [masked:password]", False), ("Deploy?", "Deploy to prod?", False),
            ("[masked:UPPER]", "[masked:UPPER]", True), ("z", "[masked:UPPER]", False),
            ("é secret ü", "é [masked:k] ü", True), ("é ü", "é [masked:k] ü", False),
        ]:
            with self.subTest(raised=raised, recorded=recorded):
                self.assertIs(_matches_masked(raised, recorded), want)


class Copy(unittest.TestCase):
    def good(self):
        return copy.deepcopy(FIXTURES["raised_cases"][0])

    def verdict(self, blocker_id, blocker):
        try:
            check_blocker(blocker_id, blocker)
        except AnswerRefused as e:
            return e.verdict
        return "accept"

    def test_the_fixture_copy_is_accepted(self):
        c = self.good()
        self.assertEqual(check_blocker(c["blocker_id"], c["blocker"]).hex(), c["blocker"]["fingerprint"])

    def test_refuses_another_id(self):
        c = self.good()
        self.assertEqual(self.verdict("blk_OTHER", c["blocker"]), "changed_blocker")

    def test_refuses_fields_out_of_form(self):
        cases = {
            "unknown field": lambda b: b.update(extra=1),
            "customer a number": lambda b: b.update(customer=7),
            "options empty": lambda b: b.update(options=[]),
            "options not a list": lambda b: b.update(options="yes"),
            "an option empty": lambda b: b["options"].__setitem__(0, ""),
            "eleven options": lambda b: b.update(options=[str(i) for i in range(11)]),
            "21 evidence items": lambda b: b.update(evidence=b["evidence"] * 11),
            "evidence unknown field": lambda b: b["evidence"][0].update(extra="x"),
            "evidence text empty": lambda b: b["evidence"][0].update(text=""),
            "evidence time with lower-case z": lambda b: b["evidence"][1].update(seen_at="2026-12-18T08:30:00z"),
            "a lone surrogate": lambda b: b.update(question="a \ud800 b"),
            "level missing": lambda b: b.pop("level"),
            "not an object": lambda b: b.clear() or b.update(),
        }
        for name, change in cases.items():
            with self.subTest(name):
                c = self.good()
                change(c["blocker"])
                self.assertEqual(self.verdict(c["blocker_id"], c["blocker"]), "malformed")
        with self.subTest("a list"):
            self.assertEqual(self.verdict("blk_RAISED1", []), "malformed")

    def test_a_null_source_or_options_is_absent(self):
        c = self.good()
        c["blocker"]["evidence"][1]["source"] = None
        self.assertEqual(self.verdict(c["blocker_id"], c["blocker"]), "accept")

    def test_check_raised_refuses_a_bad_raised_time(self):
        c = self.good()
        c["raised"]["evidence"][0]["seen_at"] = "yesterday"
        with self.assertRaises(AnswerRefused) as e:
            check_raised(c["raised"], c["blocker"])
        self.assertEqual(e.exception.verdict, "changed_blocker")


if __name__ == "__main__":
    unittest.main()
