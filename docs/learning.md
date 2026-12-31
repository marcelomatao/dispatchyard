# What the broker learns

The broker's leader reads its own log every 15 seconds and learns from it. What
it learns is an event in the log, with a version, how many runs it comes from and
why it is so. It is learned for each customer apart, and nothing learned from one
reaches another.

Learning never sits in the way of a step. The broker keeps granting leases while a
learning loop is slow, stuck or broken. After a start or a change of leader it first
reads the whole log, for as long as that takes, and then learns.

Update all brokers that share a database together. A grant now records the room it
holds, and a step's peak how it was measured. An older broker cannot read such a
record, and refuses every lease of that customer from then on, until it is updated.

## Step sizes

For each kind of step, repository and command, the broker learns how much memory
and disk the step needs.

- **Until 10 runs were measured**, the kind's floor applies.
- **After that**, the size is the 95th percentile of the last 50 runs plus a
  margin: 42% after 10 runs, down to 24% after 50.
- **A run that reaches its cap** raises the size to one and a half times that cap,
  even if it is the first run. The raise stays for at least 10 runs. Before 10
  runs were measured, such a run only ever raises the size in force.
- **A run that failed does not count,** unless it reached its cap. It may have ended
  before it used what the step needs.
- **One agent alone never brings a size below the floor.** It takes runs of at
  least two agents among the last 50.
- **The limits are fixed.** Memory stays between an eighth of the kind's floor and
  `estimate_times` times the floor. Disk is never less than the floor.
- **A raise stops at what your machines can give.** That is what the machine with
  the most room has free with no other step on it, by its last report, less a fifth
  of its total. When no reporting machine could take a learned size even with
  nothing on it, as after a large machine left, the step gets its kind's floor, or
  its own estimate.

Memory counts only as the node agent or the runner measured it. The node agent
leaves out the file caches the kernel can take back. A run whose measure counts them
never counts as one that reached its cap, and raises no size above the floor, because
those caches fill whatever room a step has. Such are all runs through the
[ssh runner](ssh-runner.md), since systemd gives it only a number with the caches in
it, and short runs under a node agent. Disk is what agents say they used, so it can
raise a step's room and never lowers it.

The broker always learns sizes, and uses them only for the kinds of step you name
in the lease policy file:

```json
{"learned_sizes": ["test"]}
```

With the Helm chart, it is `leasePolicy.learned_sizes`. A step whose agent asks for
more than the learned size gets what it asks for, within the same limits. A step
keeps the room it was granted with, whatever is learned while it runs.

## Where steps run

For each machine and kind of step, the broker learns two numbers from the steps that
ran on that machine and on another one too:

- **How long they took**, in times what is usual for the same step. Only runs that
  did not fail count, and only when the node agent or the runner saw them end. A
  machine with no such run counts as usual.
- **How many failed** beyond the share that failed on the other machines. A runner
  tells this from the exit code. On a node agent's machine the agent tells it with
  `release`, as `outcome`.

A run that is a week older counts half as much. A machine needs 10 such runs.

For the kinds you name in the lease policy file, steps go to the machine that runs
them best, among those with room:

```json
{"learned_placement": ["test"]}
```

Machines within a tenth of the best count as equal, and then the one with the most
memory left gets the step. A week after its last run, a machine counts as usual
again, so that it gets steps and is measured anew.

## When model calls that can wait go

For each quota of each model account, the broker learns how much is used in an hour,
from the account's reports of the last day. It takes an hour of reports. Time in which
nothing was used counts too, and after a day of it the rate is 0.

An agent marks a model call as able to wait with `can_wait` in `request_lease`. With
`learned_quota` in the lease policy file, the broker holds such a call back until an
account's quotas would each have at least 5% left when they reset, and then gives it
the account with the most to spare:

```json
{"learned_quota": true}
```

One such call goes to an account for each report that the account makes of its
quotas, so that the next one is chosen with what the last one used. Accounts whose
quotas have all reset since their report count as having all of them to spare.

A call waits a day at most and is then treated like any other. No other call waits
for this, and none waits behind one that does. Until the use of every open quota is
known, a call that can wait is treated like any other too.

In the queue, the calls that can wait are counted apart from all other leases, each up
to `queued_per_agent` and `queued_per_customer`, so many of them leave the others'
places free.

## Which model a call goes to

An agent says what a model call is for with `task_class` in `request_lease`, such as
`code-review`. For the classes you list in the lease policy file, the broker chooses
the model, and the account with it:

