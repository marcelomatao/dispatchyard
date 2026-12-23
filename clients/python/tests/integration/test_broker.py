"""The client against a real local broker: the binary built from this
repository, started on a temp data dir, its blockers answered by an operator
with `dispatchyard blockers answer`. DISPATCHYARD_BIN names the binary
(`go build -o <path> ./cmd/dispatchyard`); without it these tests skip,
except under CI=true, where they fail."""

import base64
import datetime
import http.client
import json
import os
import shutil
import socket as _socket
import subprocess
import tempfile
import threading
import time
import unittest
from unittest import mock

from dispatchyard import (
    AnswerRefused, Client, ConnectionLost, Evidence, LeaseQueued, ToolError, key_id, parse_key, socket, stdio,
)
from dispatchyard import _grantwatch

BIN = os.environ.get("DISPATCHYARD_BIN", "")


def setUpModule():
    if not BIN and os.environ.get("CI") == "true":
        raise RuntimeError("DISPATCHYARD_BIN is not set: CI must run the integration tests")


@unittest.skipUnless(BIN, "set DISPATCHYARD_BIN to a dispatchyard binary to run the integration tests")
class Broker(unittest.TestCase):
    def setUp(self):
        # A short path: a Unix socket's path is limited to about 100 bytes.
        self.dir = tempfile.mkdtemp(prefix="dy-", dir="/tmp")
        self.addCleanup(shutil.rmtree, self.dir, True)
        self.admin = os.path.join(self.dir, "s", "admin.sock")
        self.mcp = os.path.join(self.dir, "s", "mcp.sock")
        self.log = open(os.path.join(self.dir, "server.log"), "wb")
        self.addCleanup(self.log.close)
        self.server = subprocess.Popen(
            [BIN, "server", "--data-dir", os.path.join(self.dir, "data"), "--socket", self.admin,
             "--mcp-socket", self.mcp, "--grpc-addr", "127.0.0.1:0", "--http-addr", "127.0.0.1:0",
             "--metrics-addr", ""], stdout=self.log, stderr=self.log)
        self.addCleanup(self.stop)
        end = time.monotonic() + 20
        while not (os.path.exists(self.mcp) and os.path.exists(self.admin)):
            if self.server.poll() is not None or time.monotonic() > end:
                self.fail("the broker did not start: " + self.server_log())
            time.sleep(0.05)
        self.key = self.broker_key()

    def stop(self):
        self.server.terminate()
        try:
            self.server.wait(10)
        except subprocess.TimeoutExpired:
            self.server.kill()
            self.server.wait()

    def server_log(self):
        self.log.flush()
        with open(self.log.name, "rb") as f:
            return f.read()[-2000:].decode("utf-8", "replace")

    def broker_key(self):
        """The broker's answer key, read from its key set on the MCP socket
        as an operator would to pin it; the client itself never fetches it."""
        conn = http.client.HTTPConnection("localhost")
        conn.sock = _socket.socket(_socket.AF_UNIX)
        conn.sock.connect(self.mcp)
        conn.request("GET", "/.well-known/dispatchyard-answer-keys")
        keys = json.loads(conn.getresponse().read())["keys"]
        conn.close()
        raw = base64.urlsafe_b64decode(keys[0]["public_key"] + "==")
        self.assertEqual(key_id(raw), keys[0]["key_id"])
        return parse_key(keys[0]["key_id"], base64.b64encode(raw).decode())

    def answer(self, blocker_id, option=1):
        out = subprocess.run([BIN, "blockers", "answer", blocker_id, "--option", str(option), "--socket", self.admin],
                             capture_output=True, timeout=30)
        self.assertEqual(out.returncode, 0, out.stderr.decode("utf-8", "replace"))

    def client(self, endpoint, key=None):
        c = Client(endpoint, [key or self.key], version="test").connect()
        self.addCleanup(c.close)
        return c

    def raise_one(self, c, question="Deploy with password=hunter2-correct-horse?"):
        s = c.register("python client test")
        return c.raise_blocker(
            s.session_id, question, "the staging deploy", "C", options=["yes", "no"],
            evidence=[Evidence(datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(minutes=1),
                               "all tests pass", "go test ./...")])

    def wait_in_thread(self, c, blocker):
        out = {}

        def run():
            try:
                out["answer"] = c.wait_for_answer(blocker, timeout=60)
            except Exception as e:  # noqa: BLE001 - the test reads it
                out["error"] = e
        t = threading.Thread(target=run)
        t.start()
        return t, out

    def test_raise_answer_and_wait_over_stdio(self):
        c = self.client(stdio(BIN, "mcp", "--socket", self.mcp))
        b = self.raise_one(c)
        self.assertNotIn("hunter2", b.copy["question"])
        self.assertIn("[masked:", b.copy["question"])
        t, out = self.wait_in_thread(c, b)
        time.sleep(0.5)
        self.answer(b.id)
        t.join(60)
        v = out.get("answer")
        self.assertIsNotNone(v, out.get("error"))
        self.assertEqual((v.blocker_id, v.option, v.level, v.key_id), (b.id, "yes", "C", self.key.id))
        self.assertEqual((v.answerer.kind, v.sign_in_method), ("person", "local-socket"))
        # Asking again gives the one answer, byte for byte.
        self.assertEqual(c.wait_for_answer(b).signature, v.signature)

    def test_a_queued_lease_is_given_up(self):
        # No machine has reported its room to a fresh broker, so the lease is
        # queued: the step never runs, and the lease is released.
        c = self.client(socket(self.mcp))
        s = c.register("python lease test")
        ran = []
        with self.assertRaises(LeaseQueued) as got:
            c.with_lease(s.session_id, "test", "dispatchyard", "make check", ran.append)
        self.assertEqual(ran, [])
        self.assertIn("no machine", got.exception.reason)
        with self.assertRaises(ToolError):
            c.release(got.exception.lease_id)

    def test_a_queued_lease_waits_then_is_given_up(self):
        # Given a wait, the helper hears the broker's events through
        # subscribe's lease kind, the lease's own queuing among them, and
        # keeps the lease queued until the wait ends; with no machine
        # reported, it then gives the lease up.
        c = self.client(socket(self.mcp))
        s = c.register("python lease wait test")
        watches, until = [], _grantwatch.GrantWatch.until

        def watched(w, held):
            watches.append(w)
            return until(w, held)
        ran, start = [], time.monotonic()
        with mock.patch.object(_grantwatch.GrantWatch, "until", watched), self.assertRaises(LeaseQueued) as got:
            c.with_lease(s.session_id, "test", "dispatchyard", "make check", ran.append, wait=2)
        self.assertGreaterEqual(time.monotonic() - start, 1.5)
        self.assertEqual(ran, [])
        self.assertEqual(len(watches), 1)
        heard = [(e.kind, e.type) for e in watches[0].events if e.subject == got.exception.lease_id]
        self.assertIn(("lease", "dev.dispatchyard.lease.queued"), heard)
        self.assertFalse(got.exception.released)
        with self.assertRaises(ToolError):
            c.release(got.exception.lease_id)

    def test_the_stdio_command_restarted_mid_wait(self):
        c = self.client(stdio(BIN, "mcp", "--socket", self.mcp))
        b = self.raise_one(c)
        t, out = self.wait_in_thread(c, b)
        time.sleep(0.5)
        c._conn._proc.kill()  # the connection drops while the wait is open
        time.sleep(0.5)
        self.answer(b.id)
        t.join(60)
        self.assertEqual(out.get("answer").option, "yes", out.get("error"))
        with self.assertRaises(ConnectionLost):
            c._conn._proc.kill()
            c.register("lost")

    def test_socket_with_subscribe(self):
        c = self.client(socket(self.mcp))
        events, stop = [], threading.Event()

        def fn(e):
            events.append(e)
            if e.kind == "answer":
                stop.set()
        sub = threading.Thread(target=c.subscribe, args=(["blocker", "answer"], fn), kwargs={"after": 0, "stop": stop})
        sub.start()
        b = self.raise_one(c)
        t, out = self.wait_in_thread(c, b)
        self.answer(b.id)
        t.join(60)
        self.assertEqual(out.get("answer").option, "yes", out.get("error"))
        sub.join(30)
        self.assertFalse(sub.is_alive(), "subscribe did not see the answer")
        self.assertEqual((events[0].kind, events[-1].kind), ("blocker", "answer"))
        positions = [e.position for e in events]
        self.assertEqual(positions, sorted(set(positions)))

    def test_subscribe_over_stdio_is_refused_by_the_broker(self):
        c = self.client(stdio(BIN, "mcp", "--socket", self.mcp))
        with self.assertRaises(ToolError):
            c.subscribe(["blocker"], print, after=0)

    def test_an_answer_by_a_key_not_pinned_is_refused(self):
        other = bytes(32)
        from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey
        from cryptography.hazmat.primitives.serialization import Encoding, PublicFormat
        pub = Ed25519PrivateKey.from_private_bytes(other).public_key().public_bytes(Encoding.Raw, PublicFormat.Raw)
        c = self.client(socket(self.mcp), parse_key(key_id(pub), base64.b64encode(pub).decode()))
        b = self.raise_one(c)
        self.answer(b.id)
        with self.assertRaises(AnswerRefused) as e:
            c.wait_for_answer(b)
        self.assertEqual(e.exception.verdict, "unknown_key")

    def test_a_tampered_or_moved_answer_never_comes_back(self):
        c = self.client(socket(self.mcp))
        b1, b2 = self.raise_one(c), self.raise_one(c, "Deploy the second build?")
        self.answer(b1.id)
        self.answer(b2.id)
        answer2 = c.wait_for_answer(b2)
        for name, change, verdict in [
            ("one byte of the signature changed", lambda a: a.update(
                signature=a["signature"][:-10] + ("A" if a["signature"][-10] != "A" else "B") + a["signature"][-9:]),
             "bad_signature"),
            ("another option", lambda a: a.update(option="no"), "bad_signature"),
            ("the answer to the other blocker", lambda a: a.update(
                signature=answer2.signature, answered_at=answer2.answered_at, expires_at=answer2.expires_at),
             "other_blocker"),
        ]:
            with self.subTest(name):
                t = Client(Tamper(socket(self.mcp), change), [self.key]).connect()
                self.addCleanup(t.close)
                with self.assertRaises(AnswerRefused) as e:
                    t.wait_for_answer(b1)
                self.assertEqual(e.exception.verdict, verdict)


class Tamper:
    """An endpoint that changes each answer wait_for_answer brings, on the
    way from the broker to the client."""

    def __init__(self, inner, change):
        self.inner, self.change, self.name = inner, change, "tampered " + inner.name

    def open(self, on_notification):
        conn = self.inner.open(on_notification)
        request = conn.request

        def tampered(method, params):
            res = request(method, params)
            answer = (res.get("structuredContent") or {}).get("answer") if isinstance(res, dict) else None
            if method == "tools/call" and isinstance(answer, dict):
                self.change(answer)
            return res
        conn.request = tampered
        return conn


if __name__ == "__main__":
    unittest.main()
