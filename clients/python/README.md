# Python client

A small Python client agents use to talk to a Dispatchyard broker over MCP. Like the Go SDK, it checks every answer before handing it to the agent: an answer that is forged, moved to another blocker, changed on the way, expired or given by someone who may not answer the blocker's level never comes back from `wait_for_answer`.

It needs Python 3.11 or newer and one library, `cryptography`, for Ed25519. It uses no MCP SDK: it speaks the small part of MCP it needs itself.

## Install

Nothing is published to PyPI yet. From a checkout of this repository:

```bash
cd clients/python
python -m pip install --require-hashes --no-deps -r requirements.txt   # cryptography, cffi, pycparser, each hash checked
python -m pip install --no-deps .                                     # or put src/ on PYTHONPATH
```

`requirements.txt` pins each dependency to one version, with the SHA-256 of every file PyPI publishes for it.

## Pin the broker's key

The client never fetches the broker's keys: the agent pins them in its configuration. A key is its id and the 32 raw bytes of the public key in standard base64. An operator reads them from the broker's key set at `/.well-known/dispatchyard-answer-keys` (where `public_key` is base64url without padding: convert it), or from the `key_id` the broker logs when it starts.

```python
import dispatchyard

key = dispatchyard.parse_key("ak_<24 hex digits>", "<standard base64 of the 32 raw bytes>")
```

The client recomputes each id from its key and refuses (`BadKey`) a key under another id, of another size, or written in any form but standard base64 with its padding. An answer signed by any key it was not given is refused.

## Connect

```python
c = dispatchyard.Client(
    dispatchyard.stdio("dispatchyard", "mcp", "--socket", mcp_socket_path),
    trusted_keys=[key],
).connect()
```

Three endpoints:

| Endpoint | Broker | Notes |
| --- | --- | --- |
| `stdio(command, *args)` | a local broker, through `dispatchyard mcp --socket <path>` started as a child process | the command is started again on each reconnect; it does not pass `subscribe`'s events on, so subscribe over `socket` |
| `socket(path)` | a local broker's MCP socket, `dispatchyard server --mcp-socket <path>` | streamable HTTP over the Unix socket; the broker serves only its own user's processes there |
| `https(url, token)` | a cluster's broker at its MCP resource URL, such as `https://broker.example.com/mcp` | `token` is your function returning the OAuth 2.1 access token, called before each request; only `https` URLs; `ssl_context=` trusts a private CA |

`Client(..., clock=...)` sets the clock answers are checked against (nanoseconds since the epoch, or an aware `datetime`), and `backoff=Backoff(initial, most)` paces reconnecting. The client may be used from several threads.

## The calls

```python
s = c.register("deploy bot")
c.heartbeat(s.session_id, doing="running the tests")
b = c.raise_blocker(
    s.session_id, "Deploy 2.3 to staging?", "the 2.3 release", "C",
    options=["deploy", "wait"],
    evidence=[dispatchyard.Evidence(seen_at, "all 412 tests pass", "ci run 88")],
)
answer = c.wait_for_answer(b)          # only an answer that passes every check
if answer.option == "deploy":
    ...

c.answer(blocker_id, "the tests pass", option="deploy")   # a manager agent's answer, over https

c.subscribe(["blocker", "answer"], handle_event, after=last_position, stop=stop_event)

with c.lease(s.session_id, "test", "app", "make check"):   # room for one heavy step
    run_tests()
```

- **`raise_blocker`** reads the broker's copy of the blocker at once and checks it is what was raised, apart from secrets the broker masks (`[masked:<kind>]`). Every answer is checked against that copy. A `Blocker` is plain data (`id`, `raised`, `copy`): keep it to wait again after a restart. Give `kind`, a short name for this kind of question, and `repo` too, so that a rule can answer it; they need a broker with version 3 of the tool.
- **`wait_for_answer`** returns a `Verified` answer: the option or text, who answered and how they signed in, and `signature`, the same for every delivery of the one answer; remember it to act on an answer at most once. A refused answer raises `AnswerRefused`, whose `verdict` names the check: `malformed`, `unknown_key`, `other_blocker`, `changed_blocker`, `bad_signature`, `not_allowed`, `invalid`, `not_yet_valid` or `expired`. `BlockerExpired` means the deadline passed with no answer; `timeout=` bounds the wait.
- **Evidence times** and deadlines are aware `datetime`s, or RFC 3339 strings kept as given, to the nanosecond.
- **Leases.** `lease` asks for a lease before a heavy step, holds it for the `with` block and always releases it, however the block ends. A queued lease is given up at once and raises `LeaseQueued` (`lease_id`, `reason`) before the block runs, unless `wait=` gives it that many seconds: the helper then hears of the grant through `subscribe` and runs the block once the lease is granted. When the wait ends first, or the lease's owner releases it meanwhile (`released` is then true), the block does not run and `LeaseQueued` is raised. Waiting needs the socket or https endpoint and a broker whose `subscribe` has the `lease` kind (version 2). An exception from the block is raised as it is, even if the release fails too. `with_lease(..., step)` does the same around a function and returns its result; `request_lease` and `release` are the plain calls. With `repo_dir=`, the step's working copy, the release also carries the size of the change made by the commits under the lease, read from git: `commits`, `lines_added`, `lines_removed` and `files`. A count git cannot give, such as the lines of a binary file, is left out rather than sent as zero. The lease carries its `start_token`, which a step on a node agent's machine needs: run the step with `dispatchyard exec`, with the token in `DISPATCHYARD_START_TOKEN`. `request_lease` asks for output version 3, so it needs a broker that has it.
- **Events** from `subscribe` are the broker's word and are not signed: act on an answer only through `wait_for_answer`. `subscribe` runs until `stop` is set, the handler raises, or the client is closed.

## Reconnecting

After a dropped connection the client reconnects with backoff. `heartbeat` and `wait_for_answer` are asked again. `register`, `raise_blocker`, `answer`, `request_lease` and `release` raise `ConnectionLost`, since the broker may have acted on them. `subscribe` resumes after the last event it delivered. A broker's refusal of a call is a `ToolError`.

## Tests

```bash
cd clients/python
PYTHONPATH=src python -m unittest discover -s tests -v       # unit tests and every shared fixture case, answers and leases
go build -o /tmp/dispatchyard ../../cmd/dispatchyard
DISPATCHYARD_BIN=/tmp/dispatchyard PYTHONPATH=src python -m unittest discover -s tests/integration -v
```

The workflow `client-python.yml` runs both on Python 3.11 and the newest stable release.

## The shared client fixtures

Before the client hands an answer to an agent it checks it as `internal/blocker/answer/SPEC.md` says. Its test suite runs every case in `testdata/clients/answers.json` (read from `../../testdata/clients/answers.json`), and its CI job fails on any case whose result is not the case's `verdict`. `testdata/clients/README.md` says what each case holds, the order of the checks and how the verdicts are named.

The client is stricter than the Go verifier in a few places, never looser: it refuses a line break in a pinned key, a JSON field the schema does not have, a lone surrogate in a text, and RFC 3339 times in the looser forms Go's parser also takes (a comma before the fraction, more than nine fraction digits, single-digit fields).
