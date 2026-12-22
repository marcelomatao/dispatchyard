"""Pinned keys: standard base64 in its one written form, under their own id."""

import base64
import hashlib
import unittest

from dispatchyard import BadKey, Keys, key_id, parse_key

RAW = bytes(range(32))
GOOD = base64.b64encode(RAW).decode()


class ParseKey(unittest.TestCase):
    def test_round_trip(self):
        k = parse_key(key_id(RAW), GOOD)
        self.assertEqual(k.public_key, RAW)
        self.assertEqual(len(Keys([k])), 1)

    def test_id_is_sha256_prefix(self):
        self.assertEqual(key_id(RAW), "ak_" + hashlib.sha256(RAW).hexdigest()[:24])

    def test_refuses_non_canonical_base64(self):
        bad = {
            "line break": GOOD[:10] + "\n" + GOOD[10:],
            "carriage return": GOOD[:10] + "\r" + GOOD[10:],
            "trailing newline": GOOD + "\n",
            "no padding": GOOD.rstrip("="),
            "extra padding": GOOD + "==",
            "url alphabet": base64.urlsafe_b64encode(b"\xfb\xff" * 16).decode(),
            "space": " " + GOOD,
            "bits left over": GOOD[:-2] + chr(ord(GOOD[-2]) + 1) + "=",
            "not a string": 42,
            "non-ascii digit": GOOD[:-2] + "\u0661=",
        }
        for name, s in bad.items():
            with self.subTest(name), self.assertRaises(BadKey):
                parse_key("ak_x", s)

    def test_refuses_another_id_or_size(self):
        with self.assertRaises(BadKey):
            Keys([parse_key(key_id(bytes(32)), GOOD)])
        with self.assertRaises(BadKey):
            Keys([parse_key(key_id(RAW[:31]), base64.b64encode(RAW[:31]).decode())])

    def test_lookup(self):
        ks = Keys([parse_key(key_id(RAW), GOOD)])
        self.assertIsNotNone(ks.lookup(key_id(RAW)))
        self.assertIsNone(ks.lookup(key_id(bytes(32))))


if __name__ == "__main__":
    unittest.main()
