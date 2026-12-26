# What the broker learns

The broker's leader reads its own log every 15 seconds and learns from it. What
it learns is an event in the log, with a version, how many runs it comes from and
why it is so. It is learned for each customer apart, and nothing learned from one
reaches another.

Learning never sits in the way of a step. The broker keeps granting leases while a
learning loop is slow, stuck or broken.

## Step sizes

For each kind of step, repository and command, the broker learns how much memory
and disk the step needs.

- **Until 10 runs were measured**, the kind's floor applies.
- **After that**, the size is the 95th percentile of the last 50 runs plus a
  margin: 42% after 10 runs, down to 24% after 50.
- **A run that reaches its cap** raises the size to one and a half times that cap,
  even if it is the first run. The raise stays for at least 10 runs.
- **The limits are fixed.** Memory stays between an eighth of the kind's floor and
  `estimate_times` times the floor. Disk is never less than the floor.

Memory counts only as the node agent measured it. Disk is what agents say they
used, so it can raise a step's room and never lowers it.

The broker always learns sizes, and uses them only for the kinds of step you name
in the lease policy file:

```json
{"learned_sizes": ["test"]}
```

With the Helm chart, it is `leasePolicy.learned_sizes`. A step whose agent asks for
more than the learned size gets what it asks for, within the same limits. A step
keeps the room it was granted with, whatever is learned while it runs.

## See it, and go back a version

The board's **Learned** page shows every value, how many runs stand behind it, why
it is so and whether the broker uses it. A value from fewer than 30 runs is marked
**weak**.

An admin can press **Roll back** there to put back the version before it, and go
further back, until nothing is learned and the floor applies again. The broker
keeps the last 10 versions. It then learns that value anew, only from runs after the
rollback.
