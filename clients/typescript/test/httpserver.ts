// A small streamable HTTP MCP server for the transport's tests, on a Unix
// socket or on loopback over TLS. Tools: heartbeat answers; progress and
// ping_first send a notification or a ping before the response; json
// answers with application/json; drop ends the stream before the response;
// forget forgets the session.
import * as http from "node:http";
import * as https from "node:https";

export class State {
  requests: [string | undefined, any, any][] = [];
  sessions = new Set<string>();
  next = 0;
}

export function handler(st: State) {
  return (req: any, res: any) => {
    let body = "";
    req.on("data", (c: any) => (body += c));
    req.on("end", () => {
      const sid = req.headers["mcp-session-id"];
      if (req.method === "DELETE") {
        st.sessions.delete(sid);
        return res.writeHead(200).end();
      }
      const m = JSON.parse(body);
      st.requests.push([m.method, req.headers, m]);
      const stream = (msgs: any[], newSid?: string) => {
        res.writeHead(200, { "Content-Type": "text/event-stream", ...(newSid ? { "Mcp-Session-Id": newSid } : {}) });
        for (const msg of msgs) res.write(`event: message\r\nid: 1\r\n: a comment\r\ndata: ${JSON.stringify(msg)}\r\n\r\n`);
        res.end();
      };
      if (m.method === "initialize") {
        const s = `sess-${++st.next}`;
        st.sessions.add(s);
        return stream([{ jsonrpc: "2.0", id: m.id, result: { protocolVersion: "2025-11-25", capabilities: {} } }], s);
      }
      if (!st.sessions.has(sid)) return res.writeHead(404).end("session not found");
      if (!("method" in m) || !("id" in m)) return res.writeHead(202).end();
      const tool = m.params.name;
      const out = { jsonrpc: "2.0", id: m.id, result: { content: [], structuredContent: {
        session_id: "s1", stale_at: "2026-12-18T10:00:00Z", args: m.params.arguments } } };
      if (tool === "json") return res.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify(out));
      if (tool === "forget") st.sessions.delete(sid);
      if (tool === "drop") return stream([]);
      if (tool === "unavailable") return res.writeHead(503).end();
      const pre = tool === "progress"
        ? [{ jsonrpc: "2.0", method: "notifications/progress", params: { progressToken: "t1", progress: 1, message: "{}" } }]
        : tool === "ping_first" ? [{ jsonrpc: "2.0", id: "srv-1", method: "ping" }] : [];
      stream([...pre, out]);
    });
  };
}

export function serveSocket(path: string): Promise<[any, State]> {
  const st = new State();
  const srv = (http as any).createServer(handler(st));
  return new Promise((resolve) => srv.listen(path, () => resolve([srv, st])));
}

export function serveTLS(key: string, cert: string): Promise<[any, State, number]> {
  const st = new State();
  const srv = (https as any).createServer({ key, cert }, handler(st));
  return new Promise((resolve) => srv.listen(0, "127.0.0.1", () => resolve([srv, st, srv.address().port])));
}
