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

## See it, and go back a version

The board's **Learned** page shows every value, how many runs stand behind it, why
it is so and whether the broker uses it. A value from fewer than 30 runs is marked
**weak**.

An admin can press **Roll back** there to put back the version before it, and go
further back, until nothing is learned and the floor applies again. The broker
keeps the last 10 versions. It then learns that value anew, only from runs granted
after the rollback.
