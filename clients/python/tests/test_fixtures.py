"""Every case of the shared client fixtures reaches its verdict."""

import unittest

import fixtures
from dispatchyard import BadKey, Keys, parse_key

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


if __name__ == "__main__":
    unittest.main()
