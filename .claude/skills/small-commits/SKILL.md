---
name: small-commits
description: >-
  How to size, split and write commits and pull requests: a target of
  HARNESS_SIZE_TARGET changed lines of non-test code per commit (200 by default),
  one change per commit, every commit green, and visible reasons for exceptions. Use
  before every commit, when planning how to implement a feature, when a commit guard
  refuses a commit for size, and when opening a pull request.
---

# Small commits

Reviewers can read a small commit properly; they skim a big one. Bugs survive in the
skimmed part. So every commit is small enough to review in one sitting, builds, and
passes its tests on its own.

## The target

- **At most `HARNESS_SIZE_TARGET` changed lines of non-test code per commit** (200
  unless the project's `harness.conf` says otherwise). Changed means added plus
  deleted. Tests, test data, docs, generated code and `go.sum` do not count.
- It is a target, not a law. When a commit genuinely cannot be split, add a trailer
  at the end of the message and the guard lets it through:

  ```
  Large-commit: generated protobuf stubs for the admin API, cannot be split
  ```

  The reason stays in history, so reviewers see the exception was a choice. "Did
  not have time to split" is not a reason.

## How to split

Plan the commits before writing code. The usual order:

1. **Preparatory refactor**, no behaviour change ("make the change easy").
2. **Types and interfaces**, with their unit tests.
3. **The implementation**, one behaviour per commit, each with its tests.
4. **Wiring**: config, flags, registration, the call site that turns it on.
5. **Docs**, when they are not already in the commits above.

Other splits that work: one storage backend per commit; read path before write path;
the feature behind a disabled flag first, then the commit that turns it on.

Each commit must build and pass the unit layer by itself (`git rebase -x 'make
test-unit' main` checks a whole branch). Never split by file type ("all the tests in
the last commit"): the test belongs with the behaviour it covers.

## Commit messages

```
lease: renew before the deadline instead of at it

Renewal now starts at two thirds of the lease time, so a slow broker
round trip cannot let a healthy lease expire. The margin is configurable.

Refs #42
```

- Subject: `<area>: <what it does>`, imperative, lower case after the colon, no full
  stop, 72 characters at most (the guard refuses longer). The area is the package or
  component.
- Body after a blank line: why, and anything a reviewer cannot see in the diff.
- Trailers last: `Refs #n`, `Tests-omitted: …`, `Large-commit: …`.

## Pull requests

- One change per pull request. A pull request may hold several small commits that
  build up that change; keep them as separate commits, do not squash a stack away.
- The description says what changed, why, the test layers it climbed and what was not
  tested (the template asks for each).
- Keep the branch current by rebasing, not by merging main into it.
