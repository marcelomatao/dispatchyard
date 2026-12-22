"""Every case of the shared change fixtures: the release under with_lease
carries what git says of the commits made under the lease."""

import json
import os
import pathlib
import shutil
import subprocess
import tempfile
import unittest

from fakebroker import FakeBroker, tool_result
from test_client import client

PATH = pathlib.Path(__file__).resolve().parents[1] / "../../testdata/clients/changes.json"
ENV = {**os.environ, "GIT_AUTHOR_NAME": "test", "GIT_AUTHOR_EMAIL": "test@example.invalid",
       "GIT_COMMITTER_NAME": "test", "GIT_COMMITTER_EMAIL": "test@example.invalid", "GIT_CONFIG_GLOBAL": "/dev/null"}


def git(d, *args):
    subprocess.run(["git", "-C", d, "-c", "commit.gpgsign=false", *args], env=ENV, check=True, capture_output=True)


def write_lines(path, n):
    with open(path, "w", encoding="utf-8") as f:
        f.write("".join(f"line {chr(ord('1') + i)}\n" for i in range(n)))


def seed(case) -> str:
    d = tempfile.mkdtemp(prefix="dy-change-")
    if not case.get("not_a_repository"):
        git(d, "init", "-q")
        write_lines(os.path.join(d, "README.md"), 2)
        git(d, "add", "-A")
        git(d, "commit", "-q", "-m", "start")
    return d


def apply(d, step):
    if "write" in step:
        write_lines(os.path.join(d, step["write"]), step["lines"])
    elif "binary" in step:
        with open(os.path.join(d, step["binary"]), "wb") as f:
            f.write(bytes(range(256)))
    elif "delete" in step:
        os.remove(os.path.join(d, step["delete"]))
    elif "commit" in step:
        git(d, "add", "-A")
        git(d, "commit", "-q", "-m", step["commit"])
    elif "rewrite" in step:
        git(d, "checkout", "-q", "--orphan", "rewritten")
        git(d, "add", "-A")
        git(d, "commit", "-q", "-m", step["rewrite"])
    else:
        raise AssertionError(f"unknown step {step!r}")


@unittest.skipUnless(shutil.which("git"), "no git")
class Changes(unittest.TestCase):
    def test_change_cases(self):
        with open(PATH, encoding="utf-8") as f:
            cases = json.load(f)["cases"]
        self.assertTrue(cases)
        for case in cases:
            with self.subTest(case["name"]):
                d = seed(case)
                self.addCleanup(shutil.rmtree, d, True)

                def handler(tool, args, meta, notify):
                    return tool_result({"lease_id": "lse_1", "state": "granted" if tool == "request_lease" else "released"})
                b = FakeBroker(handler)
                c = client(b)
                c.with_lease("ses_1", "build", "r", "make", lambda _: [apply(d, s) for s in case["steps"]],
                             repo_dir=d)
                releases = [a for t, a in b.calls if t == "release"]
                self.assertEqual(len(releases), 1)
                self.assertNotIn("repo_dir", releases[0])
                self.assertEqual(releases[0].get("change"), case["change"])
                c.close()


if __name__ == "__main__":
    unittest.main()
