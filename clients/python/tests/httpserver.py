"""A small streamable HTTP MCP server for the transport's tests, served on a
Unix socket or on loopback TCP with TLS. Tools: heartbeat answers; progress
and ping_first send a notification or a ping before the response; json
answers with application/json instead of a stream; drop ends the stream
before the response; forget forgets the session."""

import http.server
import json
import socketserver
import threading


class State:
    def __init__(self):
        self.requests = []  # (method, headers, message)
        self.sessions = set()
        self.next = 0
        self.lock = threading.Lock()


class Handler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def do_DELETE(self):
        self.server.state.sessions.discard(self.headers.get("Mcp-Session-Id"))
        self.reply(200, b"", "text/plain")

    def do_POST(self):
        st = self.server.state
        m = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        with st.lock:
            st.requests.append((m.get("method"), dict(self.headers), m))
        sid = self.headers.get("Mcp-Session-Id")
        if m.get("method") == "initialize":
            with st.lock:
                st.next += 1
                sid = f"sess-{st.next}"
                st.sessions.add(sid)
            return self.stream([self.result(m, {"protocolVersion": "2025-11-25", "capabilities": {}})], sid)
        if sid not in st.sessions:
            return self.reply(404, b"session not found", "text/plain")
        if "method" not in m or "id" not in m:
            return self.reply(202, b"", "text/plain")
        tool = m["params"]["name"]
        out = self.result(m, {"content": [], "structuredContent": {
            "session_id": "s1", "stale_at": "2026-12-18T10:00:00Z", "args": m["params"]["arguments"]}})
        if tool == "json":
            return self.reply(200, json.dumps(out).encode(), "application/json")
        if tool == "forget":
            st.sessions.discard(sid)
        events = [out]
        if tool == "progress":
            events.insert(0, {"jsonrpc": "2.0", "method": "notifications/progress",
                              "params": {"progressToken": "t1", "progress": 1, "message": "{}"}})
        if tool == "ping_first":
            events.insert(0, {"jsonrpc": "2.0", "id": "srv-1", "method": "ping"})
        if tool == "drop":
            events = []
        self.stream(events, None)

    def result(self, m, res):
        return {"jsonrpc": "2.0", "id": m["id"], "result": res}

    def reply(self, status, body, ctype):
        self.send_response(status)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if body:
            self.wfile.write(body)

    def stream(self, messages, sid):
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        if sid:
            self.send_header("Mcp-Session-Id", sid)
        self.send_header("Connection", "close")
        self.end_headers()
        for msg in messages:
            self.wfile.write(b"event: message\r\nid: 1\r\n: a comment\r\ndata: " + json.dumps(msg).encode() +
                             b"\r\n\r\n")
            self.wfile.flush()
        self.close_connection = True


class UnixServer(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True

    def get_request(self):
        conn, _ = super().get_request()
        return conn, ("local", 0)


class TCPServer(http.server.ThreadingHTTPServer):
    daemon_threads = True


def serve(server):
    server.state = State()
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return server
