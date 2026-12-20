"""The streamable HTTP transport: over a Unix socket, and over TLS with a
bearer token."""

import datetime
import ipaddress
import os
import ssl
import tempfile
import unittest

from cryptography import x509
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec
from cryptography.x509.oid import NameOID

import fixtures
import httpserver
from dispatchyard import Client, ConnectionLost, parse_key
from dispatchyard.transport_https import https, socket

KEY = fixtures.load()["keys"][0]


def keys():
    return [parse_key(KEY["id"], KEY["public_key"])]


class Socket(unittest.TestCase):
    def setUp(self):
        d = tempfile.mkdtemp()
        self.path = os.path.join(d, "mcp.sock")
        self.srv = httpserver.serve(httpserver.UnixServer(self.path, httpserver.Handler))
        self.addCleanup(lambda: (self.srv.shutdown(), self.srv.server_close(), os.remove(self.path), os.rmdir(d)))
        self.c = Client(socket(self.path), keys())
        self.c._sleep = lambda s: None
        self.addCleanup(self.c.close)
        self.c.connect()

    def test_a_session_with_its_headers(self):
        self.assertEqual(self.c.heartbeat("s1", doing="ü").session_id, "s1")
        method, headers, _ = self.srv.state.requests[-1]
        self.assertEqual(method, "tools/call")
        self.assertEqual(headers["Mcp-Session-Id"], "sess-1")
        self.assertEqual(headers["MCP-Protocol-Version"], "2025-11-25")
        self.assertEqual(headers["Host"], "localhost")
        self.assertIn("text/event-stream", headers["Accept"])
        self.assertNotIn("Authorization", headers)
        self.assertEqual([r[0] for r in self.srv.state.requests[:2]], ["initialize", "notifications/initialized"])

    def test_json_responses_notifications_and_pings(self):
        seen = []
        self.c._router.handle = seen.append
        self.assertEqual(self.c._call("json", {}, repeat=True)["session_id"], "s1")
        self.c._call("progress", {}, repeat=True)
        self.c._call("ping_first", {}, repeat=True)
        self.assertEqual(seen[0]["params"]["progressToken"], "t1")
        pong = [r[2] for r in self.srv.state.requests if r[2].get("id") == "srv-1"]
        self.assertEqual(pong, [{"jsonrpc": "2.0", "id": "srv-1", "result": {}}])

    def test_a_stream_that_ends_early_is_a_lost_connection(self):
        with self.assertRaises(ConnectionLost):
            self.c._call("drop", {}, repeat=False)

    def test_a_forgotten_session_is_opened_again(self):
        self.c._call("forget", {}, repeat=True)
        self.assertEqual(self.c.heartbeat("s1").session_id, "s1")
        self.assertEqual(self.srv.state.requests[-1][1]["Mcp-Session-Id"], "sess-2")

    def test_close_ends_the_session(self):
        self.c.close()
        self.assertEqual(self.srv.state.sessions, set())


def self_signed():
    key = ec.generate_private_key(ec.SECP256R1())
    name = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, "localhost")])
    now = datetime.datetime.now(datetime.timezone.utc)
    cert = (x509.CertificateBuilder().subject_name(name).issuer_name(name).public_key(key.public_key())
            .serial_number(x509.random_serial_number()).not_valid_before(now - datetime.timedelta(minutes=1))
            .not_valid_after(now + datetime.timedelta(hours=1))
            .add_extension(x509.SubjectAlternativeName([x509.IPAddress(ipaddress.ip_address("127.0.0.1"))]), False)
            .add_extension(x509.BasicConstraints(ca=True, path_length=None), True)
            .sign(key, hashes.SHA256()))
    pem = cert.public_bytes(serialization.Encoding.PEM)
    key_pem = key.private_bytes(serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8,
                                serialization.NoEncryption())
    return pem, key_pem


class HTTPS(unittest.TestCase):
    def setUp(self):
        cert, key = self_signed()
        d = tempfile.TemporaryDirectory()
        self.addCleanup(d.cleanup)
        cf, kf = os.path.join(d.name, "c"), os.path.join(d.name, "k")
        with open(cf, "wb") as f:
            f.write(cert)
        with open(kf, "wb") as f:
            f.write(key)
        srv_ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        srv_ctx.load_cert_chain(cf, kf)
        srv = httpserver.TCPServer(("127.0.0.1", 0), httpserver.Handler)
        srv.socket = srv_ctx.wrap_socket(srv.socket, server_side=True)
        self.srv = httpserver.serve(srv)
        self.addCleanup(lambda: (srv.shutdown(), srv.server_close()))
        self.url = f"https://127.0.0.1:{srv.server_address[1]}/mcp"
        self.ctx = ssl.create_default_context(cadata=cert.decode())
        self.tokens = iter(f"token-{i}" for i in range(100))

    def test_sends_a_fresh_bearer_token_on_each_request(self):
        c = Client(https(self.url, lambda: next(self.tokens), ssl_context=self.ctx), keys())
        self.addCleanup(c.close)
        c.connect()
        self.assertEqual(c.heartbeat("s1").session_id, "s1")
        auth = [r[1]["Authorization"] for r in self.srv.state.requests]
        self.assertEqual(auth, ["Bearer token-0", "Bearer token-1", "Bearer token-2"])

    def test_refuses_a_broker_it_does_not_trust(self):
        c = Client(https(self.url, lambda: "t"), keys())
        c._sleep = lambda s: None
        with self.assertRaises(Exception) as e:
            c.connect()
        self.assertIn("CERTIFICATE_VERIFY_FAILED", str(e.exception))

    def test_only_https_and_a_token_function(self):
        for url in ("http://127.0.0.1/mcp", "https:///mcp", "https://u:p@host/mcp", "ftp://host"):
            with self.subTest(url), self.assertRaises(ValueError):
                https(url, lambda: "t")
        with self.assertRaises(ValueError):
            https(self.url, "a token")
        c = Client(https(self.url, lambda: "bad\r\nX-Injected: 1", ssl_context=self.ctx), keys())
        with self.assertRaises(ValueError):
            c.connect()


if __name__ == "__main__":
    unittest.main()
