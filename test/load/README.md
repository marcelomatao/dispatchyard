# The load test

`go run ./test/load` runs many agents against a real broker for as long as it is told, and fails if the broker misses its targets. It runs before each release, for a day; the end-to-end tests run it for a few seconds, so that it still works then.

```sh
make pg-up && eval "$(make -s pg-env)"
go run ./test/load -duration 1h          # two brokers on Postgres
go run ./test/load -duration 1h -local   # one local broker on SQLite
go run ./test/load -out report.json      # the targets' own duration: a day
```

It builds the broker, or takes one with `-binary`, starts it as an operator would, and writes a report as JSON. It exits with 1 when a target was missed and 2 when it could not run.

## What it does

- **Agents** connect with the Go SDK, register, heartbeat, and take a lease for a short step again and again. After 20 leases an agent's session ends without a word and a new one begins, as when a process does. About one lease in 20 is followed by a question to a person. The SDK checks the signature of each answer.
- **People**, one for each customer, look for open questions every second and answer them.
- **At the end**, one more broker starts on the log that the run left, and an agent takes a lease from it. That is the time a restart costs, since a broker reads the whole log when it starts.
- **In a cluster**, everyone reaches two brokers over TLS with real tokens, from a small provider that the test itself runs.

- **The disk** is timed too: a small write to the machine's own disk, twice a second, without a broker. A broker answers a write only once the disk has kept it. The report gives the slowest call of each kind and the disk's slowest write, and when each began (`max_at`), so that a pause of the machine is told from one of the broker. A missed target fails the run either way.

It does not run the steps, and node agents take no part: their reports of free room are written straight to the log. Nor does it call a model, a vault or Slack.

## Targets

[targets.json](targets.json) holds the load of the busiest hour, the safety factor it is multiplied by, and what the broker must keep to:

| Setting | What it holds |
|---|---|
| `peak`, `safety` | the agents at work at once, the leases each takes in an hour, and the questions for each lease; the safety factor multiplies the agents |
| `p99_ms` | for each kind of call, the time that 99 of 100 must stay under |
| `errors_per_million` | how many calls may fail |
| `memory_mb` | the most memory a broker may hold |
| `growth_mb_per_hour`, `growth_after` | how fast its memory may grow in the second half of the run, and how long a run must be to judge that |

**The numbers for the peak are a guess** until the busiest hour of a real installation is measured. Put your own in a copy of the file and give it with `-targets`.

`raise_blocker` takes up to a second by itself: the SDK then reads the question back and checks it, and the broker holds that call for a second in case the answer comes.

A broker fills its memory first: with the latest leases and sessions that it keeps (about 2,000 leases for each customer, 200 measured ones of each step and as many others, 10,000 at most). So a run must be long enough for that to have ended before its second half begins. Questions and their answers are kept without a limit, at a few hundred bytes each.
