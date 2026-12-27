# Running it in production

Dispatchyard is a pre-release preview: it has no release, and nobody outside the project has reviewed its
security. This page is what to set up before a team relies on a broker, and what to do when something breaks.

## Before you start

- **Two brokers or more.** `server.replicas: 2`, with a volume that every broker can mount
  (`ReadWriteMany`). One leads. Every broker serves agents and people.
- **Postgres that survives a machine.** The broker is only as available as its database. While Postgres is
  away, no lease is granted and no blocker is raised. Steps that run go on, and hold their caps.
- **A second copy of the checkpoints**, locked so that not even the database's owner can change it:
  `checkpointCopy` in the [chart](../deploy/helm/README.md).
- **The vault for keys.** With [OpenBao](vault.md), a model's key goes from the vault to the step, and the
  broker never holds it.
- **Limits.** `leases_per_agent` and `leases_per_customer` in the lease policy keep one busy agent from taking
  everything.
- **Someone who answers.** A blocker of level D waits for a person, however long. Send them to
  [Slack](slack.md), and see that more than one person may answer.

## What to watch

Turn on `metrics.enabled` in the chart, let your Prometheus in, and scrape `/metrics` on port 9090 of each pod.

| Metric | What it tells you |
|---|---|
| `dispatchyard_leading` | 1 on the broker that leads. The sum over all of them is 1, but for the seconds of a takeover |
| `dispatchyard_checkpoint_errors_total` | checkpoints that could not be signed or copied, a log that ends before its last one among them; each is in the log |
| `dispatchyard_requests_total` | requests by route and result code |
| `dispatchyard_request_duration_seconds` | how long they took; `/mcp` holds calls that wait for an answer, so its long ones are normal |
| `go_memstats_heap_inuse_bytes` | the broker's memory, which should level off within minutes of a steady load |

Good alerts to begin with:

```yaml
groups:
  - name: dispatchyard
    rules:
      - alert: NoBrokerLeads
        expr: (sum(dispatchyard_leading) or vector(0)) < 1
        for: 1m
      - alert: CheckpointsFail
        expr: increase(dispatchyard_checkpoint_errors_total[15m]) > 0
      - alert: BrokerErrors
        expr: sum(rate(dispatchyard_requests_total{code=~"5..|Internal|Unavailable"}[5m])) > 0.1
        for: 5m
```

The brokers log to standard error, one JSON object a line, with known shapes of keys and tokens masked. The board's
Machines page shows a machine whose reports stopped.

## Backups

Back up these together. One without the others is of little use:

| What | Where | Without it |
|---|---|---|
| The database | Postgres | everything is gone |
| `master.key` | where you put it on the first day | no question, answer or rule can be read |
| The customers' keys | the data volume, `keys/` | the same |
| `answer.key` | as `master.key` | agents trust no new answer until each has the new public key |
| The checkpoints, and the `.pub` of their key | the data volume, `checkpoints/`, and their locked copy | nobody can show that the end of the log is all there |
| The machines' CA | as `master.key`, if you have machines | every machine joins again |

Take the database's backup with your usual tool, and the volume's soon after it: a customer made in between has
a key that the database does not know, which does no harm, and never the other way round.

Try a restore before you need one. After any restore, check the log before agents come back, as the app role, with
its connection string in `DISPATCHYARD_POSTGRES_DSN`:

```sh
dispatchyard log verify --postgres-schema dispatchyard --customer acme \
  --checkpoints checkpoints --checkpoint-key cp1.pub
```

Do it for each customer, and for `_customers`, the log of the customers themselves. Deleting old backups matters too,
after [removing someone's data](removing.md).

### After a restore that lost events

A database older than the last checkpoint is a log with its end missing, and `log verify` says so:

```text
customer "acme": broken at seq 5: checkpoint: log ends before a checkpoint: the log ends at seq 3
```

This line also says that the log agrees with every checkpoint up to its end: event 3 is the last one restored, and what
came after it, up to event 5 at least, is lost. Any other break is not what a restore does: go to
[When something breaks](#when-something-breaks).

A broker signs no checkpoint of such a log. If one runs, `dispatchyard_checkpoint_errors_total` grows every ten seconds,
and its log says "log ends before a checkpoint", or "broken hash chain" once new events went past it. To start new
checkpoints and keep the old ones, which show what was signed of the lost events:

1. Stop the brokers, or leave them stopped, and check every log as above.
2. Move the folder of the checkpoints away, on the data volume. With the chart it is
   `/var/lib/dispatchyard/checkpoints`, which a pod that mounts the release's volume can reach:

   ```sh
   mv checkpoints checkpoints-until-2026-12-27
   ```

   Keep it, and `cp1.pub`, with your backups.
3. With a locked copy, make another bucket with object lock turned on, and set `checkpointCopy.bucket` to it. The copies
   are named by customer and event, and one that is there is never written over, so the old bucket cannot take the new
   checkpoints. Leave it as it is.
4. Start the brokers. Within a minute the one that leads signs a checkpoint of each log as it was restored, and copies
   it. Check that `log verify`, with the new `checkpoints` folder, says `sound`, and that
   `dispatchyard_checkpoint_errors_total` stays where it is.

The key stays the same.

## Upgrades

1. Read the release's notes.
2. Back up.
3. `helm upgrade`. It brings the database up to date first. If that fails, the old brokers go on.
4. Look at the board and `dispatchyard_leading`.

With two brokers they restart one at a time. An agent's connection ends with the broker it was on, and its
client connects again and goes on with the same session.

Use a new setting only once every broker runs the version that has it: an older one does not start with a setting
that it does not know.

Going back to an older version is a restore, not a downgrade: an older broker does not read events that a newer
one added.

## Keys that change

- **The certificate and the client secret:** change the Secret and restart the brokers.
- **The checkpoint key:** make `cp2.key`, put it beside the old one and set `keys.checkpointKeyID: cp2`. Keep `cp1.pub`:
  `log verify` takes both.
- **The answer key:** agents must trust the new public key first. There is no overlap yet, so do it while no
  answers are waiting.
- **The master key and the machines' CA** cannot be changed in place yet.

If a key leaked, change it now, and look in the log for what was done with it.

## When something breaks

| What you see | Look at |
|---|---|
| A broker does not start | its log: it names every setting that is wrong, at once |
| Nobody can sign in | the provider's address in `networkPolicy.issuers`, the redirect address, and the clock |
| A person signs in and sees nothing | their groups in the ID token, and `roles.groups` |
| An agent gets 401 or 403 | [what the broker checks in a token](agent-tokens.md#what-the-broker-checks-and-why); the broker's log has the reason |
| Every step waits | the board's Leases page says why each one waits: no room, a limit, or a machine whose reports stopped |
| A step was granted, and lapsed | the step did not start within five minutes; look at the agent |
| `log verify` finds a break | after a restore, [what it may have lost](#after-a-restore-that-lost-events). Otherwise stop the brokers, keep the database as it is, and compare it with the locked checkpoints. Someone or something changed the log |

## How much it carries

In a test on one shared machine, two brokers and a Postgres served 120 agents for ten minutes: about 100,000 leases and
300,000 events, no failed call, 99 of 100 requests for a lease answered within 20 milliseconds, and about 100 MB of
memory in use. That is a test's load, not a promise. The same program, [`test/load`](../test/load/README.md), runs against a
broker of yours, with the numbers that you expect.

Two things grow for as long as a broker is used, and are not cut back yet:

- **The database.** Nothing in the log is ever deleted.
- **The time to start.** A broker reads the whole log when it starts, at some 70,000 events a second in that test.
