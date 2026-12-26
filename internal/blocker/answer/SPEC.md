# Signed answers: the byte formats, version 1

This file defines what the broker signs when it answers a blocker, so that a
client in any language can check an answer before the agent acts on it. The Go
code in this folder is the reference; `testdata/vectors.json` holds answers
every client must accept or refuse the same way.

## Building blocks

Every encoding below is a sequence of these, with nothing between them:

| Piece | Bytes |
| --- | --- |
| `str(s)` | the length of `s` in bytes, as a 4-byte big-endian unsigned integer, then the bytes of `s` (UTF-8 for text) |
| `count(n)` | `n` as a 4-byte big-endian unsigned integer |
| `time(t)` | the whole seconds of `t` since 1970-01-01T00:00:00Z as an 8-byte big-endian signed (two's complement) integer, then the nanoseconds within that second (0 to 999 999 999) as a 4-byte big-endian unsigned integer |

An empty or absent text field is `str("")`, four zero bytes. Every encoding
starts with `str(domain)`, a fixed text naming what it is and its version, so
bytes made for one purpose are never valid for another.

## The blocker's fingerprint

The fingerprint binds an answer to one version of one blocker. It is the
SHA-256 hash of:

```
str("dispatchyard blocker fingerprint v1")
str(blocker_id)
str(customer)
str(level)                  "A", "B", "C" or "D"
str(question)
str(holds_up)
count(number of options)    0 when the blocker has none
str(option)                 for each option, in order
count(number of evidence items)
for each evidence item, in order:
  time(seen_at)
  str(text)
  str(source)               str("") when it has none
```

The text fields are the blocker's text **as the broker recorded it**: masked,
so a secret the agent pasted is replaced by the mask's placeholder. For text the
mask did not change, that is the text the agent sent. `seen_at` is the instant
the agent gave, whatever its time zone; a client parsing the RFC 3339 string
must keep all nine digits of the fraction (Python's `datetime` keeps six, so
read the fraction from the string). The blocker's agent, session, raise time,
deadline, kind and repository are not part of it.

## The broker's key

The broker signs answers with Ed25519 (RFC 8032, the pure variant, no
pre-hash). Its key's id is `ak_` followed by the first 12 bytes of the SHA-256
hash of the 32-byte raw public key, in lower-case hex: 27 characters. A client
trusts a set of public keys by id, and recomputes each id from its key before
trusting it, so an id can never name another key.

The broker keeps the key as its raw 32-byte seed in a file of its own, mode
0600, and refuses to start on a file that group or others may use. Clients get
the public key and its id from the broker's key set (below).

A local broker makes its key, `answer.key`, in its data folder on its first
start. A cluster's brokers never make one: each reads the file named by the
`answer_key_file` setting, which must exist, since every broker of a cluster
must sign with the one key its clients trust. The operator makes it as 32
random bytes, as the master key, and gives it to every broker.

## The broker's key set

A broker publishes the public keys it signs answers with as a JSON document,
its key set:

```json
{"keys": [{"key_id": "ak_…", "alg": "Ed25519", "public_key": "<base64url>"}]}
```

`public_key` is the 32-byte raw public key in base64url (RFC 4648 section 5)
without padding; `alg` is always `Ed25519`. The set holds 1 to 16 keys, each
id once, and is at most 16 KiB; an object or key with any other field is
malformed. A client recomputes each id from its key and refuses the whole set
when any id is not its key's (`ParseKeySet` in Go). A broker lists the key it
signs with first.

The broker serves it, with `Content-Type: application/json`, to `GET` at the
path `/.well-known/dispatchyard-answer-keys`:

- in cluster mode, on its HTTPS listener, at the host of its MCP resource,
  with no token needed, since the keys are public: a client that reaches the
  MCP endpoint over TLS gets them from the same authenticated host;
- in local mode, on its MCP socket, to the socket owner's own processes.

A client fetches the set when it starts, or whenever an answer names a key id
it does not trust; an answer by a key outside the set is refused
(`ErrUnknownKey`), never trusted on its own word. A client may instead be
given the key ids, or the keys, to trust out of band, and then trusts only
those.

## What the broker signs

The broker signs these bytes with its key, and nothing else:

```
str("dispatchyard answer signature v1")
str(key_id)
str(blocker_id)
str(customer)
str(fingerprint)            the 32 raw bytes of the SHA-256 hash above
str(level)                  the blocker's level, "A" to "D"
str(option)                 str("") when no option was chosen
str(text)                   str("") when no text was written
str(answered_by)            how the answerer is shown
str(answerer_kind)          "person", "agent", "rule" or "judgment"
str(answerer_issuer)        an OpenID Connect issuer, "local", an agent token's issuer, or "dispatchyard"
str(answerer_subject)       their subject there: the OIDC sub, the local user id, the agent's client id,
                            the rule's id and version ("rul_…/2"), or the model
str(answerer_max_level)     the highest level they could answer, "A" to "D"
str(sign_in_method)         "oidc", "local-socket", "agent-token", "confirmed-rule" or
                            "checked-proposal"
str(sign_in_at)             when they signed in
str(answered_at)
str(expires_at)
```

Every time here is a string in exactly one form, RFC 3339 in UTC with whole
seconds and a `Z`, such as `2026-12-18T10:00:00Z` (20 characters). A client
puts the strings it received into the bytes as they are, without parsing and
reformatting them, and parses them only to compare them with its clock.

A person signs in with `oidc` (the time is the provider's `auth_time`) or, on
a local broker, `local-socket` (the time the socket's owner was checked). A
manager agent signs in with `agent-token` (the time its token was issued). A
rule and the judgment agent do not sign in: a rule's answer has
`confirmed-rule` and the time a person confirmed it, and the judgment agent's
has `checked-proposal` and the time the broker got its proposal. No other
pairing is valid. The broker masks the answer's text before it signs it,
as it masks a blocker's.

## The answer on the wire

`wait_for_answer` (version 1 of its output schema) sends the answer as an
object with `option`, `text`, `level`, `answered_by`, `answered_at`,
`expires_at` and `signature`. `option` or `text` is left out when it is empty;
at least one is there. `signature` is a token that carries the Ed25519
signature and the signed fields the schema has no place for:

```
"dya1." + base64url(payload)        RFC 4648 section 5, without padding
```

where `payload` is, with nothing after it:

```
str(key_id)
str(blocker_id)
str(customer)
str(fingerprint)            32 bytes
str(answerer_kind)
str(answerer_issuer)
str(answerer_subject)
str(answerer_max_level)
str(sign_in_method)
str(sign_in_at)
str(signature)              the 64-byte Ed25519 signature
```

The whole token is at most 4096 characters. A token with another prefix, with
padding or characters outside the base64url alphabet, with nonzero bits left
over in its last character, or whose payload is cut short or followed by more
bytes is malformed.

The token's `blocker_id`, `customer` and `fingerprint` are there so that a
client can say *why* an answer does not fit (another blocker, or changed
content). A client must not sign-check with them: it builds the signed bytes
from the blocker id it raised, the customer and the fingerprint it computes
itself from its own copy of the blocker, so an answer to anything else fails
the signature even if the comparisons were skipped.

## The blocker an answer covers

A client checks an answer against its own copy of the blocker, as the broker
recorded it: masked, with the customer the broker put it under. Version 2 of
`wait_for_answer` sends that copy. A call with `"output_version": "v2"` gets,
in every state, a `blocker` object with `customer`, `level`, `question`,
`holds_up`, `options` and `evidence` (each left out when there were none,
evidence items with `seen_at`, `text` and `source`), and `fingerprint`, the
fingerprint above in lower-case hex. Without `output_version`, or with `v1`,
the output is version 1's exactly.

A client keeps the copy from its first call, before any answer exists,
recomputes the fingerprint from it and compares it with `fingerprint`, and
checks that its text is what the agent raised apart from masked secrets
(`[masked:<kind>]`). It then checks every answer against that copy.

## Waiting for the answer, and asking again

Only the agent that raised a blocker may wait on it: the broker answers a
call from any other agent, or about another customer's blocker, exactly as
it answers one about a blocker that does not exist.

A `wait_for_answer` call is a bounded long poll. It returns `answered` the
moment the answer is recorded, `expired` once the blocker's deadline has
passed with none, and otherwise `pending` after the shorter of
`timeout_seconds` and the broker's own bound (25 seconds unless the broker
is set up otherwise; a `timeout_seconds` above it is cut to it). On
`pending` the agent calls again.

Delivery is idempotent, with no acknowledgement: a blocker gets one answer,
recorded once, and every call after that returns it again, the same signed
answer byte for byte, for as long as the agent asks. An acknowledgement
could itself be lost with the connection, and an agent that acknowledged
and then stopped before acting would have nothing to act on; asking again
is always safe, since the answer changes only when a person reverses it. So an agent whose
connection dropped at any point (before the answer, while waiting, after
the answer was recorded but before it arrived, or after it arrived) simply
calls again, on a new connection or MCP session if need be, and gets the
one answer. An agent acts on an answer at most once by remembering its
`signature`.

There is one exception. A person may reverse an answer, whoever gave it, by
signing another in its place. Every call from then on returns that one, with
its own `signature`, again the same byte for byte. The broker cannot take back
an answer an agent has acted on: an agent that wants to hear of a reversal
follows the `answer` kind with `subscribe`, where it is an event of type
`dev.dispatchyard.answer.reversed`, and asks again.

A call left open by a dropped connection can run on in the broker until
its wait runs out. A new call of the same agent for the same blocker ends
it and takes over, and the old call, if anyone still hears it, returns an
error saying so. An agent may have at most eight calls open at once.

## Answers by manager agents

A manager agent answers with the `answer` tool, over HTTPS with its agent
token; on a local broker's socket there is no manager agent, and the tool
refuses. The token's issuer and client id name the agent in the broker's
registry, which gives its registered name and customer. The broker records
the answer only when one of that agent's delegations, in force, covers the
blocker's agent and level, the blocker is not the manager's own, and its
level is one an agent may answer at all (level C). It decides
this from the blocker as it recorded it, within the same step that records
the answer, before it looks at whether the blocker is answered already, so
an agent no delegation covers learns nothing of where the blocker stands.
Another customer's blocker is refused exactly as one that does not exist.

The answer is signed with `answerer_kind` `agent`, `answered_by` the agent's
registered name, `answerer_issuer` and `answerer_subject` its token's issuer
and client id, `answerer_max_level` the delegation's level, never one the
agent claims, and `sign_in_method` `agent-token` at the token's `iat`; a
token without `iat` is refused. The agent that raised the blocker gets it
from `wait_for_answer` and checks it as any other.

## Answers by a rule or by the judgment agent

The broker itself answers a blocker of level A from a rule that a person
confirmed, when the blocker's kind, repository and options are the rule's.
The answer is signed with `answerer_kind` `rule`, `answerer_issuer`
`dispatchyard`, `answerer_subject` the rule's id and version, such as
`rul_…/2`, `answered_by` the same in words, and `answerer_max_level` `A`. The
broker's judgment agent, a model, answers up to level B, with `answerer_kind`
`judgment`, the same issuer, the model as subject and `answerer_max_level`
`B`. Neither is ever a person's answer: a guard that needs a person's yes
checks `answerer_kind`, or asks for level D.

These two kinds came after the first clients. A client that does not know them
refuses such an answer as malformed. No rule answers a blocker raised without
`kind` and `repo`, which such a client never sends.

## Checking an answer

A client acts on an answer only when every step below passes, in this order;
the first that fails says why (the names are the Go errors):

1. The answer object and its token are in the exact form above (`ErrMalformed`).
2. The token's key id is one the client trusts (`ErrUnknownKey`).
3. The token's blocker id and customer are the blocker the agent is waiting
   on (`ErrOtherBlocker`). An agent that does not know its customer id takes
   the token's: the blocker id, made at random by the broker, is what binds.
4. The fingerprint the client computes from its copy of the blocker equals the
   token's (`ErrChangedBlocker`).
5. The signature verifies over the signed bytes built from the client's own
   blocker id, customer and fingerprint and the answer's other fields
   (`ErrBadSignature`).
6. The answer's level is the blocker's, the answerer's kind may answer that
   level at all, and the answerer's highest level is at least that level and
   no higher than its kind may answer (`ErrNotAllowed`). A `person`
   may answer every level, A to D, an `agent` level C only, a `rule` level A
   only, and `judgment` levels A and B. Level D is only a person's.
7. The answer keeps the rules the broker signs by (`ErrInvalid`): the kind and
   sign-in method are a valid pair, the sign-in is no later than the answer
   plus one minute, there is an option or a text, an option is one of the
   blocker's, and the answer holds for between one second and seven days.
8. The answer was given no more than one minute after the client's clock
   (`ErrNotYetValid`), and the client's clock is before `expires_at`
   (`ErrExpired`).

## The event in the log

The broker records each answer it signs as an event of type
`dev.dispatchyard.answer.recorded`, schema version 1, whose subject is the
blocker's id, whose time is `answered_at` and whose actor is the answerer's
kind and name (`person:ana@example.com`). Its data is JSON with
`blocker_id`, `level`, `answered_by`, `answered_at`, `expires_at`,
`signature` (the token, as above) and `sealed`: the option, the text and the
reason given for the answer (masked), sealed with the customer's key and bound
to this answer's blocker and signature. Reading the event back gives the wire
answer again, which is checked as above.

A person's answer that reverses another is recorded in the same form as
`dev.dispatchyard.answer.reversed`, with `reverses` beside the rest: the
`kind` and `subject` of what gave the answer it replaces.

## Test vectors

`testdata/vectors.json` holds cases every client must give the same result
for: good answers, forged and altered ones, answers moved to another blocker
or customer, blockers whose evidence changed, answers checked out of their
time, at a level above the answerer's or one its kind may not answer, and
malformed ones. For each case the client builds the blocker from `blocker`,
checks its fingerprint against `fingerprint`, parses `answer`, checks it at
the time `now` trusting only `trusted_keys`, and must get `want`; `results`
says what each `want` means.
`testdata/clients/answers.json`, at the repository's root, holds these cases in
the form a client gets them over the wire, with more for the level limits, the
blocker's copy and the trusted keys; every client runs it (see its README).
`debug` holds the fingerprint input, the signed bytes and the token payload of
the first case in hex, for finding where an encoder differs.

The keys in the file are **test keys**, made from seeds that are in the file
itself. Nothing may trust them. The file is written by
`go test ./internal/blocker/answer -run TestVectorsFileIsCurrent -update`; a
change to it is a change to the format every client implements.
