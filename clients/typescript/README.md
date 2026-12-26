# TypeScript client

A small TypeScript client agents use to talk to a Dispatchyard broker over MCP. Like the Go SDK and the Python client, it checks every answer before handing it to the agent: an answer that is forged, moved to another blocker, changed on the way, expired or given by someone who may not answer the blocker's level never comes back from `waitForAnswer`.

It runs on Node 22 or newer, as ES modules, with no runtime dependencies: `node:crypto` verifies Ed25519. It uses no MCP SDK: it speaks the small part of MCP it needs itself. TypeScript 7.0.2 is its one dev dependency.

## Install

Nothing is published to npm yet. From a checkout of this repository:

```bash
cd clients/typescript
npm ci --ignore-scripts      # TypeScript only, from the lock file
npm run build                # ES modules and type declarations in dist/
```

An agent's project can then depend on the folder (`"dispatchyard": "file:../path/to/clients/typescript"`). Node 22 can also import `src/index.ts` directly, with its type stripping.

## Pin the broker's key

The client never fetches the broker's keys: the agent pins them in its configuration. A key is its id and the 32 raw bytes of the public key in standard base64. An operator reads them from the broker's key set at `/.well-known/dispatchyard-answer-keys` (where `public_key` is base64url without padding: convert it), or from the `key_id` the broker logs when it starts.

```ts
import { Client, parseKey, stdio } from "dispatchyard";

const key = parseKey("ak_<24 hex digits>", "<standard base64 of the 32 raw bytes>");
```

The client recomputes each id from its key and refuses (`BadKey`) a key under another id, of another size, or written in any form but standard base64 with its padding. An answer signed by any key it was not given is refused.

## Connect

```ts
const c = await Client.connect({
  endpoint: stdio("dispatchyard", ["mcp", "--socket", mcpSocketPath]),
  trustedKeys: [key],
});
```

Three endpoints:

| Endpoint | Broker | Notes |
| --- | --- | --- |
| `stdio(command, args)` | a local broker, through `dispatchyard mcp --socket <path>` started as a child process | the command is started again on each reconnect; it does not pass `subscribe`'s events on, so subscribe over `socket` |
| `socket(path)` | a local broker's MCP socket, `dispatchyard server --mcp-socket <path>` | streamable HTTP over the Unix socket; the broker serves only its own user's processes there |
| `https(url, token, { ca })` | a cluster's broker at its MCP resource URL, such as `https://broker.example.com/mcp` | `token` is your function giving the OAuth 2.1 access token, called before each request; only `https` URLs; `ca` trusts a private CA |

`clock` sets the clock answers are checked against (a `Date`, or nanoseconds since the epoch as a `bigint`), and `backoff: { initialMs, maxMs }` paces reconnecting. Calls may run side by side.

## The calls

```ts
const s = await c.register("deploy bot");
await c.heartbeat(s.sessionId, "running the tests");
const b = await c.raiseBlocker({
  sessionId: s.sessionId, question: "Deploy 2.3 to staging?", holdsUp: "the 2.3 release", level: "C",
  options: ["deploy", "wait"],
  evidence: [{ seenAt, text: "all 412 tests pass", source: "ci run 88" }],
});
const answer = await c.waitForAnswer(b);       // only an answer that passes every check
if (answer.option === "deploy") { /* ... */ }

await c.answer({ blockerId, reason: "the tests pass", option: "deploy" });   // a manager agent's answer, over https

await c.subscribe(["blocker", "answer"], handleEvent, { after: lastPosition, signal });

await c.withLease({ sessionId: s.sessionId, kind: "test", repo: "app", command: "make check" },
  () => runTests());                          // room for one heavy step
```

- **`raiseBlocker`** reads the broker's copy of the blocker at once and checks it is what was raised, apart from secrets the broker masks (`[masked:<kind>]`). Every answer is checked against that copy. A `Blocker` is plain data (`id`, `raised`, `copy`): keep it, as JSON, to wait again after a restart. Give `kind`, a short name for this kind of question, and `repo` too, so that a rule can answer it; they need a broker with version 3 of the tool.
- **`waitForAnswer`** resolves to a `Verified` answer: the option or text, who answered and how they signed in, and `signature`, the same for every delivery of the one answer; remember it to act on an answer at most once. A refused answer rejects with `AnswerRefused`, whose `verdict` names the check: `malformed`, `unknown_key`, `other_blocker`, `changed_blocker`, `bad_signature`, `not_allowed`, `invalid`, `not_yet_valid` or `expired`. `BlockerExpired` means the deadline passed with no answer.
- **Every call** takes `{ signal }`, an `AbortSignal` that stops it, a reconnect or a wait. `AbortSignal.timeout(ms)` does not keep Node running on its own; a call in flight does.
- **Evidence times** and deadlines are `Date`s, or RFC 3339 strings kept as given, to the nanosecond.
- **Leases.** `withLease` asks for a lease before a heavy step, runs the step while the lease is granted, and always releases it, however the step ends, even after its signal aborts. A queued lease is given up at once and rejects with `LeaseQueued` (`leaseId`, `reason`) without running the step, unless `wait` gives it that many milliseconds: `withLease` then hears of the grant through `subscribe` and runs the step once the lease is granted. When the wait ends first, or the lease's owner releases it meanwhile (`released` is then true), the step does not run and it rejects with `LeaseQueued`. Waiting needs the socket or https endpoint and a broker whose `subscribe` has the `lease` kind (version 2). A failing step's error is thrown as it is, even if the release fails too. `requestLease` and `release` are the plain calls. With `dir`, the step's working copy, the release also carries the size of the change made by the commits under the lease, read from git: commits, lines added and removed, and files touched. A count git cannot give, such as the lines of a binary file, is left out rather than sent as zero. The lease carries its `startToken`, which a step on a node agent's machine needs: run the step with `dispatchyard exec`, with the token in `DISPATCHYARD_START_TOKEN` (`START_TOKEN_ENV`). `requestLease` asks for output version 3, so it needs a broker that has it.
- **Events** from `subscribe` are the broker's word and are not signed: act on an answer only through `waitForAnswer`. `subscribe` runs until its signal stops it, the handler throws, or the client is closed.

## Reconnecting

After a dropped connection the client reconnects with backoff. `heartbeat` and `waitForAnswer` are asked again. `register`, `raiseBlocker`, `answer`, `requestLease` and `release` reject with `ConnectionLost`, since the broker may have acted on them. `subscribe` resumes after the last event it delivered. A broker's refusal of a call is a `ToolError`.

## Tests

```bash
cd clients/typescript
npx tsc --noEmit             # strict type check of src and test
npm test                     # unit tests and every shared fixture case
go build -o /tmp/dispatchyard ../../cmd/dispatchyard
DISPATCHYARD_BIN=/tmp/dispatchyard npm run test:integration
```

The workflow `client-typescript.yml` runs them on Node 22 and the newest LTS release. There is no `@types/node`, which is not an approved dependency: `src/node.d.ts` types the few parts of Node the client calls.

## The shared client fixtures

Before the client hands an answer to an agent it checks it as `internal/blocker/answer/SPEC.md` says. Its test suite runs every case in `testdata/clients/answers.json` (read from `../../testdata/clients/answers.json`), and its CI job fails on any case whose result is not the case's `verdict`. `testdata/clients/README.md` says what each case holds, the order of the checks and how the verdicts are named.

The client is stricter than the Go verifier in a few places, never looser: it refuses a line break in a pinned key, a JSON field the schema does not have, a lone surrogate in a text, and RFC 3339 times in the looser forms Go's parser also takes (a comma before the fraction, more than nine fraction digits, single-digit fields).
