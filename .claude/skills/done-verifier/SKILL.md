---
name: done-verifier
description: >-
  The gate before saying a change is done: raw command output for every claim, a
  smoke check of the real behaviour, and an honest list of what was not verified.
  Use at the end of any task that changed code, config, tests or tooling, and
  whenever about to say done, finished, fixed, works, verified or tests pass.
---

# Done verifier

"Tests pass" is a claim. The test runner's own output, with the command and the exit
status, is evidence. Every report that says a change is done carries the evidence.

## The proof block

Every done report ends with this, before any next steps:

```markdown
## Proof of execution

### Commands run
$ make test-unit
ok   example.com/proj/lease   0.41s
ok   example.com/proj/board   0.22s
(exit 0)

$ scripts/guards/test-layers.sh
  static       passed in 6s
  unit         passed in 3s
  integration  passed in 21s
  e2e          omitted: no binary yet

### Behaviour check
- Started the binary with a temp data dir; `curl -s localhost:PORT/healthz` → 200 `ok`
  (captured 2026-12-13T08:10Z).

### Not verified
- Two brokers sharing one Postgres: no cluster e2e yet.
- Windows: only ran on Linux.
```

## Rules

1. **Verbatim, not paraphrased.** Paste the output; trim only the middle of long
   output, and keep the lines with the result and the exit status.
2. **The command goes above its output**, prefixed with `$ `, so anyone can rerun it.
3. **Every output shows its exit status** or the tool's own pass or fail line.
4. **Behaviour over unit tests.** When a change alters something a user or another
   service can observe, run it once for real: the binary, the endpoint, the CLI
   command. Timestamp what you saw.
5. **Failures are pasted too**, followed by what you will do about them. A hidden
   failure is far worse than a reported one.
6. **"Not verified" is never empty.** There is always a gap: another platform,
   concurrency, scale, an environment you could not reach. Name it.
7. **Name the instrument** for each change (see `layered-tests`): the test that
   exercises it. A green run of something else is not evidence.
8. **No proof, not done.** If a required check could not run or failed, say "not
   done", say why, and stop.

## Self-check before sending

- Every claim of a change has a command and its output above it.
- Every output has an exit status.
- The behaviour check ran, or the report says why it could not.
- The test layers are listed, with omissions and their reasons.
- "Not verified" has at least one real line.
