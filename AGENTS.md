# Working in this repository

This file is for anyone writing code here, people and coding agents alike. The first
part is the shared open-source harness; the second part is about this project.

## How work is done

1. **Plan the commits before the code.** Each commit is one small change that builds
   and passes its tests on its own. The target is `HARNESS_SIZE_TARGET` changed lines
   of non-test code per commit (see `harness.conf`). Skill: `small-commits`.
2. **Write Go the way the style guide says.** Uber's Go style guide is the base.
   Skill: `go-style`.
3. **Climb the test ladder, in order:** static, unit, integration, e2e. A layer is
   either tested or listed as omitted with the reason. Skill: `layered-tests`.
4. **Review before you commit.** Skills: `go-review`, and `security-review` for
   anything that touches identity, input, storage, dependencies or CI.
5. **Prove it before you say done.** Raw output, a real behaviour check and what was
   not verified. Skill: `done-verifier`.
6. **This repository is public.** Never commit secrets, keys, personal data,
   internal hostnames or anything from a private system. Report security problems
   privately, as `SECURITY.md` says.

## Skills

The skills live in `.claude/skills/<name>/SKILL.md`. Agents that read skills load them
by their description; anyone else can read them as plain Markdown.

| Skill | Use it when |
| --- | --- |
| `go-style` | writing or changing Go code |
| `go-review` | reviewing a Go change before commit or merge |
| `layered-tests` | deciding, writing or running tests; reporting validation |
| `small-commits` | planning, splitting and writing commits and pull requests |
| `done-verifier` | about to say a change is done |
| `security-review` | identity, input, storage, dependencies, CI and releases |

The project's own skills are listed in the project section below.

## Guards

The rules that a program can check are checked by one, because a rule in a document
gets forgotten under pressure and a guard does not. Install them once per clone:

```bash
make hooks        # sets core.hooksPath=.githooks for this clone only
```

| Guard | Fires at | Refuses |
| --- | --- | --- |
| `scripts/guards/check-commit.sh` | commit, push, CI | a subject over 72 characters; more non-test lines than the target with no `Large-commit:` reason; code changed with no test in the same package and no `Tests-omitted:` reason |
| `scripts/guards/test-layers.sh` | push, CI | a red layer (later layers do not run); a layer with no tests that `harness.conf` does not list as omitted; a layer listed as omitted that has tests |
| `scripts/guards/secret-scan.sh` | commit, push, CI (every commit in the history) | anything gitleaks reads as a secret, unless the project's reviewed `.gitleaks.toml` allows that path; findings are printed redacted, and no trailer skips it |
| `.github/workflows/harness.yml` | pull request, push to main | the same checks, so `--no-verify` does not get a change merged |

When a guard blocks you, read its message: it names the rule and the fix. Do not
reshape the command to slip past it. The exceptions are visible and per change:

| Exception | How |
| --- | --- |
| a commit that cannot be split | `Large-commit: <reason>` trailer in the message |
| a code change that no test can cover | `Tests-omitted: <reason>` trailer in the message |
| a project without a layer yet | a line in `HARNESS_OMITTED_LAYERS` in `harness.conf` |
| a fake secret in a test fixture | its path in `projects/<project>/gitleaks.toml` in the harness, never in the project's copy |
| one deliberate push with a red layer | `HARNESS_ALLOW_RED_PUSH=1 git push …`, and say why in the pull request |

A guard that cannot check (a missing tool, an unreadable config) says `GUARD ERROR`
and lets the change through, so a broken guard never blocks work it did not examine,
and never passes silently.

## The harness itself

The skills, guards, hooks and CI workflow here are generated from a harness that the
maintainer keeps outside this repository, so every project that uses it stays the same.
Don't edit them here: propose a change in an issue, and the maintainer makes it in the
harness and reinstalls it. Only `harness.conf` and the project section below are this
project's own. A new guard ships with a test in `scripts/guards/tests/` that proves
it catches what it claims.

## This project: Dispatchyard

Dispatchyard is an open-source broker between AI agents and the machines, model
accounts and people they depend on: leases before heavy steps, a board for blockers
that agents cannot answer themselves, and a live view for people. It is one Go binary
with a local mode on SQLite and a cluster mode on Postgres. Licence: Apache-2.0, with a
contributor agreement (see `CONTRIBUTING.md`).

**State:** build stage. The maintainer approved the implementation plan on
2026-12-15, and it is being built phase by phase, test first. Build what the plan's
tasks describe, in order; check with the maintainer before building anything beyond
them or an issue. Passing a phase's gate is the maintainer's call.

The plan and its task ids (such as `Refs P1-21` in commit messages) are the
maintainer's own and are not published. To propose work or report a bug, open an
issue; outside pull requests wait until `CONTRIBUTING.md` says they are open.

Project skills:

| Skill | Use it when |
| --- | --- |
| `dispatchyard-architecture` | designing or changing any package, API, storage, plugin or security path |
| `dispatchyard-testing` | writing or running tests: what each layer means here |

Project settings live in `harness.conf`: the commit size target (200 lines of non-test
code), the test layers and the layers not built yet. Integration and e2e tests that
need Postgres read `DISPATCHYARD_TEST_POSTGRES_DSN`; CI provides one.
