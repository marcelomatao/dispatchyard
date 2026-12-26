# Shared client fixtures

`answers.json` holds the cases every Dispatchyard client must handle the same way
before it hands a blocker's answer to an agent: the Go SDK (`sdk/go`), the Python
client (`clients/python`) and the TypeScript client (`clients/typescript`). The byte
formats are in `internal/blocker/answer/SPEC.md`; this file says how to run the
fixtures against a client.

The keys in the file are **test keys**. Their seeds (`test_only_seed`) are in the
file so that anyone can sign new cases with them, which means nothing may ever
trust them.

## What is in the file

| Field | What it holds |
| --- | --- |
| `verdicts` | every verdict, in the order a client checks, with its meaning |
| `keys` | the test keys: `id`, `public_key` (standard base64 of the 32 raw bytes) and `test_only_seed` (hex) |
| `cases` | answers to check |
| `raised_cases` | a broker's copy of a blocker, to compare with what the agent raised |
| `key_cases` | keys a client is configured to trust, which it must accept or refuse |

### `cases`

Each case is an agent waiting on a blocker it raised:

- `blocker_id`: the id `raise_blocker` returned, which the agent waits on.
- `blocker`: the `blocker` object of `wait_for_answer`'s output, version 2, as the
  broker sends it (`customer`, `level`, `question`, `options`, `holds_up`,
  `evidence`, `fingerprint`).
- `answer`: the `answer` object of `wait_for_answer`'s output.
- `trusted_keys`: the keys the client is configured with, `id` and `public_key`.
  It may be empty.
- `now`: the client's clock, RFC 3339.
- `verdict`: what the client must decide.

A client runs a case in this order, and the first step that fails gives the verdict:

1. Build the trusted key set from `trusted_keys`.
2. Read `blocker`: a field out of its schema's form (a level not `A` to `D`, an empty
   question, a time that is not RFC 3339, a fingerprint that is not 64 lower-case hex
   digits) is `malformed`. Compute the blocker's fingerprint from `blocker_id` and
   the copy; one that is not `fingerprint` is `changed_blocker`.
3. Read `answer` and its token: `malformed` for anything not in the exact form.
4. Check the answer against the blocker, steps 2 to 8 of "Checking an answer" in
   SPEC.md: `unknown_key`, `other_blocker`, `changed_blocker`, `bad_signature`,
   `not_allowed`, `invalid`, `not_yet_valid`, `expired`.
5. Otherwise the verdict is `accept`.

The level limits are fixed in code: a person may answer every level, a manager agent
level C only, a rule level A only and the broker's judgment agent levels A and B, and the
answerer's highest level must be at least the blocker's level and no higher than its kind
may answer. An admin answers nothing: a
token for one names no level, so it is `malformed`.

### `raised_cases`

Each is a broker's copy of a blocker (`blocker_id`, `blocker`) and what the agent sent
to `raise_blocker` (`raised`). The verdict is `accept` when the copy is consistent
(as in step 2 above) and is what was raised, and `changed_blocker` otherwise. The copy
is what was raised when it has the same level, the same number of options and evidence
items in the same order, each evidence time the same instant (the broker sends it in
UTC, keeping all nine digits of the fraction), and each text the same, except that a
masked secret shows as a marker `[masked:<kind>]` (`<kind>` is lower-case letters,
digits and `-`), which stands for one or more characters of what was raised. A source
the agent left out is left out of the copy.

A client cannot tell from the marker what it hid, so the check catches a copy that
says something else, not a broker that masks too much.

### `key_cases`

A client recomputes each key's id before trusting it: `ak_` and the first 12 bytes of
the SHA-256 hash of the 32 raw bytes, in lower-case hex. A key whose id is not that,
that is not 32 bytes, or that is not standard base64 is `refused` when the client is
configured; otherwise `accept`.

## Running the fixtures in a client

Each client's CI job reads `testdata/clients/answers.json` from the repository root
(the clients live in the same repository), runs every case of the three lists with the
client's own code, and fails on any case whose result is not its `verdict`, naming the
case. A client maps its own errors to the verdict names; the Go SDK's names are the
verdicts themselves (`verify.Reason`).

