"""The stdio transport, against a small MCP server run as a command."""

import os
import pathlib
import sys
import tempfile
import unittest

import fixtures
from dispatchyard import Client, ConnectionLost, parse_key
from dispatchyard.errors import TransportError
from dispatchyard.transport_stdio import stdio

KEY = fixtures.load()["keys"][0]
SERVER = str(pathlib.Path(__file__).with_name("stdio_server.py"))


class Stdio(unittest.TestCase):
    def setUp(self):
        fd, self.starts = tempfile.mkstemp()
        os.close(fd)
        self.addCleanup(os.remove, self.starts)
        self.c = Client(stdio(sys.executable, "-I", SERVER, self.starts),
                        [parse_key(KEY["id"], KEY["public_key"])])
        self.c._sleep = lambda s: None
        self.addCleanup(self.c.close)
        self.c.connect()

    def started(self):
        with open(self.starts) as f:
            return len(f.readlines())

    def test_calls_carry_text_outside_ascii(self):
        self.assertEqual(self.c.heartbeat("s1", doing="déployer 🚀").session_id, "s1")
        out = self.c._call("heartbeat", {"session_id": "s1", "doing": "a\nb"}, repeat=True)
        self.assertEqual(out["args"]["doing"], "a\nb")

    def test_answers_the_brokers_ping_and_takes_notifications(self):
        seen = []
        self.c._router.handle = seen.append
        self.c._call("ping_first", {}, repeat=True)
        self.c._call("progress", {}, repeat=True)
        self.assertEqual(seen[0]["params"]["progressToken"], "t1")

    def test_a_command_that_dies_is_started_again(self):
        with self.assertRaises(ConnectionLost):
            self.c._call("die", {}, repeat=False)
        self.assertEqual(self.c.heartbeat("s1").session_id, "s1")
        self.assertEqual(self.started(), 2)

    def test_concurrent_calls_on_one_process(self):
        import threading
        errors = []

        def beat():
            try:
                for _ in range(20):
                    self.c.heartbeat("s1")
            except Exception as e:  # noqa: BLE001 - reported below
                errors.append(e)
        ts = [threading.Thread(target=beat) for _ in range(4)]
        for t in ts:
            t.start()
        for t in ts:
            t.join()
        self.assertEqual(errors, [])
        self.assertEqual(self.started(), 1)

    def test_a_missing_command(self):
        with self.assertRaises(TransportError):
            stdio("/nonexistent/dispatchyard", "mcp").open(lambda m: None)


if __name__ == "__main__":
    unittest.main()
