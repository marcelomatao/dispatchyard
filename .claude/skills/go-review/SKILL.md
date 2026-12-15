---
name: go-review
description: >-
  Strict review of a Go change before it is committed or merged: errors, context,
  goroutine lifetimes, channels, interfaces, nil traps, defer, HTTP and gRPC
  timeouts, database handles, tests and modules. Use on every change to a .go file,
  go.mod or go.sum, and when asked to review a Go pull request or commit.
---

# Go review

The default verdict is **block**. "It compiles" and "the tests pass" are not the bar.
The bar is: errors are handled where they should be and keep their chain, every
goroutine has a known lifetime, context reaches every blocking call, the exported API
is honest, and the race detector is clean. Style rules are in the `go-style` skill;
this skill is the checklist that gates a change. Security findings go to the
`security-review` skill.

## How to review

1. Read the whole diff, then the whole of each file it touches, its tests and `go.mod`.
2. Note the Go version in `go.mod`: it decides which idioms apply (loop variables are
   per-iteration from 1.22, `errors.Join` from 1.20, `slices`/`maps` from 1.21).
3. Walk every section below. Skip none.
4. Run the tools in the last section. A review without their output is not finished.
5. Only lines the diff adds or changes can block. Problems in untouched code are
   listed as follow-ups.

## Checklist

**Errors.** CRITICAL: an ignored error; `panic` for a recoverable condition in library
code; a typed nil returned as `error`. HIGH: `return err` with no context across
package boundaries; `%v` instead of `%w`; `==` or a type assertion on errors; an
error logged and then ignored; an error message that carries secrets or personal data.

**Exit and init.** HIGH: `os.Exit`/`log.Fatal` outside `main`; `init()` doing I/O;
`recover()` that swallows a panic without logging it.

**Context.** CRITICAL: an exported I/O function with no `ctx` first parameter. HIGH:
`context.Background()` in a request path; context kept in a struct; `ctx` accepted
but not passed on; `WithCancel`/`WithTimeout` without `defer cancel()`.

**Goroutines.** CRITICAL: a goroutine with no stop signal or no wait; a send with no
receiver or a receive on a channel nobody closes; `wg.Add` inside the goroutine;
`log.Fatal` in a goroutine. HIGH: unbounded fan-out; sleep-based polling instead of a
ticker plus `ctx.Done()`.

**Channels.** CRITICAL: the receiver closes; a send can hit a closed channel. HIGH: a
buffer size with no stated reason; an exported channel with no word on who closes it.

**Interfaces and types.** HIGH: an interface declared beside its only implementation
instead of by its consumer; `any` in a public API where a concrete type or a generic
fits; a mutex copied by value. MEDIUM: an interface wider than its consumers use;
returning an interface where the concrete type works.

**Nil and zero values.** CRITICAL: writing to a nil map. HIGH: dereferencing a
pointer that can be nil after a `(nil, nil)` return.

**Defer and cleanup.** HIGH: `defer` inside a loop (extract a function); a writer's
`Close` error ignored; `resp.Body.Close()` missing on any path.

**Slices, maps, strings.** CRITICAL: `string(i)` for an int (vet catches it; if it
reached review, vet is not running). HIGH: depending on map iteration order; keeping
a caller's slice without copying.

**Concurrency primitives.** CRITICAL: atomic writes mixed with plain reads of the same
variable. HIGH: `time.Tick`; a timer never stopped.

**HTTP and gRPC.** CRITICAL: `http.Get`/`http.Post` or a client without `Timeout`; a
server without a panic-recovery middleware or interceptor. HIGH: no `ReadHeaderTimeout`
on a server; a response body read without `io.LimitReader`; an RPC with no client
deadline; `DeadlineExceeded` and `Canceled` treated the same in retry logic; a stream
not drained on error.

**Database.** CRITICAL: `rows.Close()` not deferred right after a successful query; a
transaction whose rollback is not deferred; a pool connection not released on every
path; SQL built by string concatenation with outside input. HIGH: `rows.Err()`
unchecked; `sql.ErrNoRows` not told apart from real errors; a network call inside an
open transaction; pool limits not set.

**Logging.** HIGH: `fmt.Print*` for diagnostics; tokens or full bodies in logs;
library code that fixes its own log level or output.

**Configuration, not constants.** HIGH: a value another deployment would want
different (an endpoint, a limit, a tenant, a threshold) baked into source. A named
constant is not enough: the test is whether an operator can change it without a
rebuild.

**Tests.** CRITICAL: a test that never asserts; `os.Setenv` in a parallel test (use
`t.Setenv`). HIGH: `time.Sleep` to wait for async work; business logic reading the
real clock; concurrent code without a `-race` run; a test that reaches the network or
a real service without being in the integration or e2e layer. MEDIUM: golden files
with no `-update` flag; a table loop without `t.Run`.

**Modules.** CRITICAL: `go.sum` missing or out of date. HIGH: a `replace` to a fork
with no linked issue; a pseudo-version or pre-release in a release; a `go` directive
lower than the features used. MEDIUM: `go mod tidy` would change something.

## Tools to run

```bash
go build ./...
go vet -tags=integration,e2e ./...
gofmt -l . ; goimports -l .          # any output is a finding
golangci-lint run ./...               # uses the repository's .golangci.yml
go test -race -count=1 ./...
go mod tidy -diff                     # Go 1.23+
govulncheck ./...
```

A vet finding is HIGH. A race report is CRITICAL: quote it. A govulncheck hit on a
called function is CRITICAL. A formatting diff is MEDIUM.

## Output

One block per finding:

```
[CRITICAL|HIGH|MEDIUM|LOW] Title
File: path/to/file.go:42
Code: the offending line
Why:  the concrete failure (leak, race, lost error, hang, panic)
Fix:  the corrected code, when it fits in a few lines
```

End with a count per severity and a verdict:

- **Block:** any CRITICAL, or five or more HIGH, in lines the diff touches.
- **Fix first:** one to four HIGH.
- **Pass:** only MEDIUM or LOW.

If nothing is wrong, say so in one line. Boring Go is the goal.
