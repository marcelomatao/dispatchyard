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
read the fraction from the string). The blocker's agent, session, raise time
and deadline are not part of it.

## The broker's key

The broker signs answers with Ed25519 (RFC 8032, the pure variant, no
pre-hash). Its key's id is `ak_` followed by the first 12 bytes of the SHA-256
hash of the 32-byte raw public key, in lower-case hex: 27 characters. A client
trusts a set of public keys by id, and recomputes each id from its key before
trusting it, so an id can never name another key.

The broker keeps the key as its raw 32-byte seed in a file of its own, mode
0600, and refuses to start on a file that group or others may use. Clients get
the public key and its id from the broker; how is a later task's.
