---
name: layered-tests
description: >-
  The test ladder every change climbs: static checks, unit, integration, then
  end-to-end, always in that order, with a layer left out only when the reason is
  written down. Use when implementing any change, deciding which tests to add,
  running tests before a commit or push, reading a red guard about test layers, or
  reporting what was validated.
---

# Layered tests

A change is done when it has climbed every test layer that fits it, in order, and
the report says which layers ran, what they prove and what they cannot. The project's
guards check this mechanically (see "The guards" below), so skipping a layer fails
the push, not just a review.

## The layers

| # | Layer | Proves | Does not prove | Runs where |
| --- | --- | --- | --- | --- |
| 1 | **static** | formatting, vet, lint, tidy modules, no known vulnerable calls | any behaviour | every commit, push and CI |
| 2 | **unit** | one package's logic, with fakes for its edges and a fake clock | that the parts fit together | every commit, push and CI |
| 3 | **integration** | packages working with their real neighbours: a real database, a real gRPC server on a loopback listener, a real plugin process | the shipped binary, its flags and its wiring | push and CI |
| 4 | **e2e** | the built binary, started as a user starts it, driven through its public interfaces | production scale, other people's infrastructure | push and CI |

Each project maps these to commands in `harness.conf`. The project skill (for
example `dispatchyard-testing`) says what belongs in each layer for that project.

## Rules

1. **The order never changes.** Static, unit, integration, e2e. A later layer means
   nothing on top of a broken earlier one, so the first red layer stops the run.
2. **Leaving a layer out is allowed; leaving it out silently is not.** A project that
   has no integration or e2e tests yet lists the layer in `HARNESS_OMITTED_LAYERS` with
   the reason. When the first test of that layer lands, the line goes, in the same
   commit. A change that does not need a layer says so in the pull request, with why.
3. **New behaviour gets a unit test in the same commit.** Code changed in a package
   with no test changed beside it is refused at commit, unless the message says why
   in a `Tests-omitted:` trailer (a rename, a comment, generated code).
4. **Anything that crosses a boundary gets an integration test.** A storage change, a
   wire format, an RPC, a plugin contract, a migration, a config key: unit tests
   structurally cannot reach these. A change that looks internal but alters a schema,
   a default or a contract still needs the layer.
5. **Run the impacted tests while working; run every layer before pushing.** While
   iterating, run the packages and scenarios your change touches. The push runs the
   full ladder on the pushed commit; that is the gate.
6. **Name the instrument.** For each thing you changed, name the test that exercises
   it. A green suite that never touched your change proves nothing: that is a
   substituted layer, and it is worse than a skipped one because nothing goes red.
7. **Tests are additive.** A new test never edits a passing one into agreement. If an
   existing test has to change, that is a behaviour change: say so.
8. **No sleeping, no real clock, no shared state.** Inject the clock; wait on
   channels, not `time.Sleep`; give every test its own temp dir, database and port;
   use `t.Setenv`, never `os.Setenv`. A test that passes only on the day it was
   written is a bug.
9. **A dependency a test needs is set up, not skipped.** Locally, an integration test
   whose database is not configured may skip with a message that says how to run
   it. In CI (`CI=true`) the same condition fails, so a layer never turns green by
   skipping everything.
10. **Race detector on.** Unit and integration layers run with `-race`.

## Writing tests per layer (Go)

- **Unit:** plain `_test.go` files, no build tag, `-short` safe, table tests with
  `t.Run`, fakes declared in the test, `goleak.VerifyNone(t)` in packages that start
  goroutines. No network, no files outside `t.TempDir()`.
- **Integration:** files start with `//go:build integration`. Use real components on
  loopback: `net.Listen("tcp", "127.0.0.1:0")`, `bufconn` for gRPC, a temp SQLite file,
  a Postgres from a DSN in the environment. Name tests `TestIntegration…`.
- **E2E:** `//go:build e2e`, under `test/e2e/`. Build the binary once per run
  (`go build -o $TMPDIR/bin ./cmd/...`), start it as a subprocess with a temp data
  dir and free ports, wait for its health endpoint, drive it only through public
  interfaces, and stop it with a signal so shutdown is tested too.

## The guards

| Guard | When | What it refuses |
| --- | --- | --- |
| `scripts/guards/check-commit.sh` | commit-msg hook, pre-push, CI | code changed with no test in the same package (no `Tests-omitted:` reason); oversized commits |
| `scripts/guards/test-layers.sh` | pre-push, CI | a red layer; a layer with no tests that is not listed as omitted; a layer listed as omitted that has tests |
| CI workflow | every pull request and push to main | the same checks, so a commit made with `--no-verify` or without the hooks is still caught |

Install the hooks once per clone with `make hooks`. When a guard blocks you, read its
message: it names the rule and the fix. Do not rewrite the command to get around it.
The only per-push override is `HARNESS_ALLOW_RED_PUSH=1 git push …`, and the pull
request must say why.

## Reporting

The report names each layer and its result, with counts:

```
static: passed. unit: 42 passed (-race). integration: 6 passed against SQLite and
Postgres 17. e2e: omitted (no binary yet, listed in harness.conf).
Instrument for the lease renewal change: TestIntegrationLeaseRenew.
Not tested: behaviour with two brokers sharing a database (needs the cluster e2e).
```

"Tests pass" without numbers, the instrument and the gaps is not a report. See the
`done-verifier` skill.
