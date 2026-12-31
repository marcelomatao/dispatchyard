# How it works

Dispatchyard is a broker between AI agents and what they compete for: machines, model accounts
and people's attention. This page has the words that the other pages use.

## The broker

One program that every agent and person talks to. On your own computer it runs alone and keeps its log in a
file ([local mode](local.md)). On a cluster several of them share a Postgres database, and one of them, the
leader, does the scheduling ([cluster mode](cluster.md)). When the leader stops, another takes over within
about 20 seconds.

The broker starts no agent and gives none its work. It says when a step may run and where, who may answer a
question, and what the answer was.

## The log

Everything that happens is an event in the broker's log, and the log is only ever added to. Each event holds
the hash of the one before it, and the broker signs a checkpoint of the log every few minutes, so
`dispatchyard log verify` finds an event that was changed, taken out or put in. The board, the queues and what
the broker has learned are all read from the log.

Questions, answers and rules are sealed in it with a key of the customer's own, so [removing
them](removing.md) for good is destroying a key.

## Customers, people, agents and machines

- **A customer** is whoever must not see the others' work. Each has a log and keys of its own
  ([many customers](customers.md)). A broker on your own computer has one, called `local`.
- **A person** signs in through your sign-in provider, and their groups there give them their
  [roles](cluster.md#roles): viewer, operator, admin or auditor.
- **An agent** is registered by name, with an owner and a customer, and shows a [token](agent-tokens.md)
  from your provider. Agents on your own computer run as you and need none.
- **A machine** joins with a code that works once, or a Kubernetes node's own token, and then has a
  short-lived certificate ([machines](machines.md)).

## Sessions

An agent registers when it starts, and gets a session. It sends a heartbeat while it works. When the
heartbeats stop, the session goes stale, and the broker asks the agent's owner what to do with the room it
held. It takes nothing back unasked.

## Leases

Before a heavy step, such as a build, a test run or a call to a model, an agent asks for a **lease**: room for that
one step.

1. **Requested:** the agent says what kind of step it is, for which repository, and what it thinks it needs.
2. **Queued** or **granted:** the broker grants it when a machine or a model account has room, by urgency and
   then by age. A step that must wait says why.
3. **Started:** the step runs through `dispatchyard exec`, which holds it to the memory it was granted. A grant
   whose step does not start within five minutes lapses.
4. **Released:** the agent says it is done, and the room goes to the next.

A step that wants more memory than its lease has is slowed, never killed. When a machine gets tight, the
broker asks for a lease back, and a person or the agent decides.

How much room a step gets starts from a fixed floor for its kind. The broker can [learn](learning.md) better
numbers from the steps it measured, and uses them only where you turn that on.

A step runs where the agent is, or the broker sends it to a machine through a [runner](runners.md).

## Blockers

An agent that cannot go on without a decision raises a **blocker**: a question, what it holds up, the options, and
the evidence for them. Its level says who may answer:

| Level | Who may answer |
|---|---|
| A | a [rule](rules.md) that a person confirmed, the [judgment agent](judgment.md), or a person |
| B | the judgment agent, or a person |
| C | an agent that a person made its manager, or a person |
| D | a person, always |

People answer on the board, from the [command line](local.md#answer-an-agent) or after a message in
[Slack](slack.md). For levels C and D the sign-in must be fresh.

The broker signs each answer with its key, together with the question it is for and who gave it. An agent
checks the signature before it acts, so no other agent, and no text it reads, can pass for an answer. A person can
overrule an answer that a rule or a model gave.

An agent that speaks A2A and not MCP raises its blockers [through a plugin](a2a.md).

## Rules and what is learned

- **Rules** answer questions that come up again and again. The broker proposes one when people keep giving the
  same answer. It counts only once a person confirms it, and goes when people overrule it twice.
- **Learned values** are step sizes, the machines where steps run best, how fast quotas go and which model
  does best at what. Each has versions, and a person can go back to an earlier one on the board.

Nothing learned from one customer reaches another.

## Plugins

Whatever depends on somebody else's product is a [plugin](plugins.md): the vault, the runners, model accounts,
Slack, A2A. Each is a program of its own that its publisher signed and an admin approved, and it gets only what
the admin granted it. You can [write your own](plugin-kit.md).
