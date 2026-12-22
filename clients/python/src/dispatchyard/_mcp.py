"""The small part of MCP the client speaks: JSON-RPC 2.0 messages, and the
initialize handshake, of the protocol version the broker's Go SDK serves."""

import json

from .errors import ProtocolError, RPCError

PROTOCOL_VERSION = "2025-11-25"
# Versions the client can work with if the broker answers with another.
SUPPORTED_VERSIONS = ("2025-11-25", "2025-06-18")
METHOD_NOT_FOUND = -32601


def encode(message: dict) -> bytes:
    """One message as compact JSON, with no line break in it."""
    return json.dumps(message, ensure_ascii=True, separators=(",", ":"), allow_nan=False).encode("ascii")


def decode(data: bytes) -> dict:
    try:
        m = json.loads(data)
    except (ValueError, UnicodeDecodeError) as e:
        raise ProtocolError("dispatchyard: a message that is not JSON") from e
    if not isinstance(m, dict) or m.get("jsonrpc") != "2.0":
        raise ProtocolError("dispatchyard: a message that is not JSON-RPC 2.0")
    return m


def result_of(m: dict):
    """The result of a response, or its error raised."""
    if "error" in m:
        err = m["error"] if isinstance(m["error"], dict) else {}
        code, msg = err.get("code"), err.get("message")
        raise RPCError(code if isinstance(code, int) else 0, msg if isinstance(msg, str) else "")
    if "result" not in m:
        raise ProtocolError("dispatchyard: a response with neither result nor error")
    return m["result"]


def reply_to(m: dict) -> dict:
    """The client's answer to a request the broker sends it: ping is the one
    it knows."""
    if m.get("method") == "ping":
        return {"jsonrpc": "2.0", "id": m["id"], "result": {}}
    return {"jsonrpc": "2.0", "id": m["id"],
            "error": {"code": METHOD_NOT_FOUND, "message": "the client serves no requests"}}


def kind(m: dict) -> str:
    """response, request or notification."""
    if "method" in m:
        return "request" if "id" in m else "notification"
    if "id" in m:
        return "response"
    raise ProtocolError("dispatchyard: a message that is neither a request nor a response")


def initialize(conn, version: str) -> str:
    """Open an MCP session on conn and return the protocol version agreed."""
    res = conn.request("initialize", {
        "protocolVersion": PROTOCOL_VERSION,
        "capabilities": {},
        "clientInfo": {"name": "dispatchyard-client-python", "version": version or "0"},
    })
    agreed = res.get("protocolVersion") if isinstance(res, dict) else None
    if agreed not in SUPPORTED_VERSIONS:
        raise ProtocolError(f"dispatchyard: the broker speaks MCP {agreed!r}, not {PROTOCOL_VERSION}")
    conn.notify("notifications/initialized", None)
    return agreed
