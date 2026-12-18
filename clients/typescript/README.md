# TypeScript client

A small TypeScript client with the same answer checks as the Go SDK, tested against the shared client fixtures in its own CI job.

## The shared client fixtures

Before the client hands an answer to an agent it checks it as `internal/blocker/answer/SPEC.md` says. Its test suite runs every case in `testdata/clients/answers.json` (read from `../../testdata/clients/answers.json`), and its CI job fails on any case whose result is not the case's `verdict`. `testdata/clients/README.md` says what each case holds, the order of the checks and how the verdicts are named.
