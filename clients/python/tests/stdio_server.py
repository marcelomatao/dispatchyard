"""A tiny MCP server on stdin and stdout, for the stdio transport's tests.

heartbeat answers; ping_first pings the client before answering; progress
sends a progress notification first; die exits without answering. Each
start appends a line to the file named by its first argument, so a test can
count the restarts."""

import json
import sys

with open(sys.argv[1], "a") as f:
    f.write("start\n")


def send(m):
    sys.stdout.write(json.dumps(m) + "\n")
    sys.stdout.flush()


for line in sys.stdin:
    m = json.loads(line)
    if "method" not in m:
        continue  # the client's reply to our ping
    method, rid = m["method"], m.get("id")
    if method == "initialize":
        send({"jsonrpc": "2.0", "id": rid, "result": {
            "protocolVersion": "2025-11-25", "capabilities": {"tools": {}}, "serverInfo": {"name": "t"}}})
    elif method == "tools/call":
        tool = m["params"]["name"]
        if tool == "die":
            sys.exit(0)
        if tool == "ping_first":
            send({"jsonrpc": "2.0", "id": "srv-1", "method": "ping"})
            reply = json.loads(sys.stdin.readline())
            assert reply == {"jsonrpc": "2.0", "id": "srv-1", "result": {}}, reply
        if tool == "progress":
            send({"jsonrpc": "2.0", "method": "notifications/progress",
                  "params": {"progressToken": "t1", "progress": 1, "message": "{}"}})
        send({"jsonrpc": "2.0", "id": rid, "result": {
            "content": [], "structuredContent": {"session_id": "s1", "stale_at": "2026-12-18T10:00:00Z",
                                                 "args": m["params"]["arguments"]}}})
