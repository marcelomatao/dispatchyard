---
name: go-style
description: >-
  How Go code is written in this project: Uber's Go style guide as the base, plus the
  wider community's practice (Effective Go, Go Code Review Comments, Google's Go style).
  Use when writing or changing any .go file, naming a package or type, designing an
  exported API, handling errors, starting goroutines, or setting up tests.
---

# Go style

The base is [Uber's Go style guide](https://github.com/uber-go/guide/blob/master/style.md)
(CC BY 4.0). Where it is silent, follow
[Effective Go](https://go.dev/doc/effective_go),
[Go Code Review Comments](https://go.dev/wiki/CodeReviewComments) and
[Google's Go style guide](https://google.github.io/styleguide/go/). The rules below are
our summary of those sources in our own words, with the points we enforce. When this
file and a linter disagree, the linter's config in the repository wins and this file
gets fixed.

Go is small on purpose. Code that fights the idiom is wrong, not "a different style".

## 1. Errors

- Handle every error. `_ = f()` and a bare `f()` that returns an error are bugs,
  unless a comment says why the error cannot matter.
- Wrap with context when you pass an error up: `fmt.Errorf("renew lease %s: %w", id, err)`.
  Use `%w`, never `%v`, so `errors.Is` and `errors.As` keep working. Keep the context
  short and leave out "failed to": the chain already says it failed.
- Pick the error kind by what the caller needs (Uber's table):

  | Caller must match it? | Message | Use |
  | --- | --- | --- |
  | no | fixed | `errors.New` |
  | no | built from values | `fmt.Errorf` |
  | yes | fixed | exported `var ErrX = errors.New(...)` |
  | yes | built from values | a custom error type |

- Match with `errors.Is` and `errors.As`, never `==` or a type assertion.
- Handle an error once: log it or return it, not both.
- Never return a typed nil pointer as an `error`; it is a non-nil interface.
- Use `errors.Join` to keep several errors (cleanup paths, fan-out).

## 2. Panics and exits

- No `panic` for errors a caller could handle. Panic only for programmer bugs that
  cannot happen if the code is correct (an impossible switch case).
- `os.Exit` and `log.Fatal` only in `main`, and only once. Uber's pattern: `main`
  calls `run() error` and exits on its result, so deferred cleanup still runs.
- No `init()` with side effects: no I/O, no network, no reading the environment,
  no starting goroutines. Registration into a local table is the one exception.

## 3. Context

- Every exported function that does I/O or may block takes `ctx context.Context`
  as its first parameter, and passes it down.
- Never store a context in a struct. Never use `context.Background()` inside a
  request path; that drops the caller's deadline and cancellation.
- `context.WithCancel` and `WithTimeout` are always followed by `defer cancel()`.

## 4. Goroutines and channels

- Never fire and forget. Every goroutine has a way to be told to stop and a way to
  be waited for: a context plus `sync.WaitGroup` or `errgroup`. Packages that start
  goroutines test for leaks with `go.uber.org/goleak`.
- Bound fan-out. No `for _, x := range items { go f(x) }` over input you do not control.
- Channels are unbuffered or have a size of one. Any other size needs a comment that
  says why that number, and what happens when it fills.
- Only the sender closes a channel. A long-running loop selects on `ctx.Done()`.
- `time.Tick` leaks; use `time.NewTicker` with `defer t.Stop()`.

## 5. Interfaces and types

- Accept interfaces, return concrete types. Declare an interface in the package
  that uses it, with only the methods it calls.
- Never take a pointer to an interface.
- Check interface compliance at compile time where it matters:
  `var _ http.Handler = (*Handler)(nil)`.
- A zero-value `sync.Mutex` is valid: do not use a pointer to one, do not copy a
  struct that holds one, and do not embed one in an exported struct (callers would
  get `Lock` and `Unlock`).
- Do not embed types in exported structs to "inherit" methods: it leaks the
  embedded API and freezes it. Write the delegating methods.
- Start enums at one (`iota + 1`), so the zero value means "unset", unless zero is
  the right default.
- Copy slices and maps at API boundaries when you keep them or hand out internal
  ones; otherwise the caller can change your state.
- Avoid mutable package-level variables. Inject dependencies, including the clock.

## 6. Time

- Use `time.Time` for instants and `time.Duration` for spans, never bare ints.
  When a wire format or config needs a number, put the unit in the field name
  (`TimeoutMillis`).
- Business logic never calls `time.Now()` directly. It takes a clock (a small
  interface or a `func() time.Time`), so tests control time.

## 7. Naming and layout

- Package names: short, lower case, one word, no `util`, `common`, `helpers`, no
  plurals. The package name is part of every exported name: `lease.New`, not
  `lease.NewLease`.
- Do not shadow built-in names (`len`, `error`, `string`, `new`).
- Unexported package-level vars and consts may start with `_` (Uber); error
  values start with `err`/`Err`.
- Group related declarations; order a file as: types, constructor, exported
  methods, unexported methods, helpers.
- Imports in two groups, standard library first, formatted by `goimports`.
- Reduce nesting: handle the error or special case first and return early; drop the
  `else` after a `return`.
- Keep lines readable (Uber's soft limit is 99 characters).
- No naked booleans in calls: `printInfo("foo", true /* isLocal */)` or, better, a
  named type.
- Initialise structs with field names. Use `var s T` for a zero value and `&T{}`
  for a pointer. A nil slice is a valid empty slice: return `nil`, check `len(s) == 0`.
- Name printf-style helpers with an `f` suffix so `go vet` checks their format strings.

## 8. Performance (only where it is measured to matter)

- `strconv` over `fmt` for converting numbers.
- Give `make` a capacity when you know the size.
- Do not convert the same string to `[]byte` in a loop.

## 9. Patterns

- **Table tests:** a slice of named cases and `t.Run(tc.name, ...)`. Keep the table
  simple: if cases need branches inside the loop, write separate tests.
- **Functional options** for constructors whose optional settings will grow:
  `New(addr string, opts ...Option)`. Not for two fixed arguments.

## 10. Tooling that enforces this

`gofmt`/`goimports`, `go vet`, and `golangci-lint` with at least errcheck, revive,
govet, staticcheck and goimports (Uber's base set), plus `govulncheck`. The
repository's `.golangci.yml` is the source of truth; the `static` test layer runs
all of them (see the `layered-tests` skill).
