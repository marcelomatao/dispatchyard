// A tiny MCP server on stdin and stdout, for the stdio transport's tests.
// heartbeat answers; ping_first pings the client before answering; progress
// sends a progress notification first; split writes its answer in pieces,
// cutting a character in two; die exits without answering. Each start
// appends a line to the file named by its first argument.
import { appendFileSync } from "node:fs";

appendFileSync(process.argv[2]!, "start\n");
const send = (m: unknown) => (process as any).stdout.write(JSON.stringify(m) + "\n");
let buf = "";
let waitingPong: (() => void) | null = null;

(process as any).stdin.on("data", (chunk: any) => {
  buf += chunk.toString();
  let nl: number;
  while ((nl = buf.indexOf("\n")) >= 0) {
    const m = JSON.parse(buf.slice(0, nl));
    buf = buf.slice(nl + 1);
    if (!("method" in m)) {
      waitingPong?.();
      continue;
    }
    if (m.method === "initialize") {
      send({ jsonrpc: "2.0", id: m.id, result: { protocolVersion: "2025-11-25", capabilities: { tools: {} } } });
    } else if (m.method === "tools/call") {
      handle(m);
    }
  }
});

async function handle(m: any) {
  const tool = m.params.name;
  const result = { jsonrpc: "2.0", id: m.id, result: { content: [], structuredContent: {
    session_id: "s1", stale_at: "2026-12-18T10:00:00Z", args: m.params.arguments } } };
  if (tool === "die") (process as any).exit(0);
  if (tool === "ping_first") {
    await new Promise<void>((resolve) => { waitingPong = resolve; send({ jsonrpc: "2.0", id: "srv-1", method: "ping" }); });
  }
  if (tool === "progress") {
    send({ jsonrpc: "2.0", method: "notifications/progress", params: { progressToken: "t1", progress: 1, message: "{}" } });
  }
  if (tool === "split") {
    const b = Buffer.from(JSON.stringify(result) + "\n", "utf8");
    const cut = b.indexOf(0xc3) + 1; // inside the é of the argument
    (process as any).stdout.write(b.subarray(0, cut));
    setTimeout(() => (process as any).stdout.write(b.subarray(cut)), 20);
    return;
  }
  send(result);
}
