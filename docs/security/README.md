# The security model

What Dispatchyard protects, from whom, and what it does not. No one outside the project has reviewed it
yet. If you find a problem, please [report it privately](../../SECURITY.md).

## Who is trusted with what

| Who | Trusted with | Not trusted with |
|---|---|---|
| An agent | its own sessions, leases and blockers | saying that a person agreed, how much memory a step used, other agents' work |
| A person | what their [roles](../cluster.md#roles) give them | an admin never answers a blocker; an operator never manages agents |
| A machine | reporting its own room, and its own leases' steps | naming another machine or customer |
| A plugin | what its manifest asks for and an admin granted | anything else of the broker's |
| The database's owner | keeping the log available | changing it unseen |
| A broker | granting leases and signing answers | with the safer setups, holding model keys or choosing what a runner runs |

On your own computer there is one more thing to know: **every program that runs as you can act as you.** It
can reach the broker's socket, and answer any blocker. Run an agent that you do not trust as another user of
the computer, or on a cluster, where each agent signs in.

## The promises

**No agent can fake an approval.** An answer counts only with the broker's signature over the question, the
evidence, the answer, who gave it and until when. Agents check it with the
[Go package](../../sdk/go/verify) or by the [written format](../../internal/blocker/answer/SPEC.md). Who may
answer which level is fixed in the code: level D is a person's, whatever a setting, a rule or a model says.

**A text cannot give orders.** What agents write is shown to people as plain text, with no live link. The
[judgment agent](../judgment.md) reads it in a process of its own, with no tools and no network, may only
choose among the options given, and answers levels A and B alone.

**The past cannot be changed unseen.** Every event holds the hash of the one before, and signed checkpoints
hold the log's end. `dispatchyard log verify` finds the first event that does not fit. A copy of the checkpoints in a
locked bucket holds even against whoever runs the database.

**Customers are apart.** Every event has a customer's id, the database itself refuses rows of another customer, and
each customer's texts are sealed with a key of its own.

**A step gets one key, for its own time.** With the [vault](../vault.md), a model's key is made for one lease and
stops working when the lease ends.

**A machine runs only what was leased.** Agents can [sign their steps](../runners.md#signed-steps), and then a runner or a
machine checks the signature itself, so that even a taken-over broker cannot make it run something else.

**What you install is what was built.** Releases are signed, list their parts, and can be built again byte
for byte. Plugins are signed by their publisher.

## What it does not protect from

- **Whoever has `master.key` and the database** can read everything.
- **An operator who answers wrongly.** The answer is theirs, signed, and in the log with their name.
- **A bad step.** The broker holds a step's memory. It does not look at what the step does.
- **An agent that ignores the broker.** Leases bind the agents that ask for them. Keep model keys in the vault
  and machines behind runners, and there is nothing to use without a lease.
- **A taken-over broker stopping steps.** It has to be able to stop one, so it can stop any.
- **What leaves:** a question posted to Slack or sent to a model's provider is theirs too from then on.

## Set it up for the strongest case

1. Cluster mode, with a sign-in provider that asks for a second factor.
2. [Keys from the vault to the step](../vault.md), and not through the broker.
3. [Signed steps](../runners.md#signed-steps), checked by the runners.
4. [Each plugin in a container of its own](../plugins.md#a-plugin-in-a-container-of-its-own), as the chart
   does it.
5. Checkpoints copied to a locked bucket in another account.
6. The board behind your network's own access, and the metrics page open to your monitoring alone.

## The checks behind this page

Each phase was checked against a list of threats, with the control as built, the test that proves it and what is
still open: [the first](phase-1-threat-check.md) and [the second](phase-2-threat-check.md).