```json
{
  "models": {
    "code-review": {
      "learn": true,
      "explore": 0.05,
      "options": [
        {"account": "claude", "model": "MODEL-1", "succeeded": 45, "failed": 5, "cost": 3},
        {"account": "openai", "model": "MODEL-2", "succeeded": 40, "failed": 10, "cost": 1},
        {"account": "openai", "model": "MODEL-3", "cost": 1, "unsafe": true}
      ]
    }
  }
}
```

- `succeeded` and `failed` are the counts of your own evaluation, which the choice
  starts from. `cost` is what a call costs, in one unit for the whole class.
- **The best model** costs the least for each success, among those within five points
  of the likeliest to succeed.
- `unsafe` marks a model that failed your safety checks. It is never chosen.
- `learn` adds how the calls went. The agent tells it with `release`, as `outcome`:
  whether the result passed the task's tests and review. It may say so in a second
  call, once it is known.
- `explore` is the largest share of the class's last 100 calls that may try another
  model than the best, 0.2 at most. Only calls whose agent gives them `level` A or B
  do. Calls of level C or D, or of none, always get the best model.

A call of such a class that can wait does so for quota to spare of the accounts of its
own safe options, and goes to the best of those that have it.

`dispatchyard exec` gives the step the model's name in `DISPATCHYARD_MODEL`. A call of
any other class gets an account, and its agent chooses the model.

Outcomes are what agents say, so what they can move is bounded:

- **One agent's outcomes weigh a fifth at most** of all that a class goes by: your
  evaluation and everyone's outcomes. An agent that is alone weighs a quarter of your
  evaluation. With fewer than five agents and no evaluation, nothing is learned.
- **A call of level C or D** goes by your evaluation and the outcomes of calls of
  level C and D alone. Any other call goes by all outcomes.

Within that, an agent that calls every result good still makes its model look better
for everyone's calls of the class. It also says itself which level a call has, and
each agent name counts apart, so someone who runs several has a fifth for each. For a
class that matters, evaluate many calls, check outcomes against your own reviews, or
leave `learn` out to go by the evaluation alone.

## Unusually large changes

Agents may say how large the change a step made is, with `release`. For each
repository and class of task (the `task_class` of a model call, or else the kind of
step), the broker learns from 20 such changes on what is usual: the median, the lines
that 95% stay within, and the lines for each step that succeeded.

A change above that 95% line and above twice the median is marked on the **Leases**
page for a person to review. An agent that sends an `outcome` with the release gets
`review: person` back.

This is a signal for people. A large change gives no step more room and raises no
level. Agents give the counts themselves, so a small number proves nothing.

## Compare it with the fixed values first

Before you let the broker use what it learned, replay its log:

```
dispatchyard log replay --sqlite log.db --customer acme --lease-policy lease-policy.json
```

The replay writes nothing to the log. It copies a SQLite file to the temporary folder
(`TMPDIR`), which needs room for it, and removes the copy at the end, so the broker
may go on running. If the command is killed, remove `dispatchyard-log-*` there.

The replay learns from the log anew, as if the loops had run while it was written,
and never uses a run to judge what was learned from it. For each kind of step, class
of task and quota, it prints the fixed values and the learned ones side by side:

- **Step sizes:** the memory held for each run, and how many runs needed more.
- **Machines and models:** how the runs went that happened to go where each would
  have sent them. With `explore` above 0, more calls can be compared. A side with no
  successes says so in place of what each one cost.
- **Quota:** how much went unused, and how far off the forecasts of that were.
- **Change sizes:** whether the marked changes failed more often, and whether a
  change's size says anything about the memory of the next step in its session.

A comparison of fewer than 30 runs is marked **weak**: let the log grow first. For
Postgres, name the schema with `--postgres-schema`, as for `log verify`.

## See it, and go back a version

The board's **Learned** page shows every value, how many runs stand behind it, why
it is so and whether the broker uses it. A value from fewer than 30 runs is marked
**weak**.

An admin can press **Roll back** there to put back the version before it, and go
further back, until nothing is learned and the floor applies again. The broker
keeps the last 10 versions. It then learns that value anew, only from runs granted
after the rollback.

From a terminal, `dispatchyard learned list` shows the same values and
`dispatchyard learned rollback` puts one back. The [admin API](reference/admin-api.md)
has a call for each.
