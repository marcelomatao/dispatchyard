"""MCP's streamable HTTP transport: each message is POSTed to the broker's
MCP endpoint, which answers with JSON or with an event stream that carries
the call's notifications and then its response. https reaches a cluster's
broker with a bearer token; socket reaches a local broker's MCP socket."""

import http.client
import socket as _socket
import ssl
import threading
import urllib.parse

from . import _mcp
from .errors import ProtocolError, TransportError

MAX_LINE = 4 << 20  # bytes; a result is far smaller
_RETRY_STATUS = (502, 503, 504)  # a broker restarting or a proxy in between


def https(url: str, token, *, ssl_context: ssl.SSLContext | None = None, timeout: float | None = None):
    """A broker in cluster mode at its MCP resource URL, such as
    https://broker.example.com/mcp. token is called before each request
    and returns the bearer token to send, an OAuth 2.1 access token issued
    for that resource, which the agent's own code gets and refreshes. Only
    https URLs are allowed, so a token is never sent in clear. ssl_context
    may trust a private CA. timeout bounds each socket operation; none, by
    default, since a wait for an answer is a long poll."""
    u = urllib.parse.urlsplit(url)
    if u.scheme != "https" or not u.hostname or u.username or u.password:
        raise ValueError("dispatchyard: the broker's URL must be https://host/path")
    if not callable(token):
        raise ValueError("dispatchyard: https needs a function that returns the bearer token")
    ctx = ssl_context or ssl.create_default_context()
    path = (u.path or "/") + ("?" + u.query if u.query else "")

    def connect():
        return http.client.HTTPSConnection(u.hostname, u.port, timeout=timeout, context=ctx)
    return _HTTP(url, connect, path, token)


def socket(path: str, *, timeout: float | None = None):
    """A local broker reached on its MCP socket at path, as given to
    `dispatchyard server --mcp-socket`. The broker serves only processes of
    its own user there, so no token is sent."""
    def connect():
        return _UnixConnection(path, timeout)
    return _HTTP("the socket " + path, connect, "/mcp", None)


class _UnixConnection(http.client.HTTPConnection):
    def __init__(self, path, timeout):
        super().__init__("localhost", timeout=timeout)
        self._path = path

    def connect(self):
        s = _socket.socket(_socket.AF_UNIX, _socket.SOCK_STREAM)
        try:
            s.settimeout(self.timeout)
            s.connect(self._path)
        except OSError:
            s.close()
            raise
        self.sock = s


class _HTTP:
    def __init__(self, name, connect, path, token):
        self.name, self.connect, self.path, self.token = name, connect, path, token

    def open(self, on_notification):
        return _Conn(self, on_notification)


class _Conn:
    """One MCP session over streamable HTTP. Each POST has its own HTTP
    connection, so calls from several threads run side by side."""

    def __init__(self, ep: _HTTP, on_notification):
        self._ep, self._on_notification = ep, on_notification
        self._mu = threading.Lock()
        self._next_id = 0
        self._session = None
        self._version = None

    def request(self, method: str, params):
        with self._mu:
            self._next_id += 1
            rid = self._next_id
        m = self._post({"jsonrpc": "2.0", "id": rid, "method": method, "params": params}, rid)
        res = _mcp.result_of(m)
        if method == "initialize" and isinstance(res, dict):
            self._version = res.get("protocolVersion")
        return res

    def notify(self, method: str, params) -> None:
        m = {"jsonrpc": "2.0", "method": method}
        if params is not None:
            m["params"] = params
        self._post(m, None)

    def close(self) -> None:
        if self._session is None:
            return
        hc = self._ep.connect()
        hc.timeout = 2
        try:  # ending the session is a courtesy; it times out on the broker too
            hc.request("DELETE", self._ep.path, headers=self._headers(json=False))
            hc.getresponse().read()
        except (OSError, http.client.HTTPException, ValueError):
            pass
        finally:
            hc.close()
        self._session = None

    def _headers(self, json=True) -> dict:
        h = {"Accept": "application/json, text/event-stream"}
        if json:
            h["Content-Type"] = "application/json"
        if self._session:
            h["Mcp-Session-Id"] = self._session
        if self._version:
            h["MCP-Protocol-Version"] = self._version
        if self._ep.token is not None:
            tok = self._ep.token()
            if not isinstance(tok, str) or not tok or any(c in tok for c in "\r\n"):
                raise ValueError("dispatchyard: the token function gave no usable bearer token")
            h["Authorization"] = "Bearer " + tok
        return h

    def _post(self, m: dict, rid):
        """POST m and return the response with id rid, handing on what comes
        before it; None for a notification."""
        hc = self._ep.connect()
        try:
            hc.request("POST", self._ep.path, body=_mcp.encode(m), headers=self._headers())
            resp = hc.getresponse()
            if resp.status == 404 and self._session:
                raise TransportError("dispatchyard: the broker no longer knows this MCP session")
            if resp.status in _RETRY_STATUS:
                raise TransportError(f"dispatchyard: the broker answered HTTP {resp.status}")
            if resp.status not in (200, 202):
                why = resp.read(300).decode("utf-8", "replace").strip()
                raise ProtocolError(f"dispatchyard: the broker answered HTTP {resp.status}: {why}")
            if self._session is None and resp.getheader("Mcp-Session-Id"):
                self._session = resp.getheader("Mcp-Session-Id")
            if rid is None:
                resp.read()
                return None
            ctype = (resp.getheader("Content-Type") or "").split(";")[0].strip().lower()
            if ctype == "application/json":
                return self._take(_mcp.decode(resp.read(MAX_LINE)), rid)
            if ctype != "text/event-stream":
                raise ProtocolError(f"dispatchyard: the broker answered with {ctype or 'no content type'}")
            for data in _events(resp):
                got = self._take(_mcp.decode(data), rid)
                if got is not None:
                    return got
            raise TransportError("dispatchyard: the broker's stream ended before the response")
        except (OSError, http.client.HTTPException) as e:
            raise TransportError(f"dispatchyard: {self._ep.name}: {e}") from e
        finally:
            hc.close()

    def _take(self, m: dict, rid):
        """Return m if it is the response to rid; hand on anything else."""
        kind = _mcp.kind(m)
        if kind == "response":
            return m if m["id"] == rid else None
        if kind == "notification":
            self._on_notification(m)
        else:
            self._post(_mcp.reply_to(m), None)
        return None


def _events(resp):
    """The data of each event of a server-sent event stream."""
    data = []
    while line := resp.readline(MAX_LINE):
        if len(line) >= MAX_LINE and not line.endswith(b"\n"):
            raise ProtocolError("dispatchyard: an event line over the limit")
        line = line.rstrip(b"\r\n")
        if not line:
            if data:
                yield b"\n".join(data)
                data = []
            continue
        field, _, value = line.partition(b":")
        if field == b"data":
            data.append(value[1:] if value.startswith(b" ") else value)
