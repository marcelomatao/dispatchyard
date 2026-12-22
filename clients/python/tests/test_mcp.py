"""JSON-RPC 2.0 messages and the MCP handshake."""

import unittest

from dispatchyard import _mcp
from dispatchyard.errors import ProtocolError, RPCError


class Conn:
    def __init__(self, version):
        self.version, self.sent = version, []

    def request(self, method, params):
        self.sent.append((method, params))
        return {"protocolVersion": self.version, "capabilities": {}}

    def notify(self, method, params):
        self.sent.append((method, params))


class Messages(unittest.TestCase):
    def test_encode_has_no_line_break(self):
        b = _mcp.encode({"jsonrpc": "2.0", "id": 1, "method": "x", "params": {"t": "a\nb é"}})
        self.assertNotIn(b"\n", b)
        self.assertEqual(_mcp.decode(b)["params"]["t"], "a\nb é")

    def test_decode_refuses_what_is_not_json_rpc(self):
        for data in (b"nope", b"[1]", b'{"id": 1}', b'{"jsonrpc": "1.0"}', b"\xff"):
            with self.subTest(data), self.assertRaises(ProtocolError):
                _mcp.decode(data)

    def test_result_and_error(self):
        self.assertEqual(_mcp.result_of({"jsonrpc": "2.0", "id": 1, "result": {"a": 1}}), {"a": 1})
        with self.assertRaises(RPCError) as e:
            _mcp.result_of({"jsonrpc": "2.0", "id": 1, "error": {"code": -32602, "message": "bad"}})
        self.assertEqual((e.exception.code, e.exception.message), (-32602, "bad"))
        with self.assertRaises(ProtocolError):
            _mcp.result_of({"jsonrpc": "2.0", "id": 1})

    def test_kinds_and_replies(self):
        self.assertEqual(_mcp.kind({"id": 1, "result": {}}), "response")
        self.assertEqual(_mcp.kind({"id": 1, "method": "ping"}), "request")
        self.assertEqual(_mcp.kind({"method": "notifications/progress"}), "notification")
        self.assertEqual(_mcp.reply_to({"id": 7, "method": "ping"})["result"], {})
        self.assertEqual(_mcp.reply_to({"id": 8, "method": "roots/list"})["error"]["code"], -32601)


class Initialize(unittest.TestCase):
    def test_handshake(self):
        c = Conn("2025-11-25")
        self.assertEqual(_mcp.initialize(c, "1.2"), "2025-11-25")
        self.assertEqual(c.sent[0][0], "initialize")
        self.assertEqual(c.sent[0][1]["protocolVersion"], "2025-11-25")
        self.assertEqual(c.sent[1], ("notifications/initialized", None))

    def test_refuses_a_version_it_does_not_speak(self):
        for v in ("2024-11-05", None, 3):
            with self.subTest(v), self.assertRaises(ProtocolError):
                _mcp.initialize(Conn(v), "")


if __name__ == "__main__":
    unittest.main()
