---
name: dispatchyard-testing
description: >-
  What each test layer means for Dispatchyard: unit tests for the domain with a fake
  clock, integration tests that run every storage test on both SQLite and Postgres and
  every gRPC and MCP path on a loopback server, contract tests for the MCP tools,
  admin API, CloudEvents and plugins, and e2e tests that start the real binary in
  local and cluster mode. Use when writing or running Dispatchyard tests.
---

# Dispatchyard testing

The general rules are in the `layered-tests` skill. This is how they apply here.

## Unit (no build tag)

- Domain packages (`lease`, `blocker`, `scheduler`, the views) are tested with
  in-memory fakes and an injected clock. Lease expiry, renewal, queue order and
  blocker deadlines are always tested by moving the fake clock, never by sleeping.
- Views are tested by replaying a list of events and checking the state they build.
  Replaying the same events twice must give the same state.
- The hash chain: a changed, removed or reordered event is detected.
- Signing: an answer verifies, and a changed answer, another blocker's answer or an
  older version of the same blocker's answer does not.
- Every package that starts goroutines calls `goleak.VerifyNone(t)`.

## Integration (`//go:build integration`)

- **Storage runs twice.** One shared suite in the storage package, run against a temp
  SQLite file and against Postgres. Postgres comes from `DISPATCHYARD_TEST_POSTGRES_DSN`;
  each test creates its own schema and drops it after. Without the variable the
  Postgres half skips locally with a message saying how to run it, and fails in CI
  (`CI=true`).
- Row-level security: a query as customer A never sees customer B's rows.
- Leader election: two schedulers on one Postgres, exactly one leads; stopping it
  hands over.
- The gRPC admin API and the MCP endpoint are served on `127.0.0.1:0` (or `bufconn`)
  and called through real clients.
- Plugins: a test plugin binary is built and started as a separate process, and the
  plugin contract suite runs against it.
- **Contracts** live here too: golden files for the MCP tool schemas, the admin API's
  OpenAPI file and every CloudEvents type. A change to a golden file is a contract
  change and must say so in the commit body. Golden files update only with
  `go test -tags=integration ./... -update`.

## E2E (`//go:build e2e`, under `test/e2e/`)

- Build `./cmd/dispatchyard` once per run into a temp dir.
- **Local mode:** start it with a temp data dir; check it opens no TCP port; connect an
  MCP client over stdio; register, take a lease, raise a blocker, answer it from the
  command line, check the signed answer arrives; stop with SIGTERM; restart and check
  the state is rebuilt from the log.
- **Cluster mode:** two brokers on one Postgres plus a node agent; kill the leader,
  check the standby takes over and no lease is lost or granted twice. Refuses to start
  without TLS.
- **Export and import:** a local log replays into Postgres with the same views.

## Before a push

```bash
make test-unit                                   # fast, while working
DISPATCHYARD_TEST_POSTGRES_DSN=postgres://... make test-integration
make check                                       # every layer, in order
```

A local Postgres for tests:

```bash
docker run --rm -d --name dy-pg -e POSTGRES_PASSWORD=test -p 55432:5432 postgres:18-alpine
export DISPATCHYARD_TEST_POSTGRES_DSN='postgres://postgres:test@127.0.0.1:55432/postgres?sslmode=disable'
```
