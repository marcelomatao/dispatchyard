---
name: security-review
description: >-
  Security review for an open-source project: secrets, dependencies and the supply
  chain, input handling, authentication and authorization, network timeouts and
  limits, logging of sensitive data, and private disclosure. Use on any change that
  touches authentication, authorization, input parsing, network listeners, storage,
  dependencies, CI workflows or release tooling, and before every release.
---

# Security review

An open-source project's code, history and CI are public. Anything committed stays
in history forever, and anyone can read the code looking for a way in. Review with
that reader in mind.

## Secrets

- No secret, key, token, password, private certificate or real customer data in any
  commit, test fixture, log line, error message or issue. Throwaway keys for tests
  live under `testdata/` and are generated for the test, never copied from anywhere.
- If a secret is committed, rotating it is the fix. Rewriting history does not
  un-publish it.
- Config examples use obvious placeholders (`example.invalid`, `changeme`) and
  `.env.example`, never a real `.env`.

## Dependencies and supply chain

- Every new dependency is justified in the pull request: what it does, its licence
  (compatible with the project's), how maintained it is. Prefer the standard library.
- `go.sum` is committed; `govulncheck ./...` is clean for called code.
- CI actions are pinned to a full commit SHA with the version in a comment, workflows
  declare least-privilege `permissions:`, and no workflow runs untrusted pull-request
  code with secrets (`pull_request_target` is avoided).
- Releases are reproducible (`-trimpath`, pinned toolchain), signed, and ship an SBOM.

## Input and interfaces

- Every listener has read, write and idle timeouts and a body size limit.
- Every outbound call has a timeout and a bounded response read.
- Input from the network is parsed into typed structs with unknown fields rejected
  where the format allows; sizes, counts and nesting are bounded.
- SQL uses parameters only. Paths built from input are cleaned and checked to stay
  inside their root. No shelling out with input in the command line.
- Deserialisation of untrusted data never picks a type from the data.

## Identity and permissions

- Authentication is on by default; an insecure mode needs an explicit flag and logs a
  warning at every start.
- Every operation checks authorization on the server side, per object, not only per
  route. Deny by default.
- Tokens are verified (signature, issuer, audience, expiry) by a maintained library,
  never by hand.
- Compare secrets with `crypto/subtle.ConstantTimeCompare`. Randomness for anything
  security-related comes from `crypto/rand`.
- mTLS and TLS: TLS 1.2 minimum, no `InsecureSkipVerify` outside tests.

## Logging and errors

- Never log credentials, tokens, full request or response bodies, or personal data.
- Errors returned to clients do not reveal internals (paths, queries, stack traces).

## Disclosure

- Security problems are reported privately as `SECURITY.md` says, never in a public
  issue, pull request, commit message or test name, until a fix is released.
- A fix for an undisclosed problem goes in a commit whose message does not describe
  the exploit.

## Output

Same format as `go-review`: severity, file and line, why, fix. Anything CRITICAL
blocks the merge.
