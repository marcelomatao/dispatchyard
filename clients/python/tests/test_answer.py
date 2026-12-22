"""An answer and its token: read in their one exact form, checked in order."""

import base64
import copy
import datetime
import unittest

import fixtures
from dispatchyard import AnswerRefused, Keys, parse_key
from dispatchyard._wire import parse_rfc3339, url_b64decode
from dispatchyard.verify import check_answer

FIXTURES = fixtures.load()
GOOD = FIXTURES["cases"][0]
assert GOOD["verdict"] == "accept"


def verdict(answer=None, now=None, case=GOOD):
    c = copy.deepcopy(case)
    keys = Keys(parse_key(k["id"], k["public_key"]) for k in c["trusted_keys"])
    try:
        check_answer(c["blocker_id"], c["blocker"], c["answer"] if answer is None else answer,
                     parse_rfc3339(c["now"]) if now is None else now, keys)
    except AnswerRefused as e:
        return e.verdict
    return "accept"


def with_token(token):
    a = copy.deepcopy(GOOD["answer"])
    a["signature"] = token
    return a


B64 = GOOD["answer"]["signature"][len("dya1."):]
RAW = base64.urlsafe_b64decode(B64 + "=" * (-len(B64) % 4))


class Token(unittest.TestCase):
    def test_the_good_case_is_accepted(self):
        self.assertEqual(verdict(), "accept")

    def test_refuses_every_other_written_form(self):
        # Python's base64 decoders, like Go's, skip or forgive some of
        # these; the client refuses each.
        forms = {
            "a line feed": "dya1." + B64[:40] + "\n" + B64[40:],
            "a carriage return": "dya1." + B64[:40] + "\r" + B64[40:],
            "a trailing line feed": "dya1." + B64 + "\n",
            "a space": "dya1." + B64[:40] + " " + B64[40:],
            "padding": "dya1." + B64 + "=" * (-len(B64) % 4 or 4),
            "the standard alphabet": "dya1." + base64.b64encode(RAW).decode().rstrip("="),
            "one character too many": "dya1." + B64 + "A",
            "a non-ASCII letter": "dya1." + B64[:40] + "é" + B64[41:],
            "another prefix": "dya2." + B64,
            "upper-case prefix": "DYA1." + B64,
            "not a string": 12,
        }
        for name, token in forms.items():
            with self.subTest(name):
                self.assertEqual(verdict(with_token(token)), "malformed")

    def test_refuses_bits_left_over(self):
        self.assertEqual(url_b64decode("QQ"), b"A")
        self.assertIsNone(url_b64decode("QR"))
        self.assertIsNone(url_b64decode("Q"))

    def test_refuses_fields_out_of_form(self):
        changes = {
            "an unknown field": lambda a: a.update(extra="x"),
            "option a number": lambda a: a.update(option=3),
            "text empty and no option": lambda a: a.pop("option") and a.update(text=""),
            "answered_by missing": lambda a: a.pop("answered_by"),
            "answered_by of 257 characters": lambda a: a.update(answered_by="a" * 257),
            "answered_at with a fraction": lambda a: a.update(answered_at="2026-12-18T10:00:00.5Z"),
            "expires_at in lower case": lambda a: a.update(expires_at="2026-12-19t10:00:00z"),
            "a lone surrogate in text": lambda a: a.update(text="go \udc00"),
        }
        for name, change in changes.items():
            with self.subTest(name):
                a = copy.deepcopy(GOOD["answer"])
                change(a)
                self.assertEqual(verdict(a), "malformed")
        with self.subTest("not an object"):
            self.assertEqual(verdict(["no"]), "malformed")

    def test_now_as_a_datetime(self):
        now = datetime.datetime(2026, 12, 18, 11, 1, tzinfo=datetime.timezone(datetime.timedelta(hours=1)))
        self.assertEqual(verdict(now=now), "accept")
        with self.assertRaises(TypeError):
            verdict(now=datetime.datetime(2026, 12, 18, 10, 1))

    def test_the_verified_answer_holds_the_signed_fields(self):
        c = GOOD
        keys = Keys(parse_key(k["id"], k["public_key"]) for k in c["trusted_keys"])
        v = check_answer(c["blocker_id"], c["blocker"], c["answer"], parse_rfc3339(c["now"]), keys)
        self.assertEqual(v.answerer.kind, "person")
        self.assertEqual(v.answerer.issuer, "https://id.example.com")
        self.assertEqual(v.answerer.max_level, "D")
        self.assertEqual(v.sign_in_method, "oidc")
        self.assertEqual(v.sign_in_at, "2026-12-18T09:50:00Z")
        self.assertEqual(v.key_id, c["trusted_keys"][0]["id"])
        self.assertEqual(v.customer, "acme")


if __name__ == "__main__":
    unittest.main()