- Go SDK: `go test ./sdk/go/...` runs them, in the unit layer.
- Python client (P1-24): its CI job runs its test suite from `clients/python`, which
  reads `../../testdata/clients/answers.json`.
- TypeScript client (P1-25): its CI job runs its test suite from
  `clients/typescript`, which reads `../../testdata/clients/answers.json`.

Times need care in Python: `datetime` keeps six digits of a fraction, so read the
nanoseconds of an evidence time from the string. A client compares answer times as
the exact strings it received and puts them in the signed bytes unchanged.

## `leases.json`

The cases every client's lease helper (hold a lease for the length of a step and
always release it) must handle the same way. Each case says what a fake broker answers
`request_lease` and `release` with (`result`, the tool's structured result, or
`error`, a refusal with that message), what the step does (`succeeds`, `fails` with an
error the test makes, or `throws`: a panic in Go, an exception in Python and
TypeScript), and what must follow: whether the step ran (`step_runs`), the one
`release` call's `lease_id` (`released`, empty for none), and the helper's `result`,
from the meanings listed in the file. A queued case also names the `reason` the
helper's error must carry. The helper asks for the lease once, with the step's
`session_id`, `kind`, `repo` and `command`.

`wait_cases` are cases of the helper given a wait (`wait_ms`), in each client's own
unit of time: Go's `RequestLeaseInput.Wait`, Python's `wait` in seconds, TypeScript's
`wait` in milliseconds. A helper given a wait subscribes to the `agent` and `lease`
kinds before it asks for the lease, and sends heartbeats for the step's session until
the subscription delivers its first event, so that no event about the lease can come
before the subscription starts. Once the lease is queued, the helper runs the step when
an event of type `dev.dispatchyard.lease.granted` names the lease as its `subject`. It
sends no release, and raises its queued error with the event's `reason`, when an event
of type `dev.dispatchyard.lease.released` does. It releases the lease and raises its
queued error with the queued answer's `reason` when the wait ends first. The lease the
step gets carries the `start_token` of `request_lease`'s answer, if it has one, even
when the step waited for its grant. Every client asks `request_lease` for output
version `v3`, which gives the start token.

The test's fake broker keeps a log of events, at positions from 1:

- `heartbeat` adds an event of kind `agent`, type `dev.dispatchyard.agent.heartbeat`,
  for the session, and answers with the session;
- `request_lease` adds the case's `events`, in order, and answers as the case says;
- `subscribe` starts after its `_meta` `after`, or, with none, after the log's last
  position when the call comes. It sends the events after that of the kinds asked for,
  each as a progress notification, and answers at once with the log's last position.

The file is written by hand; it holds no keys.

## `changes.json`

The repositories every client's lease helper must measure the same way when it is
given the step's working copy. For each case, a client's test makes a repository
with one commit holding `README.md` of two lines (or, with `not_a_repository`, an
empty folder), runs a step under a lease that makes the case's `steps` in order, and
checks the `change` its release sends: exactly those counts, a count left out of the
case left out of the release, and `null` for a release with no `change` at all.

| Step | What it does |
| --- | --- |
| `{"write": path, "lines": n}` | writes the file with `n` lines, `line 1` to `line n` |
| `{"binary": path}` | writes the 256 byte values in order |
| `{"delete": path}` | removes the file |
| `{"commit": message}` | commits every change |
| `{"rewrite": message}` | starts a new history (`git checkout --orphan`) and commits every file in it |

Commits are counted from the commit the working copy was on when the lease was
granted to the one it is on at release; files and lines come from
`git diff --numstat --no-renames` between the two.

## Changing the fixtures

`answers.json` is written by
`go test ./internal/blocker/answer -run TestClientFixturesFileIsCurrent -update`,
from `internal/blocker/answer/testdata/vectors.json` and the extra cases in
`internal/blocker/answer/clients_cases_test.go`. The broker's own `answer.Verify`
must give every case its verdict (`TestClientFixturesAgreeWithVerify`), so the
fixtures cannot drift from the broker. A change to the file is a change every client
must follow.
